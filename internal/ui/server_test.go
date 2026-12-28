package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/NeoXue-ai/GlideLink/internal/app"
	"github.com/NeoXue-ai/GlideLink/internal/platform/mock"
)

func TestUIServerAuthAndStateEndpoint(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	eng, err := app.New(app.Config{DataDir: t.TempDir(), DisableMDNS: true, Driver: mock.New(1920, 1080)})
	if err != nil {
		t.Fatal(err)
	}
	sv, err := NewServer(eng)
	if err != nil {
		t.Fatal(err)
	}
	u, err := sv.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx, u); err != nil {
		t.Fatal(err)
	}
	defer eng.Stop()

	base := strings.Split(u, "?")[0]

	// Unauthenticated API request must be rejected with 401
	resp, err := http.Get(base + "api/state")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	// Authenticated API request must return live snapshot JSON
	resp2, err := http.Get(base + "api/state?token=" + sv.Token())
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with token, got %d", resp2.StatusCode)
	}
	var snap app.StateSnapshot
	if err := json.NewDecoder(resp2.Body).Decode(&snap); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	if snap.SelfID != eng.Store().DeviceID() {
		t.Fatalf("SelfID mismatch: %s", snap.SelfID)
	}
}
