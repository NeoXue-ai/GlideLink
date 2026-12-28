package discovery

import (
	"testing"
)

func TestDiscoveryBeaconParsingAndSelfFilter(t *testing.T) {
	var notified []PeerInfo
	svc := New(Config{
		DeviceID:    "self-id",
		Name:        "MyMac",
		OS:          "darwin",
		ControlPort: 41891,
		DataPort:    41892,
		CertSHA256:  "fp-self",
		OnChange: func(peers []PeerInfo) {
			notified = peers
		},
	})

	// Self beacon must be ignored
	selfPkt, err := svc.encodeBeacon()
	if err != nil {
		t.Fatalf("encodeBeacon: %v", err)
	}
	svc.handlePacket(selfPkt, "192.168.1.10")
	if len(svc.Peers()) != 0 {
		t.Fatalf("expected self beacon ignored, got %d peers", len(svc.Peers()))
	}

	// Remote peer beacon must be recorded
	remoteSvc := New(Config{
		DeviceID:    "win-id",
		Name:        "Workstation-Win",
		OS:          "windows",
		ControlPort: 41891,
		DataPort:    41892,
		CertSHA256:  "fp-win",
	})
	remotePkt, _ := remoteSvc.encodeBeacon()
	svc.handlePacket(remotePkt, "192.168.1.25")
	peers := svc.Peers()
	if len(peers) != 1 || peers[0].DeviceID != "win-id" || peers[0].IP != "192.168.1.25" {
		t.Fatalf("unexpected peers: %+v", peers)
	}
	if len(notified) != 1 {
		t.Fatalf("expected OnChange callback, got %d", len(notified))
	}
}
