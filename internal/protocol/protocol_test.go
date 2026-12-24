package protocol

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"testing"
)

func TestFrameWireFormat(t *testing.T) {
	want, err := hex.DecodeString("5243465201020304000004000000030000000003000007d000000001aabb")
	if err != nil {
		t.Fatal(err)
	}
	packet := FramePacket{
		WindowID: 0x01020304, Width: 1024, Height: 768, Format: FrameFormatJPEG,
		ScaleMilli: 2000, Flags: FrameFlagPopup, Payload: []byte{0xaa, 0xbb},
	}
	if raw := EncodeFrame(packet); !bytes.Equal(raw, want) {
		t.Fatalf("encoded frame = %x", raw)
	}
	got, err := DecodeFrame(want)
	if err != nil || !reflect.DeepEqual(packet, got) {
		t.Fatalf("decoded frame = %+v, %v", got, err)
	}
	for _, format := range []uint32{FrameFormatPNG, FrameFormatBGRA32, FrameFormatJPEG, FrameFormatZlibBGRA32} {
		packet.Format = format
		got, err := DecodeFrame(EncodeFrame(packet))
		if err != nil || got.Format != format {
			t.Fatalf("format %d: %+v, %v", format, got, err)
		}
	}
}

func TestDecodeFrameRejectsInvalidHeader(t *testing.T) {
	for _, raw := range [][]byte{
		nil,
		[]byte(FrameMagic),
		make([]byte, FrameHeaderBytes),
		EncodeFrame(FramePacket{Width: 1, Height: 1, Format: 6}),
	} {
		if _, err := DecodeFrame(raw); err == nil {
			t.Errorf("accepted %x", raw)
		}
	}
}

func TestDirtyJPEGWireFormat(t *testing.T) {
	frame := FramePacket{
		WindowID: 42, Width: 1024, Height: 768, Format: FrameFormatDirtyJPEG, ScaleMilli: 1000,
		DirtyX: 256, DirtyY: 128, DirtyW: 768, DirtyH: 640, Payload: []byte{0xff, 0xd8, 0xff, 0xd9},
	}
	want, err := hex.DecodeString("524346520000002a000004000000030000000005000003e80000000000000100000000800000030000000280ffd8ffd9")
	if err != nil {
		t.Fatal(err)
	}
	if raw := EncodeFrame(frame); !bytes.Equal(raw, want) {
		t.Fatalf("encoded dirty frame = %x, want %x", raw, want)
	}
	if got, err := DecodeFrame(want); err != nil || !reflect.DeepEqual(frame, got) {
		t.Fatalf("decoded dirty frame = %+v, %v", got, err)
	}
	for i := FrameHeaderBytes; i < dirtyFrameHeaderBytes; i++ {
		if _, err := DecodeFrame(want[:i]); err == nil {
			t.Errorf("accepted %d-byte dirty header", i)
		}
	}
	for _, rect := range [][4]uint32{
		{256, 128, 769, 640}, {256, 129, 768, 640}, {0, 0, 0, 1}, {0, 0, 1, 0},
		{^uint32(0), 0, 2, 1}, {0, ^uint32(0), 1, 2},
	} {
		invalid := frame
		invalid.DirtyX, invalid.DirtyY, invalid.DirtyW, invalid.DirtyH = rect[0], rect[1], rect[2], rect[3]
		if raw := EncodeFrame(invalid); raw != nil {
			t.Errorf("encoded invalid dirty rectangle %v", rect)
		}
		raw := bytes.Clone(want)
		for i, word := range rect {
			binary.BigEndian.PutUint32(raw[FrameHeaderBytes+4*i:], word)
		}
		if _, err := DecodeFrame(raw); err == nil {
			t.Errorf("decoded invalid dirty rectangle %v", rect)
		}
	}
}

func TestDecodeFramePixelBudget(t *testing.T) {
	frame := FramePacket{Width: 4096, Height: 2160, Format: FrameFormatPNG}
	if _, err := DecodeFrame(EncodeFrame(frame)); err != nil {
		t.Fatalf("rejected frame at pixel limit: %v", err)
	}
	for _, dimensions := range [][2]uint32{
		{MaxFrameDim + 1, 1}, {1, MaxFrameDim + 1}, {4096, 2161}, {0, 1},
	} {
		frame.Width, frame.Height = dimensions[0], dimensions[1]
		if _, err := DecodeFrame(EncodeFrame(frame)); err == nil {
			t.Errorf("accepted %dx%d", frame.Width, frame.Height)
		}
	}
}

func TestMessageWireFormat(t *testing.T) {
	for _, tc := range []struct {
		msg Message
		raw string
	}{
		{&Hello{AgentInfo{AgentVersion: "0.1.0", HostName: "macOS", MacOSVersion: "15.4", Arch: "x86_64", Permissions: Permissions{true, true}}}, `{"type":"hello","agentVersion":"0.1.0","hostName":"macOS","macOSVersion":"15.4","arch":"x86_64","permissions":{"screenRecording":true,"accessibility":true}}`},
		{&Hello{AgentInfo{AgentVersion: "0.1.12", HostName: "macOS", MacOSVersion: "26.7", Arch: "x86_64", Permissions: Permissions{true, true}, StageManagerEnabled: true}}, `{"type":"hello","agentVersion":"0.1.12","hostName":"macOS","macOSVersion":"26.7","arch":"x86_64","permissions":{"screenRecording":true,"accessibility":true},"stageManagerEnabled":true}`},
		{&AppsSnapshot{"list", []GuestApp{{"com.apple.Safari", "Safari", "/Applications/Safari.app", ""}}}, `{"type":"apps_snapshot","requestId":"list","apps":[{"bundleId":"com.apple.Safari","name":"Safari","path":"/Applications/Safari.app"}]}`},
		{&WindowsSnapshot{ActivePID: 123, Windows: []GuestWindow{}}, `{"type":"windows_snapshot","activePid":123,"windows":[]}`},
		{&WindowClosed{42}, `{"type":"window_closed","windowId":42}`},
		{&CursorChanged{Cursor: "ibeam"}, `{"type":"cursor_changed","cursor":"ibeam"}`},
		{&Pong{1733300000}, `{"type":"pong","ts":1733300000}`},
		{&Error{"launch", "failed", "error text"}, `{"type":"error","requestId":"launch","code":"failed","message":"error text"}`},
		{&CommandAckMessage{"command", true, 123, 42, "", ""}, `{"type":"command_ack","requestId":"command","ok":true,"pid":123,"windowId":42}`},
		{&Ping{1733300000}, `{"type":"ping","ts":1733300000}`},
		{&ListApps{"list", true}, `{"type":"list_apps","requestId":"list","includeIcons":true}`},
		{&LaunchApp{"launch", "com.apple.Safari", "", []string{}}, `{"type":"launch_app","requestId":"launch","bundleId":"com.apple.Safari","path":"","args":[]}`},
		{&ListWindows{"list"}, `{"type":"list_windows","requestId":"list"}`},
		{&DropFiles{RequestID: "drop", WindowID: 42, PID: 123, Files: []DroppedFile{{Name: "a.png", DataBase64: "AQI="}}}, `{"type":"drop_files","requestId":"drop","windowId":42,"pid":123,"files":[{"name":"a.png","dataBase64":"AQI="}]}`},
		{&DropFiles{RequestID: "drop", WindowID: 42, PID: 123, DropID: "abc123", Files: []DroppedFile{{Name: "a.png", Size: 2}}}, `{"type":"drop_files","requestId":"drop","windowId":42,"pid":123,"dropId":"abc123","files":[{"name":"a.png","size":2}]}`},
		{&ListMenuBar{"list", 123}, `{"type":"list_menu_bar","requestId":"list","pid":123}`},
		{&MenuBarSnapshot{"list", 123, []MenuItem{{Title: "File", Enabled: true, Path: []int{1}, Children: []MenuItem{{Title: "New", Enabled: true, Shortcut: "⌘N", Path: []int{1, 0}, Children: []MenuItem{}}, {Separator: true, Path: []int{1, 1}, Children: []MenuItem{}}}}}}, `{"type":"menu_bar_snapshot","requestId":"list","pid":123,"menus":[{"title":"File","enabled":true,"separator":false,"shortcut":"","path":[1],"children":[{"title":"New","enabled":true,"separator":false,"shortcut":"⌘N","path":[1,0],"children":[]},{"title":"","enabled":false,"separator":true,"shortcut":"","path":[1,1],"children":[]}]}]}`},
		{&PressMenuItem{"press", 123, []int{1, 0}}, `{"type":"press_menu_item","requestId":"press","pid":123,"path":[1,0]}`},
		{&SubscribeWindow{"subscribe", 42, 123, true, 20, "png", CaptureTarget{}}, `{"type":"subscribe_window","requestId":"subscribe","windowId":42,"pid":123,"followPopups":true,"maxFps":20,"format":"png"}`},
		{&SubscribeWindow{"subscribe", 42, 123, true, 20, "png", CaptureTarget{1500, 1200, 900}}, `{"type":"subscribe_window","requestId":"subscribe","windowId":42,"pid":123,"followPopups":true,"maxFps":20,"format":"png","targetScaleMilli":1500,"targetPixelWidth":1200,"targetPixelHeight":900}`},
		{&UnsubscribeWindow{42}, `{"type":"unsubscribe_window","windowId":42}`},
		{&WindowVisibility{42, 123, true}, `{"type":"window_visibility","windowId":42,"pid":123,"minimized":true}`},
		{&WindowVisibility{42, 123, false}, `{"type":"window_visibility","windowId":42,"pid":123,"minimized":false}`},
		{&FocusWindow{42, 123}, `{"type":"focus_window","windowId":42,"pid":123}`},
		{&ResizeWindow{42, 123, 1024, 768, CaptureTarget{}}, `{"type":"resize_window","windowId":42,"pid":123,"width":1024,"height":768}`},
		{&ResizeWindow{42, 123, 1024, 768, CaptureTarget{TargetScaleMilli: 2000}}, `{"type":"resize_window","windowId":42,"pid":123,"width":1024,"height":768,"targetScaleMilli":2000}`},
		{&ResizeWindow{42, 123, 801, 600, CaptureTarget{1250, 1001, 750}}, `{"type":"resize_window","windowId":42,"pid":123,"width":801,"height":600,"targetScaleMilli":1250,"targetPixelWidth":1001,"targetPixelHeight":750}`},
		{&CloseWindow{"close", 42, 123}, `{"type":"close_window","requestId":"close","windowId":42,"pid":123}`},
		{&InputMouse{MouseEvent{WindowID: 42, PID: 123, Kind: "down", X: 120.5, Y: 80, Button: "left", ClickCount: 1}}, `{"type":"input_mouse","windowId":42,"pid":123,"kind":"down","x":120.5,"y":80,"button":"left","clickCount":1}`},
		{&InputKey{KeyEvent{42, 123, "down", 67, 46, true, "c", []string{"cmd"}}}, `{"type":"input_key","windowId":42,"pid":123,"kind":"down","vkCode":67,"scanCode":46,"extended":true,"text":"c","modifiers":["cmd"]}`},
		{&InputText{TextEvent{42, 123, "你好"}}, `{"type":"input_text","windowId":42,"pid":123,"text":"你好"}`},
		{&RequestPermissions{}, `{"type":"request_permissions"}`},
	} {
		t.Run(tc.msg.messageType(), func(t *testing.T) {
			raw, err := EncodeMessage(tc.msg)
			if err != nil || string(raw) != tc.raw {
				t.Fatalf("encoded %s, %v", raw, err)
			}
			got, err := DecodeMessage([]byte(tc.raw))
			if err != nil || !reflect.DeepEqual(got, tc.msg) {
				t.Fatalf("decoded %+v, %v", got, err)
			}
		})
	}
}

func TestMessageRejectsInvalidEnvelope(t *testing.T) {
	for _, raw := range []string{`{`, `null`, `[]`, `{}`, `{"type":"unknown"}`, `{"type":"ping","ts":"now"}`, `{"type":"window_closed","windowId":-1}`} {
		if _, err := DecodeMessage([]byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if _, err := EncodeMessage((*Hello)(nil)); err == nil {
		t.Error("encoded a nil message")
	}
	if raw, err := json.Marshal(CustomApp{ID: "one", Name: "Safari"}); err != nil || string(raw) != `{"id":"one","name":"Safari"}` {
		t.Fatalf("custom app = %s, %v", raw, err)
	}
}
