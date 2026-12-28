package clipboard

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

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

func TestImageHashInvariantAcrossPNGCompressionLevels(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 59, G: 130, B: 246, A: 255})
		}
	}
	var bFast, bBest bytes.Buffer
	_ = (&png.Encoder{CompressionLevel: png.NoCompression}).Encode(&bFast, img)
	_ = (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&bBest, img)
	if bytes.Equal(bFast.Bytes(), bBest.Bytes()) {
		t.Fatal("expected different raw PNG encodings")
	}
	h1 := (Content{Kind: KindImage, PNG: bFast.Bytes()}).Hash()
	h2 := (Content{Kind: KindImage, PNG: bBest.Bytes()}).Hash()
	if h1 != h2 {
		t.Fatalf("expected identical canonical pixel hash across PNG encoders, got %s != %s", h1, h2)
	}
}

