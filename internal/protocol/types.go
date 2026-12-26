package protocol

const (
	FrameMagic       = "RCFR"
	FrameHeaderBytes = 28

	FrameFormatPNG        uint32 = 1
	FrameFormatBGRA32     uint32 = 2
	FrameFormatJPEG       uint32 = 3
	FrameFormatZlibBGRA32 uint32 = 4

	FrameFlagPopup uint32 = 1 << 0
)

type FramePacket struct {
	WindowID   uint32
	Width      uint32
	Height     uint32
	Format     uint32
	ScaleMilli uint32
	Flags      uint32
	DirtyX     uint32
	DirtyY     uint32
	DirtyW     uint32
	DirtyH     uint32
	Payload    []byte
}

type Permissions struct {
	ScreenRecording bool `json:"screenRecording"`
	Accessibility   bool `json:"accessibility"`
}

type AgentInfo struct {
	AgentVersion        string      `json:"agentVersion"`
	HostName            string      `json:"hostName"`
	MacOSVersion        string      `json:"macOSVersion"`
	Arch                string      `json:"arch"`
	Permissions         Permissions `json:"permissions"`
	StageManagerEnabled bool        `json:"stageManagerEnabled,omitempty"`
}

type GuestApp struct {
	BundleID      string `json:"bundleId"`
	Name          string `json:"name"`
	Path          string `json:"path"`
	IconPNGBase64 string `json:"iconPngBase64,omitempty"`
}

type CustomApp struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	BundleID string   `json:"bundleId,omitempty"`
	Path     string   `json:"path,omitempty"`
	Args     []string `json:"args,omitempty"`
}

type GuestWindow struct {
	ID            uint32  `json:"id"`
	PID           int32   `json:"pid"`
	BundleID      string  `json:"bundleId,omitempty"`
	AppName       string  `json:"appName"`
	Title         string  `json:"title"`
	X             float64 `json:"x"`
	Y             float64 `json:"y"`
	Width         float64 `json:"width"`
	Height        float64 `json:"height"`
	Layer         int32   `json:"layer"`
	IsPopup       bool    `json:"isPopup"`
	IsMain        bool    `json:"isMain"`
	OwnerWindowID uint32  `json:"ownerWindowId,omitempty"`
}

type Preferences struct {
	WindowStyle             string `json:"windowStyle"` // "native" | "borderless"
	InputMode               string `json:"inputMode"`   // "host_ime" | "passthrough"
	AllowUpscaling          bool   `json:"allowUpscaling"`
	CtrlToCmd               bool   `json:"ctrlToCmd"`
	WinToCmd                bool   `json:"winToCmd"`
	AutoHideVMWindow        bool   `json:"autoHideVMWindow"`
	DesktopShortcutsEnabled bool   `json:"desktopShortcutsEnabled"`
	FileDropEnabled         bool   `json:"fileDropEnabled"`
	TrayIconEnabled         bool   `json:"trayIconEnabled"`
	AutoPopOutNewWindows    bool   `json:"autoPopOutNewWindows"`
	RememberWindowLayout    bool   `json:"rememberWindowLayout"`
}

type WindowLayout struct {
	Key    string `json:"key"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Open   bool   `json:"open"`
}

type DroppedFile struct {
	Name       string `json:"name"`
	Size       int64  `json:"size,omitempty"`
	DataBase64 string `json:"dataBase64,omitempty"`
}

type DropNotice struct {
	Code         string `json:"code"`
	Message      string `json:"message"`
	SkippedCount int    `json:"skippedCount,omitempty"`
	TS           int64  `json:"ts"`
}

type MenuItem struct {
	Title     string     `json:"title"`
	Enabled   bool       `json:"enabled"`
	Separator bool       `json:"separator"`
	Shortcut  string     `json:"shortcut"`
	Path      []int      `json:"path"`
	Children  []MenuItem `json:"children"`
}

type ShortcutLaunch struct {
	BundleID string   `json:"bundleId"`
	Path     string   `json:"path"`
	Args     []string `json:"args"`
}

type MouseEvent struct {
	WindowID   uint32   `json:"windowId"`
	PID        int32    `json:"pid"`
	Kind       string   `json:"kind"`             // "move" | "down" | "up" | "scroll"
	X          float64  `json:"x"`                // window-local logical points (0..width)
	Y          float64  `json:"y"`                // window-local logical points (0..height)
	Button     string   `json:"button,omitempty"` // "left" | "right" | "middle"
	ClickCount int      `json:"clickCount,omitempty"`
	DeltaX     int      `json:"deltaX,omitempty"`
	DeltaY     int      `json:"deltaY,omitempty"`
	Modifiers  []string `json:"modifiers,omitempty"` // "cmd"|"ctrl"|"alt"|"shift"
}

type KeyEvent struct {
	WindowID  uint32   `json:"windowId"`
	PID       int32    `json:"pid"`
	Kind      string   `json:"kind"` // "down" | "up"
	VKCode    uint32   `json:"vkCode"`
	ScanCode  uint32   `json:"scanCode,omitempty"`
	Extended  bool     `json:"extended,omitempty"`
	Text      string   `json:"text,omitempty"`
	Modifiers []string `json:"modifiers,omitempty"`
}

type TextEvent struct {
	WindowID uint32 `json:"windowId"`
	PID      int32  `json:"pid"`
	Text     string `json:"text"`
}
