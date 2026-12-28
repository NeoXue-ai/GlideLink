package transfer

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/NeoXue-ai/GlideLink/internal/protocol"
)

const chunkBufSize = 256 * 1024

// Progress reports live state for an outgoing or incoming transfer.
type Progress struct {
	TransferID string   `json:"transferId"`
	Direction  string   `json:"direction"` // "send" | "receive"
	PeerID     string   `json:"peerId"`
	PeerName   string   `json:"peerName"`
	Source     string   `json:"source"` // "drag" | "clipboard" | "manual"
	PrimaryName string  `json:"primaryName"`
	ItemCount  int      `json:"itemCount"`
	TotalBytes int64    `json:"totalBytes"`
	DoneBytes  int64    `json:"doneBytes"`
	SpeedBps   int64    `json:"speedBps"`
	Status     string   `json:"status"` // "transferring" | "completed" | "failed" | "cancelled"
	Error      string   `json:"error,omitempty"`
	SavedPaths []string `json:"savedPaths,omitempty"`
	StartedAt  time.Time `json:"startedAt"`
}

// PreparedItem maps a sanitized relative wire path to its local source filesystem path.
type PreparedItem struct {
	LocalPath string
	Meta      protocol.TransferItemMeta
}

// PreparedTransfer is ready to be offered and streamed over Channel 2.
type PreparedTransfer struct {
	TransferID  string
	PrimaryName string
	TotalBytes  int64
	Items       []PreparedItem
}

// NewTransferID generates a random hex transfer identifier.
func NewTransferID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// PreparePaths walks a list of local files and/or folders and produces a flat streaming manifest.
func PreparePaths(paths []string) (*PreparedTransfer, error) {
	if len(paths) == 0 {
		return nil, errors.New("no paths to transfer")
	}
	pt := &PreparedTransfer{
		TransferID: NewTransferID(),
	}
	seenTop := make(map[string]int)

	for _, raw := range paths {
		clean := filepath.Clean(raw)
		info, err := os.Stat(clean)
		if err != nil {
			return nil, fmt.Errorf("stat %s: %w", clean, err)
		}
		base := filepath.Base(clean)
		if base == "" || base == "." || base == string(filepath.Separator) {
			continue
		}
		// Deduplicate identical top-level basenames from different folders
		topName := base
		if cnt := seenTop[base]; cnt > 0 {
			ext := filepath.Ext(base)
			stem := strings.TrimSuffix(base, ext)
			topName = fmt.Sprintf("%s (%d)%s", stem, cnt+1, ext)
		}
		seenTop[base]++
		if pt.PrimaryName == "" {
			pt.PrimaryName = topName
		}

		if !info.IsDir() {
			pt.Items = append(pt.Items, PreparedItem{
				LocalPath: clean,
				Meta: protocol.TransferItemMeta{
					RelPath: filepath.ToSlash(topName),
					Size:    info.Size(),
					IsDir:   false,
				},
			})
			pt.TotalBytes += info.Size()
			continue
		}

		// Directory: record root dir and walk recursively
		pt.Items = append(pt.Items, PreparedItem{
			LocalPath: clean,
			Meta: protocol.TransferItemMeta{
				RelPath: filepath.ToSlash(topName),
				IsDir:   true,
			},
		})
		err = filepath.WalkDir(clean, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if p == clean {
				return nil
			}
			// Skip macOS metadata clutter & symlinks for safety
			if d.Name() == ".DS_Store" || d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			rel, err := filepath.Rel(clean, p)
			if err != nil {
				return err
			}
			wireRel := filepath.ToSlash(filepath.Join(topName, rel))
			if d.IsDir() {
				pt.Items = append(pt.Items, PreparedItem{
					LocalPath: p,
					Meta:      protocol.TransferItemMeta{RelPath: wireRel, IsDir: true},
				})
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return err
			}
			pt.Items = append(pt.Items, PreparedItem{
				LocalPath: p,
				Meta: protocol.TransferItemMeta{
					RelPath: wireRel,
					Size:    fi.Size(),
					IsDir:   false,
				},
			})
			pt.TotalBytes += fi.Size()
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("walk %s: %w", clean, err)
		}
	}

	if len(pt.Items) == 0 {
		return nil, errors.New("no transferable files found")
	}
	return pt, nil
}

// SanitizeRelPath validates a wire relative path and prevents path traversal attacks.
func SanitizeRelPath(wirePath string) (string, error) {
	if wirePath == "" {
		return "", errors.New("empty relative path")
	}
	if strings.ContainsRune(wirePath, 0) {
		return "", errors.New("null byte in path")
	}
	normalized := strings.ReplaceAll(wirePath, "\\", "/")
	if strings.HasPrefix(normalized, "/") {
		return "", fmt.Errorf("absolute path rejected: %q", wirePath)
	}
	// Reject Windows drive letters like C:foo
	if len(normalized) >= 2 && normalized[1] == ':' {
		return "", fmt.Errorf("drive-prefixed path rejected: %q", wirePath)
	}
	parts := strings.Split(normalized, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", fmt.Errorf("path traversal rejected: %q", wirePath)
		}
		cleanParts = append(cleanParts, p)
	}
	if len(cleanParts) == 0 {
		return "", fmt.Errorf("empty sanitized path: %q", wirePath)
	}
	return filepath.Join(cleanParts...), nil
}

// UniqueDestPath returns a collision-free path under destDir (appending " (2)", " (3)" if needed).
func UniqueDestPath(destDir, name string) string {
	candidate := filepath.Join(destDir, name)
	if _, err := os.Lstat(candidate); os.IsNotExist(err) {
		return candidate
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 2; i < 10000; i++ {
		c := filepath.Join(destDir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Lstat(c); os.IsNotExist(err) {
			return c
		}
	}
	return filepath.Join(destDir, fmt.Sprintf("%s-%d%s", stem, time.Now().UnixNano(), ext))
}

// SendStream writes a PreparedTransfer over a dedicated Channel 2 bulk TLS connection.
// Stream format:
//   [2B idLen][idBytes][4B itemCount]
//   for each item: [1B isDir][2B pathLen][pathBytes][8B size][raw bytes if !isDir]
func SendStream(ctx context.Context, w io.Writer, pt *PreparedTransfer, onProgress func(doneBytes, speedBps int64)) error {
	idBytes := []byte(pt.TransferID)
	var hdr [6]byte
	binary.BigEndian.PutUint16(hdr[0:2], uint16(len(idBytes)))
	if _, err := w.Write(hdr[0:2]); err != nil {
		return err
	}
	if _, err := w.Write(idBytes); err != nil {
		return err
	}
	binary.BigEndian.PutUint32(hdr[2:6], uint32(len(pt.Items)))
	if _, err := w.Write(hdr[2:6]); err != nil {
		return err
	}

	buf := make([]byte, chunkBufSize)
	var doneBytes int64
	started := time.Now()
	lastReport := time.Now()

	for _, item := range pt.Items {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		pathBytes := []byte(item.Meta.RelPath)
		var itemHdr [11]byte
		if item.Meta.IsDir {
			itemHdr[0] = 1
		}
		binary.BigEndian.PutUint16(itemHdr[1:3], uint16(len(pathBytes)))
		binary.BigEndian.PutUint64(itemHdr[3:11], uint64(item.Meta.Size))
		if _, err := w.Write(itemHdr[0:3]); err != nil {
			return err
		}
		if _, err := w.Write(pathBytes); err != nil {
			return err
		}
		if _, err := w.Write(itemHdr[3:11]); err != nil {
			return err
		}

		if item.Meta.IsDir || item.Meta.Size == 0 {
			continue
		}

		f, err := os.Open(item.LocalPath)
		if err != nil {
			return err
		}
		remaining := item.Meta.Size
		for remaining > 0 {
			if ctx.Err() != nil {
				_ = f.Close()
				return ctx.Err()
			}
			toRead := int64(len(buf))
			if remaining < toRead {
				toRead = remaining
			}
			n, rerr := f.Read(buf[:toRead])
			if n > 0 {
				if _, werr := w.Write(buf[:n]); werr != nil {
					_ = f.Close()
					return werr
				}
				remaining -= int64(n)
				doneBytes += int64(n)
				if onProgress != nil && time.Since(lastReport) >= 120*time.Millisecond {
					elapsed := time.Since(started).Seconds()
					speed := int64(0)
					if elapsed > 0.05 {
						speed = int64(float64(doneBytes) / elapsed)
					}
					onProgress(doneBytes, speed)
					lastReport = time.Now()
				}
			}
			if rerr != nil {
				_ = f.Close()
				if errors.Is(rerr, io.EOF) && remaining == 0 {
					break
				}
				return rerr
			}
		}
		_ = f.Close()
	}

	if onProgress != nil {
		elapsed := time.Since(started).Seconds()
		speed := int64(0)
		if elapsed > 0.01 {
			speed = int64(float64(doneBytes) / elapsed)
		}
		onProgress(doneBytes, speed)
	}
	return nil
}

// ReadStreamHeader reads the transfer ID and item count from an incoming Channel 2 stream.
func ReadStreamHeader(r io.Reader) (transferID string, itemCount uint32, err error) {
	var lenBuf [2]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return "", 0, err
	}
	idLen := binary.BigEndian.Uint16(lenBuf[:])
	if idLen == 0 || idLen > 128 {
		return "", 0, fmt.Errorf("invalid transfer id len %d", idLen)
	}
	idBytes := make([]byte, idLen)
	if _, err := io.ReadFull(r, idBytes); err != nil {
		return "", 0, err
	}
	var cntBuf [4]byte
	if _, err := io.ReadFull(r, cntBuf[:]); err != nil {
		return "", 0, err
	}
	return string(idBytes), binary.BigEndian.Uint32(cntBuf[:]), nil
}

// ReceiveStreamBody receives all items after ReadStreamHeader into destDir atomically with collision-safe top-level names.
// Returns the list of top-level saved paths (files or folders) suitable for clipboard & floating pill display.
func ReceiveStreamBody(ctx context.Context, r io.Reader, transferID string, itemCount uint32, destDir string, onProgress func(doneBytes, speedBps int64)) ([]string, error) {
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return nil, err
	}
	// Stage under hidden temp folder inside destDir so atomic os.Rename stays on the same filesystem!
	stageDir := filepath.Join(destDir, ".glidelink-stage-"+transferID)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return nil, err
	}
	defer os.RemoveAll(stageDir)

	buf := make([]byte, chunkBufSize)
	var doneBytes int64
	started := time.Now()
	lastReport := time.Now()

	topOrder := make([]string, 0)
	topSeen := make(map[string]struct{})

	for i := uint32(0); i < itemCount; i++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var itemMetaHdr [3]byte
		if _, err := io.ReadFull(r, itemMetaHdr[:]); err != nil {
			return nil, err
		}
		isDir := itemMetaHdr[0] != 0
		pathLen := binary.BigEndian.Uint16(itemMetaHdr[1:3])
		if pathLen == 0 || pathLen > 4096 {
			return nil, fmt.Errorf("invalid path len %d", pathLen)
		}
		pathBytes := make([]byte, pathLen)
		if _, err := io.ReadFull(r, pathBytes); err != nil {
			return nil, err
		}
		var sizeBuf [8]byte
		if _, err := io.ReadFull(r, sizeBuf[:]); err != nil {
			return nil, err
		}
		size := int64(binary.BigEndian.Uint64(sizeBuf[:]))
		if size < 0 {
			return nil, errors.New("negative file size")
		}

		rel, err := SanitizeRelPath(string(pathBytes))
		if err != nil {
			return nil, err
		}
		topName := strings.Split(filepath.ToSlash(rel), "/")[0]
		if _, ok := topSeen[topName]; !ok {
			topSeen[topName] = struct{}{}
			topOrder = append(topOrder, topName)
		}

		dstPath := filepath.Join(stageDir, rel)
		if isDir {
			if err := os.MkdirAll(dstPath, 0o755); err != nil {
				return nil, err
			}
			continue
		}

		if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return nil, err
		}
		remaining := size
		for remaining > 0 {
			if ctx.Err() != nil {
				_ = f.Close()
				return nil, ctx.Err()
			}
			toRead := int64(len(buf))
			if remaining < toRead {
				toRead = remaining
			}
			n, rerr := r.Read(buf[:toRead])
			if n > 0 {
				if _, werr := f.Write(buf[:n]); werr != nil {
					_ = f.Close()
					return nil, werr
				}
				remaining -= int64(n)
				doneBytes += int64(n)
				if onProgress != nil && time.Since(lastReport) >= 120*time.Millisecond {
					elapsed := time.Since(started).Seconds()
					speed := int64(0)
					if elapsed > 0.05 {
						speed = int64(float64(doneBytes) / elapsed)
					}
					onProgress(doneBytes, speed)
					lastReport = time.Now()
				}
			}
			if rerr != nil {
				_ = f.Close()
				return nil, rerr
			}
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	}

	// Atomically promote each top-level file/folder from stageDir to collision-safe destDir
	saved := make([]string, 0, len(topOrder))
	for _, topName := range topOrder {
		src := filepath.Join(stageDir, topName)
		dst := UniqueDestPath(destDir, topName)
		if err := os.Rename(src, dst); err != nil {
			return nil, fmt.Errorf("commit %s: %w", topName, err)
		}
		saved = append(saved, dst)
	}

	if onProgress != nil {
		elapsed := time.Since(started).Seconds()
		speed := int64(0)
		if elapsed > 0.01 {
			speed = int64(float64(doneBytes) / elapsed)
		}
		onProgress(doneBytes, speed)
	}
	return saved, nil
}

// Tracker stores active & recent transfer progress for the UI and cancellation.
type Tracker struct {
	mu       sync.RWMutex
	items    map[string]*Progress
	order    []string
	cancels  map[string]context.CancelFunc
	onUpdate func(Progress)
}

func NewTracker(onUpdate func(Progress)) *Tracker {
	return &Tracker{
		items:    make(map[string]*Progress),
		cancels:  make(map[string]context.CancelFunc),
		onUpdate: onUpdate,
	}
}

func (tr *Tracker) Start(p Progress, cancel context.CancelFunc) {
	tr.mu.Lock()
	cp := p
	tr.items[p.TransferID] = &cp
	tr.order = append([]string{p.TransferID}, tr.order...)
	if len(tr.order) > 30 {
		old := tr.order[len(tr.order)-1]
		tr.order = tr.order[:len(tr.order)-1]
		delete(tr.items, old)
	}
	if cancel != nil {
		tr.cancels[p.TransferID] = cancel
	}
	tr.mu.Unlock()
	if tr.onUpdate != nil {
		tr.onUpdate(cp)
	}
}

func (tr *Tracker) Update(id string, fn func(*Progress)) {
	tr.mu.Lock()
	p, ok := tr.items[id]
	if !ok {
		tr.mu.Unlock()
		return
	}
	fn(p)
	cp := *p
	if cp.Status != "transferring" {
		delete(tr.cancels, id)
	}
	tr.mu.Unlock()
	if tr.onUpdate != nil {
		tr.onUpdate(cp)
	}
}

func (tr *Tracker) Cancel(id string) bool {
	tr.mu.Lock()
	cancel, ok := tr.cancels[id]
	if ok {
		delete(tr.cancels, id)
	}
	tr.mu.Unlock()
	if ok && cancel != nil {
		cancel()
		return true
	}
	return false
}

func (tr *Tracker) Recent() []Progress {
	tr.mu.RLock()
	defer tr.mu.RUnlock()
	out := make([]Progress, 0, len(tr.order))
	for _, id := range tr.order {
		if p, ok := tr.items[id]; ok {
			out = append(out, *p)
		}
	}
	return out
}
