package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strings"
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
	IPs         []string  `json:"ips,omitempty"`
	ControlPort int       `json:"controlPort"`
	DataPort    int       `json:"dataPort"`
	CertSHA256  string    `json:"certSha256"`
	ScreenW     int       `json:"screenW"`
	ScreenH     int       `json:"screenH"`
	LastSeen    time.Time `json:"lastSeen"`
}

type beaconPacket struct {
	Magic       string   `json:"m"`
	DeviceID    string   `json:"id"`
	Name        string   `json:"name"`
	OS          string   `json:"os"`
	IPs         []string `json:"ips,omitempty"`
	ControlPort int      `json:"cp"`
	DataPort    int      `json:"dp"`
	CertSHA256  string   `json:"fp"`
	ScreenW     int      `json:"sw"`
	ScreenH     int      `json:"sh"`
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
	mergedIPs := mergeUniqueIPs(p.IP, p.IPs, prev.IPs)
	p.IPs = mergedIPs
	changed := !exists || prev.IP != p.IP || len(prev.IPs) != len(p.IPs) || prev.Name != p.Name || prev.ControlPort != p.ControlPort || prev.CertSHA256 != p.CertSHA256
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
		IPs:         LocalIPv4s(),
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
		IPs:         mergeUniqueIPs(srcIP, pkt.IPs, nil),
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

// LocalIPv4s returns all active real-interface LAN IPv4 addresses sorted with lowest-latency
// wired/Thunderbolt interfaces first, skipping VPN/VM/virtual adapters.
func LocalIPv4s() []string {
	type cand struct {
		ip   string
		prio int
	}
	var cands []cand
	seen := map[string]struct{}{}
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			if isVirtualInterface(iface.Name) {
				continue
			}
			prio := interfacePriority(iface.Name)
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
				if ip4 == nil || ip4.IsLoopback() || isVPNIP(ip4) {
					continue
				}
				s := ip4.String()
				if _, dup := seen[s]; dup {
					continue
				}
				seen[s] = struct{}{}
				p := prio
				// Link-local 169.254.x.x on Thunderbolt Bridge / direct Ethernet is a direct peer link!
				if ip4[0] == 169 && ip4[1] == 254 {
					p += 2
				}
				cands = append(cands, cand{ip: s, prio: p})
			}
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].prio != cands[j].prio {
			return cands[i].prio > cands[j].prio
		}
		return cands[i].ip < cands[j].ip
	})
	out := make([]string, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.ip)
	}
	return out
}

// PickFastestIP probes candidate peer IPs in parallel over TCP and returns the lowest-RTT reachable IP.
// Allows automatic upgrade to Thunderbolt Bridge / Ethernet when multiple links exist alongside Wi-Fi.
func PickFastestIP(ctx context.Context, ips []string, port int) (string, time.Duration, bool) {
	if len(ips) == 0 || port <= 0 {
		return "", 0, false
	}
	type result struct {
		ip  string
		rtt time.Duration
		ok  bool
	}
	pctx, cancel := context.WithTimeout(ctx, 450*time.Millisecond)
	defer cancel()

	ch := make(chan result, len(ips))
	for _, ip := range ips {
		ip := strings.TrimSpace(ip)
		if ip == "" {
			ch <- result{}
			continue
		}
		go func(target string) {
			d := net.Dialer{Timeout: 400 * time.Millisecond}
			t0 := time.Now()
			c, err := d.DialContext(pctx, "tcp4", fmt.Sprintf("%s:%d", target, port))
			if err != nil {
				ch <- result{}
				return
			}
			rtt := time.Since(t0)
			_ = c.Close()
			ch <- result{ip: target, rtt: rtt, ok: true}
		}(ip)
	}

	var bestIP string
	var bestRTT time.Duration
	found := false
	for i := 0; i < len(ips); i++ {
		r := <-ch
		if r.ok && (!found || r.rtt < bestRTT) {
			bestIP = r.ip
			bestRTT = r.rtt
			found = true
		}
	}
	return bestIP, bestRTT, found
}

func isVirtualInterface(name string) bool {
	n := strings.ToLower(name)
	for _, kw := range []string{
		"utun", "awdl", "llw", "anpi", "ap1", "tailscale", "tun", "tap",
		"vmware", "vmnet", "virtualbox", "vbox", "docker", "vethernet",
		"hyper-v", "wsl", "zerotier", "wireguard", "wintun", "hamachi",
		"wi-fi direct", "bluetooth",
	} {
		if strings.Contains(n, kw) {
			return true
		}
	}
	return false
}

func interfacePriority(name string) int {
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "bridge") || strings.Contains(n, "thunderbolt") || strings.Contains(n, "usb4"):
		return 30
	case strings.Contains(n, "eth") || strings.Contains(n, "以太网") || strings.Contains(n, "lan") || strings.Contains(n, "usb"):
		return 20
	case strings.Contains(n, "wlan") || strings.Contains(n, "wi-fi") || n == "en0":
		return 10
	default:
		return 15
	}
}

func isVPNIP(ip4 net.IP) bool {
	// Skip Tailscale / CGNAT 100.64.0.0/10 and benchmark/VPN synthetic subnets
	return ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
}

func mergeUniqueIPs(primary string, a, b []string) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		ip4 := net.ParseIP(s).To4()
		if ip4 == nil || ip4.IsLoopback() || isVPNIP(ip4) {
			return
		}
		k := ip4.String()
		if _, ok := seen[k]; ok {
			return
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	add(primary)
	for _, s := range a {
		add(s)
	}
	for _, s := range b {
		add(s)
	}
	return out
}

// LocalIPv4 returns the best non-loopback LAN IPv4 address for display in the UI.
func LocalIPv4() string {
	conn, err := net.Dial("udp4", "8.8.8.8:80")
	if err == nil {
		defer conn.Close()
		if ua, ok := conn.LocalAddr().(*net.UDPAddr); ok && ua.IP != nil {
			if ip4 := ua.IP.To4(); ip4 != nil && !isVPNIP(ip4) {
				return ip4.String()
			}
		}
	}
	if ips := LocalIPv4s(); len(ips) > 0 {
		return ips[0]
	}
	return "127.0.0.1"
}
