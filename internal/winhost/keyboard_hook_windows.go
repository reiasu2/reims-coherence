//go:build windows

package winhost

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	setWindowsHook       = user32.NewProc("SetWindowsHookExW")
	unhookWindowsHook    = user32.NewProc("UnhookWindowsHookEx")
	callNextHook         = user32.NewProc("CallNextHookEx")
	getForegroundWindow  = user32.NewProc("GetForegroundWindow")
	getCurrentThreadID   = kernel32.NewProc("GetCurrentThreadId")
	keyboardHookCallback = syscall.NewCallback(keyboardHook)
)

type keyboardHookEvent struct {
	vk, scanCode, flags, time uint32
	extraInfo                 uintptr
}

func (m *windowsManager) refreshKeyboardHook() {
	for _, w := range m.open {
		if w.spec.IsPopup || !w.spec.WinToCmd {
			continue
		}
		if m.keyboardHook == 0 {
			hook, _, err := setWindowsHook.Call(13, keyboardHookCallback, m.instance, 0) // WH_KEYBOARD_LL
			if hook == 0 {
				m.recordError(fmt.Errorf("install Win to Cmd hook: %w", err))
			}
			m.keyboardHook = hook
		}
		return
	}
	m.stopKeyboardHook()
}

func (m *windowsManager) stopKeyboardHook() {
	if m.keyboardHook != 0 {
		if ok, _, err := unhookWindowsHook.Call(m.keyboardHook); ok == 0 {
			m.recordError(fmt.Errorf("remove Win to Cmd hook: %w", err))
			return
		}
		m.keyboardHook = 0
	}
}

func keyboardHook(code int32, message, lParam uintptr) uintptr {
	if code == 0 { // HC_ACTION
		var event keyboardHookEvent
		moveMemory.Call(uintptr(unsafe.Pointer(&event)), lParam, unsafe.Sizeof(event))
		if event.flags&0x10 == 0 && (event.vk == vkLeftWin || event.vk == vkRightWin) { // LLKHF_INJECTED
			hwnd, _, _ := getForegroundWindow.Call()
			if entry, ok := windows.Load(hwnd); ok {
				w := entry.(*nativeWindow)
				threadID, _, _ := getCurrentThreadID.Call()
				if w.manager.threadID == threadID && w.manager.open[w.spec.WindowID] == w && !w.spec.IsPopup && w.spec.WinToCmd {
					key := physicalKey{vk: event.vk, scanCode: event.scanCode, extended: event.flags&1 != 0}
					w.mappedWinKey(key, message == wmKeyDown || message == wmSysKeyDown)
					return 1
				}
			}
		}
	}
	next, _, _ := callNextHook.Call(0, uintptr(code), message, lParam)
	return next
}

func (w *nativeWindow) mappedWinKey(key physicalKey, down bool) {
	m := w.manager
	index := key.vk - vkLeftWin
	if down {
		if m.winOwner != nil && m.winOwner != w {
			m.winOwner.releaseWinKeys()
		}
		if m.winDown[index].vk == 0 {
			m.winOwner = w
			m.winDown[index] = key
			w.emitKey(key, "down", w.currentModifiers())
		}
	} else if m.winOwner == w && m.winDown[index].vk != 0 {
		m.winDown[index] = physicalKey{}
		if m.winDown == [2]physicalKey{} {
			m.winOwner = nil
		}
		w.emitKey(key, "up", w.currentModifiers())
	}
}

func (w *nativeWindow) releaseWinKeys() {
	m := w.manager
	if m.winOwner != w {
		return
	}
	for i, key := range m.winDown {
		if key.vk != 0 {
			m.winDown[i] = physicalKey{}
			w.emitKey(key, "up", keyModifiers{cmd: m.winDown != [2]physicalKey{}})
		}
	}
	m.winOwner = nil
}
