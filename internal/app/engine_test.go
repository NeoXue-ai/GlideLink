package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NeoXue-ai/GlideLink/internal/clipboard"
	"github.com/NeoXue-ai/GlideLink/internal/identity"
	"github.com/NeoXue-ai/GlideLink/internal/platform/mock"
	"github.com/NeoXue-ai/GlideLink/internal/protocol"
	"github.com/NeoXue-ai/GlideLink/internal/topology"
)

func TestFullDualPeerEndToEndWorkflow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	drvA := mock.New(1920, 1080)
	drvB := mock.New(2560, 1440)
	recvDirB := t.TempDir()

	engA, err := New(Config{DataDir: t.TempDir(), DisableMDNS: true, Driver: drvA})
	if err != nil {
		t.Fatal(err)
	}
	engB, err := New(Config{DataDir: t.TempDir(), DisableMDNS: true, Driver: drvB})
	if err != nil {
		t.Fatal(err)
	}
	_ = engB.Store().UpdateSettings(func(s *identity.Settings) {
		s.ReceiveDir = recvDirB
	})

	if err := engA.Start(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if err := engB.Start(ctx, ""); err != nil {
		t.Fatal(err)
	}
	defer engA.Stop()
	defer engB.Stop()

	// 1. Live 6-digit PIN pairing A -> B
	if err := engA.StartOutgoingPair("127.0.0.1", engB.ControlPort()); err != nil {
		t.Fatalf("StartOutgoingPair: %v", err)
	}
	var pin string
	waitFor(t, 3*time.Second, func() bool {
		if req := engB.Transport().PendingPair(); req != nil {
			pin = req.PIN
			return true
		}
		return false
	}, "peer B PIN prompt")

	if _, err := engA.SubmitOutgoingPIN(pin); err != nil {
		t.Fatalf("SubmitOutgoingPIN: %v", err)
	}

	// Wait for automatic TLS 1.3 connection + UDP fast-path + reciprocal topology sync (A right -> B left)
	waitFor(t, 3*time.Second, func() bool {
		sA, okA := engA.Transport().Session(engB.Store().DeviceID())
		sB, okB := engB.Transport().Session(engA.Store().DeviceID())
		return okA && okB && sA.UDPActive() && sB.UDPActive() &&
			engB.Store().Settings().EdgeLinks[identity.EdgeLeft] == engA.Store().DeviceID()
	}, "mutual TLS + encrypted UDP fast-path & reciprocal topology sync")

	// 2. Mouse glide from A's right edge -> B's left edge + UDP mouse move + idempotent click sync + keyboard
	drvA.Callbacks.OnEdgeHit(identity.EdgeRight, 0.5)
	waitFor(t, 2*time.Second, func() bool {
		return engA.Snapshot().Topology.Mode == topology.ModeControllingRemote &&
			engB.Snapshot().Topology.Mode == topology.ModeControlledByRemote
	}, "remote screen entry")

	_, _, startX, startY, _, _, _ := drvB.Snapshot()
	// drvA (1920x1080) -> drvB (2560x1440) scales by 4/3: (42, -18) -> (+56, -24)
	drvA.Callbacks.OnCapturedMouseRel(42, -18)
	drvA.Callbacks.OnCapturedMouseButton(protocol.MouseLeft, true)
	drvA.Callbacks.OnCapturedMouseButton(protocol.MouseLeft, false)
	waitFor(t, 2*time.Second, func() bool {
		_, _, curX, curY, _, _, _ := drvB.Snapshot()
		return curX == startX+56 && curY == startY-24
	}, "encrypted UDP mouse move + idempotent TCP pre-click sync")
	// Confirm neither UDP nor TCP pre-click sync double-counted the move
	time.Sleep(50 * time.Millisecond)
	if _, _, curX, curY, _, _, _ := drvB.Snapshot(); curX != startX+56 || curY != startY-24 {
		t.Fatalf("unexpected double-counted cursor delta: got (%.0f, %.0f) want (%.0f, %.0f)", curX, curY, startX+56, startY-24)
	}

	drvA.Callbacks.OnCapturedKey(protocol.HIDC, true, protocol.ModMeta)
	waitFor(t, 2*time.Second, func() bool {
		_, _, _, _, keys, _, _ := drvB.Snapshot()
		return len(keys) == 1 && keys[0].HID == protocol.HIDC && keys[0].Down
	}, "key injection on peer B")

	// 3. Touch-to-drive physical reclaim on B: verify A releases capture & smoothly warps 8% inside its right exit edge
	drvB.Callbacks.OnPhysicalActivity()
	waitFor(t, 2*time.Second, func() bool {
		return engA.Snapshot().Topology.Mode == topology.ModeLocal &&
			engB.Snapshot().Topology.Mode == topology.ModeLocal
	}, "physical activity reclaim")
	captA, _, ax, ay, _, _, _ := drvA.Snapshot()
	wantAX := float32(0.92 * 1920)
	wantAY := float32(0.5 * 1080)
	if captA || ax < wantAX-2 || ax > wantAX+2 || ay < wantAY-2 || ay > wantAY+2 {
		t.Fatalf("unexpected controller A cursor state after reclaim: capturing=%v pos=(%.1f, %.1f) want=(%.1f, %.1f)", captA, ax, ay, wantAX, wantAY)
	}

	// 4. Universal clipboard text sync A -> B (zero echo)
	drvA.Callbacks.OnClipboardChanged(clipboard.Content{Kind: clipboard.KindText, Text: "丝滑互联测试"})
	waitFor(t, 2*time.Second, func() bool {
		_, _, _, _, _, clip, _ := drvB.Snapshot()
		return clip != nil && clip.Kind == clipboard.KindText && clip.Text == "丝滑互联测试"
	}, "clipboard text sync A->B")

	// 5. Synchronized dual-screen EdgeDragFX + drag-and-drop nested folder A -> B
	drvA.Callbacks.OnLocalEdgeDragFX(identity.EdgeRight, 0.42, "hover")
	waitFor(t, 2*time.Second, func() bool {
		fxA := drvA.EdgeFX()
		fxB := drvB.EdgeFX()
		return fxA != nil && fxA.Edge == identity.EdgeRight && fxA.Phase == "hover" && fxA.Direction == "send" &&
			fxB != nil && fxB.Edge == identity.EdgeLeft && fxB.Phase == "hover" && fxB.Direction == "receive"
	}, "dual-screen synchronized edge drag FX")

	srcDir := t.TempDir()
	folder := filepath.Join(srcDir, "DesignAssets")
	_ = os.MkdirAll(folder, 0o755)
	_ = os.WriteFile(filepath.Join(folder, "logo.svg"), []byte("<svg>GlideLink</svg>"), 0o644)

	drvA.Callbacks.OnEdgeFilesDropped(identity.EdgeRight, 0.4, []string{folder})
	waitFor(t, 4*time.Second, func() bool {
		fxA := drvA.EdgeFX()
		fxB := drvB.EdgeFX()
		_, _, _, _, _, clip, card := drvB.Snapshot()
		return fxA != nil && fxA.Phase == "burst" && fxB != nil && fxB.Phase == "burst" &&
			card != nil && card.Status == "completed" && len(card.SavedPaths) == 1 &&
			clip != nil && clip.Kind == clipboard.KindFiles && len(clip.Files) == 1
	}, "edge drag-and-drop burst FX, completion, clipboard injection, and floating pill")

	_, _, _, _, _, _, card := drvB.Snapshot()
	gotSVG, err := os.ReadFile(filepath.Join(card.SavedPaths[0], "logo.svg"))
	if err != nil || string(gotSVG) != "<svg>GlideLink</svg>" {
		t.Fatalf("received folder file mismatch: %q err=%v", string(gotSVG), err)
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}
