package winhost

import (
	"fmt"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

func TestWindowsTrayShellLifecycle(t *testing.T) {
	class := syscall.StringToUTF16Ptr("Shell_TrayWnd")
	if hwnd, _, _ := user32.NewProc("FindWindowW").Call(uintptr(unsafe.Pointer(class)), 0); hwnd == 0 {
		t.Skip("Explorer taskbar is unavailable")
	}
	m := NewManager(Callbacks{}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	m.SetTrayState(TrayState{Enabled: true})
	m.SetTrayState(TrayState{Enabled: true, Connected: true, Windows: []TrayWindow{{ID: 1, Open: true}}})
	if err := m.submit(func() error {
		if !m.trayAdded || m.trayIcon == 0 || m.trayTip != "macOS 应用融合 · 已连接 (1 个融合窗)" || m.taskbarCreated == 0 {
			return fmt.Errorf("tray icon or tooltip missing: added=%t, icon=%#x, tip=%q", m.trayAdded, m.trayIcon, m.trayTip)
		}
		data := notifyIconData{size: uint32(unsafe.Sizeof(notifyIconData{})), hwnd: m.wake, id: trayIconID}
		if ok, _, _ := shellNotifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&data))); ok == 0 {
			return fmt.Errorf("delete tray icon before simulating TaskbarCreated")
		}
		icon := m.trayIcon
		sendMessage.Call(m.wake, uintptr(m.taskbarCreated), 0, 0)
		if !m.trayAdded || m.trayIcon != icon || m.trayTip == "" {
			return fmt.Errorf("TaskbarCreated did not restore the tray icon and tooltip")
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	m.SetTrayState(TrayState{})
	if err := m.submit(func() error {
		if m.trayAdded || m.trayIcon != 0 {
			return fmt.Errorf("disabling the tray left icon %#x registered=%t", m.trayIcon, m.trayAdded)
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsNotifyIconLayoutAndMenu(t *testing.T) {
	want := uintptr(956)
	if unsafe.Sizeof(uintptr(0)) == 8 {
		want = 976
	}
	if size := unsafe.Sizeof(notifyIconData{}); size != want {
		t.Fatalf("NOTIFYICONDATAW size = %d, want %d", size, want)
	}
	icon, err := createTrayIcon()
	if err != nil {
		t.Fatal(err)
	}
	if ok, _, err := destroyIcon.Call(icon); ok == 0 {
		t.Fatalf("destroy tray icon: %v", err)
	}

	state := TrayState{
		Connected: true, Windows: []TrayWindow{{ID: 1, AppName: "R&D", Open: true}},
		Preferences: protocol.Preferences{WinToCmd: true, RememberWindowLayout: true},
	}
	var commands []trayMenuItem
	menu, err := createTrayMenu(state.menuItems(), &commands)
	if err != nil {
		t.Fatal(err)
	}
	defer destroyMenu.Call(menu)
	if len(commands) != 9 || commands[0].action != trayFocus || commands[1].action != trayRetract ||
		commands[7].action != trayToggleVM || commands[8].action != trayRetractAll {
		t.Fatalf("native menu command mapping = %+v", commands)
	}
	keys := []string{"autoHideVMWindow", "winToCmd", "autoPopOutNewWindows", "rememberWindowLayout", "fileDropEnabled"}
	toggled := make(chan string, len(keys))
	m := NewManager(Callbacks{OnTrayTogglePreference: func(key string) { toggled <- key }}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	getMenuState := user32.NewProc("GetMenuState")
	for i, key := range keys {
		item := commands[i+2]
		if item.action != trayTogglePreference || item.preference != key {
			t.Fatalf("command %d = %+v, want preference %s", i+3, item, key)
		}
		flags, _, _ := getMenuState.Call(menu, uintptr(i+3), 0)
		if uint32(flags) == 0xffffffff || (flags&mfChecked != 0) != (i == 1 || i == 3) {
			t.Fatalf("menu state for %s = %#x", key, flags)
		}
		if err := m.submit(func() error { return m.runTrayCommand(item) }, false); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-toggled:
			if got != key {
				t.Fatalf("toggle callback = %q, want %q", got, key)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("missing toggle callback for %s", key)
		}
	}
}

func TestWindowsSystemMenuRetractAndAltF4(t *testing.T) {
	got := make(chan string, 3)
	m := NewManager(Callbacks{
		OnRetract:    func(id uint32, pid int32) { got <- fmt.Sprintf("retract %d/%d", id, pid) },
		OnRetractAll: func() { got <- "retract all" },
		OnClose: func(id uint32, pid int32, byUser bool) {
			got <- fmt.Sprintf("closed %d/%d by user: %t", id, pid, byUser)
		},
	}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := m.OpenWindow(WindowSpec{WindowID: 1, PID: 42, Width: 200, Height: 140, Borderless: true}); err != nil {
		t.Fatal(err)
	}
	getMenuState := user32.NewProc("GetMenuState")
	var hwnd uintptr
	if err := m.submit(func() error {
		hwnd = m.open[1].hwnd
		menu, _, _ := getSystemMenu.Call(hwnd, 0)
		for _, command := range []uintptr{scRetractWindow, scRetractAll} {
			state, _, _ := getMenuState.Call(menu, command, 0)
			if uint32(state) == 0xffffffff {
				return fmt.Errorf("system menu missing command %#x", command)
			}
			sendMessage.Call(hwnd, wmSysCommand, command|3, 0)
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	if ok, _, err := postMessage.Call(hwnd, wmSysKeyDown, 0x20, 1<<29); ok == 0 {
		t.Fatalf("post Alt+Space: %v", err)
	}
	getGUIThreadInfo := user32.NewProc("GetGUIThreadInfo")
	var info struct {
		size, flags                       uint32
		active, focus, capture, menuOwner uintptr
		moveSize, caret                   uintptr
		caretRect                         winRect
	}
	info.size = uint32(unsafe.Sizeof(info))
	const guiSystemMenuMode = 0x0008
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ok, _, _ := getGUIThreadInfo.Call(m.threadID, uintptr(unsafe.Pointer(&info))); ok != 0 &&
			info.flags&guiSystemMenuMode != 0 && info.menuOwner == hwnd {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	const wmCancelMode = 0x001f
	postMessage.Call(hwnd, wmCancelMode, 0, 0)
	if info.flags&guiSystemMenuMode == 0 || info.menuOwner != hwnd {
		t.Fatal("Alt+Space did not open the native system menu")
	}
	if ok, _, err := postMessage.Call(hwnd, wmSysKeyDown, 0x73, 1<<29); ok == 0 {
		t.Fatalf("post Alt+F4: %v", err)
	}
	for _, want := range []string{"retract 1/42", "retract all", "closed 1/42 by user: true"} {
		select {
		case event := <-got:
			if event != want {
				t.Fatalf("callback = %q, want %q", event, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("missing callback %q", want)
		}
	}
}
