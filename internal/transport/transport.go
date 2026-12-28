package transport

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NeoXue-ai/GlideLink/internal/identity"
	"github.com/NeoXue-ai/GlideLink/internal/protocol"
)

const (
	DefaultControlPort = 41891
	DefaultDataPort    = 41892
	pingInterval       = 3 * time.Second
	readTimeout        = 15 * time.Second
)

// IncomingPairRequest represents an active 6-digit PIN pairing request displayed to the local user.
type IncomingPairRequest struct {
	SessionID  string    `json:"sessionId"`
	DeviceID   string    `json:"deviceId"`
	Name       string    `json:"name"`
	OS         string    `json:"os"`
	CertSHA256 string    `json:"certSha256"`
	PIN        string    `json:"pin"`
	CreatedAt  time.Time `json:"createdAt"`
}

// PeerSession represents an authenticated, active TLS 1.3 control/input link to a peer.
type PeerSession struct {
	DeviceID    string
	Name        string
	OS          string
	CertSHA256  string
	RemoteIP    string
	DataPort    int
	ControlPort int
	UDPPort     int
	ScreenW     int
	ScreenH     int

	mgr     *Manager
	conn    *tls.Conn
	writeMu sync.Mutex
	closed  chan struct{}
	once    sync.Once

	// Encrypted low-latency UDP fast-path state (derived from mTLS 1.3 handshake)
	udpTag          [8]byte
	udpAEAD         cipher.AEAD
	udpSendDir      byte
	udpRecvDir      byte
	udpSendSeq      atomic.Uint64
	udpLastMoveSeq  atomic.Uint64
	udpRemoteMu     sync.RWMutex
	udpRemoteAddr   *net.UDPAddr
	udpActive       atomic.Bool
	udpRTTMicros    atomic.Int64
	lastUDPPongNano atomic.Int64
	tcpRTTMicros    atomic.Int64
}

// SendFrame writes a raw protocol frame safely over the control/input connection.
func (ps *PeerSession) SendFrame(msgType uint8, payload []byte) error {
	ps.writeMu.Lock()
	defer ps.writeMu.Unlock()
	_ = ps.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return protocol.WriteFrame(ps.conn, msgType, payload)
}

// SendJSON marshals v and sends it as a JSON control frame.
func (ps *PeerSession) SendJSON(msgType uint8, v any) error {
	ps.writeMu.Lock()
	defer ps.writeMu.Unlock()
	_ = ps.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return protocol.WriteJSON(ps.conn, msgType, v)
}

// Close closes the peer session cleanly.
func (ps *PeerSession) Close() {
	ps.once.Do(func() {
		close(ps.closed)
		_ = ps.conn.Close()
	})
}

// DataStreamHandler handles an authenticated incoming bulk-data TLS connection on port 41892.
type DataStreamHandler func(peer identity.TrustedPeer, conn *tls.Conn)

// Callbacks delivers transport lifecycle and protocol events to the application orchestrator.
type Callbacks struct {
	ScreenSize         func() (int, int)
	OnPeerConnected    func(ps *PeerSession)
	OnPeerDisconnected func(deviceID string)
	OnFrame            func(ps *PeerSession, frame protocol.Frame)
	OnUDPMouseSync     func(ps *PeerSession, epoch uint16, moveSeq uint32, cumX, cumY int32)
	OnSessionStats     func(ps *PeerSession)
	OnPairPrompt       func(req *IncomingPairRequest) // nil when cleared
	OnDataStream       DataStreamHandler
}

// Manager runs the dual-channel TLS 1.3 listeners + encrypted UDP fast-path and manages symmetric peer sessions.
type Manager struct {
	store       *identity.Store
	cb          Callbacks
	controlPort int
	dataPort    int
	udpPort     int

	ctrlLn  net.Listener
	dataLn  net.Listener
	udpConn *net.UDPConn

	mu          sync.RWMutex
	sessions    map[string]*PeerSession
	udpSessions map[[8]byte]*PeerSession
	dialing     map[string]bool

	pairMu        sync.Mutex
	pendingPair   *IncomingPairRequest
	pendingCancel func()
}

// NewManager constructs a transport manager bound to store.
// Passing 0 for controlPort/dataPort binds ephemeral ports (useful in tests).
func NewManager(store *identity.Store, controlPort, dataPort int, cb Callbacks) *Manager {
	udpPort := 0
	if controlPort != 0 {
		udpPort = DefaultUDPPort
	}
	return &Manager{
		store:       store,
		cb:          cb,
		controlPort: controlPort,
		dataPort:    dataPort,
		udpPort:     udpPort,
		sessions:    make(map[string]*PeerSession),
		udpSessions: make(map[[8]byte]*PeerSession),
		dialing:     make(map[string]bool),
	}
}

func (m *Manager) ControlPort() int { return m.controlPort }
func (m *Manager) DataPort() int    { return m.dataPort }
func (m *Manager) UDPPort() int     { return m.udpPort }

// Start listens on both the control/input port and the bulk data port until ctx cancels.
func (m *Manager) Start(ctx context.Context) error {
	tlsCfg := m.store.ServerTLSConfig()

	rawCtrl, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", m.controlPort))
	if err != nil {
		return fmt.Errorf("listen control port %d: %w", m.controlPort, err)
	}
	m.controlPort = rawCtrl.Addr().(*net.TCPAddr).Port
	m.ctrlLn = tls.NewListener(rawCtrl, tlsCfg)

	rawData, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", m.dataPort))
	if err != nil {
		_ = m.ctrlLn.Close()
		return fmt.Errorf("listen data port %d: %w", m.dataPort, err)
	}
	m.dataPort = rawData.Addr().(*net.TCPAddr).Port
	m.dataLn = tls.NewListener(rawData, tlsCfg)

	// Bind low-latency encrypted UDP mouse fast-path socket (best-effort; falls back to TCP if unavailable)
	udpConn, uerr := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: m.udpPort})
	if uerr != nil && m.udpPort != 0 {
		udpConn, uerr = net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	}
	if uerr == nil && udpConn != nil {
		m.udpConn = udpConn
		m.udpPort = udpConn.LocalAddr().(*net.UDPAddr).Port
		_ = udpConn.SetReadBuffer(262144)
		_ = udpConn.SetWriteBuffer(262144)
		applyLowLatencyQoS(udpConn)
		go m.udpReadLoop(ctx)
	}

	go m.acceptControlLoop(ctx)
	go m.acceptDataLoop(ctx)

	go func() {
		<-ctx.Done()
		_ = m.ctrlLn.Close()
		_ = m.dataLn.Close()
		if m.udpConn != nil {
			_ = m.udpConn.Close()
		}
		m.mu.Lock()
		for _, s := range m.sessions {
			s.Close()
		}
		m.sessions = make(map[string]*PeerSession)
		m.udpSessions = make(map[[8]byte]*PeerSession)
		m.mu.Unlock()
	}()
	return nil
}

// Session returns an active connected peer session by device ID.
func (m *Manager) Session(deviceID string) (*PeerSession, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[deviceID]
	return s, ok
}

// ConnectedSessions returns all active peer sessions.
func (m *Manager) ConnectedSessions() []*PeerSession {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*PeerSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		out = append(out, s)
	}
	return out
}

// PendingPair returns the active incoming PIN prompt, if any.
func (m *Manager) PendingPair() *IncomingPairRequest {
	m.pairMu.Lock()
	defer m.pairMu.Unlock()
	if m.pendingPair == nil {
		return nil
	}
	cp := *m.pendingPair
	return &cp
}

// CancelPendingPair cancels any displayed incoming pairing code.
func (m *Manager) CancelPendingPair() {
	m.pairMu.Lock()
	cancel := m.pendingCancel
	m.pendingPair = nil
	m.pendingCancel = nil
	m.pairMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if m.cb.OnPairPrompt != nil {
		m.cb.OnPairPrompt(nil)
	}
}

// DisconnectPeer closes an active session (e.g. after unpairing).
func (m *Manager) DisconnectPeer(deviceID string) {
	m.mu.Lock()
	s, ok := m.sessions[deviceID]
	if ok {
		delete(m.sessions, deviceID)
	}
	m.mu.Unlock()
	if ok {
		s.Close()
		if m.cb.OnPeerDisconnected != nil {
			m.cb.OnPeerDisconnected(deviceID)
		}
	}
}

// ConnectTrusted establishes a symmetric TLS 1.3 control/input link to an already-trusted peer.
// If already connected on the same IP, returns nil immediately; if connected on a slower IP and
// upgrading to a faster NIC (e.g. Ethernet/Thunderbolt), seamlessly swaps the session!
func (m *Manager) ConnectTrusted(ctx context.Context, peerID, ip string, controlPort int) error {
	if peerID == "" || ip == "" || controlPort <= 0 {
		return errors.New("invalid peer endpoint")
	}
	if cur, ok := m.Session(peerID); ok && cur.RemoteIP == ip {
		return nil
	}
	trusted, ok := m.store.GetTrustedPeer(peerID)
	if !ok {
		return fmt.Errorf("peer %s is not trusted", peerID)
	}

	m.mu.Lock()
	if m.dialing[peerID] {
		m.mu.Unlock()
		return nil
	}
	m.dialing[peerID] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.dialing, peerID)
		m.mu.Unlock()
	}()

	conn, peerFP, err := m.dialTLS(ctx, ip, controlPort, true)
	if err != nil {
		return err
	}
	if !strings.EqualFold(peerFP, trusted.CertSHA256) {
		_ = conn.Close()
		return fmt.Errorf("certificate fingerprint mismatch for %s", peerID)
	}

	if err := protocol.WriteJSON(conn, protocol.MsgHello, m.buildHello()); err != nil {
		_ = conn.Close()
		return err
	}

	_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	f, err := protocol.ReadFrame(conn)
	if err != nil {
		_ = conn.Close()
		return err
	}
	if f.Type != protocol.MsgHello {
		_ = conn.Close()
		return fmt.Errorf("unexpected handshake frame 0x%x", f.Type)
	}
	var remoteHello protocol.HelloPayload
	if err := protocol.DecodeJSON(f.Payload, &remoteHello); err != nil {
		_ = conn.Close()
		return err
	}
	if remoteHello.DeviceID != peerID {
		_ = conn.Close()
		return fmt.Errorf("peer id mismatch: got %s want %s", remoteHello.DeviceID, peerID)
	}

	ps := m.registerSession(conn, remoteHello, peerFP, ip)
	go m.runSession(ctx, ps)
	return nil
}

// PairClient runs an interactive 6-digit PIN pairing session against an unpaired peer.
// Step 1: DialPair initiates pairing and triggers the remote peer to show a 6-digit PIN.
// Step 2: SubmitPIN sends the PIN proof and persists mutual trust on both devices.
type PairClient struct {
	mgr        *Manager
	conn       *tls.Conn
	peerFP     string
	sessionID  string
	remoteIP   string
	remotePort int
	peerHello  protocol.HelloPayload
}

// StartPairing connects to a discovered/manual peer and asks it to display a 6-digit pairing PIN.
func (m *Manager) StartPairing(ctx context.Context, ip string, controlPort int) (*PairClient, error) {
	conn, peerFP, err := m.dialTLS(ctx, ip, controlPort, true)
	if err != nil {
		return nil, err
	}

	if err := protocol.WriteJSON(conn, protocol.MsgPairRequest, protocol.PairRequestPayload{
		DeviceID: m.store.DeviceID(),
		Name:     m.store.DeviceName(),
		OS:       m.store.OS(),
	}); err != nil {
		_ = conn.Close()
		return nil, err
	}

	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	f, err := protocol.ReadFrame(conn)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if f.Type != protocol.MsgPairChallenge {
		_ = conn.Close()
		return nil, fmt.Errorf("peer rejected pairing request (frame 0x%x)", f.Type)
	}
	var ch protocol.PairChallengePayload
	if err := protocol.DecodeJSON(f.Payload, &ch); err != nil {
		_ = conn.Close()
		return nil, err
	}

	return &PairClient{
		mgr:        m,
		conn:       conn,
		peerFP:     peerFP,
		sessionID:  ch.SessionID,
		remoteIP:   ip,
		remotePort: controlPort,
	}, nil
}

// SubmitPIN completes pairing with the 6-digit PIN displayed on the remote device.
func (pc *PairClient) SubmitPIN(pin string) (identity.TrustedPeer, error) {
	defer pc.conn.Close()
	proof := identity.ComputePairingProof(pin, pc.mgr.store.CertFingerprint(), pc.peerFP)
	if err := protocol.WriteJSON(pc.conn, protocol.MsgPairVerify, protocol.PairVerifyPayload{
		SessionID: pc.sessionID,
		Proof:     proof,
	}); err != nil {
		return identity.TrustedPeer{}, err
	}

	_ = pc.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	f, err := protocol.ReadFrame(pc.conn)
	if err != nil {
		return identity.TrustedPeer{}, err
	}
	if f.Type != protocol.MsgPairResult {
		return identity.TrustedPeer{}, fmt.Errorf("unexpected pair result frame 0x%x", f.Type)
	}
	var res protocol.PairResultPayload
	if err := protocol.DecodeJSON(f.Payload, &res); err != nil {
		return identity.TrustedPeer{}, err
	}
	if !res.Accepted {
		return identity.TrustedPeer{}, fmt.Errorf("配对失败：%s", res.Reason)
	}

	// Read peer Hello so we record its exact DeviceID, Name, OS, DataPort
	f2, err := protocol.ReadFrame(pc.conn)
	if err != nil || f2.Type != protocol.MsgHello {
		return identity.TrustedPeer{}, fmt.Errorf("pairing succeeded but failed reading peer info: %v", err)
	}
	var h protocol.HelloPayload
	if err := protocol.DecodeJSON(f2.Payload, &h); err != nil {
		return identity.TrustedPeer{}, err
	}

	peer := identity.TrustedPeer{
		DeviceID:    h.DeviceID,
		Name:        h.Name,
		OS:          h.OS,
		CertSHA256:  pc.peerFP,
		LastIP:      pc.remoteIP,
		ControlPort: h.ControlPort,
		DataPort:    h.DataPort,
		AddedAt:     time.Now(),
	}
	if err := pc.mgr.store.AddTrusted(peer); err != nil {
		return identity.TrustedPeer{}, err
	}
	return peer, nil
}

// Cancel aborts an in-progress outgoing pairing session.
func (pc *PairClient) Cancel() {
	if pc != nil && pc.conn != nil {
		_ = pc.conn.Close()
	}
}

// DialData opens a dedicated TLS 1.3 bulk data stream to a trusted peer's data port.
func (m *Manager) DialData(ctx context.Context, peerID string) (*tls.Conn, error) {
	ps, ok := m.Session(peerID)
	if !ok {
		return nil, fmt.Errorf("peer %s is not connected", peerID)
	}
	trusted, ok := m.store.GetTrustedPeer(peerID)
	if !ok {
		return nil, fmt.Errorf("peer %s is not trusted", peerID)
	}
	conn, peerFP, err := m.dialTLS(ctx, ps.RemoteIP, ps.DataPort, false)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(peerFP, trusted.CertSHA256) {
		_ = conn.Close()
		return nil, fmt.Errorf("data channel cert fingerprint mismatch for %s", peerID)
	}
	return conn, nil
}

func (m *Manager) dialTLS(ctx context.Context, ip string, port int, lowLatency bool) (*tls.Conn, string, error) {
	dialer := &net.Dialer{Timeout: 6 * time.Second}
	raw, err := dialer.DialContext(ctx, "tcp4", fmt.Sprintf("%s:%d", ip, port))
	if err != nil {
		return nil, "", err
	}
	if tc, ok := raw.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(lowLatency)
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(5 * time.Second)
		if lowLatency {
			applyLowLatencyQoS(tc)
		}
	}
	tlsConn := tls.Client(raw, m.store.ClientTLSConfig())
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, "", err
	}
	state := tlsConn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		_ = tlsConn.Close()
		return nil, "", errors.New("peer presented no TLS certificate")
	}
	fp := identity.CertFingerprintBytes(state.PeerCertificates[0].Raw)
	return tlsConn, fp, nil
}

func (m *Manager) acceptControlLoop(ctx context.Context) {
	for {
		raw, err := m.ctrlLn.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go m.handleIncomingControl(ctx, raw.(*tls.Conn))
	}
}

func (m *Manager) handleIncomingControl(ctx context.Context, conn *tls.Conn) {
	if tc, ok := conn.NetConn().(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetKeepAlive(true)
		applyLowLatencyQoS(tc)
	}
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return
	}
	state := conn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		_ = conn.Close()
		return
	}
	peerFP := identity.CertFingerprintBytes(state.PeerCertificates[0].Raw)
	remoteIP, _, _ := net.SplitHostPort(conn.RemoteAddr().String())

	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	f, err := protocol.ReadFrame(conn)
	if err != nil {
		_ = conn.Close()
		return
	}

	switch f.Type {
	case protocol.MsgHello:
		var remoteHello protocol.HelloPayload
		if err := protocol.DecodeJSON(f.Payload, &remoteHello); err != nil {
			_ = conn.Close()
			return
		}
		if !m.store.IsTrusted(remoteHello.DeviceID, peerFP) {
			_ = conn.Close()
			return
		}
		if err := protocol.WriteJSON(conn, protocol.MsgHello, m.buildHello()); err != nil {
			_ = conn.Close()
			return
		}
		ps := m.registerSession(conn, remoteHello, peerFP, remoteIP)
		m.runSession(ctx, ps)

	case protocol.MsgPairRequest:
		var req protocol.PairRequestPayload
		if err := protocol.DecodeJSON(f.Payload, &req); err != nil {
			_ = conn.Close()
			return
		}
		m.handleIncomingPair(ctx, conn, req, peerFP, remoteIP)

	default:
		_ = conn.Close()
	}
}

func (m *Manager) handleIncomingPair(ctx context.Context, conn *tls.Conn, req protocol.PairRequestPayload, peerFP, remoteIP string) {
	defer conn.Close()

	pin, err := identity.GeneratePIN()
	if err != nil {
		return
	}
	var sidBytes [8]byte
	_, _ = rand.Read(sidBytes[:])
	sessionID := hex.EncodeToString(sidBytes[:])

	pairCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	prompt := &IncomingPairRequest{
		SessionID:  sessionID,
		DeviceID:   req.DeviceID,
		Name:       req.Name,
		OS:         req.OS,
		CertSHA256: peerFP,
		PIN:        pin,
		CreatedAt:  time.Now(),
	}

	m.pairMu.Lock()
	if m.pendingCancel != nil {
		m.pendingCancel()
	}
	m.pendingPair = prompt
	m.pendingCancel = cancel
	m.pairMu.Unlock()

	if m.cb.OnPairPrompt != nil {
		cp := *prompt
		m.cb.OnPairPrompt(&cp)
	}

	defer func() {
		m.pairMu.Lock()
		if m.pendingPair != nil && m.pendingPair.SessionID == sessionID {
			m.pendingPair = nil
			m.pendingCancel = nil
		}
		m.pairMu.Unlock()
		if m.cb.OnPairPrompt != nil {
			m.cb.OnPairPrompt(nil)
		}
	}()

	if err := protocol.WriteJSON(conn, protocol.MsgPairChallenge, protocol.PairChallengePayload{
		SessionID: sessionID,
		Name:      m.store.DeviceName(),
	}); err != nil {
		return
	}

	go func() {
		<-pairCtx.Done()
		_ = conn.SetReadDeadline(time.Now())
	}()

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Minute))
	f, err := protocol.ReadFrame(conn)
	if err != nil || f.Type != protocol.MsgPairVerify {
		return
	}
	var verify protocol.PairVerifyPayload
	if err := protocol.DecodeJSON(f.Payload, &verify); err != nil {
		return
	}
	expected := identity.ComputePairingProof(pin, m.store.CertFingerprint(), peerFP)
	if verify.SessionID != sessionID || !strings.EqualFold(verify.Proof, expected) {
		_ = protocol.WriteJSON(conn, protocol.MsgPairResult, protocol.PairResultPayload{
			Accepted: false,
			Reason:   "配对码不正确",
		})
		return
	}

	peer := identity.TrustedPeer{
		DeviceID:   req.DeviceID,
		Name:       req.Name,
		OS:         req.OS,
		CertSHA256: peerFP,
		LastIP:     remoteIP,
		AddedAt:    time.Now(),
	}
	if err := m.store.AddTrusted(peer); err != nil {
		_ = protocol.WriteJSON(conn, protocol.MsgPairResult, protocol.PairResultPayload{
			Accepted: false,
			Reason:   err.Error(),
		})
		return
	}

	_ = protocol.WriteJSON(conn, protocol.MsgPairResult, protocol.PairResultPayload{Accepted: true})
	_ = protocol.WriteJSON(conn, protocol.MsgHello, m.buildHello())
}

func (m *Manager) acceptDataLoop(ctx context.Context) {
	for {
		raw, err := m.dataLn.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go m.handleIncomingData(ctx, raw.(*tls.Conn))
	}
}

func (m *Manager) handleIncomingData(ctx context.Context, conn *tls.Conn) {
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return
	}
	state := conn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		_ = conn.Close()
		return
	}
	peerFP := identity.CertFingerprintBytes(state.PeerCertificates[0].Raw)
	peer, ok := m.store.IsCertTrusted(peerFP)
	if !ok {
		_ = conn.Close()
		return
	}
	if m.cb.OnDataStream != nil {
		m.cb.OnDataStream(peer, conn)
	} else {
		_ = conn.Close()
	}
}

func (m *Manager) registerSession(conn *tls.Conn, h protocol.HelloPayload, fp, ip string) *PeerSession {
	ps := &PeerSession{
		DeviceID:    h.DeviceID,
		Name:        h.Name,
		OS:          h.OS,
		CertSHA256:  fp,
		RemoteIP:    ip,
		DataPort:    h.DataPort,
		ControlPort: h.ControlPort,
		UDPPort:     h.UDPPort,
		ScreenW:     h.ScreenW,
		ScreenH:     h.ScreenH,
		mgr:         m,
		conn:        conn,
		closed:      make(chan struct{}),
	}
	m.initUDPFastPath(ps, conn, ip, h.UDPPort)
	m.store.UpdatePeerEndpoint(h.DeviceID, h.Name, h.OS, ip, h.ControlPort, h.DataPort)

	m.mu.Lock()
	if old, exists := m.sessions[h.DeviceID]; exists {
		if old.udpAEAD != nil {
			delete(m.udpSessions, old.udpTag)
		}
		old.Close()
	}
	m.sessions[h.DeviceID] = ps
	if ps.udpAEAD != nil {
		m.udpSessions[ps.udpTag] = ps
	}
	m.mu.Unlock()

	if m.cb.OnPeerConnected != nil {
		m.cb.OnPeerConnected(ps)
	}
	return ps
}

func (m *Manager) runSession(ctx context.Context, ps *PeerSession) {
	defer func() {
		ps.Close()
		m.mu.Lock()
		if ps.udpAEAD != nil && m.udpSessions[ps.udpTag] == ps {
			delete(m.udpSessions, ps.udpTag)
		}
		isCurrent := m.sessions[ps.DeviceID] == ps
		if isCurrent {
			delete(m.sessions, ps.DeviceID)
		}
		m.mu.Unlock()
		if isCurrent && m.cb.OnPeerDisconnected != nil {
			m.cb.OnPeerDisconnected(ps.DeviceID)
		}
	}()

	// Kick off immediate UDP fast-path discovery probe (plus quick retry after 250ms for Wi-Fi ARP warmup)
	if ps.udpAEAD != nil {
		_ = ps.sendUDPPing()
		go func() {
			select {
			case <-ctx.Done():
				return
			case <-ps.closed:
				return
			case <-time.After(250 * time.Millisecond):
				if !ps.udpActive.Load() {
					_ = ps.sendUDPPing()
				}
			}
		}()
	}

	// Heartbeat & live RTT measurement goroutine (TCP + UDP fast-path keepalive)
	go func() {
		sendTCPPing := func() error {
			var ts [8]byte
			binary.BigEndian.PutUint64(ts[:], uint64(time.Now().UnixNano()))
			return ps.SendFrame(protocol.MsgPing, ts[:])
		}
		_ = sendTCPPing()

		ticker := time.NewTicker(pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ps.closed:
				return
			case <-ticker.C:
				if err := sendTCPPing(); err != nil {
					ps.Close()
					return
				}
				if ps.udpAEAD != nil {
					_ = ps.sendUDPPing()
					if ps.udpActive.Load() {
						lastPong := ps.lastUDPPongNano.Load()
						if lastPong > 0 && time.Since(time.Unix(0, lastPong)) > 8*time.Second {
							ps.udpActive.Store(false)
							if m.cb.OnSessionStats != nil {
								m.cb.OnSessionStats(ps)
							}
						}
					}
				}
			}
		}
	}()

	for {
		_ = ps.conn.SetReadDeadline(time.Now().Add(readTimeout))
		frame, err := protocol.ReadFrame(ps.conn)
		if err != nil {
			return
		}
		if frame.Type == protocol.MsgPing {
			_ = ps.SendFrame(protocol.MsgPong, frame.Payload)
			continue
		}
		if frame.Type == protocol.MsgPong {
			if len(frame.Payload) == 8 {
				sentNano := int64(binary.BigEndian.Uint64(frame.Payload))
				rttUs := (time.Now().UnixNano() - sentNano) / 1000
				if rttUs > 0 && rttUs < 5_000_000 {
					prev := ps.tcpRTTMicros.Load()
					if prev <= 0 {
						ps.tcpRTTMicros.Store(rttUs)
					} else {
						ps.tcpRTTMicros.Store((prev*7 + rttUs*3) / 10)
					}
				}
			}
			continue
		}
		if m.cb.OnFrame != nil {
			m.cb.OnFrame(ps, frame)
		}
	}
}

func (m *Manager) buildHello() protocol.HelloPayload {
	w, h := 1920, 1080
	if m.cb.ScreenSize != nil {
		if sw, sh := m.cb.ScreenSize(); sw > 0 && sh > 0 {
			w, h = sw, sh
		}
	}
	return protocol.HelloPayload{
		ProtoVer:    protocol.ProtoVersion,
		DeviceID:    m.store.DeviceID(),
		Name:        m.store.DeviceName(),
		OS:          m.store.OS(),
		ScreenW:     w,
		ScreenH:     h,
		ControlPort: m.controlPort,
		DataPort:    m.dataPort,
		UDPPort:     m.udpPort,
	}
}
