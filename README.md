# macOS Coherence (`reims.coherence`)

Reims-Go L3 Sidecar plugin that pops individual macOS VM application windows out onto the Windows desktop (Parallels Coherence-style multi-window experience).

在 Windows 桌面上独立弹出并操作多个 macOS 虚拟机应用窗口（类似 Parallels 融合模式）。

## Features / 核心特性

- **Multi-window pop-out / 多窗口独立弹出**：使用 macOS `ScreenCaptureKit` 独立抓取每个在屏应用窗口，互不遮挡，并自动跟随弹出子窗。
- **Native Windows desktop feel / 原生 Windows 桌面手感**：任务栏真实 macOS 应用图标与按应用独立分组（`AppUserModelID`）、无边框直接拖动顶部栏与四边缩放、Windows 11 原生圆角、实时 macOS 光标形状同步。
- **Smooth input / 流畅键鼠与中文输入法**：支持 Windows 本机输入法或原生直通键位、可选 `Ctrl → ⌘` 与前台专属 `Win → ⌘` 映射。
- **Persistent macOS helper signing / 持久化签名**：macOS 助手通过本机持久化代码签名证书签名，授权一次屏幕录制与辅助功能后，后续升级无需重复授权。
- **Stage Manager guard / 台前调度提醒与防缩小保护**：自动检测 macOS 台前调度并在面板提示，避免后台窗口被意外缩成侧边栏缩略图。

## Quick Start / 快速上手

1. Install the plugin in Reims-Go (alpha channel or local `.zip`) and enable it.
2. Open **macOS Coherence** in the sidebar and run the one-line macOS helper installer inside your macOS VM Terminal (or enable VM auto-type in VM Settings → General).
3. On first install, approve **Screen & System Audio Recording** and **Accessibility** for `Reims Coherence Agent` in macOS System Settings, then restart the agent (`launchctl kickstart -k "gui/$(id -u)/com.reims.coherence.agent"`).
4. Launch or pop out macOS apps directly from the panel.

## License

MIT
