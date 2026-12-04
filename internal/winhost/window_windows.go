//go:build windows

package winhost

import (
	"errors"
	"fmt"
	"math"
	"syscall"
	"unsafe"
)

type nativeWindow struct {
	manager *windowsManager
	spec    WindowSpec
	hwnd    uintptr
	dpi     int
	client  winRect
	frame   bitmap

	updating   bool
	pendingUTF uint16
	keys       map[uint32]struct{}
	buttons    [3]int
	lastPoint  winPoint
}

func (spec WindowSpec) styles() (style, exStyle uintptr) {
	if spec.IsPopup {
		return wsPopup, wsExTopmost | wsExToolWindow | wsExNoActivate
	}
	if spec.Borderless {
		return wsPopup | wsThickFrame | wsMinimizeBox | wsMaximizeBox, 0
	}
	return wsOverlappedWindow, 0
}

func (spec WindowSpec) title() string {
	if spec.Title != "" {
		return spec.Title
	}
	return spec.AppName
}

func (m *windowsManager) create(spec WindowSpec) error {
	if spec.Width <= 0 || spec.Height <= 0 || spec.Width > math.MaxInt32 || spec.Height > math.MaxInt32 {
		return fmt.Errorf("invalid window %d dimensions %dx%d", spec.WindowID, spec.Width, spec.Height)
	}
	title, err := syscall.UTF16PtrFromString(spec.title())
	if err != nil {
		return fmt.Errorf("invalid window %d title: %w", spec.WindowID, err)
	}
	class, _ := registerWindowClass()
	style, exStyle := spec.styles()
	x, y := uintptr(cwUseDefault), uintptr(cwUseDefault)
	if spec.IsPopup || spec.HasPosition {
		x, y = uintptr(spec.X), uintptr(spec.Y)
	} else if spec.Borderless {
		// CW_USEDEFAULT placement only works for overlapped windows.
		style = wsOverlappedWindow
	}
	hwnd, _, callErr := createWindow.Call(exStyle, class.atom, uintptr(unsafe.Pointer(title)), style,
		x, y, uintptr(spec.Width), uintptr(spec.Height), 0, 0, class.instance, 0)
	if hwnd == 0 {
		return fmt.Errorf("create window %d: %w", spec.WindowID, callErr)
	}
	dpi, _, callErr := getWindowDPI.Call(hwnd)
	w := &nativeWindow{manager: m, spec: spec, hwnd: hwnd, dpi: int(dpi), updating: true, keys: make(map[uint32]struct{})}
	windows.Store(hwnd, w)
	if dpi == 0 {
		return errors.Join(fmt.Errorf("get window %d DPI: %w", spec.WindowID, callErr), w.destroy())
	}
	if spec.InputMode == "passthrough" || spec.IsPopup {
		if err := w.setIME(false); err != nil {
			return errors.Join(err, w.destroy())
		}
	}
	wantedStyle, _ := spec.styles()
	if wantedStyle != style {
		if err := w.setStyle(gwlStyle, wantedStyle); err != nil {
			return errors.Join(err, w.destroy())
		}
	}
	if err := w.place(false, true, true, spec.IsPopup); err != nil {
		return errors.Join(err, w.destroy())
	}
	if err := w.sizeChanged(); err != nil {
		return errors.Join(err, w.destroy())
	}
	m.open[spec.WindowID] = w
	if !spec.IsPopup {
		showWindow.Call(hwnd, 5) // SW_SHOW
	}
	w.updating = false
	return nil
}

func (w *nativeWindow) update(spec WindowSpec) error {
	if spec.Width <= 0 || spec.Height <= 0 || spec.Width > math.MaxInt32 || spec.Height > math.MaxInt32 {
		return fmt.Errorf("invalid window %d dimensions %dx%d", spec.WindowID, spec.Width, spec.Height)
	}
	old := w.spec
	if spec.title() != old.title() {
		title, err := syscall.UTF16PtrFromString(spec.title())
		if err != nil {
			return fmt.Errorf("invalid window %d title: %w", spec.WindowID, err)
		}
		if ok, _, err := setWindowText.Call(w.hwnd, uintptr(unsafe.Pointer(title))); ok == 0 {
			return fmt.Errorf("set window %d title: %w", spec.WindowID, err)
		}
	}
	if spec.InputMode != old.InputMode || spec.CtrlToCmd != old.CtrlToCmd || spec.IsPopup != old.IsPopup {
		w.releaseKeys()
		w.pendingUTF = 0
	}
	if (spec.InputMode == "passthrough" || spec.IsPopup) != (old.InputMode == "passthrough" || old.IsPopup) {
		if err := w.setIME(spec.InputMode != "passthrough" && !spec.IsPopup); err != nil {
			return err
		}
	}
	style, exStyle := spec.styles()
	oldStyle, oldExStyle := old.styles()
	w.updating = true
	defer func() { w.updating = false }()
	if exStyle != oldExStyle {
		showWindow.Call(w.hwnd, 0)       // SW_HIDE before changing taskbar presence.
		defer showWindow.Call(w.hwnd, 8) // SW_SHOWNA
		if err := w.setStyle(gwlExStyle, exStyle); err != nil {
			return err
		}
	}
	if style != oldStyle {
		current, _, _ := getWindowLong.Call(w.hwnd, gwlStyle)
		if err := w.setStyle(gwlStyle, style|current&(wsVisible|wsMinimize|wsMaximize)); err != nil {
			return err
		}
	}
	w.spec = spec
	move := (spec.IsPopup || spec.HasPosition) && (spec.X != old.X || spec.Y != old.Y || spec.IsPopup != old.IsPopup || !old.HasPosition && !old.IsPopup)
	resize := spec.Width != old.Width || spec.Height != old.Height
	reframe := style != oldStyle || exStyle != oldExStyle
	if !move && !resize && !reframe {
		return nil
	}
	if !resize && reframe {
		// Keep the current client size when switching chrome after a local resize.
		return w.placeClient(move, true, true, false, w.client.width(), w.client.height())
	}
	return w.place(move, resize, reframe, false)
}

func (w *nativeWindow) setStyle(index, style uintptr) error {
	previous, _, err := setWindowLong.Call(w.hwnd, index, style)
	if previous == 0 && !errors.Is(err, syscall.Errno(0)) {
		return fmt.Errorf("set window %d style: %w", w.spec.WindowID, err)
	}
	return nil
}

func (w *nativeWindow) setIME(enabled bool) error {
	var flags uintptr
	if enabled {
		flags = 0x0010 // IACE_DEFAULT
	}
	if ok, _, err := associateIME.Call(w.hwnd, 0, flags); ok == 0 {
		return fmt.Errorf("set window %d IME association: %w", w.spec.WindowID, err)
	}
	return nil
}

func (w *nativeWindow) place(move, resize, reframe, show bool) error {
	return w.placeClient(move, resize, reframe, show, w.toPixels(w.spec.Width), w.toPixels(w.spec.Height))
}

func (w *nativeWindow) placeClient(move, resize, reframe, show bool, width, height int) error {
	flags := uintptr(swpNoActivate | swpNoZOrder)
	if !move {
		flags |= swpNoMove
	}
	var outer winRect
	iconic, _, _ := isIconic.Call(w.hwnd)
	zoomed, _, _ := isZoomed.Call(w.hwnd)
	if !resize || iconic != 0 || zoomed != 0 {
		flags |= swpNoSize
	} else {
		outer.right, outer.bottom = int32(width), int32(height)
		if !w.spec.IsPopup && !w.spec.Borderless {
			style, exStyle := w.spec.styles()
			if ok, _, err := adjustWindowRect.Call(uintptr(unsafe.Pointer(&outer)), style, 0, exStyle, uintptr(w.dpi)); ok == 0 {
				return fmt.Errorf("adjust window %d bounds: %w", w.spec.WindowID, err)
			}
		}
	}
	var order uintptr
	if reframe {
		flags |= swpFrameChanged
		flags &^= swpNoZOrder
		order = ^uintptr(1) // HWND_NOTOPMOST
		if w.spec.IsPopup {
			order = ^uintptr(0) // HWND_TOPMOST
		}
	}
	if show {
		flags |= swpShowWindow
	}
	if ok, _, err := setWindowPos.Call(w.hwnd, order, uintptr(w.spec.X), uintptr(w.spec.Y), uintptr(outer.width()), uintptr(outer.height()), flags); ok == 0 {
		return fmt.Errorf("place window %d: %w", w.spec.WindowID, err)
	}
	return nil
}

func (w *nativeWindow) toPixels(logical int) int {
	return int((int64(logical)*int64(w.dpi) + 48) / 96)
}

func (w *nativeWindow) destroy() error {
	if ok, _, err := destroyWindow.Call(w.hwnd); ok == 0 {
		return fmt.Errorf("destroy window %d: %w", w.spec.WindowID, err)
	}
	windows.Delete(w.hwnd)
	return nil
}

func (w *nativeWindow) close(byUser bool) error {
	w.releaseInputs()
	if err := w.destroy(); err != nil {
		return err
	}
	id, pid := w.spec.WindowID, w.spec.PID
	delete(w.manager.open, id)
	if cb := w.manager.cb.OnClose; cb != nil {
		w.manager.notify(func() { cb(id, pid, byUser) })
	}
	return nil
}

func (w *nativeWindow) message(message uint32, wParam, lParam uintptr) uintptr {
	switch message {
	case wmPaint:
		w.manager.recordError(w.paint())
		return 0
	case wmErase:
		return 1
	case wmClose:
		w.manager.recordError(w.close(true))
		return 0
	case wmMouseActivate:
		if w.spec.IsPopup {
			return 3 // MA_NOACTIVATE still dispatches the click.
		}
	case wmSetFocus:
		if cb := w.manager.cb.OnFocus; cb != nil {
			id, pid := w.spec.WindowID, w.spec.PID
			w.manager.notify(func() { cb(id, pid) })
		}
	case wmKillFocus:
		w.releaseInputs()
	case wmSize:
		if wParam != 1 { // SIZE_MINIMIZED
			w.manager.recordError(w.sizeChanged())
		}
	case wmDPIChanged:
		w.manager.recordError(w.dpiChanged(int(uint16(wParam)), lParam))
		return 0
	case wmNCCalcSize:
		if w.spec.Borderless && !w.spec.IsPopup {
			w.maximizedClient(lParam)
			return 0
		}
	case wmNCHitTest:
		if w.spec.Borderless && !w.spec.IsPopup {
			return w.hitTest(messagePoint(lParam))
		}
	case wmNCPaint:
		if w.spec.Borderless && !w.spec.IsPopup {
			return 0
		}
	case wmNCActivate:
		if w.spec.Borderless && !w.spec.IsPopup {
			lParam = ^uintptr(0) // Change activation without redrawing the native frame.
		}
	case wmKeyDown, wmSysKeyDown, wmKeyUp, wmSysKeyUp:
		w.key(uint32(wParam), message == wmKeyDown || message == wmSysKeyDown)
		return 0
	case wmChar, wmIMEChar:
		if s := textInput(w.spec.InputMode, uint16(wParam), &w.pendingUTF); s != "" {
			w.emitText(s)
		}
		return 0
	case wmMouseMove, wmLeftDown, wmLeftUp, wmLeftDouble, wmRightDown, wmRightUp, wmRightDouble,
		wmMiddleDown, wmMiddleUp, wmMiddleDouble, wmMouseWheel, wmMouseHWheel:
		w.mouse(message, wParam, messagePoint(lParam))
		return 0
	case wmCaptureChanged:
		w.releaseButtons()
	}
	result, _, _ := defWindowProc.Call(w.hwnd, uintptr(message), wParam, lParam)
	return result
}

func (w *nativeWindow) paint() error {
	var ps winPaint
	dc, _, err := beginPaint.Call(w.hwnd, uintptr(unsafe.Pointer(&ps)))
	defer endPaint.Call(w.hwnd, uintptr(unsafe.Pointer(&ps)))
	if dc == 0 {
		return fmt.Errorf("begin painting window %d: %w", w.spec.WindowID, err)
	}
	if len(w.frame.pixels) == 0 {
		brush, _, _ := getStockObject.Call(4) // BLACK_BRUSH
		if ps.rect.width() != 0 && ps.rect.height() != 0 {
			if ok, _, err := fillRect.Call(dc, uintptr(unsafe.Pointer(&ps.rect)), brush); ok == 0 {
				return fmt.Errorf("fill window %d background: %w", w.spec.WindowID, err)
			}
		}
		return nil
	}
	if ps.rect.width() == 0 || ps.rect.height() == 0 || w.client.width() == 0 || w.client.height() == 0 {
		return nil
	}
	header := winBitmapHeader{
		size: uint32(unsafe.Sizeof(winBitmapHeader{})), width: int32(w.frame.width), height: -int32(w.frame.height),
		planes: 1, bits: 32,
	}
	rows, _, err := stretchDIBits.Call(dc, 0, 0, uintptr(w.client.width()), uintptr(w.client.height()),
		0, 0, uintptr(w.frame.width), uintptr(w.frame.height), uintptr(unsafe.Pointer(&w.frame.pixels[0])),
		uintptr(unsafe.Pointer(&header)), 0, 0x00cc0020) // DIB_RGB_COLORS, SRCCOPY
	if int32(rows) == -1 || rows == 0 {
		return fmt.Errorf("paint window %d frame: %w", w.spec.WindowID, err)
	}
	return nil
}

func (w *nativeWindow) sizeChanged() error {
	var client winRect
	if ok, _, err := getClientRect.Call(w.hwnd, uintptr(unsafe.Pointer(&client))); ok == 0 {
		return fmt.Errorf("get window %d client bounds: %w", w.spec.WindowID, err)
	}
	if client == w.client {
		return nil
	}
	w.client = client
	if ok, _, err := invalidateRect.Call(w.hwnd, 0, 0); ok == 0 {
		return fmt.Errorf("invalidate resized window %d: %w", w.spec.WindowID, err)
	}
	if cb := w.manager.cb.OnResize; cb != nil && !w.updating && client.width() > 0 && client.height() > 0 {
		id, pid := w.spec.WindowID, w.spec.PID
		width := (client.width()*96 + w.dpi/2) / w.dpi
		height := (client.height()*96 + w.dpi/2) / w.dpi
		w.manager.notify(func() { cb(id, pid, width, height) })
	}
	return nil
}

func (w *nativeWindow) dpiChanged(dpi int, rect uintptr) error {
	var suggested winRect
	moveMemory.Call(uintptr(unsafe.Pointer(&suggested)), rect, unsafe.Sizeof(suggested))
	w.dpi = dpi
	updating := w.updating
	w.updating = true
	defer func() { w.updating = updating }()
	if ok, _, err := setWindowPos.Call(w.hwnd, 0, uintptr(suggested.left), uintptr(suggested.top),
		uintptr(suggested.width()), uintptr(suggested.height()), swpNoZOrder|swpNoActivate); ok == 0 {
		return fmt.Errorf("apply window %d DPI bounds: %w", w.spec.WindowID, err)
	}
	return nil
}

func (w *nativeWindow) maximizedClient(rect uintptr) {
	if zoomed, _, _ := isZoomed.Call(w.hwnd); zoomed == 0 {
		return
	}
	monitor, _, _ := monitorFromRect.Call(rect, 2) // MONITOR_DEFAULTTONEAREST
	info := struct {
		size          uint32
		monitor, work winRect
		flags         uint32
	}{}
	info.size = uint32(unsafe.Sizeof(info))
	if ok, _, err := getMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info))); ok == 0 {
		w.manager.recordError(fmt.Errorf("get window %d monitor work area: %w", w.spec.WindowID, err))
		return
	}
	moveMemory.Call(rect, uintptr(unsafe.Pointer(&info.work)), unsafe.Sizeof(info.work))
}

func (w *nativeWindow) hitTest(pt winPoint) uintptr {
	var rect winRect
	if ok, _, err := getWindowRect.Call(w.hwnd, uintptr(unsafe.Pointer(&rect))); ok == 0 {
		w.manager.recordError(fmt.Errorf("get window %d bounds: %w", w.spec.WindowID, err))
		return htClient
	}
	if zoomed, _, _ := isZoomed.Call(w.hwnd); zoomed == 0 {
		edge := int32(w.toPixels(6))
		left, right := pt.x < rect.left+edge, pt.x >= rect.right-edge
		switch {
		case pt.y < rect.top+edge && left:
			return htTopLeft
		case pt.y < rect.top+edge && right:
			return htTopRight
		case pt.y < rect.top+edge:
			return htTop
		case pt.y >= rect.bottom-edge && left:
			return htBottomLeft
		case pt.y >= rect.bottom-edge && right:
			return htBottomRight
		case pt.y >= rect.bottom-edge:
			return htBottom
		case left:
			return htLeft
		case right:
			return htRight
		}
	}
	if pt.y < rect.top+int32(w.toPixels(32)) && currentModifiers() == (keyModifiers{}) && w.buttons == [3]int{} {
		return htCaption
	}
	return htClient
}
