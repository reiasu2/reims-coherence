'use strict';

(function (root, factory) {
  const api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root && typeof root === 'object') {
    root.CoherencePanel = api;
  }
})(typeof globalThis !== 'undefined' ? globalThis : this, function () {
  const DEFAULT_PREFERENCES = {
    windowStyle: 'native',
    allowUpscaling: false,
    inputMode: 'host_ime',
    ctrlToCmd: true,
    winToCmd: false,
    autoHideVMWindow: false,
    desktopShortcutsEnabled: false,
    fileDropEnabled: false,
    trayIconEnabled: false,
    autoPopOutNewWindows: false,
    rememberWindowLayout: false,
  };

  const BASE64_RE = /^[A-Za-z0-9+/=\s]+$/;

  const MESSAGES = {
    'zh-CN': {
      title: 'macOS 应用融合',
      statusConnected: '已连接 macOS 助手',
      statusWaiting: '等待 macOS 助手连接',
      refresh: '刷新',
      refreshing: '刷新中…',
      loadingStatus: '正在连接 Coherence 服务…',
      errorTitle: '操作失败',
      retry: '重试',
      dismiss: '关闭',
      cancel: '取消',
      poppedCount: '已弹出 {n} 个窗口',
      gatewayReady: '本地网关已就绪（{host}:{port}）',
      gatewayBadge: '端口 {port}',
      gatewayPending: '网关初始化中',
      permMissingTitle: 'macOS 助手缺少必要权限',
      permMissingDesc: '尚未授予以下系统权限：{perms}。授权后才可抓取应用窗口并转发键鼠输入。',
      permScreenRecording: '屏幕录制',
      permAccessibility: '辅助功能',
      requestPermissions: '请求权限',
      requestingPermissions: '正在请求…',
      permissionsRequested: '已向 macOS 助手发送权限请求，请在 macOS 弹窗或系统设置中授予权限。',
      stageManagerTitle: '检测到 macOS 已开启「台前调度」（Stage Manager）',
      stageManagerDesc: '台前调度会把切换后的后台应用缩成侧边栏 3D 缩略图，导致未聚焦窗口暂停刷新。建议在 macOS「控制中心 / 系统设置 → 桌面与程序坞」中关闭台前调度，或按住 Shift 将常用应用合并到同一窗口组（已开启防缩小保护，窗口不会再缩成小窗）。',
      agentUpdateTitle: 'macOS 助手可升级',
      agentUpdateDesc: '当前虚拟机助手为 v{cur}，插件内置最新版本为 v{exp}。建议立即同步升级以获得最新修复（已启用持久化签名，升级不掉权限）。',
      agentUpdateUpgradeBtn: '一键在虚拟机升级',
      agentUpdateCopyBtn: '复制升级命令',
      agentUpdateLaterBtn: '稍后',
      dropNoticeSkippedTitle: '文件拖放提示',
      dropNoticeFailedTitle: '文件拖放失败',
      dropNoticeSkippedSuffix: '（已跳过 {n} 项）',
      installGuideTitle: '在 macOS 虚拟机中安装助手',
      installGuideTitleConnected: '查看 macOS 助手安装命令',
      installGuideDesc: '在 macOS 终端中执行下方一键安装命令，安装并启动本地 Coherence 助手后将自动建立连接。',
      installCommandPending: '正在生成安装命令…',
      copyInstallCmd: '复制安装命令',
      copiedInstallCmd: '已复制安装命令',
      copyFallbackHint: '自动复制不可用，已选中上方命令，请按 Ctrl+C 手动复制。',
      typeInstallCmd: '自动键入到虚拟机',
      typeInstallCmdTarget: '自动键入到虚拟机「{name}」',
      typeInstallBusy: '正在键入到虚拟机…',
      typeInstallNoVmTitle: '先启动一台 macOS 虚拟机后即可自动键入',
      typeInstallNoRunningVm: '先启动一台 macOS 虚拟机后即可自动键入。',
      typeInstallSuccess: '已将安装命令键入到虚拟机 {name}，请在 macOS 终端按回车执行',
      typeInstallTargetLabel: '目标虚拟机',
      typeInstallUnauthorized: '请在 Reims-Go 插件设置中为「{name}」开启「允许向此虚拟机自动键入命令」后重试',
      installStep1: '在 macOS 终端中粘贴并运行上方安装命令',
      installStep2: '授予「屏幕录制」与「辅助功能」系统权限',
      installStep3: '助手将自动连接本面板，随后即可启动并弹出应用窗口',
      tabApps: '应用库',
      tabWindows: '运行中窗口',
      tabSettings: '偏好设置',
      searchPlaceholder: '搜索应用名称、Bundle ID 或路径…',
      refreshApps: '刷新应用',
      addCustomApp: '添加自定义应用',
      customAppFormTitle: '添加自定义应用',
      customFieldName: '应用名称',
      customFieldNamePlaceholder: '例如：WeChat 或 终端工具',
      customFieldBundle: 'Bundle ID（可选）',
      customFieldBundlePlaceholder: '例如：com.tencent.xinWeChat',
      customFieldPath: '应用路径（可选）',
      customFieldPathPlaceholder: '例如：/Applications/WeChat.app',
      customFieldArgs: '启动参数（可选，空格分隔）',
      customFieldArgsPlaceholder: '例如：--new-window',
      saveCustomApp: '保存应用',
      savingCustomApp: '保存中…',
      errCustomNameRequired: '请输入应用名称。',
      errCustomTargetRequired: '请至少填写 Bundle ID 或应用路径之一。',
      errCustomArgsUnclosedQuote: '启动参数中存在未闭合的引号，请补全后再保存。',
      customAppSaved: '已保存自定义应用「{name}」。',
      customAppDeleted: '已删除自定义应用「{name}」。',
      sectionPinnedAndCustom: '已收藏 / 自定义应用',
      sectionAllApps: 'macOS 全部应用',
      badgeCustom: '自定义',
      pinApp: '收藏应用',
      unpinApp: '取消收藏',
      deleteCustomApp: '删除自定义应用',
      launchAndPopOut: '启动并弹出窗口',
      launchingApp: '启动中…',
      createDesktopShortcut: '桌面快捷方式',
      creatingDesktopShortcut: '创建中…',
      desktopShortcutCreated: '已为「{name}」创建桌面快捷方式：{path}',
      desktopShortcutCreatedNoPath: '已为「{name}」创建桌面快捷方式。',
      appLaunched: '应用「{name}」已启动，但暂未检测到可弹出窗口（可切到「运行中窗口」手动弹出）。',
      appLaunchedNoWindow: '应用「{name}」已启动，但暂未检测到可弹出窗口（可切到「运行中窗口」手动弹出）。',
      appLaunchedNoWindowReason: '应用「{name}」已启动，但暂未检测到可弹出窗口（{reason}；可切到「运行中窗口」手动弹出）。',
      appLaunchedPopOutFailed: '应用「{name}」已启动，但弹出失败：{reason}（可切到「运行中窗口」手动弹出）。',
      appLaunchedWithWindow: '已启动「{name}」并弹出窗口 #{id}。',
      appsDisconnectedTitle: '尚未连接到 macOS 助手',
      appsDisconnectedDesc: '请先在 macOS 虚拟机中运行上方安装命令并授予权限，连接成功后将自动加载已安装应用。',
      appsEmptyTitle: '未发现 macOS 应用',
      appsEmptyDesc: '点击「刷新应用」重新扫描，或点击「添加自定义应用」手动配置启动项。',
      appsSearchEmptyTitle: '没有匹配的应用',
      appsSearchEmptyDesc: '未找到包含「{query}」的应用，请尝试其他关键词或清除搜索条件。',
      refreshWindows: '刷新窗口',
      windowsSummary: '共 {total} 个普通窗口 · 已弹出 {popped} 个',
      windowsDisconnectedSummary: '等待 macOS 助手连接以获取运行中窗口',
      windowsDisconnectedTitle: '尚未连接到 macOS 助手',
      windowsDisconnectedDesc: '连接 macOS 助手后，此处会实时列出可弹出到 Windows 桌面的应用窗口。',
      windowsEmptyTitle: '当前没有运行中的普通窗口',
      windowsEmptyDesc: '可在「应用库」中启动 macOS 应用，或在 macOS 桌面打开应用后点击刷新。',
      untitledWindow: '无标题窗口',
      windowPoppedBadge: '已在 Windows 弹出',
      windowNotPoppedBadge: '未弹出',
      popOutWindow: '弹出独立窗口',
      retractWindow: '收回窗口',
      closeGuestWindow: '关闭应用窗口',
      windowOpenedFeedback: '已弹出窗口「{title}」。',
      windowRetractedFeedback: '已收回窗口「{title}」到 macOS。',
      windowClosedFeedback: '已关闭 macOS 应用窗口「{title}」。',
      windowCloseFailed: '关闭窗口「{title}」失败。',
      windowCloseStillOpen: '窗口「{title}」仍在 macOS 中打开，可能正在等待确认（例如保存对话框），请先在窗口内处理后再关闭。',
      menuBarTitle: '顶部菜单栏',
      menuBarTitleWithApp: '顶部菜单栏 · {app}',
      refreshMenuBar: '刷新菜单栏',
      menuBarLoading: '正在读取菜单栏…',
      menuBarEmpty: '暂未获取到当前应用的菜单栏',
      menuBarNoItems: '无可用菜单项',
      menuBarPressedFeedback: '已执行菜单项「{title}」。',
      settingsWindowGroup: '窗口与输入偏好',
      settingWindowStyle: '窗口外观',
      settingWindowStyleDesc: '选择弹出到 Windows 桌面的 macOS 窗口边框样式。',
      windowStyleNative: '原生 Windows 窗口框',
      windowStyleNativeDesc: '支持贴靠分屏、任务栏与标准标题栏',
      windowStyleBorderless: '无边框 macOS 样式',
      windowStyleBorderlessDesc: '保留 macOS 原生标题栏与极简外观；可直接拖动顶部栏或按住 Alt 拖动，四边可缩放',
      settingAllowUpscaling: '允许放大低分辨率窗口',
      settingAllowUpscalingDesc: '默认按原始像素显示，文字更清晰。开启后窗口会跟随 Windows 缩放，文字可能变糊。想兼顾大小和清晰度，可在虚拟机中启用 HiDPI。',
      settingInputMode: '输入模式',
      settingInputModeDesc: '控制中文/多语种输入法及键盘事件在融合窗口中的传递方式。',
      inputModeHostIme: 'Windows 本地输入法上屏',
      inputModeHostImeDesc: '直接使用 Windows 输入法打字并上屏到 macOS',
      inputModePassthrough: '纯键位透传（macOS 输入法）',
      inputModePassthroughDesc: '将原始按键透传给 macOS 内部输入法处理',
      settingCtrlToCmd: '将 Ctrl 常用快捷键映射为 Command（Ctrl→Cmd）',
      settingCtrlToCmdDesc: '开启后可用 Ctrl+C / Ctrl+V / Ctrl+Z 等 Windows 习惯操作 macOS 应用。',
      settingWinToCmd: 'Win 键映射为 Command',
      settingWinToCmdDesc: '仅在融合窗口处于前台时拦截 Win 键并作为 macOS Command（⌘）发送，切回 Windows 桌面立即恢复正常。',
      settingAutoHideVMWindow: '弹出窗口时自动最小化虚拟机主窗口',
      settingAutoHideVMWindowDesc: '当有 macOS 应用窗口弹出到 Windows 桌面时自动最小化 QEMU 虚拟机大窗，全部收起后自动还原。',
      settingDesktopShortcuts: '启用 Windows 桌面快捷方式',
      settingDesktopShortcutsDesc: '开启后可在「应用库」为任意 macOS 应用一键创建带真实图标的 Windows 桌面快捷方式，双击即可直接启动并弹出窗口。',
      settingFileDrop: '支持拖放 Windows 文件到融合窗口',
      settingFileDropDesc: '从 Windows 拖入普通文件到融合窗口并自动粘贴（单批最多 10 个，单文件 ≤ 32 MiB，暂不支持文件夹；临时文件超 7 天或 500 MiB 自动清理）。',
      settingTrayIcon: 'Windows 系统托盘快捷入口',
      settingTrayIconDesc: '在任务栏右下角显示托盘图标，可随时弹出后台 macOS 窗口、启动应用、显隐虚拟机主窗或一键收回全部融合窗口，并可在托盘内快捷切换常用开关。',
      settingAutoPopOutNewWindows: '新窗口自动弹出（全自动融合）',
      settingAutoPopOutNewWindowsDesc: '当 macOS 中新打开应用窗口（如微信里点开浏览器）时自动弹出到 Windows 桌面。',
      settingRememberWindowLayout: '记住窗口位置与重连自动恢复',
      settingRememberWindowLayoutDesc: '记住各应用在 Windows 桌面上的位置，重启虚拟机或重连助手后自动恢复上次打开的融合窗口。',
      settingsSaving: '正在保存…',
      settingsSaved: '已保存',
      settingsStageManagerTitle: '多窗口与 macOS 台前调度说明',
      settingsStageManagerDesc: '若同时弹出微信、Telegram 等多个窗口，建议关闭 macOS 的「台前调度」（控制中心 → 台前调度），或在台前调度中按住 Shift 将这些应用合并到同一窗口组，避免后台窗口被 macOS 缩成侧边栏缩略图而暂停刷新。',
      settingsTipWindowResizeLabel: '窗口缩放建议',
      settingsTipWindowResizeDesc: '请使用 Windows 最大化/最小化（或双击无边框标题栏），避免点击 macOS 原生绿色全屏或黄色最小化到 Dock。',
      settingsTipImeLabel: '中文输入法',
      settingsTipImeDesc: '宿主机输入法（host_ime）下候选框位于融合窗角落，如需候选框跟随光标可切换为「纯键位透传」模式。',
      settingsTipWinKeyLabel: 'Win → Cmd',
      settingsTipWinKeyDesc: 'Win+L（锁屏）等系统保留快捷键仍由 Windows 接管，无法映射。',
      settingsTipQuickRetractLabel: '快捷收回',
      settingsTipQuickRetractDesc: '在 Windows 任务栏右键任意融合窗口（或按 Alt+Space）可直接选择「收回此窗口到虚拟机」或「收回全部融合窗口」，无需切回插件面板。',
    },
    'en-US': {
      title: 'macOS Coherence',
      statusConnected: 'macOS Agent Connected',
      statusWaiting: 'Waiting for macOS Agent',
      refresh: 'Refresh',
      refreshing: 'Refreshing…',
      loadingStatus: 'Connecting to Coherence service…',
      errorTitle: 'Action Failed',
      retry: 'Retry',
      dismiss: 'Dismiss',
      cancel: 'Cancel',
      poppedCount: '{n} popped out',
      gatewayReady: 'Local gateway ready ({host}:{port})',
      gatewayBadge: 'Port {port}',
      gatewayPending: 'Gateway starting',
      permMissingTitle: 'macOS Agent Missing Required Permissions',
      permMissingDesc: 'Missing macOS permissions: {perms}. Grant them to capture windows and forward input.',
      permScreenRecording: 'Screen Recording',
      permAccessibility: 'Accessibility',
      requestPermissions: 'Request Permissions',
      requestingPermissions: 'Requesting…',
      permissionsRequested: 'Permission prompt requested on macOS. Approve it in macOS System Settings.',
      stageManagerTitle: 'macOS Stage Manager is enabled',
      stageManagerDesc: 'Stage Manager shrinks background apps into 3D sidebar thumbnails, pausing live updates for unfocused windows. Turn off Stage Manager in macOS Control Center (or System Settings → Desktop & Dock), or Shift-click apps in macOS to group them on one stage (shrink protection is active).',
      agentUpdateTitle: 'macOS Agent Update Available',
      agentUpdateDesc: 'VM agent is v{cur}, while this plugin ships v{exp}. Update now for the latest fixes (persistent signing preserves permissions).',
      agentUpdateUpgradeBtn: 'Upgrade in VM',
      agentUpdateCopyBtn: 'Copy Command',
      agentUpdateLaterBtn: 'Later',
      dropNoticeSkippedTitle: 'File Drop Notice',
      dropNoticeFailedTitle: 'File Drop Failed',
      dropNoticeSkippedSuffix: ' ({n} skipped)',
      installGuideTitle: 'Install Agent in macOS VM',
      installGuideTitleConnected: 'View macOS Agent Install Command',
      installGuideDesc: 'Run this one-line command in macOS Terminal to install and start the local Coherence agent.',
      installCommandPending: 'Preparing install command…',
      copyInstallCmd: 'Copy Install Command',
      copiedInstallCmd: 'Install command copied',
      copyFallbackHint: 'Automatic copy is unavailable. The command above is selected—press Ctrl+C to copy.',
      typeInstallCmd: 'Auto-type into VM',
      typeInstallCmdTarget: 'Auto-type into VM "{name}"',
      typeInstallBusy: 'Typing into VM…',
      typeInstallNoVmTitle: 'Start a macOS VM first to auto-type the install command',
      typeInstallNoRunningVm: 'Start a macOS VM first to auto-type the install command.',
      typeInstallSuccess: 'Typed install command into VM {name}. Press Return in macOS Terminal to run it.',
      typeInstallTargetLabel: 'Target VM',
      typeInstallUnauthorized: 'Enable "Allow auto-typing commands into this VM" for "{name}" in Reims-Go plugin settings, then try again.',
      installStep1: 'Paste and run the install command in macOS Terminal',
      installStep2: 'Grant Screen Recording and Accessibility permissions',
      installStep3: 'The agent connects automatically so you can launch and pop out apps',
      tabApps: 'Apps',
      tabWindows: 'Windows',
      tabSettings: 'Settings',
      searchPlaceholder: 'Search app name, Bundle ID, or path…',
      refreshApps: 'Refresh Apps',
      addCustomApp: 'Add Custom App',
      customAppFormTitle: 'Add Custom App',
      customFieldName: 'App Name',
      customFieldNamePlaceholder: 'e.g. WeChat or Terminal Tool',
      customFieldBundle: 'Bundle ID (Optional)',
      customFieldBundlePlaceholder: 'e.g. com.apple.Safari',
      customFieldPath: 'App Path (Optional)',
      customFieldPathPlaceholder: 'e.g. /Applications/Safari.app',
      customFieldArgs: 'Launch Args (Optional, space-separated)',
      customFieldArgsPlaceholder: 'e.g. --new-window',
      saveCustomApp: 'Save App',
      savingCustomApp: 'Saving…',
      errCustomNameRequired: 'Please enter an app name.',
      errCustomTargetRequired: 'Provide at least a Bundle ID or an app path.',
      errCustomArgsUnclosedQuote: 'Launch arguments contain an unclosed quote. Close the quote and try again.',
      customAppSaved: 'Saved custom app "{name}".',
      customAppDeleted: 'Deleted custom app "{name}".',
      sectionPinnedAndCustom: 'Pinned & Custom Apps',
      sectionAllApps: 'All macOS Apps',
      badgeCustom: 'Custom',
      pinApp: 'Pin app',
      unpinApp: 'Unpin app',
      deleteCustomApp: 'Delete custom app',
      launchAndPopOut: 'Launch & Pop Out',
      launchingApp: 'Launching…',
      createDesktopShortcut: 'Shortcut',
      creatingDesktopShortcut: 'Creating…',
      desktopShortcutCreated: 'Created desktop shortcut for "{name}": {path}',
      desktopShortcutCreatedNoPath: 'Created desktop shortcut for "{name}".',
      appLaunched: 'Launched "{name}", but no pop-out window was detected (switch to "Windows" to pop it out manually).',
      appLaunchedNoWindow: 'Launched "{name}", but no pop-out window was detected (switch to "Windows" to pop it out manually).',
      appLaunchedNoWindowReason: 'Launched "{name}", but no pop-out window was detected ({reason}; switch to "Windows" to pop it out manually).',
      appLaunchedPopOutFailed: 'Launched "{name}", but pop-out failed: {reason} (switch to "Windows" to pop it out manually).',
      appLaunchedWithWindow: 'Launched "{name}" and popped out window #{id}.',
      appsDisconnectedTitle: 'Not Connected to macOS Agent',
      appsDisconnectedDesc: 'Run the install command in your macOS VM and grant permissions. Installed apps will appear automatically.',
      appsEmptyTitle: 'No macOS Apps Found',
      appsEmptyDesc: 'Click "Refresh Apps" to scan again, or add a custom app entry manually.',
      appsSearchEmptyTitle: 'No Matching Apps',
      appsSearchEmptyDesc: 'No apps matched "{query}". Try another keyword or clear your search.',
      refreshWindows: 'Refresh Windows',
      windowsSummary: '{total} normal windows · {popped} popped out',
      windowsDisconnectedSummary: 'Waiting for macOS agent to list running windows',
      windowsDisconnectedTitle: 'Not Connected to macOS Agent',
      windowsDisconnectedDesc: 'Once connected, normal macOS application windows appear here for one-click pop-out.',
      windowsEmptyTitle: 'No Running Windows',
      windowsEmptyDesc: 'Launch an app from the Apps tab or open a window in macOS, then click Refresh.',
      untitledWindow: 'Untitled Window',
      windowPoppedBadge: 'Popped Out',
      windowNotPoppedBadge: 'Not Popped Out',
      popOutWindow: 'Pop Out Window',
      retractWindow: 'Retract',
      closeGuestWindow: 'Close App Window',
      windowOpenedFeedback: 'Popped out "{title}".',
      windowRetractedFeedback: 'Retracted "{title}" back to macOS.',
      windowClosedFeedback: 'Closed "{title}" in macOS.',
      windowCloseFailed: 'Failed to close "{title}".',
      windowCloseStillOpen: 'Window "{title}" is still open in macOS and may be waiting for confirmation (such as a save dialog). Handle the prompt in the window first.',
      menuBarTitle: 'Menu Bar',
      menuBarTitleWithApp: 'Menu Bar · {app}',
      refreshMenuBar: 'Refresh Menu',
      menuBarLoading: 'Loading menu bar…',
      menuBarEmpty: 'Menu bar unavailable for the active app',
      menuBarNoItems: 'No menu items',
      menuBarPressedFeedback: 'Triggered menu item "{title}".',
      settingsWindowGroup: 'Window & Input Preferences',
      settingWindowStyle: 'Window Appearance',
      settingWindowStyleDesc: 'Choose the frame style for popped-out macOS windows on Windows.',
      windowStyleNative: 'Native Windows Frame',
      windowStyleNativeDesc: 'Supports Snap layouts, taskbar grouping, and native title bar',
      windowStyleBorderless: 'Borderless macOS Style',
      windowStyleBorderlessDesc: 'Minimal frameless look preserving the macOS title bar; drag the top bar directly or hold Alt to drag, and resize from any edge',
      settingAllowUpscaling: 'Enlarge low-resolution windows',
      settingAllowUpscalingDesc: 'Windows use native pixels by default to keep text sharp. Matching Windows scaling can blur text. Enable HiDPI in the VM for larger, sharper windows.',
      settingInputMode: 'Input Mode',
      settingInputModeDesc: 'Control how IME text composition and keyboard events are forwarded.',
      inputModeHostIme: 'Windows Local IME',
      inputModeHostImeDesc: 'Type with your Windows IME and commit text directly to macOS',
      inputModePassthrough: 'Raw Key Passthrough (macOS IME)',
      inputModePassthroughDesc: 'Forward raw key events directly to the macOS input method',
      settingCtrlToCmd: 'Map Ctrl shortcuts to Command (Ctrl→Cmd)',
      settingCtrlToCmdDesc: 'Use familiar Windows shortcuts such as Ctrl+C, Ctrl+V, and Ctrl+Z in macOS apps.',
      settingWinToCmd: 'Map Win key to Command',
      settingWinToCmdDesc: 'Intercept the Win key as macOS Command (⌘) only while a Coherence window is focused; Windows desktop shortcuts work normally elsewhere.',
      settingAutoHideVMWindow: 'Auto-minimize VM window',
      settingAutoHideVMWindowDesc: 'Automatically minimize the QEMU VM window while macOS app windows are popped out, and restore it when all are closed.',
      settingDesktopShortcuts: 'Enable Windows desktop shortcuts',
      settingDesktopShortcutsDesc: 'Show a one-click button on Apps cards to create Windows Desktop shortcuts (.lnk) with native macOS app icons.',
      settingFileDrop: 'Drop Windows files into Coherence windows',
      settingFileDropDesc: 'Drop regular Windows files into Coherence windows to save and paste (up to 10 files, 32 MiB each; folders not supported; temporary files over 7 days or 500 MiB are auto-cleaned).',
      settingTrayIcon: 'Windows System Tray Menu',
      settingTrayIconDesc: 'Show a Windows tray icon to pop out background macOS windows, launch apps, toggle the VM window, retract all Coherence windows, and toggle common preferences from the tray.',
      settingAutoPopOutNewWindows: 'Auto-Pop Out New macOS Windows',
      settingAutoPopOutNewWindowsDesc: 'Automatically pop out newly opened macOS app windows onto the Windows desktop.',
      settingRememberWindowLayout: 'Remember Window Layout & Auto-Restore',
      settingRememberWindowLayoutDesc: 'Save each app\'s Windows position and restore previously open Coherence windows after reconnecting.',
      settingsSaving: 'Saving…',
      settingsSaved: 'Saved',
      settingsStageManagerTitle: 'Multi-window & macOS Stage Manager',
      settingsStageManagerDesc: 'When popping out multiple apps at once, turn off macOS Stage Manager (Control Center → Stage Manager) or Shift-click apps in macOS to group them on the same stage so background windows keep updating live.',
      settingsTipWindowResizeLabel: 'Window Resize',
      settingsTipWindowResizeDesc: 'Use Windows maximize/minimize (or double-click the borderless title bar) instead of macOS green fullscreen or yellow Dock minimize.',
      settingsTipImeLabel: 'Chinese / CJK IME',
      settingsTipImeDesc: 'In Windows Local IME (host_ime) mode the candidate box appears near the window corner; switch to Raw Key Passthrough for cursor-following candidates.',
      settingsTipWinKeyLabel: 'Win → Cmd',
      settingsTipWinKeyDesc: 'System-reserved shortcuts such as Win+L (Lock) remain handled by Windows and cannot be remapped.',
      settingsTipQuickRetractLabel: 'Quick Retract',
      settingsTipQuickRetractDesc: 'Right-click any Coherence window on the Windows taskbar (or press Alt+Space) to retract it or retract all windows without returning to this panel.',
    },
  };

  function normalizeLocale(raw) {
    if (typeof raw === 'string' && raw.toLowerCase().startsWith('en')) {
      return 'en-US';
    }
    if (typeof raw === 'string' && raw.toLowerCase().startsWith('zh')) {
      return 'zh-CN';
    }
    return 'zh-CN';
  }

  function translate(locale, key, vars) {
    const lang = normalizeLocale(locale);
    const dict = MESSAGES[lang] || MESSAGES['zh-CN'];
    let text = dict[key] !== undefined ? dict[key] : (MESSAGES['en-US'][key] || key);
    if (vars && typeof vars === 'object') {
      for (const k of Object.keys(vars)) {
        text = text.split(`{${k}}`).join(String(vars[k] ?? ''));
      }
    }
    return text;
  }

  function normalizePreferences(raw) {
    const prefs = raw && typeof raw === 'object' ? raw : {};
    return {
      windowStyle: prefs.windowStyle === 'borderless' ? 'borderless' : 'native',
      allowUpscaling: Boolean(prefs.allowUpscaling),
      inputMode: prefs.inputMode === 'passthrough' ? 'passthrough' : 'host_ime',
      ctrlToCmd: prefs.ctrlToCmd !== undefined ? Boolean(prefs.ctrlToCmd) : DEFAULT_PREFERENCES.ctrlToCmd,
      winToCmd: prefs.winToCmd !== undefined ? Boolean(prefs.winToCmd) : DEFAULT_PREFERENCES.winToCmd,
      autoHideVMWindow: prefs.autoHideVMWindow !== undefined ? Boolean(prefs.autoHideVMWindow) : DEFAULT_PREFERENCES.autoHideVMWindow,
      desktopShortcutsEnabled: prefs.desktopShortcutsEnabled !== undefined ? Boolean(prefs.desktopShortcutsEnabled) : DEFAULT_PREFERENCES.desktopShortcutsEnabled,
      fileDropEnabled: prefs.fileDropEnabled !== undefined ? Boolean(prefs.fileDropEnabled) : DEFAULT_PREFERENCES.fileDropEnabled,
      trayIconEnabled: prefs.trayIconEnabled !== undefined ? Boolean(prefs.trayIconEnabled) : DEFAULT_PREFERENCES.trayIconEnabled,
      autoPopOutNewWindows: prefs.autoPopOutNewWindows !== undefined ? Boolean(prefs.autoPopOutNewWindows) : DEFAULT_PREFERENCES.autoPopOutNewWindows,
      rememberWindowLayout: prefs.rememberWindowLayout !== undefined ? Boolean(prefs.rememberWindowLayout) : DEFAULT_PREFERENCES.rememberWindowLayout,
    };
  }

  function parseArgsString(raw) {
    const input = String(raw ?? '');
    const args = [];
    let current = '';
    let quote = '';
    let hasToken = false;
    for (let i = 0; i < input.length; i += 1) {
      const ch = input[i];
      if (quote) {
        if (ch === quote) {
          quote = '';
        } else {
          current += ch;
        }
      } else if (ch === '"' || ch === "'") {
        quote = ch;
        hasToken = true;
      } else if (/\s/.test(ch)) {
        if (hasToken) {
          args.push(current);
          current = '';
          hasToken = false;
        }
      } else {
        current += ch;
        hasToken = true;
      }
    }
    if (quote) {
      const err = new Error('Unclosed quote in launch arguments');
      err.code = 'UNCLOSED_QUOTE';
      throw err;
    }
    if (hasToken) args.push(current);
    return args;
  }

  function sanitizeIconDataUrl(raw) {
    if (typeof raw !== 'string') return '';
    const trimmed = raw.trim();
    if (!trimmed) return '';
    let payload = trimmed;
    if (trimmed.startsWith('data:image/png;base64,')) {
      payload = trimmed.slice('data:image/png;base64,'.length);
    }
    if (!payload || !BASE64_RE.test(payload)) {
      return '';
    }
    return `data:image/png;base64,${payload.replace(/\s+/g, '')}`;
  }

  function getAppInitial(name, fallback) {
    const text = String(name || fallback || '?').trim();
    return text ? text.charAt(0).toUpperCase() : '?';
  }

  function getMissingPermissions(connected, agent) {
    if (!connected || !agent || !agent.permissions) return [];
    const missing = [];
    if (!agent.permissions.screenRecording) {
      missing.push('screenRecording');
    }
    if (!agent.permissions.accessibility) {
      missing.push('accessibility');
    }
    return missing;
  }

  function parseVersionSegments(raw) {
    if (typeof raw !== 'string') return null;
    const trimmed = raw.trim().replace(/^v/i, '');
    if (!trimmed) return null;
    const parts = trimmed.split('.');
    const nums = [];
    for (const part of parts) {
      if (!/^\d+$/.test(part)) return null;
      nums.push(Number.parseInt(part, 10));
    }
    return nums.length > 0 ? nums : null;
  }

  function isVersionOlder(current, expected) {
    const cur = parseVersionSegments(current);
    const exp = parseVersionSegments(expected);
    if (!cur || !exp) return false;
    const maxLen = Math.max(cur.length, exp.length);
    for (let i = 0; i < maxLen; i += 1) {
      const a = i < cur.length ? cur[i] : 0;
      const b = i < exp.length ? exp[i] : 0;
      if (a < b) return true;
      if (a > b) return false;
    }
    return false;
  }

  function matchesAppQuery(item, query) {
    const q = String(query || '').trim().toLowerCase();
    if (!q) return true;
    const fields = [item.name, item.bundleId, item.path];
    return fields.some((f) => typeof f === 'string' && f.toLowerCase().includes(q));
  }

  function partitionApps(apps, pinnedBundleIds, customApps, query) {
    const pinnedSet = new Set(Array.isArray(pinnedBundleIds) ? pinnedBundleIds : []);
    const allGuest = Array.isArray(apps) ? apps : [];
    const allCustom = Array.isArray(customApps) ? customApps : [];

    const pinnedItems = [];
    for (const custom of allCustom) {
      if (!custom || typeof custom !== 'object') continue;
      const item = {
        kind: 'custom',
        id: custom.id || '',
        name: custom.name || custom.bundleId || custom.path || '',
        bundleId: custom.bundleId || '',
        path: custom.path || '',
        args: Array.isArray(custom.args) ? custom.args : [],
        iconPngBase64: '',
        pinned: true,
      };
      if (matchesAppQuery(item, query)) {
        pinnedItems.push(item);
      }
    }

    const regularItems = [];
    for (const app of allGuest) {
      if (!app || typeof app !== 'object') continue;
      const isPinned = Boolean(app.bundleId && pinnedSet.has(app.bundleId));
      const item = {
        kind: 'guest',
        id: '',
        name: app.name || app.bundleId || app.path || '',
        bundleId: app.bundleId || '',
        path: app.path || '',
        args: [],
        iconPngBase64: app.iconPngBase64 || '',
        pinned: isPinned,
      };
      if (!matchesAppQuery(item, query)) continue;
      if (isPinned) {
        pinnedItems.push(item);
      } else {
        regularItems.push(item);
      }
    }

    return {
      pinnedAndCustom: pinnedItems,
      allApps: regularItems,
      totalCount: pinnedItems.length + regularItems.length,
    };
  }

  function filterNormalWindows(windows) {
    if (!Array.isArray(windows)) return [];
    return windows.filter((w) => w && typeof w === 'object' && !w.isPopup);
  }

  function isWindowStillOpenError(value) {
    if (!value) return false;
    if (typeof value === 'string') {
      return /window_still_open/i.test(value);
    }
    if (typeof value === 'object') {
      const fields = [value.code, value.error, value.message, value.detail];
      return fields.some((f) => typeof f === 'string' && /window_still_open/i.test(f));
    }
    return false;
  }

  function normalizeVms(raw) {
    if (!Array.isArray(raw)) return [];
    const out = [];
    for (const item of raw) {
      if (!item || typeof item !== 'object') continue;
      const vm = String(item.vm || '').trim();
      if (!vm) continue;
      out.push({
        vm,
        name: String(item.name || '').trim() || vm,
        driverId: String(item.driverId || '').trim(),
        state: String(item.state || '').trim(),
        authorized: item.authorized !== false,
      });
    }
    return out;
  }

  function getRunningVms(vms) {
    if (!Array.isArray(vms)) return [];
    return vms.filter((v) => v && typeof v === 'object' && String(v.state || '').toLowerCase() === 'running');
  }

  function matchErrorPattern(value, pattern) {
    if (!value) return false;
    if (typeof value === 'string') {
      return pattern.test(value);
    }
    if (typeof value === 'object') {
      const fields = [value.code, value.error, value.message, value.detail];
      return fields.some((f) => typeof f === 'string' && pattern.test(f));
    }
    return false;
  }

  function isVmAccessDisabledError(value) {
    return matchErrorPattern(value, /vm_access_disabled/i);
  }

  function isNoRunningVmError(value) {
    return matchErrorPattern(value, /no_running_vm/i);
  }

  function validateCustomAppInput(input) {
    const name = String(input && input.name ? input.name : '').trim();
    const bundleId = String(input && input.bundleId ? input.bundleId : '').trim();
    const appPath = String(input && input.path ? input.path : '').trim();

    if (!name) {
      return { ok: false, errorKey: 'errCustomNameRequired' };
    }
    if (!bundleId && !appPath) {
      return { ok: false, errorKey: 'errCustomTargetRequired' };
    }

    let args;
    if (Array.isArray(input && input.args)) {
      args = input.args.map((a) => String(a ?? ''));
    } else {
      try {
        args = parseArgsString(input && input.argsText ? input.argsText : '');
      } catch (err) {
        if (err && err.code === 'UNCLOSED_QUOTE') {
          return { ok: false, errorKey: 'errCustomArgsUnclosedQuote' };
        }
        throw err;
      }
    }

    return {
      ok: true,
      payload: {
        name,
        bundleId,
        path: appPath,
        args,
      },
    };
  }

  function normalizeExpectedOrigin(raw) {
    if (typeof raw !== 'string') return '';
    const trimmed = raw.trim();
    if (!trimmed || trimmed === 'null' || trimmed === '*') return '';
    return trimmed;
  }

  function resolveExpectedOrigin(targetWin, options) {
    const explicit = normalizeExpectedOrigin(options && options.expectedOrigin);
    if (explicit) return explicit;
    try {
      const ancestors = targetWin && targetWin.location && targetWin.location.ancestorOrigins;
      if (ancestors && ancestors.length > 0) {
        const fromAncestor = normalizeExpectedOrigin(ancestors[0]);
        if (fromAncestor) return fromAncestor;
      }
    } catch {
      // Ignore cross-origin location access errors.
    }
    try {
      const ref = targetWin && targetWin.document && targetWin.document.referrer;
      if (typeof ref === 'string' && ref.trim()) {
        const parsed = new URL(ref);
        const fromRef = normalizeExpectedOrigin(parsed.origin);
        if (fromRef) return fromRef;
      }
    } catch {
      // Ignore invalid referrer URLs.
    }
    return '';
  }

  function createBridgeClient(win, parentWin, options) {
    const targetWin = win || (typeof window !== 'undefined' ? window : null);
    const targetParent = parentWin || (targetWin ? targetWin.parent : null);
    const expectedOrigin = resolveExpectedOrigin(targetWin, options);
    let seq = 0;
    const pending = new Map();
    const eventListeners = new Map();

    function emitEvent(eventName, data) {
      const set = eventListeners.get(eventName);
      if (!set) return;
      for (const fn of set) {
        try {
          fn(data);
        } catch {
          // Keep bridge alive even if a listener throws.
        }
      }
    }

    function onMessage(e) {
      if (!e || typeof e !== 'object') return;
      if (targetParent && e.source !== targetParent) return;
      if (expectedOrigin && e.origin !== expectedOrigin) return;
      const msg = e.data;
      if (!msg || typeof msg !== 'object') return;
      if (msg.type === 'reims:rpc-result' && typeof msg.id === 'string') {
        const entry = pending.get(msg.id);
        if (!entry) return;
        pending.delete(msg.id);
        if (msg.ok) {
          entry.resolve(msg.result);
        } else {
          const err = new Error(typeof msg.error === 'string' && msg.error ? msg.error : 'RPC failed');
          err.detail = msg.errorDetail || '';
          entry.reject(err);
        }
        return;
      }
      if (msg.type === 'reims:event' && typeof msg.event === 'string') {
        emitEvent(msg.event, msg.data);
        return;
      }
      if (msg.type === 'reims:theme') {
        emitEvent('theme.changed', {
          appearance: msg.appearance,
          tokens: msg.tokens,
          locale: msg.locale,
          dir: msg.dir,
          messages: msg.messages,
        });
        if (msg.locale || msg.dir || msg.messages) {
          emitEvent('locale.changed', {
            locale: msg.locale,
            dir: msg.dir,
            messages: msg.messages,
          });
        }
        return;
      }
      if (msg.type === 'reims:i18n') {
        if (msg.locale || msg.dir || msg.messages) {
          emitEvent('locale.changed', {
            locale: msg.locale,
            dir: msg.dir,
            messages: msg.messages,
          });
        }
      }
    }

    if (targetWin && typeof targetWin.addEventListener === 'function') {
      targetWin.addEventListener('message', onMessage);
    }

    return {
      call(method, params) {
        const id = `coh-rpc-${++seq}`;
        return new Promise((resolve, reject) => {
          pending.set(id, { resolve, reject });
          if (!targetParent || typeof targetParent.postMessage !== 'function') {
            pending.delete(id);
            reject(new Error('Host bridge is unavailable'));
            return;
          }
          targetParent.postMessage({
            type: 'reims:rpc',
            id,
            method,
            params: params && typeof params === 'object' ? params : {},
          }, '*');
        });
      },
      on(eventName, fn) {
        if (!eventListeners.has(eventName)) {
          eventListeners.set(eventName, new Set());
        }
        eventListeners.get(eventName).add(fn);
        return () => {
          const set = eventListeners.get(eventName);
          if (set) set.delete(fn);
        };
      },
      destroy() {
        if (targetWin && typeof targetWin.removeEventListener === 'function') {
          targetWin.removeEventListener('message', onMessage);
        }
        for (const entry of pending.values()) {
          entry.reject(new Error('Bridge closed'));
        }
        pending.clear();
        eventListeners.clear();
      },
    };
  }

  function applyThemeToDocument(doc, appearance, tokens) {
    if (!doc || !doc.documentElement) return;
    if (appearance === 'dark' || appearance === 'light') {
      doc.documentElement.dataset.theme = appearance;
    }
    if (tokens && typeof tokens === 'object' && doc.documentElement.style && typeof doc.documentElement.style.setProperty === 'function') {
      for (const [k, v] of Object.entries(tokens)) {
        if (typeof k === 'string' && k.startsWith('--') && typeof v === 'string' && v.trim()) {
          doc.documentElement.style.setProperty(k, v.trim());
        }
      }
    }
  }

  function createPanelController(options) {
    const bridge = options.bridge;
    const doc = options.doc || null;
    const win = options.win || (typeof window !== 'undefined' ? window : null);
    const pollIntervalMs = typeof options.pollIntervalMs === 'number' ? options.pollIntervalMs : 5000;
    const keepAliveIntervalMs = typeof options.keepAliveIntervalMs === 'number' ? options.keepAliveIntervalMs : 60000;
    const listeners = new Set();

    const state = {
      locale: 'zh-CN',
      dir: 'ltr',
      appearance: 'light',
      visible: true,
      helloInfo: null,

      loading: true,
      refreshing: false,
      error: '',
      feedback: '',
      copyFallback: false,
      copiedInstall: false,
      typingInstall: false,
      installExpanded: true,
      installToggledByUser: false,

      connected: false,
      agent: null,
      expectedAgentVersion: '',
      dismissedAgentUpdateVersion: '',
      lastDropNotice: null,
      dismissedDropNoticeTs: 0,
      gateway: {
        port: 0,
        hostForGuest: '10.0.2.2',
        tokenMasked: '',
        installCommand: '',
        connectedSince: '',
      },
      vms: [],
      selectedVm: '',
      pinnedBundleIds: [],
      customApps: [],
      openWindowIds: [],
      preferences: Object.assign({}, DEFAULT_PREFERENCES),

      apps: [],
      windows: [],
      activePid: 0,

      menuBarPid: 0,
      menuBarAppName: '',
      menuBarMenus: [],
      menuBarLoading: false,
      menuBarPressing: false,
      menuBarOpenIndex: -1,
      menuBarLoadedPid: -1,

      activeTab: 'apps',
      searchQuery: '',
      customFormOpen: false,
      customForm: {
        name: '',
        bundleId: '',
        path: '',
        argsText: '',
        errorKey: '',
        saving: false,
      },

      requestingPermissions: false,
      stageManagerDismissed: false,
      launchingKey: '',
      shortcutBusyKey: '',
      busyWindowIds: new Set(),
      savingSettings: false,
      settingsSaved: false,
    };

    let pollTimer = null;
    let keepAliveTimer = null;
    let copyResetTimer = null;
    let destroyed = false;
    let lastFailedAction = null;
    const unsubs = [];

    // Request generation counters prevent stale polls/snapshots and out-of-order
    // writes from rolling back newer updates (#16, #11).
    let pinnedGen = 0;
    let customAppsGen = 0;
    let appsListGen = 0;
    let windowsGen = 0;
    let prefsGen = 0;
    let pinnedWriteGen = 0;
    let pinnedAppliedGen = 0;
    let customAppsWriteGen = 0;
    let customAppsAppliedGen = 0;
    let windowsWriteGen = 0;
    let windowsAppliedGen = 0;
    let prefsWriteGen = 0;
    let statusSeq = 0;
    let windowsListSeq = 0;
    let menuBarSeq = 0;

    function t(key, vars) {
      return translate(state.locale, key, vars);
    }

    function notify() {
      render();
      for (const fn of listeners) {
        try {
          fn(state);
        } catch {
          // Ignore subscriber errors.
        }
      }
    }

    function stopPolling() {
      if (pollTimer !== null) {
        clearInterval(pollTimer);
        pollTimer = null;
      }
    }

    function stopKeepAlive() {
      if (keepAliveTimer !== null) {
        clearInterval(keepAliveTimer);
        keepAliveTimer = null;
      }
    }

    async function runKeepAliveTick() {
      if (destroyed || state.visible || state.openWindowIds.length === 0) {
        syncPolling();
        return;
      }
      try {
        await refreshStatus();
        if (!destroyed) {
          notify();
        }
      } catch {
        // Keep-alive is best-effort; avoid interrupting background state on transient errors.
      } finally {
        if (!destroyed) {
          syncPolling();
        }
      }
    }

    function syncPolling() {
      if (destroyed) {
        stopPolling();
        stopKeepAlive();
        return;
      }
      if (state.visible) {
        stopKeepAlive();
        if (pollIntervalMs > 0 && pollTimer === null) {
          pollTimer = setInterval(() => {
            void refreshAll({ silent: true, refreshGuest: false });
          }, pollIntervalMs);
        } else if (pollIntervalMs <= 0) {
          stopPolling();
        }
      } else {
        stopPolling();
        if (state.openWindowIds.length > 0 && keepAliveIntervalMs > 0) {
          if (keepAliveTimer === null) {
            keepAliveTimer = setInterval(() => {
              void runKeepAliveTick();
            }, keepAliveIntervalMs);
          }
        } else {
          stopKeepAlive();
        }
      }
    }

    function startPolling() {
      stopPolling();
      stopKeepAlive();
      syncPolling();
    }

    function setError(err, retryFn) {
      state.error = err && err.message ? err.message : String(err || 'Unknown error');
      lastFailedAction = typeof retryFn === 'function' ? retryFn : null;
    }

    function clearError() {
      state.error = '';
      lastFailedAction = null;
      notify();
    }

    function setFeedback(text) {
      state.feedback = text || '';
    }

    function clearFeedback() {
      state.feedback = '';
      notify();
    }

    function dismissStageManager() {
      state.stageManagerDismissed = true;
      notify();
    }

    function dismissAgentUpdate() {
      if (state.expectedAgentVersion) {
        state.dismissedAgentUpdateVersion = state.expectedAgentVersion;
      }
      notify();
    }

    function dismissDropNotice() {
      if (state.lastDropNotice && state.lastDropNotice.ts > 0) {
        state.dismissedDropNoticeTs = state.lastDropNotice.ts;
      }
      notify();
    }

    function invokeCommand(command, args) {
      return bridge.call('command.invoke', {
        command,
        args: args && typeof args === 'object' ? args : {},
      });
    }

    function applyVms(rawVms) {
      state.vms = normalizeVms(rawVms);
      const running = getRunningVms(state.vms);
      if (running.length === 0) {
        state.selectedVm = '';
      } else if (!running.some((v) => v.vm === state.selectedVm)) {
        state.selectedVm = running[0].vm;
      }
    }

    function applyStatusSnapshot(res, gens) {
      const prevConnected = state.connected;
      const prevExpected = state.expectedAgentVersion;
      const nextConnected = Boolean(res && res.connected);
      const nextExpected = (res && typeof res.expectedAgentVersion === 'string')
        ? res.expectedAgentVersion.trim()
        : '';
      state.connected = nextConnected;
      state.agent = (res && res.agent && typeof res.agent === 'object') ? res.agent : null;
      state.expectedAgentVersion = nextExpected;
      const agentVer = (state.agent && typeof state.agent.agentVersion === 'string')
        ? state.agent.agentVersion.trim()
        : '';
      if (
        nextExpected !== prevExpected
        || !nextConnected
        || !agentVer
        || !nextExpected
        || !isVersionOlder(agentVer, nextExpected)
      ) {
        state.dismissedAgentUpdateVersion = '';
      }
      if (res && res.lastDropNotice && typeof res.lastDropNotice === 'object') {
        const ts = Number(res.lastDropNotice.ts) || 0;
        const code = typeof res.lastDropNotice.code === 'string' ? res.lastDropNotice.code.trim() : '';
        const message = typeof res.lastDropNotice.message === 'string' ? res.lastDropNotice.message.trim() : '';
        const skippedCount = Number(res.lastDropNotice.skippedCount) || 0;
        state.lastDropNotice = ts > 0 ? { code, message, skippedCount, ts } : null;
      } else {
        state.lastDropNotice = null;
      }
      if (!nextConnected || !(state.agent && state.agent.stageManagerEnabled)) {
        state.stageManagerDismissed = false;
      }
      state.gateway = Object.assign({
        port: 0,
        hostForGuest: '10.0.2.2',
        tokenMasked: '',
        installCommand: '',
        connectedSince: '',
      }, (res && res.gateway && typeof res.gateway === 'object') ? res.gateway : {});
      if (Array.isArray(res && res.vms)) {
        applyVms(res.vms);
      }
      if (!gens || gens.pinnedGen === pinnedGen) {
        if (Array.isArray(res && res.pinnedBundleIds)) {
          state.pinnedBundleIds = res.pinnedBundleIds.slice();
        }
      }
      if (!gens || gens.customAppsGen === customAppsGen) {
        if (Array.isArray(res && res.customApps)) {
          state.customApps = res.customApps.slice();
        }
      }
      if (!gens || gens.windowsGen === windowsGen) {
        if (Array.isArray(res && res.openWindowIds)) {
          state.openWindowIds = res.openWindowIds.slice();
        }
      }
      if (!gens || gens.prefsGen === prefsGen) {
        if (res && res.preferences) {
          state.preferences = normalizePreferences(res.preferences);
        }
      }

      if (!state.installToggledByUser || prevConnected !== nextConnected) {
        state.installExpanded = !nextConnected;
        if (prevConnected !== nextConnected) {
          state.installToggledByUser = false;
        }
      }
      syncPolling();
    }

    async function refreshStatus() {
      const reqStatusSeq = ++statusSeq;
      const gens = { pinnedGen, customAppsGen, windowsGen, prefsGen };
      const res = await invokeCommand('status', {});
      if (destroyed || reqStatusSeq !== statusSeq) return null;
      applyStatusSnapshot(res, gens);
      return res;
    }

    async function refreshApps(opts) {
      const refresh = Boolean(opts && opts.refresh);
      const reqAppsListGen = ++appsListGen;
      const reqPinnedGen = pinnedGen;
      const reqCustomAppsGen = customAppsGen;
      try {
        const res = await invokeCommand('apps-list', { refresh });
        if (destroyed) return null;
        if (reqAppsListGen !== appsListGen) {
          return res;
        }
        if (res && typeof res.connected === 'boolean') {
          state.connected = res.connected;
        }
        if (Array.isArray(res && res.apps)) {
          state.apps = res.apps.slice();
        }
        if (reqPinnedGen === pinnedGen && Array.isArray(res && res.pinnedBundleIds)) {
          state.pinnedBundleIds = res.pinnedBundleIds.slice();
        }
        if (reqCustomAppsGen === customAppsGen && Array.isArray(res && res.customApps)) {
          state.customApps = res.customApps.slice();
        }
        state.error = '';
        notify();
        return res;
      } catch (err) {
        if (destroyed) return null;
        setError(err, () => refreshApps(opts));
        notify();
        return null;
      }
    }

    async function refreshWindows(opts) {
      const refresh = Boolean(opts && opts.refresh);
      const reqWindowsListSeq = ++windowsListSeq;
      const reqWindowsGen = windowsGen;
      try {
        const res = await invokeCommand('windows-list', { refresh });
        if (destroyed) return null;
        if (reqWindowsListSeq !== windowsListSeq || reqWindowsGen !== windowsGen) {
          return res;
        }
        if (res && typeof res.connected === 'boolean') {
          state.connected = res.connected;
        }
        const prevActivePid = state.activePid;
        if (typeof (res && res.activePid) === 'number') {
          state.activePid = res.activePid;
        }
        if (Array.isArray(res && res.windows)) {
          state.windows = res.windows.slice();
        }
        if (Array.isArray(res && res.openWindowIds)) {
          state.openWindowIds = res.openWindowIds.slice();
        }
        state.error = '';
        syncPolling();
        notify();
        if (
          state.activeTab === 'windows'
          && state.connected
          && filterNormalWindows(state.windows).length > 0
          && (state.activePid !== prevActivePid || (state.menuBarLoadedPid === -1 && !state.menuBarLoading))
        ) {
          void refreshMenuBar({ pid: state.activePid || 0, silent: true });
        }
        return res;
      } catch (err) {
        if (destroyed) return null;
        setError(err, () => refreshWindows(opts));
        notify();
        return null;
      }
    }

    async function refreshAll(opts) {
      const silent = Boolean(opts && opts.silent);
      const refreshGuest = Boolean(opts && opts.refreshGuest);
      if (!silent) {
        state.refreshing = true;
        state.error = '';
        notify();
      }
      try {
        const statusRes = await refreshStatus();
        if (destroyed) return;
        if (state.connected) {
          const reqAppsListGen = ++appsListGen;
          const reqPinnedGen = pinnedGen;
          const reqCustomAppsGen = customAppsGen;
          const reqWindowsListSeq = ++windowsListSeq;
          const reqWindowsGen = windowsGen;
          const [appsRes, winRes] = await Promise.all([
            invokeCommand('apps-list', { refresh: refreshGuest }),
            invokeCommand('windows-list', { refresh: refreshGuest }),
          ]);
          if (destroyed) return;
          if (appsRes && reqAppsListGen === appsListGen) {
            if (Array.isArray(appsRes.apps)) state.apps = appsRes.apps.slice();
            if (reqPinnedGen === pinnedGen && Array.isArray(appsRes.pinnedBundleIds)) {
              state.pinnedBundleIds = appsRes.pinnedBundleIds.slice();
            }
            if (reqCustomAppsGen === customAppsGen && Array.isArray(appsRes.customApps)) {
              state.customApps = appsRes.customApps.slice();
            }
          }
          if (winRes && reqWindowsListSeq === windowsListSeq && reqWindowsGen === windowsGen) {
            const prevActivePid = state.activePid;
            if (typeof winRes.activePid === 'number') state.activePid = winRes.activePid;
            if (Array.isArray(winRes.windows)) state.windows = winRes.windows.slice();
            if (Array.isArray(winRes.openWindowIds)) state.openWindowIds = winRes.openWindowIds.slice();
            if (
              state.activeTab === 'windows'
              && state.connected
              && filterNormalWindows(state.windows).length > 0
              && (state.activePid !== prevActivePid || (state.menuBarLoadedPid === -1 && !state.menuBarLoading))
            ) {
              void refreshMenuBar({ pid: state.activePid || 0, silent: true });
            }
          }
        } else if (statusRes) {
          state.apps = [];
          state.windows = [];
          state.menuBarPid = 0;
          state.menuBarAppName = '';
          state.menuBarMenus = [];
          state.menuBarOpenIndex = -1;
          state.menuBarLoadedPid = -1;
        }
        state.error = '';
        syncPolling();
      } catch (err) {
        if (destroyed) return;
        setError(err, () => refreshAll(opts));
      } finally {
        if (!destroyed) {
          state.loading = false;
          state.refreshing = false;
          notify();
        }
      }
    }

    async function retryLastAction() {
      const fn = lastFailedAction || (() => refreshAll({ refreshGuest: false }));
      state.error = '';
      notify();
      await fn();
    }

    async function requestPermissions() {
      if (state.requestingPermissions) return null;
      state.requestingPermissions = true;
      state.error = '';
      notify();
      try {
        const res = await invokeCommand('permissions-request', {});
        if (destroyed) return null;
        setFeedback(t('permissionsRequested'));
        return res;
      } catch (err) {
        if (destroyed) return null;
        setError(err, () => requestPermissions());
        return null;
      } finally {
        if (!destroyed) {
          state.requestingPermissions = false;
          notify();
        }
      }
    }

    async function copyInstallCommand() {
      const cmd = String(state.gateway && state.gateway.installCommand ? state.gateway.installCommand : '').trim();
      if (!cmd) return { ok: false, fallback: false };
      state.copyFallback = false;
      try {
        await bridge.call('ui.copy', { text: cmd });
        if (destroyed) return { ok: true, fallback: false };
        state.copiedInstall = true;
        if (copyResetTimer !== null) {
          clearTimeout(copyResetTimer);
          copyResetTimer = null;
        }
        copyResetTimer = setTimeout(() => {
          copyResetTimer = null;
          if (!destroyed && state.copiedInstall) {
            state.copiedInstall = false;
            notify();
          }
        }, 2000);
        if (copyResetTimer && typeof copyResetTimer.unref === 'function') {
          copyResetTimer.unref();
        }
        setFeedback(t('copiedInstallCmd'));
        notify();
        return { ok: true, fallback: false };
      } catch {
        if (destroyed) return { ok: false, fallback: true };
        state.copiedInstall = false;
        state.copyFallback = true;
        if (doc && win && typeof win.getSelection === 'function' && typeof doc.createRange === 'function') {
          const codeEl = doc.getElementById('install-command-code');
          if (codeEl) {
            try {
              const range = doc.createRange();
              range.selectNodeContents(codeEl);
              const sel = win.getSelection();
              if (sel) {
                sel.removeAllRanges();
                sel.addRange(range);
              }
            } catch {
              // Selection fallback is best-effort.
            }
          }
        }
        notify();
        return { ok: false, fallback: true };
      }
    }

    async function refreshVms() {
      try {
        const res = await invokeCommand('vms-list', {});
        if (destroyed) return null;
        if (Array.isArray(res && res.vms)) {
          applyVms(res.vms);
        }
        notify();
        return res;
      } catch (err) {
        if (destroyed) return null;
        setError(err, () => refreshVms());
        notify();
        return null;
      }
    }

    function setSelectedVm(vm) {
      state.selectedVm = String(vm || '');
      notify();
    }

    async function typeInstallCommand(explicitVm) {
      if (state.typingInstall) return null;
      const cmd = String(state.gateway && state.gateway.installCommand ? state.gateway.installCommand : '').trim();
      if (!cmd) return null;

      const running = getRunningVms(state.vms);
      const targetId = (typeof explicitVm === 'string' && explicitVm.trim())
        ? explicitVm.trim()
        : (state.selectedVm || (running[0] ? running[0].vm : ''));
      const targetVm = running.find((v) => v.vm === targetId)
        || state.vms.find((v) => v.vm === targetId)
        || null;
      const vmDisplayName = (targetVm && (targetVm.name || targetVm.vm)) || targetId || 'macOS';

      if (!targetId) {
        setError(new Error(t('typeInstallNoRunningVm')));
        notify();
        return null;
      }

      state.typingInstall = true;
      state.error = '';
      notify();
      try {
        const res = await invokeCommand('install-type', { vm: targetId });
        if (destroyed) return null;
        const resolvedId = (res && typeof res.vm === 'string' && res.vm.trim()) ? res.vm.trim() : targetId;
        const resolvedVm = state.vms.find((v) => v.vm === resolvedId) || targetVm;
        const finalName = (resolvedVm && (resolvedVm.name || resolvedVm.vm)) || resolvedId || vmDisplayName;
        setFeedback(t('typeInstallSuccess', { name: finalName }));
        return res;
      } catch (err) {
        if (destroyed) return null;
        if (isVmAccessDisabledError(err)) {
          setError(new Error(t('typeInstallUnauthorized', { name: vmDisplayName })), () => typeInstallCommand(targetId));
        } else if (isNoRunningVmError(err)) {
          setError(new Error(t('typeInstallNoRunningVm')), () => typeInstallCommand(targetId));
        } else {
          setError(err, () => typeInstallCommand(targetId));
        }
        return null;
      } finally {
        if (!destroyed) {
          state.typingInstall = false;
          notify();
        }
      }
    }

    function setActiveTab(tab) {
      if (tab !== 'apps' && tab !== 'windows' && tab !== 'settings') return;
      state.activeTab = tab;
      notify();
      if (tab === 'windows' && state.connected && filterNormalWindows(state.windows).length > 0) {
        void refreshMenuBar({ pid: state.activePid || 0, silent: true });
      }
    }

    async function refreshMenuBar(opts) {
      if (!state.connected) {
        state.menuBarPid = 0;
        state.menuBarAppName = '';
        state.menuBarMenus = [];
        state.menuBarOpenIndex = -1;
        state.menuBarLoadedPid = -1;
        notify();
        return null;
      }
      const silent = Boolean(opts && opts.silent);
      const targetPid = (opts && typeof opts.pid === 'number') ? opts.pid : (state.activePid || 0);
      const reqSeq = ++menuBarSeq;
      state.menuBarLoading = true;
      if (!silent) {
        state.error = '';
      }
      notify();
      try {
        const res = await invokeCommand('menu-bar-list', { pid: targetPid });
        if (destroyed || reqSeq !== menuBarSeq) return null;
        if (res && typeof res === 'object') {
          state.menuBarPid = typeof res.pid === 'number' ? res.pid : targetPid;
          state.menuBarAppName = typeof res.appName === 'string' ? res.appName.trim() : '';
          state.menuBarMenus = Array.isArray(res.menus) ? res.menus.slice() : [];
          state.menuBarLoadedPid = state.menuBarPid || targetPid;
          if (state.menuBarOpenIndex >= state.menuBarMenus.length) {
            state.menuBarOpenIndex = -1;
          }
        }
        return res;
      } catch (err) {
        if (destroyed || reqSeq !== menuBarSeq) return null;
        if (!silent) {
          setError(err, () => refreshMenuBar(opts));
        }
        return null;
      } finally {
        if (!destroyed && reqSeq === menuBarSeq) {
          state.menuBarLoading = false;
          notify();
        }
      }
    }

    function toggleMenuBarMenu(index) {
      if (typeof index !== 'number' || index < 0 || index >= state.menuBarMenus.length) {
        state.menuBarOpenIndex = -1;
      } else if (state.menuBarOpenIndex === index) {
        state.menuBarOpenIndex = -1;
      } else {
        state.menuBarOpenIndex = index;
      }
      notify();
    }

    async function pressMenuBarItem(item) {
      if (!item || typeof item !== 'object') return null;
      if (item.enabled === false) return null;
      if (!Array.isArray(item.path) || item.path.length === 0) return null;
      if (state.menuBarPressing) return null;

      const pid = state.menuBarPid || state.activePid || 0;
      const path = item.path.slice();
      const label = String(item.title || path[path.length - 1] || '');
      state.menuBarPressing = true;
      state.error = '';
      notify();
      try {
        const res = await invokeCommand('menu-bar-press', { pid, path });
        if (destroyed) return null;
        state.menuBarOpenIndex = -1;
        setFeedback(t('menuBarPressedFeedback', { title: label }));
        return res;
      } catch (err) {
        if (destroyed) return null;
        setError(err, () => pressMenuBarItem(item));
        return null;
      } finally {
        if (!destroyed) {
          state.menuBarPressing = false;
          notify();
        }
      }
    }

    function setSearchQuery(query) {
      state.searchQuery = String(query ?? '');
      notify();
    }

    function setCustomFormOpen(open) {
      state.customFormOpen = Boolean(open);
      if (!state.customFormOpen) {
        state.customForm.errorKey = '';
      }
      notify();
    }

    function setCustomFormField(field, value) {
      if (!Object.prototype.hasOwnProperty.call(state.customForm, field)) return;
      state.customForm[field] = String(value ?? '');
      state.customForm.errorKey = '';
      notify();
    }

    async function saveCustomApp(input) {
      const source = input || state.customForm;
      const check = validateCustomAppInput(source);
      if (!check.ok) {
        state.customForm.errorKey = check.errorKey;
        notify();
        return null;
      }

      state.customForm.saving = true;
      state.customForm.errorKey = '';
      state.error = '';
      notify();
      customAppsGen += 1;
      const myWriteGen = ++customAppsWriteGen;
      try {
        const res = await invokeCommand('apps-custom-save', check.payload);
        if (destroyed) return null;
        if (myWriteGen > customAppsAppliedGen && Array.isArray(res && res.customApps)) {
          customAppsAppliedGen = myWriteGen;
          customAppsGen += 1;
          state.customApps = res.customApps.slice();
        }
        setFeedback(t('customAppSaved', { name: check.payload.name }));
        state.customForm = {
          name: '',
          bundleId: '',
          path: '',
          argsText: '',
          errorKey: '',
          saving: false,
        };
        state.customFormOpen = false;
        notify();
        return res;
      } catch (err) {
        if (destroyed) return null;
        state.customForm.saving = false;
        setError(err, () => saveCustomApp(source));
        notify();
        return null;
      }
    }

    async function deleteCustomApp(id, name) {
      if (!id) return null;
      state.error = '';
      customAppsGen += 1;
      const myWriteGen = ++customAppsWriteGen;
      try {
        const res = await invokeCommand('apps-custom-delete', { id });
        if (destroyed) return null;
        if (myWriteGen > customAppsAppliedGen && Array.isArray(res && res.customApps)) {
          customAppsAppliedGen = myWriteGen;
          customAppsGen += 1;
          state.customApps = res.customApps.slice();
        }
        setFeedback(t('customAppDeleted', { name: name || id }));
        notify();
        return res;
      } catch (err) {
        if (destroyed) return null;
        setError(err, () => deleteCustomApp(id, name));
        notify();
        return null;
      }
    }

    async function togglePinApp(bundleId, nextPinned) {
      if (!bundleId) return null;
      const pinned = nextPinned !== undefined
        ? Boolean(nextPinned)
        : !state.pinnedBundleIds.includes(bundleId);
      state.error = '';
      pinnedGen += 1;
      const myWriteGen = ++pinnedWriteGen;
      try {
        const res = await invokeCommand('apps-pin', { bundleId, pinned });
        if (destroyed) return null;
        if (myWriteGen > pinnedAppliedGen && Array.isArray(res && res.pinnedBundleIds)) {
          pinnedAppliedGen = myWriteGen;
          pinnedGen += 1;
          state.pinnedBundleIds = res.pinnedBundleIds.slice();
        }
        notify();
        return res;
      } catch (err) {
        if (destroyed) return null;
        setError(err, () => togglePinApp(bundleId, pinned));
        notify();
        return null;
      }
    }

    async function launchApp(app) {
      if (!app || typeof app !== 'object') return null;
      const key = app.id || app.bundleId || app.path || app.name || 'app';
      state.launchingKey = key;
      state.error = '';
      notify();
      const args = { autoPopOut: true };
      if (app.bundleId) args.bundleId = app.bundleId;
      if (app.path) args.path = app.path;
      if (Array.isArray(app.args) && app.args.length > 0) args.args = app.args;

      try {
        const res = await invokeCommand('apps-launch', args);
        if (destroyed) return null;
        if (!state.error) {
          lastFailedAction = null;
        }
        const appName = app.name || app.bundleId || app.path || '';
        if (res && res.poppedWindowId) {
          setFeedback(t('appLaunchedWithWindow', { name: appName, id: res.poppedWindowId }));
        } else if (res && typeof res.popOutError === 'string' && res.popOutError.trim()) {
          setFeedback(t('appLaunchedPopOutFailed', { name: appName, reason: res.popOutError.trim() }));
        } else {
          const reason = res && (res.reason || res.message || res.popOutReason);
          if (typeof reason === 'string' && reason.trim()) {
            setFeedback(t('appLaunchedNoWindowReason', { name: appName, reason: reason.trim() }));
          } else {
            setFeedback(t('appLaunchedNoWindow', { name: appName }));
          }
        }
        state.launchingKey = '';
        notify();
        if (state.connected) {
          void refreshWindows({ refresh: true });
        }
        return res;
      } catch (err) {
        if (destroyed) return null;
        state.launchingKey = '';
        setError(err, () => launchApp(app));
        notify();
        return null;
      }
    }

    async function createDesktopShortcut(app) {
      if (!app || typeof app !== 'object') return null;
      const key = app.id || app.bundleId || app.path || app.name || 'app';
      if (state.shortcutBusyKey === key) return null;
      state.shortcutBusyKey = key;
      state.error = '';
      notify();
      const payload = {
        name: app.name || '',
        bundleId: app.bundleId || '',
        path: app.path || '',
        args: Array.isArray(app.args) ? app.args : [],
      };

      try {
        const res = await invokeCommand('apps-shortcut', payload);
        if (destroyed) return null;
        if (!state.error) {
          lastFailedAction = null;
        }
        const appName = app.name || app.bundleId || app.path || '';
        const shortcutPath = res && typeof res.path === 'string' ? res.path.trim() : '';
        if (shortcutPath) {
          setFeedback(t('desktopShortcutCreated', { name: appName, path: shortcutPath }));
        } else {
          setFeedback(t('desktopShortcutCreatedNoPath', { name: appName }));
        }
        return res;
      } catch (err) {
        if (destroyed) return null;
        setError(err, () => createDesktopShortcut(app));
        return null;
      } finally {
        if (!destroyed) {
          state.shortcutBusyKey = '';
          notify();
        }
      }
    }

    async function openWindow(winItem) {
      if (!winItem || typeof winItem.id !== 'number') return null;
      const windowId = winItem.id;
      state.busyWindowIds.add(windowId);
      state.error = '';
      notify();
      windowsGen += 1;
      const myWriteGen = ++windowsWriteGen;
      try {
        const res = await invokeCommand('windows-open', {
          windowId,
          pid: winItem.pid,
        });
        if (destroyed) return null;
        if (myWriteGen > windowsAppliedGen && Array.isArray(res && res.openWindowIds)) {
          windowsAppliedGen = myWriteGen;
          windowsGen += 1;
          state.openWindowIds = res.openWindowIds.slice();
        }
        syncPolling();
        setFeedback(t('windowOpenedFeedback', { title: winItem.title || winItem.appName || `#${windowId}` }));
        return res;
      } catch (err) {
        if (destroyed) return null;
        setError(err, () => openWindow(winItem));
        return null;
      } finally {
        if (!destroyed) {
          state.busyWindowIds.delete(windowId);
          notify();
        }
      }
    }

    async function closeWindow(winItem, closeInGuest) {
      if (!winItem || typeof winItem.id !== 'number') return null;
      const windowId = winItem.id;
      const inGuest = Boolean(closeInGuest);
      const title = winItem.title || winItem.appName || `#${windowId}`;
      state.busyWindowIds.add(windowId);
      state.error = '';
      notify();
      windowsGen += 1;
      const myWriteGen = ++windowsWriteGen;
      try {
        const res = await invokeCommand('windows-close', {
          windowId,
          closeInGuest: inGuest,
        });
        if (destroyed) return null;
        if (res && res.closed === false) {
          const reason = (inGuest && isWindowStillOpenError(res))
            ? t('windowCloseStillOpen', { title })
            : (res.message || res.error || t('windowCloseFailed', { title }));
          setError(new Error(reason), () => closeWindow(winItem, inGuest));
          return null;
        }
        if (myWriteGen > windowsAppliedGen && Array.isArray(res && res.openWindowIds)) {
          windowsAppliedGen = myWriteGen;
          windowsGen += 1;
          state.openWindowIds = res.openWindowIds.slice();
        }
        syncPolling();
        setFeedback(t(inGuest ? 'windowClosedFeedback' : 'windowRetractedFeedback', { title }));
        if (inGuest) {
          state.windows = state.windows.filter((w) => w.id !== windowId);
        }
        return res;
      } catch (err) {
        if (destroyed) return null;
        const displayErr = (inGuest && isWindowStillOpenError(err))
          ? new Error(t('windowCloseStillOpen', { title }))
          : err;
        setError(displayErr, () => closeWindow(winItem, inGuest));
        return null;
      } finally {
        if (!destroyed) {
          state.busyWindowIds.delete(windowId);
          notify();
        }
      }
    }

    async function updateSettings(patch) {
      if (!patch || typeof patch !== 'object') return null;
      const prev = Object.assign({}, state.preferences);
      const next = normalizePreferences(Object.assign({}, prev, patch));
      prefsGen += 1;
      const myWriteGen = ++prefsWriteGen;
      state.preferences = next;
      state.savingSettings = true;
      state.settingsSaved = false;
      state.error = '';
      notify();
      try {
        const res = await invokeCommand('settings-update', patch);
        if (destroyed) return null;
        prefsGen += 1;
        if (myWriteGen === prefsWriteGen) {
          if (res && res.preferences) {
            state.preferences = normalizePreferences(res.preferences);
          }
          state.savingSettings = false;
          state.settingsSaved = true;
        }
        notify();
        return res;
      } catch (err) {
        if (destroyed) return null;
        if (myWriteGen === prefsWriteGen) {
          state.preferences = prev;
          state.savingSettings = false;
          state.settingsSaved = false;
        }
        setError(err, () => updateSettings(patch));
        notify();
        return null;
      }
    }

    async function init() {
      unsubs.push(bridge.on('theme.changed', (data) => {
        if (data && (data.appearance === 'dark' || data.appearance === 'light')) {
          state.appearance = data.appearance;
        }
        applyThemeToDocument(doc, state.appearance, data && data.tokens);
        notify();
      }));

      unsubs.push(bridge.on('locale.changed', (data) => {
        if (data && data.locale) {
          state.locale = normalizeLocale(data.locale);
        }
        if (data && (data.dir === 'rtl' || data.dir === 'ltr')) {
          state.dir = data.dir;
        }
        if (doc && doc.documentElement) {
          doc.documentElement.lang = state.locale;
          doc.documentElement.dir = state.dir;
        }
        notify();
      }));

      unsubs.push(bridge.on('view.visibilityChanged', (data) => {
        const nextVisible = data ? Boolean(data.visible) : true;
        state.visible = nextVisible;
        if (nextVisible) {
          void refreshAll({ silent: true, refreshGuest: false });
        }
        syncPolling();
      }));

      try {
        const hello = await bridge.call('hello', {});
        if (!destroyed && hello) {
          state.helloInfo = hello;
          if (hello.locale) {
            state.locale = normalizeLocale(hello.locale);
          }
          if (hello.dir === 'rtl' || hello.dir === 'ltr') {
            state.dir = hello.dir;
          }
          if (doc && doc.documentElement) {
            doc.documentElement.lang = state.locale;
            doc.documentElement.dir = state.dir;
          }
        }
      } catch {
        // Keep default zh-CN locale if hello fails.
      }

      try {
        await bridge.call('events.subscribe', {
          events: ['view.visibilityChanged'],
        });
      } catch {
        // Non-fatal: manual refresh and polling still work.
      }

      await refreshAll({ silent: false, refreshGuest: false });
      startPolling();
    }

    // --- DOM Helpers & Rendering ---

    function el(id) {
      return doc ? doc.getElementById(id) : null;
    }

    function setHidden(node, hidden) {
      if (!node || !node.classList) return;
      node.classList.toggle('is-hidden', Boolean(hidden));
    }

    function setText(node, text) {
      if (!node) return;
      node.textContent = text;
    }

    function applyStaticI18n() {
      if (!doc || typeof doc.querySelectorAll !== 'function') return;
      for (const node of doc.querySelectorAll('[data-i18n]')) {
        const key = node.dataset && node.dataset.i18n;
        if (key) {
          node.textContent = t(key);
        }
      }
      const searchInput = el('input-app-search');
      if (searchInput) searchInput.placeholder = t('searchPlaceholder');
      const nameInput = el('input-custom-name');
      if (nameInput) nameInput.placeholder = t('customFieldNamePlaceholder');
      const bundleInput = el('input-custom-bundle');
      if (bundleInput) bundleInput.placeholder = t('customFieldBundlePlaceholder');
      const pathInput = el('input-custom-path');
      if (pathInput) pathInput.placeholder = t('customFieldPathPlaceholder');
      const argsInput = el('input-custom-args');
      if (argsInput) argsInput.placeholder = t('customFieldArgsPlaceholder');
    }

    function createIconNode(iconPngBase64, label, fallbackKey) {
      const iconWrap = doc.createElement('div');
      iconWrap.className = 'coh-app-icon';
      const iconUrl = sanitizeIconDataUrl(iconPngBase64);
      if (iconUrl) {
        const img = doc.createElement('img');
        img.src = iconUrl;
        img.alt = label || '';
        iconWrap.appendChild(img);
      } else {
        iconWrap.textContent = getAppInitial(label, fallbackKey);
      }
      return iconWrap;
    }

    function buildAppIconIndex(apps) {
      const byBundleId = new Map();
      const byName = new Map();
      for (const app of Array.isArray(apps) ? apps : []) {
        if (!app || !app.iconPngBase64) continue;
        const bid = String(app.bundleId || '').trim().toLowerCase();
        if (bid && !byBundleId.has(bid)) byBundleId.set(bid, app.iconPngBase64);
        const name = String(app.name || '').trim().toLowerCase();
        if (name && !byName.has(name)) byName.set(name, app.iconPngBase64);
      }
      return { byBundleId, byName };
    }

    function resolveWindowIcon(winItem, iconIndex) {
      if (!iconIndex || !winItem) return '';
      const bid = String(winItem.bundleId || '').trim().toLowerCase();
      if (bid && iconIndex.byBundleId.has(bid)) return iconIndex.byBundleId.get(bid);
      const name = String(winItem.appName || '').trim().toLowerCase();
      if (name && iconIndex.byName.has(name)) return iconIndex.byName.get(name);
      return '';
    }

    function renderAppCard(item) {
      const card = doc.createElement('div');
      card.className = 'coh-app-card';
      card.dataset.appKind = item.kind;
      if (item.bundleId) card.dataset.bundleId = item.bundleId;
      if (item.id) card.dataset.customId = item.id;

      const top = doc.createElement('div');
      top.className = 'coh-app-top';

      top.appendChild(createIconNode(item.iconPngBase64, item.name, item.bundleId));

      const info = doc.createElement('div');
      info.className = 'coh-app-info';

      const nameRow = doc.createElement('div');
      nameRow.className = 'coh-app-name-row';
      const nameEl = doc.createElement('span');
      nameEl.className = 'coh-app-name';
      nameEl.textContent = item.name;
      nameRow.appendChild(nameEl);

      if (item.kind === 'custom') {
        const badge = doc.createElement('span');
        badge.className = 'coh-badge coh-badge-accent';
        badge.textContent = t('badgeCustom');
        nameRow.appendChild(badge);
      }
      info.appendChild(nameRow);

      const subEl = doc.createElement('div');
      subEl.className = 'coh-app-sub coh-mono';
      subEl.textContent = item.bundleId || item.path || '';
      info.appendChild(subEl);

      top.appendChild(info);

      if (item.kind === 'guest' && item.bundleId) {
        const pinBtn = doc.createElement('button');
        pinBtn.type = 'button';
        pinBtn.className = item.pinned ? 'coh-btn coh-btn-icon is-pinned' : 'coh-btn coh-btn-icon';
        pinBtn.title = t(item.pinned ? 'unpinApp' : 'pinApp');
        pinBtn.setAttribute('aria-label', pinBtn.title);
        pinBtn.textContent = item.pinned ? '★' : '☆';
        pinBtn.addEventListener('click', () => {
          void togglePinApp(item.bundleId, !item.pinned);
        });
        top.appendChild(pinBtn);
      } else if (item.kind === 'custom' && item.id) {
        const delBtn = doc.createElement('button');
        delBtn.type = 'button';
        delBtn.className = 'coh-btn coh-btn-danger-ghost coh-btn-sm';
        delBtn.title = t('deleteCustomApp');
        delBtn.setAttribute('aria-label', delBtn.title);
        delBtn.textContent = '×';
        delBtn.addEventListener('click', () => {
          void deleteCustomApp(item.id, item.name);
        });
        top.appendChild(delBtn);
      }

      card.appendChild(top);

      const footer = doc.createElement('div');
      footer.className = 'coh-app-footer';

      const launchKey = item.id || item.bundleId || item.path || item.name || 'app';
      const isLaunching = state.launchingKey === launchKey;
      const launchBtn = doc.createElement('button');
      launchBtn.type = 'button';
      launchBtn.className = 'coh-btn coh-btn-primary coh-btn-sm coh-app-launch-btn';
      launchBtn.disabled = !state.connected || isLaunching;
      launchBtn.textContent = isLaunching ? t('launchingApp') : t('launchAndPopOut');
      launchBtn.addEventListener('click', () => {
        void launchApp(item);
      });
      footer.appendChild(launchBtn);

      if (state.preferences.desktopShortcutsEnabled) {
        const isCreatingShortcut = state.shortcutBusyKey === launchKey;
        const shortcutBtn = doc.createElement('button');
        shortcutBtn.type = 'button';
        shortcutBtn.className = 'coh-btn coh-btn-sm coh-app-shortcut-btn';
        shortcutBtn.dataset.action = 'create-shortcut';
        shortcutBtn.disabled = isCreatingShortcut;
        shortcutBtn.textContent = isCreatingShortcut ? t('creatingDesktopShortcut') : t('createDesktopShortcut');
        shortcutBtn.addEventListener('click', () => {
          void createDesktopShortcut(item);
        });
        footer.appendChild(shortcutBtn);
      }

      card.appendChild(footer);
      return card;
    }

    function renderWindowRow(winItem, openSet, iconIndex) {
      const row = doc.createElement('div');
      row.className = 'coh-row';
      row.dataset.windowId = String(winItem.id);

      const isPopped = openSet.has(winItem.id);
      const isBusy = state.busyWindowIds.has(winItem.id);
      const appLabel = winItem.appName || winItem.bundleId || 'macOS';

      const lead = doc.createElement('div');
      lead.className = 'coh-win-lead';
      lead.appendChild(createIconNode(resolveWindowIcon(winItem, iconIndex), appLabel, winItem.bundleId));

      const info = doc.createElement('div');
      info.className = 'coh-row-info';

      const titleRow = doc.createElement('div');
      titleRow.className = 'coh-row-title';

      const appSpan = doc.createElement('span');
      appSpan.textContent = appLabel;
      titleRow.appendChild(appSpan);

      const badge = doc.createElement('span');
      badge.className = isPopped ? 'coh-badge coh-badge-ok' : 'coh-badge coh-badge-neutral';
      badge.textContent = t(isPopped ? 'windowPoppedBadge' : 'windowNotPoppedBadge');
      titleRow.appendChild(badge);
      info.appendChild(titleRow);

      const desc = doc.createElement('div');
      desc.className = 'coh-row-desc';
      desc.textContent = winItem.title || t('untitledWindow');
      info.appendChild(desc);

      const meta = doc.createElement('div');
      meta.className = 'coh-win-meta coh-mono';
      const w = Math.round(Number(winItem.width) || 0);
      const h = Math.round(Number(winItem.height) || 0);
      meta.textContent = `${w} × ${h} · ID ${winItem.id}`;
      info.appendChild(meta);

      lead.appendChild(info);
      row.appendChild(lead);

      const ctrl = doc.createElement('div');
      ctrl.className = 'coh-row-ctrl coh-hstack';

      if (isPopped) {
        const retractBtn = doc.createElement('button');
        retractBtn.type = 'button';
        retractBtn.className = 'coh-btn coh-btn-sm';
        retractBtn.disabled = isBusy;
        retractBtn.textContent = t('retractWindow');
        retractBtn.addEventListener('click', () => {
          void closeWindow(winItem, false);
        });
        ctrl.appendChild(retractBtn);
      } else {
        const openBtn = doc.createElement('button');
        openBtn.type = 'button';
        openBtn.className = 'coh-btn coh-btn-primary coh-btn-sm';
        openBtn.disabled = isBusy;
        openBtn.textContent = t('popOutWindow');
        openBtn.addEventListener('click', () => {
          void openWindow(winItem);
        });
        ctrl.appendChild(openBtn);
      }

      const closeGuestBtn = doc.createElement('button');
      closeGuestBtn.type = 'button';
      closeGuestBtn.className = 'coh-btn coh-btn-danger-ghost coh-btn-sm';
      closeGuestBtn.disabled = isBusy;
      closeGuestBtn.textContent = t('closeGuestWindow');
      closeGuestBtn.addEventListener('click', () => {
        void closeWindow(winItem, true);
      });
      ctrl.appendChild(closeGuestBtn);

      row.appendChild(ctrl);
      return row;
    }

    function appendMenuDropdownItems(container, items, depth) {
      if (!Array.isArray(items) || depth > 3) return;
      for (const item of items) {
        if (!item || typeof item !== 'object') continue;
        if (item.separator) {
          const sep = doc.createElement('div');
          sep.className = 'coh-menubar-sep';
          sep.setAttribute('role', 'separator');
          container.appendChild(sep);
          continue;
        }
        const hasChildren = Array.isArray(item.children) && item.children.length > 0;
        if (hasChildren) {
          const groupTitle = doc.createElement('div');
          const cls = ['coh-menubar-group-title'];
          if (depth > 0) cls.push('is-sub');
          if (item.enabled === false) cls.push('is-disabled');
          groupTitle.className = cls.join(' ');
          groupTitle.textContent = String(item.title || '');
          container.appendChild(groupTitle);
          appendMenuDropdownItems(container, item.children, depth + 1);
          continue;
        }
        const btn = doc.createElement('button');
        btn.type = 'button';
        btn.className = depth > 0 ? 'coh-menubar-item coh-menubar-item-sub' : 'coh-menubar-item';
        btn.setAttribute('role', 'menuitem');
        const hasPath = Array.isArray(item.path) && item.path.length > 0;
        btn.disabled = item.enabled === false || state.menuBarPressing || !hasPath;
        if (hasPath) {
          btn.dataset.menuPath = item.path.join('>');
        }
        const titleSpan = doc.createElement('span');
        titleSpan.className = 'coh-menubar-item-title';
        titleSpan.textContent = String(item.title || '');
        btn.appendChild(titleSpan);
        if (typeof item.shortcut === 'string' && item.shortcut.trim()) {
          const scSpan = doc.createElement('span');
          scSpan.className = 'coh-menubar-item-shortcut coh-mono';
          scSpan.textContent = item.shortcut.trim();
          btn.appendChild(scSpan);
        }
        btn.addEventListener('click', () => {
          void pressMenuBarItem(item);
        });
        container.appendChild(btn);
      }
    }

    function render() {
      if (!doc) return;
      applyStaticI18n();

      // Header connection status
      const connBadge = el('conn-badge');
      if (connBadge && connBadge.classList) {
        connBadge.classList.toggle('is-connected', state.connected);
        connBadge.classList.toggle('is-disconnected', !state.connected);
      }
      setText(el('conn-badge-text'), t(state.connected ? 'statusConnected' : 'statusWaiting'));

      const hostMeta = el('meta-host');
      const sep1 = el('meta-sep-1');
      const poppedMeta = el('meta-popped');
      if (state.connected && state.agent) {
        const parts = [];
        if (state.agent.hostName) parts.push(state.agent.hostName);
        if (state.agent.macOSVersion) {
          parts.push(`macOS ${state.agent.macOSVersion}${state.agent.arch ? ` (${state.agent.arch})` : ''}`);
        } else if (state.agent.arch) {
          parts.push(state.agent.arch);
        }
        setText(hostMeta, parts.join(' · '));
        setHidden(sep1, parts.length === 0);
        setText(poppedMeta, t('poppedCount', { n: state.openWindowIds.length }));
      } else {
        const port = state.gateway && state.gateway.port ? state.gateway.port : 0;
        const host = (state.gateway && state.gateway.hostForGuest) || '10.0.2.2';
        setText(hostMeta, port ? t('gatewayReady', { host, port }) : t('gatewayPending'));
        setHidden(sep1, true);
        setText(poppedMeta, '');
      }

      const refreshBtn = el('btn-refresh');
      if (refreshBtn) refreshBtn.disabled = state.refreshing;

      // Loading, error, feedback banners
      setHidden(el('status-loading'), !state.loading);
      setHidden(el('error-banner'), !state.error);
      setText(el('error-banner-text'), state.error);
      setHidden(el('feedback-banner'), !state.feedback);
      setText(el('feedback-banner-text'), state.feedback);

      // Missing permissions banner
      const missingPerms = getMissingPermissions(state.connected, state.agent);
      setHidden(el('permission-banner'), missingPerms.length === 0);
      if (missingPerms.length > 0) {
        const permNames = missingPerms.map((p) => (
          p === 'screenRecording' ? t('permScreenRecording') : t('permAccessibility')
        ));
        setText(el('permission-banner-desc'), t('permMissingDesc', { perms: permNames.join(' / ') }));
      }
      const permBtn = el('btn-request-permissions');
      if (permBtn) {
        permBtn.disabled = state.requestingPermissions;
        permBtn.textContent = state.requestingPermissions ? t('requestingPermissions') : t('requestPermissions');
      }

      // Stage Manager warning banner
      const stageManagerActive = Boolean(
        state.connected
        && state.agent
        && state.agent.stageManagerEnabled,
      );
      setHidden(el('stage-manager-banner'), !stageManagerActive || state.stageManagerDismissed);
      setText(el('stage-manager-title'), t('stageManagerTitle'));
      setText(el('stage-manager-desc'), t('stageManagerDesc'));

      // File drop skipped/failed notice banner
      const dropNotice = state.lastDropNotice;
      const showDropNotice = Boolean(
        dropNotice
        && dropNotice.ts > 0
        && dropNotice.ts !== state.dismissedDropNoticeTs,
      );
      const dropBanner = el('drop-notice-banner');
      setHidden(dropBanner, !showDropNotice);
      if (dropBanner && dropBanner.classList) {
        const isDropFailed = Boolean(dropNotice && dropNotice.code === 'drop_failed');
        dropBanner.classList.toggle('coh-notice-error', isDropFailed);
        dropBanner.classList.toggle('coh-notice-warn', !isDropFailed);
      }
      if (showDropNotice) {
        const isDropFailed = dropNotice.code === 'drop_failed';
        setText(
          el('drop-notice-title'),
          t(isDropFailed ? 'dropNoticeFailedTitle' : 'dropNoticeSkippedTitle'),
        );
        let dropDesc = dropNotice.message || '';
        if (dropNotice.skippedCount > 0 && !dropDesc.includes(String(dropNotice.skippedCount))) {
          const suffix = t('dropNoticeSkippedSuffix', { n: dropNotice.skippedCount });
          dropDesc = dropDesc ? `${dropDesc}${suffix}` : suffix.trim();
        }
        setText(el('drop-notice-desc'), dropDesc);
      } else {
        setText(el('drop-notice-desc'), '');
      }

      // Install guide card
      const installDetails = el('install-details');
      if (installDetails) {
        installDetails.open = Boolean(state.installExpanded);
      }
      setText(
        el('install-card-title'),
        t(state.connected ? 'installGuideTitleConnected' : 'installGuideTitle'),
      );
      const gwPort = state.gateway && state.gateway.port ? state.gateway.port : 0;
      setText(el('install-gateway-badge'), gwPort ? t('gatewayBadge', { port: gwPort }) : t('gatewayPending'));
      const hasInstallCmd = Boolean(state.gateway && state.gateway.installCommand);
      const installCmd = (state.gateway && state.gateway.installCommand) || t('installCommandPending');
      setText(el('install-command-code'), installCmd);
      const copyBtn = el('btn-copy-install');
      if (copyBtn) {
        copyBtn.disabled = !hasInstallCmd;
        const copyLabel = t(state.copiedInstall ? 'copiedInstallCmd' : 'copyInstallCmd');
        copyBtn.title = copyLabel;
        if (typeof copyBtn.setAttribute === 'function') {
          copyBtn.setAttribute('aria-label', copyLabel);
        }
        if (copyBtn.classList) {
          copyBtn.classList.toggle('is-copied', Boolean(state.copiedInstall));
        }
      }

      const runningVms = getRunningVms(state.vms);
      const activeVm = runningVms.find((v) => v.vm === state.selectedVm) || runningVms[0] || null;
      let typeLabel;
      if (state.typingInstall) {
        typeLabel = t('typeInstallBusy');
      } else if (!activeVm) {
        typeLabel = t('typeInstallNoVmTitle');
      } else {
        typeLabel = t('typeInstallCmdTarget', { name: activeVm.name || activeVm.vm });
      }
      const typeBtn = el('btn-type-install');
      if (typeBtn) {
        typeBtn.disabled = !hasInstallCmd || !activeVm || state.typingInstall;
        typeBtn.title = typeLabel;
        if (typeof typeBtn.setAttribute === 'function') {
          typeBtn.setAttribute('aria-label', typeLabel);
        }
        if (typeBtn.classList) {
          typeBtn.classList.toggle('is-busy', Boolean(state.typingInstall));
        }
      }

      // Agent update available banner
      const agentVer = (state.agent && typeof state.agent.agentVersion === 'string')
        ? state.agent.agentVersion.trim()
        : '';
      const expectedVer = state.expectedAgentVersion || '';
      const showAgentUpdate = Boolean(
        state.connected
        && agentVer
        && expectedVer
        && isVersionOlder(agentVer, expectedVer)
        && state.dismissedAgentUpdateVersion !== expectedVer,
      );
      setHidden(el('agent-update-banner'), !showAgentUpdate);
      setText(el('agent-update-title'), t('agentUpdateTitle'));
      setText(
        el('agent-update-desc'),
        showAgentUpdate ? t('agentUpdateDesc', { cur: agentVer, exp: expectedVer }) : '',
      );
      const upgradeAgentBtn = el('btn-upgrade-agent');
      if (upgradeAgentBtn) {
        upgradeAgentBtn.disabled = !hasInstallCmd || !activeVm || state.typingInstall;
        upgradeAgentBtn.textContent = state.typingInstall ? t('typeInstallBusy') : t('agentUpdateUpgradeBtn');
        upgradeAgentBtn.title = typeLabel;
        if (typeof upgradeAgentBtn.setAttribute === 'function') {
          upgradeAgentBtn.setAttribute('aria-label', typeLabel);
        }
      }
      const copyUpgradeBtn = el('btn-copy-upgrade-cmd');
      if (copyUpgradeBtn) {
        copyUpgradeBtn.disabled = !hasInstallCmd;
        copyUpgradeBtn.textContent = state.copiedInstall ? t('copiedInstallCmd') : t('agentUpdateCopyBtn');
      }

      const vmPicker = el('install-vm-picker');
      const vmSelect = el('select-install-vm');
      setHidden(vmPicker, runningVms.length <= 1);
      if (vmSelect) {
        vmSelect.textContent = '';
        for (const item of runningVms) {
          const opt = doc.createElement('option');
          opt.value = item.vm;
          opt.textContent = item.name || item.vm;
          vmSelect.appendChild(opt);
        }
        vmSelect.value = activeVm ? activeVm.vm : '';
        vmSelect.disabled = state.typingInstall;
      }

      const vmAuthHint = el('install-vm-auth-hint');
      const showAuthHint = Boolean(activeVm && activeVm.authorized === false);
      setHidden(vmAuthHint, !showAuthHint);
      setText(
        vmAuthHint,
        showAuthHint ? t('typeInstallUnauthorized', { name: activeVm.name || activeVm.vm }) : '',
      );

      setHidden(el('copy-fallback-hint'), !state.copyFallback);
      setText(el('copy-fallback-hint'), state.copyFallback ? t('copyFallbackHint') : '');

      // Tabs
      const normalWindows = filterNormalWindows(state.windows);
      const tabs = [
        ['tab-apps', 'panel-apps', 'apps'],
        ['tab-windows', 'panel-windows', 'windows'],
        ['tab-settings', 'panel-settings', 'settings'],
      ];
      for (const [btnId, panelId, tabName] of tabs) {
        const active = state.activeTab === tabName;
        const btn = el(btnId);
        if (btn) {
          if (btn.classList) btn.classList.toggle('is-active', active);
          if (typeof btn.setAttribute === 'function') btn.setAttribute('aria-selected', active ? 'true' : 'false');
        }
        setHidden(el(panelId), !active);
      }
      const winCountBadge = el('tab-windows-count');
      setHidden(winCountBadge, normalWindows.length === 0);
      setText(winCountBadge, String(normalWindows.length));

      // Apps tab
      const searchInput = el('input-app-search');
      if (searchInput && searchInput.value !== state.searchQuery) {
        searchInput.value = state.searchQuery;
      }
      setHidden(el('btn-clear-search'), !state.searchQuery);
      const refreshAppsBtn = el('btn-refresh-apps');
      if (refreshAppsBtn) refreshAppsBtn.disabled = !state.connected;

      // Custom app form
      setHidden(el('custom-app-card'), !state.customFormOpen);
      const cName = el('input-custom-name');
      const cBundle = el('input-custom-bundle');
      const cPath = el('input-custom-path');
      const cArgs = el('input-custom-args');
      if (cName && cName.value !== state.customForm.name) cName.value = state.customForm.name;
      if (cBundle && cBundle.value !== state.customForm.bundleId) cBundle.value = state.customForm.bundleId;
      if (cPath && cPath.value !== state.customForm.path) cPath.value = state.customForm.path;
      if (cArgs && cArgs.value !== state.customForm.argsText) cArgs.value = state.customForm.argsText;
      setHidden(el('custom-form-error'), !state.customForm.errorKey);
      setText(el('custom-form-error'), state.customForm.errorKey ? t(state.customForm.errorKey) : '');
      const saveCustomBtn = el('btn-save-custom-app');
      if (saveCustomBtn) {
        saveCustomBtn.disabled = state.customForm.saving;
        saveCustomBtn.textContent = state.customForm.saving ? t('savingCustomApp') : t('saveCustomApp');
      }

      // Apps lists
      const partitioned = partitionApps(
        state.apps,
        state.pinnedBundleIds,
        state.customApps,
        state.searchQuery,
      );
      const hasAnyRawApps = state.apps.length > 0 || state.customApps.length > 0;
      const appsEmptyEl = el('apps-empty-state');
      if (!state.connected && state.customApps.length === 0) {
        setHidden(appsEmptyEl, false);
        setText(el('apps-empty-title'), t('appsDisconnectedTitle'));
        setText(el('apps-empty-desc'), t('appsDisconnectedDesc'));
      } else if (partitioned.totalCount === 0) {
        setHidden(appsEmptyEl, false);
        if (state.searchQuery.trim() && hasAnyRawApps) {
          setText(el('apps-empty-title'), t('appsSearchEmptyTitle'));
          setText(el('apps-empty-desc'), t('appsSearchEmptyDesc', { query: state.searchQuery.trim() }));
        } else {
          setText(el('apps-empty-title'), t('appsEmptyTitle'));
          setText(el('apps-empty-desc'), t('appsEmptyDesc'));
        }
      } else {
        setHidden(appsEmptyEl, true);
      }

      const pinnedSection = el('apps-pinned-section');
      const pinnedList = el('apps-pinned-list');
      setHidden(pinnedSection, partitioned.pinnedAndCustom.length === 0);
      setText(el('apps-pinned-count'), String(partitioned.pinnedAndCustom.length));
      if (pinnedList) {
        pinnedList.textContent = '';
        for (const item of partitioned.pinnedAndCustom) {
          pinnedList.appendChild(renderAppCard(item));
        }
      }

      const allSection = el('apps-all-section');
      const allList = el('apps-all-list');
      setHidden(allSection, partitioned.allApps.length === 0);
      setText(el('apps-all-count'), String(partitioned.allApps.length));
      if (allList) {
        allList.textContent = '';
        for (const item of partitioned.allApps) {
          allList.appendChild(renderAppCard(item));
        }
      }

      // Windows tab
      const openSet = new Set(state.openWindowIds);
      const refreshWinBtn = el('btn-refresh-windows');
      if (refreshWinBtn) refreshWinBtn.disabled = !state.connected;
      if (state.connected) {
        const poppedNormalCount = normalWindows.filter((w) => openSet.has(w.id)).length;
        setText(el('windows-summary'), t('windowsSummary', { total: normalWindows.length, popped: poppedNormalCount }));
      } else {
        setText(el('windows-summary'), t('windowsDisconnectedSummary'));
      }

      const winEmpty = el('windows-empty-state');
      const winCard = el('windows-list-card');
      const winList = el('windows-list');
      const showMenuBar = Boolean(state.connected && normalWindows.length > 0);
      setHidden(el('menu-bar-card'), !showMenuBar);
      if (showMenuBar) {
        const menuAppNameEl = el('menu-bar-app-name');
        setText(
          menuAppNameEl,
          state.menuBarAppName
            ? t('menuBarTitleWithApp', { app: state.menuBarAppName })
            : t('menuBarTitle'),
        );
        const refreshMenuBtn = el('btn-refresh-menu-bar');
        if (refreshMenuBtn) {
          refreshMenuBtn.disabled = !state.connected || state.menuBarLoading;
        }
        const menuItemsEl = el('menu-bar-items');
        if (menuItemsEl) {
          menuItemsEl.textContent = '';
          if (state.menuBarLoading && state.menuBarMenus.length === 0) {
            const hint = doc.createElement('div');
            hint.className = 'coh-menubar-hint';
            hint.textContent = t('menuBarLoading');
            menuItemsEl.appendChild(hint);
          } else if (state.menuBarMenus.length === 0) {
            const hint = doc.createElement('div');
            hint.className = 'coh-menubar-hint';
            hint.textContent = t('menuBarEmpty');
            menuItemsEl.appendChild(hint);
          } else {
            for (let i = 0; i < state.menuBarMenus.length; i += 1) {
              const topMenu = state.menuBarMenus[i];
              if (!topMenu || typeof topMenu !== 'object') continue;
              const trigger = doc.createElement('button');
              trigger.type = 'button';
              const isOpen = state.menuBarOpenIndex === i;
              trigger.className = isOpen ? 'coh-menubar-trigger is-open' : 'coh-menubar-trigger';
              trigger.setAttribute('role', 'menuitem');
              trigger.setAttribute('aria-expanded', isOpen ? 'true' : 'false');
              trigger.dataset.menuIndex = String(i);
              trigger.disabled = topMenu.enabled === false;
              trigger.textContent = String(topMenu.title || '');
              const idx = i;
              trigger.addEventListener('click', () => {
                toggleMenuBarMenu(idx);
              });
              menuItemsEl.appendChild(trigger);
            }
          }
        }
        const dropdownEl = el('menu-bar-dropdown');
        const openMenu = (state.menuBarOpenIndex >= 0 && state.menuBarOpenIndex < state.menuBarMenus.length)
          ? state.menuBarMenus[state.menuBarOpenIndex]
          : null;
        setHidden(dropdownEl, !openMenu);
        if (dropdownEl) {
          dropdownEl.textContent = '';
          if (openMenu) {
            if (Array.isArray(openMenu.children) && openMenu.children.length > 0) {
              appendMenuDropdownItems(dropdownEl, openMenu.children, 0);
            } else {
              const emptyHint = doc.createElement('div');
              emptyHint.className = 'coh-menubar-hint';
              emptyHint.textContent = t('menuBarNoItems');
              dropdownEl.appendChild(emptyHint);
            }
          }
        }
      }

      if (!state.connected) {
        setHidden(winEmpty, false);
        setHidden(winCard, true);
        setText(el('windows-empty-title'), t('windowsDisconnectedTitle'));
        setText(el('windows-empty-desc'), t('windowsDisconnectedDesc'));
      } else if (normalWindows.length === 0) {
        setHidden(winEmpty, false);
        setHidden(winCard, true);
        setText(el('windows-empty-title'), t('windowsEmptyTitle'));
        setText(el('windows-empty-desc'), t('windowsEmptyDesc'));
      } else {
        setHidden(winEmpty, true);
        setHidden(winCard, false);
        if (winList) {
          const iconIndex = buildAppIconIndex(state.apps);
          winList.textContent = '';
          for (const w of normalWindows) {
            winList.appendChild(renderWindowRow(w, openSet, iconIndex));
          }
        }
      }

      // Settings tab
      const saveStateEl = el('settings-save-state');
      if (state.savingSettings) {
        setHidden(saveStateEl, false);
        setText(saveStateEl, t('settingsSaving'));
      } else if (state.settingsSaved) {
        setHidden(saveStateEl, false);
        setText(saveStateEl, t('settingsSaved'));
      } else {
        setHidden(saveStateEl, true);
      }

      const styleGroup = el('choice-window-style');
      if (styleGroup && typeof styleGroup.querySelectorAll === 'function') {
        for (const btn of styleGroup.querySelectorAll('[data-window-style]')) {
          const active = btn.dataset.windowStyle === state.preferences.windowStyle;
          if (btn.classList) btn.classList.toggle('is-active', active);
          if (typeof btn.setAttribute === 'function') btn.setAttribute('aria-checked', active ? 'true' : 'false');
          btn.disabled = state.savingSettings;
        }
      }

      const inputGroup = el('choice-input-mode');
      if (inputGroup && typeof inputGroup.querySelectorAll === 'function') {
        for (const btn of inputGroup.querySelectorAll('[data-input-mode]')) {
          const active = btn.dataset.inputMode === state.preferences.inputMode;
          if (btn.classList) btn.classList.toggle('is-active', active);
          if (typeof btn.setAttribute === 'function') btn.setAttribute('aria-checked', active ? 'true' : 'false');
          btn.disabled = state.savingSettings;
        }
      }

      const upscaleToggle = el('pref-allow-upscaling');
      if (upscaleToggle) {
        upscaleToggle.checked = state.preferences.allowUpscaling;
        upscaleToggle.disabled = state.savingSettings;
      }

      const ctrlToggle = el('toggle-ctrl-to-cmd');
      if (ctrlToggle) {
        ctrlToggle.checked = Boolean(state.preferences.ctrlToCmd);
        ctrlToggle.disabled = state.savingSettings;
      }

      const winToggle = el('pref-win-to-cmd');
      if (winToggle) {
        winToggle.checked = Boolean(state.preferences.winToCmd);
        winToggle.disabled = state.savingSettings;
      }

      const autoHideToggle = el('pref-auto-hide-vm');
      if (autoHideToggle) {
        autoHideToggle.checked = Boolean(state.preferences.autoHideVMWindow);
        autoHideToggle.disabled = state.savingSettings;
      }

      const shortcutsToggle = el('pref-desktop-shortcuts');
      if (shortcutsToggle) {
        shortcutsToggle.checked = Boolean(state.preferences.desktopShortcutsEnabled);
        shortcutsToggle.disabled = state.savingSettings;
      }

      const fileDropToggle = el('pref-file-drop');
      if (fileDropToggle) {
        fileDropToggle.checked = Boolean(state.preferences.fileDropEnabled);
        fileDropToggle.disabled = state.savingSettings;
      }

      const trayIconToggle = el('pref-tray-icon');
      if (trayIconToggle) {
        trayIconToggle.checked = Boolean(state.preferences.trayIconEnabled);
        trayIconToggle.disabled = state.savingSettings;
      }

      const autoPopOutToggle = el('pref-auto-popout-new');
      if (autoPopOutToggle) {
        autoPopOutToggle.checked = Boolean(state.preferences.autoPopOutNewWindows);
        autoPopOutToggle.disabled = state.savingSettings;
      }

      const rememberLayoutToggle = el('pref-remember-layout');
      if (rememberLayoutToggle) {
        rememberLayoutToggle.checked = Boolean(state.preferences.rememberWindowLayout);
        rememberLayoutToggle.disabled = state.savingSettings;
      }
    }

    function bindDOM() {
      if (!doc) return;

      const on = (id, ev, fn) => {
        const node = el(id);
        if (node && typeof node.addEventListener === 'function') {
          node.addEventListener(ev, fn);
        }
      };

      on('btn-refresh', 'click', () => { void refreshAll({ silent: false, refreshGuest: true }); });
      on('btn-error-retry', 'click', () => { void retryLastAction(); });
      on('btn-error-dismiss', 'click', () => { clearError(); });
      on('btn-feedback-dismiss', 'click', () => { clearFeedback(); });
      on('btn-request-permissions', 'click', () => { void requestPermissions(); });
      on('btn-dismiss-stage-manager', 'click', () => { dismissStageManager(); });
      on('btn-upgrade-agent', 'click', () => { void typeInstallCommand(); });
      on('btn-copy-upgrade-cmd', 'click', () => { void copyInstallCommand(); });
      on('btn-dismiss-agent-update', 'click', () => { dismissAgentUpdate(); });
      on('btn-dismiss-drop-notice', 'click', () => { dismissDropNotice(); });
      on('btn-copy-install', 'click', () => { void copyInstallCommand(); });
      on('btn-type-install', 'click', () => { void typeInstallCommand(); });
      on('select-install-vm', 'change', (e) => {
        setSelectedVm(e && e.target ? e.target.value : '');
      });

      const installDetails = el('install-details');
      if (installDetails && typeof installDetails.addEventListener === 'function') {
        installDetails.addEventListener('toggle', () => {
          state.installExpanded = Boolean(installDetails.open);
          state.installToggledByUser = true;
        });
      }

      on('tab-apps', 'click', () => { setActiveTab('apps'); });
      on('tab-windows', 'click', () => { setActiveTab('windows'); });
      on('tab-settings', 'click', () => { setActiveTab('settings'); });

      on('input-app-search', 'input', (e) => {
        setSearchQuery(e && e.target ? e.target.value : '');
      });
      on('btn-clear-search', 'click', () => { setSearchQuery(''); });
      on('btn-refresh-apps', 'click', () => { void refreshApps({ refresh: true }); });
      on('btn-toggle-custom-form', 'click', () => { setCustomFormOpen(!state.customFormOpen); });
      on('btn-cancel-custom-app', 'click', () => { setCustomFormOpen(false); });

      on('input-custom-name', 'input', (e) => { setCustomFormField('name', e && e.target ? e.target.value : ''); });
      on('input-custom-bundle', 'input', (e) => { setCustomFormField('bundleId', e && e.target ? e.target.value : ''); });
      on('input-custom-path', 'input', (e) => { setCustomFormField('path', e && e.target ? e.target.value : ''); });
      on('input-custom-args', 'input', (e) => { setCustomFormField('argsText', e && e.target ? e.target.value : ''); });

      on('btn-save-custom-app', 'click', () => {
        void saveCustomApp();
      });
      on('custom-app-form', 'keydown', (e) => {
        if (e && e.key === 'Enter' && !e.isComposing && e.target && String(e.target.tagName || '').toUpperCase() === 'INPUT') {
          if (typeof e.preventDefault === 'function') e.preventDefault();
          void saveCustomApp();
        }
      });

      on('btn-refresh-windows', 'click', () => { void refreshWindows({ refresh: true }); });
      on('btn-refresh-menu-bar', 'click', () => { void refreshMenuBar({ pid: state.activePid || 0, silent: false }); });

      const styleGroup = el('choice-window-style');
      if (styleGroup && typeof styleGroup.querySelectorAll === 'function') {
        for (const btn of styleGroup.querySelectorAll('[data-window-style]')) {
          btn.addEventListener('click', () => {
            const val = btn.dataset.windowStyle;
            if (val && val !== state.preferences.windowStyle) {
              void updateSettings({ windowStyle: val });
            }
          });
        }
      }

      const inputGroup = el('choice-input-mode');
      if (inputGroup && typeof inputGroup.querySelectorAll === 'function') {
        for (const btn of inputGroup.querySelectorAll('[data-input-mode]')) {
          btn.addEventListener('click', () => {
            const val = btn.dataset.inputMode;
            if (val && val !== state.preferences.inputMode) {
              void updateSettings({ inputMode: val });
            }
          });
        }
      }

      on('pref-allow-upscaling', 'change', (e) => {
        void updateSettings({ allowUpscaling: e.target.checked });
      });

      on('toggle-ctrl-to-cmd', 'change', (e) => {
        const checked = Boolean(e && e.target && e.target.checked);
        void updateSettings({ ctrlToCmd: checked });
      });

      on('pref-win-to-cmd', 'change', (e) => {
        const winToggle = el('pref-win-to-cmd');
        const checked = Boolean(e && e.target ? e.target.checked : (winToggle && winToggle.checked));
        void updateSettings({ winToCmd: checked });
      });

      on('pref-auto-hide-vm', 'change', (e) => {
        const autoHideToggle = el('pref-auto-hide-vm');
        const checked = Boolean(e && e.target ? e.target.checked : (autoHideToggle && autoHideToggle.checked));
        void updateSettings({ autoHideVMWindow: checked });
      });

      on('pref-desktop-shortcuts', 'change', (e) => {
        const shortcutsToggle = el('pref-desktop-shortcuts');
        const checked = Boolean(e && e.target ? e.target.checked : (shortcutsToggle && shortcutsToggle.checked));
        void updateSettings({ desktopShortcutsEnabled: checked });
      });

      on('pref-file-drop', 'change', (e) => {
        const fileDropToggle = el('pref-file-drop');
        const checked = Boolean(e && e.target ? e.target.checked : (fileDropToggle && fileDropToggle.checked));
        void updateSettings({ fileDropEnabled: checked });
      });

      on('pref-tray-icon', 'change', (e) => {
        const trayIconToggle = el('pref-tray-icon');
        const checked = Boolean(e && e.target ? e.target.checked : (trayIconToggle && trayIconToggle.checked));
        void updateSettings({ trayIconEnabled: checked });
      });

      on('pref-auto-popout-new', 'change', (e) => {
        const autoPopOutToggle = el('pref-auto-popout-new');
        const checked = Boolean(e && e.target ? e.target.checked : (autoPopOutToggle && autoPopOutToggle.checked));
        void updateSettings({ autoPopOutNewWindows: checked });
      });

      on('pref-remember-layout', 'change', (e) => {
        const rememberLayoutToggle = el('pref-remember-layout');
        const checked = Boolean(e && e.target ? e.target.checked : (rememberLayoutToggle && rememberLayoutToggle.checked));
        void updateSettings({ rememberWindowLayout: checked });
      });
    }

    bindDOM();

    return {
      state,
      getState: () => state,
      subscribe(fn) {
        listeners.add(fn);
        return () => listeners.delete(fn);
      },
      init,
      refreshStatus,
      refreshApps,
      refreshWindows,
      refreshAll,
      retryLastAction,
      clearError,
      clearFeedback,
      dismissStageManager,
      dismissAgentUpdate,
      dismissDropNotice,
      requestPermissions,
      copyInstallCommand,
      refreshVms,
      setSelectedVm,
      typeInstallCommand,
      setActiveTab,
      refreshMenuBar,
      toggleMenuBarMenu,
      pressMenuBarItem,
      setSearchQuery,
      setCustomFormOpen,
      setCustomFormField,
      saveCustomApp,
      deleteCustomApp,
      togglePinApp,
      launchApp,
      createDesktopShortcut,
      openWindow,
      closeWindow,
      updateSettings,
      render,
      destroy() {
        destroyed = true;
        stopPolling();
        stopKeepAlive();
        if (copyResetTimer !== null) {
          clearTimeout(copyResetTimer);
          copyResetTimer = null;
        }
        for (const u of unsubs) u();
        unsubs.length = 0;
        listeners.clear();
      },
    };
  }

  function boot() {
    if (typeof window === 'undefined' || typeof document === 'undefined') return null;
    const bridge = createBridgeClient(window, window.parent);
    const controller = createPanelController({ bridge, doc: document, win: window });
    void controller.init();
    return { bridge, controller };
  }

  if (
    typeof window !== 'undefined'
    && typeof document !== 'undefined'
    && !window.__COHERENCE_DISABLE_AUTOBOOT__
  ) {
    if (document.readyState === 'loading') {
      document.addEventListener('DOMContentLoaded', () => { boot(); });
    } else {
      boot();
    }
  }

  return {
    DEFAULT_PREFERENCES,
    MESSAGES,
    normalizeLocale,
    translate,
    normalizePreferences,
    parseArgsString,
    sanitizeIconDataUrl,
    getAppInitial,
    getMissingPermissions,
    isVersionOlder,
    partitionApps,
    filterNormalWindows,
    normalizeVms,
    getRunningVms,
    isVmAccessDisabledError,
    isNoRunningVmError,
    validateCustomAppInput,
    applyThemeToDocument,
    createBridgeClient,
    createPanelController,
    boot,
  };
});
