# GlideLink

[![Release](https://img.shields.io/github/v/release/NeoXue-ai/GlideLink?style=flat-square&color=3b82f6)](https://github.com/NeoXue-ai/GlideLink/releases/latest)
[![License: MIT](https://img.shields.io/badge/License-MIT-22c55e?style=flat-square)](LICENSE)
[![Zero Dependencies](https://img.shields.io/badge/Go%20Dependencies-0-06b6d4?style=flat-square)](go.mod)
[![Platforms](https://img.shields.io/badge/Platforms-macOS%20%7C%20Windows-6366f1?style=flat-square)](https://github.com/NeoXue-ai/GlideLink/releases/latest)

> **零依赖、全对等、同 Wi-Fi 开箱即用的开源跨屏鼠标共享 + 键盘共享 + 跨屏拖动传文件工具。**  
> Zero-dependency, symmetric peer-to-peer mouse sharing, keyboard sharing, edge drag-and-drop file transfer, and universal clipboard across **macOS ↔ Windows**, **macOS ↔ macOS**, and **Windows ↔ Windows** on the same Wi-Fi.

### 快速下载（[Releases](https://github.com/NeoXue-ai/GlideLink/releases/latest)）
* **macOS (Apple Silicon)**：下载 `GlideLink-macOS-arm64.dmg` → 拖进 `Applications` 双击打开
* **Windows (x64)**：下载 `GlideLink-Windows-x64.exe` → 直接双击运行（无需安装 VC++ 或任何运行库）
* **Windows (ARM64)**：下载 `GlideLink-Windows-arm64.exe` → 直接双击运行

---

## 核心特性

* **普通用户 10 秒零门槛安装**：
  * macOS：打开 `GlideLink-macOS-arm64.dmg` 拖入应用程序双击运行（顶部菜单栏常驻，不占 Dock）。
  * Windows：双击单文件 `GlideLink-Windows-x64.exe` 直接运行（**无需安装 VC++ 运行库、无需任何外部 DLL**）。
* **同 Wi-Fi 自动发现 + 一次配对永久免密**：
  * 自动扫描同一局域网设备，核对一次 6 位数字配对码即可绑定 TLS 1.3 双向证书指纹，之后换 IP、休眠、重启全部自动重连。
* **真·对等互联（谁摸鼠标谁主导）**：
  * 不分死板的服务端/客户端，支持任意 Mac / Windows 两两互联；在面板里点选左/右/上/下位置，自动双向同步拓扑；触摸被控电脑自己的鼠标即可瞬间收回本地控制权。
  * 紧急脱离鼠标热键：`Ctrl + Alt/Option + Shift + Esc`。
* **双通道隔离，传大文件绝不卡鼠标**：
  * 控制/鼠键走独立 `TCP_NODELAY` TLS 1.3 通道，文件与文件夹走并行 256KB 分块流式通道，无大小限制，完整保留文件夹目录树。
* **原生边缘拖放 + 悬浮文件卡 + 通用剪贴板**：
  * 拖文件靠近已绑定屏幕边缘时，边缘自动浮现原生拖放感应条（走系统合法拖拽接口，彻底告别 macOS `-21` 沙盒报错），松手秒传到对面并自动滑入对端屏幕。
  * 接收端自动原子落盘（默认桌面，重名自动追加 `(2)` 防覆盖）+ 自动写入系统剪贴板（直接 `Ctrl+V / Cmd+V`）+ 光标旁弹出可拖拽悬浮文件卡（可直接拽进微信、浏览器或任意文件夹）。
* **内置开机自启**：面板里一键开关开机自启，无需任何外部守护脚本。

---

## 首次使用（3 步）

1. **安装并启动**：在两台连在同一个 Wi-Fi 的电脑上分别打开 `GlideLink`（Mac 首次在面板点击「一键开启」授予辅助功能权限；Windows 若收不到局域网广播可点面板里的「一键放行」防火墙）。
2. **配对**：在任意一台设备上点发现到的对方设备「配对连接」，输入对面弹出的 **6 位数字配对码**（仅此一次）。
3. **排位置 & 开用**：在面板点击左/右/上/下设定相对位置，勾选「开机自动静默启动」——以后开机即连，直接滑鼠标、拖文件、复制粘贴即可。

---

## 从源码一键构建双端产物（零外部 Go 依赖）

在 macOS 上即可一口气编出 macOS `.app/.dmg` 和 Windows `x64/arm64 .exe`：

```bash
chmod +x packaging/build-all.sh
./packaging/build-all.sh
```

构建产物输出在 `dist/`：
* `dist/GlideLink.app` / `dist/GlideLink-macOS-arm64.dmg`
* `dist/GlideLink-Windows-x64.exe` / `dist/GlideLink-Windows-arm64.exe`
* `dist/SHA256SUMS.txt`

---

## 源码架构

```text
GlideLink/
├── cmd/glidelink/          # 统一入口（OS 驱动装配 + 后台静默模式）
├── internal/
│   ├── app/                # 对等核心编排器 + 双端全流程集成测试
│   ├── autostart/          # 内置 macOS LaunchAgent / Windows 注册表开机自启
│   ├── clipboard/          # 跨端剪贴板防回环同步守卫
│   ├── discovery/          # 纯 Go 局域网广播同 Wi-Fi 自动发现
│   ├── identity/           # 持久设备身份、P-256 TLS 1.3 证书与信任库
│   ├── platform/
│   │   ├── darwin/         # macOS 原生 Cocoa / CoreGraphics / WKWebView 驱动
│   │   ├── windows/        # Windows 纯 Go Win32 DLL 原生驱动（零 CGo）
│   │   └── mock/           # 自动化测试驱动
│   ├── protocol/           # 紧凑二进制帧 + USB HID 键位与跨系统智能映射
│   ├── topology/           # 对等屏幕边界与物理接管状态机
│   ├── transfer/           # 流式文件/文件夹直传引擎（防路径穿越 + 原子落盘）
│   ├── transport/          # 双通道 mTLS 1.3 传输与 6 位码配对握手
│   └── ui/                 # 内嵌 HTML/CSS/JS 控制面板与 SSE 实时推送
└── packaging/              # 图标生成与全平台一键打包脚本
```

## License

MIT
