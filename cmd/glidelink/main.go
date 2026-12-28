package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/NeoXue-ai/GlideLink/internal/app"
	"github.com/NeoXue-ai/GlideLink/internal/discovery"
	"github.com/NeoXue-ai/GlideLink/internal/transport"
	"github.com/NeoXue-ai/GlideLink/internal/ui"
)

func init() {
	// Required by macOS Cocoa (NSApplication) and Windows Win32 hook/tray loops.
	runtime.LockOSThread()
}

func main() {
	background := flag.Bool("background", false, "start silently in menu bar / system tray without opening the control panel")
	dataDir := flag.String("data-dir", "", "override config/certificate directory")
	ctrlPort := flag.Int("control-port", transport.DefaultControlPort, "TLS control/input TCP port")
	dataPort := flag.Int("data-port", transport.DefaultDataPort, "TLS bulk file TCP port")
	discPort := flag.Int("discovery-port", discovery.DefaultDiscoveryPort, "LAN discovery UDP port")
	flag.Parse()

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
