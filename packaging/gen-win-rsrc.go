//go:build ignore

// gen-win-rsrc generates native Windows PE COFF .syso resource files (amd64 + arm64)
// embedding a multi-resolution GlideLink icon (16/24/32/48/64 BMP-DIB + 256 PNG) with zero external tools.
// Usage: go run packaging/gen-win-rsrc.go <out_dir> <png16> <png24> <png32> <png48> <png64> <png256>
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
)

type iconEntry struct {
	width  uint8 // 0 means 256
	height uint8
	data   []byte
}

func loadIconEntry(path string) (iconEntry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return iconEntry{}, err
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return iconEntry{}, err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	var bw, bh uint8
	if w < 256 {
		bw = uint8(w)
	}
	if h < 256 {
		bh = uint8(h)
	}
	// Official Windows ICO standard: 256x256 stored as PNG; <= 64x64 stored as 32-bit BGRA DIB + AND mask
	if w >= 256 || h >= 256 {
		return iconEntry{width: bw, height: bh, data: raw}, nil
	}

	// Build BITMAPINFOHEADER (40 bytes) + bottom-up 32-bit BGRA pixels + 1-bit AND mask
	maskStride := ((w + 31) / 32) * 4
	xorSize := w * h * 4
	andSize := maskStride * h

	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint32(40))        // biSize
	_ = binary.Write(&buf, binary.LittleEndian, int32(w))          // biWidth
	_ = binary.Write(&buf, binary.LittleEndian, int32(h*2))        // biHeight (XOR + AND)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))         // biPlanes
	_ = binary.Write(&buf, binary.LittleEndian, uint16(32))        // biBitCount
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))         // biCompression = BI_RGB
	_ = binary.Write(&buf, binary.LittleEndian, uint32(xorSize+andSize))
	_ = binary.Write(&buf, binary.LittleEndian, int32(0))
	_ = binary.Write(&buf, binary.LittleEndian, int32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))

	// Bottom-up BGRA XOR bitmap
	xor := make([]byte, xorSize)
	for y := 0; y < h; y++ {
		srcY := b.Min.Y + (h - 1 - y)
		for x := 0; x < w; x++ {
			r16, g16, b16, a16 := img.At(b.Min.X+x, srcY).RGBA()
			off := (y*w + x) * 4
			if a16 == 0 {
				continue
			}
			// Un-premultiply Go's NRGBA/RGBA into straight 8-bit BGRA (Win32 icons expect straight alpha + BGRA)
			a := uint32(a16)
			r := (uint32(r16) * 255) / a
			g := (uint32(g16) * 255) / a
			bl := (uint32(b16) * 255) / a
			if r > 255 {
				r = 255
			}
			if g > 255 {
				g = 255
			}
			if bl > 255 {
				bl = 255
			}
			xor[off+0] = byte(bl)
			xor[off+1] = byte(g)
			xor[off+2] = byte(r)
			xor[off+3] = byte(a16 >> 8)
		}
	}
	buf.Write(xor)

	// Bottom-up 1-bit AND mask (bit=1 where alpha==0)
	andMask := make([]byte, andSize)
	for y := 0; y < h; y++ {
		srcY := b.Min.Y + (h - 1 - y)
		for x := 0; x < w; x++ {
			_, _, _, a16 := img.At(b.Min.X+x, srcY).RGBA()
			if (a16 >> 8) < 16 {
				andMask[y*maskStride+(x/8)] |= 0x80 >> uint(x%8)
			}
		}
	}
	buf.Write(andMask)
	return iconEntry{width: bw, height: bh, data: buf.Bytes()}, nil
}

func buildGroupIconData(entries []iconEntry) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))            // idReserved
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))            // idType = ICON
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(entries))) // idCount
	for i, e := range entries {
		buf.WriteByte(e.width)
		buf.WriteByte(e.height)
		buf.WriteByte(0) // bColorCount
		buf.WriteByte(0) // bReserved
		_ = binary.Write(&buf, binary.LittleEndian, uint16(1))            // wPlanes
		_ = binary.Write(&buf, binary.LittleEndian, uint16(32))           // wBitCount
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(e.data)))  // dwBytesInRes
		_ = binary.Write(&buf, binary.LittleEndian, uint16(i+1))          // nID (matches RT_ICON ID 1..N)
	}
	return buf.Bytes()
}

// buildRsrcSection constructs a valid 3-level Windows .rsrc section + relocation offsets.
func buildRsrcSection(entries []iconEntry) (rsrc []byte, relocOffsets []uint32) {
	n := len(entries)
	groupData := buildGroupIconData(entries)

	// Directory sizes:
	// Root dir: 16 + 2*8 = 32 bytes (RT_ICON=3, RT_GROUP_ICON=14)
	// Type 3 (RT_ICON) dir: 16 + n*8 bytes
	// Type 14 (RT_GROUP_ICON) dir: 16 + 1*8 = 24 bytes
	// Lang dirs: (n + 1) dirs, each 16 + 1*8 = 24 bytes
	// Data entries: (n + 1) entries, each 16 bytes
	offRoot := uint32(0)
	offTypeIcon := offRoot + 32
	offTypeGroup := offTypeIcon + uint32(16+n*8)
	offLangStart := offTypeGroup + 24
	offDataEntryStart := offLangStart + uint32((n+1)*24)
	offRawStart := align4(offDataEntryStart + uint32((n+1)*16))

	var buf bytes.Buffer
	writeDirHeader := func(numIDs uint16) {
		_ = binary.Write(&buf, binary.LittleEndian, uint32(0)) // Characteristics
		_ = binary.Write(&buf, binary.LittleEndian, uint32(0)) // TimeDateStamp
		_ = binary.Write(&buf, binary.LittleEndian, uint16(0)) // MajorVersion
		_ = binary.Write(&buf, binary.LittleEndian, uint16(0)) // MinorVersion
		_ = binary.Write(&buf, binary.LittleEndian, uint16(0)) // NumberOfNamedEntries
		_ = binary.Write(&buf, binary.LittleEndian, numIDs)    // NumberOfIdEntries
	}
	writeDirEntry := func(id uint32, offset uint32, isSubdir bool) {
		_ = binary.Write(&buf, binary.LittleEndian, id)
		if isSubdir {
			offset |= 0x80000000
		}
		_ = binary.Write(&buf, binary.LittleEndian, offset)
	}

	// Level 1: Root
	writeDirHeader(2)
	writeDirEntry(3, offTypeIcon, true)   // RT_ICON
	writeDirEntry(14, offTypeGroup, true) // RT_GROUP_ICON

	// Level 2: RT_ICON (IDs 1..n)
	writeDirHeader(uint16(n))
	for i := 0; i < n; i++ {
		writeDirEntry(uint32(i+1), offLangStart+uint32(i*24), true)
	}

	// Level 2: RT_GROUP_ICON (ID 1)
	writeDirHeader(1)
	writeDirEntry(1, offLangStart+uint32(n*24), true)

	// Level 3: Language 0x0409 (en-US) for each resource
	for i := 0; i < n+1; i++ {
		writeDirHeader(1)
		writeDirEntry(0x0409, offDataEntryStart+uint32(i*16), false)
	}

	// Calculate aligned raw data offsets
	rawBlobs := make([][]byte, 0, n+1)
	for _, e := range entries {
		rawBlobs = append(rawBlobs, e.data)
	}
	rawBlobs = append(rawBlobs, groupData)

	curRaw := offRawStart
	rawOffsets := make([]uint32, len(rawBlobs))
	for i, blob := range rawBlobs {
		rawOffsets[i] = curRaw
		curRaw = align4(curRaw + uint32(len(blob)))
	}

	// IMAGE_RESOURCE_DATA_ENTRY entries (each needs ADDR32NB relocation on its first uint32!)
	for i, blob := range rawBlobs {
		relocOffsets = append(relocOffsets, uint32(buf.Len()))
		_ = binary.Write(&buf, binary.LittleEndian, rawOffsets[i])      // OffsetToData (RVA via reloc)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(blob)))  // Size
		_ = binary.Write(&buf, binary.LittleEndian, uint32(0))          // CodePage
		_ = binary.Write(&buf, binary.LittleEndian, uint32(0))          // Reserved
	}

	for uint32(buf.Len()) < offRawStart {
		buf.WriteByte(0)
	}
	for _, blob := range rawBlobs {
		buf.Write(blob)
		for buf.Len()%4 != 0 {
			buf.WriteByte(0)
		}
	}
	return buf.Bytes(), relocOffsets
}

func writeCOFFSyso(outPath string, machine uint16, relocType uint16, rsrc []byte, relocs []uint32) error {
	// Layout:
	// [0..20)    IMAGE_FILE_HEADER (20 bytes)
	// [20..60)   IMAGE_SECTION_HEADER ".rsrc" (40 bytes)
	// [60..60+L) Raw .rsrc data
	// [...]      Relocations (len(relocs) * 10 bytes)
	// [...]      Symbol table (1 symbol * 18 bytes) + String table size (4 bytes = 4)
	offRaw := uint32(60)
	offRelocs := offRaw + uint32(len(rsrc))
	offSyms := offRelocs + uint32(len(relocs)*10)

	var buf bytes.Buffer
	// IMAGE_FILE_HEADER
	_ = binary.Write(&buf, binary.LittleEndian, machine)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // NumberOfSections
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0)) // TimeDateStamp
	_ = binary.Write(&buf, binary.LittleEndian, offSyms)   // PointerToSymbolTable
	_ = binary.Write(&buf, binary.LittleEndian, uint32(1)) // NumberOfSymbols
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0)) // SizeOfOptionalHeader
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0)) // Characteristics

	// IMAGE_SECTION_HEADER
	var secName [8]byte
	copy(secName[:], ".rsrc")
	buf.Write(secName[:])
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))           // VirtualSize
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))           // VirtualAddress
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(rsrc)))   // SizeOfRawData
	_ = binary.Write(&buf, binary.LittleEndian, offRaw)              // PointerToRawData
	_ = binary.Write(&buf, binary.LittleEndian, offRelocs)           // PointerToRelocations
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))           // PointerToLinenumbers
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(relocs))) // NumberOfRelocations
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))           // NumberOfLinenumbers
	// IMAGE_SCN_CNT_INITIALIZED_DATA | IMAGE_SCN_MEM_READ (0x40000040)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0x40000040))

	// Raw .rsrc section bytes
	buf.Write(rsrc)

	// Relocations (10 bytes each)
	for _, rOff := range relocs {
		_ = binary.Write(&buf, binary.LittleEndian, rOff)      // VirtualAddress
		_ = binary.Write(&buf, binary.LittleEndian, uint32(0)) // SymbolTableIndex (.rsrc symbol 0)
		_ = binary.Write(&buf, binary.LittleEndian, relocType) // Type
	}

	// Symbol 0: ".rsrc" section static symbol (18 bytes)
	buf.Write(secName[:])
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0)) // Value
	_ = binary.Write(&buf, binary.LittleEndian, int16(1))  // SectionNumber (1-based)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0)) // Type
	buf.WriteByte(3)                                       // StorageClass = IMAGE_SYM_CLASS_STATIC
	buf.WriteByte(0)                                       // NumberOfAuxSymbols

	// Empty COFF string table (4-byte length = 4)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4))

	return os.WriteFile(outPath, buf.Bytes(), 0o644)
}

func align4(v uint32) uint32 {
	return (v + 3) &^ 3
}

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintf(os.Stderr, "usage: %s <out_dir> <png1> [png2 ...]\n", os.Args[0])
		os.Exit(1)
	}
	outDir := os.Args[1]
	entries := make([]iconEntry, 0, len(os.Args)-2)
	for _, p := range os.Args[2:] {
		e, err := loadIconEntry(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "load %s: %v\n", p, err)
			os.Exit(1)
		}
		entries = append(entries, e)
	}

	rsrc, relocs := buildRsrcSection(entries)
	// amd64: IMAGE_FILE_MACHINE_AMD64 (0x8664), IMAGE_REL_AMD64_ADDR32NB (0x0003)
	if err := writeCOFFSyso(filepath.Join(outDir, "rsrc_windows_amd64.syso"), 0x8664, 0x0003, rsrc, relocs); err != nil {
		fmt.Fprintf(os.Stderr, "write amd64 syso: %v\n", err)
		os.Exit(1)
	}
	// arm64: IMAGE_FILE_MACHINE_ARM64 (0xAA64), IMAGE_REL_ARM64_ADDR32NB (0x0002)
	if err := writeCOFFSyso(filepath.Join(outDir, "rsrc_windows_arm64.syso"), 0xAA64, 0x0002, rsrc, relocs); err != nil {
		fmt.Fprintf(os.Stderr, "write arm64 syso: %v\n", err)
		os.Exit(1)
	}
}
