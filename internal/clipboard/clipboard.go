package clipboard

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"image"
	_ "image/png"
	"sort"
	"strings"
	"sync"
)

// Kind identifies the semantic clipboard type.
type Kind string

const (
	KindText  Kind = "text"
	KindImage Kind = "image"
	KindFiles Kind = "files"
)

// Content represents a platform-neutral clipboard snapshot.
type Content struct {
	Kind  Kind
	Text  string
	PNG   []byte
	Files []string
}

// Hash returns a stable SHA-256 content hash used for deduplication and anti-echo suppression.
// For images, it hashes canonical decoded RGBA pixels + dimensions so PNG re-encoding differences
// between macOS AppKit, Windows CF_DIB, and Go image/png produce the exact same hash (zero echo loops!).
func (c Content) Hash() string {
	h := sha256.New()
	h.Write([]byte(c.Kind))
	h.Write([]byte(":"))
	switch c.Kind {
	case KindText:
		h.Write([]byte(c.Text))
	case KindImage:
		if img, _, err := image.Decode(bytes.NewReader(c.PNG)); err == nil {
			b := img.Bounds()
			var dims [8]byte
			binary.BigEndian.PutUint32(dims[0:4], uint32(b.Dx()))
			binary.BigEndian.PutUint32(dims[4:8], uint32(b.Dy()))
			h.Write(dims[:])
			row := make([]byte, b.Dx()*4)
			for y := b.Min.Y; y < b.Max.Y; y++ {
				for x := b.Min.X; x < b.Max.X; x++ {
					r, g, bl, a := img.At(x, y).RGBA()
					off := (x - b.Min.X) * 4
					row[off] = byte(r >> 8)
					row[off+1] = byte(g >> 8)
					row[off+2] = byte(bl >> 8)
					row[off+3] = byte(a >> 8)
				}
				h.Write(row)
			}
		} else {
			h.Write(c.PNG)
		}
	case KindFiles:
		cp := append([]string(nil), c.Files...)
		sort.Strings(cp)
		h.Write([]byte(strings.Join(cp, "\n")))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Guard tracks recently injected remote clipboard hashes so local OS watchers never echo them back.
type Guard struct {
	mu             sync.Mutex
	lastRemoteHash string
	lastLocalHash  string
}

func NewGuard() *Guard {
	return &Guard{}
}

// MarkRemoteInjected records a hash we are about to write into the local OS clipboard.
func (g *Guard) MarkRemoteInjected(hash string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lastRemoteHash = hash
	g.lastLocalHash = hash
}

// ShouldBroadcastLocal returns true iff a local clipboard change is genuinely new and not a remote echo.
func (g *Guard) ShouldBroadcastLocal(hash string) bool {
	if hash == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if hash == g.lastRemoteHash || hash == g.lastLocalHash {
		return false
	}
	g.lastLocalHash = hash
	return true
}
