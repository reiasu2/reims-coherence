//go:build windows

package winhost

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"slices"
	"strings"
	"syscall"
	"unsafe"
)

const (
	wmTray     = 0x8002
	trayIconID = 1

	nimAdd     = 0
	nimModify  = 1
	nimDelete  = 2
	nifMessage = 1
	nifIcon    = 2
	nifTip     = 4

	mfGrayed       = 0x0001
	mfChecked      = 0x0008
	mfPopup        = 0x0010
	mfSeparator    = 0x0800
	tpmRightButton = 0x0002
	tpmNoNotify    = 0x0080
	tpmReturnCmd   = 0x0100
)

var (
	registerWindowMessage = user32.NewProc("RegisterWindowMessageW")
	shellNotifyIcon       = shell32.NewProc("Shell_NotifyIconW")
	createPopupMenu       = user32.NewProc("CreatePopupMenu")
	trackPopupMenu        = user32.NewProc("TrackPopupMenuEx")
	destroyMenu           = user32.NewProc("DestroyMenu")
	endMenu               = user32.NewProc("EndMenu")
)

type notifyIconData struct {
	size                uint32
	hwnd                uintptr
	id, flags, callback uint32
	icon                uintptr
	tip                 [128]uint16
	state, stateMask    uint32
	info                [256]uint16
	version             uint32
	infoTitle           [64]uint16
	infoFlags           uint32
	guid                [16]byte
	balloonIcon         uintptr
}

func registerTaskbarCreated() uint32 {
	name := syscall.StringToUTF16Ptr("TaskbarCreated")
	message, _, err := registerWindowMessage.Call(uintptr(unsafe.Pointer(name)))
	if message == 0 {
		log.Printf("Coherence: register TaskbarCreated: %v", err)
	}
	return uint32(message)
}

func (m *windowsManager) SetTrayState(state TrayState) {
	state.Windows = slices.Clone(state.Windows)
	state.Apps = slices.Clone(state.Apps)
	m.pendingMu.Lock()
	if m.wake == 0 || m.pendingStopped {
		m.pendingMu.Unlock()
		return
	}
	m.pendingTray = &state
	err := m.postWake()
	m.pendingMu.Unlock()
	m.recordError(err)
}

func (m *windowsManager) refreshTray() {
	if !m.trayState.Enabled {
		m.removeTray()
		return
	}
	if m.trayIcon == 0 {
		icon, err := createTrayIcon()
		if err != nil {
			m.recordError(err)
			return
		}
		m.trayIcon = icon
	}
	tip := m.trayState.status()
	if m.trayAdded && m.trayTip == tip {
		return
	}
	data := notifyIconData{
		size: uint32(unsafe.Sizeof(notifyIconData{})), hwnd: m.wake, id: trayIconID,
		flags: nifMessage | nifIcon | nifTip, callback: wmTray, icon: m.trayIcon,
	}
	copy(data.tip[:], syscall.StringToUTF16(tip))
	op := uintptr(nimAdd)
	if m.trayAdded {
		op = nimModify
	}
	ok, _, _ := shellNotifyIcon.Call(op, uintptr(unsafe.Pointer(&data)))
	m.trayAdded = ok != 0
	if m.trayAdded {
		m.trayTip = tip
	}
}

func (m *windowsManager) removeTray() {
	if m.trayMenuOpen {
		endMenu.Call()
	}
	if m.trayIcon != 0 {
		data := notifyIconData{size: uint32(unsafe.Sizeof(notifyIconData{})), hwnd: m.wake, id: trayIconID}
		shellNotifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&data)))
		m.trayAdded, m.trayTip = false, ""
		if ok, _, err := destroyIcon.Call(m.trayIcon); ok == 0 {
			m.recordError(fmt.Errorf("destroy tray icon: %w", err))
		}
		m.trayIcon = 0
	}
}

func createTrayIcon() (uintptr, error) {
	const size = 32
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for _, panel := range []struct {
		bounds       image.Rectangle
		border, fill color.NRGBA
	}{
		{image.Rect(2, 3, 23, 20), color.NRGBA{R: 92, G: 209, B: 242, A: 255}, color.NRGBA{R: 26, G: 75, B: 124, A: 255}},
		{image.Rect(9, 11, 30, 29), color.NRGBA{R: 244, G: 247, B: 255, A: 255}, color.NRGBA{R: 35, G: 99, B: 189, A: 255}},
	} {
		draw.Draw(img, panel.bounds, image.NewUniform(panel.border), image.Point{}, draw.Src)
		inner := panel.bounds.Inset(2)
		inner.Min.Y += 3
		draw.Draw(img, inner, image.NewUniform(panel.fill), image.Point{}, draw.Src)
	}
	var data bytes.Buffer
	if err := png.Encode(&data, img); err != nil {
		return 0, err
	}
	return createWindowIcon(data.Bytes(), size)
}

func (m *windowsManager) trayMessage(id, event uintptr) {
	if id != trayIconID || !m.trayState.Enabled || m.trayMenuOpen {
		return
	}
	switch event {
	case wmLeftUp, wmRightUp, wmContextMenu:
		m.recordError(m.showTrayMenu())
	}
}

func (m *windowsManager) showTrayMenu() error {
	var commands []trayMenuItem
	menu, err := createTrayMenu(m.trayState.menuItems(), &commands)
	if err != nil {
		return err
	}
	defer destroyMenu.Call(menu)
	var pt winPoint
	if ok, _, err := getCursorPos.Call(uintptr(unsafe.Pointer(&pt))); ok == 0 {
		return fmt.Errorf("get tray menu position: %w", err)
	}
	m.trayMenuOpen = true
	setForegroundWindow.Call(m.wake)
	id, _, _ := trackPopupMenu.Call(menu, tpmRightButton|tpmReturnCmd|tpmNoNotify,
		uintptr(pt.x), uintptr(pt.y), m.wake, 0)
	postMessage.Call(m.wake, wmNull, 0, 0)
	m.trayMenuOpen = false
	if id != 0 && id <= uintptr(len(commands)) && m.trayState.Enabled {
		return m.runTrayCommand(commands[id-1])
	}
	return nil
}

func createTrayMenu(items []trayMenuItem, commands *[]trayMenuItem) (uintptr, error) {
	menu, _, err := createPopupMenu.Call()
	if menu == 0 {
		return 0, fmt.Errorf("create tray menu: %w", err)
	}
	for _, item := range items {
		var flags, id uintptr
		switch {
		case len(item.children) != 0:
			flags = mfPopup
			id, err = createTrayMenu(item.children, commands)
			if err != nil {
				destroyMenu.Call(menu)
				return 0, err
			}
		case item.disabled:
			flags = mfGrayed
		case item.action == 0:
			flags = mfSeparator
		default:
			*commands = append(*commands, item)
			id = uintptr(len(*commands))
			if item.checked {
				flags |= mfChecked
			}
		}
		label := strings.ReplaceAll(strings.ReplaceAll(item.label, "&", "&&"), "\x00", "")
		if err := appendMenuItem(menu, flags, id, label); err != nil {
			if flags == mfPopup {
				destroyMenu.Call(id)
			}
			destroyMenu.Call(menu)
			return 0, err
		}
	}
	return menu, nil
}

func (m *windowsManager) runTrayCommand(item trayMenuItem) error {
	switch item.action {
	case trayFocus:
		return m.bringToFront(item.window.ID)
	case trayRetract:
		if cb := m.cb.OnRetract; cb != nil {
			m.notify(func() { cb(item.window.ID, item.window.PID) })
		}
	case trayOpen:
		if cb := m.cb.OnTrayOpenWindow; cb != nil {
			m.notify(func() { cb(item.window.ID, item.window.PID) })
		}
	case trayLaunch:
		if cb := m.cb.OnTrayLaunchApp; cb != nil {
			m.notify(func() { cb(item.app.BundleID, item.app.Path) })
		}
	case trayToggleVM:
		if cb := m.cb.OnTrayToggleVMWindow; cb != nil {
			m.notify(cb)
		}
	case trayRetractAll:
		if cb := m.cb.OnRetractAll; cb != nil {
			m.notify(cb)
		}
	case trayTogglePreference:
		if cb := m.cb.OnTrayTogglePreference; cb != nil {
			m.notify(func() { cb(item.preference) })
		}
	}
	return nil
}
