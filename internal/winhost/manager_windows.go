//go:build windows

package winhost

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

var (
	errClosed   = errors.New("window manager is closed")
	dispatchers sync.Map // HWND -> *windowsManager
	windows     sync.Map // HWND -> *nativeWindow
)

type uiCall struct {
	run    func() error
	result chan error
}

// The dispatcher already routes this private message to dispatch, including in modal loops.
const wmWake = wmRun

type callbackKind uint8

const (
	callbackCritical callbackKind = iota
	callbackMouseMove
	callbackMouseScroll
	callbackResize
	maxPendingCallbacks = 256
)

type callbackEntry struct {
	run                func()
	windowID           uint32
	kind               callbackKind
	mouse              protocol.MouseEvent
	scrollMergeBlocked bool
}

const maxPendingPatches = 8

type pendingFrame struct {
	full    bitmap
	patches []bitmap
}

func (p pendingFrame) recycle() {
	recyclePixels(p.full.pixels)
	for _, patch := range p.patches {
		recyclePixels(patch.pixels)
	}
}

type windowsManager struct {
	cb   Callbacks
	done chan struct{}

	mu      sync.Mutex
	queue   []uiCall
	closing bool
	err     error
	wake    uintptr

	pendingMu        sync.Mutex
	pendingStopped   bool
	pendingCursor    string
	hasPendingCursor bool
	pendingTray      *TrayState
	pendingFrames    map[uint32]pendingFrame
	windowTargets    map[uint32]protocol.CaptureTarget
	wakePosted       atomic.Bool

	// Only the UI thread accesses the windows and their state.
	open           map[uint32]*nativeWindow
	drainedFrames  map[uint32]pendingFrame
	threadID       uintptr
	instance       uintptr
	keyboardHook   uintptr
	winDown        [2]physicalKey
	winOwner       *nativeWindow
	cursor         uintptr
	cursorID       uintptr
	taskbarCreated uint32
	trayState      TrayState
	trayIcon       uintptr
	trayAdded      bool
	trayTip        string
	trayMenuOpen   bool

	callbackCond   *sync.Cond
	callbackQueue  []callbackEntry
	callbacksEnded bool
}

func NewManager(cb Callbacks) Manager {
	m := &windowsManager{
		cb:            cb,
		done:          make(chan struct{}),
		open:          make(map[uint32]*nativeWindow),
		windowTargets: make(map[uint32]protocol.CaptureTarget),
		pendingFrames: make(map[uint32]pendingFrame),
		drainedFrames: make(map[uint32]pendingFrame),
		callbackCond:  sync.NewCond(&sync.Mutex{}),
	}
	ready := make(chan struct{})
	go m.runCallbacks()
	go m.run(ready)
	<-ready
	return m
}

func (m *windowsManager) run(ready chan<- struct{}) {
	runtime.LockOSThread()
	defer close(m.done)
	defer runtime.UnlockOSThread()
	defer func() {
		m.callbackCond.L.Lock()
		m.callbacksEnded = true
		m.callbackCond.Signal()
		m.callbackCond.L.Unlock()
	}()

	m.threadID, _, _ = getCurrentThreadID.Call()
	if hr, _, _ := coInitializeEx.Call(0, 2); int32(hr) < 0 { // COINIT_APARTMENTTHREADED
		m.recordError(fmt.Errorf("CoInitializeEx: HRESULT %#08x", uint32(hr)))
	} else {
		defer coUninitialize.Call()
	}
	if ok, _, processErr := setProcessDPI.Call(perMonitorAwareV2); ok == 0 {
		dpiContext, _, threadErr := setThreadDPI.Call(perMonitorAwareV2)
		if dpiContext == 0 {
			m.recordError(errors.Join(
				fmt.Errorf("set process DPI awareness: %w", processErr),
				fmt.Errorf("set UI thread DPI awareness: %w", threadErr),
			))
			close(ready)
			return
		}
		defer setThreadDPI.Call(dpiContext)
	}
	class, classErr := registerWindowClass()
	if classErr != nil {
		m.recordError(classErr)
		close(ready)
		return
	}
	m.instance = class.instance
	m.cursor, m.cursorID = class.cursor, cursorResourceID("arrow")
	// TaskbarCreated is broadcast to top-level windows, so the dispatcher stays hidden.
	wake, _, err := createWindow.Call(wsExToolWindow, class.atom, 0, wsPopup, 0, 0, 0, 0, 0, 0, class.instance, 0)
	if wake == 0 {
		m.recordError(fmt.Errorf("create window dispatcher: %w", err))
		close(ready)
		return
	}
	m.wake = wake
	m.taskbarCreated = registerTaskbarCreated()
	dispatchers.Store(wake, m)
	close(ready)

	var msg winMessage
	for {
		status, _, err := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(status) <= 0 {
			if int32(status) == -1 {
				m.recordError(fmt.Errorf("read window messages: %w", err))
			}
			break
		}
		if entry, ok := windows.Load(msg.hwnd); ok && (msg.message == wmKeyDown || msg.message == wmSysKeyDown) {
			w := entry.(*nativeWindow)
			if w.keyUsesText(messageKey(uint32(msg.wParam), msg.lParam), w.currentModifiers()) {
				translateMessage.Call(uintptr(unsafe.Pointer(&msg)))
				continue
			}
		}
		dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
	}

	m.mu.Lock()
	m.closing = true
	m.queue = nil
	m.mu.Unlock()
	m.pendingMu.Lock()
	m.pendingStopped = true
	for _, frame := range m.pendingFrames {
		frame.recycle()
	}
	clear(m.pendingFrames)
	clear(m.windowTargets)
	m.pendingTray = nil
	m.pendingMu.Unlock()
	m.removeTray()
	for _, w := range m.open {
		m.recordError(w.close(false))
	}
	m.stopKeyboardHook()
	dispatchers.Delete(wake)
	if ok, _, err := destroyWindow.Call(wake); ok == 0 {
		m.recordError(fmt.Errorf("destroy window dispatcher: %w", err))
	}
}

func (m *windowsManager) recordError(err error) {
	if err != nil {
		m.mu.Lock()
		m.err = err
		m.mu.Unlock()
	}
}

func (m *windowsManager) submit(run func() error, closing bool) error {
	m.mu.Lock()
	if m.wake == 0 || m.closing {
		err := m.err
		m.mu.Unlock()
		if closing {
			<-m.done
			m.mu.Lock()
			defer m.mu.Unlock()
			return m.err
		}
		if err != nil {
			return err
		}
		return errClosed
	}
	m.pendingMu.Lock()
	err := m.postWake()
	m.pendingMu.Unlock()
	if err != nil {
		m.mu.Unlock()
		return err
	}
	result := make(chan error, 1)
	m.queue = append(m.queue, uiCall{run: run, result: result})
	m.closing = closing
	m.mu.Unlock()

	if closing {
		<-m.done
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.err
	}
	select {
	case err := <-result:
		return err
	case <-m.done:
		select {
		case err := <-result:
			return err
		default:
			m.mu.Lock()
			defer m.mu.Unlock()
			return errors.Join(errClosed, m.err)
		}
	}
}

// postWake is called with pendingMu held.
func (m *windowsManager) postWake() error {
	if m.wakePosted.CompareAndSwap(false, true) {
		if ok, _, err := postMessage.Call(m.wake, wmWake, 0, 0); ok == 0 {
			m.wakePosted.Store(false)
			return fmt.Errorf("notify window dispatcher: %w", err)
		}
	}
	return nil
}

func (m *windowsManager) dispatch() {
	m.mu.Lock()
	m.pendingMu.Lock()
	m.wakePosted.Store(false)
	cursor, hasCursor, tray, frames := m.pendingCursor, m.hasPendingCursor, m.pendingTray, m.pendingFrames
	m.hasPendingCursor, m.pendingTray, m.pendingFrames = false, nil, m.drainedFrames
	calls := m.queue
	m.queue = nil
	m.pendingMu.Unlock()
	m.mu.Unlock()

	for id, pending := range frames {
		w := m.open[id]
		if w == nil {
			pending.recycle()
			continue
		}
		m.recordError(w.presentFrames(pending))
	}
	clear(frames)
	m.drainedFrames = frames
	if hasCursor {
		m.recordError(m.applyCursor(cursor))
	}
	if tray != nil {
		m.trayState = *tray
		m.refreshTray()
	}
	for _, call := range calls {
		call.result <- call.run()
	}
}

func (w *nativeWindow) presentFrames(pending pendingFrame) error {
	previousDPI := w.contentDPI()
	previousWidth, previousHeight := w.frame.width, w.frame.height
	full := pending.full.pixels != nil
	// ScreenCaptureKit can return the whole owner, with the menu already
	// composited, for a popup ID. Leave both painting and hit testing to it.
	if full && w.owner != nil && !pending.full.matchesWindowSize(w.spec) && pending.full.matchesWindowSize(w.owner.spec) {
		pending.recycle()
		if w.frame.pixels != nil {
			recyclePixels(w.frame.pixels)
			w.frame = bitmap{}
			w.showInactive()
		}
		return nil
	}
	if full {
		previous := w.frame
		w.frame = pending.full
		w.observeFrameDPI()
		recyclePixels(previous.pixels)
	}
	dirty := winRect{left: int32(w.frame.width), top: int32(w.frame.height)}
	for _, patch := range pending.patches {
		applied := applyDirtyPatch(&w.frame, patch)
		recyclePixels(patch.pixels)
		if applied {
			dirty.left = min(dirty.left, int32(patch.dirtyX))
			dirty.top = min(dirty.top, int32(patch.dirtyY))
			dirty.right = max(dirty.right, int32(patch.dirtyX+patch.dirtyW))
			dirty.bottom = max(dirty.bottom, int32(patch.dirtyY+patch.dirtyH))
		}
	}
	if previousDPI != w.contentDPI() {
		// Keep the guest's point size unchanged when adjusting the host to a new backing scale.
		w.updating = true
		err := w.placeClient(w.spec.IsPopup, true, false, false, w.toPixels(w.spec.Width), w.toPixels(w.spec.Height), false)
		if !w.minimized {
			w.syncCaptureTarget()
		}
		w.updating = false
		if err != nil {
			return err
		}
	}
	if w.owner != nil && full && previousWidth == 0 {
		w.showInactive()
	}
	if !w.spec.IsPopup && !w.minimized && (previousWidth != w.frame.width || previousHeight != w.frame.height) {
		w.syncPopups(0)
	}
	var update *winRect
	if !full {
		if dirty.width() <= 0 || dirty.height() <= 0 {
			return nil
		}
		x, y, width, height := w.frameRect()
		if width == w.frame.width && height == w.frame.height {
			dirty.left += int32(x)
			dirty.right += int32(x)
			dirty.top += int32(y)
			dirty.bottom += int32(y)
			update = &dirty
		}
	}
	if ok, _, err := invalidateRect.Call(w.hwnd, uintptr(unsafe.Pointer(update)), 0); ok == 0 {
		return fmt.Errorf("invalidate window %d: %w", w.spec.WindowID, err)
	}
	return nil
}

// Callbacks can call back into the manager, so they execute in order off the UI thread.
func (m *windowsManager) notify(callback func()) {
	m.enqueueCallback(callbackEntry{run: callback})
}

func (m *windowsManager) enqueueCallback(callback callbackEntry) {
	m.callbackCond.L.Lock()
	defer m.callbackCond.L.Unlock()
	if last := len(m.callbackQueue) - 1; last >= 0 && callback.kind != callbackCritical &&
		m.callbackQueue[last].kind == callback.kind && m.callbackQueue[last].windowID == callback.windowID {
		tail := &m.callbackQueue[last]
		if callback.kind != callbackMouseScroll {
			*tail = callback
			return
		}
		if !tail.scrollMergeBlocked && tail.mouse.PID == callback.mouse.PID &&
			slices.Equal(tail.mouse.Modifiers, callback.mouse.Modifiers) {
			tail.mouse.DeltaX += callback.mouse.DeltaX
			tail.mouse.DeltaY += callback.mouse.DeltaY
			tail.mouse.X, tail.mouse.Y = callback.mouse.X, callback.mouse.Y
			return
		}
	}
	if len(m.callbackQueue) >= maxPendingCallbacks {
		oldest := slices.IndexFunc(m.callbackQueue, func(entry callbackEntry) bool {
			return entry.kind == callbackMouseMove || entry.kind == callbackResize
		})
		if oldest >= 0 {
			m.callbackQueue = slices.Delete(m.callbackQueue, oldest, oldest+1)
		} else if callback.kind == callbackMouseMove || callback.kind == callbackResize {
			// A discarded callback still separates the scrolls on either side.
			m.callbackQueue[len(m.callbackQueue)-1].scrollMergeBlocked = true
			return
		}
		// Critical and scroll bursts may exceed the cap. Blocking the UI thread here
		// can deadlock a callback that is waiting for the UI thread.
	}
	m.callbackQueue = append(m.callbackQueue, callback)
	m.callbackCond.Signal()
}

func (m *windowsManager) runCallbacks() {
	for {
		m.callbackCond.L.Lock()
		for len(m.callbackQueue) == 0 && !m.callbacksEnded {
			m.callbackCond.Wait()
		}
		if len(m.callbackQueue) == 0 {
			m.callbackCond.L.Unlock()
			return
		}
		callback := m.callbackQueue[0]
		m.callbackQueue[0] = callbackEntry{}
		m.callbackQueue = m.callbackQueue[1:]
		m.callbackCond.L.Unlock()
		if callback.kind == callbackMouseScroll {
			m.cb.OnMouse(callback.mouse)
		} else {
			callback.run()
		}
	}
}

func (m *windowsManager) OpenWindow(spec WindowSpec) error {
	return m.submit(func() error {
		defer m.refreshKeyboardHook()
		if w := m.open[spec.WindowID]; w != nil {
			return w.update(spec)
		}
		return m.create(spec)
	}, false)
}

func (m *windowsManager) UpdateWindow(spec WindowSpec) error {
	return m.submit(func() error {
		defer m.refreshKeyboardHook()
		w := m.open[spec.WindowID]
		if w == nil {
			return fmt.Errorf("window %d is not open", spec.WindowID)
		}
		return w.update(spec)
	}, false)
}

func (m *windowsManager) PushFrame(frame protocol.FramePacket) error {
	finish, err := m.PrepareFrame(frame)
	if err == nil {
		finish(true)
	}
	return err
}

func (m *windowsManager) PrepareFrame(frame protocol.FramePacket) (func(bool), error) {
	b, err := decodeFrame(frame)
	if err != nil {
		return nil, fmt.Errorf("window %d: %w", frame.WindowID, err)
	}
	id := frame.WindowID
	return func(present bool) {
		if !present {
			recyclePixels(b.pixels)
			return
		}
		m.pendingMu.Lock()
		if _, open := m.windowTargets[id]; !open {
			m.pendingMu.Unlock()
			recyclePixels(b.pixels)
			return
		}
		pending := m.pendingFrames[id]
		if b.isDirty {
			if len(pending.patches) == maxPendingPatches {
				m.pendingMu.Unlock()
				recyclePixels(b.pixels)
				return
			}
			pending.patches = append(pending.patches, b)
			m.pendingFrames[id] = pending
		} else {
			m.pendingFrames[id] = pendingFrame{full: b}
		}
		err := m.postWake()
		m.pendingMu.Unlock()
		if !b.isDirty {
			pending.recycle()
		}
		m.recordError(err)
	}, nil
}

func (m *windowsManager) CloseWindow(windowID uint32) error {
	return m.submit(func() error {
		if w := m.open[windowID]; w != nil {
			return w.close(false)
		}
		return nil
	}, false)
}

func (m *windowsManager) HasWindow(windowID uint32) bool {
	m.pendingMu.Lock()
	defer m.pendingMu.Unlock()
	_, open := m.windowTargets[windowID]
	return open
}

func (m *windowsManager) WindowBounds(windowID uint32) (x, y, width, height int, ok bool) {
	if err := m.submit(func() error {
		if w := m.open[windowID]; w != nil {
			x, y, width, height, ok = w.screenBounds()
		}
		return nil
	}, false); err != nil {
		return 0, 0, 0, 0, false
	}
	return
}

func (m *windowsManager) WindowCaptureTarget(windowID uint32) protocol.CaptureTarget {
	m.pendingMu.Lock()
	defer m.pendingMu.Unlock()
	return m.windowTargets[windowID]
}

func (m *windowsManager) OpenWindowIDs() []uint32 {
	m.pendingMu.Lock()
	ids := make([]uint32, 0, len(m.windowTargets))
	for id := range m.windowTargets {
		ids = append(ids, id)
	}
	m.pendingMu.Unlock()
	slices.Sort(ids)
	return ids
}

func (m *windowsManager) SetPreferences(prefs protocol.Preferences) {
	err := m.submit(func() error {
		defer m.refreshKeyboardHook()
		var err error
		for _, w := range m.open {
			spec := w.spec
			spec.Borderless = prefs.WindowStyle == "borderless"
			spec.AllowUpscaling = prefs.AllowUpscaling
			spec.InputMode = prefs.InputMode
			spec.CtrlToCmd = prefs.CtrlToCmd
			spec.WinToCmd = prefs.WinToCmd
			spec.FileDropEnabled = prefs.FileDropEnabled
			err = errors.Join(err, w.update(spec))
		}
		return err
	}, false)
	if !errors.Is(err, errClosed) {
		m.recordError(err)
	}
}

func (m *windowsManager) SetCursor(name string) {
	m.pendingMu.Lock()
	if m.wake == 0 || m.pendingStopped {
		m.pendingMu.Unlock()
		return
	}
	m.pendingCursor, m.hasPendingCursor = name, true
	err := m.postWake()
	m.pendingMu.Unlock()
	m.recordError(err)
}

func (m *windowsManager) applyCursor(name string) error {
	id := cursorResourceID(name)
	if id == m.cursorID {
		return nil
	}
	cursor, _, err := loadCursor.Call(0, id)
	if cursor == 0 {
		return fmt.Errorf("load cursor %q: %w", name, err)
	}
	m.cursor, m.cursorID = cursor, id
	var pt winPoint
	if ok, _, err := getCursorPos.Call(uintptr(unsafe.Pointer(&pt))); ok == 0 {
		if errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
			return nil
		}
		return fmt.Errorf("get cursor position: %w", err)
	}
	hwnd := windowAtPoint(pt)
	if entry, ok := windows.Load(hwnd); ok && entry.(*nativeWindow).manager == m {
		position := uintptr(uint32(uint16(pt.x)) | uint32(uint16(pt.y))<<16)
		hit, _, _ := sendMessage.Call(hwnd, wmNCHitTest, 0, position)
		if hit == htClient {
			setNativeCursor.Call(cursor)
		}
	}
	return nil
}

func (m *windowsManager) Close() error {
	return m.submit(func() error {
		if m.trayMenuOpen {
			endMenu.Call()
		}
		postQuitMessage.Call(0)
		return nil
	}, true)
}

func (m *windowsManager) BringToFront(windowID uint32) error {
	return m.submit(func() error { return m.bringToFront(windowID) }, false)
}

func (m *windowsManager) bringToFront(windowID uint32) error {
	w := m.open[windowID]
	if w == nil {
		return fmt.Errorf("window %d is not open", windowID)
	}
	if iconic, _, _ := isIconic.Call(w.hwnd); iconic != 0 {
		showWindow.Call(w.hwnd, swRestore)
	}
	if ok, _, err := setWindowPos.Call(w.hwnd, 0, 0, 0, 0, 0, swpNoMove|swpNoSize); ok == 0 {
		return fmt.Errorf("raise window %d: %w", windowID, err)
	}
	setForegroundWindow.Call(w.hwnd)
	return nil
}
