package clipboard

import (
	"crypto/sha256"
	"encoding/hex"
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
func (c Content) Hash() string {
	h := sha256.New()
	h.Write([]byte(c.Kind))
	h.Write([]byte(":"))
	switch c.Kind {
	case KindText:
		h.Write([]byte(c.Text))
	case KindImage:
		h.Write(c.PNG)
	case KindFiles:
		cp := append([]string(nil), c.Files...)
		sort.Strings(cp)
		h.Write([]byte(strings.Join(cp, "\n")))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Guard tracks recently injected remote clipboard hashes so local OS watchers never echo them back.
type Guard struct {
	mu              sync.Mutex
	lastRemoteHash  string
	lastLocalHash   string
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
