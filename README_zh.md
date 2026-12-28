<div align="center">

<img src="packaging/assets/icon.png" width="116" height="116" alt="GlideLink Logo" />

# GlideLink

**零依赖、全对等、同 Wi-Fi 开箱即用的跨屏鼠键共享、60fps 双屏极光穿屏传文件与通用剪贴板工具**

[English](README.md) · **简体中文**

[![Latest Release](https://img.shields.io/github/v/release/NeoXue-ai/GlideLink?style=flat-square&color=0ea5e9)](https://github.com/NeoXue-ai/GlideLink/releases/latest)
[![License: MIT](https://img.shields.io/badge/License-MIT-10b981?style=flat-square)](LICENSE)
[![Go Dependencies: 0](https://img.shields.io/badge/Go%20Dependencies-0-8b5cf6?style=flat-square)](go.mod)
[![Platforms](https://img.shields.io/badge/Platforms-macOS%20%7C%20Windows-3b82f6?style=flat-square)](https://github.com/NeoXue-ai/GlideLink/releases/latest)

[立即下载](https://github.com/NeoXue-ai/GlideLink/releases/latest) · [核心特性](#核心特性) · [3 步上手](#3-步快速上手) · [技术架构](#技术架构) · [源码构建](#从源码一键构建) · [常见问题](#常见问题)

</div>

---

## 为什么做 GlideLink？

在 **macOS ↔ Windows**、**macOS ↔ macOS** 或 **Windows ↔ Windows** 之间丝滑地共享鼠标键盘、传文件和同步剪贴板，不应该折腾一堆组合软件、装各种运行库、写守护脚本，或者忍受死板的主从端划分。

GlideLink 是一个完全自包含的轻量原生应用，仅基于 **Go 标准库** 与原生系统接口构建（macOS 采用 **Cocoa / CoreGraphics / WebKit**，Windows 采用 **零 CGo 纯 Go Win32 DLL**）：

| 维度 | GlideLink |
| :--- | :--- |
| **安装门槛** | 每个系统仅 1 个文件（macOS `.dmg` / Windows 单文件 `.exe`），无需 Homebrew、VC++ 运行库、Python 或 Node |
| **互联拓扑** | 真·全对等 P2P——谁摸鼠标谁主导，支持 Mac↔Win、Mac↔Mac、Win↔Win 任意组合 |
| **延迟表现** | **AES-256-GCM 加密 UDP** 250Hz 极速鼠标通道 + QoS 语音级优先（`DSCP EF` / macOS `SO_NET_SERVICE_TYPE_VO`）+ 多网卡自动择优 |
| **拖放传文件** | 原生系统拖拽通道（告别 macOS `-21` 沙盒报错）+ **双屏同步 60fps 极光传送门特效**，文件与文件夹无大小限制直传 |
| **传输安全** | 首次 6 位码绑定双方 ECDSA P-256 证书指纹，全链路 **mTLS 1.3** 与 **AES-256-GCM** 端到端加密 |
| **资源占用** | 产物约 5–8 MB，Windows 内存约 20 MB，**空闲 0% CPU 唤醒** |

---

## 快速下载

前往 [GitHub Releases](https://github.com/NeoXue-ai/GlideLink/releases/latest) 下载对应系统的独立安装包：

| 平台 | 文件 | 使用方式 |
| :--- | :--- | :--- |
| **macOS** (Apple Silicon) | `GlideLink-macOS-arm64.dmg` | 打开 DMG，拖入「应用程序」双击运行 |
| **Windows** (x64) | `GlideLink-Windows-x64.exe` | 零依赖单文件，直接双击运行（无需安装） |
| **Windows** (ARM64) | `GlideLink-Windows-arm64.exe` | 零依赖单文件，直接双击运行（无需安装） |
| **校验文件** | `SHA256SUMS.txt` | 可通过 `shasum -a 256 -c SHA256SUMS.txt` 核验完整性 |

---

## 核心特性

### 1. 极致丝滑的对称跨屏鼠键共享
* **全对等「谁摸鼠标谁主导」**：不区分死板的服务端/客户端，鼠标滑过任意已绑定的屏幕边缘（左/右/上/下）即可无缝接管对面电脑；触碰被控电脑自己的鼠标或触控板即可瞬间收回本地控制权。
* **AES-256-GCM 加密 UDP 极速鼠标通道（`41893/UDP`）**：直接从 mTLS 1.3 握手通过 RFC 8446 `ExportKeyingMaterial` 导出会话密钥与双向防碰撞 Nonce；采用 48 字节极简累积位移包（`epoch + moveSeq + cumX/cumY`），Wi-Fi 偶发丢包时绝不触发 TCP 重传卡顿，下一包自动无损补齐零漂移；受限网络下自动无感降级 TCP。
* **250Hz（4ms）自适应节拍 + 点击前幂等对齐**：空闲时 0% CPU 唤醒，首像素 0ms 瞬发，持续滑动在 UDP 下以 250Hz 丝滑输出；鼠标点击与滚轮前自动发送幂等 TCP 位移同步帧，保证点击落点 100% 精准且绝不重复计数。
* **QoS 语音级优先 + 多网卡自动择优**：交互控制与 UDP 套接字自动标记 `DSCP EF (0xB8)` 与 macOS `SO_NET_SERVICE_TYPE_VO`，优先于下载/视频转发；自动发现全部物理网卡（跳过 VPN/VM 虚拟网卡），插上网线或雷电直连线时自动切换至最低延迟链路。
* **本机光标彻底隐藏 & 三层自愈防解锁**：
  * **macOS**：启用 `SetsCursorInBackground` + 立即解耦冻结（绝不跳到屏幕正中），远程态自动拦截多指触控板手势并通过三层自愈锁防止三指平移翻页意外解锁本机光标。
  * **Windows**：通过隐形顶层无光标捕获窗口（`WS_EX_LAYERED` + `WM_SETCURSOR`）彻底隐藏本机光标，同时完整保留外接鼠标与笔记本 Precision Touchpad 原生手感。
* **跨系统细节打磨**：不同分辨率/HiDPI 屏幕自动比例换算、支持跨系统智能映射 `Cmd ↔ Ctrl`，随时支持紧急脱离热键 `Ctrl + Alt/Option + Shift + Esc`。

### 2. 双屏同步 60fps 极光传送门穿屏传文件
* **一拖即亮，双屏实时镜像联动**：在任意一台电脑拖起文件时，两台设备的相邻边缘**同时亮起纯羽化 60fps 极光光幕、流动能量波与星尘粒子**，并实时同步追踪光标高度；松手瞬间双屏同时绽放能量冲击波，随后光标自动滑入对端屏幕。
* **独立并行大文件通道（`41892/TCP`）**：文件与嵌套文件夹走独立 mTLS 1.3 256KB 分块流式通道，满速跑满局域网带宽也绝不卡顿鼠标和键盘。
* **原生拖拽接口 + 可拖出悬浮文件卡**：
  * macOS 使用合法 `NSDraggingDestination`，Windows 使用 `WM_DROPFILES`，彻底告别旧工具在 macOS 上的 `-21` 沙盒报错。
  * 接收端原子落盘（默认桌面，重名自动追加 `(2)` 防覆盖）、自动写入系统剪贴板（直接 `Cmd+V / Ctrl+V`），并在光标旁弹出暗玻璃悬浮文件卡——**可直接从卡片把刚收到的文件拖进微信、浏览器或任意文件夹**。
  * 控制面板中的设备卡片也支持直接拖入文件发送。

### 3. 通用剪贴板无缝同步（防回环）
* 自动同步**文本、高清截图（macOS Retina PNG ↔ Windows 24-bit DIB）、文件与文件夹**。
* 内置解码后 RGBA 像素级规范哈希与输入法缓存路径过滤，彻底杜绝回环闪烁与误触发。

### 4. 暗夜极光控制面板与零折腾日常体验
* **同 Wi-Fi 自动发现 + 一次 6 位码永久免密**：首次连接只需核对一次 6 位配对码绑定证书指纹，之后换 IP、休眠、重启全部自动秒连。
* **单实例秒唤起**：后台静默驻留 macOS 菜单栏 / Windows 系统托盘，再次双击应用图标或点击托盘图标即可置顶弹出控制面板。
* **实时延迟可视化 + 内置开机自启**：设备卡片实时显示 `UDP 极速 · X.Xms`、支持 3×3 可视化桌面拓扑布局、实时诊断日志，以及内置开机自动静默启动开关（无需任何外部脚本）。

---

## 3 步快速上手

1. **在两台电脑同时打开 GlideLink**（连在同一个 Wi-Fi / 局域网）：
   * **macOS**：按面板提示点击「去开启」，在 `系统设置 → 隐私与安全性 → 辅助功能` 中勾选 `GlideLink`。
   * **Windows**：若发现不到设备，在面板「偏好与诊断」中点击一次**「一键放行」**防火墙即可。
2. **输入 6 位码完成配对**：点击发现到的对方设备「配对连接」，输入对面屏幕上显示的 6 位数字（仅需一次）。
3. **设定屏幕位置并开启自启**：在「屏幕空间布局」点选左 / 右 / 上 / 下绑定对方屏幕（自动双向镜像同步），勾上「开机自动静默启动」，之后直接滑屏、拖文件、复制粘贴即可。

### 进一步压低延迟的小技巧
* **切到 5 GHz / 6 GHz Wi-Fi**：把两台电脑从 2.4 GHz 切到 5 GHz 后，局域网延迟通常可从 ~10ms 降至 **2–3ms**，传文件提速 5 倍以上。
* **网线 / 雷电（USB4）直连**：两机接网线进同一千兆路由器或用一根雷电线直连时，GlideLink 会自动测速并无缝切到最低延迟链路（**0.2–0.5ms**，体感媲美物理有线鼠标，雷电直连传文件可达 **1–2+ GB/s**）。

---

## 技术架构

```mermaid
flowchart LR
  subgraph PeerA["设备 A (macOS / Windows)"]
    OA["原生系统驱动\n(EventTap / Win32 钩子 + 60fps 极光特效)"]
    EA["对等核心引擎\n(250Hz 节拍 · 状态机 · 剪贴板守卫)"]
    OA <--> EA
  end

  subgraph PeerB["设备 B (macOS / Windows)"]
    EB["对等核心引擎\n(幂等位移对齐 · 流式传输 · 剪贴板)"]
    OB["原生系统驱动\n(输入注入 + 可拖出悬浮文件卡)"]
    EB <--> OB
  end

  EA <== "41893/UDP · AES-256-GCM\n累积位移鼠标快通道 (DSCP EF)" ==> EB
  EA <== "41891/TCP · mTLS 1.3 (TCP_NODELAY)\n点击 · 按键 · 双屏特效 · 控制信令" ==> EB
  EA <== "41892/TCP · mTLS 1.3\n256KB 分块文件/文件夹直传通道" ==> EB
  EA -. "41890/UDP · 同局域网多网卡自动发现" .- EB
```

### 通信端口一览

| 端口 | 协议 | 加密与特性 | 用途 |
| :---: | :---: | :--- | :--- |
| `41890` | UDP | 带证书指纹广播信标 | 同局域网多网卡自动发现 |
| `41891` | TCP | mTLS 1.3（`TCP_NODELAY`、`DSCP EF`） | 配对握手、点击、按键、滚轮、点击前光标对齐、双屏特效同步、文本剪贴板 |
| `41892` | TCP | mTLS 1.3 | 独立并行 256KB 分块文件、文件夹与高清截图传输 |
| `41893` | UDP | AES-256-GCM（`DSCP EF`、`SO_NET_SERVICE_TYPE_VO`） | 250Hz 累积位移鼠标快通道与实时 RTT 测速（受限时自动回退 TCP） |

### 源码目录结构

```text
GlideLink/
├── cmd/glidelink/          # 统一入口、单实例唤起、原生 OS 装配与 Windows PE 图标资源 (.syso)
├── internal/
│   ├── app/                # 对等核心编排器、250Hz UDP 节拍、双屏特效同步与端到端集成测试
│   ├── autostart/          # 内置 macOS LaunchAgent 与 Windows 注册表开机自启
│   ├── clipboard/          # 规范 RGBA 像素哈希与剪贴板防回环守卫
│   ├── discovery/          # 纯 Go 多网卡局域网广播发现与并行 RTT 链路择优
│   ├── identity/           # 持久 UUID、ECDSA P-256 TLS 1.3 证书、信任库与配置
│   ├── platform/
│   │   ├── darwin/         # macOS 原生 Cocoa / CoreGraphics / WKWebView / 60fps 极光特效驱动
│   │   ├── windows/        # Windows 纯 Go Win32 DLL 驱动、OLE 拖出与 32 位逐像素极光渲染器
│   │   └── mock/           # 自动化测试内存模拟驱动
│   ├── protocol/           # 紧凑二进制帧、USB HID 键位与跨系统 Cmd↔Ctrl 智能映射
│   ├── topology/           # 对等屏幕边界切换与物理接管状态机
│   ├── transfer/           # 256KB 分块多文件/嵌套文件夹直传引擎（防路径穿越 + 原子落盘）
│   ├── transport/          # 双通道 mTLS 1.3、RFC 8446 加密 UDP 快通道与 OS QoS 优先级标记
│   └── ui/                 # 内嵌暗夜极光控制面板、令牌鉴权与 SSE 实时推送
└── packaging/
    ├── assets/             # macOS / Windows / 面板 / 文档官方高分图标源文件
    ├── gen-win-rsrc.go     # 零依赖纯 Go Windows COFF 多分辨率图标 (.syso) 生成器
    ├── macos/Info.plist    # macOS 应用元数据配置
    └── build-all.sh        # 一键全量测试、静态检查、图标生成与全平台打包脚本
```

---

## 从源码一键构建

在 macOS 上安装 **Go 1.24+**（推荐 1.26）即可一条命令编出全平台产物（**零第三方 Go 模块依赖**）：

```bash
git clone https://github.com/NeoXue-ai/GlideLink.git
cd GlideLink
chmod +x packaging/build-all.sh
./packaging/build-all.sh
```

脚本会自动执行 `go test -race ./...`、`GOOS=windows go vet ./...`、生成多分辨率 `.icns` 与 `.syso` 图标，产物输出在 `dist/`：
* `dist/GlideLink.app` / `dist/GlideLink-macOS-arm64.dmg`
* `dist/GlideLink-Windows-x64.exe` / `dist/GlideLink-Windows-arm64.exe`
* `dist/SHA256SUMS.txt`

---

## 常见问题

<details>
<summary><b>macOS 首次下载打开提示“已损坏”或“无法验证开发者”怎么办？</b></summary>

开源发行版使用本地 Ad-Hoc 签名，未经付费 Apple 开发者账号公证。在终端执行一次以下命令移除下载隔离属性即可正常打开：

```bash
xattr -cr /Applications/GlideLink.app
```
</details>

<details>
<summary><b>macOS 覆盖升级新版本后，鼠标从 Mac 滑不到 Windows 了？</b></summary>

Ad-Hoc 签名应用每次更新都会变化签名哈希，macOS 隐私系统可能仍缓存旧条目。前往 `系统设置 → 隐私与安全性 → 辅助功能`，选中旧的 `GlideLink` 点 **`-`** 删除，再点 **`+`** 重新添加 `/Applications/GlideLink.app` 即可立即生效（仅开关切换不会刷新哈希）。
</details>

<details>
<summary><b>如何随时强制脱离远程控制？</b></summary>

按下紧急热键 **`Ctrl + Alt + Shift + Esc`**（Windows）或 **`Ctrl + Option + Shift + Esc`**（macOS），或直接晃动被控电脑自身的鼠标/触控板即可立即收回控制权。
</details>

---

## License

[MIT](LICENSE)
