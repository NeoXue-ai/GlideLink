//go:build darwin

package darwin

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework CoreGraphics -framework ApplicationServices -framework WebKit
#include <stdlib.h>
#include "bridge.h"
*/
import "C"

import (
	"fmt"
	"strings"
	"sync"
	"unsafe"

	"github.com/NeoXue-ai/GlideLink/internal/clipboard"
	"github.com/NeoXue-ai/GlideLink/internal/identity"
	"github.com/NeoXue-ai/GlideLink/internal/platform"
	"github.com/NeoXue-ai/GlideLink/internal/protocol"
	"github.com/NeoXue-ai/GlideLink/internal/transfer"
)

var (
	cbMu     sync.RWMutex
	globalCB platform.Callbacks
)

// Driver implements platform.Driver natively on macOS using Cocoa, CoreGraphics, and WebKit.
type Driver struct{}

func New() *Driver { return &Driver{} }

func (d *Driver) Start(uiURL string, cb platform.Callbacks) error {
	cbMu.Lock()
	globalCB = cb
	cbMu.Unlock()

	cURL := C.CString(uiURL)
	defer C.free(unsafe.Pointer(cURL))
	C.gl_darwin_init(cURL)
	return nil
}

func (d *Driver) RunMainLoop() {
	C.gl_darwin_run_loop()
}

func (d *Driver) Stop() {
	C.gl_darwin_stop()
}

func (d *Driver) ScreenSize() (int, int) {
	var w, h C.int
	C.gl_darwin_screen_size(&w, &h)
	return int(w), int(h)
}

func (d *Driver) SetLinkedEdges(edges map[identity.Edge]bool) {
	mask := 0
	if edges[identity.EdgeLeft] {
		mask |= C.GL_EDGE_LEFT
	}
	if edges[identity.EdgeRight] {
		mask |= C.GL_EDGE_RIGHT
	}
	if edges[identity.EdgeTop] {
		mask |= C.GL_EDGE_TOP
	}
	if edges[identity.EdgeBottom] {
		mask |= C.GL_EDGE_BOTTOM
	}
	C.gl_darwin_set_linked_edges(C.int(mask))
}

func (d *Driver) SetRemoteCapture(active bool) {
	C.gl_darwin_set_remote_capture(C.bool(active))
}

func (d *Driver) SetControlledByRemote(active bool) {
	C.gl_darwin_set_controlled_by_remote(C.bool(active))
}

func (d *Driver) WarpCursorNormalized(normX, normY float32) {
	C.gl_darwin_warp_cursor_norm(C.float(normX), C.float(normY))
}

func (d *Driver) InjectMouseMoveRel(dx, dy int16) (identity.Edge, float32) {
	var normPos C.float
	edgeBit := int(C.gl_darwin_inject_mouse_rel(C.int16_t(dx), C.int16_t(dy), &normPos))
	return bitToEdge(edgeBit), float32(normPos)
}

func (d *Driver) InjectMouseButton(button uint8, down bool) {
	C.gl_darwin_inject_mouse_button(C.uint8_t(button), C.bool(down))
}

func (d *Driver) InjectMouseWheel(dx, dy int16) {
	C.gl_darwin_inject_mouse_wheel(C.int16_t(dx), C.int16_t(dy))
}

func (d *Driver) InjectKey(hid uint16, down bool, mods uint16) {
	if macCode, ok := protocol.HIDToMacKeyCode(hid); ok {
		C.gl_darwin_inject_key(C.uint16_t(macCode), C.bool(down), C.uint16_t(mods))
	}
}

func (d *Driver) SetClipboard(content clipboard.Content) error {
	switch content.Kind {
	case clipboard.KindText:
		cs := C.CString(content.Text)
		defer C.free(unsafe.Pointer(cs))
		C.gl_darwin_set_clipboard_text(cs)
	case clipboard.KindImage:
		if len(content.PNG) > 0 {
			C.gl_darwin_set_clipboard_png(unsafe.Pointer(&content.PNG[0]), C.int(len(content.PNG)))
		}
	case clipboard.KindFiles:
		if len(content.Files) == 0 {
			return nil
		}
		cPaths := make([]*C.char, len(content.Files))
		for i, p := range content.Files {
			cPaths[i] = C.CString(p)
		}
		C.gl_darwin_set_clipboard_files(&cPaths[0], C.int(len(cPaths)))
		for _, cp := range cPaths {
			C.free(unsafe.Pointer(cp))
		}
	}
	return nil
}

func (d *Driver) SetEdgeFX(state platform.EdgeFXState) {
	edgeBit := edgeToBit(state.Edge)
	phaseCode := phaseToCode(state.Phase)
	var cPeer *C.char
	if state.PeerName != "" {
		cPeer = C.CString(state.PeerName)
		defer C.free(unsafe.Pointer(cPeer))
	}
	C.gl_darwin_set_edge_fx(C.int(edgeBit), C.float(state.NormPos), C.int(phaseCode), C.bool(state.Direction == "receive"), cPeer)
}

func (d *Driver) ShowFloatingCard(state platform.FloatingCardState) {
	title := state.PrimaryName
	if state.ItemCount > 1 {
		title = fmt.Sprintf("%s 等 %d 项", state.PrimaryName, state.ItemCount)
	}
	var subtitle string
	var progress float32
	if state.TotalBytes > 0 {
		progress = float32(state.DoneBytes) / float32(state.TotalBytes)
	}
	switch state.Status {
	case "completed":
		subtitle = "已保存并写入剪贴板 · 可直接拖动或 ⌘V"
		progress = 1
	case "failed":
		subtitle = "传输失败"
	default:
		subtitle = fmt.Sprintf("接收中 %.0f%% · %s/s", progress*100, formatBytes(state.SpeedBps))
	}

	cTitle := C.CString(title)
	cSub := C.CString(subtitle)
	defer C.free(unsafe.Pointer(cTitle))
	defer C.free(unsafe.Pointer(cSub))

	var cPaths []*C.char
	var cPathsPtr **C.char
	if len(state.SavedPaths) > 0 {
		cPaths = make([]*C.char, len(state.SavedPaths))
		for i, p := range state.SavedPaths {
			cPaths[i] = C.CString(p)
		}
		cPathsPtr = &cPaths[0]
		defer func() {
			for _, cp := range cPaths {
				C.free(unsafe.Pointer(cp))
			}
		}()
	}

	C.gl_darwin_show_floating_card(
		cTitle,
		cSub,
		C.float(progress),
		C.bool(state.Status == "completed"),
		C.bool(state.Status == "failed"),
		cPathsPtr,
		C.int(len(cPaths)),
		C.float(state.CursorNormX),
		C.float(state.CursorNormY),
	)
}

func (d *Driver) HideFloatingCard() {
	C.gl_darwin_hide_floating_card()
}

func (d *Driver) OpenControlPanel() {
	C.gl_darwin_open_panel()
}

func (d *Driver) RevealInFileManager(path string) {
	cs := C.CString(path)
	defer C.free(unsafe.Pointer(cs))
	C.gl_darwin_reveal_file(cs)
}

func (d *Driver) CheckPermissions() platform.PermissionStatus {
	granted := bool(C.gl_darwin_is_accessibility_granted())
	hint := ""
	if !granted {
		hint = "需要在「系统设置 → 隐私与安全性 → 辅助功能」中允许 GlideLink，勾选后自动生效无需重启。"
	}
	return platform.PermissionStatus{
		AccessibilityGranted: granted,
		AccessibilityHint:    hint,
	}
}

func (d *Driver) RequestPermissions() {
	C.gl_darwin_request_accessibility()
}

func (d *Driver) UpdateTrayStatus(connectedCount int, activeTransfers []transfer.Progress) {
	transferring := false
	for _, t := range activeTransfers {
		if t.Status == "transferring" {
			transferring = true
			break
		}
	}
	C.gl_darwin_update_tray_title(C.int(connectedCount), C.bool(transferring))
}

// --- CGo exports called from Objective-C ---

//export goDarwinEdgeHit
func goDarwinEdgeHit(edgeBit C.int, normPos C.float) {
	cbMu.RLock()
	fn := globalCB.OnEdgeHit
	cbMu.RUnlock()
	if fn != nil {
		if e := bitToEdge(int(edgeBit)); e != "" {
			fn(e, float32(normPos))
		}
	}
}

//export goDarwinEdgeFilesDropped
func goDarwinEdgeFilesDropped(edgeBit C.int, normPos C.float, joinedPaths *C.char) {
	cbMu.RLock()
	fn := globalCB.OnEdgeFilesDropped
	cbMu.RUnlock()
	if fn == nil || joinedPaths == nil {
		return
	}
	raw := C.GoString(joinedPaths)
	lines := strings.Split(raw, "\n")
	paths := make([]string, 0, len(lines))
	for _, l := range lines {
		if l = strings.TrimSpace(l); l != "" {
			paths = append(paths, l)
		}
	}
	if e := bitToEdge(int(edgeBit)); e != "" && len(paths) > 0 {
		fn(e, float32(normPos), paths)
	}
}

//export goDarwinLocalEdgeDragFX
func goDarwinLocalEdgeDragFX(edgeBit C.int, normPos C.float, phaseCode C.int) {
	cbMu.RLock()
	fn := globalCB.OnLocalEdgeDragFX
	cbMu.RUnlock()
	if fn != nil {
		fn(bitToEdge(int(edgeBit)), float32(normPos), codeToPhase(int(phaseCode)))
	}
}

//export goDarwinCapturedMouseRel
func goDarwinCapturedMouseRel(dx C.int16_t, dy C.int16_t) {
	cbMu.RLock()
	fn := globalCB.OnCapturedMouseRel
	cbMu.RUnlock()
	if fn != nil {
		fn(int16(dx), int16(dy))
	}
}

//export goDarwinCapturedMouseButton
func goDarwinCapturedMouseButton(button C.uint8_t, down C.int) {
	cbMu.RLock()
	fn := globalCB.OnCapturedMouseButton
	cbMu.RUnlock()
	if fn != nil {
		fn(uint8(button), down != 0)
	}
}

//export goDarwinCapturedMouseWheel
func goDarwinCapturedMouseWheel(dx C.int16_t, dy C.int16_t) {
	cbMu.RLock()
	fn := globalCB.OnCapturedMouseWheel
	cbMu.RUnlock()
	if fn != nil {
		fn(int16(dx), int16(dy))
	}
}

//export goDarwinCapturedKey
func goDarwinCapturedKey(macKeyCode C.uint16_t, down C.int, mods C.uint16_t) {
	cbMu.RLock()
	fn := globalCB.OnCapturedKey
	cbMu.RUnlock()
	if fn != nil {
		if hid := protocol.MacKeyCodeToHID(uint16(macKeyCode)); hid != protocol.HIDNone {
			fn(hid, down != 0, uint16(mods))
		}
	}
}

//export goDarwinEmergencyEscape
func goDarwinEmergencyEscape() {
	cbMu.RLock()
	fn := globalCB.OnEmergencyEscape
	cbMu.RUnlock()
	if fn != nil {
		fn()
	}
}

//export goDarwinPhysicalActivity
func goDarwinPhysicalActivity() {
	cbMu.RLock()
	fn := globalCB.OnPhysicalActivity
	cbMu.RUnlock()
	if fn != nil {
		fn()
	}
}

//export goDarwinClipboardText
func goDarwinClipboardText(utf8 *C.char) {
	cbMu.RLock()
	fn := globalCB.OnClipboardChanged
	cbMu.RUnlock()
	if fn != nil && utf8 != nil {
		fn(clipboard.Content{Kind: clipboard.KindText, Text: C.GoString(utf8)})
	}
}

//export goDarwinClipboardPNG
func goDarwinClipboardPNG(bytes unsafe.Pointer, length C.int) {
	cbMu.RLock()
	fn := globalCB.OnClipboardChanged
	cbMu.RUnlock()
	if fn != nil && bytes != nil && length > 0 {
		data := C.GoBytes(bytes, length)
		fn(clipboard.Content{Kind: clipboard.KindImage, PNG: data})
	}
}

//export goDarwinClipboardFiles
func goDarwinClipboardFiles(joinedPaths *C.char) {
	cbMu.RLock()
	fn := globalCB.OnClipboardChanged
	cbMu.RUnlock()
	if fn == nil || joinedPaths == nil {
		return
	}
	raw := C.GoString(joinedPaths)
	var files []string
	for _, l := range strings.Split(raw, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			files = append(files, l)
		}
	}
	if len(files) > 0 {
		fn(clipboard.Content{Kind: clipboard.KindFiles, Files: files})
	}
}

//export goDarwinQuitRequested
func goDarwinQuitRequested() {
	cbMu.RLock()
	fn := globalCB.OnQuitRequested
	cbMu.RUnlock()
	if fn != nil {
		fn()
	}
}

func bitToEdge(bit int) identity.Edge {
	switch bit {
	case C.GL_EDGE_LEFT:
		return identity.EdgeLeft
	case C.GL_EDGE_RIGHT:
		return identity.EdgeRight
	case C.GL_EDGE_TOP:
		return identity.EdgeTop
	case C.GL_EDGE_BOTTOM:
		return identity.EdgeBottom
	default:
		return ""
	}
}

func edgeToBit(e identity.Edge) int {
	switch e {
	case identity.EdgeLeft:
		return C.GL_EDGE_LEFT
	case identity.EdgeRight:
		return C.GL_EDGE_RIGHT
	case identity.EdgeTop:
		return C.GL_EDGE_TOP
	case identity.EdgeBottom:
		return C.GL_EDGE_BOTTOM
	default:
		return 0
	}
}

func phaseToCode(p string) int {
	switch p {
	case "armed":
		return 1
	case "hover":
		return 2
	case "burst":
		return 3
	default:
		return 0
	}
}

func codeToPhase(c int) string {
	switch c {
	case 1:
		return "armed"
	case 2:
		return "hover"
	case 3:
		return "burst"
	default:
		return "idle"
	}
}

func formatBytes(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(b)/(1<<10))
	default:
		return fmt.Sprintf("%d B", b)
	}
}
