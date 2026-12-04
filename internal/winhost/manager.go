package winhost

import (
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
	InputMode       string
	CtrlToCmd       bool
	WinToCmd        bool
	FileDropEnabled bool
}

type Callbacks struct {
	OnFocus    func(windowID uint32, pid int32)
	OnResize   func(windowID uint32, pid int32, width, height int)
	OnClose    func(windowID uint32, pid int32, byUser bool)
	OnMouse    func(ev protocol.MouseEvent)
	OnKey      func(ev protocol.KeyEvent)
	OnText     func(ev protocol.TextEvent)
	OnFileDrop func(windowID uint32, pid int32, paths []string)
}

type Manager interface {
	OpenWindow(spec WindowSpec) error
	UpdateWindow(spec WindowSpec) error
	PushFrame(frame protocol.FramePacket) error
	CloseWindow(windowID uint32) error
	HasWindow(windowID uint32) bool
	OpenWindowIDs() []uint32
	SetPreferences(prefs protocol.Preferences)
	SetCursor(name string)
	Close() error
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
