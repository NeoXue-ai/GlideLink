//go:build windows

package windows

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/NeoXue-ai/GlideLink/internal/clipboard"
)

func openClipboardRetry(hwnd uintptr) bool {
	for i := 0; i < 6; i++ {
		r, _, _ := procOpenClipboard.Call(hwnd)
		if r != 0 {
			return true
		}
		time.Sleep(15 * time.Millisecond)
	}
	return false
}

// readNativeClipboard reads files (CF_HDROP) -> image (CF_DIB) -> text (CF_UNICODETEXT).
func readNativeClipboard(hwnd uintptr) (clipboard.Content, bool) {
	if !openClipboardRetry(hwnd) {
		return clipboard.Content{}, false
	}
	defer procCloseClipboard.Call()

	// Priority 1: Files / Folders (CF_HDROP)
	if r, _, _ := procIsClipboardFormatAvailable.Call(cfHDrop); r != 0 {
		hData, _, _ := procGetClipboardData.Call(cfHDrop)
		if hData != 0 {
			cnt, _, _ := procDragQueryFileW.Call(hData, 0xFFFFFFFF, 0, 0)
			if cnt > 0 && cnt < 4096 {
				files := make([]string, 0, cnt)
				for i := uintptr(0); i < cnt; i++ {
					need, _, _ := procDragQueryFileW.Call(hData, i, 0, 0)
					if need == 0 || need > 32768 {
						continue
					}
					buf := make([]uint16, need+1)
					procDragQueryFileW.Call(hData, i, uintptr(unsafe.Pointer(&buf[0])), need+1)
					files = append(files, syscall.UTF16ToString(buf))
				}
				if len(files) > 0 {
					return clipboard.Content{Kind: clipboard.KindFiles, Files: files}, true
				}
			}
		}
	}

	// Priority 2: Image (CF_DIB -> PNG)
	if r, _, _ := procIsClipboardFormatAvailable.Call(cfDIB); r != 0 {
		hData, _, _ := procGetClipboardData.Call(cfDIB)
		if hData != 0 {
			sz, _, _ := procGlobalSize.Call(hData)
			ptr, _, _ := procGlobalLock.Call(hData)
			if ptr != 0 && sz > 40 && sz < 64*1024*1024 {
				raw := append([]byte(nil), unsafe.Slice((*byte)(winPtr(ptr)), int(sz))...)
				procGlobalUnlock.Call(hData)
				if pngBytes, err := dibToPNG(raw); err == nil && len(pngBytes) > 0 {
					return clipboard.Content{Kind: clipboard.KindImage, PNG: pngBytes}, true
				}
			} else if ptr != 0 {
				procGlobalUnlock.Call(hData)
			}
		}
	}

	// Priority 3: Unicode Text
	if r, _, _ := procIsClipboardFormatAvailable.Call(cfUnicodeText); r != 0 {
		hData, _, _ := procGetClipboardData.Call(cfUnicodeText)
		if hData != 0 {
			sz, _, _ := procGlobalSize.Call(hData)
			ptr, _, _ := procGlobalLock.Call(hData)
			if ptr != 0 && sz >= 2 && sz < 4*1024*1024 {
				u16 := unsafe.Slice((*uint16)(winPtr(ptr)), int(sz/2))
				txt := syscall.UTF16ToString(u16)
				procGlobalUnlock.Call(hData)
				if txt != "" {
					return clipboard.Content{Kind: clipboard.KindText, Text: txt}, true
				}
			} else if ptr != 0 {
				procGlobalUnlock.Call(hData)
			}
		}
	}

	return clipboard.Content{}, false
}

// writeNativeClipboard writes text, PNG (converted to CF_DIB), or real files (CF_HDROP) into Windows clipboard.
func writeNativeClipboard(hwnd uintptr, content clipboard.Content) error {
	if !openClipboardRetry(hwnd) {
		return errors.New("failed to open Windows clipboard")
	}
	defer procCloseClipboard.Call()
	procEmptyClipboard.Call()

	switch content.Kind {
	case clipboard.KindText:
		u16 := utf16.Encode([]rune(content.Text))
		u16 = append(u16, 0)
		byteLen := len(u16) * 2
		hMem, _, _ := procGlobalAlloc.Call(gmemMoveable|gmemZeroInit, uintptr(byteLen))
		if hMem == 0 {
			return errors.New("GlobalAlloc text failed")
		}
		ptr, _, _ := procGlobalLock.Call(hMem)
		if ptr == 0 {
			procGlobalFree.Call(hMem)
			return errors.New("GlobalLock text failed")
		}
		dst := unsafe.Slice((*uint16)(winPtr(ptr)), len(u16))
		copy(dst, u16)
		procGlobalUnlock.Call(hMem)
		if r, _, _ := procSetClipboardData.Call(cfUnicodeText, hMem); r == 0 {
			procGlobalFree.Call(hMem)
			return errors.New("SetClipboardData text failed")
		}

	case clipboard.KindImage:
		dib, err := pngToDIB(content.PNG)
		if err != nil {
			return err
		}
		hMem, _, _ := procGlobalAlloc.Call(gmemMoveable|gmemZeroInit, uintptr(len(dib)))
		if hMem == 0 {
			return errors.New("GlobalAlloc DIB failed")
		}
		ptr, _, _ := procGlobalLock.Call(hMem)
		if ptr == 0 {
			procGlobalFree.Call(hMem)
			return errors.New("GlobalLock DIB failed")
		}
		copyBytes(winPtr(ptr), dib)
		procGlobalUnlock.Call(hMem)
		if r, _, _ := procSetClipboardData.Call(cfDIB, hMem); r == 0 {
			procGlobalFree.Call(hMem)
			return errors.New("SetClipboardData DIB failed")
		}

	case clipboard.KindFiles:
		hMem, err := buildHDropGlobal(content.Files)
		if err != nil {
			return err
		}
		if r, _, _ := procSetClipboardData.Call(cfHDrop, hMem); r == 0 {
			procGlobalFree.Call(hMem)
			return errors.New("SetClipboardData CF_HDROP failed")
		}
	}
	return nil
}

// buildHDropGlobal allocates a Win32 DROPFILES + double-null-terminated UTF-16 file list buffer.
func buildHDropGlobal(paths []string) (uintptr, error) {
	if len(paths) == 0 {
		return 0, errors.New("no files")
	}
	var utf16List []uint16
	for _, p := range paths {
		utf16List = append(utf16List, utf16.Encode([]rune(p))...)
		utf16List = append(utf16List, 0)
	}
	utf16List = append(utf16List, 0) // double null terminator

	hdrSize := int(unsafe.Sizeof(dropFiles{}))
	totalBytes := hdrSize + len(utf16List)*2
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable|gmemZeroInit, uintptr(totalBytes))
	if hMem == 0 {
		return 0, errors.New("GlobalAlloc CF_HDROP failed")
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return 0, errors.New("GlobalLock CF_HDROP failed")
	}
	df := (*dropFiles)(winPtr(ptr))
	df.PFiles = uint32(hdrSize)
	df.FWide = 1
	dst := unsafe.Slice((*uint16)(unsafe.Add(winPtr(ptr), hdrSize)), len(utf16List))
	copy(dst, utf16List)
	procGlobalUnlock.Call(hMem)
	return hMem, nil
}

// dibToPNG converts standard 24-bit or 32-bit BI_RGB Win32 CF_DIB clipboard data to PNG.
func dibToPNG(dib []byte) ([]byte, error) {
	if len(dib) < 40 {
		return nil, errors.New("short DIB")
	}
	hdrSize := int(binary.LittleEndian.Uint32(dib[0:4]))
	width := int(int32(binary.LittleEndian.Uint32(dib[4:8])))
	heightSigned := int(int32(binary.LittleEndian.Uint32(dib[8:12])))
	bpp := int(binary.LittleEndian.Uint16(dib[14:16]))
	compression := binary.LittleEndian.Uint32(dib[16:20])

	if width <= 0 || heightSigned == 0 || width > 8192 || (heightSigned > 8192 || heightSigned < -8192) {
		return nil, errors.New("unsupported DIB dimensions")
	}
	if bpp != 24 && bpp != 32 {
		return nil, errors.New("unsupported DIB bit depth")
	}
	topDown := heightSigned < 0
	height := heightSigned
	if height < 0 {
		height = -height
	}
	pixelOffset := hdrSize
	if compression == 3 && hdrSize == 40 { // BI_BITFIELDS 12-byte masks
		pixelOffset += 12
	}
	rowStride := ((width*bpp + 31) / 32) * 4
	if pixelOffset+rowStride*height > len(dib) {
		return nil, errors.New("truncated DIB pixel data")
	}

	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		srcY := height - 1 - y
		if topDown {
			srcY = y
		}
		rowStart := pixelOffset + srcY*rowStride
		for x := 0; x < width; x++ {
			off := rowStart + x*(bpp/8)
			b := dib[off]
			g := dib[off+1]
			r := dib[off+2]
			a := byte(255)
			if bpp == 32 && dib[off+3] != 0 {
				a = dib[off+3]
			}
			img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: a})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// pngToDIB encodes a PNG into a universally compatible 24-bit BI_RGB Win32 CF_DIB buffer
// (works across MS Paint, WinForms GetImage, WeChat, Feishu, Word, and Chrome).
func pngToDIB(pngData []byte) ([]byte, error) {
	img, err := png.Decode(bytes.NewReader(pngData))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	rowStride := (w*3 + 3) &^ 3
	out := make([]byte, 40+rowStride*h)
	binary.LittleEndian.PutUint32(out[0:4], 40)
	binary.LittleEndian.PutUint32(out[4:8], uint32(w))
	binary.LittleEndian.PutUint32(out[8:12], uint32(h)) // bottom-up DIB
	binary.LittleEndian.PutUint16(out[12:14], 1)
	binary.LittleEndian.PutUint16(out[14:16], 24)
	binary.LittleEndian.PutUint32(out[20:24], uint32(rowStride*h))

	for y := 0; y < h; y++ {
		dstY := h - 1 - y
		rowOff := 40 + dstY*rowStride
		for x := 0; x < w; x++ {
			r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			// Composite premultiplied alpha cleanly onto white for opaque 24-bit DIB
			invA := 0xffff - a
			cr := (r + invA) >> 8
			cg := (g + invA) >> 8
			cb := (bl + invA) >> 8
			if cr > 255 {
				cr = 255
			}
			if cg > 255 {
				cg = 255
			}
			if cb > 255 {
				cb = 255
			}
			off := rowOff + x*3
			out[off] = byte(cb)
			out[off+1] = byte(cg)
			out[off+2] = byte(cr)
		}
	}
	return out, nil
}
