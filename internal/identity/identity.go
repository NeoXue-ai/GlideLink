package identity

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Edge represents one of the four edges of a display.
type Edge string

const (
	EdgeLeft   Edge = "left"
	EdgeRight  Edge = "right"
	EdgeTop    Edge = "top"
	EdgeBottom Edge = "bottom"
)

// AllEdges lists the supported screen edges.
var AllEdges = []Edge{EdgeLeft, EdgeRight, EdgeTop, EdgeBottom}

// Opposite returns the reciprocal edge on the neighboring device.
func (e Edge) Opposite() Edge {
	switch e {
	case EdgeLeft:
		return EdgeRight
	case EdgeRight:
		return EdgeLeft
	case EdgeTop:
		return EdgeBottom
	case EdgeBottom:
		return EdgeTop
	default:
		return ""
	}
}

// Valid reports whether e is a recognized screen edge.
func (e Edge) Valid() bool {
	return e.Opposite() != ""
}

// TrustedPeer stores a paired device's pinned certificate identity.
type TrustedPeer struct {
	DeviceID    string    `json:"deviceId"`
	Name        string    `json:"name"`
	OS          string    `json:"os"`
	CertSHA256  string    `json:"certSha256"`
	LastIP      string    `json:"lastIp,omitempty"`
	ControlPort int       `json:"controlPort,omitempty"`
	DataPort    int       `json:"dataPort,omitempty"`
	AddedAt     time.Time `json:"addedAt"`
}

// Settings holds user-configurable GlideLink preferences.
type Settings struct {
	SmartCmdCtrl    bool            `json:"smartCmdCtrl"`
	AutoStart       bool            `json:"autoStart"`
	ClipboardSync   bool            `json:"clipboardSync"`
	EdgeDragEnabled bool            `json:"edgeDragEnabled"`
	ReceiveDir      string          `json:"receiveDir"`
	EdgeLinks       map[Edge]string `json:"edgeLinks"` // edge -> peer DeviceID
}

type persistedConfig struct {
	DeviceID     string                 `json:"deviceId"`
	DeviceName   string                 `json:"deviceName"`
	TrustedPeers map[string]TrustedPeer `json:"trustedPeers"`
	Settings     Settings               `json:"settings"`
}

// Store manages the local device's persistent cryptographic identity, trust store, and settings.
type Store struct {
	mu          sync.RWMutex
	dir         string
	cfg         persistedConfig
	tlsCert     tls.Certificate
	fingerprint string
}

// DefaultDataDir returns the standard per-user app data directory for GlideLink.
func DefaultDataDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		home, herr := os.UserHomeDir()
		if herr != nil {
			return "", herr
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "GlideLink"), nil
}

// DefaultReceiveDir returns the user's Desktop folder (or Home fallback).
func DefaultReceiveDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	desktop := filepath.Join(home, "Desktop")
	if info, err := os.Stat(desktop); err == nil && info.IsDir() {
		return desktop
	}
	return home
}

// LoadOrCreate initializes or loads the GlideLink identity and config store from dir.
func LoadOrCreate(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create config dir: %w", err)
	}

	s := &Store{dir: dir}
	cfgPath := filepath.Join(dir, "config.json")
	if raw, err := os.ReadFile(cfgPath); err == nil {
		raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
		_ = json.Unmarshal(raw, &s.cfg)
	}

	changed := false
	if s.cfg.DeviceID == "" {
		id, err := newUUIDv4()
		if err != nil {
			return nil, fmt.Errorf("generate device id: %w", err)
		}
		s.cfg.DeviceID = id
		changed = true
	}
	if s.cfg.DeviceName == "" || net.ParseIP(s.cfg.DeviceName) != nil {
		s.cfg.DeviceName = detectDeviceName()
		changed = true
	}
	if s.cfg.TrustedPeers == nil {
		s.cfg.TrustedPeers = make(map[string]TrustedPeer)
		changed = true
	}
	if s.cfg.Settings.EdgeLinks == nil {
		s.cfg.Settings = Settings{
			SmartCmdCtrl:    true,
			AutoStart:       false,
			ClipboardSync:   true,
			EdgeDragEnabled: true,
			ReceiveDir:      DefaultReceiveDir(),
			EdgeLinks:       make(map[Edge]string),
		}
		changed = true
	}
	if s.cfg.Settings.ReceiveDir == "" {
		s.cfg.Settings.ReceiveDir = DefaultReceiveDir()
		changed = true
	}

	cert, fp, err := loadOrCreateCert(dir, s.cfg.DeviceID, s.cfg.DeviceName)
	if err != nil {
		return nil, fmt.Errorf("load/create tls cert: %w", err)
	}
	s.tlsCert = cert
	s.fingerprint = fp

	if changed {
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func detectDeviceName() string {
	if runtime.GOOS == "darwin" {
		for _, key := range []string{"ComputerName", "LocalHostName"} {
			if out, err := exec.Command("/usr/sbin/scutil", "--get", key).Output(); err == nil {
				if name := strings.TrimSpace(string(out)); name != "" && net.ParseIP(name) == nil {
					return name
				}
			}
		}
	}
	host, err := os.Hostname()
	if err != nil || host == "" || net.ParseIP(host) != nil {
		return "GlideLink-" + runtime.GOOS
	}
	host = strings.TrimSuffix(host, ".local")
	return host
}

func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func loadOrCreateCert(dir, deviceID, deviceName string) (tls.Certificate, string, error) {
	certPath := filepath.Join(dir, "device.crt")
	keyPath := filepath.Join(dir, "device.key")

	if certPEM, err := os.ReadFile(certPath); err == nil {
		if keyPEM, kerr := os.ReadFile(keyPath); kerr == nil {
			if tlsCert, terr := tls.X509KeyPair(certPEM, keyPEM); terr == nil && len(tlsCert.Certificate) > 0 {
				fp := CertFingerprintBytes(tlsCert.Certificate[0])
				return tlsCert, fp, nil
			}
		}
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return tls.Certificate{}, "", err
	}

	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   deviceID,
			Organization: []string{"GlideLink"},
			Locality:     []string{deviceName},
		},
		NotBefore:             time.Now().Add(-1 * time.Hour),
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	keyBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return tls.Certificate{}, "", err
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes})

	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		return tls.Certificate{}, "", err
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return tls.Certificate{}, "", err
	}

	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	return tlsCert, CertFingerprintBytes(derBytes), nil
}

// CertFingerprintBytes returns the lowercase hex SHA-256 digest of a raw DER certificate.
func CertFingerprintBytes(rawCert []byte) string {
	sum := sha256.Sum256(rawCert)
	return hex.EncodeToString(sum[:])
}

// ComputePairingProof binds a 6-digit PIN to both peers' TLS certificate fingerprints.
func ComputePairingProof(pin, fpA, fpB string) string {
	a, b := strings.ToLower(fpA), strings.ToLower(fpB)
	if a > b {
		a, b = b, a
	}
	h := sha256.New()
	h.Write([]byte("glidelink-pair-v1:"))
	h.Write([]byte(strings.TrimSpace(pin)))
	h.Write([]byte(":"))
	h.Write([]byte(a))
	h.Write([]byte(":"))
	h.Write([]byte(b))
	return hex.EncodeToString(h.Sum(nil))
}

// GeneratePIN generates a cryptographically random 6-digit numeric PIN.
func GeneratePIN() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func (s *Store) Dir() string {
	return s.dir
}

func (s *Store) DeviceID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.DeviceID
}

func (s *Store) DeviceName() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.DeviceName
}

func (s *Store) SetDeviceName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.DeviceName = name
	return s.saveLocked()
}

func (s *Store) OS() string {
	return runtime.GOOS
}

func (s *Store) CertFingerprint() string {
	return s.fingerprint
}

// ServerTLSConfig returns a TLS 1.3 server configuration requesting (not CA-verifying) peer certs;
// certificate fingerprint authorization is enforced at the application/transport layer.
func (s *Store) ServerTLSConfig() *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{s.tlsCert},
		MinVersion:   tls.VersionTLS13,
		ClientAuth:   tls.RequireAnyClientCert,
	}
}

// ClientTLSConfig returns a TLS 1.3 client configuration presenting our device cert.
// Peer fingerprint verification is performed immediately after handshake via VerifyPeerCertificate/ConnectionState.
func (s *Store) ClientTLSConfig() *tls.Config {
	return &tls.Config{
		Certificates:       []tls.Certificate{s.tlsCert},
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // Self-signed device certs pinned by SHA-256 fingerprint after handshake
	}
}

func (s *Store) IsTrusted(deviceID, certSHA256 string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	peer, ok := s.cfg.TrustedPeers[deviceID]
	if !ok {
		return false
	}
	return strings.EqualFold(peer.CertSHA256, certSHA256)
}

func (s *Store) IsCertTrusted(certSHA256 string) (TrustedPeer, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.cfg.TrustedPeers {
		if strings.EqualFold(p.CertSHA256, certSHA256) {
			return p, true
		}
	}
	return TrustedPeer{}, false
}

func (s *Store) AddTrusted(peer TrustedPeer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if peer.AddedAt.IsZero() {
		peer.AddedAt = time.Now()
	}
	peer.CertSHA256 = strings.ToLower(peer.CertSHA256)
	s.cfg.TrustedPeers[peer.DeviceID] = peer
	return s.saveLocked()
}

func (s *Store) UpdatePeerEndpoint(deviceID, name, osName, ip string, ctrlPort, dataPort int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	peer, ok := s.cfg.TrustedPeers[deviceID]
	if !ok {
		return
	}
	changed := false
	if name != "" && peer.Name != name {
		peer.Name = name
		changed = true
	}
	if osName != "" && peer.OS != osName {
		peer.OS = osName
		changed = true
	}
	if ip != "" && peer.LastIP != ip {
		peer.LastIP = ip
		changed = true
	}
	if ctrlPort > 0 && peer.ControlPort != ctrlPort {
		peer.ControlPort = ctrlPort
		changed = true
	}
	if dataPort > 0 && peer.DataPort != dataPort {
		peer.DataPort = dataPort
		changed = true
	}
	if changed {
		s.cfg.TrustedPeers[deviceID] = peer
		_ = s.saveLocked()
	}
}

func (s *Store) RemoveTrusted(deviceID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.cfg.TrustedPeers, deviceID)
	for edge, pid := range s.cfg.Settings.EdgeLinks {
		if pid == deviceID {
			delete(s.cfg.Settings.EdgeLinks, edge)
		}
	}
	return s.saveLocked()
}

func (s *Store) TrustedPeers() []TrustedPeer {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]TrustedPeer, 0, len(s.cfg.TrustedPeers))
	for _, p := range s.cfg.TrustedPeers {
		out = append(out, p)
	}
	return out
}

func (s *Store) GetTrustedPeer(deviceID string) (TrustedPeer, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.cfg.TrustedPeers[deviceID]
	return p, ok
}

func (s *Store) Settings() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := s.cfg.Settings
	cp.EdgeLinks = make(map[Edge]string, len(s.cfg.Settings.EdgeLinks))
	for k, v := range s.cfg.Settings.EdgeLinks {
		cp.EdgeLinks[k] = v
	}
	return cp
}

func (s *Store) UpdateSettings(fn func(*Settings)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.cfg.Settings)
	if s.cfg.Settings.EdgeLinks == nil {
		s.cfg.Settings.EdgeLinks = make(map[Edge]string)
	}
	return s.saveLocked()
}

// SetEdgeLink links a screen edge to peerID (or clears that edge if peerID == "").
// A peer can only occupy one edge at a time.
func (s *Store) SetEdgeLink(edge Edge, peerID string) error {
	if !edge.Valid() {
		return fmt.Errorf("invalid edge %q", edge)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.Settings.EdgeLinks == nil {
		s.cfg.Settings.EdgeLinks = make(map[Edge]string)
	}
	if peerID == "" {
		delete(s.cfg.Settings.EdgeLinks, edge)
		return s.saveLocked()
	}
	for e, pid := range s.cfg.Settings.EdgeLinks {
		if pid == peerID {
			delete(s.cfg.Settings.EdgeLinks, e)
		}
	}
	s.cfg.Settings.EdgeLinks[edge] = peerID
	return s.saveLocked()
}

func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return err
	}
	tmpPath := filepath.Join(s.dir, "config.json.tmp")
	finalPath := filepath.Join(s.dir, "config.json")
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmpPath, finalPath)
}
