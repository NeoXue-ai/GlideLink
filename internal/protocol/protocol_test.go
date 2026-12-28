package protocol

import (
	"bytes"
	"testing"
)

func TestFrameAndBinaryInputRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, MsgMouseMoveRel, EncodeMouseRel(-12, 34)); err != nil {
		t.Fatalf("WriteFrame mouse rel: %v", err)
	}
	if err := WriteFrame(&buf, MsgKeyEvent, EncodeKeyEvent(HIDC, true, ModMeta)); err != nil {
		t.Fatalf("WriteFrame key: %v", err)
	}
	if err := WriteJSON(&buf, MsgHello, HelloPayload{ProtoVer: ProtoVersion, DeviceID: "dev-1", Name: "Mac", OS: "darwin"}); err != nil {
		t.Fatalf("WriteJSON hello: %v", err)
	}

	f1, err := ReadFrame(&buf)
	if err != nil {
		t.Fatalf("ReadFrame 1: %v", err)
	}
	dx, dy, err := DecodeMouseRel(f1.Payload)
	if err != nil || dx != -12 || dy != 34 {
		t.Fatalf("mouse rel mismatch: (%d,%d) err=%v", dx, dy, err)
	}

	f2, err := ReadFrame(&buf)
	if err != nil {
		t.Fatalf("ReadFrame 2: %v", err)
	}
	hid, down, mods, err := DecodeKeyEvent(f2.Payload)
	if err != nil || hid != HIDC || !down || mods != ModMeta {
		t.Fatalf("key mismatch: hid=%x down=%v mods=%x err=%v", hid, down, mods, err)
	}

	f3, err := ReadFrame(&buf)
	if err != nil {
		t.Fatalf("ReadFrame 3: %v", err)
	}
	var hp HelloPayload
	if err := DecodeJSON(f3.Payload, &hp); err != nil || hp.DeviceID != "dev-1" {
		t.Fatalf("hello decode failed: %+v err=%v", hp, err)
	}
}

func TestKeymapRoundTripAndCrossOS(t *testing.T) {
	// Mac C -> HID -> Windows VK_C
	hid := MacKeyCodeToHID(0x08)
	if hid != HIDC {
		t.Fatalf("expected HIDC, got %x", hid)
	}
	vk, ok := HIDToWinVK(hid)
	if !ok || vk != 0x43 {
		t.Fatalf("expected VK_C (0x43), got %x ok=%v", vk, ok)
	}

	// Cross-OS Cmd <-> Ctrl swap
	if got := MapCrossOSKey(HIDLMeta, "darwin", "windows", true); got != HIDLCtrl {
		t.Fatalf("expected HIDLCtrl on darwin->windows, got %x", got)
	}
	if got := MapCrossOSMods(ModMeta|ModShift, "darwin", "windows", true); got != (ModCtrl | ModShift) {
		t.Fatalf("expected ModCtrl|ModShift, got %x", got)
	}
	// Same-OS stays 1:1
	if got := MapCrossOSKey(HIDLMeta, "darwin", "darwin", true); got != HIDLMeta {
		t.Fatalf("expected 1:1 on darwin->darwin, got %x", got)
	}
}
