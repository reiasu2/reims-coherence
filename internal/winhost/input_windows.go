//go:build windows

package winhost

import (
	"fmt"
	"unicode"
	"unicode/utf16"
	"unsafe"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

func (w *nativeWindow) currentModifiers() keyModifiers {
	pressed := func(vk uintptr) bool {
		state, _, _ := getKeyState.Call(vk)
		return int16(state) < 0
	}
	mods := keyModifiers{ctrl: pressed(0x11), alt: pressed(0x12), shift: pressed(0x10), cmd: pressed(vkLeftWin) || pressed(vkRightWin)}
	return mods.withWinToCmd(w.spec.WinToCmd, w.manager.winOwner == w || w.owner != nil && w.manager.winOwner == w.owner)
}

func messagePoint(lParam uintptr) winPoint {
	return winPoint{int32(int16(lParam)), int32(int16(lParam >> 16))}
}

type physicalKey struct {
	vk, scanCode uint32
	extended     bool
}

func messageKey(vk uint32, lParam uintptr) physicalKey {
	key := physicalKey{vk: vk, scanCode: uint32(lParam>>16) & 0xff, extended: lParam&(1<<24) != 0}
	switch vk {
	case 0x10: // Shift uses distinct scan codes.
		key.vk = 0xa0
		if key.scanCode == 0x36 {
			key.vk = 0xa1
		}
	case 0x11: // Ctrl
		key.vk = 0xa2
		if key.extended {
			key.vk = 0xa3
		}
	case 0x12: // Alt
		key.vk = 0xa4
		if key.extended {
			key.vk = 0xa5
		}
	}
	return key
}

func (w *nativeWindow) keyUsesText(key physicalKey, mods keyModifiers) bool {
	if !usesText(w.spec.InputMode, key.vk, true, mods) {
		return false
	}
	if _, sent := w.keys[key]; sent {
		return false
	}
	if key.vk == 0xe5 { // VK_PROCESSKEY
		return true
	}
	var state [256]byte
	if ok, _, err := getKeyboardState.Call(uintptr(unsafe.Pointer(&state))); ok == 0 {
		w.manager.recordError(fmt.Errorf("get keyboard state: %w", err))
		return false
	}
	var chars [8]uint16
	// Probe the layout without consuming its dead-key state before TranslateMessage.
	count, _, _ := toUnicode.Call(uintptr(key.vk), uintptr(key.scanCode), uintptr(unsafe.Pointer(&state)),
		uintptr(unsafe.Pointer(&chars[0])), uintptr(len(chars)), 4)
	if int32(count) < 0 {
		return true
	}
	for _, r := range utf16.Decode(chars[:min(int32(count), int32(len(chars)))]) {
		if unicode.IsPrint(r) {
			return true
		}
	}
	return false
}

func (w *nativeWindow) key(key physicalKey, down bool) {
	mods := w.currentModifiers()
	if down {
		if !w.keyUsesText(key, mods) {
			w.keys[key] = struct{}{}
			w.emitKey(key, "down", mods)
		}
		return
	}
	if _, sent := w.keys[key]; sent {
		delete(w.keys, key)
		w.emitKey(key, "up", mods)
	}
}

func (w *nativeWindow) emitKey(key physicalKey, kind string, mods keyModifiers) {
	if cb := w.manager.cb.OnKey; cb != nil {
		ev := protocol.KeyEvent{
			WindowID: w.spec.WindowID, PID: w.spec.PID, Kind: kind, VKCode: key.vk,
			ScanCode: key.scanCode, Extended: key.extended, Modifiers: mods.names(w.spec.CtrlToCmd && isCtrlToCmdMappedKey(key.vk)),
		}
		w.manager.notify(func() { cb(ev) })
	}
}

func (w *nativeWindow) emitText(text string) {
	if cb := w.manager.cb.OnText; cb != nil {
		ev := protocol.TextEvent{WindowID: w.spec.WindowID, PID: w.spec.PID, Text: text}
		w.manager.notify(func() { cb(ev) })
	}
}

var mouseButtons = [3]string{"left", "right", "middle"}

func (w *nativeWindow) inFrame(pt winPoint) bool {
	if w.frame.scaleMilli == 0 {
		return true
	}
	x, y, width, height := w.frameRect()
	return int(pt.x) >= x && int(pt.x) < x+width && int(pt.y) >= y && int(pt.y) < y+height
}

func (w *nativeWindow) mouse(message uint32, wParam uintptr, pt winPoint) {
	switch message {
	case wmMouseWheel, wmMouseHWheel:
		// Wheel messages can arrive at the focused window beneath a no-activate popup.
		if !w.spec.IsPopup {
			if entry, ok := windows.Load(windowAtPoint(pt)); ok {
				if popup := entry.(*nativeWindow); popup.manager == w.manager && popup.spec.IsPopup {
					w = popup
				}
			}
		}
		if ok, _, err := screenToClient.Call(w.hwnd, uintptr(unsafe.Pointer(&pt))); ok == 0 {
			w.manager.recordError(fmt.Errorf("convert window %d scroll position: %w", w.spec.WindowID, err))
			return
		}
		if !w.inFrame(pt) {
			return
		}
		delta := int(int16(wParam >> 16))
		if message == wmMouseHWheel {
			w.emitMouse(pt, "scroll", "", 0, delta, 0)
		} else {
			w.emitMouse(pt, "scroll", "", 0, 0, delta)
		}
	case wmMouseMove:
		if w.buttons == [3]int{} && !w.inFrame(pt) {
			return
		}
		w.lastPoint = pt
		w.emitMouse(pt, "move", "", 0, 0, 0)
	default:
		button := 0
		if message >= wmMiddleDown {
			button = 2
		} else if message >= wmRightDown {
			button = 1
		}
		w.lastPoint = pt
		if message == wmLeftUp || message == wmRightUp || message == wmMiddleUp {
			if clicks := w.buttons[button]; clicks != 0 {
				w.buttons[button] = 0
				w.emitMouse(pt, "up", mouseButtons[button], clicks, 0, 0)
				if w.buttons == [3]int{} {
					w.releaseMouseCapture()
				}
			}
			return
		}
		if !w.inFrame(pt) {
			return
		}
		if w.buttons == [3]int{} {
			setCapture.Call(w.hwnd)
		}
		clicks := 1
		if message == wmLeftDouble || message == wmRightDouble || message == wmMiddleDouble {
			clicks = 2
		}
		w.buttons[button] = clicks
		w.emitMouse(pt, "down", mouseButtons[button], clicks, 0, 0)
	}
}

func (w *nativeWindow) emitMouse(pt winPoint, kind, button string, clicks, deltaX, deltaY int) {
	if cb := w.manager.cb.OnMouse; cb != nil {
		width, height := float64(w.spec.Width), float64(w.spec.Height)
		dstX, dstY, dstW, dstH := 0, 0, w.client.width(), w.client.height()
		if w.frame.scaleMilli != 0 {
			width, height = w.framePoints()
			dstX, dstY, dstW, dstH = w.frameRect()
		}
		x, y := clientToLogical(int(pt.x), int(pt.y), dstX, dstY, dstW, dstH, width, height)
		ev := protocol.MouseEvent{
			WindowID: w.spec.WindowID, PID: w.spec.PID, Kind: kind, X: x, Y: y,
			Button: button, ClickCount: clicks, DeltaX: deltaX, DeltaY: deltaY,
			Modifiers: w.currentModifiers().names(false),
		}
		switch kind {
		case "scroll":
			w.manager.enqueueCallback(callbackEntry{windowID: ev.WindowID, kind: callbackMouseScroll, mouse: ev})
		case "move":
			w.manager.enqueueCallback(callbackEntry{run: func() { cb(ev) }, windowID: ev.WindowID, kind: callbackMouseMove})
		default:
			w.manager.notify(func() { cb(ev) })
		}
	}
}

func (w *nativeWindow) releaseKeys() {
	for vk := range w.keys {
		w.emitKey(vk, "up", keyModifiers{})
	}
	clear(w.keys)
}

func (w *nativeWindow) releaseButtons() {
	for button, clicks := range w.buttons {
		if clicks != 0 {
			w.emitMouse(w.lastPoint, "up", mouseButtons[button], clicks, 0, 0)
		}
	}
	w.buttons = [3]int{}
}

func (w *nativeWindow) releaseMouseCapture() {
	if hwnd, _, _ := getCapture.Call(); hwnd == w.hwnd {
		if ok, _, err := releaseCapture.Call(); ok == 0 {
			w.manager.recordError(fmt.Errorf("release window %d mouse capture: %w", w.spec.WindowID, err))
		}
	}
}

func (w *nativeWindow) releaseInputs() {
	w.pendingDrag = false
	w.releaseKeys()
	w.releaseWinKeys()
	w.releaseButtons()
	w.releaseMouseCapture()
	w.pendingUTF = 0
}
