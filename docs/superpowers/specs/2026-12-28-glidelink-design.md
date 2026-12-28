# GlideLink — Design Specification

**Date:** 2026-12-28  
**Repository:** `github.com/NeoXue-ai/GlideLink`  
**Status:** Approved by user

---

## 1. Product Vision & Goals

GlideLink is a standalone, zero-dependency, open-source peer-to-peer desktop utility enabling seamless **mouse sharing**, **keyboard sharing**, **cross-screen drag-and-drop file transfer**, and **universal clipboard sync** between any two computers on the same Wi-Fi/LAN:
- **macOS ↔ Windows**
- **macOS ↔ macOS**
- **Windows ↔ Windows**

### Non-Negotiable User Experience Principles
1. **Zero-friction install for ordinary users**: One `.app`/`.dmg` on macOS, one standalone `.exe` on Windows (~10–15 MB each). Zero external runtimes (no Homebrew, no VC++ Redistributable, no Node/Python/Electron, no external KVM/clipboard apps).
2. **Zero-configuration LAN connection**: Built-in dual-mode LAN discovery (mDNS `_glidelink._tcp` + UDP broadcast fallback on port `41890`) finds nearby devices automatically on the same Wi-Fi. One-time 6-digit PIN pairing persists TLS 1.3 certificate fingerprints permanently.
3. **True symmetric Peer-to-Peer**: No hardcoded server/client roles. Any machine can drive or be driven; touching the physical mouse/trackpad on a controlled device immediately reclaims local control.
4. **Silky mouse + zero-sandbox-error file drag**:
   - Separate TLS 1.3 TCP control/input channel (`TCP_NODELAY`) and bulk file/folder streaming channel ensure 10 GB transfers never stutter cursor motion.
   - Native edge drop portal (`NSDraggingDestination` on macOS, `WM_DROPFILES` on Windows) receives dropped files/folders legally through OS APIs, completely avoiding macOS `-21 sandbox extension` errors.
   - Receiving side lands files atomically on Desktop (configurable, collision-safe), loads them straight into the native system clipboard (`NSPasteboard` / `CF_HDROP`), and pops a mini floating file pill next to the cursor with progress and native drag-out support.
5. **Built-in lifecycle**: Quiet menu bar / system tray presence, compact embedded control panel UI, built-in start-on-login toggle, and guided OS permission prompts.

---

## 2. System Architecture

```text
GlideLink/
├── cmd/glidelink/              # Entrypoint wiring core engine + OS platform driver + UI
├── internal/
│   ├── app/                    # Central orchestrator connecting discovery, transport, topology, clipboard, transfer, UI, platform
│   ├── identity/               # Persistent UUID, ECDSA P-256 TLS cert, trusted peer fingerprint store, settings store
│   ├── discovery/              # Pure-Go mDNS + UDP broadcast (41890) LAN peer discovery
│   ├── protocol/               # Compact binary wire frames + USB HID canonical keycodes + OS keymap tables
│   ├── transport/              # Dual-channel mTLS 1.3 transport (41891 control/input, 41892 bulk file stream) + pairing handshake
│   ├── topology/               # Symmetric P2P edge layout & touch-to-drive ownership state machine
│   ├── clipboard/              # Cross-OS text/PNG/file clipboard sync with SHA-256 anti-echo suppression
│   ├── transfer/               # Chunked streaming file & folder transfer engine (path-traversal safe, atomic rename)
│   ├── autostart/              # Built-in macOS LaunchAgent & Windows HKCU Run management
│   ├── ui/                     # Embedded HTML/CSS/JS control panel (embed.FS + SSE + token-authenticated localhost API)
│   └── platform/
│       ├── driver.go           # Clean OS driver interface
│       ├── mock/               # Deterministic in-memory driver for unit & end-to-end tests
│       ├── darwin/             # macOS Cocoa/CoreGraphics/WebKit native driver (CGo + ObjC)
│       └── windows/            # Windows pure-Go Win32 DLL native driver (ZERO CGo)
└── packaging/
    ├── build-all.sh            # Cross-compiles macOS .app/.dmg + Windows .exe on macOS
    └── macos/Info.plist        # LSUIElement=1 menu bar bundle metadata
```

---

## 3. Protocol & Security Design

### Network Ports (LAN)
- **UDP `41890`**: Lightweight signed/tagged LAN discovery beacon (broadcast + multicast fallback) complementing mDNS (`224.0.0.251:5353`).
- **TCP `41891` (TLS 1.3)**: Control & high-frequency input stream (`TCP_NODELAY`).
- **TCP `41892` (TLS 1.3)**: Bulk file/folder & large-image streaming channel (strictly rejects untrusted peers).
- **TCP `127.0.0.1:<ephemeral>`**: Local control panel HTTP + SSE server protected by per-process 256-bit random auth token (`?token=...` / `X-GlideLink-Token`).

### Pairing & Mutual Trust
1. Each installation generates a persistent random `DeviceID` (UUIDv4) and a self-signed ECDSA P-256 TLS certificate (10-year validity, stored in OS AppData/Application Support with `0600` permissions).
2. Unpaired peers may initiate a `PairRequest` on port `41891`. The responder generates a 6-digit PIN, displays it in its UI, and computes a challenge proof bound to BOTH TLS certificate SHA-256 fingerprints (`HMAC/SHA256(pin || min(fpA, fpB) || max(fpA, fpB))`).
3. Once verified, both peers persist each other's `DeviceID -> CertSHA256` in `config.json`. All future sessions verify peer certs against the trust store automatically with zero prompts.
4. Deterministic dialer tie-breaker: when two paired peers discover each other simultaneously, the peer with `LocalID > PeerID` dials out to prevent duplicate connections.

### Canonical Wire Frame
`[Type: uint8][Length: uint32 big-endian][Payload: Length bytes]`
- Mouse relative move (`0x12`): 4 bytes (`int16 dx, int16 dy`) — zero JSON overhead.
- Mouse button (`0x14`): 2 bytes (`uint8 button, uint8 down`).
- Mouse wheel (`0x15`): 4 bytes (`int16 dx, int16 dy`).
- Key event (`0x16`): 5 bytes (`uint16 hidUsage, uint8 down, uint16 modifiers`).
- Control/topology/clipboard/transfer offers: compact UTF-8 JSON payloads.

---

## 4. Core Behavioral Flows

### A. Symmetric Mouse & Keyboard Control
- Edges: `left`, `right`, `top`, `bottom`. Setting "Peer B is on my Right" automatically sends `TopologySync` so Peer B configures "Peer A is on my Left".
- Transition: When local cursor crosses a linked edge, host switches to `ControllingRemote(peerID)`, sends `EnterScreen(oppositeEdge, normalizedPos)`, locks & hides local cursor, and forwards relative mouse deltas + key events.
- Return: When remote peer reports cursor hitting the return edge (`LeaveScreen`), host restores local cursor at `(edge, normalizedPos)` and releases capture.
- Touch-to-drive reclaim: If a physical (non-injected) input event arrives on a controlled machine, it immediately sends `ReclaimControl` and returns local control cleanly.
- Emergency release: `Ctrl+Alt+Shift+Esc` unconditionally aborts remote capture locally.
- Key mapping: Same-OS (`darwin↔darwin`, `windows↔windows`) passes raw HID usages 1:1; cross-OS (`darwin↔windows`) maps `LeftGUI/RightGUI ↔ LeftCtrl/RightCtrl` when `SmartCmdCtrl` is enabled (default `true`).

### B. Edge Drag-and-Drop File Transfer & Floating Pill
1. While Left Mouse Button is held and cursor approaches a linked edge (within `18px`), the OS driver reveals a sleek translucent glowing Edge Drop Portal along that edge.
2. Dropping files/folders onto the portal captures their real OS paths legally (`NSDraggingDestination` on macOS, `WM_DROPFILES` on Windows), hides the portal, opens a bulk stream on port `41892`, sends `TransferOffer(source="drag")`, and immediately transitions cursor control to the peer screen.
3. On the receiving peer:
   - Each relative path is sanitized (`Clean`, reject absolute paths, drive letters, and `..` traversal).
   - Data streams in 256 KB chunks into `<dest>/.glidelink-<id>.part`, updating live progress (`bytes`, `totalBytes`, `speedBps`) for both UIs and the floating pill.
   - Upon completion, files atomically rename to collision-safe paths in the configured destination (default: Desktop).
   - The landed file list is written straight into the peer's native system clipboard (`NSPasteboard` / `CF_HDROP`) with an anti-echo hash so `Ctrl+V` / `Cmd+V` works immediately.
   - A mini Floating File Pill near the cursor transitions from progress bar to draggable chip (`NSDraggingSource` on macOS / OLE `DoDragDrop` on Windows) with quick `Open Folder` & `Dismiss` actions, auto-hiding after 8 seconds when not hovered.

### C. Universal Clipboard Sync
- Monitors native clipboard changes (macOS `changeCount`, Windows `WM_CLIPBOARDUPDATE`).
- Priority: Files/Folders → PNG Image → Plain Text.
- Computes content hash; if matching the most recently injected remote hash, ignores (zero feedback loop).
- Text (< 1 MB) rides inline on Channel 1; images & files stream over Channel 2 seamlessly.

---

## 5. Verification & Testing Strategy
1. **Unit tests**: `identity` cert/trust persistence, `protocol` binary framing & HID keymap round-trips, `topology` symmetric transitions & reclaim, `transfer` nested folder streaming + collision renaming + path-traversal rejection, `clipboard` echo suppression.
2. **Dual-peer live integration test**: Spin up two full `app.Engine` instances on localhost with mock platform drivers; verify live discovery, TLS 1.3 PIN pairing, mouse/keyboard forwarding, clipboard text/file sync, and nested folder drag-and-drop end-to-end with byte-for-byte SHA-256 verification.
3. **Platform builds & smoke verification**:
   - Build native `GlideLink.app` + `GlideLink-macOS.dmg` on macOS arm64; verify launch, menu bar startup, control panel HTTP/SSE response, and clean shutdown.
   - Cross-compile `GlideLink.exe` (`GOOS=windows GOARCH=amd64 CGO_ENABLED=0`) and verify PE32+ executable output + `go vet` across both `darwin` and `windows` build tags!
