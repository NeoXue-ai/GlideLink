<div align="center">

<img src="packaging/assets/icon.png" width="116" height="116" alt="GlideLink Logo" />

# GlideLink

**Zero-dependency, symmetric peer-to-peer mouse & keyboard sharing, 60fps dual-screen aurora edge file transfer, and universal clipboard on the same Wi-Fi.**

**English** · [简体中文](README_zh.md)

[![Latest Release](https://img.shields.io/github/v/release/NeoXue-ai/GlideLink?style=flat-square&color=0ea5e9)](https://github.com/NeoXue-ai/GlideLink/releases/latest)
[![License: MIT](https://img.shields.io/badge/License-MIT-10b981?style=flat-square)](LICENSE)
[![Go Dependencies: 0](https://img.shields.io/badge/Go%20Dependencies-0-8b5cf6?style=flat-square)](go.mod)
[![Platforms](https://img.shields.io/badge/Platforms-macOS%20%7C%20Windows-3b82f6?style=flat-square)](https://github.com/NeoXue-ai/GlideLink/releases/latest)

[Download Latest](https://github.com/NeoXue-ai/GlideLink/releases/latest) · [Features](#key-features) · [Quick Start](#quick-start) · [Architecture](#architecture) · [Build from Source](#build-from-source) · [FAQ](#faq)

</div>

---

## Why GlideLink?

Sharing a mouse, keyboard, clipboard, and files between **macOS ↔ Windows**, **macOS ↔ macOS**, or **Windows ↔ Windows** shouldn't require juggling multiple apps, installing runtimes, editing config files, or fighting rigid server/client roles.

GlideLink is a single self-contained native application built purely on the **Go standard library** plus native OS APIs (**Cocoa / CoreGraphics / WebKit** on macOS, **pure-Go Win32 DLLs** with zero CGo on Windows):

| Dimension | GlideLink |
| :--- | :--- |
| **Installation** | 1 file per OS (`.dmg` on macOS, single standalone `.exe` on Windows) — zero Homebrew, VC++ Redist, Python, or Node |
| **Topology** | True symmetric P2P — touch either computer's mouse to take control immediately; supports Mac↔Win, Mac↔Mac, Win↔Win |
| **Latency** | Encrypted **AES-256-GCM UDP** mouse fast-path (250Hz / 4ms) + QoS (`DSCP EF` / macOS `SO_NET_SERVICE_TYPE_VO`) + automatic wired/Thunderbolt upgrade |
| **Drag & Drop** | Native OS drop portals (zero macOS `-21` sandbox errors) with **synchronized 60fps dual-screen aurora FX**, unlimited file & folder streaming |
| **Security** | One-time 6-digit PIN bound to both devices' ECDSA P-256 cert fingerprints; all traffic encrypted with **mTLS 1.3** & **AES-256-GCM** |
| **Footprint** | ~5–8 MB binary, ~20 MB RAM on Windows, **0% idle CPU** |

---

## Download

Grab the prebuilt binaries from [GitHub Releases](https://github.com/NeoXue-ai/GlideLink/releases/latest):

| Platform | Binary | Install |
| :--- | :--- | :--- |
| **macOS** (Apple Silicon) | `GlideLink-macOS-arm64.dmg` | Open DMG, drag `GlideLink.app` into `Applications`, and launch |
| **Windows** (x64) | `GlideLink-Windows-x64.exe` | Double-click directly — zero dependencies, no installer required |
| **Windows** (ARM64) | `GlideLink-Windows-arm64.exe` | Double-click directly — zero dependencies, no installer required |
| **Checksums** | `SHA256SUMS.txt` | Verify integrity with `shasum -a 256 -c SHA256SUMS.txt` |

---

## Key Features

### 1. Ultra-Low-Latency Symmetric Mouse & Keyboard Sharing
* **True Peer-to-Peer ("Touch-to-Drive")**: No fixed server/client split. Glide across any bound screen edge (left / right / top / bottom) from either machine; touching the controlled machine's own mouse or trackpad instantly reclaims local control.
* **Encrypted UDP Fast-Path (`41893/UDP`)**: Derives an **AES-256-GCM** session key directly from the mTLS 1.3 handshake via RFC 8446 `ExportKeyingMaterial` with deterministic directional nonces. Streams compact 48-byte cumulative displacement packets (`epoch + moveSeq + cumX/cumY`) so Wi-Fi packet loss never triggers TCP head-of-line stalls or cursor drift. Automatically falls back to TCP if UDP is blocked.
* **Idempotent Pre-Click Sync & 250Hz Pacer**: Idle CPU stays at 0%; the very first pixel of motion fires in 0ms; sustained motion paces at **250Hz (4ms)** over UDP (125Hz on TCP fallback); clicks and scroll wheels flush an idempotent TCP cursor sync beforehand with zero double-counting.
* **QoS Priority & Multi-NIC Auto-Upgrade**: Tags interactive sockets with `DSCP EF (0xB8)` and macOS `SO_NET_SERVICE_TYPE_VO` for Wi-Fi WMM priority. Automatically discovers all active physical NICs (skipping VPN/VM adapters) and upgrades seamlessly to Ethernet or Thunderbolt Bridge when plugged in.
* **Clean Local Cursor Hiding & Self-Healing Lock**:
  * **macOS**: Uses `SetsCursorInBackground` + synchronous `CGAssociateMouseAndMouseCursorPosition(false)` without center-screen warps, plus a 3-layer self-healing lock that swallows multi-finger trackpad gestures during remote control so 3-finger swipes never unlock the local cursor.
  * **Windows**: Uses an invisible topmost NULL-cursor capture window (`WS_EX_LAYERED` + `WM_SETCURSOR`) that hides the Windows cursor cleanly while preserving native USB mouse and Precision Touchpad ergonomics.
* **Cross-OS Polish**: Automatic HiDPI coordinate scaling across mismatched displays, optional smart `Cmd ↔ Ctrl` shortcut mapping, and an always-available emergency escape hotkey (`Ctrl + Alt/Option + Shift + Esc`).

### 2. Synchronized 60fps Dual-Screen Aurora Edge File Transfer
* **Dual-Screen Synchronized Portals**: Dragging a file immediately illuminates **pure feathered 60fps aurora light portals** simultaneously on both screens' adjoining edges, mirroring cursor height in real time; releasing fires a synchronized dual-screen shockwave burst and glides your cursor right onto the receiving machine.
* **Isolated Bulk Streaming (`41892/TCP`)**: Files and nested folders stream in 256KB chunks over a dedicated mTLS 1.3 connection — saturating LAN bandwidth without ever stuttering mouse or keyboard input.
* **Native OS Drop & Floating File Pill**:
  * Uses legal Cocoa `NSDraggingDestination` on macOS and `WM_DROPFILES` on Windows (completely avoiding macOS `-21` sandbox extension failures).
  * Atomically saves incoming files to your Desktop (or custom receive folder) with collision-safe `(2)` suffixes, loads them into the system clipboard for immediate `Cmd+V / Ctrl+V`, and pops a dark-glass floating pill beside the cursor so you can **drag received files straight into WeChat, Slack, browsers, or any folder**.
  * Also supports dropping files directly onto peer cards in the control panel.

### 3. Universal Anti-Echo Clipboard
* Automatically syncs **UTF-8 text**, **Retina PNG ↔ Windows 24-bit DIB screenshots**, and **files/folders** across connected machines.
* Canonical decoded RGBA pixel hashing + post-write guard + IME scratch-cache filtering completely eliminate clipboard echo loops.

### 4. Dark-Obsidian Control Panel & Zero-Friction Operations
* **Auto-Discovery & One-Time Pairing**: Finds peers automatically on the same LAN (`41890/UDP`), pairs once via a 6-digit PIN bound to both TLS certificates, and reconnects automatically after sleep, reboot, or DHCP IP changes.
* **Single-Instance Focus**: Runs quietly in the macOS menu bar or Windows system tray; clicking the app icon again immediately surfaces and focuses the control panel.
* **Live Telemetry & Built-In Autostart**: Shows live link mode and RTT (`UDP · 2.4ms`) per peer, interactive 3×3 spatial desk layout, live diagnostic logs, and a one-click start-on-login toggle (macOS LaunchAgent / Windows `HKCU\...\Run`).

---

## Quick Start

1. **Launch on Both Devices**: Open `GlideLink` on two or more macOS / Windows computers connected to the same Wi-Fi or LAN.
   * **macOS**: Click **Grant Permission** in the panel and enable `GlideLink` in `System Settings → Privacy & Security → Accessibility`.
   * **Windows**: If peers aren't discovered automatically, open **Settings & Diagnostics** and click **Allow Firewall** once.
2. **Pair Once (6-Digit PIN)**: Click **Pair** on a discovered device and enter the 6-digit code displayed on the other screen.
3. **Arrange Screens & Glide**: Click Left / Right / Top / Bottom in the spatial desk diagram (automatically mirrors to the other device), optionally enable **Start on Login**, and start gliding across screens.

### Tips for Even Lower Latency
* **Use 5 GHz / 6 GHz Wi-Fi**: Switching both devices from 2.4 GHz to 5 GHz typically drops LAN RTT from ~10ms to **2–3ms** and boosts file transfers 5×.
* **Plug in Ethernet or a Thunderbolt / USB4 Cable**: GlideLink automatically probes multiple physical NICs and seamlessly upgrades to the lowest-latency link (**0.2–0.5ms**, indistinguishable from a physically wired mouse, with up to **1–2+ GB/s** file transfers over Thunderbolt Bridge).

---

## Architecture

```mermaid
flowchart LR
  subgraph PeerA["Peer A (macOS / Windows)"]
    OA["OS Native Driver\n(EventTap / Win32 Hooks + 60fps Aurora FX)"]
    EA["Symmetric Engine\n(250Hz Pacer · Topology · Clipboard Guard)"]
    OA <--> EA
  end

  subgraph PeerB["Peer B (macOS / Windows)"]
    EB["Symmetric Engine\n(Idempotent Sync · Transfer · Clipboard)"]
    OB["OS Native Driver\n(Input Injection + Floating File Pill)"]
    EB <--> OB
  end

  EA <== "41893/UDP · AES-256-GCM\nCumulative Mouse Fast-Path (DSCP EF)" ==> EB
  EA <== "41891/TCP · mTLS 1.3 (TCP_NODELAY)\nClicks · Keys · Edge FX · Control" ==> EB
  EA <== "41892/TCP · mTLS 1.3\n256KB Chunked File/Folder Stream" ==> EB
  EA -. "41890/UDP · LAN Multi-NIC Discovery" .- EB
```

### Network Ports

| Port | Protocol | Encryption | Purpose |
| :---: | :---: | :--- | :--- |
| `41890` | UDP | Signed identity beacon | Multi-NIC same-LAN auto-discovery |
| `41891` | TCP | mTLS 1.3 (`TCP_NODELAY`, `DSCP EF`) | Pairing, clicks, keyboard, wheel, pre-click sync, edge FX, text clipboard |
| `41892` | TCP | mTLS 1.3 | Isolated 256KB chunked file, folder, and screenshot bulk stream |
| `41893` | UDP | AES-256-GCM (`DSCP EF`, `SO_NET_SERVICE_TYPE_VO`) | 250Hz cumulative mouse fast-path & live RTT probe (auto TCP fallback) |

### Project Structure

```text
GlideLink/
├── cmd/glidelink/          # Unified entrypoint, single-instance focus, OS wiring, Windows PE icons (.syso)
├── internal/
│   ├── app/                # Symmetric P2P orchestrator, 250Hz UDP pacer, dual-screen FX sync & E2E tests
│   ├── autostart/          # Native macOS LaunchAgent & Windows Registry start-on-login
│   ├── clipboard/          # Canonical RGBA pixel hashing & anti-echo clipboard guard
│   ├── discovery/          # Pure-Go multi-NIC LAN broadcast discovery & parallel RTT link selector
│   ├── identity/           # Persistent UUID, ECDSA P-256 TLS 1.3 cert, trust store & settings
│   ├── platform/
│   │   ├── darwin/         # Native Cocoa / CoreGraphics / WKWebView / 60fps Aurora FX bridge
│   │   ├── windows/        # Pure-Go Win32 DLL driver, OLE drag-out & 32-bit layered Aurora renderer
│   │   └── mock/           # Deterministic in-memory driver for automated tests
│   ├── protocol/           # Compact binary wire frames, USB HID & smart Cmd↔Ctrl mapping
│   ├── topology/           # Symmetric screen-edge transition & touch-to-drive reclaim state machine
│   ├── transfer/           # 256KB chunked multi-file/folder streaming (path-safe + atomic rename)
│   ├── transport/          # Dual-channel mTLS 1.3, RFC 8446 UDP fast-path & OS QoS socket tagging
│   └── ui/                 # Embedded dark-obsidian control panel, token auth & SSE live updates
└── packaging/
    ├── assets/             # Master icon assets for macOS, Windows, UI & docs
    ├── gen-win-rsrc.go     # Zero-dependency pure-Go Windows COFF .syso multi-res icon generator
    ├── macos/Info.plist    # macOS bundle metadata
    └── build-all.sh        # One-command race tests, vet, icon generation & cross-platform packaging
```

---

## Build from Source

Requires **Go 1.24+** (tested on Go 1.26) on macOS to cross-build all platforms in one command with **zero third-party Go modules**:

```bash
git clone https://github.com/NeoXue-ai/GlideLink.git
cd GlideLink
chmod +x packaging/build-all.sh
./packaging/build-all.sh
```

`build-all.sh` automatically runs `go test -race ./...`, `GOOS=windows go vet ./...`, generates `.icns` and `.syso` icons, and outputs everything to `dist/`:
* `dist/GlideLink.app` & `dist/GlideLink-macOS-arm64.dmg`
* `dist/GlideLink-Windows-x64.exe` & `dist/GlideLink-Windows-arm64.exe`
* `dist/SHA256SUMS.txt`

---

## FAQ

<details>
<summary><b>macOS says "GlideLink is damaged" or blocks opening an ad-hoc signed app</b></summary>

Open-source releases are ad-hoc signed rather than notarized with a paid Apple Developer ID. Remove the download quarantine attribute once in Terminal:

```bash
xattr -cr /Applications/GlideLink.app
```
</details>

<details>
<summary><b>After upgrading GlideLink.app on macOS, cursor cannot cross from Mac to Windows</b></summary>

Because ad-hoc binaries change their code signature hash on update, macOS TCC may keep the old entry cached. Open `System Settings → Privacy & Security → Accessibility`, select the old `GlideLink` entry, click **`-`** to remove it, then click **`+`** to re-add `/Applications/GlideLink.app` (toggling the switch off/on alone does not refresh the hash).
</details>

<details>
<summary><b>How do I force-release cursor control immediately?</b></summary>

Press **`Ctrl + Alt + Shift + Esc`** (Windows) or **`Ctrl + Option + Shift + Esc`** (macOS), or simply move the physical mouse/trackpad on the controlled computer.
</details>

---

## License

[MIT](LICENSE)
