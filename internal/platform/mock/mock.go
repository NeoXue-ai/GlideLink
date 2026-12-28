package mock

import (
	"sync"

	"github.com/NeoXue-ai/GlideLink/internal/clipboard"
	"github.com/NeoXue-ai/GlideLink/internal/identity"
	"github.com/NeoXue-ai/GlideLink/internal/platform"
	"github.com/NeoXue-ai/GlideLink/internal/transfer"
)

// Driver is an in-memory deterministic platform.Driver for unit & end-to-end tests.
type Driver struct {
	mu           sync.Mutex
	Width        int
	Height       int
	CurX         float32
	CurY         float32
	LinkedEdges  map[identity.Edge]bool
	Capturing    bool
	Controlled   bool
	Callbacks    platform.Callbacks
	InjectedKeys []InjectedKeyEvent
	LastClip     *clipboard.Content
	LastCard     *platform.FloatingCardState
	LastEdgeFX   *platform.EdgeFXState
	stopCh       chan struct{}
}

type InjectedKeyEvent struct {
	HID  uint16
	Down bool
	Mods uint16
}

func New(w, h int) *Driver {
	return &Driver{
		Width:       w,
		Height:      h,
		CurX:        float32(w) / 2,
		CurY:        float32(h) / 2,
		LinkedEdges: make(map[identity.Edge]bool),
		stopCh:      make(chan struct{}),
	}
}

func (d *Driver) Start(uiURL string, cb platform.Callbacks) error {
	d.mu.Lock()
	d.Callbacks = cb
	d.mu.Unlock()
	return nil
}

func (d *Driver) RunMainLoop() { <-d.stopCh }
func (d *Driver) Stop() {
	d.mu.Lock()
	select {
	case <-d.stopCh:
	default:
		close(d.stopCh)
	}
	d.mu.Unlock()
}

func (d *Driver) ScreenSize() (int, int) { return d.Width, d.Height }

func (d *Driver) SetLinkedEdges(edges map[identity.Edge]bool) {
	d.mu.Lock()
	d.LinkedEdges = make(map[identity.Edge]bool, len(edges))
	for k, v := range edges {
		d.LinkedEdges[k] = v
	}
	d.mu.Unlock()
}

func (d *Driver) SetRemoteCapture(active bool) {
	d.mu.Lock()
	d.Capturing = active
	d.mu.Unlock()
}

func (d *Driver) SetControlledByRemote(active bool) {
	d.mu.Lock()
	d.Controlled = active
	d.mu.Unlock()
}

func (d *Driver) WarpCursorNormalized(normX, normY float32) {
	d.mu.Lock()
	d.CurX = normX * float32(d.Width)
	d.CurY = normY * float32(d.Height)
	d.mu.Unlock()
}

func (d *Driver) InjectMouseMoveRel(dx, dy int16) (identity.Edge, float32) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.CurX += float32(dx)
	d.CurY += float32(dy)
	if d.CurX <= 0 && d.LinkedEdges[identity.EdgeLeft] {
		d.CurX = 0
		return identity.EdgeLeft, clamp01(d.CurY / float32(d.Height))
	}
	if d.CurX >= float32(d.Width-1) && d.LinkedEdges[identity.EdgeRight] {
		d.CurX = float32(d.Width - 1)
		return identity.EdgeRight, clamp01(d.CurY / float32(d.Height))
	}
	if d.CurY <= 0 && d.LinkedEdges[identity.EdgeTop] {
		d.CurY = 0
		return identity.EdgeTop, clamp01(d.CurX / float32(d.Width))
	}
	if d.CurY >= float32(d.Height-1) && d.LinkedEdges[identity.EdgeBottom] {
		d.CurY = float32(d.Height - 1)
		return identity.EdgeBottom, clamp01(d.CurX / float32(d.Width))
	}
	return "", 0
}

func (d *Driver) InjectMouseButton(button uint8, down bool) {}
func (d *Driver) InjectMouseWheel(dx, dy int16)             {}

func (d *Driver) InjectKey(hid uint16, down bool, mods uint16) {
	d.mu.Lock()
	d.InjectedKeys = append(d.InjectedKeys, InjectedKeyEvent{HID: hid, Down: down, Mods: mods})
	d.mu.Unlock()
}

func (d *Driver) SetClipboard(content clipboard.Content) error {
	d.mu.Lock()
	cp := content
	d.LastClip = &cp
	d.mu.Unlock()
	return nil
}

func (d *Driver) SetEdgeFX(state platform.EdgeFXState) {
	d.mu.Lock()
	cp := state
	d.LastEdgeFX = &cp
	d.mu.Unlock()
}

func (d *Driver) ShowFloatingCard(state platform.FloatingCardState) {
	d.mu.Lock()
	cp := state
	d.LastCard = &cp
	d.mu.Unlock()
}

func (d *Driver) HideFloatingCard() {
	d.mu.Lock()
	d.LastCard = nil
	d.mu.Unlock()
}

func (d *Driver) OpenControlPanel()             {}
func (d *Driver) RevealInFileManager(p string)  {}
func (d *Driver) CheckPermissions() platform.PermissionStatus {
	return platform.PermissionStatus{AccessibilityGranted: true}
}
func (d *Driver) RequestPermissions() {}
func (d *Driver) UpdateTrayStatus(connectedCount int, activeTransfers []transfer.Progress) {}

func (d *Driver) Snapshot() (capturing, controlled bool, curX, curY float32, keys []InjectedKeyEvent, clip *clipboard.Content, card *platform.FloatingCardState) {
	d.mu.Lock()
	defer d.mu.Unlock()
	keys = append([]InjectedKeyEvent(nil), d.InjectedKeys...)
	if d.LastClip != nil {
		c := *d.LastClip
		clip = &c
	}
	if d.LastCard != nil {
		fc := *d.LastCard
		card = &fc
	}
	return d.Capturing, d.Controlled, d.CurX, d.CurY, keys, clip, card
}

func (d *Driver) EdgeFX() *platform.EdgeFXState {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.LastEdgeFX == nil {
		return nil
	}
	cp := *d.LastEdgeFX
	return &cp
}

func clamp01(v float32) float32 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
