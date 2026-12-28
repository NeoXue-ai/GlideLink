//go:build windows

package windows

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/NeoXue-ai/GlideLink/internal/clipboard"
	"github.com/NeoXue-ai/GlideLink/internal/identity"
	"github.com/NeoXue-ai/GlideLink/internal/platform"
	"github.com/NeoXue-ai/GlideLink/internal/protocol"
	"github.com/NeoXue-ai/GlideLink/internal/transfer"
)

var globalDriver *Driver

// Driver implements platform.Driver on Windows 10/11 using pure-Go Win32 DLL calls (zero CGo).
type Driver struct {
	uiURL string
	cb    platform.Callbacks

	linkedMu    sync.RWMutex
	linkedEdges map[identity.Edge]bool

	capturing      atomic.Bool
	capturePending atomic.Bool
	controlled     atomic.Bool
	leftDown       atomic.Bool
	edgeHitPending atomic.Bool
	ignoreClip     atomic.Int32

	captureIgnoreUntilNano atomic.Int64
	edgeCooldownUntilNano  atomic.Int64
	lastWarpNano           atomic.Int64
	lastInjectNano         atomic.Int64
	ignoreClipUntilNano    atomic.Int64

	clipWriteMu sync.Mutex
	pendingClip *clipboard.Content

	virtualMu   sync.Mutex
	virtualX    int32
	virtualY    int32
	physAccum   int32
	physLastX   int32
	physLastY   int32
	physHasLast bool
	physLastNs  int64

	anchorX atomic.Int32
	anchorY atomic.Int32
	cachedW atomic.Int32
	cachedH atomic.Int32

	trayHwnd          uintptr
	captureHwnd       uintptr
	fxHwnd            uintptr
	portalHwnd        uintptr
	cardHwnd          uintptr
	mouseHook         uintptr
	kbdHook           uintptr
	msgTaskbarCreated uint32
	lastTrayTip       string

	activePortalEdge identity.Edge
	pendingPortal    atomic.Int32 // 0=none, 1=L, 2=R, 3=T, 4=B
	localDragFXOn    atomic.Bool
	lastDropNano     atomic.Int64

	fxMu             sync.Mutex
	pendingFX        *platform.EdgeFXState
	fx               edgeFXRenderer
	lastLocalFX      atomic.Int64
	lastLocalFXPhase atomic.Int32

	cardMu    sync.RWMutex
	cardState platform.FloatingCardState

	readyCh chan error
}

func New() *Driver {
	return &Driver{
		linkedEdges: make(map[identity.Edge]bool),
		readyCh:     make(chan error, 1),
	}
}

func (d *Driver) Start(uiURL string, cb platform.Callbacks) error {
	d.uiURL = uiURL
	d.cb = cb
	globalDriver = d
	return nil
}

func (d *Driver) RunMainLoop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	enablePerMonitorDPI()
	d.refreshScreenSize()
	ensureOLEDragVtables()
	defer procOleUninitialize.Call()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	d.createWindows(hInst)
	d.installHooks(hInst)
	d.addTrayIcon("GlideLink — 同 Wi-Fi 无缝鼠键与文件互联")
	procAddClipboardFormatListener.Call(d.trayHwnd)

	var m msg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}

	procRemoveClipboardFormatListener.Call(d.trayHwnd)
	d.removeTrayIcon()
	if d.mouseHook != 0 {
		procUnhookWindowsHookEx.Call(d.mouseHook)
	}
	if d.kbdHook != 0 {
		procUnhookWindowsHookEx.Call(d.kbdHook)
	}
}

func (d *Driver) Stop() {
	d.capturing.Store(false)
	d.capturePending.Store(false)
	d.controlled.Store(false)
	if d.trayHwnd != 0 {
		procPostMessageW.Call(d.trayHwnd, wmAppStop, 0, 0)
	}
}

func (d *Driver) refreshScreenSize() (int, int) {
	w, _, _ := procGetSystemMetrics.Call(smCxScreen)
	h, _, _ := procGetSystemMetrics.Call(smCyScreen)
	if w == 0 || h == 0 {
		w, h = 1920, 1080
	}
	d.cachedW.Store(int32(w))
	d.cachedH.Store(int32(h))
	return int(w), int(h)
}

func (d *Driver) ScreenSize() (int, int) {
	w := int(d.cachedW.Load())
	h := int(d.cachedH.Load())
	if w > 0 && h > 0 {
		return w, h
	}
	return d.refreshScreenSize()
}

func (d *Driver) SetLinkedEdges(edges map[identity.Edge]bool) {
	d.linkedMu.Lock()
	d.linkedEdges = make(map[identity.Edge]bool, len(edges))
	for k, v := range edges {
		d.linkedEdges[k] = v
	}
	d.linkedMu.Unlock()
}

func (d *Driver) isEdgeLinked(e identity.Edge) bool {
	d.linkedMu.RLock()
	v := d.linkedEdges[e]
	d.linkedMu.RUnlock()
	return v
}

func (d *Driver) SetRemoteCapture(active bool) {
	d.edgeHitPending.Store(false)
	now := time.Now().UnixNano()
	if active {
		// Swallow local mouse moves immediately while the UI thread places the invisible cursor-hiding window & anchor
		d.capturePending.Store(true)
		if d.trayHwnd != 0 {
			procPostMessageW.Call(d.trayHwnd, wmAppCaptureState, 1, 0)
		}
	} else {
		d.edgeCooldownUntilNano.Store(now + int64(400*time.Millisecond))
		d.capturing.Store(false)
		d.capturePending.Store(false)
		if d.trayHwnd != 0 {
			procPostMessageW.Call(d.trayHwnd, wmAppCaptureState, 0, 0)
		}
	}
}

func (d *Driver) SetControlledByRemote(active bool) {
	now := time.Now().UnixNano()
	if active {
		d.refreshScreenSize()
		d.lastWarpNano.Store(now)
		d.lastInjectNano.Store(now)
		d.virtualMu.Lock()
		d.physAccum = 0
		d.physHasLast = false
		d.virtualMu.Unlock()
	} else {
		d.edgeCooldownUntilNano.Store(now + int64(380*time.Millisecond))
		d.virtualMu.Lock()
		d.physAccum = 0
		d.physHasLast = false
		d.virtualMu.Unlock()
	}
	d.controlled.Store(active)
}

func (d *Driver) WarpCursorNormalized(normX, normY float32) {
	w, h := d.refreshScreenSize()
	x := int32(clamp01(normX) * float32(w-1))
	y := int32(clamp01(normY) * float32(h-1))
	d.virtualMu.Lock()
	d.virtualX = x
	d.virtualY = y
	d.physAccum = 0
	d.physHasLast = false
	d.virtualMu.Unlock()
	now := time.Now().UnixNano()
	d.lastWarpNano.Store(now)
	d.lastInjectNano.Store(now)
	d.captureIgnoreUntilNano.Store(now + int64(25*time.Millisecond))
	procSetCursorPos.Call(uintptr(x), uintptr(y))
}

func (d *Driver) InjectMouseMoveRel(dx, dy int16) (identity.Edge, float32) {
	if !d.controlled.Load() {
		return "", 0.5
	}
	w, h := d.ScreenSize()
	// Track exact virtual cursor position in memory (eliminates stale GetCursorPos rubber-banding!)
	d.virtualMu.Lock()
	nx := d.virtualX + int32(dx)
	ny := d.virtualY + int32(dy)

	var hit identity.Edge
	var normPos float32 = 0.5
	if nx <= 0 && d.isEdgeLinked(identity.EdgeLeft) {
		hit = identity.EdgeLeft
		normPos = clamp01(float32(ny) / float32(h))
		nx = 2
	} else if nx >= int32(w-1) && d.isEdgeLinked(identity.EdgeRight) {
		hit = identity.EdgeRight
		normPos = clamp01(float32(ny) / float32(h))
		nx = int32(w - 3)
	} else if ny <= 0 && d.isEdgeLinked(identity.EdgeTop) {
		hit = identity.EdgeTop
		normPos = clamp01(float32(nx) / float32(w))
		ny = 2
	} else if ny >= int32(h-1) && d.isEdgeLinked(identity.EdgeBottom) {
		hit = identity.EdgeBottom
		normPos = clamp01(float32(nx) / float32(w))
		ny = int32(h - 3)
	}

	if nx < 0 {
		nx = 0
	}
	if nx >= int32(w) {
		nx = int32(w - 1)
	}
	if ny < 0 {
		ny = 0
	}
	if ny >= int32(h) {
		ny = int32(h - 1)
	}
	d.virtualX = nx
	d.virtualY = ny
	d.virtualMu.Unlock()

	d.lastInjectNano.Store(time.Now().UnixNano())
	absX := int32((int64(nx) * 65535) / int64(max1(w-1)))
	absY := int32((int64(ny) * 65535) / int64(max1(h-1)))
	inp := mouseInputUnion{
		Type: inputMouse,
		Mi: mouseInput{
			Dx:          absX,
			Dy:          absY,
			DwFlags:     mouseEventfMove | mouseEventfAbsolute,
			DwExtraInfo: glMagicTag,
		},
	}
	procSendInput.Call(1, uintptr(unsafe.Pointer(&inp)), unsafe.Sizeof(inp))
	return hit, normPos
}

func (d *Driver) InjectMouseButton(button uint8, down bool) {
	if down && !d.controlled.Load() {
		return
	}
	d.lastInjectNano.Store(time.Now().UnixNano())
	var flags uint32
	var mdata uint32
	switch button {
	case protocol.MouseLeft:
		if down {
			flags = mouseEventfLeftDown
		} else {
			flags = mouseEventfLeftUp
		}
	case protocol.MouseRight:
		if down {
			flags = mouseEventfRightDown
		} else {
			flags = mouseEventfRightUp
		}
	case protocol.MouseMiddle:
		if down {
			flags = mouseEventfMiddleDown
		} else {
			flags = mouseEventfMiddleUp
		}
	case protocol.MouseX1:
		mdata = 1
		if down {
			flags = mouseEventfXDown
		} else {
			flags = mouseEventfXUp
		}
	case protocol.MouseX2:
		mdata = 2
		if down {
			flags = mouseEventfXDown
		} else {
			flags = mouseEventfXUp
		}
	default:
		return
	}
	inp := mouseInputUnion{
		Type: inputMouse,
		Mi: mouseInput{
			MouseData:   mdata,
			DwFlags:     flags,
			DwExtraInfo: glMagicTag,
		},
	}
	procSendInput.Call(1, uintptr(unsafe.Pointer(&inp)), unsafe.Sizeof(inp))
}

func (d *Driver) InjectMouseWheel(dx, dy int16) {
	if !d.controlled.Load() {
		return
	}
	d.lastInjectNano.Store(time.Now().UnixNano())
	if dy != 0 {
		inp := mouseInputUnion{
			Type: inputMouse,
			Mi: mouseInput{
				MouseData:   uint32(int32(dy) * 15),
				DwFlags:     mouseEventfWheel,
				DwExtraInfo: glMagicTag,
			},
		}
		procSendInput.Call(1, uintptr(unsafe.Pointer(&inp)), unsafe.Sizeof(inp))
	}
	if dx != 0 {
		inp := mouseInputUnion{
			Type: inputMouse,
			Mi: mouseInput{
				MouseData:   uint32(int32(-dx) * 15),
				DwFlags:     mouseEventfHWheel,
				DwExtraInfo: glMagicTag,
			},
		}
		procSendInput.Call(1, uintptr(unsafe.Pointer(&inp)), unsafe.Sizeof(inp))
	}
}

func (d *Driver) InjectKey(hid uint16, down bool, mods uint16) {
	if down && !d.controlled.Load() {
		return
	}
	d.lastInjectNano.Store(time.Now().UnixNano())
	vk, ok := protocol.HIDToWinVK(hid)
	if !ok {
		return
	}
	scan, _, _ := procMapVirtualKeyW.Call(uintptr(vk), 0)
	var flags uint32
	if isExtendedVK(vk) {
		flags |= keyEventfExtendedKey
	}
	if !down {
		flags |= keyEventfKeyUp
	}
	inp := keybdInputUnion{
		Type: inputKeyboard,
		Ki: keybdInput{
			WVk:         vk,
			WScan:       uint16(scan),
			DwFlags:     flags,
			DwExtraInfo: glMagicTag,
		},
	}
	procSendInput.Call(1, uintptr(unsafe.Pointer(&inp)), unsafe.Sizeof(inp))
}

func (d *Driver) SetClipboard(content clipboard.Content) error {
	cp := content
	d.clipWriteMu.Lock()
	d.pendingClip = &cp
	d.clipWriteMu.Unlock()
	if d.trayHwnd != 0 {
		procPostMessageW.Call(d.trayHwnd, wmAppSetClipboard, 0, 0)
		return nil
	}
	d.ignoreClip.Add(1)
	err := writeNativeClipboard(0, content)
	if err != nil {
		d.ignoreClip.Add(-1)
	}
	return err
}

func (d *Driver) SetEdgeFX(state platform.EdgeFXState) {
	cp := state
	d.fxMu.Lock()
	d.pendingFX = &cp
	d.fxMu.Unlock()
	if d.trayHwnd != 0 {
		procPostMessageW.Call(d.trayHwnd, wmAppEdgeFX, 0, 0)
	}
}

func (d *Driver) ShowFloatingCard(state platform.FloatingCardState) {
	d.cardMu.Lock()
	d.cardState = state
	d.cardMu.Unlock()
	if d.trayHwnd != 0 {
		procPostMessageW.Call(d.trayHwnd, wmAppShowCard, 0, 0)
	}
}

func (d *Driver) HideFloatingCard() {
	if d.trayHwnd != 0 {
		procPostMessageW.Call(d.trayHwnd, wmAppHideCard, 0, 0)
	}
}

func (d *Driver) OpenControlPanel() {
	if d.uiURL == "" {
		return
	}
	// Prefer sleek frameless Edge App window (built into every Win10/11), fallback to default browser
	edgePaths := []string{
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
	}
	for _, ep := range edgePaths {
		cmd := exec.Command(ep, "--app="+d.uiURL, "--window-size=460,700")
		if err := cmd.Start(); err == nil {
			return
		}
	}
	_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", d.uiURL).Start()
}

func (d *Driver) RevealInFileManager(path string) {
	if path == "" {
		return
	}
	_ = exec.Command("explorer.exe", "/select,", filepath.Clean(path)).Start()
}

func (d *Driver) CheckPermissions() platform.PermissionStatus {
	return platform.PermissionStatus{
		AccessibilityGranted: true,
		FirewallHint:         "若局域网发现不到设备，可点下方按钮一键放行 Windows 私有网络防火墙。",
	}
}

func (d *Driver) RequestPermissions() {
	// One-click elevated Windows Firewall rule helper for LAN discovery + dual TLS + UDP fast-path ports (all profiles)
	args := `/c netsh advfirewall firewall delete rule name="GlideLink-LAN-UDP" >nul 2>&1 & ` +
		`netsh advfirewall firewall delete rule name="GlideLink-LAN-TCP" >nul 2>&1 & ` +
		`netsh advfirewall firewall add rule name="GlideLink-LAN-UDP" dir=in action=allow protocol=UDP localport=41890,41893 profile=private,domain,public & ` +
		`netsh advfirewall firewall add rule name="GlideLink-LAN-TCP" dir=in action=allow protocol=TCP localport=41891-41892 profile=private,domain,public`
	procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(utf16Ptr("runas"))),
		uintptr(unsafe.Pointer(utf16Ptr("cmd.exe"))),
		uintptr(unsafe.Pointer(utf16Ptr(args))),
		0,
		swHide,
	)
}

func (d *Driver) UpdateTrayStatus(connectedCount int, activeTransfers []transfer.Progress) {
	if d.trayHwnd == 0 {
		return
	}
	transferring := uintptr(0)
	for _, t := range activeTransfers {
		if t.Status == "transferring" {
			transferring = 1
			break
		}
	}
	procPostMessageW.Call(d.trayHwnd, wmAppUpdateTray, uintptr(connectedCount), transferring)
}

// --- Win32 Windows, Tray & Low-Level Hook Implementation ---

func (d *Driver) createWindows(hInst uintptr) {
	tcm, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(utf16Ptr("TaskbarCreated"))))
	d.msgTaskbarCreated = uint32(tcm)

	trayClass := utf16Ptr("GlideLinkTrayWnd")
	wcTray := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   syscall.NewCallback(trayWndProc),
		HInstance:     hInst,
		LpszClassName: trayClass,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcTray)))
	d.trayHwnd, _, _ = procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(trayClass)), uintptr(unsafe.Pointer(utf16Ptr("GlideLink"))), 0, 0, 0, 0, 0, 0, 0, hInst, 0)

	// Invisible topmost cursor-hiding anchor window (alpha=1/255: invisible to eye, 100% hit-testable,
	// WM_SETCURSOR sets NULL cursor -> hides Windows cursor cleanly without mutating global system cursors!)
	captureClass := utf16Ptr("GlideLinkCaptureWnd")
	blackBrush, _, _ := procCreateSolidBrush.Call(0)
	wcCapture := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   syscall.NewCallback(captureWndProc),
		HInstance:     hInst,
		HCursor:       0,
		HbrBackground: blackBrush,
		LpszClassName: captureClass,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcCapture)))
	d.captureHwnd, _, _ = procCreateWindowExW.Call(
		wsExTopmost|wsExToolWin|wsExLayered|wsExNoAct,
		uintptr(unsafe.Pointer(captureClass)),
		uintptr(unsafe.Pointer(utf16Ptr("GlideLinkCapture"))),
		wsPopup,
		0, 0, 120, 120, 0, 0, hInst, 0,
	)
	procSetLayeredWindowAttributes.Call(d.captureHwnd, 0, 1, lwaAlpha)

	// 60fps per-pixel-alpha click-through Aurora Wormhole FX window (UpdateLayeredWindow ULW_ALPHA)
	fxClass := utf16Ptr("GlideLinkFXWnd")
	wcFX := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   syscall.NewCallback(fxWndProc),
		HInstance:     hInst,
		LpszClassName: fxClass,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcFX)))
	d.fxHwnd, _, _ = procCreateWindowExW.Call(
		wsExTopmost|wsExToolWin|wsExLayered|wsExTransparent|wsExNoAct,
		uintptr(unsafe.Pointer(fxClass)),
		uintptr(unsafe.Pointer(utf16Ptr("GlideLinkFX"))),
		wsPopup,
		0, 0, 270, 680, 0, 0, hInst, 0,
	)

	// Invisible WM_DROPFILES drop catcher (alpha=1/255: invisible to eye, 100% receives Explorer drops;
	// all aurora glow & capsule visuals are rendered by click-through d.fxHwnd above!)
	portalClass := utf16Ptr("GlideLinkPortalWnd")
	wcPortal := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   syscall.NewCallback(portalWndProc),
		HInstance:     hInst,
		LpszClassName: portalClass,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcPortal)))
	d.portalHwnd, _, _ = procCreateWindowExW.Call(
		wsExTopmost|wsExToolWin|wsExLayered|wsExAccept|wsExNoAct,
		uintptr(unsafe.Pointer(portalClass)),
		uintptr(unsafe.Pointer(utf16Ptr("GlideLinkDrop"))),
		wsPopup,
		0, 0, 76, 400, 0, 0, hInst, 0,
	)
	procSetLayeredWindowAttributes.Call(d.portalHwnd, 0, 1, lwaAlpha)
	procDragAcceptFiles.Call(d.portalHwnd, 1)

	cardClass := utf16Ptr("GlideLinkCardWnd")
	wcCard := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   syscall.NewCallback(cardWndProc),
		HInstance:     hInst,
		LpszClassName: cardClass,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcCard)))
	d.cardHwnd, _, _ = procCreateWindowExW.Call(
		wsExTopmost|wsExToolWin|wsExLayered|wsExNoAct,
		uintptr(unsafe.Pointer(cardClass)),
		uintptr(unsafe.Pointer(utf16Ptr("GlideLinkCard"))),
		wsPopup,
		0, 0, 340, 82, 0, 0, hInst, 0,
	)
	procSetLayeredWindowAttributes.Call(d.cardHwnd, 0, 240, lwaAlpha)
}

func (d *Driver) installHooks(hInst uintptr) {
	d.mouseHook, _, _ = procSetWindowsHookExW.Call(whMouseLL, syscall.NewCallback(lowLevelMouseProc), hInst, 0)
	d.kbdHook, _, _ = procSetWindowsHookExW.Call(whKeyboardLL, syscall.NewCallback(lowLevelKeyboardProc), hInst, 0)
}

func (d *Driver) addTrayIcon(tip string) {
	d.lastTrayTip = tip
	hIcon := createGlideLinkTrayIcon()
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.Hwnd = d.trayHwnd
	nid.UID = 1
	nid.UFlags = nifMessage | nifIcon | nifTip
	nid.UCallbackMessage = wmAppTray
	nid.HIcon = hIcon
	copy(nid.SzTip[:], syscall.StringToUTF16(tip))
	procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
}

func (d *Driver) modifyTrayTip(tip string) {
	d.lastTrayTip = tip
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.Hwnd = d.trayHwnd
	nid.UID = 1
	nid.UFlags = nifTip
	copy(nid.SzTip[:], syscall.StringToUTF16(tip))
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func (d *Driver) removeTrayIcon() {
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.Hwnd = d.trayHwnd
	nid.UID = 1
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

func fxWndProc(hwnd uintptr, message uint32, wParam, lParam uintptr) uintptr {
	d := globalDriver
	if message == wmTimer && wParam == timerIDEdgeFX && d != nil {
		d.tickEdgeFXOnUI()
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(message), wParam, lParam)
	return r
}

func captureWndProc(hwnd uintptr, message uint32, wParam, lParam uintptr) uintptr {
	switch message {
	case wmNCHitTest:
		return htClient
	case wmSetCursor:
		procSetCursor.Call(0)
		return 1
	case wmMouseActivate:
		return maNoActivate
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(message), wParam, lParam)
	return r
}

func trayWndProc(hwnd uintptr, message uint32, wParam, lParam uintptr) uintptr {
	d := globalDriver
	if d != nil && d.msgTaskbarCreated != 0 && message == d.msgTaskbarCreated {
		tip := d.lastTrayTip
		if tip == "" {
			tip = "GlideLink — 同 Wi-Fi 无缝鼠键与文件互联"
		}
		d.addTrayIcon(tip)
		return 0
	}
	switch message {
	case wmAppCaptureState:
		if wParam == 1 {
			if !d.capturePending.Load() && !d.capturing.Load() {
				return 0
			}
			w, h := d.refreshScreenSize()
			ax := int32(w / 2)
			ay := int32(h / 2)
			d.anchorX.Store(ax)
			d.anchorY.Store(ay)
			// Show invisible NULL-cursor topmost window FIRST, then move cursor onto it -> ZERO visible center jump!
			procSetWindowPos.Call(d.captureHwnd, hwndTopmost, uintptr(ax-60), uintptr(ay-60), 120, 120, swpNoActivate|swpShowWindow)
			procSetCursorPos.Call(uintptr(ax), uintptr(ay))
			procPostMessageW.Call(d.captureHwnd, wmSetCursor, d.captureHwnd, htClient)
			d.captureIgnoreUntilNano.Store(time.Now().UnixNano() + int64(20*time.Millisecond))
			d.capturing.Store(true)
			d.capturePending.Store(false)
		} else {
			procShowWindow.Call(d.captureHwnd, swHide)
		}
		return 0

	case wmAppTray:
		if lParam == wmLButtonUp {
			go d.OpenControlPanel()
		} else if lParam == wmRButtonUp {
			menu, _, _ := procCreatePopupMenu.Call()
			procAppendMenuW.Call(menu, mfString, menuIDOpenPanel, uintptr(unsafe.Pointer(utf16Ptr("打开 GlideLink 控制面板"))))
			procAppendMenuW.Call(menu, mfSeparator, 0, 0)
			procAppendMenuW.Call(menu, mfString, menuIDQuit, uintptr(unsafe.Pointer(utf16Ptr("退出 GlideLink"))))
			var pt point
			procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
			procSetForegroundWindow.Call(hwnd)
			cmd, _, _ := procTrackPopupMenu.Call(menu, tpmRightButton|tpmBottomAlign|tpmReturnCmd, uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0)
			procDestroyMenu.Call(menu)
			if cmd == menuIDOpenPanel {
				go d.OpenControlPanel()
			} else if cmd == menuIDQuit && d.cb.OnQuitRequested != nil {
				go d.cb.OnQuitRequested()
			}
		}
		return 0

	case wmClipboardUpdate:
		if time.Now().UnixNano() < d.ignoreClipUntilNano.Load() {
			return 0
		}
		if cur := d.ignoreClip.Load(); cur > 0 {
			d.ignoreClip.Add(-1)
			return 0
		}
		if c, ok := readNativeClipboard(hwnd); ok && d.cb.OnClipboardChanged != nil {
			go d.cb.OnClipboardChanged(c)
		}
		return 0

	case wmAppSetClipboard:
		d.clipWriteMu.Lock()
		cp := d.pendingClip
		d.pendingClip = nil
		d.clipWriteMu.Unlock()
		if cp != nil {
			d.ignoreClip.Add(1)
			d.ignoreClipUntilNano.Store(time.Now().UnixNano() + int64(380*time.Millisecond))
			if err := writeNativeClipboard(hwnd, *cp); err != nil {
				d.ignoreClip.Add(-1)
			}
		}
		return 0

	case wmAppEdgeFX:
		d.fxMu.Lock()
		st := d.pendingFX
		d.pendingFX = nil
		d.fxMu.Unlock()
		if st != nil {
			d.applyEdgeFXOnUI(*st)
		}
		return 0

	case wmAppUpdatePortal:
		code := d.pendingPortal.Load()
		d.showPortalOnEdge(codeToEdge(code))
		return 0

	case wmAppShowCard:
		d.cardMu.RLock()
		st := d.cardState
		d.cardMu.RUnlock()
		d.positionAndShowCard(st)
		return 0

	case wmAppHideCard:
		procShowWindow.Call(d.cardHwnd, swHide)
		return 0

	case wmAppUpdateTray:
		cnt := int(wParam)
		if lParam != 0 {
			d.modifyTrayTip("GlideLink — 正在传输文件...")
		} else if cnt > 0 {
			d.modifyTrayTip(fmt.Sprintf("GlideLink — 已连接 %d 台设备", cnt))
		} else {
			d.modifyTrayTip("GlideLink — 等待局域网设备连接")
		}
		return 0

	case wmAppStop:
		d.fx.destroy()
		procDestroyWindow.Call(d.fxHwnd)
		procDestroyWindow.Call(d.captureHwnd)
		procDestroyWindow.Call(d.portalHwnd)
		procDestroyWindow.Call(d.cardHwnd)
		procDestroyWindow.Call(hwnd)
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(message), wParam, lParam)
	return r
}

func portalWndProc(hwnd uintptr, message uint32, wParam, lParam uintptr) uintptr {
	d := globalDriver
	switch message {
	case wmPaint:
		d.paintPortal(hwnd)
		return 0
	case wmDropFiles:
		hDrop := wParam
		cnt, _, _ := procDragQueryFileW.Call(hDrop, 0xFFFFFFFF, 0, 0)
		paths := make([]string, 0, cnt)
		for i := uintptr(0); i < cnt; i++ {
			need, _, _ := procDragQueryFileW.Call(hDrop, i, 0, 0)
			if need == 0 || need > 32768 {
				continue
			}
			buf := make([]uint16, need+1)
			procDragQueryFileW.Call(hDrop, i, uintptr(unsafe.Pointer(&buf[0])), need+1)
			if s := strings.TrimSpace(syscall.UTF16ToString(buf)); s != "" {
				paths = append(paths, s)
			}
		}
		procDragFinish.Call(hDrop)
		d.lastDropNano.Store(time.Now().UnixNano())
		d.localDragFXOn.Store(false)
		d.lastLocalFXPhase.Store(0)
		d.pendingPortal.Store(0)
		edge := d.activePortalEdge
		d.showPortalOnEdge("")
		if len(paths) > 0 && edge != "" && d.cb.OnEdgeFilesDropped != nil {
			var pt point
			procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
			w, h := d.ScreenSize()
			normPos := float32(0.5)
			if edge == identity.EdgeLeft || edge == identity.EdgeRight {
				normPos = clamp01(float32(pt.Y) / float32(h))
			} else {
				normPos = clamp01(float32(pt.X) / float32(w))
			}
			go d.cb.OnEdgeFilesDropped(edge, normPos, paths)
		}
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(message), wParam, lParam)
	return r
}

func cardWndProc(hwnd uintptr, message uint32, wParam, lParam uintptr) uintptr {
	d := globalDriver
	switch message {
	case wmPaint:
		d.paintCard(hwnd)
		return 0
	case wmTimer:
		procKillTimer.Call(hwnd, 1)
		procShowWindow.Call(hwnd, swHide)
		return 0
	case wmLButtonDown:
		d.cardMu.RLock()
		st := d.cardState
		d.cardMu.RUnlock()
		if st.Status == "completed" && len(st.SavedPaths) > 0 {
			// Native OLE DoDragDrop: grab pill and drop straight into WeChat / Browser / Explorer!
			procKillTimer.Call(hwnd, 1)
			startNativeFileDrag(st.SavedPaths)
			procSetTimer.Call(hwnd, 1, 5000, 0)
		} else if st.Status == "failed" {
			procShowWindow.Call(hwnd, swHide)
		}
		return 0
	case wmRButtonUp:
		d.cardMu.RLock()
		st := d.cardState
		d.cardMu.RUnlock()
		if len(st.SavedPaths) > 0 {
			go d.RevealInFileManager(st.SavedPaths[0])
		}
		procShowWindow.Call(hwnd, swHide)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(message), wParam, lParam)
	return r
}

func lowLevelMouseProc(nCode int32, wParam, lParam uintptr) uintptr {
	d := globalDriver
	if nCode < 0 || d == nil {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
		return r
	}
	ms := (*msllHookStruct)(winPtr(lParam))
	if ms.Flags&llmhfInjected != 0 || ms.DwExtraInfo == glMagicTag {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
		return r
	}

	if wParam == wmLButtonDown {
		d.leftDown.Store(true)
	} else if wParam == wmLButtonUp {
		d.leftDown.Store(false)
		d.lastLocalFXPhase.Store(0)
		wasPortal := d.pendingPortal.Load() != 0
		wasFX := d.localDragFXOn.Swap(false)
		if wasPortal || wasFX {
			// Give Explorer WM_DROPFILES a brief 140ms window before clearing catcher/FX (if no drop occurred)
			go func() {
				time.Sleep(140 * time.Millisecond)
				if time.Since(time.Unix(0, d.lastDropNano.Load())) < 300*time.Millisecond {
					return
				}
				if d.pendingPortal.Swap(0) != 0 {
					procPostMessageW.Call(d.trayHwnd, wmAppUpdatePortal, 0, 0)
				}
				if d.cb.OnLocalEdgeDragFX != nil {
					d.cb.OnLocalEdgeDragFX("", 0.5, "idle")
				}
			}()
		}
	}

	now := time.Now().UnixNano()

	// Smooth touch-to-drive physical reclaim while controlled by a remote peer:
	// All SendInput remote moves set LLMHF_INJECTED and returned above, so we only need a short
	// 140ms post-warp grace window (SetCursorPos) + 14px cumulative real hardware movement (immune to
	// desk vibration, yet instant & tug-of-war-free even while the remote peer is actively moving!).
	if d.controlled.Load() {
		recentlyWarped := (now - d.lastWarpNano.Load()) < int64(140*time.Millisecond)
		if !recentlyWarped {
			reclaim := false
			if wParam == wmLButtonDown || wParam == wmRButtonDown || wParam == wmMButtonDown ||
				wParam == wmMouseWheel || wParam == wmMouseHWheel {
				reclaim = true
			} else if wParam == wmMouseMove {
				d.virtualMu.Lock()
				if (now - d.physLastNs) > int64(220*time.Millisecond) {
					d.physAccum = 0
					d.physHasLast = false
				}
				var step int32
				if d.physHasLast {
					step = abs32(ms.Pt.X-d.physLastX) + abs32(ms.Pt.Y-d.physLastY)
				} else {
					step = abs32(ms.Pt.X-d.virtualX) + abs32(ms.Pt.Y-d.virtualY)
				}
				d.physLastX = ms.Pt.X
				d.physLastY = ms.Pt.Y
				d.physHasLast = true
				d.physLastNs = now
				if step > 0 && step < 400 {
					d.physAccum += step
				} else if step >= 400 {
					d.physAccum = 10
				}
				if d.physAccum >= 10 {
					reclaim = true
					d.physAccum = 0
					d.physHasLast = false
				}
				d.virtualMu.Unlock()
			}
			if reclaim {
				d.controlled.Store(false)
				d.edgeCooldownUntilNano.Store(now + int64(380*time.Millisecond))
				if d.cb.OnPhysicalActivity != nil {
					go d.cb.OnPhysicalActivity()
				}
			}
		}
		r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
		return r
	}

	// While capture window + anchor are being positioned on the UI thread (<1ms), swallow cleanly
	if d.capturePending.Load() {
		return 1
	}

	// Remote capture mode: cursor is invisibly hidden inside captureHwnd at (anchorX, anchorY).
	// Returning 1 keeps the cursor pinned invisibly at anchor while preserving native Windows speed
	// and Precision Touchpad support with unclamped deltas in all 4 directions!
	if d.capturing.Load() {
		switch wParam {
		case wmMouseMove:
			if now < d.captureIgnoreUntilNano.Load() {
				return 1
			}
			dx := int16(ms.Pt.X - d.anchorX.Load())
			dy := int16(ms.Pt.Y - d.anchorY.Load())
			if dx != 0 || dy != 0 {
				if d.cb.OnCapturedMouseRel != nil {
					d.cb.OnCapturedMouseRel(dx, dy)
				}
			}
			return 1
		case wmLButtonDown:
			if d.cb.OnCapturedMouseButton != nil {
				d.cb.OnCapturedMouseButton(protocol.MouseLeft, true)
			}
			return 1
		case wmLButtonUp:
			if d.cb.OnCapturedMouseButton != nil {
				d.cb.OnCapturedMouseButton(protocol.MouseLeft, false)
			}
			return 1
		case wmRButtonDown:
			if d.cb.OnCapturedMouseButton != nil {
				d.cb.OnCapturedMouseButton(protocol.MouseRight, true)
			}
			return 1
		case wmRButtonUp:
			if d.cb.OnCapturedMouseButton != nil {
				d.cb.OnCapturedMouseButton(protocol.MouseRight, false)
			}
			return 1
		case wmMButtonDown:
			if d.cb.OnCapturedMouseButton != nil {
				d.cb.OnCapturedMouseButton(protocol.MouseMiddle, true)
			}
			return 1
		case wmMButtonUp:
			if d.cb.OnCapturedMouseButton != nil {
				d.cb.OnCapturedMouseButton(protocol.MouseMiddle, false)
			}
			return 1
		case wmXButtonDown, wmXButtonUp:
			xb := uint8(protocol.MouseX1)
			if (ms.MouseData >> 16) == 2 {
				xb = protocol.MouseX2
			}
			if d.cb.OnCapturedMouseButton != nil {
				d.cb.OnCapturedMouseButton(xb, wParam == wmXButtonDown)
			}
			return 1
		case wmMouseWheel:
			delta := int16(ms.MouseData>>16) / 8
			if d.cb.OnCapturedMouseWheel != nil {
				d.cb.OnCapturedMouseWheel(0, delta)
			}
			return 1
		case wmMouseHWheel:
			delta := int16(ms.MouseData>>16) / 8
			if d.cb.OnCapturedMouseWheel != nil {
				d.cb.OnCapturedMouseWheel(-delta, 0)
			}
			return 1
		}
	}

	// Local mode: synchronized dual-screen edge drag FX + drop portal OR normal cursor edge transition
	if wParam == wmMouseMove {
		w, h := d.ScreenSize()
		if d.leftDown.Load() {
			var near int32
			var edge identity.Edge
			var normPos float32 = 0.5
			var dist int32 = 99999
			armMargin := int32(220)
			hoverMargin := int32(76)

			if d.isEdgeLinked(identity.EdgeLeft) && ms.Pt.X <= armMargin {
				near = 1
				edge = identity.EdgeLeft
				normPos = clamp01(float32(ms.Pt.Y) / float32(h))
				dist = ms.Pt.X
			} else if d.isEdgeLinked(identity.EdgeRight) && ms.Pt.X >= int32(w)-armMargin {
				near = 2
				edge = identity.EdgeRight
				normPos = clamp01(float32(ms.Pt.Y) / float32(h))
				dist = int32(w) - ms.Pt.X
			} else if d.isEdgeLinked(identity.EdgeTop) && ms.Pt.Y <= armMargin {
				near = 3
				edge = identity.EdgeTop
				normPos = clamp01(float32(ms.Pt.X) / float32(w))
				dist = ms.Pt.Y
			} else if d.isEdgeLinked(identity.EdgeBottom) && ms.Pt.Y >= int32(h)-armMargin {
				near = 4
				edge = identity.EdgeBottom
				normPos = clamp01(float32(ms.Pt.X) / float32(w))
				dist = int32(h) - ms.Pt.Y
			}

			if d.pendingPortal.Swap(near) != near {
				procPostMessageW.Call(d.trayHwnd, wmAppUpdatePortal, 0, 0)
			}
			if edge != "" {
				d.localDragFXOn.Store(true)
				// Match portalHwnd's exact 96% x 76px hitbox pixel-for-pixel -> locked glow = 100% drop guaranteed!
				phase := "armed"
				phaseCode := int32(1)
				if dist <= hoverMargin && normPos >= 0.02 && normPos <= 0.98 {
					phase = "hover"
					phaseCode = 2
				}
				phaseChanged := d.lastLocalFXPhase.Swap(phaseCode) != phaseCode
				if phaseChanged || now-d.lastLocalFX.Load() >= int64(28*time.Millisecond) {
					d.lastLocalFX.Store(now)
					if d.cb.OnLocalEdgeDragFX != nil {
						go d.cb.OnLocalEdgeDragFX(edge, normPos, phase)
					}
				}
			} else if d.localDragFXOn.Swap(false) {
				d.lastLocalFXPhase.Store(0)
				if d.cb.OnLocalEdgeDragFX != nil {
					go d.cb.OnLocalEdgeDragFX("", 0.5, "idle")
				}
			}
		} else {
			if now < d.edgeCooldownUntilNano.Load() || d.edgeHitPending.Load() {
				r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
				return r
			}
			var hit identity.Edge
			var normPos float32 = 0.5
			if d.isEdgeLinked(identity.EdgeLeft) && ms.Pt.X <= 0 {
				hit = identity.EdgeLeft
				normPos = clamp01(float32(ms.Pt.Y) / float32(h))
			} else if d.isEdgeLinked(identity.EdgeRight) && ms.Pt.X >= int32(w-1) {
				hit = identity.EdgeRight
				normPos = clamp01(float32(ms.Pt.Y) / float32(h))
			} else if d.isEdgeLinked(identity.EdgeTop) && ms.Pt.Y <= 0 {
				hit = identity.EdgeTop
				normPos = clamp01(float32(ms.Pt.X) / float32(w))
			} else if d.isEdgeLinked(identity.EdgeBottom) && ms.Pt.Y >= int32(h-1) {
				hit = identity.EdgeBottom
				normPos = clamp01(float32(ms.Pt.X) / float32(w))
			}
			if hit != "" && d.cb.OnEdgeHit != nil {
				d.edgeHitPending.Store(true)
				d.edgeCooldownUntilNano.Store(now + int64(300*time.Millisecond))
				go d.cb.OnEdgeHit(hit, normPos)
			}
		}
	}

	r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
	return r
}

func lowLevelKeyboardProc(nCode int32, wParam, lParam uintptr) uintptr {
	d := globalDriver
	if nCode < 0 || d == nil {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
		return r
	}
	kb := (*kbdllHookStruct)(winPtr(lParam))
	if kb.Flags&llkhfInjected != 0 || kb.DwExtraInfo == glMagicTag {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
		return r
	}

	down := wParam == wmKeyDown || wParam == wmSysKeyDown
	if d.controlled.Load() && down {
		if (time.Now().UnixNano() - d.lastWarpNano.Load()) >= int64(140*time.Millisecond) {
			d.controlled.Store(false)
			d.edgeCooldownUntilNano.Store(time.Now().UnixNano() + int64(380*time.Millisecond))
			if d.cb.OnPhysicalActivity != nil {
				go d.cb.OnPhysicalActivity()
			}
		}
		r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
		return r
	}

	if d.capturePending.Load() || d.capturing.Load() {
		mods := currentWinModMask()
		// Emergency escape: Ctrl + Alt + Shift + Esc (0x1B)
		if down && kb.VkCode == 0x1B && (mods&(protocol.ModCtrl|protocol.ModAlt|protocol.ModShift)) == (protocol.ModCtrl|protocol.ModAlt|protocol.ModShift) {
			if d.cb.OnEmergencyEscape != nil {
				go d.cb.OnEmergencyEscape()
			}
			return 1
		}
		if hid := protocol.WinVKToHID(uint16(kb.VkCode)); hid != protocol.HIDNone && d.cb.OnCapturedKey != nil {
			d.cb.OnCapturedKey(hid, down, mods)
		}
		return 1
	}

	r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
	return r
}

func currentWinModMask() uint16 {
	var m uint16
	keyDown := func(vk uintptr) bool {
		r, _, _ := procGetAsyncKeyState.Call(vk)
		return r&0x8000 != 0
	}
	if keyDown(0x10) {
		m |= protocol.ModShift
	}
	if keyDown(0x11) {
		m |= protocol.ModCtrl
	}
	if keyDown(0x12) {
		m |= protocol.ModAlt
	}
	if keyDown(0x5B) || keyDown(0x5C) {
		m |= protocol.ModMeta
	}
	return m
}

func codeToEdge(code int32) identity.Edge {
	switch code {
	case 1:
		return identity.EdgeLeft
	case 2:
		return identity.EdgeRight
	case 3:
		return identity.EdgeTop
	case 4:
		return identity.EdgeBottom
	default:
		return ""
	}
}

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

func max1(v int) int {
	if v < 1 {
		return 1
	}
	return v
}
