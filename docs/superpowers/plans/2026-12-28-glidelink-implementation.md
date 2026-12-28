# GlideLink Implementation Plan

> **For agentic workers:** Build each module cleanly with unit & integration tests, verifying compilation for both `darwin/arm64` and `windows/amd64` at every stage.

**Goal:** Build GlideLink — a standalone, zero-dependency, symmetric peer-to-peer macOS & Windows app for seamless mouse sharing, keyboard sharing, cross-screen edge drag-and-drop file transfer, and universal clipboard sync.

**Architecture:** Shared pure-Go 1.26 core (mDNS + UDP discovery, dual-channel TLS 1.3 transport, binary input framing, symmetric P2P topology, streaming file/folder transfer, anti-echo clipboard sync, embedded SSE control panel) paired with thin native platform drivers (`darwin` Cocoa/CoreGraphics/WebKit via CGo ObjC; `windows` pure-Go Win32 DLL calls with zero CGo).

**Tech Stack:** Go 1.26 (stdlib only, zero third-party Go modules), Objective-C/Cocoa/CoreGraphics/WebKit (macOS), Win32 user32/shell32/ole32/gdi32/advapi32 (Windows), vanilla HTML/CSS/JS embedded UI.

---

## Task Breakdown

- [ ] **Task 1: Identity, Config & Trust Store (`internal/identity`)**
  - Persistent `DeviceID`, ECDSA P-256 TLS cert/key (`0600`), trusted peer fingerprints, user preferences (`SmartCmdCtrl`, `AutoStart`, `ReceiveDir`, `ClipboardSync`, `EdgeLinks`), atomic JSON save.
  - Unit tests verifying cert generation, fingerprint derivation, trust add/verify, and persistence reload.

- [ ] **Task 2: Binary Wire Protocol & Canonical HID Keymap (`internal/protocol`)**
  - Frame encoder/decoder (`ReadFrame`/`WriteFrame`), compact input binary payloads, JSON control/offer/clipboard payloads, bidirectional macOS/Windows ↔ USB HID Usage keymap + cross-OS `Cmd↔Ctrl` mapper.
  - Unit tests for framing round-trips, max frame bounds, and cross-OS/same-OS key translation.

- [ ] **Task 3: Symmetric LAN Discovery (`internal/discovery`)**
  - Pure-Go UDP LAN broadcast beacon (port `41890`) + mDNS (`224.0.0.251:5353`, `_glidelink._tcp.local`) announcement & browsing with live peer expiry and IP refresh.
  - Unit tests verifying beacon encode/decode, peer upsert/expiry, and self-filtering.

- [ ] **Task 4: Dual-Channel mTLS 1.3 Transport & 6-Digit PIN Pairing (`internal/transport`)**
  - Listener & dialer on control port (`41891`) and bulk data port (`41892`), TLS 1.3 certificate pinning, 6-digit PIN challenge bound to both cert fingerprints, deterministic dial deduplication, ping/pong keepalive & auto-reconnect.
  - Integration tests verifying untrusted rejection, 6-digit PIN pairing flow, trusted reconnect, and concurrent dual-channel transmission.

- [ ] **Task 5: Symmetric Topology State Machine & Streaming Transfer Engine (`internal/topology`, `internal/transfer`, `internal/clipboard`)**
  - `topology`: edge linking, reciprocal `TopologySync`, active host transition, physical-input reclaim, emergency escape.
  - `transfer`: multi-file + nested directory streaming, path-traversal sanitization, collision-safe atomic rename, progress callbacks, cancelation.
  - `clipboard`: text/PNG/file sync with hash-based anti-echo suppression.
  - Unit & integration tests verifying nested folder SHA-256 parity, path traversal rejection, and clipboard loop immunity.

- [ ] **Task 6: Platform Driver Interface, Autostart, Mock Driver & Core Orchestrator (`internal/platform`, `internal/autostart`, `internal/app`)**
  - Clean `PlatformDriver` interface + `internal/platform/mock` + `internal/app.Engine` wiring everything together.
  - Built-in macOS LaunchAgent and Windows `HKCU\...\Run` autostart toggle.
  - Full dual-peer live integration test (`internal/app/engine_test.go`) exercising pairing, mouse/key forwarding, clipboard sync, and drag-drop folder transfer end-to-end.

- [ ] **Task 7: Embedded Sleek Control Panel UI (`internal/ui`)**
  - Token-authenticated `127.0.0.1` HTTP API + SSE live event stream (`embed.FS`), minimalist macOS/Win11 glass aesthetic: visual left/right/top/bottom monitor placement, 1-click pairing + 6-digit PIN sheet, live transfer progress bar, settings toggles, OS permission status & quick-fix actions.

- [ ] **Task 8: macOS Native Driver (`internal/platform/darwin`)**
  - Objective-C/Cocoa + CoreGraphics + WebKit bridge: `NSStatusItem` menu bar icon, `NSPopover`/`NSWindow` `WKWebView` control panel, `CGEventTap` capture/injection with `GLID` magic tag, legal `NSDraggingDestination` glowing edge drop portal, cursor-adjacent `NSPanel` floating file pill with `NSDraggingSource`, `NSPasteboard` file/image/text sync, `AXIsProcessTrusted` live check.

- [ ] **Task 9: Windows Pure-Go Native Driver (`internal/platform/windows`)**
  - Zero-CGo Win32 DLL driver: `WH_MOUSE_LL`/`WH_KEYBOARD_LL` hooks + `SendInput` with `GLID` magic tag, `Shell_NotifyIconW` system tray + Edge App-mode panel launcher, `WM_DROPFILES` glowing edge drop portal, frameless topmost floating file pill with OLE `DoDragDrop` drag-out (`IDataObject`/`IDropSource`), `WM_CLIPBOARDUPDATE` `CF_HDROP`/`CF_DIB`/`CF_UNICODETEXT` sync, 1-click firewall rule helper.

- [ ] **Task 10: Packaging, Dual-Platform Build & End-to-End Verification (`packaging/build-all.sh`, `README.md`)**
  - Build `dist/GlideLink.app`, `dist/GlideLink-macOS.dmg`, and `dist/GlideLink.exe` directly on macOS; verify `go test ./...`, `go vet` for both `darwin` and `windows`, binary verification, and live macOS app launch smoke test.
