//go:build windows

package winhost

import (
	"errors"
	"fmt"
	"math"
	"syscall"
	"unsafe"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

const (
	scRetractWindow = 0x1010
	scRetractAll    = 0x1020
	scClose         = 0xf060
	scKeyMenu       = 0xf100
)

type nativeWindow struct {
	manager           *windowsManager
	spec              WindowSpec
	owner             *nativeWindow
	hwnd              uintptr
	dpi               int
	frameDPI          int
	client            winRect
	frame             bitmap
	bigIcon           uintptr
	smallIcon         uintptr
	hasAppUserModelID bool
	dwmMaximized      bool
	minimized         bool

	updating    bool
	pendingUTF  uint16
	keys        map[physicalKey]struct{}
	buttons     [3]int
	lastPoint   winPoint
	pendingDrag bool
	dragStart   winPoint
	dragWParam  uintptr
}

func (spec WindowSpec) styles() (style, exStyle uintptr) {
	if spec.IsPopup {
		return wsPopup, wsExTopmost | wsExToolWindow | wsExNoActivate
	}
	if spec.Borderless {
		return wsPopup | wsThickFrame | wsSysMenu | wsMinimizeBox | wsMaximizeBox, 0
	}
	return wsOverlappedWindow, 0
}

func (spec WindowSpec) title() string {
	if spec.Title != "" {
		return spec.Title
	}
	return spec.AppName
}

func (m *windowsManager) popupOwner(spec WindowSpec) *nativeWindow {
	if spec.IsPopup && spec.OwnerWindowID != 0 && spec.OwnerWindowID != spec.WindowID {
		if owner := m.open[spec.OwnerWindowID]; owner != nil && !owner.spec.IsPopup {
			return owner
		}
	}
	return nil
}

func (spec WindowSpec) screenPosition(owner *nativeWindow) (int, int, error) {
	if owner == nil {
		return spec.X, spec.Y, nil
	}
	var origin winPoint
	if ok, _, err := clientToScreen.Call(owner.hwnd, uintptr(unsafe.Pointer(&origin))); ok == 0 {
		return 0, 0, fmt.Errorf("get popup %d owner client origin: %w", spec.WindowID, err)
	}
	x, y := owner.framePoint(spec.OffsetX, spec.OffsetY)
	return int(origin.x) + x, int(origin.y) + y, nil
}

func clampRectToWorkArea(x, y, width, height int, work winRect) (int, int) {
	if work.width() <= 0 || work.height() <= 0 {
		return x, y
	}
	return max(int(work.left), min(x, int(work.right)-width)),
		max(int(work.top), min(y, int(work.bottom)-height))
}

func (w *nativeWindow) clampPosition(x, y, width, height int) (int, int) {
	var owner uintptr
	if w.owner != nil {
		owner = w.owner.hwnd
	}
	return clampRectToWorkArea(x, y, width, height, monitorWorkAreaAt(x, y, owner))
}

func (w *nativeWindow) screenBounds() (x, y, width, height int, ok bool) {
	if w.spec.IsPopup {
		return 0, 0, 0, 0, false
	}
	iconic, _, _ := isIconic.Call(w.hwnd)
	zoomed, _, _ := isZoomed.Call(w.hwnd)
	if iconic != 0 || zoomed != 0 {
		return 0, 0, 0, 0, false
	}
	var rect winRect
	if ok, _, _ := getWindowRect.Call(w.hwnd, uintptr(unsafe.Pointer(&rect))); ok == 0 {
		return 0, 0, 0, 0, false
	}
	return int(rect.left), int(rect.top), w.toLogical(w.client.width()), w.toLogical(w.client.height()), true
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
	owner := m.popupOwner(spec)
	var ownerHWND uintptr
	if owner != nil {
		ownerHWND = owner.hwnd
		exStyle &^= wsExTopmost
	}
	x, y := uintptr(cwUseDefault), uintptr(cwUseDefault)
	if spec.IsPopup || spec.HasPosition {
		screenX, screenY, err := spec.screenPosition(owner)
		if err != nil {
			return err
		}
		// Seed the hidden window on the target monitor so its initial DPI matches final placement.
		screenX, screenY = clampRectToWorkArea(screenX, screenY, 1, 1, monitorWorkAreaAt(screenX, screenY, ownerHWND))
		x, y = uintptr(screenX), uintptr(screenY)
	} else if spec.Borderless {
		// CW_USEDEFAULT placement only works for overlapped windows.
		style = wsOverlappedWindow
	}
	hwnd, _, callErr := createWindow.Call(exStyle, class.atom, uintptr(unsafe.Pointer(title)), style,
		x, y, uintptr(spec.Width), uintptr(spec.Height), ownerHWND, 0, class.instance, 0)
	if hwnd == 0 {
		return fmt.Errorf("create window %d: %w", spec.WindowID, callErr)
	}
	dpi, _, callErr := getWindowDPI.Call(hwnd)
	w := &nativeWindow{manager: m, spec: spec, owner: owner, hwnd: hwnd, dpi: int(dpi), updating: true, keys: make(map[physicalKey]struct{})}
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
	if spec.IconPNGBase64 != "" {
		w.updateIcons(spec.IconPNGBase64)
	}
	w.setAppUserModelID(windowAppUserModelID(spec.BundleID, spec.AppName))
	// Wait for the first independent frame before covering the owner's menu.
	showPopup := spec.IsPopup && owner == nil
	if err := w.placeClient(spec.IsPopup || spec.HasPosition, true, true, showPopup, w.toPixels(spec.Width), w.toPixels(spec.Height), true); err != nil {
		return errors.Join(err, w.destroy())
	}
	zoomed, _, _ := isZoomed.Call(hwnd)
	w.refreshDWM(zoomed != 0)
	if err := w.sizeChanged(); err != nil {
		return errors.Join(err, w.destroy())
	}
	if !spec.IsPopup {
		if err := w.addRetractMenu(); err != nil {
			return errors.Join(err, w.destroy())
		}
	}
	m.open[spec.WindowID] = w
	w.updateFileDrop()
	if !spec.IsPopup {
		showWindow.Call(hwnd, 5) // SW_SHOW
		// A hidden STARTUPINFO can override the first ShowWindow call.
		if visible, _, _ := isWindowVisible.Call(hwnd); visible == 0 {
			showWindow.Call(hwnd, 5) // SW_SHOW
		}
		setWindowPos.Call(hwnd, 0, 0, 0, 0, 0, swpNoMove|swpNoSize|swpShowWindow) // HWND_TOP
		setForegroundWindow.Call(hwnd)
	}
	w.syncCaptureTarget()
	w.updating = false
	return nil
}

func (w *nativeWindow) addRetractMenu() error {
	menu, _, err := getSystemMenu.Call(w.hwnd, 0)
	if menu == 0 {
		return fmt.Errorf("get window %d system menu: %w", w.spec.WindowID, err)
	}
	if err := errors.Join(
		appendMenuItem(menu, mfSeparator, 0, ""),
		appendMenuItem(menu, 0, scRetractWindow, "收回此窗口到虚拟机"),
		appendMenuItem(menu, 0, scRetractAll, "收回全部融合窗口"),
	); err != nil {
		getSystemMenu.Call(w.hwnd, 1)
		return err
	}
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
	owner := w.manager.popupOwner(spec)
	ownerChanged := owner != w.owner
	if owner != nil {
		exStyle &^= wsExTopmost
	}
	if w.owner != nil {
		oldExStyle &^= wsExTopmost
	}
	w.updating = true
	defer func() {
		if !w.minimized {
			w.syncCaptureTarget()
		}
		w.updating = false
	}()
	if exStyle != oldExStyle {
		showWindow.Call(w.hwnd, 0) // SW_HIDE before changing taskbar presence.
		defer w.showInactive()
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
	if ownerChanged {
		setOwner := setWindowLongPtr
		if unsafe.Sizeof(uintptr(0)) == 4 {
			setOwner = setWindowLong
		}
		var hwnd uintptr
		if owner != nil {
			hwnd = owner.hwnd
		}
		if previous, _, err := setOwner.Call(w.hwnd, gwlpOwner, hwnd); previous == 0 && !errors.Is(err, syscall.Errno(0)) {
			return fmt.Errorf("set window %d owner: %w", w.spec.WindowID, err)
		}
		w.owner = owner
	}
	if !spec.WinToCmd || spec.IsPopup {
		w.releaseWinKeys()
	}
	if spec.IsPopup != old.IsPopup {
		if spec.IsPopup {
			getSystemMenu.Call(w.hwnd, 1)
		} else if err := w.addRetractMenu(); err != nil {
			return err
		}
	}
	previousDPI := w.contentDPI()
	w.spec = spec
	w.observeFrameDPI()
	w.updateFileDrop()
	if spec.IconPNGBase64 != old.IconPNGBase64 {
		w.updateIcons(spec.IconPNGBase64)
	}
	if id := windowAppUserModelID(spec.BundleID, spec.AppName); id != windowAppUserModelID(old.BundleID, old.AppName) {
		w.setAppUserModelID(id)
	}
	if !spec.Borderless || spec.IsPopup {
		w.cancelPendingDrag()
	}
	scaleChanged := previousDPI != w.contentDPI()
	resize := spec.Width != old.Width || spec.Height != old.Height || scaleChanged
	move := spec.IsPopup && (!old.IsPopup || ownerChanged || resize ||
		spec.X != old.X || spec.Y != old.Y || spec.OffsetX != old.OffsetX || spec.OffsetY != old.OffsetY)
	reframe := style != oldStyle || exStyle != oldExStyle
	var err error
	if move || resize || reframe {
		// A guest echo of a rounded logical size must not move the edge by a pixel.
		width, height := w.client.width(), w.client.height()
		if resize && spec.Width != w.toLogical(width) {
			width = w.toPixels(spec.Width)
		}
		if resize && spec.Height != w.toLogical(height) {
			height = w.toPixels(spec.Height)
		}
		err = w.placeClient(move, resize || reframe, reframe, false, width, height, false)
	}
	if scaleChanged && err == nil {
		if ok, _, callErr := invalidateRect.Call(w.hwnd, 0, 0); ok == 0 {
			return fmt.Errorf("invalidate rescaled window %d: %w", w.spec.WindowID, callErr)
		}
	}
	if reframe {
		zoomed, _, _ := isZoomed.Call(w.hwnd)
		w.refreshDWM(zoomed != 0)
	}
	if err == nil && ownerChanged && exStyle == oldExStyle {
		w.showInactive()
	}
	return err
}

func (w *nativeWindow) showInactive() {
	if w.owner != nil && (w.owner.minimized || w.frame.pixels == nil) {
		showWindow.Call(w.hwnd, 0) // SW_HIDE
		return
	}
	showWindow.Call(w.hwnd, 8) // SW_SHOWNA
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

func (w *nativeWindow) outerSize(width, height int) (winRect, error) {
	outer := winRect{right: int32(width), bottom: int32(height)}
	if !w.spec.IsPopup && !w.spec.Borderless {
		style, exStyle := w.spec.styles()
		if ok, _, err := adjustWindowRect.Call(uintptr(unsafe.Pointer(&outer)), style, 0, exStyle, uintptr(w.dpi)); ok == 0 {
			return winRect{}, fmt.Errorf("adjust window %d bounds: %w", w.spec.WindowID, err)
		}
	}
	return outer, nil
}

func (w *nativeWindow) placeClient(move, resize, reframe, show bool, width, height int, initial bool) error {
	flags := uintptr(swpNoActivate | swpNoZOrder)
	var x, y int
	if !move {
		flags |= swpNoMove
	} else {
		var err error
		x, y, err = w.spec.screenPosition(w.owner)
		if err != nil {
			return err
		}
	}
	var outer winRect
	iconic, _, _ := isIconic.Call(w.hwnd)
	zoomed, _, _ := isZoomed.Call(w.hwnd)
	if !resize || iconic != 0 || zoomed != 0 {
		flags |= swpNoSize
	} else {
		var err error
		outer, err = w.outerSize(width, height)
		if err != nil {
			return err
		}
	}
	if move && (initial || w.spec.IsPopup) {
		if flags&swpNoSize != 0 {
			if ok, _, err := getWindowRect.Call(w.hwnd, uintptr(unsafe.Pointer(&outer))); ok == 0 {
				return fmt.Errorf("get window %d bounds: %w", w.spec.WindowID, err)
			}
		}
		x, y = w.clampPosition(x, y, outer.width(), outer.height())
	}
	var order uintptr
	if reframe {
		flags |= swpFrameChanged
		flags &^= swpNoZOrder
		order = ^uintptr(1) // HWND_NOTOPMOST
		if w.spec.IsPopup && w.owner == nil {
			order = ^uintptr(0) // HWND_TOPMOST
		}
	}
	if show {
		flags |= swpShowWindow
	}
	if ok, _, err := setWindowPos.Call(w.hwnd, order, uintptr(x), uintptr(y), uintptr(outer.width()), uintptr(outer.height()), flags); ok == 0 {
		return fmt.Errorf("place window %d: %w", w.spec.WindowID, err)
	}
	return nil
}

func (b bitmap) matchesWindowSize(spec WindowSpec) bool {
	// The wire scale is rounded to thousandths and the crop to whole pixels.
	scale := float64(b.scaleMilli) / 1000
	return math.Abs(float64(b.width)-float64(spec.Width)*scale) <= 1+float64(spec.Width)/2000 &&
		math.Abs(float64(b.height)-float64(spec.Height)*scale) <= 1+float64(spec.Height)/2000
}

func (w *nativeWindow) observeFrameDPI() {
	// The window list and its frame can arrive in either order during a resize.
	// Keep the last matching scale until both dimensions agree.
	if w.frame.scaleMilli != 1000 && w.frame.scaleMilli != 2000 {
		w.frameDPI = 0
		return
	}
	scale := int(w.frame.scaleMilli / 1000)
	if w.frame.width == w.spec.Width*scale && w.frame.height == w.spec.Height*scale {
		w.frameDPI = scale * 96
	}
}

func (w *nativeWindow) contentDPI() int {
	if !w.spec.AllowUpscaling && w.frameDPI != 0 {
		return min(w.dpi, w.frameDPI)
	}
	return w.dpi
}

func (w *nativeWindow) frameRect() (x, y, width, height int) {
	cw, ch := w.client.width(), w.client.height()
	fw, fh := w.frame.width, w.frame.height
	// ScreenCaptureKit can crop an already downsampled frame at fractional DPI.
	// Keep its pixels intact without feeding the crop back into the capture target.
	if !w.spec.AllowUpscaling && fw <= cw && fh <= ch && fw > 0 && fh > 0 {
		return (cw - fw) / 2, (ch - fh) / 2, fw, fh
	}
	return fitFrameRect(cw, ch, fw, fh)
}

func (w *nativeWindow) framePoints() (float64, float64) {
	width, height := float64(w.spec.Width), float64(w.spec.Height)
	if w.frame.width != w.client.width() || w.frame.height != w.client.height() {
		// The reported scale is rounded horizontally. Prefer the exact point
		// dimensions unless the window list and frame are out of sync.
		fw, fh := w.frame.logicalSize()
		if math.Round(fw) != width || math.Round(fh) != height {
			return fw, fh
		}
	}
	return width, height
}

func (w *nativeWindow) framePoint(x, y int) (int, int) {
	if w.frame.scaleMilli == 0 {
		return w.toPixels(x), w.toPixels(y)
	}
	left, top, width, height := w.frameRect()
	pw, ph := w.framePoints()
	return left + int(math.Round(float64(x)*float64(width)/pw)),
		top + int(math.Round(float64(y)*float64(height)/ph))
}

func (w *nativeWindow) toPixels(logical int) int {
	scaled := int64(logical) * int64(w.contentDPI())
	if scaled < 0 {
		return int((scaled - 48) / 96)
	}
	return int((scaled + 48) / 96)
}

func (w *nativeWindow) borderlessResizeEdge() int {
	if zoomed, _, _ := isZoomed.Call(w.hwnd); zoomed != 0 {
		return 0
	}
	return max(1, w.toPixels(5))
}

func (w *nativeWindow) cancelPendingDrag() {
	if w.pendingDrag {
		w.pendingDrag = false
		w.releaseMouseCapture()
	}
}

func (w *nativeWindow) syncPopups(visibility uintptr) {
	for _, popup := range w.manager.open {
		if popup.owner != w {
			continue
		}
		if visibility != swpHideWindow {
			show := visibility == swpShowWindow && popup.frame.pixels != nil
			w.manager.recordError(popup.placeClient(true, false, false, show, 0, 0, false))
			continue
		}
		flags := uintptr(swpNoActivate | swpNoZOrder | swpNoSize | swpNoMove | swpHideWindow)
		if ok, _, err := setWindowPos.Call(popup.hwnd, 0, 0, 0, 0, 0, flags); ok == 0 {
			w.manager.recordError(fmt.Errorf("follow owner for popup %d: %w", popup.spec.WindowID, err))
		}
	}
}

func (w *nativeWindow) destroy() error {
	if w.hasAppUserModelID {
		w.setAppUserModelID("")
	}
	if ok, _, err := destroyWindow.Call(w.hwnd); ok == 0 {
		return fmt.Errorf("destroy window %d: %w", w.spec.WindowID, err)
	}
	windows.Delete(w.hwnd)
	frame := w.frame
	w.frame = bitmap{}
	recyclePixels(frame.pixels)
	w.releaseIcons()
	return nil
}

func (w *nativeWindow) close(byUser bool) error {
	for _, popup := range w.manager.open {
		if popup.owner == w {
			if err := popup.close(false); err != nil {
				return err
			}
		}
	}
	w.releaseInputs()
	if err := w.destroy(); err != nil {
		return err
	}
	id, pid := w.spec.WindowID, w.spec.PID
	delete(w.manager.open, id)
	w.manager.pendingMu.Lock()
	delete(w.manager.windowTargets, id)
	pending := w.manager.pendingFrames[id]
	delete(w.manager.pendingFrames, id)
	w.manager.pendingMu.Unlock()
	pending.recycle()
	w.manager.refreshKeyboardHook()
	if cb := w.manager.cb.OnClose; cb != nil {
		w.manager.notify(func() { cb(id, pid, byUser) })
	}
	return nil
}

func (w *nativeWindow) message(message uint32, wParam, lParam uintptr) uintptr {
	switch message {
	case wmDropFiles:
		defer dragFinish.Call(wParam)
		cb := w.manager.cb.OnFileDrop
		if !w.spec.FileDropEnabled || w.spec.IsPopup || cb == nil {
			return 0
		}
		count, _, _ := dragQueryFile.Call(wParam, 0xffffffff, 0, 0)
		paths := make([]string, count)
		for i := range count {
			length, _, _ := dragQueryFile.Call(wParam, i, 0, 0)
			buffer := make([]uint16, length+1)
			copied, _, _ := dragQueryFile.Call(wParam, i, uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
			if copied == 0 {
				w.manager.recordError(fmt.Errorf("read dropped path %d for window %d", i, w.spec.WindowID))
				continue
			}
			paths[i] = syscall.UTF16ToString(buffer)
		}
		if len(paths) != 0 {
			id, pid := w.spec.WindowID, w.spec.PID
			w.manager.notify(func() { cb(id, pid, paths) })
		}
		return 0
	case wmPaint:
		w.manager.recordError(w.paint())
		return 0
	case wmErase:
		return 1
	case wmSetCursor:
		if uint16(lParam) == htClient {
			setNativeCursor.Call(w.manager.cursor)
			return 1
		}
	case wmClose:
		w.manager.recordError(w.close(true))
		return 0
	case wmSysCommand:
		if !w.spec.IsPopup {
			switch wParam & 0xfff0 {
			case scRetractWindow:
				if cb := w.manager.cb.OnRetract; cb != nil {
					id, pid := w.spec.WindowID, w.spec.PID
					w.manager.notify(func() { cb(id, pid) })
				}
				return 0
			case scRetractAll:
				if cb := w.manager.cb.OnRetractAll; cb != nil {
					w.manager.notify(cb)
				}
				return 0
			}
		}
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
	case wmMove:
		if !w.spec.IsPopup {
			if iconic, _, _ := isIconic.Call(w.hwnd); iconic == 0 {
				w.syncPopups(0)
			}
		}
	case wmExitSizeMove:
		if cb := w.manager.cb.OnBoundsChanged; !w.updating && cb != nil {
			if x, y, width, height, ok := w.screenBounds(); ok {
				id, pid := w.spec.WindowID, w.spec.PID
				w.manager.notify(func() { cb(id, pid, x, y, width, height) })
			}
		}
	case wmSize:
		minimized := wParam == 1 // SIZE_MINIMIZED
		if minimized != w.minimized {
			w.minimized = minimized
			if cb := w.manager.cb.OnMinimized; !w.spec.IsPopup && cb != nil {
				id, pid := w.spec.WindowID, w.spec.PID
				w.manager.notify(func() { cb(id, pid, minimized) })
			}
		}
		if !minimized {
			if w.spec.Borderless && !w.spec.IsPopup {
				zoomed, _, _ := isZoomed.Call(w.hwnd)
				if (zoomed != 0) != w.dwmMaximized {
					w.refreshDWM(zoomed != 0)
				}
			}
			w.manager.recordError(w.sizeChanged())
		} else {
			w.cancelPendingDrag()
		}
		if !w.spec.IsPopup {
			if minimized {
				w.syncPopups(swpHideWindow)
			} else {
				w.syncPopups(swpShowWindow)
			}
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
			pt := messagePoint(lParam)
			if ok, _, err := screenToClient.Call(w.hwnd, uintptr(unsafe.Pointer(&pt))); ok == 0 {
				w.manager.recordError(fmt.Errorf("convert window %d hit-test position: %w", w.spec.WindowID, err))
			} else if pt.x >= 0 && pt.y >= 0 && pt.x < w.client.right && pt.y < w.client.bottom {
				return borderlessResizeHit(w.client.width(), w.client.height(), int(pt.x), int(pt.y), w.borderlessResizeEdge())
			}
		}
	case wmNCLeftDown, wmNCLeftDouble:
		if w.spec.Borderless && !w.spec.IsPopup && wParam >= htLeft && wParam <= htBottomRight && w.currentModifiers().alt {
			w.pendingDrag = false
			w.releaseMouseCapture()
			sendMessage.Call(w.hwnd, wmNCLeftDown, htCaption, 0)
			return 0
		}
	case wmNCPaint:
		if w.spec.Borderless && !w.spec.IsPopup {
			return 0
		}
	case wmNCActivate:
		if w.spec.Borderless && !w.spec.IsPopup {
			lParam = ^uintptr(0) // Change activation without redrawing the native frame.
		}
	case wmSysKeyDown:
		if !w.spec.IsPopup && lParam&(1<<29) != 0 {
			switch wParam {
			case 0x20: // Alt+Space
				result, _, _ := defWindowProc.Call(w.hwnd, wmSysCommand, scKeyMenu, ' ')
				return result
			case 0x73: // Alt+F4
				result, _, _ := defWindowProc.Call(w.hwnd, wmSysCommand, scClose, 0)
				return result
			}
		}
		fallthrough
	case wmKeyDown, wmKeyUp, wmSysKeyUp:
		w.key(messageKey(uint32(wParam), lParam), message == wmKeyDown || message == wmSysKeyDown)
		return 0
	case wmChar, wmSysChar, wmIMEChar:
		if s := textInput(w.spec.InputMode, uint16(wParam), &w.pendingUTF); s != "" {
			w.emitText(s)
		}
		return 0
	case wmMouseMove, wmLeftDown, wmLeftUp, wmLeftDouble, wmRightDown, wmRightUp, wmRightDouble,
		wmMiddleDown, wmMiddleUp, wmMiddleDouble, wmMouseWheel, wmMouseHWheel:
		pt := messagePoint(lParam)
		switch message {
		case wmLeftDown, wmLeftDouble:
			if w.spec.Borderless && !w.spec.IsPopup {
				if w.currentModifiers().alt {
					w.pendingDrag = false
					w.releaseMouseCapture()
					sendMessage.Call(w.hwnd, wmNCLeftDown, htCaption, 0)
					return 0
				}
				leftInset, stripHeight := w.framePoint(76, 36)
				if w.inFrame(pt) && inBorderlessDragStrip(int(pt.x), int(pt.y), w.client.width(), w.client.height(),
					w.borderlessResizeEdge(), leftInset, stripHeight) {
					if message == wmLeftDouble {
						w.pendingDrag = false
						w.releaseMouseCapture()
						sendMessage.Call(w.hwnd, wmNCLeftDouble, htCaption, 0)
						return 0
					}
					// Defer the guest click until the gesture can be distinguished from a drag.
					w.pendingDrag, w.dragStart, w.dragWParam = true, pt, wParam
					setCapture.Call(w.hwnd)
					return 0
				}
			}
		case wmMouseMove:
			if w.pendingDrag {
				if dragThresholdReached(int(pt.x-w.dragStart.x), int(pt.y-w.dragStart.y), max(4, w.toPixels(4))) {
					w.cancelPendingDrag()
					sendMessage.Call(w.hwnd, wmNCLeftDown, htCaption, 0)
				}
				return 0
			}
		case wmLeftUp:
			if w.pendingDrag {
				w.cancelPendingDrag()
				w.mouse(wmLeftDown, w.dragWParam, w.dragStart)
			}
		}
		w.mouse(message, wParam, pt)
		return 0
	case wmCaptureChanged:
		w.pendingDrag = false
		w.releaseButtons()
	}
	result, _, _ := defWindowProc.Call(w.hwnd, uintptr(message), wParam, lParam)
	return result
}

func (w *nativeWindow) updateFileDrop() {
	var accept uintptr
	if w.spec.FileDropEnabled && !w.spec.IsPopup {
		accept = 1
	}
	dragAcceptFiles.Call(w.hwnd, accept)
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
	if ps.rect.width() == 0 || ps.rect.height() == 0 {
		return nil
	}
	dstX, dstY, dstW, dstH := w.frameRect()
	if dstW == 0 || dstH == 0 {
		return nil
	}
	dst := winRect{left: int32(dstX), top: int32(dstY), right: int32(dstX + dstW), bottom: int32(dstY + dstH)}
	if dst != w.client {
		brush, _, err := createSolidBrush.Call(0x00161414) // COLORREF for #141416
		if brush == 0 {
			return fmt.Errorf("create window %d background brush: %w", w.spec.WindowID, err)
		}
		defer func() {
			if ok, _, err := deleteObject.Call(brush); ok == 0 {
				w.manager.recordError(fmt.Errorf("delete window %d background brush: %w", w.spec.WindowID, err))
			}
		}()
		for _, bar := range [...]winRect{
			{right: dst.left, bottom: w.client.bottom},
			{left: dst.right, right: w.client.right, bottom: w.client.bottom},
			{left: dst.left, right: dst.right, bottom: dst.top},
			{left: dst.left, top: dst.bottom, right: dst.right, bottom: w.client.bottom},
		} {
			if bar.width() == 0 || bar.height() == 0 {
				continue
			}
			if ok, _, err := fillRect.Call(dc, uintptr(unsafe.Pointer(&bar)), brush); ok == 0 {
				return fmt.Errorf("fill window %d frame borders: %w", w.spec.WindowID, err)
			}
		}
	}
	if visible, _, _ := rectVisible.Call(dc, uintptr(unsafe.Pointer(&dst))); visible == 0 {
		return nil
	}
	if dstW == w.frame.width && dstH == w.frame.height {
		if err := paintFrameRect(dc, w.frame, dst, ps.rect); err != nil {
			return fmt.Errorf("paint window %d frame: %w", w.spec.WindowID, err)
		}
		return nil
	}
	header := winBitmapHeader{
		size: uint32(unsafe.Sizeof(winBitmapHeader{})), width: int32(w.frame.width), height: -int32(w.frame.height),
		planes: 1, bits: 32,
	}
	if previous, _, err := setStretchMode.Call(dc, 4); previous == 0 { // HALFTONE
		return fmt.Errorf("set window %d bitmap stretch mode: %w", w.spec.WindowID, err)
	}
	if ok, _, err := setBrushOrgEx.Call(dc, 0, 0, 0); ok == 0 {
		return fmt.Errorf("set window %d brush origin: %w", w.spec.WindowID, err)
	}
	rows, _, err := stretchDIBits.Call(dc, uintptr(dstX), uintptr(dstY), uintptr(dstW), uintptr(dstH),
		0, 0, uintptr(w.frame.width), uintptr(w.frame.height), uintptr(unsafe.Pointer(&w.frame.pixels[0])),
		uintptr(unsafe.Pointer(&header)), 0, 0x00cc0020) // DIB_RGB_COLORS, SRCCOPY
	if int32(rows) == -1 || rows == 0 {
		return fmt.Errorf("paint window %d frame: %w", w.spec.WindowID, err)
	}
	return nil
}

func paintFrameRect(dc uintptr, frame bitmap, dst, update winRect) error {
	clip := winRect{
		left: max(dst.left, update.left), top: max(dst.top, update.top),
		right: min(dst.right, update.right), bottom: min(dst.bottom, update.bottom),
	}
	width, height := clip.width(), clip.height()
	if width <= 0 || height <= 0 {
		return nil
	}
	x, y := int(clip.left-dst.left), int(clip.top-dst.top)
	stride := width * 4
	start := (y*frame.width + x) * 4
	pixels := frame.pixels[start:]
	if width != frame.width {
		// Pack the cropped rows so GDI receives only the clipped pixels.
		pixels = acquirePixels(stride * height)
		defer recyclePixels(pixels)
		for row := range height {
			offset := start + row*frame.width*4
			copy(pixels[row*stride:][:stride], frame.pixels[offset:][:stride])
		}
	}
	header := winBitmapHeader{
		size: uint32(unsafe.Sizeof(winBitmapHeader{})), width: int32(width), height: -int32(height),
		planes: 1, bits: 32,
	}
	rows, _, err := setDIBitsToDevice.Call(dc, uintptr(clip.left), uintptr(clip.top), uintptr(width), uintptr(height),
		0, 0, 0, uintptr(height), uintptr(unsafe.Pointer(&pixels[0])),
		uintptr(unsafe.Pointer(&header)), 0) // DIB_RGB_COLORS
	if int32(rows) <= 0 {
		return err
	}
	return nil
}

func (w *nativeWindow) sizeChanged() error {
	var client winRect
	if ok, _, err := getClientRect.Call(w.hwnd, uintptr(unsafe.Pointer(&client))); ok == 0 {
		return fmt.Errorf("get window %d client bounds: %w", w.spec.WindowID, err)
	}
	if client != w.client {
		w.client = client
		w.cancelPendingDrag()
		if ok, _, err := invalidateRect.Call(w.hwnd, 0, 0); ok == 0 {
			return fmt.Errorf("invalidate resized window %d: %w", w.spec.WindowID, err)
		}
	}
	if !w.updating {
		w.syncCaptureTarget()
	}
	return nil
}

func (w *nativeWindow) toLogical(pixels int) int {
	dpi := w.contentDPI()
	return (pixels*96 + dpi/2) / dpi
}

func (w *nativeWindow) syncCaptureTarget() {
	id, pid := w.spec.WindowID, w.spec.PID
	// Keep requesting monitor DPI so a guest that switches to HiDPI can send a larger frame.
	target := protocol.CaptureTarget{
		TargetScaleMilli:  (w.dpi*1000 + 48) / 96,
		TargetPixelWidth:  w.client.width(),
		TargetPixelHeight: w.client.height(),
	}
	w.manager.pendingMu.Lock()
	previous := w.manager.windowTargets[id]
	w.manager.windowTargets[id] = target
	w.manager.pendingMu.Unlock()
	cb := w.manager.cb.OnResize
	if w.updating || previous == target || cb == nil {
		return
	}
	width, height := w.toLogical(target.TargetPixelWidth), w.toLogical(target.TargetPixelHeight)
	if width > 0 && height > 0 {
		w.manager.enqueueCallback(callbackEntry{run: func() { cb(id, pid, width, height, target) }, windowID: id, kind: callbackResize})
	}
}

func (w *nativeWindow) dpiChanged(dpi int, rect uintptr) error {
	var suggested winRect
	moveMemory.Call(uintptr(unsafe.Pointer(&suggested)), rect, unsafe.Sizeof(suggested))
	x, y := int(suggested.left), int(suggested.top)
	if w.owner != nil {
		var err error
		x, y, err = w.spec.screenPosition(w.owner)
		if err != nil {
			return err
		}
	}
	wasCapped := w.contentDPI() < w.dpi
	w.dpi = dpi
	if (wasCapped || w.contentDPI() < dpi) && !w.minimized {
		if zoomed, _, _ := isZoomed.Call(w.hwnd); zoomed == 0 {
			outer, err := w.outerSize(w.toPixels(w.spec.Width), w.toPixels(w.spec.Height))
			if err != nil {
				return err
			}
			suggested = outer
		}
	}
	if w.spec.IsPopup {
		x, y = w.clampPosition(x, y, suggested.width(), suggested.height())
	}
	updating := w.updating
	w.updating = true
	ok, _, err := setWindowPos.Call(w.hwnd, 0, uintptr(x), uintptr(y),
		uintptr(suggested.width()), uintptr(suggested.height()), swpNoZOrder|swpNoActivate)
	w.updating = updating
	if !updating && !w.minimized {
		w.syncCaptureTarget()
	}
	if ok == 0 {
		return fmt.Errorf("apply window %d DPI bounds: %w", w.spec.WindowID, err)
	}
	if !w.spec.IsPopup {
		if iconic, _, _ := isIconic.Call(w.hwnd); iconic == 0 {
			w.syncPopups(0)
		}
	}
	return nil
}

func (w *nativeWindow) maximizedClient(rect uintptr) {
	if zoomed, _, _ := isZoomed.Call(w.hwnd); zoomed == 0 {
		return
	}
	monitor, _, _ := monitorFromRect.Call(rect, monitorDefaultToNearest)
	info := winMonitorInfo{cbSize: uint32(unsafe.Sizeof(winMonitorInfo{}))}
	if ok, _, err := getMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info))); ok == 0 {
		w.manager.recordError(fmt.Errorf("get window %d monitor work area: %w", w.spec.WindowID, err))
		return
	}
	moveMemory.Call(rect, uintptr(unsafe.Pointer(&info.work)), unsafe.Sizeof(info.work))
}
