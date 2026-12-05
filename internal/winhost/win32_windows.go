//go:build windows

package winhost

import (
	"fmt"
	"sync"
	"syscall"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	imm32    = syscall.NewLazyDLL("imm32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")

	getModuleHandle  = kernel32.NewProc("GetModuleHandleW")
	moveMemory       = kernel32.NewProc("RtlMoveMemory")
	registerClass    = user32.NewProc("RegisterClassW")
	createWindow     = user32.NewProc("CreateWindowExW")
	destroyWindow    = user32.NewProc("DestroyWindow")
	defWindowProc    = user32.NewProc("DefWindowProcW")
	sendMessage      = user32.NewProc("SendMessageW")
	postMessage      = user32.NewProc("PostMessageW")
	postQuitMessage  = user32.NewProc("PostQuitMessage")
	getMessage       = user32.NewProc("GetMessageW")
	translateMessage = user32.NewProc("TranslateMessage")
	dispatchMessage  = user32.NewProc("DispatchMessageW")
	loadCursor       = user32.NewProc("LoadCursorW")
	setNativeCursor  = user32.NewProc("SetCursor")
	getCursorPos     = user32.NewProc("GetCursorPos")
	showWindow       = user32.NewProc("ShowWindow")
	setWindowText    = user32.NewProc("SetWindowTextW")
	getWindowLong    = user32.NewProc("GetWindowLongW")
	setWindowLong    = user32.NewProc("SetWindowLongW")
	setWindowLongPtr = user32.NewProc("SetWindowLongPtrW")
	setWindowPos     = user32.NewProc("SetWindowPos")
	getWindowRect    = user32.NewProc("GetWindowRect")
	getClientRect    = user32.NewProc("GetClientRect")
	windowFromPoint  = user32.NewProc("WindowFromPoint")
	isZoomed         = user32.NewProc("IsZoomed")
	isIconic         = user32.NewProc("IsIconic")
	setThreadDPI     = user32.NewProc("SetThreadDpiAwarenessContext")
	setProcessDPI    = user32.NewProc("SetProcessDpiAwarenessContext")
	getWindowDPI     = user32.NewProc("GetDpiForWindow")
	adjustWindowRect = user32.NewProc("AdjustWindowRectExForDpi")
	invalidateRect   = user32.NewProc("InvalidateRect")
	beginPaint       = user32.NewProc("BeginPaint")
	endPaint         = user32.NewProc("EndPaint")
	fillRect         = user32.NewProc("FillRect")
	getKeyState      = user32.NewProc("GetKeyState")
	getKeyboardState = user32.NewProc("GetKeyboardState")
	toUnicode        = user32.NewProc("ToUnicode")
	clientToScreen   = user32.NewProc("ClientToScreen")
	screenToClient   = user32.NewProc("ScreenToClient")
	setCapture       = user32.NewProc("SetCapture")
	getCapture       = user32.NewProc("GetCapture")
	releaseCapture   = user32.NewProc("ReleaseCapture")
	getStockObject   = gdi32.NewProc("GetStockObject")
	createSolidBrush = gdi32.NewProc("CreateSolidBrush")
	deleteObject     = gdi32.NewProc("DeleteObject")
	rectVisible      = gdi32.NewProc("RectVisible")
	setStretchMode   = gdi32.NewProc("SetStretchBltMode")
	setBrushOrgEx    = gdi32.NewProc("SetBrushOrgEx")
	stretchDIBits    = gdi32.NewProc("StretchDIBits")
	associateIME     = imm32.NewProc("ImmAssociateContextEx")
	dragAcceptFiles  = shell32.NewProc("DragAcceptFiles")
	dragQueryFile    = shell32.NewProc("DragQueryFileW")
	dragFinish       = shell32.NewProc("DragFinish")

	monitorFromPoint  = user32.NewProc("MonitorFromPoint")
	monitorFromRect   = user32.NewProc("MonitorFromRect")
	monitorFromWindow = user32.NewProc("MonitorFromWindow")
	getMonitorInfo    = user32.NewProc("GetMonitorInfoW")

	setForegroundWindow = user32.NewProc("SetForegroundWindow")
	getSystemMenu       = user32.NewProc("GetSystemMenu")
	appendMenu          = user32.NewProc("AppendMenuW")

	createIconFromResourceEx = user32.NewProc("CreateIconFromResourceEx")
	destroyIcon              = user32.NewProc("DestroyIcon")

	setDIBitsToDevice = gdi32.NewProc("SetDIBitsToDevice")
)

const (
	perMonitorAwareV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)

	monitorDefaultToNearest = 2

	wsPopup            = 0x80000000
	wsVisible          = 0x10000000
	wsMinimize         = 0x20000000
	wsMaximize         = 0x01000000
	wsThickFrame       = 0x00040000
	wsSysMenu          = 0x00080000
	wsMinimizeBox      = 0x00020000
	wsMaximizeBox      = 0x00010000
	wsOverlappedWindow = 0x00cf0000
	wsExTopmost        = 0x00000008
	wsExToolWindow     = 0x00000080
	wsExNoActivate     = 0x08000000
	cwUseDefault       = 0x80000000
	gwlStyle           = ^uintptr(15) // -16
	gwlExStyle         = ^uintptr(19) // -20
	gwlpOwner          = ^uintptr(7)  // GWLP_HWNDPARENT

	swpNoSize       = 0x0001
	swpNoMove       = 0x0002
	swpNoZOrder     = 0x0004
	swpNoActivate   = 0x0010
	swpFrameChanged = 0x0020
	swpShowWindow   = 0x0040
	swpHideWindow   = 0x0080

	wmNull           = 0x0000
	wmMove           = 0x0003
	wmSize           = 0x0005
	wmSetFocus       = 0x0007
	wmKillFocus      = 0x0008
	wmPaint          = 0x000f
	wmClose          = 0x0010
	wmErase          = 0x0014
	wmSetCursor      = 0x0020
	wmMouseActivate  = 0x0021
	wmContextMenu    = 0x007b
	wmGetIcon        = 0x007f
	wmSetIcon        = 0x0080
	wmNCCalcSize     = 0x0083
	wmNCHitTest      = 0x0084
	wmNCPaint        = 0x0085
	wmNCActivate     = 0x0086
	wmNCLeftDown     = 0x00a1
	wmNCLeftDouble   = 0x00a3
	wmKeyDown        = 0x0100
	wmKeyUp          = 0x0101
	wmChar           = 0x0102
	wmSysKeyDown     = 0x0104
	wmSysKeyUp       = 0x0105
	wmSysChar        = 0x0106
	wmSysCommand     = 0x0112
	wmIMEChar        = 0x0286
	wmMouseMove      = 0x0200
	wmLeftDown       = 0x0201
	wmLeftUp         = 0x0202
	wmLeftDouble     = 0x0203
	wmRightDown      = 0x0204
	wmRightUp        = 0x0205
	wmRightDouble    = 0x0206
	wmMiddleDown     = 0x0207
	wmMiddleUp       = 0x0208
	wmMiddleDouble   = 0x0209
	wmMouseWheel     = 0x020a
	wmMouseHWheel    = 0x020e
	wmCaptureChanged = 0x0215
	wmExitSizeMove   = 0x0232
	wmDropFiles      = 0x0233
	wmDPIChanged     = 0x02e0
	wmRun            = 0x8001

	htCaption = 2

	iconSmall = 0
	iconBig   = 1
)

type winClass struct {
	style       uint32
	proc        uintptr
	classExtra  int32
	windowExtra int32
	instance    uintptr
	icon        uintptr
	cursor      uintptr
	background  uintptr
	menu        *uint16
	name        *uint16
}

type winPoint struct{ x, y int32 }
type winRect struct{ left, top, right, bottom int32 }
type winMonitorInfo struct {
	cbSize  uint32
	monitor winRect
	work    winRect
	flags   uint32
}

func monitorWorkAreaAt(x, y int, owner uintptr) winRect {
	var monitor uintptr
	switch {
	case owner != 0:
		monitor, _, _ = monitorFromWindow.Call(owner, monitorDefaultToNearest)
	case unsafe.Sizeof(uintptr(0)) == 8:
		pt := uint64(uint32(x)) | uint64(uint32(y))<<32
		monitor, _, _ = monitorFromPoint.Call(uintptr(pt), monitorDefaultToNearest)
	default:
		monitor, _, _ = monitorFromPoint.Call(uintptr(x), uintptr(y), monitorDefaultToNearest)
	}
	info := winMonitorInfo{cbSize: uint32(unsafe.Sizeof(winMonitorInfo{}))}
	getMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info)))
	return info.work
}

func windowAtPoint(pt winPoint) uintptr {
	if unsafe.Sizeof(uintptr(0)) == 8 {
		hwnd, _, _ := windowFromPoint.Call(uintptr(uint64(uint32(pt.x)) | uint64(uint32(pt.y))<<32))
		return hwnd
	}
	hwnd, _, _ := windowFromPoint.Call(uintptr(pt.x), uintptr(pt.y))
	return hwnd
}

func (r winRect) width() int  { return int(r.right - r.left) }
func (r winRect) height() int { return int(r.bottom - r.top) }

type winMessage struct {
	hwnd           uintptr
	message        uint32
	wParam, lParam uintptr
	time           uint32
	point          winPoint
	private        uint32
}

type winPaint struct {
	dc      uintptr
	erase   int32
	rect    winRect
	restore int32
	update  int32
	padding [32]byte
}

type winBitmapHeader struct {
	size          uint32
	width, height int32
	planes, bits  uint16
	compression   uint32
	imageSize     uint32
	xPPM, yPPM    int32
	colorsUsed    uint32
	colorsNeeded  uint32
}

type windowClass struct {
	atom, instance, cursor uintptr
}

var registerWindowClass = sync.OnceValues(func() (windowClass, error) {
	instance, _, err := getModuleHandle.Call(0)
	if instance == 0 {
		return windowClass{}, fmt.Errorf("get window module: %w", err)
	}
	cursor, _, err := loadCursor.Call(0, cursorResourceID("arrow"))
	if cursor == 0 {
		return windowClass{}, fmt.Errorf("load window cursor: %w", err)
	}
	class := winClass{
		style:    0x0008, // CS_DBLCLKS
		proc:     syscall.NewCallback(windowProc),
		instance: instance,
		cursor:   cursor,
		name:     syscall.StringToUTF16Ptr("ReimsCoherenceWindow"),
	}
	atom, _, err := registerClass.Call(uintptr(unsafe.Pointer(&class)))
	if atom == 0 {
		return windowClass{}, fmt.Errorf("register window class: %w", err)
	}
	return windowClass{atom: atom, instance: instance, cursor: cursor}, nil
})

func windowProc(hwnd uintptr, message uint32, wParam, lParam uintptr) uintptr {
	if entry, ok := dispatchers.Load(hwnd); ok {
		m := entry.(*windowsManager)
		switch message {
		case wmRun:
			m.dispatch()
			return 0
		case wmTray:
			m.trayMessage(wParam, lParam)
			return 0
		}
		if m.taskbarCreated != 0 && message == m.taskbarCreated {
			m.trayAdded, m.trayTip = false, ""
			m.refreshTray()
			return 0
		}
	}
	if entry, ok := windows.Load(hwnd); ok {
		return entry.(*nativeWindow).message(message, wParam, lParam)
	}
	result, _, _ := defWindowProc.Call(hwnd, uintptr(message), wParam, lParam)
	return result
}

func appendMenuItem(menu, flags, id uintptr, label string) error {
	var title *uint16
	if label != "" {
		title = syscall.StringToUTF16Ptr(label)
	}
	if ok, _, err := appendMenu.Call(menu, flags, id, uintptr(unsafe.Pointer(title))); ok == 0 {
		return fmt.Errorf("append menu item %q: %w", label, err)
	}
	return nil
}
