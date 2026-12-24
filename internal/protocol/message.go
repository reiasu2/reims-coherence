package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

type Message interface {
	messageType() string
}

type Hello struct {
	AgentInfo
}

type AppsSnapshot struct {
	RequestID string     `json:"requestId,omitempty"`
	Apps      []GuestApp `json:"apps"`
}

type WindowsSnapshot struct {
	RequestID string        `json:"requestId,omitempty"`
	ActivePID int32         `json:"activePid"`
	Windows   []GuestWindow `json:"windows"`
}

type WindowClosed struct {
	WindowID uint32 `json:"windowId"`
}

type CursorChanged struct {
	Cursor string `json:"cursor"`
}

type Pong struct {
	TS int64 `json:"ts"`
}

type Error struct {
	RequestID string `json:"requestId,omitempty"`
	Code      string `json:"code"`
	Message   string `json:"message"`
}

type CommandAckMessage struct {
	RequestID string `json:"requestId"`
	OK        bool   `json:"ok"`
	PID       int32  `json:"pid,omitempty"`
	WindowID  uint32 `json:"windowId,omitempty"`
	Code      string `json:"code,omitempty"`
	Message   string `json:"message,omitempty"`
}

type Ping struct {
	TS int64 `json:"ts"`
}

type ListApps struct {
	RequestID    string `json:"requestId"`
	IncludeIcons bool   `json:"includeIcons"`
}

type LaunchApp struct {
	RequestID string   `json:"requestId"`
	BundleID  string   `json:"bundleId"`
	Path      string   `json:"path"`
	Args      []string `json:"args"`
}

type ListWindows struct {
	RequestID string `json:"requestId"`
}

type DropFiles struct {
	RequestID string        `json:"requestId"`
	WindowID  uint32        `json:"windowId"`
	PID       int32         `json:"pid"`
	DropID    string        `json:"dropId,omitempty"`
	Files     []DroppedFile `json:"files"`
}

type ListMenuBar struct {
	RequestID string `json:"requestId"`
	PID       int32  `json:"pid"`
}

type MenuBarSnapshot struct {
	RequestID string     `json:"requestId"`
	PID       int32      `json:"pid"`
	Menus     []MenuItem `json:"menus"`
}

type PressMenuItem struct {
	RequestID string `json:"requestId"`
	PID       int32  `json:"pid"`
	Path      []int  `json:"path"`
}

type CaptureTarget struct {
	TargetScaleMilli  int `json:"targetScaleMilli,omitempty"`
	TargetPixelWidth  int `json:"targetPixelWidth,omitempty"`
	TargetPixelHeight int `json:"targetPixelHeight,omitempty"`
}

type SubscribeWindow struct {
	RequestID    string `json:"requestId"`
	WindowID     uint32 `json:"windowId"`
	PID          int32  `json:"pid"`
	FollowPopups bool   `json:"followPopups"`
	MaxFPS       int    `json:"maxFps"`
	Format       string `json:"format"`
	CaptureTarget
}

type UnsubscribeWindow struct {
	WindowID uint32 `json:"windowId"`
}

type WindowVisibility struct {
	WindowID  uint32 `json:"windowId"`
	PID       int32  `json:"pid"`
	Minimized bool   `json:"minimized"`
}

type FocusWindow struct {
	WindowID uint32 `json:"windowId"`
	PID      int32  `json:"pid"`
}

type ResizeWindow struct {
	WindowID uint32 `json:"windowId"`
	PID      int32  `json:"pid"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	CaptureTarget
}

type CloseWindow struct {
	RequestID string `json:"requestId"`
	WindowID  uint32 `json:"windowId"`
	PID       int32  `json:"pid"`
}

type InputMouse struct {
	MouseEvent
}

type InputKey struct {
	KeyEvent
}

type InputText struct {
	TextEvent
}

type RequestPermissions struct{}

func (Hello) messageType() string              { return "hello" }
func (AppsSnapshot) messageType() string       { return "apps_snapshot" }
func (WindowsSnapshot) messageType() string    { return "windows_snapshot" }
func (WindowClosed) messageType() string       { return "window_closed" }
func (m CursorChanged) messageType() string    { return m.Type() }
func (CursorChanged) Type() string             { return "cursor_changed" }
func (Pong) messageType() string               { return "pong" }
func (Error) messageType() string              { return "error" }
func (CommandAckMessage) messageType() string  { return "command_ack" }
func (Ping) messageType() string               { return "ping" }
func (ListApps) messageType() string           { return "list_apps" }
func (LaunchApp) messageType() string          { return "launch_app" }
func (ListWindows) messageType() string        { return "list_windows" }
func (DropFiles) messageType() string          { return "drop_files" }
func (ListMenuBar) messageType() string        { return "list_menu_bar" }
func (MenuBarSnapshot) messageType() string    { return "menu_bar_snapshot" }
func (PressMenuItem) messageType() string      { return "press_menu_item" }
func (SubscribeWindow) messageType() string    { return "subscribe_window" }
func (UnsubscribeWindow) messageType() string  { return "unsubscribe_window" }
func (WindowVisibility) messageType() string   { return "window_visibility" }
func (FocusWindow) messageType() string        { return "focus_window" }
func (ResizeWindow) messageType() string       { return "resize_window" }
func (CloseWindow) messageType() string        { return "close_window" }
func (InputMouse) messageType() string         { return "input_mouse" }
func (InputKey) messageType() string           { return "input_key" }
func (InputText) messageType() string          { return "input_text" }
func (RequestPermissions) messageType() string { return "request_permissions" }

func EncodeMessage(msg Message) ([]byte, error) {
	payload, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	if bytes.Equal(payload, []byte("null")) {
		return nil, errors.New("missing protocol message")
	}
	// The wire format keeps the discriminator and the payload fields in one object.
	header := []byte(`{"type":"` + msg.messageType() + `"`)
	if len(payload) > 2 {
		header = append(header, ',')
	}
	return append(header, payload[1:]...), nil
}

func DecodeMessage(raw []byte) (Message, error) {
	var header struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		return nil, err
	}
	var msg Message
	switch header.Type {
	case (Hello{}).messageType():
		msg = &Hello{}
	case (AppsSnapshot{}).messageType():
		msg = &AppsSnapshot{}
	case (WindowsSnapshot{}).messageType():
		msg = &WindowsSnapshot{}
	case (WindowClosed{}).messageType():
		msg = &WindowClosed{}
	case (CursorChanged{}).Type():
		msg = &CursorChanged{}
	case (Pong{}).messageType():
		msg = &Pong{}
	case (Error{}).messageType():
		msg = &Error{}
	case (CommandAckMessage{}).messageType():
		msg = &CommandAckMessage{}
	case (Ping{}).messageType():
		msg = &Ping{}
	case (ListApps{}).messageType():
		msg = &ListApps{}
	case (LaunchApp{}).messageType():
		msg = &LaunchApp{}
	case (ListWindows{}).messageType():
		msg = &ListWindows{}
	case (DropFiles{}).messageType():
		msg = &DropFiles{}
	case (ListMenuBar{}).messageType():
		msg = &ListMenuBar{}
	case (MenuBarSnapshot{}).messageType():
		msg = &MenuBarSnapshot{}
	case (PressMenuItem{}).messageType():
		msg = &PressMenuItem{}
	case (SubscribeWindow{}).messageType():
		msg = &SubscribeWindow{}
	case (UnsubscribeWindow{}).messageType():
		msg = &UnsubscribeWindow{}
	case (WindowVisibility{}).messageType():
		msg = &WindowVisibility{}
	case (FocusWindow{}).messageType():
		msg = &FocusWindow{}
	case (ResizeWindow{}).messageType():
		msg = &ResizeWindow{}
	case (CloseWindow{}).messageType():
		msg = &CloseWindow{}
	case (InputMouse{}).messageType():
		msg = &InputMouse{}
	case (InputKey{}).messageType():
		msg = &InputKey{}
	case (InputText{}).messageType():
		msg = &InputText{}
	case (RequestPermissions{}).messageType():
		msg = &RequestPermissions{}
	default:
		return nil, fmt.Errorf("unknown protocol message type %q", header.Type)
	}
	if err := json.Unmarshal(raw, msg); err != nil {
		return nil, err
	}
	return msg, nil
}
