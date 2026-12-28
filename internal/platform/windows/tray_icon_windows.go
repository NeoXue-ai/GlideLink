//go:build windows

package windows

import (
	"unsafe"
)

var (
	procCreateIconIndirect = user32.NewProc("CreateIconIndirect")
	procCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	procCreateBitmap       = gdi32.NewProc("CreateBitmap")
)

type iconInfo struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	HbmMask  uintptr
	HbmColor uintptr
}

type bitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

// createGlideLinkTrayIcon prefers the high-DPI embedded PE icon resource (ID 1 from .syso),
// falling back to a crisp 32x32 ARGB vector badge with a properly zero-initialized mask bitmap.
func createGlideLinkTrayIcon() uintptr {
	hInst, _, _ := procGetModuleHandleW.Call(0)
	if hInst != 0 {
		cx, _, _ := procGetSystemMetrics.Call(smCxSmIcon)
		cy, _, _ := procGetSystemMetrics.Call(smCySmIcon)
		if cx == 0 || cy == 0 {
			cx, cy = 32, 32
		}
		if hRes, _, _ := procLoadImageW.Call(hInst, 1, imageIcon, cx, cy, 0); hRes != 0 {
			return hRes
		}
	}

	const sz = 32
	var bih bitmapInfoHeader
	bih.BiSize = uint32(unsafe.Sizeof(bih))
	bih.BiWidth = sz
	bih.BiHeight = -sz // top-down ARGB
	bih.BiPlanes = 1
	bih.BiBitCount = 32

	var bitsAddr uintptr
	hColor, _, _ := procCreateDIBSection.Call(0, uintptr(unsafe.Pointer(&bih)), 0, uintptr(unsafe.Pointer(&bitsAddr)), 0, 0)
	if hColor == 0 || bitsAddr == 0 {
		hFallback, _, _ := procLoadIconW.Call(0, idiApplication)
		return hFallback
	}
	defer procDeleteObject.Call(hColor)

	pixels := unsafe.Slice((*byte)(winPtr(bitsAddr)), sz*sz*4)
	setPx := func(x, y int, r, g, b, a byte) {
		if x < 0 || x >= sz || y < 0 || y >= sz {
			return
		}
		off := (y*sz + x) * 4
		pixels[off] = b
		pixels[off+1] = g
		pixels[off+2] = r
		pixels[off+3] = a
	}

	// Draw rounded electric-blue-to-cyan badge
	for y := 0; y < sz; y++ {
		for x := 0; x < sz; x++ {
			// Rounded corner clip (radius 7)
			cx, cy := 0, 0
			if x < 7 {
				cx = 7 - x
			} else if x > sz-8 {
				cx = x - (sz - 8)
			}
			if y < 7 {
				cy = 7 - y
			} else if y > sz-8 {
				cy = y - (sz - 8)
			}
			if cx*cx+cy*cy > 49 {
				continue
			}
			t := float32(x+y) / float32(2*sz)
			r := byte(36*(1-t) + 6*t)
			g := byte(99*(1-t) + 182*t)
			b := byte(245*(1-t) + 212*t)
			setPx(x, y, r, g, b, 255)
		}
	}

	// Draw crisp white <-> bidirectional arrows (top arrow ->, bottom arrow <-)
	for x := 7; x <= 24; x++ {
		setPx(x, 11, 255, 255, 255, 255)
		setPx(x, 12, 255, 255, 255, 255)
		setPx(x, 19, 255, 255, 255, 255)
		setPx(x, 20, 255, 255, 255, 255)
	}
	for d := 0; d <= 4; d++ {
		// Top right arrowhead
		setPx(24-d, 11-d, 255, 255, 255, 255)
		setPx(24-d, 12+d, 255, 255, 255, 255)
		// Bottom left arrowhead
		setPx(7+d, 19-d, 255, 255, 255, 255)
		setPx(7+d, 20+d, 255, 255, 255, 255)
	}

	// Properly zero-initialized 1-bit monochrome mask (NEVER pass NULL to CreateBitmap!)
	var maskBits [sz * sz / 8]byte
	hMask, _, _ := procCreateBitmap.Call(sz, sz, 1, 1, uintptr(unsafe.Pointer(&maskBits[0])))
	if hMask == 0 {
		hFallback, _, _ := procLoadIconW.Call(0, idiApplication)
		return hFallback
	}
	defer procDeleteObject.Call(hMask)

	ii := iconInfo{
		FIcon:    1,
		HbmMask:  hMask,
		HbmColor: hColor,
	}
	hIcon, _, _ := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	if hIcon == 0 {
		hFallback, _, _ := procLoadIconW.Call(0, idiApplication)
		return hFallback
	}
	return hIcon
}
