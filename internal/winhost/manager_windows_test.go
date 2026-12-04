//go:build windows

package winhost

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

func TestWindowsManagerLifecycle(t *testing.T) {
	type closedWindow struct {
		id        uint32
		pid       int32
		byUser    bool
		stillOpen bool
	}
	const count = 9
	closed := make(chan closedWindow, count)
	resized := make(chan [4]int, count)
	var mgr Manager
	mgr = NewManager(Callbacks{
		OnClose: func(id uint32, pid int32, byUser bool) {
			closed <- closedWindow{id, pid, byUser, mgr.HasWindow(id)}
		},
		OnResize: func(id uint32, pid int32, width, height int) {
			resized <- [4]int{int(id), int(pid), width, height}
		},
	})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	m := mgr.(*windowsManager)
	frame := protocol.FramePacket{
		Width: 2, Height: 2, ScaleMilli: 2000, Format: protocol.FrameFormatBGRA32,
		Payload: bytes.Repeat([]byte{40, 80, 160, 255}, 4),
	}
	var wg sync.WaitGroup
	for id := uint32(1); id <= count; id++ {
		wg.Go(func() {
			spec := WindowSpec{
				WindowID: id, PID: int32(id) + 100, Title: "Coherence", Width: 260, Height: 180,
				X: int(id) * 15, Y: int(id) * 15, HasPosition: true, IsPopup: id%3 == 0,
				Borderless: id%3 == 2, InputMode: "host_ime",
			}
			if err := mgr.OpenWindow(spec); err != nil {
				t.Errorf("open %d: %v", id, err)
				return
			}
			f := frame
			f.WindowID = id
			if err := mgr.PushFrame(f); err != nil {
				t.Errorf("push %d: %v", id, err)
			}
			if !mgr.HasWindow(id) {
				t.Errorf("window %d is missing", id)
			}
			spec.Title = "Updated Coherence"
			spec.Width += 30
			if err := mgr.UpdateWindow(spec); err != nil {
				t.Errorf("update %d: %v", id, err)
			}
		})
	}
	wg.Wait()
	if ids := mgr.OpenWindowIDs(); !slices.Equal(ids, []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9}) {
		t.Fatalf("open windows = %v", ids)
	}

	handles := make([]uintptr, count+1)
	handles[0] = m.wake
	readTitle := user32.NewProc("GetWindowTextW")
	updateNative := user32.NewProc("UpdateWindow")
	if err := m.submit(func() error {
		for id, w := range m.open {
			handles[id] = w.hwnd
			wantStyle, wantEx := w.spec.styles()
			style, _, _ := getWindowLong.Call(w.hwnd, gwlStyle)
			ex, _, _ := getWindowLong.Call(w.hwnd, gwlExStyle)
			if uint32(style)&(wsPopup|wsOverlappedWindow|wsVisible) != uint32(wantStyle)|wsVisible ||
				ex&(wsExTopmost|wsExNoActivate|wsExToolWindow) != wantEx {
				return fmt.Errorf("window %d unexpected styles %#x / %#x", id, style, ex)
			}
			if w.client.width() != w.toPixels(290) || w.client.height() != w.toPixels(180) {
				return fmt.Errorf("window %d client size %dx%d at %d DPI", id, w.client.width(), w.client.height(), w.dpi)
			}
			title := make([]uint16, 32)
			length, _, err := readTitle.Call(w.hwnd, uintptr(unsafe.Pointer(&title[0])), uintptr(len(title)))
			if length != uintptr(len("Updated Coherence")) || title[0] != 'U' {
				return fmt.Errorf("window %d did not get its updated title: %v", id, err)
			}
			if w.frame.scaleMilli != 2000 || w.frame.width != 2 || !bytes.Equal(w.frame.pixels, frame.Payload) {
				return fmt.Errorf("window %d cached unexpected frame %+v", id, w.frame)
			}
			if ok, _, err := updateNative.Call(w.hwnd); ok == 0 {
				return fmt.Errorf("paint window %d: %w", id, err)
			}
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}

	mgr.SetPreferences(protocol.Preferences{WindowStyle: "borderless", InputMode: "passthrough", CtrlToCmd: true})
	if err := m.submit(func() error {
		for id, w := range m.open {
			style, _, _ := getWindowLong.Call(w.hwnd, gwlStyle)
			if !w.spec.Borderless || w.spec.InputMode != "passthrough" || !w.spec.CtrlToCmd || style&wsPopup == 0 {
				return fmt.Errorf("window %d did not switch preferences", id)
			}
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	mgr.SetPreferences(protocol.Preferences{WindowStyle: "native", InputMode: "host_ime"})
	if err := m.submit(func() error {
		w := m.open[1]
		for range 2 {
			if err := w.placeClient(false, true, false, false, w.toPixels(310), w.toPixels(190)); err != nil {
				return err
			}
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-resized:
		if ev != [4]int{1, 101, 310, 190} {
			t.Fatalf("unexpected resize callback %v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for resize callback")
	}
	if ok, _, err := postMessage.Call(handles[1], wmClose, 0, 0); ok == 0 {
		t.Fatalf("post user close: %v", err)
	}
	for id := uint32(2); id < count; id++ {
		wg.Go(func() {
			if err := mgr.CloseWindow(id); err != nil {
				t.Errorf("close %d: %v", id, err)
			}
		})
	}
	wg.Wait()

	checkClosed := func(n int, wantUserClose bool) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for range n {
			select {
			case ev := <-closed:
				if ev.pid != int32(ev.id)+100 || ev.byUser != (ev.id == 1 && wantUserClose) || ev.stillOpen {
					t.Errorf("unexpected close callback %+v", ev)
				}
			case <-deadline:
				t.Fatal("timed out waiting for close callbacks")
			}
		}
	}
	checkClosed(count-1, true)
	if ids := mgr.OpenWindowIDs(); !slices.Equal(ids, []uint32{count}) {
		t.Fatalf("remaining windows = %v", ids)
	}
	for range 3 {
		wg.Go(func() {
			if err := mgr.Close(); err != nil {
				t.Errorf("manager close: %v", err)
			}
		})
	}
	wg.Wait()
	checkClosed(1, false)
	select {
	case ev := <-resized:
		t.Errorf("duplicate resize callback %v", ev)
	default:
	}
	select {
	case <-m.done:
	default:
		t.Fatal("UI loop is still running")
	}
	isWindow := user32.NewProc("IsWindow")
	for _, hwnd := range handles {
		if exists, _, _ := isWindow.Call(hwnd); exists != 0 {
			t.Errorf("window %#x survived shutdown", hwnd)
		}
	}
	if err := mgr.OpenWindow(WindowSpec{WindowID: 99, Width: 200, Height: 150}); !errors.Is(err, errClosed) {
		t.Errorf("OpenWindow after Close = %v", err)
	}
}

func TestWindowsInputMessages(t *testing.T) {
	type inputEvent struct {
		mouse protocol.MouseEvent
		key   protocol.KeyEvent
		text  protocol.TextEvent
	}
	events := make(chan inputEvent, 32)
	m := NewManager(Callbacks{
		OnMouse: func(ev protocol.MouseEvent) {
			if ev.Kind != "move" {
				events <- inputEvent{mouse: ev}
			}
		},
		OnKey:  func(ev protocol.KeyEvent) { events <- inputEvent{key: ev} },
		OnText: func(ev protocol.TextEvent) { events <- inputEvent{text: ev} },
	}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	spec := WindowSpec{WindowID: 42, PID: 123, Title: "Coherence Input", Width: 240, Height: 180, X: 30, Y: 30, IsPopup: true, InputMode: "host_ime"}
	if err := m.OpenWindow(spec); err != nil {
		t.Fatal(err)
	}
	frame := protocol.FramePacket{WindowID: 42, Width: 2, Height: 2, ScaleMilli: 2000, Format: protocol.FrameFormatBGRA32, Payload: make([]byte, 16)}
	if err := m.PushFrame(frame); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	expect := func(want inputEvent) {
		t.Helper()
		select {
		case ev := <-events:
			if !reflect.DeepEqual(ev, want) {
				t.Fatalf("received %#v, want %#v", ev, want)
			}
		case <-deadline:
			t.Fatalf("no callback for %#v", want)
		}
	}
	sendMessage := user32.NewProc("SendMessageW")
	if err := m.submit(func() error {
		w := m.open[42]
		ma, _, _ := sendMessage.Call(w.hwnd, wmMouseActivate, 0, 0)
		if ma != 3 {
			return fmt.Errorf("popup returned mouse activation code %d", ma)
		}
		sendMessage.Call(w.hwnd, wmLeftDouble, 0, 0)
		sendMessage.Call(w.hwnd, wmLeftUp, 0, 0)
		sendMessage.Call(w.hwnd, wmChar, '你', 0)
		sendMessage.Call(w.hwnd, wmIMEChar, '好', 0)
		sendMessage.Call(w.hwnd, wmKeyDown, 0x70, 0) // F1
		sendMessage.Call(w.hwnd, wmKeyUp, 0x70, 0)
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	expect(inputEvent{mouse: protocol.MouseEvent{WindowID: 42, PID: 123, Kind: "down", Button: "left", ClickCount: 2}})
	expect(inputEvent{mouse: protocol.MouseEvent{WindowID: 42, PID: 123, Kind: "up", Button: "left", ClickCount: 2}})
	expect(inputEvent{text: protocol.TextEvent{WindowID: 42, PID: 123, Text: "你"}})
	expect(inputEvent{text: protocol.TextEvent{WindowID: 42, PID: 123, Text: "好"}})
	expect(inputEvent{key: protocol.KeyEvent{WindowID: 42, PID: 123, Kind: "down", VKCode: 0x70}})
	expect(inputEvent{key: protocol.KeyEvent{WindowID: 42, PID: 123, Kind: "up", VKCode: 0x70}})

	spec.InputMode = "passthrough"
	if err := m.UpdateWindow(spec); err != nil {
		t.Fatal(err)
	}
	if err := m.submit(func() error {
		hwnd := m.open[42].hwnd
		sendMessage.Call(hwnd, wmKeyDown, 'A', 0)
		sendMessage.Call(hwnd, wmChar, 'a', 0)
		sendMessage.Call(hwnd, wmKeyUp, 'A', 0)
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	expect(inputEvent{key: protocol.KeyEvent{WindowID: 42, PID: 123, Kind: "down", VKCode: 'A'}})
	expect(inputEvent{key: protocol.KeyEvent{WindowID: 42, PID: 123, Kind: "up", VKCode: 'A'}})
}
