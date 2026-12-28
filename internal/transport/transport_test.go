package transport

import (
	"context"
	"crypto/tls"
	"io"
	"testing"
	"time"

	"github.com/NeoXue-ai/GlideLink/internal/identity"
	"github.com/NeoXue-ai/GlideLink/internal/protocol"
)

func TestPairingAndDualChannelTransport(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	storeA, err := identity.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	storeB, err := identity.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	pinCh := make(chan string, 1)
	mouseCh := make(chan [2]int16, 1)
	udpMoveCh := make(chan [3]int32, 4)
	dataCh := make(chan string, 1)
	connectedB := make(chan string, 1)

	mgrA := NewManager(storeA, 0, 0, Callbacks{})
	mgrB := NewManager(storeB, 0, 0, Callbacks{
		OnPairPrompt: func(req *IncomingPairRequest) {
			if req != nil {
				select {
				case pinCh <- req.PIN:
				default:
				}
			}
		},
		OnPeerConnected: func(ps *PeerSession) {
			connectedB <- ps.DeviceID
		},
		OnFrame: func(ps *PeerSession, frame protocol.Frame) {
			if frame.Type == protocol.MsgMouseMoveRel {
				dx, dy, err := protocol.DecodeMouseRel(frame.Payload)
				if err == nil {
					mouseCh <- [2]int16{dx, dy}
				}
			}
		},
		OnUDPMouseSync: func(ps *PeerSession, epoch uint16, moveSeq uint32, cumX, cumY int32) {
			udpMoveCh <- [3]int32{int32(epoch), cumX, cumY}
		},
		OnDataStream: func(peer identity.TrustedPeer, conn *tls.Conn) {
			defer conn.Close()
			b, _ := io.ReadAll(conn)
			dataCh <- string(b)
		},
	})

	if err := mgrA.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := mgrB.Start(ctx); err != nil {
		t.Fatal(err)
	}

	// Untrusted connect must fail
	if err := mgrA.ConnectTrusted(ctx, storeB.DeviceID(), "127.0.0.1", mgrB.ControlPort()); err == nil {
		t.Fatal("expected untrusted connect to fail")
	}

	// Perform 6-digit PIN pairing A -> B
	pc, err := mgrA.StartPairing(ctx, "127.0.0.1", mgrB.ControlPort())
	if err != nil {
		t.Fatalf("StartPairing: %v", err)
	}
	var pin string
	select {
	case pin = <-pinCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for PIN prompt on peer B")
	}

	peerB, err := pc.SubmitPIN(pin)
	if err != nil {
		t.Fatalf("SubmitPIN: %v", err)
	}
	if peerB.DeviceID != storeB.DeviceID() {
		t.Fatalf("unexpected paired device id %s", peerB.DeviceID)
	}

	// Connect trusted over Channel 1
	if err := mgrA.ConnectTrusted(ctx, storeB.DeviceID(), "127.0.0.1", mgrB.ControlPort()); err != nil {
		t.Fatalf("ConnectTrusted: %v", err)
	}
	select {
	case id := <-connectedB:
		if id != storeA.DeviceID() {
			t.Fatalf("unexpected connected peer %s", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for peer B connect callback")
	}

	// Send mouse delta on Channel 1
	sessA, ok := mgrA.Session(storeB.DeviceID())
	if !ok {
		t.Fatal("missing session on A")
	}
	if err := sessA.SendFrame(protocol.MsgMouseMoveRel, protocol.EncodeMouseRel(17, -9)); err != nil {
		t.Fatalf("SendFrame: %v", err)
	}
	select {
	case mv := <-mouseCh:
		if mv[0] != 17 || mv[1] != -9 {
			t.Fatalf("mouse delta mismatch: %v", mv)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for mouse delta on B")
	}

	// Verify encrypted UDP fast-path activates and delivers cumulative mouse moves
	deadline := time.Now().Add(2 * time.Second)
	for !sessA.UDPActive() && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if !sessA.UDPActive() {
		t.Fatal("expected UDP fast-path to become active")
	}
	if err := sessA.SendUDPMouseSync(7, 1, 123, -45); err != nil {
		t.Fatalf("SendUDPMouseSync: %v", err)
	}
	select {
	case um := <-udpMoveCh:
		if um[0] != 7 || um[1] != 123 || um[2] != -45 {
			t.Fatalf("unexpected udp mouse sync: %v", um)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for encrypted UDP mouse sync on B")
	}

	// Stream payload on Channel 2 (bulk data)
	dconn, err := mgrA.DialData(ctx, storeB.DeviceID())
	if err != nil {
		t.Fatalf("DialData: %v", err)
	}
	_, _ = dconn.Write([]byte("hello-glidelink-bulk"))
	_ = dconn.Close()

	select {
	case got := <-dataCh:
		if got != "hello-glidelink-bulk" {
			t.Fatalf("data mismatch: %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for bulk data on B")
	}
}
