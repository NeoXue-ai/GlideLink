package topology

import (
	"testing"

	"github.com/NeoXue-ai/GlideLink/internal/identity"
)

func TestSymmetricTransitionsAndReclaim(t *testing.T) {
	sm := New(nil)
	if sm.Snapshot().Mode != ModeLocal {
		t.Fatal("expected initial ModeLocal")
	}
	if !sm.EnterRemote("peer-b", identity.EdgeRight) {
		t.Fatal("EnterRemote should succeed from ModeLocal")
	}
	if sm.EnterRemote("peer-c", identity.EdgeLeft) {
		t.Fatal("EnterRemote should fail while already controlling remote")
	}
	if !sm.OnPeerDisconnected("peer-b") {
		t.Fatal("expected wasControlling=true on peer-b disconnect")
	}
	if sm.Snapshot().Mode != ModeLocal {
		t.Fatal("expected return to ModeLocal after disconnect")
	}

	sm.AcceptRemoteControl("peer-b", identity.EdgeLeft)
	if sm.Snapshot().Mode != ModeControlledByRemote {
		t.Fatal("expected ModeControlledByRemote")
	}
	prevMode, prevPeer, _ := sm.ReleaseToLocal()
	if prevMode != ModeControlledByRemote || prevPeer != "peer-b" {
		t.Fatalf("unexpected reclaim state: mode=%s peer=%s", prevMode, prevPeer)
	}
}
