package identity

import (
	"testing"
)

func TestLoadOrCreateAndPersistence(t *testing.T) {
	dir := t.TempDir()
	s1, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("LoadOrCreate failed: %v", err)
	}
	if s1.DeviceID() == "" {
		t.Fatal("expected non-empty DeviceID")
	}
	if len(s1.CertFingerprint()) != 64 {
		t.Fatalf("expected 64-hex SHA256 fingerprint, got %q", s1.CertFingerprint())
	}

	peer := TrustedPeer{
		DeviceID:   "peer-123",
		Name:       "WinPC",
		OS:         "windows",
		CertSHA256: "abcdef0123456789",
	}
	if err := s1.AddTrusted(peer); err != nil {
		t.Fatalf("AddTrusted failed: %v", err)
	}
	if err := s1.SetEdgeLink(EdgeRight, "peer-123"); err != nil {
		t.Fatalf("SetEdgeLink failed: %v", err)
	}

	// Reload from disk and verify stability
	s2, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if s2.DeviceID() != s1.DeviceID() {
		t.Fatalf("DeviceID drifted: %s vs %s", s2.DeviceID(), s1.DeviceID())
	}
	if s2.CertFingerprint() != s1.CertFingerprint() {
		t.Fatalf("CertFingerprint drifted")
	}
	if !s2.IsTrusted("peer-123", "ABCDEF0123456789") {
		t.Fatal("expected case-insensitive trust match")
	}
	if s2.IsTrusted("peer-123", "wrong") {
		t.Fatal("unexpected match for wrong cert")
	}
	if got := s2.Settings().EdgeLinks[EdgeRight]; got != "peer-123" {
		t.Fatalf("expected right edge linked to peer-123, got %q", got)
	}

	// Moving same peer to left edge should clear right edge
	if err := s2.SetEdgeLink(EdgeLeft, "peer-123"); err != nil {
		t.Fatalf("SetEdgeLink move failed: %v", err)
	}
	if _, exists := s2.Settings().EdgeLinks[EdgeRight]; exists {
		t.Fatal("expected right edge cleared when peer moved to left")
	}
}

func TestPairingProofOrderIndependence(t *testing.T) {
	p1 := ComputePairingProof("123456", "aaa", "bbb")
	p2 := ComputePairingProof("123456", "BBB", "AAA")
	p3 := ComputePairingProof("654321", "aaa", "bbb")
	if p1 != p2 {
		t.Fatalf("expected symmetric pairing proof, got %s != %s", p1, p2)
	}
	if p1 == p3 {
		t.Fatal("different PIN produced identical proof")
	}
}
