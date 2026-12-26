package winhost

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

type WindowSpec struct {
	WindowID      uint32
	PID           int32
	OwnerWindowID uint32
	Title         string
	AppName       string
	BundleID      string
	IconPNGBase64 string
	// Width and Height are logical units. OffsetX/OffsetY are logical offsets relative to owner client origin for popups.
	Width           int
	Height          int
	X               int
	Y               int
	OffsetX         int
	OffsetY         int
	HasPosition     bool
	IsPopup         bool
	Borderless      bool
	AllowUpscaling  bool
	InputMode       string
	CtrlToCmd       bool
	WinToCmd        bool
	FileDropEnabled bool
}

type Callbacks struct {
	OnFocus                func(windowID uint32, pid int32)
	OnResize               func(windowID uint32, pid int32, width, height int, target protocol.CaptureTarget)
	OnBoundsChanged        func(windowID uint32, pid int32, x, y, width, height int)
	OnMinimized            func(windowID uint32, pid int32, minimized bool)
	OnClose                func(windowID uint32, pid int32, byUser bool)
	OnMouse                func(ev protocol.MouseEvent)
	OnKey                  func(ev protocol.KeyEvent)
	OnText                 func(ev protocol.TextEvent)
	OnFileDrop             func(windowID uint32, pid int32, paths []string)
	OnRetract              func(windowID uint32, pid int32)
	OnRetractAll           func()
	OnTrayOpenWindow       func(windowID uint32, pid int32)
	OnTrayLaunchApp        func(bundleID, path string)
	OnTrayToggleVMWindow   func()
	OnTrayTogglePreference func(key string)
}

type TrayWindow struct {
	ID      uint32
	PID     int32
	AppName string
	Title   string
	Open    bool
}

type TrayApp struct {
	BundleID string
	Name     string
	Path     string
	Pinned   bool
}

type TrayState struct {
	Enabled        bool
	Connected      bool
	VMWindowHidden bool
	Preferences    protocol.Preferences
	Windows        []TrayWindow
	Apps           []TrayApp
}

type Manager interface {
	OpenWindow(spec WindowSpec) error
	UpdateWindow(spec WindowSpec) error
	PushFrame(frame protocol.FramePacket) error
	// PrepareFrame decodes a frame. The returned function must be called once to
	// queue it for presentation or release its pixels if it is no longer current.
	PrepareFrame(frame protocol.FramePacket) (finish func(present bool), err error)
	CloseWindow(windowID uint32) error
	HasWindow(windowID uint32) bool
	WindowBounds(windowID uint32) (x, y, width, height int, ok bool)
	WindowCaptureTarget(windowID uint32) protocol.CaptureTarget
	OpenWindowIDs() []uint32
	SetPreferences(prefs protocol.Preferences)
	SetCursor(name string)
	SetTrayState(TrayState)
	BringToFront(windowID uint32) error
	Close() error
}

type trayAction uint8

const (
	trayFocus trayAction = iota + 1
	trayRetract
	trayOpen
	trayLaunch
	trayToggleVM
	trayRetractAll
	trayTogglePreference
)

type trayMenuItem struct {
	label      string
	disabled   bool
	checked    bool
	action     trayAction
	window     TrayWindow
	app        TrayApp
	preference string
	children   []trayMenuItem
}

func (state TrayState) status() string {
	if !state.Connected {
		return "macOS 应用融合 · 未连接"
	}
	count := 0
	for _, window := range state.Windows {
		if window.Open {
			count++
		}
	}
	return fmt.Sprintf("macOS 应用融合 · 已连接 (%d 个融合窗)", count)
}

func (w TrayWindow) label() string {
	switch {
	case w.AppName == "" && w.Title == "":
		return fmt.Sprintf("窗口 %d", w.ID)
	case w.AppName == "":
		return w.Title
	case w.Title == "", w.Title == w.AppName:
		return w.AppName
	default:
		return w.AppName + " — " + w.Title
	}
}

func (state TrayState) menuItems() []trayMenuItem {
	items := []trayMenuItem{{label: state.status(), disabled: true}, {}}
	var retract, background []trayMenuItem
	if state.Connected {
		for _, window := range state.Windows {
			label := window.label()
			if window.Open {
				items = append(items, trayMenuItem{label: "● " + label, action: trayFocus, window: window})
				retract = append(retract, trayMenuItem{label: label, action: trayRetract, window: window})
				continue
			}
			background = append(background, trayMenuItem{label: label, action: trayOpen, window: window})
		}
		if len(retract) > 0 {
			items = append(items, trayMenuItem{label: "收回融合窗口", children: retract})
		}
		if len(background) > 5 {
			items = append(items, trayMenuItem{label: "弹出后台窗口", children: background})
		} else {
			for _, item := range background {
				item.label = "↗ 弹出: " + item.label
				items = append(items, item)
			}
		}
		apps := slices.Clone(state.Apps)
		slices.SortStableFunc(apps, func(a, b TrayApp) int {
			if a.Pinned != b.Pinned {
				if a.Pinned {
					return -1
				}
				return 1
			}
			return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
		})
		var launch []trayMenuItem
		for i, app := range apps[:min(30, len(apps))] {
			if i > 0 && apps[i-1].Pinned && !app.Pinned {
				launch = append(launch, trayMenuItem{})
			}
			launch = append(launch, trayMenuItem{label: app.Name, action: trayLaunch, app: app})
		}
		if len(launch) > 0 {
			items = append(items, trayMenuItem{label: "启动 macOS 应用", children: launch})
		}
	}
	if len(items) > 2 {
		items = append(items, trayMenuItem{})
	}
	vmLabel := "隐藏虚拟机主窗口"
	if state.VMWindowHidden {
		vmLabel = "显示虚拟机主窗口"
	}
	prefs := state.Preferences
	return append(items, trayMenuItem{label: "快捷设置", children: []trayMenuItem{
		{label: "自动隐藏虚拟机主窗口", action: trayTogglePreference, preference: "autoHideVMWindow", checked: prefs.AutoHideVMWindow},
		{label: "Win 键映射为 Cmd", action: trayTogglePreference, preference: "winToCmd", checked: prefs.WinToCmd},
		{label: "新窗口自动弹出", action: trayTogglePreference, preference: "autoPopOutNewWindows", checked: prefs.AutoPopOutNewWindows},
		{label: "记住窗口位置与自动恢复", action: trayTogglePreference, preference: "rememberWindowLayout", checked: prefs.RememberWindowLayout},
		{label: "允许拖入 Windows 文件", action: trayTogglePreference, preference: "fileDropEnabled", checked: prefs.FileDropEnabled},
	}}, trayMenuItem{label: vmLabel, action: trayToggleVM},
		trayMenuItem{label: "收回全部融合窗口", action: trayRetractAll, disabled: len(retract) == 0})
}

func windowAppUserModelID(bundleID, appName string) string {
	const prefix = "ReimsCoherence."
	if bundleID == "" {
		bundleID = appName
	}
	var id strings.Builder
	id.WriteString(prefix)
	for i := 0; i < len(bundleID) && id.Len() < 128; i++ {
		ch := bundleID[i]
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' ||
			ch == '.' || ch == '-' || ch == '_' {
			id.WriteByte(ch)
		}
	}
	if id.Len() == len(prefix) {
		return prefix + "Window"
	}
	return id.String()
}

func cursorResourceID(name string) uintptr {
	switch name {
	case "ibeam":
		return 32513
	case "pointer":
		return 32649
	case "ew-resize":
		return 32644
	case "ns-resize":
		return 32645
	case "crosshair":
		return 32515
	case "not-allowed":
		return 32648
	default:
		return 32512 // IDC_ARROW
	}
}
