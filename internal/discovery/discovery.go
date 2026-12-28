package discovery

import (
	"context"
	"encoding/json"
	"net"
	"sort"
	"sync"
	"time"
)

const (
	DefaultDiscoveryPort = 41890
	beaconMagic          = "GLIDELINK1"
	peerTTL              = 12 * time.Second
	broadcastInterval    = 2 * time.Second
)

// PeerInfo describes a GlideLink peer discovered on the local Wi-Fi/LAN.
type PeerInfo struct {
	DeviceID    string    `json:"deviceId"`
	Name        string    `json:"name"`
	OS          string    `json:"os"`
	IP          string    `json:"ip"`
	ControlPort int       `json:"controlPort"`
	DataPort    int       `json:"dataPort"`
	CertSHA256  string    `json:"certSha256"`
	ScreenW     int       `json:"screenW"`
	ScreenH     int       `json:"screenH"`
	LastSeen    time.Time `json:"lastSeen"`
}

type beaconPacket struct {
	Magic       string `json:"m"`
	DeviceID    string `json:"id"`
	Name        string `json:"name"`
	OS          string `json:"os"`
	ControlPort int    `json:"cp"`
	DataPort    int    `json:"dp"`
	CertSHA256  string `json:"fp"`
	ScreenW     int    `json:"sw"`
	ScreenH     int    `json:"sh"`
}

// Config configures the LAN discovery service.
type Config struct {
	Port        int
	DeviceID    string
	Name        string
	OS          string
	ControlPort int
	DataPort    int
	CertSHA256  string
	ScreenSize  func() (int, int)
	OnChange    func([]PeerInfo)
}

// Service performs zero-config symmetric LAN discovery using UDP broadcast + multicast fallback.
type Service struct {
	cfg   Config
	mu    sync.RWMutex
	peers map[string]PeerInfo
	conn  *net.UDPConn
}

// New creates a new LAN discovery service.
func New(cfg Config) *Service {
	if cfg.Port == 0 {
		cfg.Port = DefaultDiscoveryPort
	}
	return &Service{
		cfg:   cfg,
		peers: make(map[string]PeerInfo),
	}
}

// Start begins broadcasting and listening for peers until ctx is cancelled.
func (s *Service) Start(ctx context.Context) error {
	addr := &net.UDPAddr{IP: net.IPv4zero, Port: s.cfg.Port}
	conn, err := listenReuseUDP(addr)
	if err != nil {
		// Fall back to ephemeral port if another process bound 41890 (still can broadcast)
		conn, err = net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
		if err != nil {
			return err
		}
	}
	s.conn = conn

	go s.readLoop(ctx, conn)
	go s.broadcastLoop(ctx)
	go s.pruneLoop(ctx)

	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()
	return nil
}

// Peers returns a sorted snapshot of active discovered peers.
func (s *Service) Peers() []PeerInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]PeerInfo, 0, len(s.peers))
	for _, p := range s.peers {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].DeviceID < out[j].DeviceID
	})
	return out
}

// InjectPeer adds or refreshes a peer manually (e.g., from a direct incoming connection or manual IP).
func (s *Service) InjectPeer(p PeerInfo) {
	if p.DeviceID == "" || p.DeviceID == s.cfg.DeviceID {
		return
	}
	p.LastSeen = time.Now()
	s.mu.Lock()
	prev, exists := s.peers[p.DeviceID]
	changed := !exists || prev.IP != p.IP || prev.Name != p.Name || prev.ControlPort != p.ControlPort || prev.CertSHA256 != p.CertSHA256
	s.peers[p.DeviceID] = p
	s.mu.Unlock()
	if changed && s.cfg.OnChange != nil {
		s.cfg.OnChange(s.Peers())
	}
}

func (s *Service) encodeBeacon() ([]byte, error) {
	w, h := 1920, 1080
	if s.cfg.ScreenSize != nil {
		if sw, sh := s.cfg.ScreenSize(); sw > 0 && sh > 0 {
			w, h = sw, sh
		}
	}
	pkt := beaconPacket{
		Magic:       beaconMagic,
		DeviceID:    s.cfg.DeviceID,
		Name:        s.cfg.Name,
		OS:          s.cfg.OS,
		ControlPort: s.cfg.ControlPort,
		DataPort:    s.cfg.DataPort,
		CertSHA256:  s.cfg.CertSHA256,
		ScreenW:     w,
		ScreenH:     h,
	}
	return json.Marshal(pkt)
}

func (s *Service) handlePacket(data []byte, srcIP string) {
	var pkt beaconPacket
	if err := json.Unmarshal(data, &pkt); err != nil {
		return
	}
	if pkt.Magic != beaconMagic || pkt.DeviceID == "" || pkt.DeviceID == s.cfg.DeviceID {
		return
	}
	s.InjectPeer(PeerInfo{
		DeviceID:    pkt.DeviceID,
		Name:        pkt.Name,
		OS:          pkt.OS,
		IP:          srcIP,
		ControlPort: pkt.ControlPort,
		DataPort:    pkt.DataPort,
		CertSHA256:  pkt.CertSHA256,
		ScreenW:     pkt.ScreenW,
		ScreenH:     pkt.ScreenH,
		LastSeen:    time.Now(),
	})
}

func (s *Service) readLoop(ctx context.Context, conn *net.UDPConn) {
	buf := make([]byte, 4096)
	for {
		n, remote, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if remote == nil || remote.IP == nil {
			continue
		}
		s.handlePacket(buf[:n], remote.IP.String())
	}
}

func (s *Service) broadcastLoop(ctx context.Context) {
	sendOnce := func() {
		payload, err := s.encodeBeacon()
		if err != nil {
			return
		}
		targets := broadcastTargets(s.cfg.Port)
		for _, target := range targets {
			c, err := net.DialUDP("udp4", nil, target)
			if err != nil {
				continue
			}
			_, _ = c.Write(payload)
			_ = c.Close()
		}
	}

	sendOnce()
	ticker := time.NewTicker(broadcastInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sendOnce()
		}
	}
}

func (s *Service) pruneLoop(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := time.Now()
			changed := false
			s.mu.Lock()
			for id, p := range s.peers {
				if now.Sub(p.LastSeen) > peerTTL {
					delete(s.peers, id)
					changed = true
				}
			}
			s.mu.Unlock()
			if changed && s.cfg.OnChange != nil {
				s.cfg.OnChange(s.Peers())
			}
		}
	}
}

func broadcastTargets(port int) []*net.UDPAddr {
	seen := map[string]struct{}{}
	var out []*net.UDPAddr
	add := func(ip net.IP) {
		if ip == nil {
			return
		}
		k := ip.String()
		if _, ok := seen[k]; ok {
			return
		}
		seen[k] = struct{}{}
		out = append(out, &net.UDPAddr{IP: ip, Port: port})
	}

	// Global broadcast + per-interface directed subnet broadcasts (important for macOS/Windows Wi-Fi!)
	add(net.IPv4bcast)
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				ipNet, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				ip4 := ipNet.IP.To4()
				if ip4 == nil || len(ipNet.Mask) != 4 {
					continue
				}
				bcast := make(net.IP, 4)
				for i := 0; i < 4; i++ {
					bcast[i] = ip4[i] | ^ipNet.Mask[i]
				}
				add(bcast)
			}
		}
	}
	return out
}

// LocalIPv4 returns the best non-loopback LAN IPv4 address for display in the UI.
func LocalIPv4() string {
	conn, err := net.Dial("udp4", "8.8.8.8:80")
	if err == nil {
		defer conn.Close()
		if ua, ok := conn.LocalAddr().(*net.UDPAddr); ok && ua.IP != nil {
			return ua.IP.String()
		}
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return "127.0.0.1"
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok {
				if ip4 := ipNet.IP.To4(); ip4 != nil {
					return ip4.String()
				}
			}
		}
	}
	return "127.0.0.1"
}
