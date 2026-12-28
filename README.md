<div align="center">

<img src="packaging/assets/icon.png" width="112" height="112" alt="GlideLink Logo" />

# GlideLink

**零依赖、全对等、同 Wi-Fi 开箱即用的跨屏鼠键共享与极光穿屏传文件工具**

Zero-dependency, symmetric peer-to-peer mouse & keyboard sharing, synchronized 60fps aurora edge drag-and-drop file transfer, and universal clipboard across **macOS ↔ Windows**, **macOS ↔ macOS**, and **Windows ↔ Windows** on the same Wi-Fi.

[![Release](https://img.shields.io/github/v/release/NeoXue-ai/GlideLink?style=flat-square&color=0ea5e9)](https://github.com/NeoXue-ai/GlideLink/releases/latest)
[![License: MIT](https://img.shields.io/badge/License-MIT-10b981?style=flat-square)](LICENSE)
[![Zero Go Deps](https://img.shields.io/badge/Go%20Dependencies-0-8b5cf6?style=flat-square)](go.mod)
[![Platforms](https://img.shields.io/badge/Platforms-macOS%20%7C%20Windows-3b82f6?style=flat-square)](https://github.com/NeoXue-ai/GlideLink/releases/latest)

[立即下载 Releases](https://github.com/NeoXue-ai/GlideLink/releases/latest) · [3 步上手](#3-步快速上手) · [源码构建](#从源码一键构建) · [架构一览](#源码架构)

</div>

---

## 快速下载

前往 [GitHub Releases](https://github.com/NeoXue-ai/GlideLink/releases/latest) 下载对应系统的独立安装包，**无需安装 Homebrew、VC++ 运行库、Python、Node 或任何外部插件**：

| 平台 | 文件 | 安装方式 |
| :--- | :--- | :--- |
| **macOS** (Apple Silicon) | `GlideLink-macOS-arm64.dmg` | 打开 DMG，拖入「应用程序」双击运行 |
| **Windows** (x64) | `GlideLink-Windows-x64.exe` | 零依赖单文件，直接双击运行 |
| **Windows** (ARM64) | `GlideLink-Windows-arm64.exe` | 零依赖单文件，直接双击运行 |

---

## 核心特性

### 1. 丝滑无感的对称跨屏鼠键共享
* **全对等架构，谁摸鼠标谁主导**：不区分死板的服务端/客户端，支持 **Mac ↔ Windows**、**Mac ↔ Mac**、**Windows ↔ Windows** 任意组合；触碰被控设备自己的鼠标/触控板即可瞬间收回本地控制权。
* **本机光标彻底隐藏，杜绝双光标同动**：
  * macOS 启用后台光标隐藏与立即解耦，并内置三层自愈光标锁（拦截远程态多指触控板手势，防止三指平移翻页意外解锁本机光标）。
  * Windows 采用隐形顶层无光标锚点窗口（`WS_EX_LAYERED` + `WM_SETCURSOR`），既完全隐藏本机光标，又完整保留外接鼠标与笔记本 Precision Touchpad 原生手感。
* **针对 Wi-Fi 深度优化，告别卡顿与回弹**：
  * **加密 UDP 极速鼠标通道（AES-256-GCM）**：复用 mTLS 1.3 握手导出密钥建立独立加密 UDP 通道（端口 `41893`），以累积位移序号传输，彻底消除 Wi-Fi 偶发丢包时的 TCP 队头阻塞与漂移；点击前自动幂等同步光标位置，防火墙受限时无缝降级 TCP。
  * **250Hz（4ms）低延迟节拍 + QoS 语音级优先标记**：空闲 0% CPU 唤醒，首像素 0ms 瞬发，套接字标记 `DSCP EF` 与 macOS `SO_NET_SERVICE_TYPE_VO`，并配合接收端内存虚拟光标消除橡皮筋回弹。
  * **多网卡自动择优**：同时存在 Wi-Fi 与网线 / 雷电直连时自动并行测速并切换至最低延迟链路，控制面板实时显示 `UDP 极速 · X.Xms`。
  * 自动按两台屏幕分辨率做 HiDPI 比例换算，并支持跨系统智能映射 `Cmd ↔ Ctrl`。
  * 紧急脱离控制热键：`Ctrl + Alt/Option + Shift + Esc`。

### 2. 双屏同步 60fps 极光传送门穿屏传文件
* **一拖即亮，双屏实时联动**：在一台设备拖起文件时，两台设备的相邻屏幕边缘**同时点亮 60fps 纯极光光幕与星尘粒子流**，实时镜像追踪光标高度；松手瞬间双屏同时绽放能量冲击波，随后光标无缝滑入对端屏幕。
* **双通道隔离，传大文件绝不卡鼠标**：控制与鼠键走低延迟 `TCP_NODELAY` TLS 1.3 通道（端口 `41891`），文件与文件夹走独立 256KB 分块流式 TLS 1.3 通道（端口 `41892`），无大小限制，完整保留嵌套文件夹目录树。
* **原生系统拖拽接口 + 悬浮文件胶囊**：
  * 彻底绕开旧方案在 macOS 上的 `-21` 沙盒拖拽报错。
  * 接收端自动原子落盘（默认桌面，重名自动追加 `(2)` 防覆盖）、自动写入系统剪贴板（直接 `Cmd+V / Ctrl+V`），并在光标旁弹出暗玻璃悬浮文件卡——**可直接从卡片把刚收到的文件拖进微信、浏览器或任意文件夹**。
  * 也支持直接把文件拖到控制面板里的设备卡片上发送。

### 3. 通用剪贴板无缝同步
* 复制**文本、高清截图（Retina PNG ↔ Windows 24-bit DIB）、文件与文件夹**自动同步到对面电脑。
* 内置像素级规范哈希防回环守卫与输入法剪贴板缓存过滤，彻底杜绝反复回传与剪贴板闪烁。

### 4. 同 Wi-Fi 零配置发现、端到端加密与一键自启
* **同 Wi-Fi 自动发现 + 一次 6 位码永久免密**：首次连接只需核对一次 6 位数字配对码，绑定双端 ECDSA P-256 证书指纹（mTLS 1.3 加密）；后续换 IP、休眠、重启全部自动秒连。
* **暗夜极光原生控制面板 + 单实例秒唤起**：后台驻留菜单栏 / 系统托盘，再次双击应用图标或点击托盘即可唤起控制面板；内置**开机自动静默启动**开关，无需任何外部脚本。

---

## 3 步快速上手

1. **同时打开 GlideLink**：在连在同一个 Wi-Fi 下的两台电脑上运行 GlideLink。
   * **macOS**：首次打开按面板提示点击「去开启」，在 `系统设置 → 隐私与安全性 → 辅助功能` 中勾选 `GlideLink`（如升级覆盖安装后系统未自动刷新权限，删除列表旧项后重新添加即可）。
   * **Windows**：如果看不到对面设备，点击面板「偏好与诊断」里的**「一键放行」**防火墙按钮即可。
2. **输入 6 位码完成配对**：在任意一台电脑点击发现到的对方设备「配对连接」，输入对面屏幕上显示的 6 位数字（仅需一次）。
3. **设定屏幕相对位置**：在「屏幕空间布局」点选左 / 右 / 上 / 下绑定对方屏幕（自动双向同步，一端设右侧，对面自动设左侧），勾选「开机自动静默启动」即可长期无感使用。

---

## 从源码一键构建

项目采用纯 Go 标准库 + 原生系统接口（**零任何第三方 Go 依赖**），在 macOS 上一条命令即可编出 macOS 与 Windows 全平台产物：

```bash
chmod +x packaging/build-all.sh
./packaging/build-all.sh
```

构建前自动运行全部竞态单元测试（`go test -race ./...`）与 Windows 静态检查（`go vet`），产物输出在 `dist/`：

* `dist/GlideLink.app` / `dist/GlideLink-macOS-arm64.dmg`
* `dist/GlideLink-Windows-x64.exe` / `dist/GlideLink-Windows-arm64.exe`
* `dist/SHA256SUMS.txt`

---

## 源码架构

```text
GlideLink/
├── cmd/glidelink/          # 统一入口、单实例唤起、原生 OS 驱动装配与 Windows 图标资源
├── internal/
│   ├── app/                # 对等核心编排器、125Hz 输入节流、双屏特效同步与集成测试
│   ├── autostart/          # 内置 macOS LaunchAgent / Windows 注册表开机自启
│   ├── clipboard/          # 跨平台剪贴板规范像素哈希与防回环守卫
│   ├── discovery/          # 纯 Go 局域网广播同 Wi-Fi 自动发现（UDP 41890）
│   ├── identity/           # 持久设备身份、ECDSA P-256 TLS 1.3 证书与信任库
│   ├── platform/
│   │   ├── darwin/         # macOS 原生 Cocoa / CoreGraphics / WKWebView / 60fps 极光特效驱动
│   │   ├── windows/        # Windows 纯 Go Win32 DLL 原生驱动 + 32 位透明极光渲染器（零 CGo）
│   │   └── mock/           # 自动化端到端测试驱动
│   ├── protocol/           # 二进制输入帧、边缘特效同步帧、USB HID 与跨系统键位映射
│   ├── topology/           # 对等屏幕边界与物理接管状态机
│   ├── transfer/           # 256KB 分块流式文件/文件夹直传引擎（防路径穿越 + 原子落盘）
│   ├── transport/          # 双通道 mTLS 1.3 传输（41891/41892）与 6 位码配对握手
│   └── ui/                 # 内嵌暗夜极光 HTML/CSS/JS 控制面板、SSE 实时推送与诊断接口
└── packaging/
    ├── assets/             # 全平台官方高分应用图标源文件
    ├── gen-win-rsrc.go     # 零依赖纯 Go Windows PE 多分辨率图标资源 (.syso) 生成器
    ├── macos/Info.plist    # macOS 应用元数据配置
    └── build-all.sh        # 全平台一键测试、图标生成与打包脚本
```

## License

MIT
