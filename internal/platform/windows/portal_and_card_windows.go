//go:build windows

package windows

import (
	"fmt"
	"syscall"
	"unsafe"

	"github.com/NeoXue-ai/GlideLink/internal/identity"
	"github.com/NeoXue-ai/GlideLink/internal/platform"
)

// ============================================================================
// Pure-Go Native OLE Drag-Out (DoDragDrop with CF_HDROP IDataObject + IDropSource)
// Allows dragging received files straight from the Windows Floating File Pill into
// WeChat, Chrome, Explorer, or any Windows app!
// ============================================================================

const (
	sOK              = 0x00000000
	sFalse           = 0x00000001
	eNoInterface     = 0x80004002
	eNotImpl         = 0x80004001
	dvEFormatEtc     = 0x80040064
	dragDropSDrop    = 0x00040100
	dragDropSCancel  = 0x00040101
	dragDropSUseDef  = 0x00040102
	dropEffectCopy   = 1
	dropEffectMove   = 2
	tymedHGlobal     = 1
	dvaspectContent  = 1
	mkLButton        = 0x0001
)

type formatEtc struct {
	CfFormat uint16
	_        [6]byte
	Ptd      uintptr
	DwAspect uint32
	LIndex   int32
	Tymed    uint32
	_        uint32
}

type stgMedium struct {
	Tymed          uint32
	_              uint32
	HGlobal        uintptr
	PUnkForRelease uintptr
}

// Package-level pinned COM vtables & state so Go GC never moves or collects them during DoDragDrop.
var (
	dropSrcVtbl  [5]uintptr
	dataObjVtbl  [12]uintptr
	dropSrcObj   struct{ vtbl uintptr }
	dataObjObj   struct{ vtbl uintptr }
	activeDragFiles []string
	oleInitDone  bool
)

func ensureOLEDragVtables() {
	if oleInitDone {
		return
	}
	oleInitDone = true
	_, _, _ = procOleInitialize.Call(0)

	// IUnknown common methods
	qi := syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
		if ppv != 0 {
			*(*uintptr)(winPtr(ppv)) = this
		}
		return sOK
	})
	addRef := syscall.NewCallback(func(this uintptr) uintptr { return 2 })
	release := syscall.NewCallback(func(this uintptr) uintptr { return 1 })

	// IDropSource
	dropSrcVtbl[0] = qi
	dropSrcVtbl[1] = addRef
	dropSrcVtbl[2] = release
	dropSrcVtbl[3] = syscall.NewCallback(func(this, fEscapePressed, grfKeyState uintptr) uintptr {
		if fEscapePressed != 0 {
			return dragDropSCancel
		}
		if grfKeyState&mkLButton == 0 {
			return dragDropSDrop
		}
		return sOK
	})
	dropSrcVtbl[4] = syscall.NewCallback(func(this, dwEffect uintptr) uintptr {
		return dragDropSUseDef
	})
	dropSrcObj.vtbl = uintptr(unsafe.Pointer(&dropSrcVtbl[0]))

	// IDataObject
	dataObjVtbl[0] = qi
	dataObjVtbl[1] = addRef
	dataObjVtbl[2] = release
	// GetData
	dataObjVtbl[3] = syscall.NewCallback(func(this, pFormatEtc, pMedium uintptr) uintptr {
		fe := (*formatEtc)(winPtr(pFormatEtc))
		if fe.CfFormat != cfHDrop || fe.Tymed&tymedHGlobal == 0 {
			return dvEFormatEtc
		}
		hMem, err := buildHDropGlobal(activeDragFiles)
		if err != nil {
			return dvEFormatEtc
		}
		med := (*stgMedium)(winPtr(pMedium))
		med.Tymed = tymedHGlobal
		med.HGlobal = hMem
		med.PUnkForRelease = 0
		return sOK
	})
	// GetDataHere
	dataObjVtbl[4] = syscall.NewCallback(func(this, pFormatEtc, pMedium uintptr) uintptr { return eNotImpl })
	// QueryGetData
	dataObjVtbl[5] = syscall.NewCallback(func(this, pFormatEtc uintptr) uintptr {
		fe := (*formatEtc)(winPtr(pFormatEtc))
		if fe.CfFormat == cfHDrop && fe.Tymed&tymedHGlobal != 0 {
			return sOK
		}
		return dvEFormatEtc
	})
	// GetCanonicalFormatEtc
	dataObjVtbl[6] = syscall.NewCallback(func(this, a, b uintptr) uintptr { return eNotImpl })
	// SetData
	dataObjVtbl[7] = syscall.NewCallback(func(this, a, b, c uintptr) uintptr { return eNotImpl })
	// EnumFormatEtc
	dataObjVtbl[8] = syscall.NewCallback(func(this, a, b uintptr) uintptr { return eNotImpl })
	// DAdvise / DUnadvise / EnumDAdvise
	dataObjVtbl[9] = syscall.NewCallback(func(this, a, b, c, d uintptr) uintptr { return eNotImpl })
	dataObjVtbl[10] = syscall.NewCallback(func(this, a uintptr) uintptr { return eNotImpl })
	dataObjVtbl[11] = syscall.NewCallback(func(this, a uintptr) uintptr { return eNotImpl })
	dataObjObj.vtbl = uintptr(unsafe.Pointer(&dataObjVtbl[0]))
}

func startNativeFileDrag(paths []string) {
	if len(paths) == 0 {
		return
	}
	ensureOLEDragVtables()
	activeDragFiles = append([]string(nil), paths...)
	var effect uint32
	_, _, _ = procDoDragDrop.Call(
		uintptr(unsafe.Pointer(&dataObjObj)),
		uintptr(unsafe.Pointer(&dropSrcObj)),
		dropEffectCopy|dropEffectMove,
		uintptr(unsafe.Pointer(&effect)),
	)
}

// ============================================================================
// Edge Drop Portal & Floating File Pill Window Painting / Hit Handling
// ============================================================================

func (d *Driver) showPortalOnEdge(edge identity.Edge) {
	if d.portalHwnd == 0 {
		return
	}
	if edge == "" {
		procShowWindow.Call(d.portalHwnd, swHide)
		d.activePortalEdge = ""
		return
	}
	w, h := d.ScreenSize()
	thick := int32(52)
	barH := int32(float32(h) * 0.72)
	barW := int32(float32(w) * 0.56)
	var x, y, cw, ch int32
	switch edge {
	case identity.EdgeRight:
		x, y, cw, ch = int32(w)-thick, (int32(h)-barH)/2, thick, barH
	case identity.EdgeLeft:
		x, y, cw, ch = 0, (int32(h)-barH)/2, thick, barH
	case identity.EdgeTop:
		x, y, cw, ch = (int32(w)-barW)/2, 0, barW, thick
	case identity.EdgeBottom:
		x, y, cw, ch = (int32(w)-barW)/2, int32(h)-thick, barW, thick
	}
	d.activePortalEdge = edge
	procSetWindowPos.Call(d.portalHwnd, hwndTopmost, uintptr(x), uintptr(y), uintptr(cw), uintptr(ch), swpNoActivate|swpShowWindow)
	rgn, _, _ := procCreateRoundRectRgn.Call(0, 0, uintptr(cw+1), uintptr(ch+1), 22, 22)
	if rgn != 0 {
		procSetWindowRgn.Call(d.portalHwnd, rgn, 1)
	}
	procInvalidateRect.Call(d.portalHwnd, 0, 1)
}

func createUIFont(height int32, weight int32) uintptr {
	f, _, _ := procCreateFontW.Call(
		uintptr(uint32(-height)), 0, 0, 0,
		uintptr(weight), 0, 0, 0,
		1, // DEFAULT_CHARSET
		0, 0, 5, // CLEARTYPE_QUALITY
		0,
		uintptr(unsafe.Pointer(utf16Ptr("Microsoft YaHei UI"))),
	)
	return f
}

func (d *Driver) paintPortal(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	defer procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))

	var rc rect
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	brush, _, _ := procCreateSolidBrush.Call(rgb(36, 114, 245))
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), brush)
	procDeleteObject.Call(brush)

	font := createUIFont(16, 600)
	var oldFont uintptr
	if font != 0 {
		oldFont, _, _ = procSelectObject.Call(hdc, font)
	}
	procSetBkMode.Call(hdc, transparentBk)
	procSetTextColor.Call(hdc, rgb(255, 255, 255))
	label := "松\n手\n传\n输"
	if d.activePortalEdge == identity.EdgeTop || d.activePortalEdge == identity.EdgeBottom {
		label = "拖到此处松手传给对面设备"
	}
	txt := syscall.StringToUTF16(label)
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&txt[0])), uintptr(len(txt)-1), uintptr(unsafe.Pointer(&rc)), dtCenter|dtVCenter|dtWordBreak)
	if oldFont != 0 {
		procSelectObject.Call(hdc, oldFont)
	}
	if font != 0 {
		procDeleteObject.Call(font)
	}
}

func (d *Driver) positionAndShowCard(st platform.FloatingCardState) {
	if d.cardHwnd == 0 {
		return
	}
	w, h := d.ScreenSize()
	cw, ch := int32(340), int32(82)
	x := int32(clamp01(st.CursorNormX)*float32(w)) + 18
	y := int32(clamp01(st.CursorNormY)*float32(h)) + 18
	if x+cw > int32(w)-14 {
		x = int32(w) - cw - 14
	}
	if x < 14 {
		x = 14
	}
	if y+ch > int32(h)-48 {
		y = int32(h) - ch - 48
	}
	if y < 14 {
		y = 14
	}
	procSetWindowPos.Call(d.cardHwnd, hwndTopmost, uintptr(x), uintptr(y), uintptr(cw), uintptr(ch), swpNoActivate|swpShowWindow)
	rgn, _, _ := procCreateRoundRectRgn.Call(0, 0, uintptr(cw+1), uintptr(ch+1), 24, 24)
	if rgn != 0 {
		procSetWindowRgn.Call(d.cardHwnd, rgn, 1)
	}
	procInvalidateRect.Call(d.cardHwnd, 0, 1)

	procKillTimer.Call(d.cardHwnd, 1)
	if st.Status == "completed" || st.Status == "failed" {
		procSetTimer.Call(d.cardHwnd, 1, 8000, 0)
	}
}

func (d *Driver) paintCard(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	defer procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))

	d.cardMu.RLock()
	st := d.cardState
	d.cardMu.RUnlock()

	var rc rect
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	bgBrush, _, _ := procCreateSolidBrush.Call(rgb(24, 27, 34))
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), bgBrush)
	procDeleteObject.Call(bgBrush)

	// Top accent bar
	accent := rgb(76, 154, 255)
	if st.Status == "completed" {
		accent = rgb(46, 204, 138)
	} else if st.Status == "failed" {
		accent = rgb(240, 82, 82)
	}
	topRc := rect{Left: 0, Top: 0, Right: rc.Right, Bottom: 4}
	ab, _, _ := procCreateSolidBrush.Call(accent)
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&topRc)), ab)
	procDeleteObject.Call(ab)

	procSetBkMode.Call(hdc, transparentBk)

	title := st.PrimaryName
	if st.ItemCount > 1 {
		title = fmt.Sprintf("%s 等 %d 项", st.PrimaryName, st.ItemCount)
	}
	var sub string
	var pct float32
	if st.TotalBytes > 0 {
		pct = clamp01(float32(st.DoneBytes) / float32(st.TotalBytes))
	}
	switch st.Status {
	case "completed":
		sub = "已保存并写入剪贴板 · 按住拖动或 Ctrl+V · 右键打开"
		pct = 1
	case "failed":
		sub = "传输失败（点击关闭）"
	default:
		sub = fmt.Sprintf("接收中 %.0f%% · %s/s", pct*100, formatBytes(st.SpeedBps))
	}

	titleFont := createUIFont(15, 600)
	subFont := createUIFont(12, 400)
	var oldFont uintptr
	if titleFont != 0 {
		oldFont, _, _ = procSelectObject.Call(hdc, titleFont)
	}

	procSetTextColor.Call(hdc, rgb(255, 255, 255))
	tRc := rect{Left: 14, Top: 14, Right: rc.Right - 14, Bottom: 38}
	t16 := syscall.StringToUTF16(title)
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&t16[0])), uintptr(len(t16)-1), uintptr(unsafe.Pointer(&tRc)), dtSingleLine|dtEndEllipsis)

	if subFont != 0 {
		procSelectObject.Call(hdc, subFont)
	}
	procSetTextColor.Call(hdc, rgb(186, 195, 212))
	sRc := rect{Left: 14, Top: 40, Right: rc.Right - 14, Bottom: 60}
	s16 := syscall.StringToUTF16(sub)
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&s16[0])), uintptr(len(s16)-1), uintptr(unsafe.Pointer(&sRc)), dtSingleLine|dtEndEllipsis)

	if oldFont != 0 {
		procSelectObject.Call(hdc, oldFont)
	}
	if titleFont != 0 {
		procDeleteObject.Call(titleFont)
	}
	if subFont != 0 {
		procDeleteObject.Call(subFont)
	}

	// Progress track
	if st.Status == "transferring" {
		trackRc := rect{Left: 14, Top: 66, Right: rc.Right - 14, Bottom: 72}
		tb, _, _ := procCreateSolidBrush.Call(rgb(55, 62, 76))
		procFillRect.Call(hdc, uintptr(unsafe.Pointer(&trackRc)), tb)
		procDeleteObject.Call(tb)

		fillW := int32(float32(trackRc.Right-trackRc.Left) * pct)
		if fillW > 2 {
			fillRc := rect{Left: trackRc.Left, Top: trackRc.Top, Right: trackRc.Left + fillW, Bottom: trackRc.Bottom}
			fb, _, _ := procCreateSolidBrush.Call(accent)
			procFillRect.Call(hdc, uintptr(unsafe.Pointer(&fillRc)), fb)
			procDeleteObject.Call(fb)
		}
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

func clamp01(v float32) float32 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
