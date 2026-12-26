package controller

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/reiasu2/reims-coherence/internal/agentembed"
	"github.com/reiasu2/reims-coherence/internal/bridge"
	"github.com/reiasu2/reims-coherence/internal/protocol"
	"github.com/reiasu2/reims-coherence/internal/store"
	"github.com/reiasu2/reims-coherence/internal/winhost"
)

type Controller struct {
	store   *store.Store
	gateway *bridge.Gateway
	host    winhost.Manager
	hostRPC HostCaller

	closeOnce sync.Once
	closeErr  error
	dropWG    sync.WaitGroup
	focusWG   sync.WaitGroup

	windowOps       sync.Mutex
	reconcile       chan struct{}
	workerDone      chan struct{}
	frameMu         sync.Mutex // Serializes frame delivery with native window removal.
	frameWake       chan struct{}
	frameWorkerDone chan struct{}
	trayMu          sync.Mutex
	vmHideMu        sync.Mutex
	stateMu         sync.Mutex
	visibilityMu    sync.Mutex

	mu              sync.Mutex
	closed          bool
	session         *bridge.Session
	agent           *protocol.AgentInfo
	apps            []protocol.GuestApp
	state           store.State
	windows         []protocol.GuestWindow
	activePID       int32
	open            map[uint32]openWindow
	stageParked     map[uint32]struct{}
	pendingOpen     map[uint32]*pendingWindow
	queuedFrames    map[uint32]frameQueue
	frameOrder      []uint32
	frameInFlight   map[uint32]struct{}
	frameGeneration map[uint32]uint64
	frameAttempt    uint64
	loggedFrames    map[uint32]struct{}
	focusBlocked    map[uint32]uint64
	focusRequests   map[uint32]*focusRequest
	focusAttempt    uint64
	dismissed       map[uint32]int32
	seenWindows     map[uint32]int32
	seededWindows   bool
	initialWindows  []protocol.GuestWindow
	restoredLayouts map[string]bool
	vmHider         interface{ SetHidden(bool) }
	vmManualHidden  *bool
	changed         chan struct{}

	lastDropNotice *protocol.DropNotice
}

const (
	frameWorkerCount = 3
	maxQueuedPatches = 8
)

type frameQueue struct {
	full    protocol.FramePacket
	patches []protocol.FramePacket
}

func (q *frameQueue) add(frame protocol.FramePacket) {
	if frame.Format != protocol.FrameFormatDirtyJPEG {
		*q = frameQueue{full: frame}
	} else if len(q.patches) < maxQueuedPatches {
		q.patches = append(q.patches, frame)
	}
}

type focusRequest struct {
	attempt uint64
	waitAck bool
}

type pendingWindow struct {
	ready     chan struct{}
	pid       int32
	minimized *bool
	frames    frameQueue
}

type openWindow struct {
	spec    winhost.WindowSpec
	ownerID uint32
	root    bool
}

type HostCaller interface {
	Call(ctx context.Context, method string, params, result any) error
}

type Options struct {
	Host HostCaller
}

func Start(data *store.Store, newManager func(winhost.Callbacks) winhost.Manager) (*Controller, error) {
	return start(data, data.Config().Port, newManager)
}

func StartContext(ctx context.Context, data *store.Store, newManager func(winhost.Callbacks) winhost.Manager) (*Controller, error) {
	return StartContextWithOptions(ctx, data, newManager, Options{})
}

func StartContextWithOptions(ctx context.Context, data *store.Store, newManager func(winhost.Callbacks) winhost.Manager, opts Options) (*Controller, error) {
	return startContext(ctx, data, data.Config().Port, newManager, opts)
}

func start(data *store.Store, port int, newManager func(winhost.Callbacks) winhost.Manager) (*Controller, error) {
	return startContext(context.Background(), data, port, newManager, Options{})
}

func startContext(ctx context.Context, data *store.Store, port int, newManager func(winhost.Callbacks) winhost.Manager, opts Options) (*Controller, error) {
	state, err := data.LoadState()
	if err != nil {
		return nil, err
	}
	c := &Controller{
		vmHider: &winhost.VMWindowHider{},
		hostRPC: opts.Host,
		store:   data, open: make(map[uint32]openWindow), dismissed: make(map[uint32]int32),
		stageParked:   make(map[uint32]struct{}),
		pendingOpen:   make(map[uint32]*pendingWindow),
		queuedFrames:  make(map[uint32]frameQueue),
		frameInFlight: make(map[uint32]struct{}), frameGeneration: make(map[uint32]uint64),
		frameWake: make(chan struct{}, frameWorkerCount), frameWorkerDone: make(chan struct{}),
		loggedFrames:  make(map[uint32]struct{}),
		focusBlocked:  make(map[uint32]uint64),
		focusRequests: make(map[uint32]*focusRequest),
		state:         state, changed: make(chan struct{}),
		reconcile: make(chan struct{}, 1), workerDone: make(chan struct{}),
	}
	c.host = newManager(c.windowCallbacks())
	c.host.SetPreferences(state.Preferences)
	c.syncTrayState()
	config := data.Config()
	gateway, err := bridge.StartWithOptions(ctx, bridge.Options{
		InstallOptions: agentembed.InstallOptions{Port: port, Token: config.Token},
	}, c.gatewayCallbacks())
	if err != nil {
		return nil, errors.Join(err, c.host.Close())
	}
	c.mu.Lock()
	c.gateway = gateway
	c.mu.Unlock()
	go c.followWindows()
	go func() {
		var workers sync.WaitGroup
		for range frameWorkerCount {
			workers.Go(c.frameWorker)
		}
		workers.Wait()
		close(c.frameWorkerDone)
	}()
	return c, nil
}

// Close waits for gateway callbacks before shutting down the native window manager.
func (c *Controller) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.signalWindows()
		c.mu.Unlock()
		c.syncVMWindow()
		gatewayErr := c.gateway.Close()
		c.dropWG.Wait()
		c.focusWG.Wait()
		close(c.frameWake)
		<-c.frameWorkerDone
		<-c.workerDone
		c.windowOps.Lock()
		c.closeErr = errors.Join(gatewayErr, c.host.Close())
		c.windowOps.Unlock()
	})
	return c.closeErr
}

func (c *Controller) gatewayCallbacks() bridge.Callbacks {
	return bridge.Callbacks{
		OnShortcutLaunch: func(ctx context.Context, args protocol.ShortcutLaunch) error {
			result, err := c.launch(ctx, launchArgs{
				BundleID: args.BundleID, Path: args.Path, Args: args.Args, AutoPopOut: true,
			})
			if err != nil {
				return err
			}
			if message, ok := result["popOutError"].(string); ok {
				return errors.New(message)
			}
			return nil
		},
		OnConnect: func(s *bridge.Session) {
			c.mu.Lock()
			if !c.closed {
				c.session = s
				c.seenWindows = make(map[uint32]int32)
				c.seededWindows = false
				c.initialWindows = nil
				c.restoredLayouts = make(map[string]bool)
			}
			c.mu.Unlock()
			c.syncTrayState()
		},
		OnDisconnect: func(s *bridge.Session) {
			c.mu.Lock()
			if c.session != s {
				c.mu.Unlock()
				return
			}
			c.session, c.agent, c.apps, c.windows, c.activePID = nil, nil, nil, nil, 0
			ids := c.openIDs()
			clear(c.open)
			c.vmManualHidden = nil
			clear(c.stageParked)
			clear(c.pendingOpen)
			clear(c.queuedFrames)
			clear(c.frameGeneration)
			c.frameOrder = c.frameOrder[:0]
			clear(c.loggedFrames)
			clear(c.focusBlocked)
			clear(c.focusRequests)
			clear(c.dismissed)
			c.signalWindows()
			c.mu.Unlock()
			c.host.SetCursor("arrow")
			c.syncVMWindow()
			c.syncTrayState()

			c.windowOps.Lock()
			c.frameMu.Lock()
			for _, id := range ids {
				report(c.host.CloseWindow(id))
			}
			c.frameMu.Unlock()
			c.windowOps.Unlock()
		},
		OnMessage: func(s *bridge.Session, message protocol.Message) {
			c.mu.Lock()
			if c.closed || c.session != s {
				c.mu.Unlock()
				return
			}
			switch msg := message.(type) {
			case *protocol.Hello:
				wasEnabled := c.agent != nil && c.agent.StageManagerEnabled
				c.agent = &msg.AgentInfo
				if wasEnabled && !msg.StageManagerEnabled {
					clear(c.stageParked)
					c.signalWindows()
				}
			case *protocol.AppsSnapshot:
				c.apps = msg.Apps
				c.signalWindows()
			case *protocol.WindowsSnapshot:
				c.windows, c.activePID = slices.Clone(msg.Windows), msg.ActivePID
				// The reconciliation worker can be waiting for an acknowledgment while snapshots arrive.
				if !c.seededWindows && len(c.initialWindows) == 0 && len(c.windows) > 0 {
					c.initialWindows = slices.Clone(c.windows)
					for _, w := range c.windows {
						c.seenWindows[w.ID] = w.PID
					}
				} else if len(c.seenWindows) > 0 || len(c.dismissed) > 0 {
					present := make(map[uint32]int32, len(c.windows))
					for _, w := range c.windows {
						present[w.ID] = w.PID
					}
					gone := func(id uint32, pid int32) bool {
						currentPID, exists := present[id]
						return !exists || currentPID != pid
					}
					maps.DeleteFunc(c.seenWindows, gone)
					maps.DeleteFunc(c.dismissed, gone)
				}
				c.signalWindows()
			case *protocol.WindowClosed:
				c.windows = slices.DeleteFunc(c.windows, func(w protocol.GuestWindow) bool { return w.ID == msg.WindowID })
				c.discardFrame(msg.WindowID)
				delete(c.dismissed, msg.WindowID)
				delete(c.seenWindows, msg.WindowID)
				c.signalWindows()
			case *protocol.CursorChanged:
				c.mu.Unlock()
				c.host.SetCursor(msg.Cursor)
				return
			case *protocol.Error:
				if msg.RequestID == "" {
					log.Printf("macOS agent %s: %s", msg.Code, msg.Message)
				}
			}
			c.mu.Unlock()
			switch message.(type) {
			case *protocol.AppsSnapshot, *protocol.WindowsSnapshot, *protocol.WindowClosed:
				c.syncTrayState()
			}
		},
		OnFrame: func(s *bridge.Session, frame protocol.FramePacket) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.closed || c.session != s {
				return
			}
			if _, parked := c.stageParked[frame.WindowID]; parked {
				return
			}
			if pending := c.pendingOpen[frame.WindowID]; pending != nil {
				pending.frames.add(frame)
				return
			}
			if _, open := c.open[frame.WindowID]; open {
				c.queueFrame(frame)
			}
		},
	}
}

// vmWindowHidden runs under c.mu.
func (c *Controller) vmWindowHidden() bool {
	if c.closed {
		return false
	}
	if c.vmManualHidden != nil {
		return *c.vmManualHidden
	}
	return c.state.Preferences.AutoHideVMWindow && len(c.open) > 0
}

func (c *Controller) syncVMWindow() {
	c.vmHideMu.Lock()
	defer c.vmHideMu.Unlock()
	c.mu.Lock()
	hide, hider := c.vmWindowHidden(), c.vmHider
	c.mu.Unlock()
	hider.SetHidden(hide)
}

func (c *Controller) syncTrayState() {
	// Serialize publication so a slower caller cannot publish an older snapshot last.
	c.trayMu.Lock()
	defer c.trayMu.Unlock()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	state := winhost.TrayState{
		Enabled: c.state.Preferences.TrayIconEnabled, Connected: c.session != nil, VMWindowHidden: c.vmWindowHidden(),
		Preferences: c.state.Preferences,
	}
	if state.Enabled && state.Connected {
		for _, w := range c.windows {
			if w.IsPopup {
				continue
			}
			entry, open := c.open[w.ID]
			state.Windows = append(state.Windows, winhost.TrayWindow{
				ID: w.ID, PID: w.PID, AppName: w.AppName, Title: w.Title, Open: open && entry.spec.PID == w.PID,
			})
		}
		for _, app := range c.apps {
			if app.BundleID == "" && app.Path == "" {
				continue
			}
			state.Apps = append(state.Apps, winhost.TrayApp{
				BundleID: app.BundleID, Name: app.Name, Path: app.Path,
				Pinned: slices.Contains(c.state.PinnedBundleIDs, app.BundleID),
			})
		}
	}
	c.mu.Unlock()
	c.host.SetTrayState(state)
}

func (c *Controller) signalWindows() {
	close(c.changed)
	c.changed = make(chan struct{})
	select {
	case c.reconcile <- struct{}{}:
	default:
	}
}

// queueFrame runs under c.mu. Only a full frame supersedes an in-flight decode.
func (c *Controller) queueFrame(frame protocol.FramePacket) {
	id := frame.WindowID
	if frame.Format != protocol.FrameFormatDirtyJPEG || c.frameGeneration[id] == 0 {
		c.frameAttempt++
		c.frameGeneration[id] = c.frameAttempt
	}
	queue, queued := c.queuedFrames[id]
	_, decoding := c.frameInFlight[id]
	queue.add(frame)
	c.queuedFrames[id] = queue
	if !queued && !decoding {
		c.scheduleFrame(id)
	}
}

// scheduleFrame runs under c.mu and adds a window with no active decoder.
func (c *Controller) scheduleFrame(id uint32) {
	c.frameOrder = append(c.frameOrder, id)
	select {
	case c.frameWake <- struct{}{}:
	default:
	}
}

// discardFrame runs under c.mu.
func (c *Controller) discardFrame(id uint32) {
	delete(c.queuedFrames, id)
	delete(c.frameGeneration, id)
	if pending := c.pendingOpen[id]; pending != nil {
		pending.frames = frameQueue{}
	}
	if index := slices.Index(c.frameOrder, id); index >= 0 {
		c.frameOrder = slices.Delete(c.frameOrder, index, index+1)
	}
}

func (c *Controller) frameWorker() {
	for range c.frameWake {
		for c.deliverFrame() {
		}
	}
}

func (c *Controller) deliverFrame() bool {
	c.mu.Lock()
	if c.closed || c.session == nil || len(c.frameOrder) == 0 {
		c.mu.Unlock()
		return false
	}
	id := c.frameOrder[0]
	queue := c.queuedFrames[id]
	frame := queue.full
	if frame.Format != 0 {
		queue.full = protocol.FramePacket{}
	} else {
		frame = queue.patches[0]
		queue.patches = slices.Delete(queue.patches, 0, 1)
	}
	if len(queue.patches) == 0 {
		delete(c.queuedFrames, id)
	} else {
		c.queuedFrames[id] = queue
	}
	generation := c.frameGeneration[id]
	c.frameInFlight[id] = struct{}{}
	c.frameOrder = slices.Delete(c.frameOrder, 0, 1)
	c.mu.Unlock()

	finish, err := c.host.PrepareFrame(frame)
	c.frameMu.Lock()
	c.mu.Lock()
	delete(c.frameInFlight, id)
	if _, queued := c.queuedFrames[id]; queued {
		c.scheduleFrame(id)
	}
	entry, open := c.open[id]
	_, exists := c.guestWindow(id, entry.spec.PID)
	present := !c.closed && open && exists && c.frameGeneration[id] == generation
	_, logged := c.loggedFrames[id]
	if present && err == nil && !logged {
		c.loggedFrames[id] = struct{}{}
	}
	if err == nil {
		finish(present)
	}
	c.mu.Unlock()
	c.frameMu.Unlock()
	if present && !logged && err == nil {
		log.Printf("Coherence: first frame window=%d %dx%d fmt=%d bytes=%d scale=%d",
			frame.WindowID, frame.Width, frame.Height, frame.Format, len(frame.Payload), frame.ScaleMilli)
	}
	if present {
		report(err)
	}
	return true
}

func report(err error) {
	if err != nil {
		log.Printf("Coherence: %v", err)
	}
}

func (c *Controller) windowCallbacks() winhost.Callbacks {
	return winhost.Callbacks{
		OnFocus: func(id uint32, pid int32) {
			c.focusWindow(id, pid, false)
		},
		OnResize: func(id uint32, pid int32, width, height int, target protocol.CaptureTarget) {
			c.withOpenWindow("resize_window", id, pid, false, func(s *bridge.Session) error {
				return s.ResizeWindow(context.Background(), id, pid, width, height, target)
			})
		},
		OnBoundsChanged: func(id uint32, pid int32, x, y, width, height int) {
			c.windowOps.Lock()
			defer c.windowOps.Unlock()
			c.mu.Lock()
			entry, open := c.open[id]
			remember := !c.closed && c.state.Preferences.RememberWindowLayout
			c.mu.Unlock()
			if remember && open && entry.spec.PID == pid && entry.root && !entry.spec.IsPopup {
				report(c.saveWindowLayouts(protocol.WindowLayout{
					Key: entry.layoutKey(), X: x, Y: y, Width: width, Height: height, Open: true,
				}))
			}
		},
		OnMinimized: c.windowVisibility,
		OnClose: func(id uint32, pid int32, byUser bool) {
			if byUser {
				c.windowOps.Lock()
				defer c.windowOps.Unlock()
				if c.host.HasWindow(id) {
					return
				}
				c.withOpenWindow("native_window_close", id, pid, false, func(s *bridge.Session) error {
					err := c.closeWindowInGuest(context.Background(), s, id, pid)
					if err != nil {
						message := err.Error()
						if strings.Contains(message, "window_still_open") ||
							!(strings.Contains(message, "window_control_failed") ||
								strings.Contains(message, "window_control_unavailable") ||
								strings.Contains(message, "close_failed")) {
							return errors.Join(err, c.restoreNativeWindow(s, id, pid))
						}
					}
					return c.withdrawWindow(context.Background(), s, id, pid, true)
				})
			}
		},
		OnRetract: func(id uint32, pid int32) {
			c.withOpenWindow("withdraw_window", id, pid, false, func(s *bridge.Session) error {
				return c.withdraw(context.Background(), s, id, pid)
			})
		},
		OnRetractAll: c.retractAll,
		OnTrayOpenWindow: func(id uint32, pid int32) {
			c.mu.Lock()
			s, closed := c.session, c.closed
			entry, open := c.open[id]
			c.mu.Unlock()
			if s == nil || closed {
				return
			}
			if open && entry.spec.PID == pid {
				report(c.host.BringToFront(id))
				return
			}
			go func() { report(c.openWindow(context.Background(), s, id, pid)) }()
		},
		OnTrayLaunchApp: func(bundleID, path string) {
			go func() {
				result, err := c.launch(context.Background(), launchArgs{BundleID: bundleID, Path: path, AutoPopOut: true})
				if message, ok := result["popOutError"].(string); ok {
					err = errors.New(message)
				}
				report(err)
			}()
		},
		OnTrayToggleVMWindow: func() {
			c.mu.Lock()
			if c.closed {
				c.mu.Unlock()
				return
			}
			hide := !c.vmWindowHidden()
			c.vmManualHidden = &hide
			c.mu.Unlock()
			c.syncVMWindow()
			c.syncTrayState()
		},
		OnTrayTogglePreference: func(key string) {
			go func() { report(c.toggleTrayPreference(key)) }()
		},
		OnMouse: func(ev protocol.MouseEvent) {
			if ev.Kind == "down" {
				c.focusWindow(ev.WindowID, ev.PID, true)
			}
			c.withOpenWindow("input_mouse", ev.WindowID, ev.PID, false, func(s *bridge.Session) error {
				return s.SendMouse(context.Background(), ev)
			})
		},
		OnKey: func(ev protocol.KeyEvent) {
			c.withOpenWindow("input_key", ev.WindowID, ev.PID, true, func(s *bridge.Session) error {
				return s.SendKey(context.Background(), ev)
			})
		},
		OnText: func(ev protocol.TextEvent) {
			c.withOpenWindow("input_text", ev.WindowID, ev.PID, true, func(s *bridge.Session) error {
				return s.SendText(context.Background(), ev)
			})
		},
		OnFileDrop: c.dropFiles,
	}
}

func (c *Controller) dropFiles(id uint32, pid int32, paths []string) {
	c.mu.Lock()
	entry, open := c.open[id]
	s := c.session
	enabled := c.state.Preferences.FileDropEnabled && !c.closed && open && !entry.spec.IsPopup && entry.spec.PID == pid
	if s == nil || !enabled || len(paths) == 0 {
		c.mu.Unlock()
		return
	}
	gateway := c.gateway
	c.dropWG.Add(1)
	c.mu.Unlock()

	paths = slices.Clone(paths)
	go func() {
		defer c.dropWG.Done()
		var dropID string
		var dropped []protocol.DroppedFile
		var skipped bridge.DropSkipReport
		var err error
		if gateway != nil {
			var cleanup func()
			dropID, dropped, skipped, cleanup, err = gateway.RegisterDropWithReport(paths)
			if cleanup != nil {
				defer cleanup()
			}
		} else {
			valid, files, skips := bridge.InspectDrop(paths)
			skipped = skips
			for i, path := range valid {
				data, err := readDroppedFile(path)
				if err != nil {
					skipped.Unreadable++
					report(err)
					continue
				}
				if len(data) > bridge.MaxDropFileBytes {
					skipped.TooLarge++
					report(fmt.Errorf("dropped file %q exceeds 32 MiB", path))
					continue
				}
				dropped = append(dropped, protocol.DroppedFile{Name: files[i].Name, DataBase64: base64.StdEncoding.EncodeToString(data)})
			}
		}
		if len(dropped) != 0 {
			_, err = s.DropFiles(context.Background(), id, pid, dropID, dropped)
		}
		var notice *protocol.DropNotice
		if err != nil {
			report(fmt.Errorf("drop files on window %d: %w", id, err))
			notice = &protocol.DropNotice{Code: "drop_failed", Message: err.Error(), TS: time.Now().UnixMilli()}
		} else if total := skipped.Directories + skipped.TooLarge + skipped.TooMany + skipped.Unreadable; total != 0 {
			var reasons []string
			for _, reason := range []struct {
				count int
				label string
			}{
				{skipped.Directories, "folder(s) or non-regular file(s)"},
				{skipped.TooLarge, "file(s) over 32 MiB"},
				{skipped.TooMany, "file(s) beyond the 10-file limit"},
				{skipped.Unreadable, "unreadable file(s)"},
			} {
				if reason.count != 0 {
					reasons = append(reasons, fmt.Sprintf("%d %s", reason.count, reason.label))
				}
			}
			notice = &protocol.DropNotice{
				Code: "drop_skipped", Message: "skipped " + strings.Join(reasons, ", "),
				SkippedCount: total, TS: time.Now().UnixMilli(),
			}
		}
		c.mu.Lock()
		c.lastDropNotice = notice
		c.mu.Unlock()
	}()
}

func readDroppedFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(file, bridge.MaxDropFileBytes+1))
	if err := errors.Join(readErr, file.Close()); err != nil {
		return nil, fmt.Errorf("read dropped file %q: %w", path, err)
	}
	return data, nil
}

func commandError(command string, id uint32, pid int32, start time.Time, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s window=%d pid=%d elapsed=%s: %w", command, id, pid, time.Since(start), err)
}

func (c *Controller) windowVisibility(id uint32, pid int32, minimized bool) {
	c.visibilityMu.Lock()
	defer c.visibilityMu.Unlock()
	c.mu.Lock()
	if pending := c.pendingOpen[id]; pending != nil && pending.pid == pid {
		pending.minimized = &minimized
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	c.withOpenWindow("window_visibility", id, pid, false, func(s *bridge.Session) error {
		return s.SendWindowVisibility(context.Background(), id, pid, minimized)
	})
}

func (c *Controller) withOpenWindow(command string, id uint32, pid int32, keyboard bool, forward func(*bridge.Session) error) {
	c.mu.Lock()
	entry, open := c.open[id]
	s := c.session
	valid := !c.closed && s != nil && open && entry.spec.PID == pid && (!keyboard || c.focusBlocked[id] == 0)
	c.mu.Unlock()
	if valid {
		start := time.Now()
		report(commandError(command, id, pid, start, forward(s)))
	}
}

func (c *Controller) focusWindow(id uint32, pid int32, retry bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	request := c.focusRequests[id]
	entry, open := c.open[id]
	_, exists := c.guestWindow(id, pid)
	s := c.session
	if c.closed || s == nil || !exists || (open && entry.spec.PID != pid) ||
		(!open && c.pendingOpen[id] == nil) || (retry && (c.focusBlocked[id] == 0 || request != nil)) {
		return
	}
	waitAck := c.agent != nil && bridge.SupportsFocusAck(c.agent.AgentVersion)
	c.focusAttempt++
	if waitAck {
		c.focusBlocked[id] = c.focusAttempt
	}
	if request != nil {
		*request = focusRequest{attempt: c.focusAttempt, waitAck: waitAck}
		return
	}
	request = &focusRequest{attempt: c.focusAttempt, waitAck: waitAck}
	c.focusRequests[id] = request
	c.focusWG.Go(func() { c.runFocus(s, id, pid, request) })
}

func (c *Controller) runFocus(s *bridge.Session, id uint32, pid int32, request *focusRequest) {
	for {
		c.mu.Lock()
		if c.closed || c.session != s || c.focusRequests[id] != request {
			c.mu.Unlock()
			return
		}
		if pending := c.pendingOpen[id]; pending != nil {
			// A new native window can receive focus before subscribe_window completes.
			c.mu.Unlock()
			select {
			case <-pending.ready:
				continue
			case <-s.Done():
				return
			}
		}
		if entry, open := c.open[id]; !open || entry.spec.PID != pid {
			delete(c.focusRequests, id)
			delete(c.focusBlocked, id)
			c.mu.Unlock()
			return
		}
		current := *request
		c.mu.Unlock()

		start := time.Now()
		send := s.FocusWindowNoWait
		if current.waitAck {
			send = s.FocusWindow
		}
		err := send(context.Background(), id, pid)
		c.mu.Lock()
		if c.focusRequests[id] != request || c.session != s || c.closed {
			c.mu.Unlock()
			return
		}
		if request.attempt != current.attempt {
			c.mu.Unlock()
			continue
		}
		delete(c.focusRequests, id)
		if err == nil {
			delete(c.focusBlocked, id)
		}
		c.mu.Unlock()
		report(commandError("focus_window", id, pid, start, err))
		return
	}
}

// restoreNativeWindow runs under windowOps.
func (c *Controller) restoreNativeWindow(s *bridge.Session, id uint32, pid int32) error {
	nativeIDs := c.host.OpenWindowIDs()
	c.frameMu.Lock()
	c.mu.Lock()
	entry, open := c.open[id]
	_, exists := c.guestWindow(id, pid)
	if c.closed || c.session != s || !open || entry.spec.PID != pid || !exists {
		c.mu.Unlock()
		c.frameMu.Unlock()
		return nil
	}
	for childID, child := range c.open {
		if child.spec.OwnerWindowID == id && !slices.Contains(nativeIDs, childID) {
			delete(c.open, childID)
			delete(c.stageParked, childID)
			c.discardFrame(childID)
			delete(c.focusBlocked, childID)
			delete(c.focusRequests, childID)
		}
	}
	delete(c.open, id)
	delete(c.stageParked, id)
	c.discardFrame(id)
	delete(c.focusBlocked, id)
	delete(c.focusRequests, id)
	c.mu.Unlock()
	c.frameMu.Unlock()
	c.syncVMWindow()
	err := c.subscribeWindow(context.Background(), s, id, pid, entry.root)
	if err != nil {
		c.syncTrayState()
	}
	return err
}

func (c *Controller) followWindows() {
	defer close(c.workerDone)
	// Reconciliation can wait for a command acknowledgment from the gateway reader.
	for range c.reconcile {
		c.mu.Lock()
		closed, s, windows := c.closed, c.session, slices.Clone(c.windows)
		c.mu.Unlock()
		if closed {
			return
		}
		if s != nil {
			c.reconcileWindows(s, windows)
		}
	}
}

func (c *Controller) reconcileWindows(s *bridge.Session, windows []protocol.GuestWindow) {
	c.windowOps.Lock()
	defer c.windowOps.Unlock()
	c.mu.Lock()
	if c.closed || c.session != s || !slices.Equal(c.windows, windows) {
		c.mu.Unlock()
		return
	}
	open := maps.Clone(c.open)
	for id, pid := range c.dismissed {
		if _, found := c.guestWindow(id, pid); !found {
			delete(c.dismissed, id)
		}
	}
	initial := c.initialWindows
	if !c.seededWindows && len(initial) > 0 {
		c.seededWindows = true
		c.initialWindows = nil
	}
	var newWindows []protocol.GuestWindow
	if c.seededWindows {
		seen := make(map[uint32]int32, len(windows))
		for _, w := range windows {
			seen[w.ID] = w.PID
			pid, previouslySeen := c.seenWindows[w.ID]
			if c.state.Preferences.AutoPopOutNewWindows && !w.IsPopup && (!previouslySeen || pid != w.PID) {
				newWindows = append(newWindows, w)
			}
		}
		c.seenWindows = seen
	}
	remember := c.state.Preferences.RememberWindowLayout
	c.mu.Unlock()

	ctx := context.Background()
	for id, entry := range open {
		c.mu.Lock()
		if c.closed || c.session != s {
			c.mu.Unlock()
			return
		}
		w, exists := c.guestWindow(id, entry.spec.PID)
		owner := c.windowOwner(w)
		if exists && (entry.root || owner.ID != 0) {
			spec := c.windowSpec(w, owner)
			stageManager := c.agent != nil && c.agent.StageManagerEnabled
			if stageManager && !entry.spec.IsPopup && !w.IsPopup &&
				isStageManagerThumbnail(entry.spec.Width, entry.spec.Height, spec.Width, spec.Height) {
				c.stageParked[id] = struct{}{}
				c.discardFrame(id)
				spec.Width, spec.Height = entry.spec.Width, entry.spec.Height
				spec.X, spec.Y = entry.spec.X, entry.spec.Y
			} else {
				delete(c.stageParked, id)
			}
			c.mu.Unlock()
			if spec != entry.spec {
				if err := c.host.UpdateWindow(spec); err != nil {
					report(err)
					continue
				}
			}
			c.mu.Lock()
			_, stillExists := c.guestWindow(id, entry.spec.PID)
			if c.session == s && !c.closed && stillExists {
				c.open[id] = openWindow{spec: spec, ownerID: owner.ID, root: entry.root}
			}
			c.mu.Unlock()
			continue
		}
		c.mu.Unlock()
		report(c.removeWindow(ctx, s, id))
	}

	if remember {
		c.restoreWindowLayouts(ctx, s, initial)
	}
	for _, w := range newWindows {
		c.mu.Lock()
		_, open := c.open[w.ID]
		_, dismissed := c.dismissed[w.ID]
		current, exists := c.guestWindow(w.ID, w.PID)
		c.mu.Unlock()
		if exists && !current.IsPopup && !open && !dismissed {
			report(c.subscribeWindow(ctx, s, w.ID, w.PID, true))
		}
	}
	for _, w := range windows {
		c.mu.Lock()
		_, open := c.open[w.ID]
		_, dismissed := c.dismissed[w.ID]
		c.mu.Unlock()
		if !open && !dismissed {
			report(c.subscribeWindow(ctx, s, w.ID, w.PID, false))
		}
	}
}

// restoreWindowLayouts runs under windowOps and tries main windows before other windows of the same app.
func (c *Controller) restoreWindowLayouts(ctx context.Context, s *bridge.Session, initial []protocol.GuestWindow) {
	for _, main := range []bool{true, false} {
		for _, w := range initial {
			if w.IsPopup || w.IsMain != main {
				continue
			}
			key := layoutKey(w)
			c.mu.Lock()
			_, open := c.open[w.ID]
			_, dismissed := c.dismissed[w.ID]
			current, exists := c.guestWindow(w.ID, w.PID)
			layout, _ := c.savedWindowLayout(key)
			restore := !c.closed && c.session == s && exists && !current.IsPopup &&
				!open && !dismissed && layout.Open && !c.restoredLayouts[key]
			if restore {
				c.restoredLayouts[key] = true
			}
			c.mu.Unlock()
			if restore {
				report(c.subscribeWindow(ctx, s, w.ID, w.PID, true))
			}
		}
	}
}

func isStageManagerThumbnail(prevW, prevH, nextW, nextH int) bool {
	return prevW >= 320 && prevH >= 220 && nextW > 0 && nextH > 0 &&
		nextW <= 260 && nextH <= 180 && nextW*2 <= prevW && nextH*2 <= prevH
}

// guestWindow and windowOwner read the state protected by c.mu.
func (c *Controller) guestWindow(id uint32, pid int32) (protocol.GuestWindow, bool) {
	for _, w := range c.windows {
		if w.ID == id && (pid == 0 || w.PID == pid) {
			return w, true
		}
	}
	return protocol.GuestWindow{}, false
}

func (c *Controller) windowOwner(w protocol.GuestWindow) protocol.GuestWindow {
	if w.OwnerWindowID != 0 {
		entry, open := c.open[w.OwnerWindowID]
		if open {
			owner, _ := c.guestWindow(w.OwnerWindowID, entry.spec.PID)
			return owner
		}
		return protocol.GuestWindow{}
	}
	if !w.IsPopup {
		return protocol.GuestWindow{}
	}
	var owner protocol.GuestWindow
	for id, entry := range c.open {
		if !entry.root || entry.spec.IsPopup || entry.spec.PID != w.PID {
			continue
		}
		candidate, exists := c.guestWindow(id, w.PID)
		if exists && (owner.ID == 0 || candidate.IsMain && !owner.IsMain ||
			candidate.IsMain == owner.IsMain && candidate.ID < owner.ID) {
			owner = candidate
		}
	}
	return owner
}

func (c *Controller) windowSpec(w, owner protocol.GuestWindow) winhost.WindowSpec {
	spec := winhost.WindowSpec{
		WindowID: w.ID, PID: w.PID, Title: w.Title, AppName: w.AppName, BundleID: w.BundleID,
		Width: int(w.Width), Height: int(w.Height), X: int(w.X), Y: int(w.Y), HasPosition: true,
		IsPopup: w.IsPopup, Borderless: c.state.Preferences.WindowStyle == "borderless",
		InputMode: c.state.Preferences.InputMode, CtrlToCmd: c.state.Preferences.CtrlToCmd, WinToCmd: c.state.Preferences.WinToCmd,
		AllowUpscaling:  c.state.Preferences.AllowUpscaling,
		FileDropEnabled: c.state.Preferences.FileDropEnabled,
	}
	for _, app := range c.apps {
		if app.IconPNGBase64 == "" {
			continue
		}
		if w.BundleID != "" && strings.EqualFold(w.BundleID, app.BundleID) {
			spec.IconPNGBase64 = app.IconPNGBase64
			break
		}
		if spec.IconPNGBase64 == "" && w.AppName != "" && strings.EqualFold(w.AppName, app.Name) {
			spec.IconPNGBase64 = app.IconPNGBase64
		}
	}
	if w.IsPopup && owner.ID != 0 {
		spec.OwnerWindowID = owner.ID
		spec.OffsetX, spec.OffsetY = int(math.Round(w.X-owner.X)), int(math.Round(w.Y-owner.Y))
	}
	if !w.IsPopup && c.state.Preferences.RememberWindowLayout {
		if layout, ok := c.savedWindowLayout(layoutKey(w)); ok {
			spec.X, spec.Y = layout.X, layout.Y
		}
	}
	return spec
}

func layoutKey(w protocol.GuestWindow) string {
	if bundleID := strings.TrimSpace(w.BundleID); bundleID != "" {
		return strings.ToLower(bundleID)
	}
	return "app:" + strings.ToLower(strings.TrimSpace(w.AppName))
}

func (w openWindow) layoutKey() string {
	return layoutKey(protocol.GuestWindow{BundleID: w.spec.BundleID, AppName: w.spec.AppName})
}

// savedWindowLayout reads the state protected by c.mu.
func (c *Controller) savedWindowLayout(key string) (protocol.WindowLayout, bool) {
	for _, layout := range c.state.WindowLayouts {
		if layout.Key == key {
			return layout, true
		}
	}
	return protocol.WindowLayout{}, false
}

func (c *Controller) snapshotWindowLayout(entry openWindow, open bool) protocol.WindowLayout {
	key := entry.layoutKey()
	if x, y, width, height, ok := c.host.WindowBounds(entry.spec.WindowID); ok {
		return protocol.WindowLayout{Key: key, X: x, Y: y, Width: width, Height: height, Open: open}
	}
	if !open {
		c.mu.Lock()
		previous, found := c.savedWindowLayout(key)
		c.mu.Unlock()
		if found {
			previous.Open = false
			return previous
		}
	}
	return protocol.WindowLayout{
		Key: key, X: entry.spec.X, Y: entry.spec.Y, Width: entry.spec.Width, Height: entry.spec.Height, Open: open,
	}
}

func (c *Controller) saveWindowLayouts(layouts ...protocol.WindowLayout) error {
	_, err := c.updateState(func(state *store.State) error {
		state.WindowLayouts = append(state.WindowLayouts, layouts...)
		return nil
	})
	return err
}

func (c *Controller) openWindow(ctx context.Context, s *bridge.Session, id uint32, pid int32) error {
	c.windowOps.Lock()
	defer c.windowOps.Unlock()
	return c.subscribeWindow(ctx, s, id, pid, true)
}

// subscribeWindow runs under windowOps so failed subscriptions cannot close a replacement HWND.
func (c *Controller) subscribeWindow(ctx context.Context, s *bridge.Session, id uint32, pid int32, root bool) error {
	c.mu.Lock()
	if c.closed || c.session != s {
		c.mu.Unlock()
		return bridge.ErrDisconnected
	}
	w, exists := c.guestWindow(id, pid)
	if !exists {
		c.mu.Unlock()
		if root {
			return fmt.Errorf("window %d not found for process %d", id, pid)
		}
		return nil
	}
	entry, open := c.open[id]
	owner := c.windowOwner(w)
	if !root && (open || owner.ID == 0) {
		c.mu.Unlock()
		return nil
	}
	spec := c.windowSpec(w, owner)
	if open && entry.spec.PID != pid {
		c.mu.Unlock()
		return fmt.Errorf("window %d is still open for process %d", id, entry.spec.PID)
	}
	pending := &pendingWindow{ready: make(chan struct{}), pid: pid}
	defer close(pending.ready)
	c.pendingOpen[id] = pending
	c.mu.Unlock()
	if !open {
		if err := c.host.OpenWindow(spec); err != nil {
			c.mu.Lock()
			delete(c.pendingOpen, id)
			c.mu.Unlock()
			return err
		}
	}
	start := time.Now()
	_, err := s.SubscribeWindow(ctx, id, pid, c.host.WindowCaptureTarget(id))
	report(commandError("subscribe_window", id, pid, start, err))
	// Preserve native visibility changes received while waiting for the subscription.
	c.visibilityMu.Lock()
	c.frameMu.Lock()
	c.mu.Lock()
	delete(c.pendingOpen, id)
	_, registered := c.open[id]
	remember := c.state.Preferences.RememberWindowLayout
	cleanup := !registered && !open && (errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded))
	if err == nil {
		current, exists := c.guestWindow(id, pid)
		currentOwner := c.windowOwner(current)
		switch {
		case c.closed || c.session != s:
			err = bridge.ErrDisconnected
		case !exists || !root && currentOwner.ID == 0:
			err = fmt.Errorf("window %d is no longer available", id)
		default:
			if open {
				spec = entry.spec
			}
			c.open[id] = openWindow{spec: spec, ownerID: owner.ID, root: root || entry.root}
			if pending.frames.full.Format != 0 {
				c.queueFrame(pending.frames.full)
			}
			for _, patch := range pending.frames.patches {
				c.queueFrame(patch)
			}
			delete(c.dismissed, id)
			if !open || root && !entry.root {
				c.signalWindows()
			}
		}
	}
	c.mu.Unlock()
	c.frameMu.Unlock()
	if err == nil && pending.minimized != nil {
		start := time.Now()
		report(commandError("window_visibility", id, pid, start,
			s.SendWindowVisibility(context.Background(), id, pid, *pending.minimized)))
	}
	c.visibilityMu.Unlock()
	if err != nil {
		if open {
			return errors.Join(err, c.withdrawWindow(ctx, s, id, pid, false))
		}
		if cleanup {
			err = errors.Join(err, s.UnsubscribeWindow(context.Background(), id))
		}
		return errors.Join(err, c.host.CloseWindow(id))
	}
	if remember && root && !spec.IsPopup {
		report(c.saveWindowLayouts(c.snapshotWindowLayout(openWindow{spec: spec}, true)))
	}
	c.syncVMWindow()
	c.syncTrayState()
	return nil
}

func (c *Controller) removeWindow(ctx context.Context, s *bridge.Session, id uint32) error {
	c.frameMu.Lock()
	if err := c.host.CloseWindow(id); err != nil {
		c.frameMu.Unlock()
		return err
	}
	c.mu.Lock()
	entry := c.open[id]
	delete(c.open, id)
	delete(c.stageParked, id)
	c.discardFrame(id)
	delete(c.loggedFrames, id)
	delete(c.focusBlocked, id)
	delete(c.focusRequests, id)
	c.mu.Unlock()
	c.frameMu.Unlock()
	c.syncVMWindow()
	c.syncTrayState()
	start := time.Now()
	return commandError("unsubscribe_window", id, entry.spec.PID, start, s.UnsubscribeWindow(ctx, id))
}

func (c *Controller) withdraw(ctx context.Context, s *bridge.Session, id uint32, pid int32) error {
	c.windowOps.Lock()
	defer c.windowOps.Unlock()
	return c.withdrawWindow(ctx, s, id, pid, true)
}

func (c *Controller) withdrawWindow(ctx context.Context, s *bridge.Session, id uint32, pid int32, byUser bool) error {
	c.mu.Lock()
	if c.closed || c.session != s {
		c.mu.Unlock()
		return bridge.ErrDisconnected
	}
	entry, open := c.open[id]
	if open && entry.spec.PID != pid {
		c.mu.Unlock()
		return fmt.Errorf("window %d is open for process %d", id, entry.spec.PID)
	}
	c.dismissed[id] = pid
	remember := c.state.Preferences.RememberWindowLayout
	var followers []uint32
	for followerID, follower := range c.open {
		if follower.ownerID == id && !follower.root {
			followers = append(followers, followerID)
		}
	}
	c.mu.Unlock()

	var err error
	if open {
		if byUser && remember && entry.root && !entry.spec.IsPopup {
			report(c.saveWindowLayouts(c.snapshotWindowLayout(entry, false)))
		}
		err = c.removeWindow(ctx, s, id)
	}
	for _, followerID := range followers {
		err = errors.Join(err, c.removeWindow(ctx, s, followerID))
	}
	return err
}

func (c *Controller) retractAll() {
	c.windowOps.Lock()
	defer c.windowOps.Unlock()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	s, ids := c.session, c.openIDs()
	var ordinary []openWindow
	for id, entry := range c.open {
		c.dismissed[id] = entry.spec.PID
	}
	if c.state.Preferences.RememberWindowLayout {
		for _, id := range ids {
			if entry := c.open[id]; entry.root && !entry.spec.IsPopup {
				ordinary = append(ordinary, entry)
			}
		}
	}
	c.mu.Unlock()

	if len(ordinary) > 0 {
		layouts := make([]protocol.WindowLayout, 0, len(ordinary))
		for _, entry := range ordinary {
			layouts = append(layouts, c.snapshotWindowLayout(entry, false))
		}
		report(c.saveWindowLayouts(layouts...))
	}
	for _, id := range ids {
		report(c.removeWindow(context.Background(), s, id))
	}
	c.mu.Lock()
	c.vmManualHidden = nil
	c.mu.Unlock()
	c.syncVMWindow()
	c.syncTrayState()
}

func (c *Controller) openIDs() []uint32 {
	return append([]uint32{}, slices.Sorted(maps.Keys(c.open))...)
}
