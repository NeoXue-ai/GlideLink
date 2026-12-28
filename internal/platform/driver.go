package platform

import (
	"github.com/NeoXue-ai/GlideLink/internal/clipboard"
	"github.com/NeoXue-ai/GlideLink/internal/identity"
	"github.com/NeoXue-ai/GlideLink/internal/transfer"
)

// PermissionStatus reports OS-level privileges needed for seamless input/network sharing.
type PermissionStatus struct {
	AccessibilityGranted bool   `json:"accessibilityGranted"`
	AccessibilityHint    string `json:"accessibilityHint,omitempty"`
	FirewallHint         string `json:"firewallHint,omitempty"`
}

// FloatingCardState drives the mini cursor-adjacent floating file pill on the receiving device.
type FloatingCardState struct {
	TransferID  string   `json:"transferId"`
	PrimaryName string   `json:"primaryName"`
	ItemCount   int      `json:"itemCount"`
	TotalBytes  int64    `json:"totalBytes"`
	DoneBytes   int64    `json:"doneBytes"`
	SpeedBps    int64    `json:"speedBps"`
	Status      string   `json:"status"` // "transferring" | "completed" | "failed"
	SavedPaths  []string `json:"savedPaths,omitempty"`
	CursorNormX float32  `json:"cursorNormX"`
	CursorNormY float32  `json:"cursorNormY"`
}

// EdgeFXState drives the synchronized 60fps aurora edge portal & shockwave visuals on both screens.
type EdgeFXState struct {
	Edge      identity.Edge // "" or Phase=="idle" fades out FX
	NormPos   float32       // 0.0 .. 1.0 along the edge (tracks cursor height)
	Phase     string        // "idle" | "armed" | "hover" | "burst"
	Direction string        // "send" (outgoing plasma) | "receive" (incoming wormhole)
	PeerName  string        // displayed in frosted glass badge
}

// Callbacks connects OS native input/drop/clipboard/tray events back into the Go engine.
type Callbacks struct {
	// EdgeHit fires when the local cursor reaches a linked screen edge (normal mouse glide).
	OnEdgeHit func(edge identity.Edge, normPos float32)
	// EdgeFilesDropped fires when files/folders are dropped onto the glowing native edge portal.
	OnEdgeFilesDropped func(edge identity.Edge, normPos float32, paths []string)
	// LocalEdgeDragFX fires when local file dragging arms, hovers, bursts, or clears a linked edge
	// so the Engine can mirror the exact visual glow + cursor height onto the connected peer simultaneously!
	OnLocalEdgeDragFX func(edge identity.Edge, normPos float32, phase string)
	// CapturedMouseRel fires while in ControllingRemote mode (physical mouse deltas).
	OnCapturedMouseRel func(dx, dy int16)
	// CapturedMouseButton fires while in ControllingRemote mode.
	OnCapturedMouseButton func(button uint8, down bool)
	// CapturedMouseWheel fires while in ControllingRemote mode.
	OnCapturedMouseWheel func(dx, dy int16)
	// CapturedKey fires while in ControllingRemote mode (canonical USB HID keycode).
	OnCapturedKey func(hid uint16, down bool, mods uint16)
	// EmergencyEscape fires on Ctrl+Alt+Shift+Esc (or Ctrl+Option+Shift+Esc).
	OnEmergencyEscape func()
	// PhysicalActivity fires when real non-injected hardware input occurs while ControlledByRemote.
	OnPhysicalActivity func()
	// ClipboardChanged fires when the local user copies new text, image, or files.
	OnClipboardChanged func(content clipboard.Content)
	// QuitRequested fires when the user clicks Quit in the tray/menu bar.
	OnQuitRequested func()
}

// Driver abstracts all macOS / Windows native OS functionality behind one clean interface.
type Driver interface {
	// Start initializes OS hooks, tray/menu bar, and edge drop portals.
	// uiURL is the authenticated localhost URL of the embedded control panel.
	Start(uiURL string, cb Callbacks) error
	// RunMainLoop blocks on the OS GUI main thread (macOS NSApp / Windows tray message loop) until Stop.
	RunMainLoop()
	// Stop tears down hooks, portals, and exits the main loop cleanly.
	Stop()

	// ScreenSize returns the primary display dimensions in logical points/pixels.
	ScreenSize() (width, height int)
	// SetLinkedEdges informs the OS layer which screen edges have an active connected neighbor
	// (so edge hit detection & glowing edge drop portals only activate on live linked edges).
	SetLinkedEdges(edges map[identity.Edge]bool)

	// SetRemoteCapture locks/hides the local cursor and captures mouse/keyboard when active == true.
	SetRemoteCapture(active bool)
	// SetControlledByRemote enables physical-activity reclaim detection while remote events arrive.
	SetControlledByRemote(active bool)

	// Input injection (tagged with GLID magic marker so hooks never re-capture injected events).
	WarpCursorNormalized(normX, normY float32)
	InjectMouseMoveRel(dx, dy int16) (hitEdge identity.Edge, normPos float32)
	InjectMouseButton(button uint8, down bool)
	InjectMouseWheel(dx, dy int16)
	InjectKey(hid uint16, down bool, mods uint16)

	// Native clipboard write (marks change internally so watcher suppresses echo).
	SetClipboard(content clipboard.Content) error

	// Synchronized aurora edge portal & drop shockwave visuals (works for both send & receive sides).
	SetEdgeFX(state EdgeFXState)

	// Mini cursor-adjacent floating file pill with progress & native drag-out support.
	ShowFloatingCard(state FloatingCardState)
	HideFloatingCard()

	// OS tray badge / open control panel / permissions / file reveal helpers.
	OpenControlPanel()
	RevealInFileManager(path string)
	CheckPermissions() PermissionStatus
	RequestPermissions()
	UpdateTrayStatus(connectedCount int, activeTransfers []transfer.Progress)
}
