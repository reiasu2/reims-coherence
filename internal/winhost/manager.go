package winhost

import "github.com/reiasu2/reims-coherence/internal/protocol"

type WindowSpec struct {
	WindowID      uint32
	PID           int32
	OwnerWindowID uint32
	Title         string
	AppName       string
	IconPNGBase64 string
	// Width and Height are logical units. OffsetX/OffsetY are logical offsets relative to owner client origin for popups.
	Width       int
	Height      int
	X           int
	Y           int
	OffsetX     int
	OffsetY     int
	HasPosition bool
	IsPopup     bool
	Borderless  bool
	InputMode   string
	CtrlToCmd   bool
}

type Callbacks struct {
	OnFocus  func(windowID uint32, pid int32)
	OnResize func(windowID uint32, pid int32, width, height int)
	OnClose  func(windowID uint32, pid int32, byUser bool)
	OnMouse  func(ev protocol.MouseEvent)
	OnKey    func(ev protocol.KeyEvent)
	OnText   func(ev protocol.TextEvent)
}

type Manager interface {
	OpenWindow(spec WindowSpec) error
	UpdateWindow(spec WindowSpec) error
	PushFrame(frame protocol.FramePacket) error
	CloseWindow(windowID uint32) error
	HasWindow(windowID uint32) bool
	OpenWindowIDs() []uint32
	SetPreferences(prefs protocol.Preferences)
	Close() error
}
