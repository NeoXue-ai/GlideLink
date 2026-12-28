package clipboard

import "testing"

func TestGuardSuppressesEchoAndAllowsNewCopies(t *testing.T) {
	g := NewGuard()
	c1 := Content{Kind: KindText, Text: "hello"}
	h1 := c1.Hash()

	if !g.ShouldBroadcastLocal(h1) {
		t.Fatal("first local copy should broadcast")
	}
	if g.ShouldBroadcastLocal(h1) {
		t.Fatal("duplicate local copy should be suppressed")
	}

	c2 := Content{Kind: KindFiles, Files: []string{"/tmp/a.txt", "/tmp/b.txt"}}
	h2 := c2.Hash()
	g.MarkRemoteInjected(h2)
	if g.ShouldBroadcastLocal(h2) {
		t.Fatal("remote injected content must not echo back")
	}

	c3 := Content{Kind: KindText, Text: "world"}
	if !g.ShouldBroadcastLocal(c3.Hash()) {
		t.Fatal("subsequent fresh local copy should broadcast")
	}
}
