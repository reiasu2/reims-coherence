//go:build windows

package winhost

import (
	"fmt"
	"unicode"
	"unsafe"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

func currentModifiers() keyModifiers {
	pressed := func(vk uintptr) bool {
		state, _, _ := getKeyState.Call(vk)
		return int16(state) < 0
	}
	return keyModifiers{ctrl: pressed(0x11), alt: pressed(0x12), shift: pressed(0x10), cmd: pressed(0x5b) || pressed(0x5c)}
}

func messagePoint(lParam uintptr) winPoint {
	return winPoint{int32(int16(lParam)), int32(int16(lParam >> 16))}
}

func (w *nativeWindow) keyUsesText(vk uint32, mods keyModifiers) bool {
	if w.spec.InputMode != "host_ime" {
		return false
	}
	if _, sent := w.keys[vk]; sent {
		return false
	}
	character, _, _ := mapVirtualKey.Call(uintptr(vk), 2) // MAPVK_VK_TO_CHAR
	printable := character&0x80000000 != 0 || unicode.IsPrint(rune(character))
	return usesText(w.spec.InputMode, vk, printable, mods)
}

func (w *nativeWindow) key(vk uint32, down bool) {
	mods := currentModifiers()
	if down {
		if !w.keyUsesText(vk, mods) {
			w.keys[vk] = struct{}{}
			w.emitKey(vk, "down", mods)
		}
		return
	}
	if _, sent := w.keys[vk]; sent {
		delete(w.keys, vk)
		w.emitKey(vk, "up", mods)
	}
}

func (w *nativeWindow) emitKey(vk uint32, kind string, mods keyModifiers) {
	if cb := w.manager.cb.OnKey; cb != nil {
		ev := protocol.KeyEvent{WindowID: w.spec.WindowID, PID: w.spec.PID, Kind: kind, VKCode: vk, Modifiers: mods.names(w.spec.CtrlToCmd)}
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

func (w *nativeWindow) mouse(message uint32, wParam uintptr, pt winPoint) {
	switch message {
	case wmMouseWheel, wmMouseHWheel:
		// Wheel messages can arrive at the focused window beneath a no-activate popup.
		if !w.spec.IsPopup {
			var target uintptr
			if unsafe.Sizeof(uintptr(0)) == 8 {
				point := uint64(uint32(pt.x)) | uint64(uint32(pt.y))<<32
				target, _, _ = windowFromPoint.Call(uintptr(point))
			} else {
				target, _, _ = windowFromPoint.Call(uintptr(pt.x), uintptr(pt.y))
			}
			if entry, ok := windows.Load(target); ok {
				if popup := entry.(*nativeWindow); popup.manager == w.manager && popup.spec.IsPopup {
					w = popup
				}
			}
		}
		if ok, _, err := screenToClient.Call(w.hwnd, uintptr(unsafe.Pointer(&pt))); ok == 0 {
			w.manager.recordError(fmt.Errorf("convert window %d scroll position: %w", w.spec.WindowID, err))
			return
		}
		delta := int(int16(wParam >> 16))
		if message == wmMouseHWheel {
			w.emitMouse(pt, "scroll", "", 0, delta, 0)
		} else {
			w.emitMouse(pt, "scroll", "", 0, 0, delta)
		}
	case wmMouseMove:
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
		if w.frame.scaleMilli != 0 {
			width, height = w.frame.logicalSize()
		}
		x, y := clientToLogical(int(pt.x), int(pt.y), w.client.width(), w.client.height(), width, height)
		ev := protocol.MouseEvent{
			WindowID: w.spec.WindowID, PID: w.spec.PID, Kind: kind, X: x, Y: y,
			Button: button, ClickCount: clicks, DeltaX: deltaX, DeltaY: deltaY,
			Modifiers: currentModifiers().names(w.spec.CtrlToCmd),
		}
		w.manager.notify(func() { cb(ev) })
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
	w.releaseKeys()
	w.releaseButtons()
	w.releaseMouseCapture()
	w.pendingUTF = 0
}
