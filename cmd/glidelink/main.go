package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/NeoXue-ai/GlideLink/internal/app"
	"github.com/NeoXue-ai/GlideLink/internal/discovery"
	"github.com/NeoXue-ai/GlideLink/internal/identity"
	"github.com/NeoXue-ai/GlideLink/internal/transport"
	"github.com/NeoXue-ai/GlideLink/internal/ui"
)

func init() {
	// Required by macOS Cocoa (NSApplication) and Windows Win32 hook/tray loops.
	runtime.LockOSThread()
}

type safeLogWriter struct {
	file   *os.File
	stderr *os.File
}

func (w *safeLogWriter) Write(p []byte) (int, error) {
	if w.file != nil {
		_, _ = w.file.Write(p)
	}
	if w.stderr != nil {
		// On Windows -H windowsgui, stderr handle may be invalid; ignore errors so file logging always succeeds.
		_, _ = w.stderr.Write(p)
	}
	return len(p), nil
}

func setupLogFile(dataDir string) *os.File {
	if dataDir == "" {
		dir, err := identity.DefaultDataDir()
		if err != nil {
			return nil
		}
		dataDir = dir
	}
	_ = os.MkdirAll(dataDir, 0o700)
	logPath := filepath.Join(dataDir, "glidelink.log")
	if info, err := os.Stat(logPath); err == nil && info.Size() > 2*1024*1024 {
		_ = os.Remove(logPath)
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil
	}
	log.SetOutput(&safeLogWriter{file: f, stderr: os.Stderr})
	log.SetFlags(log.Ldate | log.Ltime | log.Lmicroseconds)
	return f
}

// tryFocusExistingInstance checks if GlideLink is already running for dataDir.
// If so, it asks the existing instance to open & focus its Control Panel (when !background) and returns true.
func tryFocusExistingInstance(dataDir string, background bool) bool {
	if dataDir == "" {
		dir, err := identity.DefaultDataDir()
		if err != nil {
			return false
		}
		dataDir = dir
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, "panel.lock"))
	if err != nil {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(string(raw)))
	if err != nil || u.Host == "" {
		return false
	}
	tok := u.Query().Get("token")
	if tok == "" {
		return false
	}
	endpoint := "http://" + u.Host + "/api/state"
	if !background {
		endpoint = "http://" + u.Host + "/api/focus"
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, nil)
	if err != nil {
		return false
	}
	req.Header.Set("X-GlideLink-Token", tok)
	client := &http.Client{Timeout: 600 * time.Millisecond}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func main() {
	background := flag.Bool("background", false, "start silently in menu bar / system tray without opening the control panel")
	dataDir := flag.String("data-dir", "", "override config/certificate directory")
	ctrlPort := flag.Int("control-port", transport.DefaultControlPort, "TLS control/input TCP port")
	dataPort := flag.Int("data-port", transport.DefaultDataPort, "TLS bulk file TCP port")
	discPort := flag.Int("discovery-port", discovery.DefaultDiscoveryPort, "LAN discovery UDP port")
	flag.Parse()

	if tryFocusExistingInstance(*dataDir, *background) {
		return
	}

	if lf := setupLogFile(*dataDir); lf != nil {
		defer lf.Close()
	}
	log.Printf("[main] GlideLink starting (os=%s arch=%s background=%v)", runtime.GOOS, runtime.GOARCH, *background)

	driver := newPlatformDriver()

	eng, err := app.New(app.Config{
		DataDir:       *dataDir,
		DiscoveryPort: *discPort,
		ControlPort:   *ctrlPort,
		DataPort:      *dataPort,
		Driver:        driver,
	})
	if err != nil {
		log.Fatalf("glidelink init failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	uiSrv, err := ui.NewServer(eng)
	if err != nil {
		log.Fatalf("ui server init failed: %v", err)
	}
	uiURL, err := uiSrv.Start(ctx)
	if err != nil {
		log.Fatalf("ui server start failed: %v", err)
	}

	if err := eng.Start(ctx, uiURL); err != nil {
		log.Fatalf("glidelink start failed: %v", err)
	}

	if !*background {
		driver.OpenControlPanel()
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		eng.Stop()
	}()

	driver.RunMainLoop()
}
