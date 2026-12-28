package ui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/NeoXue-ai/GlideLink/internal/app"
	"github.com/NeoXue-ai/GlideLink/internal/identity"
)

//go:embed web/*
var webFS embed.FS

// Server serves the embedded local control panel and SSE live state stream on 127.0.0.1.
type Server struct {
	engine *app.Engine
	token  string
	ln     net.Listener
	httpSv *http.Server
	url    string
}

func NewServer(engine *app.Engine) (*Server, error) {
	var tb [32]byte
	if _, err := rand.Read(tb[:]); err != nil {
		return nil, err
	}
	return &Server{
		engine: engine,
		token:  hex.EncodeToString(tb[:]),
	}, nil
}

// Start binds an ephemeral localhost port and serves the UI until ctx cancels.
func (s *Server) Start(ctx context.Context) (string, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	s.ln = ln
	addr := ln.Addr().(*net.TCPAddr)
	s.url = fmt.Sprintf("http://127.0.0.1:%d/?token=%s", addr.Port, s.token)

	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		_ = ln.Close()
		return "", err
	}
	fileServer := http.FileServer(http.FS(sub))

	mux := http.NewServeMux()
	mux.Handle("/", fileServer)
	mux.HandleFunc("/api/state", s.auth(s.handleState))
	mux.HandleFunc("/api/events", s.auth(s.handleSSE))
	mux.HandleFunc("/api/pause", s.auth(s.handlePause))
	mux.HandleFunc("/api/settings", s.auth(s.handleSettings))
	mux.HandleFunc("/api/layout", s.auth(s.handleLayout))
	mux.HandleFunc("/api/pair/start", s.auth(s.handlePairStart))
	mux.HandleFunc("/api/pair/submit", s.auth(s.handlePairSubmit))
	mux.HandleFunc("/api/pair/cancel", s.auth(s.handlePairCancel))
	mux.HandleFunc("/api/unpair", s.auth(s.handleUnpair))
	mux.HandleFunc("/api/permissions/request", s.auth(s.handleRequestPermissions))
	mux.HandleFunc("/api/reveal", s.auth(s.handleReveal))
	mux.HandleFunc("/api/transfer/cancel", s.auth(s.handleTransferCancel))
	mux.HandleFunc("/api/upload", s.auth(s.handleUploadSend))
	mux.HandleFunc("/api/logs", s.auth(s.handleLogs))
	mux.HandleFunc("/api/focus", s.auth(s.handleFocus))
	mux.HandleFunc("/api/quit", s.auth(s.handleQuit))

	s.httpSv = &http.Server{Handler: mux}
	s.writePanelLock()
	go func() {
		_ = s.httpSv.Serve(ln)
	}()
	go func() {
		<-ctx.Done()
		s.removePanelLock()
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.httpSv.Shutdown(shutCtx)
	}()
	return s.url, nil
}

func (s *Server) panelLockPath() string {
	return filepath.Join(s.engine.Store().Dir(), "panel.lock")
}

func (s *Server) writePanelLock() {
	_ = os.WriteFile(s.panelLockPath(), []byte(s.url), 0o600)
}

func (s *Server) removePanelLock() {
	p := s.panelLockPath()
	if cur, err := os.ReadFile(p); err == nil && strings.TrimSpace(string(cur)) == s.url {
		_ = os.Remove(p)
	}
}

func (s *Server) URL() string   { return s.url }
func (s *Server) Token() string { return s.token }

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := r.Header.Get("X-GlideLink-Token")
		if tok == "" {
			tok = r.URL.Query().Get("token")
		}
		if subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.engine.Snapshot())
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := s.engine.Subscribe()
	defer s.engine.Unsubscribe(ch)

	send := func(snap app.StateSnapshot) {
		b, err := json.Marshal(snap)
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		flusher.Flush()
	}

	// Push immediate initial snapshot
	send(s.engine.Snapshot())

	// Periodic permission refresh ticker (e.g., detects macOS Accessibility toggle in real time)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case snap, ok := <-ch:
			if !ok {
				return
			}
			send(snap)
		case <-ticker.C:
			send(s.engine.Snapshot())
		}
	}
}

func (s *Server) handlePause(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paused bool `json:"paused"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.engine.SetPaused(body.Paused)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DeviceName      *string `json:"deviceName"`
		SmartCmdCtrl    *bool   `json:"smartCmdCtrl"`
		AutoStart       *bool   `json:"autoStart"`
		ClipboardSync   *bool   `json:"clipboardSync"`
		EdgeDragEnabled *bool   `json:"edgeDragEnabled"`
		ReceiveDir      *string `json:"receiveDir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if body.DeviceName != nil && strings.TrimSpace(*body.DeviceName) != "" {
		_ = s.engine.Store().SetDeviceName(*body.DeviceName)
	}
	err := s.engine.UpdateSettings(func(cfg *identity.Settings) {
		if body.SmartCmdCtrl != nil {
			cfg.SmartCmdCtrl = *body.SmartCmdCtrl
		}
		if body.AutoStart != nil {
			cfg.AutoStart = *body.AutoStart
		}
		if body.ClipboardSync != nil {
			cfg.ClipboardSync = *body.ClipboardSync
		}
		if body.EdgeDragEnabled != nil {
			cfg.EdgeDragEnabled = *body.EdgeDragEnabled
		}
		if body.ReceiveDir != nil && strings.TrimSpace(*body.ReceiveDir) != "" {
			cfg.ReceiveDir = filepath.Clean(strings.TrimSpace(*body.ReceiveDir))
		}
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleLayout(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Edge   identity.Edge `json:"edge"`
		PeerID string        `json:"peerId"`
		Unlink bool          `json:"unlink"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var err error
	if body.Unlink {
		err = s.engine.UnlinkPeer(body.PeerID)
	} else {
		err = s.engine.LinkEdge(body.Edge, body.PeerID)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePairStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IP          string `json:"ip"`
		ControlPort int    `json:"controlPort"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.engine.StartOutgoingPair(strings.TrimSpace(body.IP), body.ControlPort); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePairSubmit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PIN string `json:"pin"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	peer, err := s.engine.SubmitOutgoingPIN(strings.TrimSpace(body.PIN))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "peer": peer})
}

func (s *Server) handlePairCancel(w http.ResponseWriter, r *http.Request) {
	s.engine.Transport().CancelPendingPair()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleUnpair(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PeerID string `json:"peerId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.engine.UnpairPeer(body.PeerID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRequestPermissions(w http.ResponseWriter, r *http.Request) {
	s.engine.Driver().RequestPermissions()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleReveal(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.engine.Driver().RevealInFileManager(body.Path)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTransferCancel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TransferID string `json:"transferId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.engine.CancelTransfer(body.TransferID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleUploadSend accepts multipart file uploads dropped directly onto the Control Panel UI.
func (s *Server) handleUploadSend(w http.ResponseWriter, r *http.Request) {
	peerID := r.URL.Query().Get("peerId")
	if peerID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing peerId"})
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	tmpDir, err := os.MkdirTemp("", "glidelink-ui-send-*")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var paths []string
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		fname := filepath.Base(part.FileName())
		if fname == "" || fname == "." {
			_ = part.Close()
			continue
		}
		dst := filepath.Join(tmpDir, fname)
		f, err := os.Create(dst)
		if err != nil {
			_ = part.Close()
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		_, copyErr := io.Copy(f, part)
		_ = f.Close()
		_ = part.Close()
		if copyErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": copyErr.Error()})
			return
		}
		paths = append(paths, dst)
	}
	if len(paths) == 0 {
		_ = os.RemoveAll(tmpDir)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no files uploaded"})
		return
	}
	if err := s.engine.SendFilesToPeer(peerID, paths, "manual", "", 0.5); err != nil {
		_ = os.RemoveAll(tmpDir)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	// Clean staging dir safely after background stream finishes (or on next restart)
	go func() {
		time.Sleep(10 * time.Minute)
		_ = os.RemoveAll(tmpDir)
	}()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	logPath := filepath.Join(s.engine.Store().Dir(), "glidelink.log")
	raw, err := os.ReadFile(logPath)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]string{"logs": ""})
		return
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) > 120 {
		lines = lines[len(lines)-120:]
	}
	writeJSON(w, http.StatusOK, map[string]string{"logs": strings.Join(lines, "\n")})
}

func (s *Server) handleFocus(w http.ResponseWriter, r *http.Request) {
	s.engine.Driver().OpenControlPanel()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleQuit(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	go func() {
		time.Sleep(150 * time.Millisecond)
		s.engine.Stop()
	}()
}
