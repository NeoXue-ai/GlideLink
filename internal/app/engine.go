package app

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/NeoXue-ai/GlideLink/internal/autostart"
	"github.com/NeoXue-ai/GlideLink/internal/clipboard"
	"github.com/NeoXue-ai/GlideLink/internal/discovery"
	"github.com/NeoXue-ai/GlideLink/internal/identity"
	"github.com/NeoXue-ai/GlideLink/internal/platform"
	"github.com/NeoXue-ai/GlideLink/internal/protocol"
	"github.com/NeoXue-ai/GlideLink/internal/topology"
	"github.com/NeoXue-ai/GlideLink/internal/transfer"
	"github.com/NeoXue-ai/GlideLink/internal/transport"
)

// PeerView combines discovered, trusted, and live session information for the UI.
type PeerView struct {
	DeviceID    string        `json:"deviceId"`
	Name        string        `json:"name"`
	OS          string        `json:"os"`
	IP          string        `json:"ip"`
	ControlPort int           `json:"controlPort"`
	DataPort    int           `json:"dataPort"`
	CertSHA256  string        `json:"certSha256"`
	Trusted     bool          `json:"trusted"`
	Connected   bool          `json:"connected"`
	Discovered  bool          `json:"discovered"`
	UDPActive   bool          `json:"udpActive"`
	LatencyMs   float64       `json:"latencyMs,omitempty"`
	LinkedEdge  identity.Edge `json:"linkedEdge,omitempty"`
}

// StateSnapshot is pushed to the embedded UI over SSE on every state change.
type StateSnapshot struct {
	SelfID       string                         `json:"selfId"`
	SelfName     string                         `json:"selfName"`
	SelfOS       string                         `json:"selfOs"`
	SelfIP       string                         `json:"selfIp"`
	ControlPort  int                            `json:"controlPort"`
	DataPort     int                            `json:"dataPort"`
	CertShort    string                         `json:"certShort"`
	Paused       bool                           `json:"paused"`
	Settings     identity.Settings              `json:"settings"`
	Permissions  platform.PermissionStatus      `json:"permissions"`
	Topology     topology.StateSnapshot         `json:"topology"`
	Peers        []PeerView                     `json:"peers"`
	Transfers    []transfer.Progress            `json:"transfers"`
	IncomingPair *transport.IncomingPairRequest `json:"incomingPair,omitempty"`
}

// Config configures an Engine instance.
type Config struct {
	DataDir       string
	DiscoveryPort int
	ControlPort   int
	DataPort      int
	DisableMDNS   bool // useful in isolated tests
	Driver        platform.Driver
}

// Engine is the symmetric P2P GlideLink runtime orchestrator.
type Engine struct {
	cfg       Config
	store     *identity.Store
	discovery *discovery.Service
	transport *transport.Manager
	topo      *topology.StateMachine
	clipGuard *clipboard.Guard
	tracker   *transfer.Tracker
	driver    platform.Driver

	ctx    context.Context
	cancel context.CancelFunc

	mu          sync.RWMutex
	paused      bool
	subscribers map[chan StateSnapshot]struct{}
	broadcastCh chan struct{}

	// pending incoming transfer offers (offer arrives on Channel 1, bulk stream arrives on Channel 2)
	offerMu sync.Mutex
	offers  map[string]protocol.TransferOfferPayload

	// active outgoing interactive pairing session (initiated from UI)
	pairOutMu sync.Mutex
	pairOut   *transport.PairClient

	// track keys actually pressed by remote so we only release held keys on edge exit (no spurious Alt/Win taps!)
	remoteKeyMu   sync.Mutex
	remoteHeldKey map[uint16]bool

	// non-blocking coalescing outbound input pipeline so OS hooks NEVER block on TCP/TLS I/O or OS queries
	inputMu         sync.Mutex
	scaleX          float64
	scaleY          float64
	pendingDX       float64
	pendingDY       float64
	hasPendingM     bool
	moveEpoch       uint16
	moveSeq         uint32
	cumX            int32
	cumY            int32
	lastOutNormPos  float32
	inputWake       chan struct{}
	inputEvents     chan outboundInput

	// receiver-side idempotent cumulative cursor sync (shared by UDP fast-path & TCP pre-click sync)
	recvMoveMu  sync.Mutex
	recvActive  bool
	recvPeer    string
	recvEpoch   uint16
	recvMoveSeq uint32
	recvCumX    int32
	recvCumY    int32

	// multi-NIC link upgrade probe throttling
	probeMu       sync.Mutex
	lastLinkProbe map[string]time.Time

	// dual-screen edge drag FX sync state (30Hz throttle for continuous cursor tracking, immediate on phase change)
	fxMu        sync.Mutex
	lastFXEdge  identity.Edge
	lastFXPhase string
	lastFXPeer  string
	lastFXSent  time.Time
}

type outboundInput struct {
	msgType uint8
	payload []byte
}

// New constructs a new GlideLink Engine.
func New(cfg Config) (*Engine, error) {
	if cfg.DataDir == "" {
		dir, err := identity.DefaultDataDir()
		if err != nil {
			return nil, err
		}
		cfg.DataDir = dir
	}
	store, err := identity.LoadOrCreate(cfg.DataDir)
	if err != nil {
		return nil, err
	}

	e := &Engine{
		cfg:           cfg,
		store:         store,
		clipGuard:     clipboard.NewGuard(),
		driver:        cfg.Driver,
		subscribers:   make(map[chan StateSnapshot]struct{}),
		broadcastCh:   make(chan struct{}, 1),
		offers:        make(map[string]protocol.TransferOfferPayload),
		remoteHeldKey: make(map[uint16]bool),
		lastLinkProbe: make(map[string]time.Time),
		scaleX:        1.0,
		scaleY:        1.0,
		inputWake:     make(chan struct{}, 1),
		inputEvents:   make(chan outboundInput, 256),
	}

	e.topo = topology.New(func(snap topology.StateSnapshot) {
		e.broadcastState()
	})
	e.tracker = transfer.NewTracker(func(p transfer.Progress) {
		e.driver.UpdateTrayStatus(len(e.transport.ConnectedSessions()), e.tracker.Recent())
		e.broadcastState()
	})

	e.transport = transport.NewManager(store, cfg.ControlPort, cfg.DataPort, transport.Callbacks{
		ScreenSize:         e.driver.ScreenSize,
		OnPeerConnected:    e.onPeerConnected,
		OnPeerDisconnected: e.onPeerDisconnected,
		OnFrame:            e.onFrame,
		OnUDPMouseSync:     e.applyRemoteMouseSync,
		OnSessionStats:     func(ps *transport.PeerSession) { e.broadcastState() },
		OnPairPrompt:       e.onPairPrompt,
		OnDataStream:       e.onDataStream,
	})

	discPort := cfg.DiscoveryPort
	if discPort == 0 && !cfg.DisableMDNS {
		discPort = discovery.DefaultDiscoveryPort
	}
	e.discovery = discovery.New(discovery.Config{
		Port:        discPort,
		DeviceID:    store.DeviceID(),
		Name:        store.DeviceName(),
		OS:          store.OS(),
		ControlPort: cfg.ControlPort,
		DataPort:    cfg.DataPort,
		CertSHA256:  store.CertFingerprint(),
		ScreenSize:  e.driver.ScreenSize,
		OnChange:    e.onPeersDiscovered,
	})

	return e, nil
}

// Start launches TLS listeners, LAN discovery, reconnection loop, and OS platform hooks.
func (e *Engine) Start(ctx context.Context, uiURL string) error {
	e.ctx, e.cancel = context.WithCancel(ctx)

	if err := e.transport.Start(e.ctx); err != nil {
		return err
	}

	// Update discovery ports with actual bound ports (critical when ephemeral ports are used)
	e.discovery = discovery.New(discovery.Config{
		Port:        e.cfg.DiscoveryPort,
		DeviceID:    e.store.DeviceID(),
		Name:        e.store.DeviceName(),
		OS:          e.store.OS(),
		ControlPort: e.transport.ControlPort(),
		DataPort:    e.transport.DataPort(),
		CertSHA256:  e.store.CertFingerprint(),
		ScreenSize:  e.driver.ScreenSize,
		OnChange:    e.onPeersDiscovered,
	})
	if !e.cfg.DisableMDNS {
		if err := e.discovery.Start(e.ctx); err != nil {
			log.Printf("[discovery] warning: %v", err)
		}
	}

	if err := e.driver.Start(uiURL, platform.Callbacks{
		OnEdgeHit:             e.handleLocalEdgeHit,
		OnEdgeFilesDropped:    e.handleLocalEdgeDrop,
		OnLocalEdgeDragFX:     e.handleLocalEdgeDragFX,
		OnCapturedMouseRel:    e.handleCapturedMouseRel,
		OnCapturedMouseButton: e.handleCapturedMouseButton,
		OnCapturedMouseWheel:  e.handleCapturedMouseWheel,
		OnCapturedKey:         e.handleCapturedKey,
		OnEmergencyEscape:     e.handleEmergencyEscape,
		OnPhysicalActivity:    e.handleLocalPhysicalActivity,
		OnClipboardChanged:    e.handleLocalClipboardChanged,
		OnQuitRequested:       func() { e.Stop() },
	}); err != nil {
		return err
	}

	e.syncDriverLinkedEdges()
	e.pruneClipboardCache()
	log.Printf("[main] engine ready (device=%q id=%s ctrl=%d data=%d accessibility=%v)",
		e.store.DeviceName(), e.store.DeviceID()[:8], e.transport.ControlPort(), e.transport.DataPort(),
		e.driver.CheckPermissions().AccessibilityGranted)
	go e.broadcastLoop(e.ctx)
	go e.inputSenderLoop(e.ctx)
	go e.reconnectLoop(e.ctx)
	return nil
}

func (e *Engine) pruneClipboardCache() {
	cacheDir := filepath.Join(e.store.Dir(), "clipboard-cache")
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	for _, ent := range entries {
		if info, err := ent.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(filepath.Join(cacheDir, ent.Name()))
		}
	}
}

// Stop shuts down the engine and OS driver cleanly.
func (e *Engine) Stop() {
	if e.cancel != nil {
		e.cancel()
	}
	e.driver.SetRemoteCapture(false)
	e.driver.SetControlledByRemote(false)
	e.driver.Stop()
}

func (e *Engine) Store() *identity.Store          { return e.store }
func (e *Engine) Transport() *transport.Manager   { return e.transport }
func (e *Engine) Driver() platform.Driver         { return e.driver }
func (e *Engine) ControlPort() int                { return e.transport.ControlPort() }
func (e *Engine) DataPort() int                   { return e.transport.DataPort() }

// Subscribe registers an SSE subscriber channel for live StateSnapshot pushes.
func (e *Engine) Subscribe() chan StateSnapshot {
	ch := make(chan StateSnapshot, 16)
	e.mu.Lock()
	e.subscribers[ch] = struct{}{}
	e.mu.Unlock()
	return ch
}

// Unsubscribe removes an SSE subscriber channel.
func (e *Engine) Unsubscribe(ch chan StateSnapshot) {
	e.mu.Lock()
	delete(e.subscribers, ch)
	e.mu.Unlock()
	close(ch)
}

func (e *Engine) broadcastState() {
	select {
	case e.broadcastCh <- struct{}{}:
	default:
	}
}

func (e *Engine) broadcastLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.broadcastCh:
			e.mu.RLock()
			hasSubs := len(e.subscribers) > 0
			e.mu.RUnlock()
			if !hasSubs {
				continue
			}
			snap := e.Snapshot()
			e.mu.RLock()
			for ch := range e.subscribers {
				select {
				case ch <- snap:
				default:
					select {
					case <-ch:
					default:
					}
					select {
					case ch <- snap:
					default:
					}
				}
			}
			e.mu.RUnlock()
		}
	}
}

// Snapshot builds a complete UI state view.
func (e *Engine) Snapshot() StateSnapshot {
	settings := e.store.Settings()
	settings.AutoStart = autostart.IsEnabled()

	discovered := e.discovery.Peers()
	trusted := e.store.TrustedPeers()
	sessions := e.transport.ConnectedSessions()

	peerMap := make(map[string]*PeerView)
	for _, dp := range discovered {
		peerMap[dp.DeviceID] = &PeerView{
			DeviceID:    dp.DeviceID,
			Name:        dp.Name,
			OS:          dp.OS,
			IP:          dp.IP,
			ControlPort: dp.ControlPort,
			DataPort:    dp.DataPort,
			CertSHA256:  dp.CertSHA256,
			Discovered:  true,
		}
	}
	for _, tp := range trusted {
		pv, ok := peerMap[tp.DeviceID]
		if !ok {
			pv = &PeerView{
				DeviceID:    tp.DeviceID,
				Name:        tp.Name,
				OS:          tp.OS,
				IP:          tp.LastIP,
				ControlPort: tp.ControlPort,
				DataPort:    tp.DataPort,
				CertSHA256:  tp.CertSHA256,
			}
			peerMap[tp.DeviceID] = pv
		}
		pv.Trusted = true
		if pv.Name == "" {
			pv.Name = tp.Name
		}
		if pv.OS == "" {
			pv.OS = tp.OS
		}
	}
	for _, s := range sessions {
		pv, ok := peerMap[s.DeviceID]
		if !ok {
			pv = &PeerView{
				DeviceID:    s.DeviceID,
				Name:        s.Name,
				OS:          s.OS,
				IP:          s.RemoteIP,
				ControlPort: s.ControlPort,
				DataPort:    s.DataPort,
				CertSHA256:  s.CertSHA256,
				Trusted:     true,
			}
			peerMap[s.DeviceID] = pv
		}
		pv.Connected = true
		pv.IP = s.RemoteIP
		pv.Name = s.Name
		pv.OS = s.OS
		pv.UDPActive = s.UDPActive()
		pv.LatencyMs = s.LatencyMs()
	}
	for edge, pid := range settings.EdgeLinks {
		if pv, ok := peerMap[pid]; ok {
			pv.LinkedEdge = edge
		}
	}

	peers := make([]PeerView, 0, len(peerMap))
	for _, pv := range peerMap {
		peers = append(peers, *pv)
	}
	sort.Slice(peers, func(i, j int) bool {
		if peers[i].Connected != peers[j].Connected {
			return peers[i].Connected
		}
		if peers[i].Trusted != peers[j].Trusted {
			return peers[i].Trusted
		}
		return peers[i].Name < peers[j].Name
	})

	fp := e.store.CertFingerprint()
	shortFP := fp
	if len(shortFP) > 12 {
		shortFP = shortFP[:12]
	}

	e.mu.RLock()
	paused := e.paused
	e.mu.RUnlock()

	return StateSnapshot{
		SelfID:       e.store.DeviceID(),
		SelfName:     e.store.DeviceName(),
		SelfOS:       e.store.OS(),
		SelfIP:       discovery.LocalIPv4(),
		ControlPort:  e.transport.ControlPort(),
		DataPort:     e.transport.DataPort(),
		CertShort:    shortFP,
		Paused:       paused,
		Settings:     settings,
		Permissions:  e.driver.CheckPermissions(),
		Topology:     e.topo.Snapshot(),
		Peers:        peers,
		Transfers:    e.tracker.Recent(),
		IncomingPair: e.transport.PendingPair(),
	}
}

// --- Public Actions invoked by Control Panel UI ---

func (e *Engine) SetPaused(paused bool) {
	e.mu.Lock()
	e.paused = paused
	e.mu.Unlock()
	if paused {
		e.handleEmergencyEscape()
		e.driver.SetEdgeFX(platform.EdgeFXState{Phase: "idle"})
	}
	e.syncDriverLinkedEdges()
	e.broadcastState()
}

func (e *Engine) UpdateSettings(fn func(*identity.Settings)) error {
	var wantAutoStart *bool
	err := e.store.UpdateSettings(func(s *identity.Settings) {
		before := s.AutoStart
		fn(s)
		if s.AutoStart != before {
			v := s.AutoStart
			wantAutoStart = &v
		}
	})
	if err != nil {
		return err
	}
	if wantAutoStart != nil {
		if aerr := autostart.SetEnabled(*wantAutoStart); aerr != nil {
			log.Printf("[autostart] toggle failed: %v", aerr)
		}
	}
	e.syncDriverLinkedEdges()
	e.broadcastState()
	return nil
}

// LinkEdge assigns peerID to edge on this device and sends reciprocal TopologySync to the peer.
func (e *Engine) LinkEdge(edge identity.Edge, peerID string) error {
	prevPeerID := e.store.Settings().EdgeLinks[edge]
	if err := e.store.SetEdgeLink(edge, peerID); err != nil {
		return err
	}
	e.syncDriverLinkedEdges()

	if prevPeerID != "" && prevPeerID != peerID {
		if oldPS, ok := e.transport.Session(prevPeerID); ok {
			_ = oldPS.SendJSON(protocol.MsgTopologySync, protocol.TopologySyncPayload{
				SenderEdge: string(edge),
				Unlink:     true,
			})
		}
	}
	if peerID != "" {
		if ps, ok := e.transport.Session(peerID); ok {
			_ = ps.SendJSON(protocol.MsgTopologySync, protocol.TopologySyncPayload{
				SenderEdge: string(edge),
			})
		}
	}
	e.broadcastState()
	return nil
}

// UnlinkPeer removes any edge pointing to peerID and notifies peer.
func (e *Engine) UnlinkPeer(peerID string) error {
	settings := e.store.Settings()
	for edge, pid := range settings.EdgeLinks {
		if pid == peerID {
			_ = e.store.SetEdgeLink(edge, "")
			if ps, ok := e.transport.Session(peerID); ok {
				_ = ps.SendJSON(protocol.MsgTopologySync, protocol.TopologySyncPayload{
					SenderEdge: string(edge),
					Unlink:     true,
				})
			}
		}
	}
	e.syncDriverLinkedEdges()
	e.broadcastState()
	return nil
}

// StartOutgoingPair dials a discovered or manually entered IP and triggers a 6-digit PIN on the peer.
func (e *Engine) StartOutgoingPair(ip string, controlPort int) error {
	if controlPort <= 0 {
		controlPort = transport.DefaultControlPort
	}
	e.pairOutMu.Lock()
	if e.pairOut != nil {
		e.pairOut.Cancel()
		e.pairOut = nil
	}
	e.pairOutMu.Unlock()

	pc, err := e.transport.StartPairing(e.ctx, ip, controlPort)
	if err != nil {
		return err
	}
	e.pairOutMu.Lock()
	e.pairOut = pc
	e.pairOutMu.Unlock()
	return nil
}

// SubmitOutgoingPIN completes the active outgoing pairing with the 6-digit PIN and immediately connects.
func (e *Engine) SubmitOutgoingPIN(pin string) (identity.TrustedPeer, error) {
	e.pairOutMu.Lock()
	pc := e.pairOut
	e.pairOut = nil
	e.pairOutMu.Unlock()
	if pc == nil {
		return identity.TrustedPeer{}, fmt.Errorf("没有进行中的配对会话，请重新点击配对")
	}
	peer, err := pc.SubmitPIN(pin)
	if err != nil {
		return identity.TrustedPeer{}, err
	}

	// Auto-assign right edge if no edge is linked yet (zero-config convenience!)
	if len(e.store.Settings().EdgeLinks) == 0 {
		_ = e.store.SetEdgeLink(identity.EdgeRight, peer.DeviceID)
	}
	e.syncDriverLinkedEdges()
	e.broadcastState()

	go func() {
		if err := e.transport.ConnectTrusted(e.ctx, peer.DeviceID, peer.LastIP, peer.ControlPort); err == nil {
			// Push reciprocal topology right away so both sides know their left/right layout!
			for edge, pid := range e.store.Settings().EdgeLinks {
				if pid == peer.DeviceID {
					if ps, ok := e.transport.Session(peer.DeviceID); ok {
						_ = ps.SendJSON(protocol.MsgTopologySync, protocol.TopologySyncPayload{
							SenderEdge: string(edge),
						})
					}
				}
			}
		}
	}()
	return peer, nil
}

// UnpairPeer revokes trust and closes any active session with peerID.
func (e *Engine) UnpairPeer(peerID string) error {
	e.transport.DisconnectPeer(peerID)
	if err := e.store.RemoveTrusted(peerID); err != nil {
		return err
	}
	e.syncDriverLinkedEdges()
	e.broadcastState()
	return nil
}

// SendFilesToPeer streams local files/folders to a connected peer on demand (manual UI or edge drag).
func (e *Engine) SendFilesToPeer(peerID string, paths []string, source string, enterEdge identity.Edge, normPos float32) error {
	ps, ok := e.transport.Session(peerID)
	if !ok {
		return fmt.Errorf("设备未连接")
	}
	pt, err := transfer.PreparePaths(paths)
	if err != nil {
		return err
	}

	items := make([]protocol.TransferItemMeta, 0, len(pt.Items))
	for _, it := range pt.Items {
		items = append(items, it.Meta)
	}

	tctx, cancel := context.WithCancel(e.ctx)
	e.tracker.Start(transfer.Progress{
		TransferID:  pt.TransferID,
		Direction:   "send",
		PeerID:      ps.DeviceID,
		PeerName:    ps.Name,
		Source:      source,
		PrimaryName: pt.PrimaryName,
		ItemCount:   len(paths),
		TotalBytes:  pt.TotalBytes,
		Status:      "transferring",
		StartedAt:   time.Now(),
	}, cancel)

	offer := protocol.TransferOfferPayload{
		TransferID: pt.TransferID,
		Source:     source,
		TotalBytes: pt.TotalBytes,
		Items:      items,
		EnterEdge:  string(enterEdge),
		NormPos:    normPos,
	}
	if err := ps.SendJSON(protocol.MsgTransferOffer, offer); err != nil {
		cancel()
		e.tracker.Update(pt.TransferID, func(p *transfer.Progress) {
			p.Status = "failed"
			p.Error = err.Error()
		})
		return err
	}

	go func() {
		defer cancel()
		conn, err := e.transport.DialData(tctx, peerID)
		if err != nil {
			e.tracker.Update(pt.TransferID, func(p *transfer.Progress) {
				p.Status = "failed"
				p.Error = err.Error()
			})
			return
		}
		defer conn.Close()

		err = transfer.SendStream(tctx, conn, pt, func(doneBytes, speedBps int64) {
			e.tracker.Update(pt.TransferID, func(p *transfer.Progress) {
				p.DoneBytes = doneBytes
				p.SpeedBps = speedBps
			})
		})
		if err != nil {
			status := "failed"
			if tctx.Err() != nil {
				status = "cancelled"
			}
			e.tracker.Update(pt.TransferID, func(p *transfer.Progress) {
				p.Status = status
				p.Error = err.Error()
			})
			return
		}
		e.tracker.Update(pt.TransferID, func(p *transfer.Progress) {
			p.DoneBytes = p.TotalBytes
			p.Status = "completed"
		})
	}()
	return nil
}

// CancelTransfer aborts an active transfer and notifies peer.
func (e *Engine) CancelTransfer(transferID string) {
	e.tracker.Cancel(transferID)
	for _, ps := range e.transport.ConnectedSessions() {
		_ = ps.SendJSON(protocol.MsgTransferCancel, protocol.TransferCancelPayload{TransferID: transferID})
	}
}

// --- Internal Event Handlers ---

func (e *Engine) onPeersDiscovered(peers []discovery.PeerInfo) {
	for _, p := range peers {
		if e.store.IsTrusted(p.DeviceID, p.CertSHA256) {
			e.store.UpdatePeerEndpoint(p.DeviceID, p.Name, p.OS, p.IP, p.ControlPort, p.DataPort)
			// Deterministic dial tie-breaker: larger DeviceID initiates TLS link & races multi-NICs
			if e.store.DeviceID() > p.DeviceID {
				go e.connectOrUpgradePeer(p)
			}
		}
	}
	e.broadcastState()
}

func (e *Engine) connectOrUpgradePeer(peer discovery.PeerInfo) {
	ips := peer.IPs
	if len(ips) == 0 && peer.IP != "" {
		ips = []string{peer.IP}
	}
	if len(ips) == 0 || peer.ControlPort <= 0 {
		return
	}

	sess, connected := e.transport.Session(peer.DeviceID)
	if !connected {
		targetIP := peer.IP
		if len(ips) > 1 {
			if bestIP, rtt, ok := discovery.PickFastestIP(e.ctx, ips, peer.ControlPort); ok {
				targetIP = bestIP
				log.Printf("[net] selected fastest link for %s: %s (rtt=%.2fms)", peer.Name, bestIP, float64(rtt.Microseconds())/1000.0)
			}
		}
		_ = e.transport.ConnectTrusted(e.ctx, peer.DeviceID, targetIP, peer.ControlPort)
		return
	}

	// Already connected: if multiple NICs exist (e.g. Ethernet or Thunderbolt plugged in alongside Wi-Fi),
	// probe periodically and seamlessly upgrade if a wired link is significantly faster!
	if len(ips) <= 1 {
		return
	}
	e.probeMu.Lock()
	if time.Since(e.lastLinkProbe[peer.DeviceID]) < 10*time.Second {
		e.probeMu.Unlock()
		return
	}
	e.lastLinkProbe[peer.DeviceID] = time.Now()
	e.probeMu.Unlock()

	bestIP, bestRTT, ok := discovery.PickFastestIP(e.ctx, ips, peer.ControlPort)
	if !ok || bestIP == sess.RemoteIP {
		return
	}
	bestMs := float64(bestRTT.Microseconds()) / 1000.0
	curMs := sess.LatencyMs()
	if bestMs < 1.5 && (curMs == 0 || curMs > bestMs+2.0) {
		log.Printf("[net] upgrading %s to faster link %s (%.2fms vs %.2fms)", peer.Name, bestIP, bestMs, curMs)
		_ = e.transport.ConnectTrusted(e.ctx, peer.DeviceID, bestIP, peer.ControlPort)
	}
}

func (e *Engine) reconnectLoop(ctx context.Context) {
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, tp := range e.store.TrustedPeers() {
				if _, ok := e.transport.Session(tp.DeviceID); ok {
					continue
				}
				if tp.LastIP == "" || tp.ControlPort <= 0 {
					continue
				}
				if e.store.DeviceID() > tp.DeviceID {
					go func(peer identity.TrustedPeer) {
						_ = e.transport.ConnectTrusted(ctx, peer.DeviceID, peer.LastIP, peer.ControlPort)
					}(tp)
				}
			}
		}
	}
}

func (e *Engine) onPeerConnected(ps *transport.PeerSession) {
	log.Printf("[net] peer connected: %s (%s, %s, ip=%s)", ps.Name, ps.OS, ps.DeviceID[:8], ps.RemoteIP)
	e.syncDriverLinkedEdges()
	e.driver.UpdateTrayStatus(len(e.transport.ConnectedSessions()), e.tracker.Recent())
	// Sync our edge link if already assigned for this peer
	for edge, pid := range e.store.Settings().EdgeLinks {
		if pid == ps.DeviceID {
			_ = ps.SendJSON(protocol.MsgTopologySync, protocol.TopologySyncPayload{
				SenderEdge: string(edge),
			})
		}
	}
	e.broadcastState()
}

func (e *Engine) onPeerDisconnected(deviceID string) {
	log.Printf("[net] peer disconnected: %s", deviceID)
	if e.topo.OnPeerDisconnected(deviceID) {
		e.driver.SetRemoteCapture(false)
	}
	if e.topo.Snapshot().Mode == topology.ModeLocal {
		e.resetRecvMouseSync("", 0, false)
		e.driver.SetControlledByRemote(false)
		e.releaseAllModifiersLocal()
	}
	e.driver.SetEdgeFX(platform.EdgeFXState{Phase: "idle"})
	e.syncDriverLinkedEdges()
	e.driver.UpdateTrayStatus(len(e.transport.ConnectedSessions()), e.tracker.Recent())
	e.broadcastState()
}

func (e *Engine) onPairPrompt(req *transport.IncomingPairRequest) {
	if req != nil {
		e.driver.OpenControlPanel()
	}
	e.broadcastState()
}

func (e *Engine) syncDriverLinkedEdges() {
	e.mu.RLock()
	paused := e.paused
	e.mu.RUnlock()

	active := make(map[identity.Edge]bool)
	if !paused {
		for edge, pid := range e.store.Settings().EdgeLinks {
			if _, ok := e.transport.Session(pid); ok {
				active[edge] = true
			}
		}
	}
	e.driver.SetLinkedEdges(active)
}

func (e *Engine) handleLocalEdgeHit(edge identity.Edge, normPos float32) {
	e.mu.RLock()
	paused := e.paused
	e.mu.RUnlock()
	if paused {
		return
	}
	peerID := e.store.Settings().EdgeLinks[edge]
	if peerID == "" {
		return
	}
	ps, ok := e.transport.Session(peerID)
	if !ok {
		return
	}
	if !e.topo.EnterRemote(peerID, edge) {
		return
	}
	log.Printf("[edge] local cursor crossed %s edge (pos=%.2f) -> controlling %s (udp=%v)", edge, normPos, ps.Name, ps.UDPActive())
	e.updateCaptureScale(ps)
	epoch := e.beginRemoteMoveEpoch(normPos)
	e.driver.SetRemoteCapture(true)
	_ = ps.SendJSON(protocol.MsgEnterScreen, protocol.ScreenTransitionPayload{
		Edge:    string(edge.Opposite()),
		NormPos: normPos,
		Epoch:   epoch,
	})
}

func (e *Engine) beginRemoteMoveEpoch(normPos float32) uint16 {
	e.inputMu.Lock()
	e.moveEpoch++
	if e.moveEpoch == 0 {
		e.moveEpoch = 1
	}
	ep := e.moveEpoch
	e.moveSeq = 0
	e.cumX = 0
	e.cumY = 0
	e.lastOutNormPos = normPos
	e.pendingDX = 0
	e.pendingDY = 0
	e.hasPendingM = false
	e.inputMu.Unlock()
	for {
		select {
		case <-e.inputEvents:
		default:
			return ep
		}
	}
}

func (e *Engine) resetRecvMouseSync(peerID string, epoch uint16, active bool) {
	e.recvMoveMu.Lock()
	e.recvActive = active
	e.recvPeer = peerID
	e.recvEpoch = epoch
	e.recvMoveSeq = 0
	e.recvCumX = 0
	e.recvCumY = 0
	e.recvMoveMu.Unlock()
}

func (e *Engine) updateCaptureScale(ps *transport.PeerSession) {
	sx, sy := 1.0, 1.0
	if ps != nil && ps.ScreenW > 0 && ps.ScreenH > 0 {
		lw, lh := e.driver.ScreenSize()
		if lw > 0 && lh > 0 {
			sx = float64(ps.ScreenW) / float64(lw)
			sy = float64(ps.ScreenH) / float64(lh)
			if sx < 0.45 {
				sx = 0.45
			} else if sx > 2.5 {
				sx = 2.5
			}
			if sy < 0.45 {
				sy = 0.45
			} else if sy > 2.5 {
				sy = 2.5
			}
		}
	}
	e.inputMu.Lock()
	e.scaleX = sx
	e.scaleY = sy
	e.inputMu.Unlock()
}

func (e *Engine) clearPendingInput() {
	e.inputMu.Lock()
	e.pendingDX = 0
	e.pendingDY = 0
	e.hasPendingM = false
	e.inputMu.Unlock()
	for {
		select {
		case <-e.inputEvents:
		default:
			return
		}
	}
}

func (e *Engine) inputSenderLoop(ctx context.Context) {
	currentPace := func() time.Duration {
		snap := e.topo.Snapshot()
		if snap.Mode == topology.ModeControllingRemote {
			if ps, ok := e.transport.Session(snap.ActivePeer); ok && ps.UDPActive() {
				return 4 * time.Millisecond // 250Hz ultra-smooth encrypted UDP fast-path
			}
		}
		return 8 * time.Millisecond // 125Hz TCP fallback
	}

	flushMove := func(syncTCPForEvent bool) {
		snap := e.topo.Snapshot()
		if snap.Mode != topology.ModeControllingRemote {
			e.inputMu.Lock()
			e.pendingDX = 0
			e.pendingDY = 0
			e.hasPendingM = false
			e.inputMu.Unlock()
			return
		}
		ps, ok := e.transport.Session(snap.ActivePeer)
		if !ok {
			return
		}

		e.inputMu.Lock()
		hadMove := e.hasPendingM
		dx := int32(e.pendingDX)
		dy := int32(e.pendingDY)
		if hadMove {
			// Preserve fractional sub-pixel remainder for buttery smooth HiDPI scaling
			e.pendingDX -= float64(dx)
			e.pendingDY -= float64(dy)
			e.hasPendingM = false
		}
		if dx != 0 || dy != 0 {
			e.cumX += dx
			e.cumY += dy
			e.moveSeq++
		}
		epoch := e.moveEpoch
		seq := e.moveSeq
		cx := e.cumX
		cy := e.cumY
		e.inputMu.Unlock()

		if ps.UDPActive() {
			if dx != 0 || dy != 0 {
				_ = ps.SendUDPMouseSync(epoch, seq, cx, cy)
			}
			// Before clicks/wheels/keys, send an idempotent TCP MsgMouseSync so the cursor is
			// guaranteed to be at the exact pixel before the button event fires (zero double-counting!)
			if syncTCPForEvent && seq > 0 {
				_ = ps.SendFrame(protocol.MsgMouseSync, protocol.EncodeMouseSync(epoch, seq, cx, cy))
			}
			return
		}

		if dx == 0 && dy == 0 {
			return
		}
		for dx != 0 || dy != 0 {
			sx := dx
			if sx > 32000 {
				sx = 32000
			} else if sx < -32000 {
				sx = -32000
			}
			sy := dy
			if sy > 32000 {
				sy = 32000
			} else if sy < -32000 {
				sy = -32000
			}
			dx -= sx
			dy -= sy
			_ = ps.SendFrame(protocol.MsgMouseMoveRel, protocol.EncodeMouseRel(int16(sx), int16(sy)))
		}
	}

	// Hybrid 0ms-start + adaptive 250Hz(UDP)/125Hz(TCP) coalescing pacer:
	// - Idle CPU: 0 wakeups/sec (sleeps on e.inputWake)
	// - First pixel of movement: sent immediately (0ms lag)
	// - Sustained movement: coalesced at 250Hz over encrypted UDP (zero TCP HoL blocking!)
	// - Clicks/keys/wheels: flush & idempotently sync cursor immediately for zero click lag
	paceTimer := time.NewTimer(8 * time.Millisecond)
	if !paceTimer.Stop() {
		select {
		case <-paceTimer.C:
		default:
		}
	}
	defer paceTimer.Stop()

	var lastMoveSend time.Time
	paceArmed := false

	for {
		select {
		case <-ctx.Done():
			return
		case <-e.inputWake:
			movePace := currentPace()
			elapsed := time.Since(lastMoveSend)
			if elapsed >= movePace {
				if paceArmed {
					if !paceTimer.Stop() {
						select {
						case <-paceTimer.C:
						default:
						}
					}
					paceArmed = false
				}
				flushMove(false)
				lastMoveSend = time.Now()
			} else if !paceArmed {
				paceTimer.Reset(movePace - elapsed)
				paceArmed = true
			}
		case <-paceTimer.C:
			paceArmed = false
			flushMove(false)
			lastMoveSend = time.Now()
		case ev := <-e.inputEvents:
			if paceArmed {
				if !paceTimer.Stop() {
					select {
					case <-paceTimer.C:
					default:
					}
				}
				paceArmed = false
			}
			flushMove(ev.msgType == protocol.MsgMouseButton || ev.msgType == protocol.MsgMouseWheel)
			lastMoveSend = time.Now()
			snap := e.topo.Snapshot()
			if snap.Mode != topology.ModeControllingRemote {
				continue
			}
			if ps, ok := e.transport.Session(snap.ActivePeer); ok {
				_ = ps.SendFrame(ev.msgType, ev.payload)
			}
		}
	}
}

func (e *Engine) enqueueInput(msgType uint8, payload []byte) {
	select {
	case e.inputEvents <- outboundInput{msgType: msgType, payload: payload}:
	default:
	}
}

func (e *Engine) releaseAllModifiersLocal() {
	e.remoteKeyMu.Lock()
	if len(e.remoteHeldKey) == 0 {
		e.remoteKeyMu.Unlock()
		return
	}
	held := make([]uint16, 0, len(e.remoteHeldKey))
	for k := range e.remoteHeldKey {
		held = append(held, k)
	}
	e.remoteHeldKey = make(map[uint16]bool)
	e.remoteKeyMu.Unlock()

	for _, k := range held {
		e.driver.InjectKey(k, false, 0)
	}
}

func (e *Engine) handleLocalEdgeDrop(edge identity.Edge, normPos float32, paths []string) {
	if len(paths) == 0 {
		return
	}
	settings := e.store.Settings()
	if !settings.EdgeDragEnabled {
		return
	}
	peerID := settings.EdgeLinks[edge]
	if peerID == "" {
		return
	}
	// Fire synchronized high-energy warp shockwave burst on BOTH screens at drop moment!
	e.handleLocalEdgeDragFX(edge, normPos, "burst")
	log.Printf("[edge-drop] %d items dropped on %s edge -> sending to %s", len(paths), edge, peerID[:8])
	if err := e.SendFilesToPeer(peerID, paths, "drag", edge.Opposite(), normPos); err != nil {
		log.Printf("[edge-drop] send failed: %v", err)
		return
	}
	// Seamlessly glide the cursor over to the receiving screen right after drop!
	e.handleLocalEdgeHit(edge, normPos)
}

// handleLocalEdgeDragFX mirrors local file-drag portal glow & cursor height onto the linked peer
// in real time so BOTH screens ignite and track the drag simultaneously.
func (e *Engine) handleLocalEdgeDragFX(edge identity.Edge, normPos float32, phase string) {
	e.mu.RLock()
	paused := e.paused
	e.mu.RUnlock()
	if paused && phase != "idle" {
		return
	}
	settings := e.store.Settings()
	if !settings.EdgeDragEnabled && phase != "idle" {
		return
	}

	e.fxMu.Lock()
	prevPeer := e.lastFXPeer
	prevEdge := e.lastFXEdge
	prevPhase := e.lastFXPhase
	now := time.Now()
	if phase == "idle" && prevPhase == "idle" && edge == "" {
		e.fxMu.Unlock()
		return
	}
	if phase == prevPhase && edge == prevEdge && (phase == "armed" || phase == "hover") && now.Sub(e.lastFXSent) < 30*time.Millisecond {
		e.fxMu.Unlock()
		return
	}

	peerID := ""
	if edge != "" {
		peerID = settings.EdgeLinks[edge]
	}

	// If switching edges or going idle, clear previously illuminated peer cleanly (once)
	sentClearToPrev := false
	if prevPeer != "" && prevPeer != peerID && prevPhase != "idle" && prevPhase != "burst" {
		if oldPS, ok := e.transport.Session(prevPeer); ok {
			sentClearToPrev = true
			go oldPS.SendJSON(protocol.MsgEdgeDragFX, protocol.EdgeDragFXPayload{
				Edge:  string(prevEdge.Opposite()),
				Phase: "idle",
			})
		}
	}

	e.lastFXEdge = edge
	e.lastFXPhase = phase
	e.lastFXSent = now
	if phase == "idle" {
		e.lastFXPeer = ""
	} else {
		e.lastFXPeer = peerID
	}
	e.fxMu.Unlock()

	// Drive local screen FX directly as well so both screens stay 100% synchronized
	peerName := ""
	if peerID != "" {
		if ps, ok := e.transport.Session(peerID); ok {
			peerName = ps.Name
			payload := protocol.EdgeDragFXPayload{
				Edge:    string(edge.Opposite()),
				NormPos: normPos,
				Phase:   phase,
				Peer:    e.store.DeviceName(),
			}
			go ps.SendJSON(protocol.MsgEdgeDragFX, payload)
		}
	} else if phase == "idle" && prevPeer != "" && !sentClearToPrev {
		if oldPS, ok := e.transport.Session(prevPeer); ok {
			go oldPS.SendJSON(protocol.MsgEdgeDragFX, protocol.EdgeDragFXPayload{
				Edge:  string(prevEdge.Opposite()),
				Phase: "idle",
			})
		}
	}

	e.driver.SetEdgeFX(platform.EdgeFXState{
		Edge:      edge,
		NormPos:   normPos,
		Phase:     phase,
		Direction: "send",
		PeerName:  peerName,
	})
}

func (e *Engine) handleCapturedMouseRel(dx, dy int16) {
	if dx == 0 && dy == 0 {
		return
	}
	// Ultra-fast hot path inside OS mouse hook: ZERO OS calls, ZERO topo/transport locks!
	e.inputMu.Lock()
	e.pendingDX += float64(dx) * e.scaleX
	e.pendingDY += float64(dy) * e.scaleY
	e.hasPendingM = true
	e.inputMu.Unlock()
	select {
	case e.inputWake <- struct{}{}:
	default:
	}
}

func (e *Engine) handleCapturedMouseButton(button uint8, down bool) {
	e.enqueueInput(protocol.MsgMouseButton, protocol.EncodeMouseButton(button, down))
}

func (e *Engine) handleCapturedMouseWheel(dx, dy int16) {
	e.enqueueInput(protocol.MsgMouseWheel, protocol.EncodeMouseWheel(dx, dy))
}

func (e *Engine) handleCapturedKey(hid uint16, down bool, mods uint16) {
	snap := e.topo.Snapshot()
	if snap.Mode != topology.ModeControllingRemote {
		return
	}
	ps, ok := e.transport.Session(snap.ActivePeer)
	if !ok {
		return
	}
	smart := e.store.Settings().SmartCmdCtrl
	mappedKey := protocol.MapCrossOSKey(hid, e.store.OS(), ps.OS, smart)
	mappedMods := protocol.MapCrossOSMods(mods, e.store.OS(), ps.OS, smart)
	e.enqueueInput(protocol.MsgKeyEvent, protocol.EncodeKeyEvent(mappedKey, down, mappedMods))
}

func (e *Engine) handleEmergencyEscape() {
	log.Printf("[edge] emergency escape triggered -> returning to local")
	prevMode, prevPeer, _ := e.topo.ReleaseToLocal()
	e.clearPendingInput()
	e.driver.SetRemoteCapture(false)
	e.driver.SetControlledByRemote(false)
	e.releaseAllModifiersLocal()
	if prevMode == topology.ModeControllingRemote && prevPeer != "" {
		if ps, ok := e.transport.Session(prevPeer); ok {
			_ = ps.SendJSON(protocol.MsgLeaveScreen, protocol.ScreenTransitionPayload{})
		}
	}
}

func (e *Engine) handleLocalPhysicalActivity() {
	snap := e.topo.Snapshot()
	if snap.Mode != topology.ModeControlledByRemote {
		return
	}
	log.Printf("[edge] physical activity detected locally -> reclaiming control from %s", snap.ActivePeer)
	e.resetRecvMouseSync("", 0, false)
	e.driver.SetControlledByRemote(false)
	_, prevPeer, _ := e.topo.ReleaseToLocal()
	if prevPeer != "" {
		if ps, ok := e.transport.Session(prevPeer); ok {
			_ = ps.SendFrame(protocol.MsgReclaimControl, nil)
		}
	}
	e.releaseAllModifiersLocal()
}

func (e *Engine) handleLocalClipboardChanged(content clipboard.Content) {
	if !e.store.Settings().ClipboardSync {
		return
	}
	e.mu.RLock()
	paused := e.paused
	e.mu.RUnlock()
	if paused {
		return
	}
	hash := content.Hash()
	if !e.clipGuard.ShouldBroadcastLocal(hash) {
		return
	}

	sessions := e.transport.ConnectedSessions()
	if len(sessions) == 0 {
		return
	}

	switch content.Kind {
	case clipboard.KindText:
		if len(content.Text) == 0 || len(content.Text) > 2*1024*1024 {
			return
		}
		meta := protocol.ClipboardMetaPayload{
			ID:   transfer.NewTransferID(),
			Kind: string(clipboard.KindText),
			Hash: hash,
			Size: int64(len(content.Text)),
			Text: content.Text,
		}
		for _, ps := range sessions {
			_ = ps.SendJSON(protocol.MsgClipboardMeta, meta)
		}

	case clipboard.KindImage:
		if len(content.PNG) == 0 {
			return
		}
		// Write image to temp PNG file and stream over Channel 2
		tmpImg := filepath.Join(os.TempDir(), "glidelink-clip-"+hash[:12]+".png")
		if err := os.WriteFile(tmpImg, content.PNG, 0o600); err != nil {
			return
		}
		var wg sync.WaitGroup
		for _, ps := range sessions {
			wg.Add(1)
			go func(peerID string) {
				defer wg.Done()
				_ = e.sendClipboardStream(peerID, []string{tmpImg}, string(clipboard.KindImage), hash)
			}(ps.DeviceID)
		}
		go func() {
			wg.Wait()
			_ = os.Remove(tmpImg)
		}()

	case clipboard.KindFiles:
		if len(content.Files) == 0 {
			return
		}
		for _, ps := range sessions {
			go func(peerID string) {
				_ = e.sendClipboardStream(peerID, content.Files, string(clipboard.KindFiles), hash)
			}(ps.DeviceID)
		}
	}
}

func (e *Engine) sendClipboardStream(peerID string, paths []string, clipKind, hash string) error {
	ps, ok := e.transport.Session(peerID)
	if !ok {
		return nil
	}
	pt, err := transfer.PreparePaths(paths)
	if err != nil {
		return err
	}
	items := make([]protocol.TransferItemMeta, 0, len(pt.Items))
	for _, it := range pt.Items {
		items = append(items, it.Meta)
	}
	offer := protocol.TransferOfferPayload{
		TransferID: pt.TransferID,
		Source:     "clipboard:" + clipKind,
		TotalBytes: pt.TotalBytes,
		Items:      items,
		ClipHash:   hash,
	}
	if err := ps.SendJSON(protocol.MsgTransferOffer, offer); err != nil {
		return err
	}
	conn, err := e.transport.DialData(e.ctx, peerID)
	if err != nil {
		return err
	}
	defer conn.Close()
	return transfer.SendStream(e.ctx, conn, pt, nil)
}

func (e *Engine) onFrame(ps *transport.PeerSession, frame protocol.Frame) {
	switch frame.Type {
	case protocol.MsgTopologySync:
		var msg protocol.TopologySyncPayload
		if err := protocol.DecodeJSON(frame.Payload, &msg); err != nil {
			return
		}
		recip := identity.Edge(msg.SenderEdge).Opposite()
		if !recip.Valid() {
			return
		}
		if msg.Unlink {
			if e.store.Settings().EdgeLinks[recip] == ps.DeviceID {
				_ = e.store.SetEdgeLink(recip, "")
			}
		} else {
			_ = e.store.SetEdgeLink(recip, ps.DeviceID)
		}
		e.syncDriverLinkedEdges()
		e.broadcastState()

	case protocol.MsgEnterScreen:
		var msg protocol.ScreenTransitionPayload
		if err := protocol.DecodeJSON(frame.Payload, &msg); err != nil {
			return
		}
		entryEdge := identity.Edge(msg.Edge)
		log.Printf("[edge] remote %s entered our %s edge (pos=%.2f)", ps.Name, entryEdge, msg.NormPos)
		e.resetRecvMouseSync(ps.DeviceID, msg.Epoch, true)
		e.topo.AcceptRemoteControl(ps.DeviceID, entryEdge)
		e.driver.SetControlledByRemote(true)
		nx, ny := edgeEntryNormalized(entryEdge, msg.NormPos)
		e.driver.WarpCursorNormalized(nx, ny)

	case protocol.MsgLeaveScreen:
		var msg protocol.ScreenTransitionPayload
		_ = protocol.DecodeJSON(frame.Payload, &msg)
		prevMode, prevPeer, prevEdge := e.topo.ReleaseToLocal()
		e.clearPendingInput()
		e.resetRecvMouseSync("", 0, false)
		e.driver.SetControlledByRemote(false)
		e.releaseAllModifiersLocal()
		if prevMode == topology.ModeControllingRemote && prevPeer == ps.DeviceID {
			log.Printf("[edge] cursor returned from %s onto our %s edge (pos=%.2f)", ps.Name, prevEdge, msg.NormPos)
			nx, ny := edgeEntryNormalized(prevEdge, msg.NormPos)
			// Position cursor cleanly BEFORE unhiding so it never flashes at center/old spot!
			e.driver.WarpCursorNormalized(nx, ny)
		}
		e.driver.SetRemoteCapture(false)

	case protocol.MsgReclaimControl:
		log.Printf("[edge] %s reclaimed local control", ps.Name)
		prevMode, prevPeer, prevEdge := e.topo.ReleaseToLocal()
		e.clearPendingInput()
		e.resetRecvMouseSync("", 0, false)
		if prevMode == topology.ModeControllingRemote && prevPeer == ps.DeviceID {
			e.inputMu.Lock()
			normPos := e.lastOutNormPos
			e.inputMu.Unlock()
			if normPos <= 0 || normPos >= 1 {
				normPos = 0.5
			}
			// Smoothly place cursor 6% inside the exit edge BEFORE unhiding:
			// never flashes in center on Windows, never sticks on pixel-0 edge on macOS!
			nx, ny := edgeReclaimNormalized(prevEdge, normPos)
			e.driver.WarpCursorNormalized(nx, ny)
			e.driver.SetRemoteCapture(false)
		}

	case protocol.MsgMouseMoveRel:
		if e.topo.Snapshot().Mode != topology.ModeControlledByRemote {
			return
		}
		dx, dy, err := protocol.DecodeMouseRel(frame.Payload)
		if err != nil {
			return
		}
		e.injectRemoteDelta(ps, int32(dx), int32(dy))

	case protocol.MsgMouseSync:
		epoch, moveSeq, cumX, cumY, err := protocol.DecodeMouseSync(frame.Payload)
		if err == nil {
			e.applyRemoteMouseSync(ps, epoch, moveSeq, cumX, cumY)
		}

	case protocol.MsgMouseButton:
		if e.topo.Snapshot().Mode != topology.ModeControlledByRemote {
			return
		}
		btn, down, err := protocol.DecodeMouseButton(frame.Payload)
		if err == nil {
			e.driver.InjectMouseButton(btn, down)
		}

	case protocol.MsgMouseWheel:
		if e.topo.Snapshot().Mode != topology.ModeControlledByRemote {
			return
		}
		dx, dy, err := protocol.DecodeMouseWheel(frame.Payload)
		if err == nil {
			e.driver.InjectMouseWheel(dx, dy)
		}

	case protocol.MsgKeyEvent:
		if e.topo.Snapshot().Mode != topology.ModeControlledByRemote {
			return
		}
		hid, down, mods, err := protocol.DecodeKeyEvent(frame.Payload)
		if err == nil {
			e.remoteKeyMu.Lock()
			if down {
				e.remoteHeldKey[hid] = true
			} else {
				delete(e.remoteHeldKey, hid)
			}
			e.remoteKeyMu.Unlock()
			e.driver.InjectKey(hid, down, mods)
		}

	case protocol.MsgClipboardMeta:
		if !e.store.Settings().ClipboardSync {
			return
		}
		var meta protocol.ClipboardMetaPayload
		if err := protocol.DecodeJSON(frame.Payload, &meta); err != nil {
			return
		}
		if meta.Kind == string(clipboard.KindText) {
			e.clipGuard.MarkRemoteInjected(meta.Hash)
			_ = e.driver.SetClipboard(clipboard.Content{
				Kind: clipboard.KindText,
				Text: meta.Text,
			})
		}

	case protocol.MsgTransferOffer:
		var offer protocol.TransferOfferPayload
		if err := protocol.DecodeJSON(frame.Payload, &offer); err != nil {
			return
		}
		e.offerMu.Lock()
		e.offers[offer.TransferID] = offer
		e.offerMu.Unlock()

	case protocol.MsgTransferCancel:
		var msg protocol.TransferCancelPayload
		if err := protocol.DecodeJSON(frame.Payload, &msg); err == nil {
			e.tracker.Cancel(msg.TransferID)
		}

	case protocol.MsgEdgeDragFX:
		var msg protocol.EdgeDragFXPayload
		if err := protocol.DecodeJSON(frame.Payload, &msg); err != nil {
			return
		}
		peerName := msg.Peer
		if peerName == "" {
			peerName = ps.Name
		}
		e.driver.SetEdgeFX(platform.EdgeFXState{
			Edge:      identity.Edge(msg.Edge),
			NormPos:   msg.NormPos,
			Phase:     msg.Phase,
			Direction: "receive",
			PeerName:  peerName,
		})
	}
}

func (e *Engine) onDataStream(peer identity.TrustedPeer, conn *tls.Conn) {
	defer conn.Close()

	tid, itemCount, err := transfer.ReadStreamHeader(conn)
	if err != nil {
		return
	}

	// Wait briefly if Channel 2 arrived milliseconds ahead of Channel 1 offer
	var offer protocol.TransferOfferPayload
	var found bool
	for i := 0; i < 40; i++ {
		e.offerMu.Lock()
		offer, found = e.offers[tid]
		if found {
			delete(e.offers, tid)
		}
		e.offerMu.Unlock()
		if found {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !found {
		return
	}

	isClipImage := offer.Source == "clipboard:image"
	isClipFiles := offer.Source == "clipboard:files"

	destDir := e.store.Settings().ReceiveDir
	if isClipImage || isClipFiles {
		destDir = filepath.Join(e.store.Dir(), "clipboard-cache")
	}

	primaryName := "文件"
	if len(offer.Items) > 0 {
		primaryName = filepath.Base(offer.Items[0].RelPath)
	}

	tctx, cancel := context.WithCancel(e.ctx)
	defer cancel()

	if !isClipImage {
		e.tracker.Start(transfer.Progress{
			TransferID:  tid,
			Direction:   "receive",
			PeerID:      peer.DeviceID,
			PeerName:    peer.Name,
			Source:      offer.Source,
			PrimaryName: primaryName,
			ItemCount:   int(itemCount),
			TotalBytes:  offer.TotalBytes,
			Status:      "transferring",
			StartedAt:   time.Now(),
		}, cancel)
	}

	nx, ny := edgeEntryNormalized(identity.Edge(offer.EnterEdge), offer.NormPos)
	showPill := offer.Source == "drag" || offer.Source == "manual"
	if showPill {
		e.driver.ShowFloatingCard(platform.FloatingCardState{
			TransferID:  tid,
			PrimaryName: primaryName,
			ItemCount:   int(itemCount),
			TotalBytes:  offer.TotalBytes,
			Status:      "transferring",
			CursorNormX: nx,
			CursorNormY: ny,
		})
	}

	savedPaths, err := transfer.ReceiveStreamBody(tctx, conn, tid, itemCount, destDir, func(doneBytes, speedBps int64) {
		if !isClipImage {
			e.tracker.Update(tid, func(p *transfer.Progress) {
				p.DoneBytes = doneBytes
				p.SpeedBps = speedBps
			})
		}
		if showPill {
			e.driver.ShowFloatingCard(platform.FloatingCardState{
				TransferID:  tid,
				PrimaryName: primaryName,
				ItemCount:   int(itemCount),
				TotalBytes:  offer.TotalBytes,
				DoneBytes:   doneBytes,
				SpeedBps:    speedBps,
				Status:      "transferring",
				CursorNormX: nx,
				CursorNormY: ny,
			})
		}
	})
	if err != nil {
		if !isClipImage {
			e.tracker.Update(tid, func(p *transfer.Progress) {
				p.Status = "failed"
				p.Error = err.Error()
			})
		}
		if showPill {
			e.driver.ShowFloatingCard(platform.FloatingCardState{
				TransferID:  tid,
				PrimaryName: primaryName,
				Status:      "failed",
				CursorNormX: nx,
				CursorNormY: ny,
			})
		}
		return
	}

	// Land into native system clipboard!
	if isClipImage && len(savedPaths) > 0 {
		if pngBytes, rerr := os.ReadFile(savedPaths[0]); rerr == nil {
			c := clipboard.Content{Kind: clipboard.KindImage, PNG: pngBytes}
			e.clipGuard.MarkRemoteInjected(c.Hash())
			_ = e.driver.SetClipboard(c)
		}
		return
	}

	if len(savedPaths) > 0 {
		c := clipboard.Content{Kind: clipboard.KindFiles, Files: savedPaths}
		e.clipGuard.MarkRemoteInjected(c.Hash())
		if offer.ClipHash != "" {
			e.clipGuard.MarkRemoteInjected(offer.ClipHash)
		}
		_ = e.driver.SetClipboard(c)
	}

	e.tracker.Update(tid, func(p *transfer.Progress) {
		p.DoneBytes = p.TotalBytes
		p.Status = "completed"
		p.SavedPaths = savedPaths
	})

	if showPill {
		e.driver.ShowFloatingCard(platform.FloatingCardState{
			TransferID:  tid,
			PrimaryName: primaryName,
			ItemCount:   len(savedPaths),
			TotalBytes:  offer.TotalBytes,
			DoneBytes:   offer.TotalBytes,
			Status:      "completed",
			SavedPaths:  savedPaths,
			CursorNormX: nx,
			CursorNormY: ny,
		})
	}
}

func (e *Engine) applyRemoteMouseSync(ps *transport.PeerSession, epoch uint16, moveSeq uint32, cumX, cumY int32) {
	snap := e.topo.Snapshot()
	if snap.Mode != topology.ModeControlledByRemote || snap.ActivePeer != ps.DeviceID {
		return
	}
	e.recvMoveMu.Lock()
	if !e.recvActive || e.recvPeer != ps.DeviceID || e.recvEpoch != epoch || moveSeq <= e.recvMoveSeq {
		e.recvMoveMu.Unlock()
		return
	}
	dx := cumX - e.recvCumX
	dy := cumY - e.recvCumY
	e.recvMoveSeq = moveSeq
	e.recvCumX = cumX
	e.recvCumY = cumY
	e.recvMoveMu.Unlock()

	if dx == 0 && dy == 0 {
		return
	}
	e.injectRemoteDelta(ps, dx, dy)
}

func (e *Engine) injectRemoteDelta(ps *transport.PeerSession, dx, dy int32) {
	for dx != 0 || dy != 0 {
		sx := dx
		if sx > 32000 {
			sx = 32000
		} else if sx < -32000 {
			sx = -32000
		}
		sy := dy
		if sy > 32000 {
			sy = 32000
		} else if sy < -32000 {
			sy = -32000
		}
		dx -= sx
		dy -= sy
		hitEdge, normPos := e.driver.InjectMouseMoveRel(int16(sx), int16(sy))
		if hitEdge != "" && e.store.Settings().EdgeLinks[hitEdge] == ps.DeviceID {
			log.Printf("[edge] injected cursor hit return %s edge -> handing back to %s", hitEdge, ps.Name)
			e.resetRecvMouseSync("", 0, false)
			e.topo.ReleaseToLocal()
			e.driver.SetControlledByRemote(false)
			e.releaseAllModifiersLocal()
			_ = ps.SendJSON(protocol.MsgLeaveScreen, protocol.ScreenTransitionPayload{
				Edge:    string(hitEdge),
				NormPos: normPos,
			})
			return
		}
	}
}

func edgeEntryNormalized(edge identity.Edge, normPos float32) (float32, float32) {
	if normPos < 0.02 {
		normPos = 0.02
	}
	if normPos > 0.98 {
		normPos = 0.98
	}
	switch edge {
	case identity.EdgeLeft:
		return 0.02, normPos
	case identity.EdgeRight:
		return 0.98, normPos
	case identity.EdgeTop:
		return normPos, 0.02
	case identity.EdgeBottom:
		return normPos, 0.98
	default:
		return 0.5, 0.5
	}
}

func edgeReclaimNormalized(edge identity.Edge, normPos float32) (float32, float32) {
	if normPos < 0.10 {
		normPos = 0.10
	}
	if normPos > 0.90 {
		normPos = 0.90
	}
	switch edge {
	case identity.EdgeLeft:
		return 0.08, normPos
	case identity.EdgeRight:
		return 0.92, normPos
	case identity.EdgeTop:
		return normPos, 0.08
	case identity.EdgeBottom:
		return normPos, 0.92
	default:
		return 0.5, 0.5
	}
}
