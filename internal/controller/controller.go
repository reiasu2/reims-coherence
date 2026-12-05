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

	windowOps       sync.Mutex
	reconcile       chan struct{}
	workerDone      chan struct{}
	frameMu         sync.Mutex // Serializes frame delivery with native window removal.
	frameWake       chan struct{}
	frameWorkerDone chan struct{}
	trayMu          sync.Mutex

	mu             sync.Mutex
	closed         bool
	session        *bridge.Session
	agent          *protocol.AgentInfo
	apps           []protocol.GuestApp
	pinnedApps     []string
	windows        []protocol.GuestWindow
	activePID      int32
	open           map[uint32]openWindow
	stageParked    map[uint32]struct{}
	pendingOpen    map[uint32]struct{}
	pendingFrames  map[uint32]protocol.FramePacket
	latestFrames   map[uint32]protocol.FramePacket
	frameOrder     []uint32
	loggedFrames   map[uint32]struct{}
	focusBlocked   map[uint32]uint64
	focusAttempt   uint64
	dismissed      map[uint32]int32
	preferences    protocol.Preferences
	vmHider        interface{ SetHidden(bool) }
	vmHidden       bool
	vmManualHidden *bool
	changed        chan struct{}

	lastDropNotice *protocol.DropNotice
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
		stageParked: make(map[uint32]struct{}),
		pendingOpen: make(map[uint32]struct{}), pendingFrames: make(map[uint32]protocol.FramePacket),
		latestFrames: make(map[uint32]protocol.FramePacket),
		frameWake:    make(chan struct{}, 1), frameWorkerDone: make(chan struct{}),
		loggedFrames: make(map[uint32]struct{}),
		focusBlocked: make(map[uint32]uint64),
		preferences:  state.Preferences, changed: make(chan struct{}),
		pinnedApps: state.PinnedBundleIDs,
		reconcile:  make(chan struct{}, 1), workerDone: make(chan struct{}),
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
	go c.frameWorker()
	return c, nil
}

// Close waits for gateway callbacks before shutting down the native window manager.
func (c *Controller) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.syncVMWindow()
		c.signalWindows()
		c.mu.Unlock()
		gatewayErr := c.gateway.Close()
		c.dropWG.Wait()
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
			c.host.SetCursor("arrow")
			ids := c.openIDs()
			clear(c.open)
			c.vmManualHidden = nil
			c.syncVMWindow()
			clear(c.stageParked)
			clear(c.pendingOpen)
			clear(c.pendingFrames)
			clear(c.latestFrames)
			c.frameOrder = c.frameOrder[:0]
			clear(c.loggedFrames)
			clear(c.focusBlocked)
			clear(c.dismissed)
			c.signalWindows()
			c.mu.Unlock()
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
				c.signalWindows()
			case *protocol.WindowClosed:
				c.windows = slices.DeleteFunc(c.windows, func(w protocol.GuestWindow) bool { return w.ID == msg.WindowID })
				delete(c.dismissed, msg.WindowID)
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
			if _, pending := c.pendingOpen[frame.WindowID]; pending {
				c.pendingFrames[frame.WindowID] = frame
				return
			}
			if _, open := c.open[frame.WindowID]; open {
				c.queueFrame(frame)
			}
		},
	}
}

// syncVMWindow runs under c.mu.
func (c *Controller) syncVMWindow() {
	hide := c.preferences.AutoHideVMWindow && len(c.open) > 0
	if c.vmManualHidden != nil {
		hide = *c.vmManualHidden
	}
	c.vmHidden = !c.closed && hide
	c.vmHider.SetHidden(c.vmHidden)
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
		Enabled: c.preferences.TrayIconEnabled, Connected: c.session != nil, VMWindowHidden: c.vmHidden,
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
				Pinned: slices.Contains(c.pinnedApps, app.BundleID),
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

// queueFrame runs under c.mu. Replacing a frame preserves its window's place in line.
func (c *Controller) queueFrame(frame protocol.FramePacket) {
	if _, queued := c.latestFrames[frame.WindowID]; !queued {
		c.frameOrder = append(c.frameOrder, frame.WindowID)
	}
	c.latestFrames[frame.WindowID] = frame
	select {
	case c.frameWake <- struct{}{}:
	default:
	}
}

// discardFrame runs under c.mu.
func (c *Controller) discardFrame(id uint32) {
	delete(c.latestFrames, id)
	if index := slices.Index(c.frameOrder, id); index >= 0 {
		c.frameOrder = slices.Delete(c.frameOrder, index, index+1)
	}
}

func (c *Controller) frameWorker() {
	defer close(c.frameWorkerDone)
	for range c.frameWake {
		for c.deliverFrame() {
		}
	}
}

func (c *Controller) deliverFrame() bool {
	c.frameMu.Lock()
	defer c.frameMu.Unlock()
	c.mu.Lock()
	if c.closed || c.session == nil || len(c.frameOrder) == 0 {
		c.mu.Unlock()
		return false
	}
	// Disconnect clears the queue under c.mu before a replacement session can enqueue.
	id := c.frameOrder[0]
	frame := c.latestFrames[id]
	delete(c.latestFrames, id)
	c.frameOrder = slices.Delete(c.frameOrder, 0, 1)
	_, open := c.open[id]
	_, logged := c.loggedFrames[id]
	if open && !logged {
		c.loggedFrames[id] = struct{}{}
	}
	c.mu.Unlock()
	if !open {
		return true
	}
	err := c.host.PushFrame(frame)
	if !logged && err == nil {
		log.Printf("Coherence: first frame window=%d %dx%d fmt=%d bytes=%d scale=%d",
			frame.WindowID, frame.Width, frame.Height, frame.Format, len(frame.Payload), frame.ScaleMilli)
	}
	report(err)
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
			report(c.focusWindow(id, pid, false))
		},
		OnResize: func(id uint32, pid int32, width, height int) {
			c.withOpenWindow(id, pid, false, func(s *bridge.Session) error {
				return s.ResizeWindow(context.Background(), id, pid, width, height, c.host.WindowScaleMilli(id))
			})
		},
		OnClose: func(id uint32, pid int32, byUser bool) {
			if byUser && !c.host.HasWindow(id) {
				c.withOpenWindow(id, pid, false, func(s *bridge.Session) error {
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
					return c.withdraw(context.Background(), s, id, pid)
				})
			}
		},
		OnRetract: func(id uint32, pid int32) {
			c.withOpenWindow(id, pid, false, func(s *bridge.Session) error {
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
			hide := !c.vmHidden
			c.vmManualHidden = &hide
			c.syncVMWindow()
			c.mu.Unlock()
			c.syncTrayState()
		},
		OnMouse: func(ev protocol.MouseEvent) {
			if ev.Kind == "down" {
				report(c.focusWindow(ev.WindowID, ev.PID, true))
			}
			c.withOpenWindow(ev.WindowID, ev.PID, false, func(s *bridge.Session) error {
				return s.SendMouse(context.Background(), ev)
			})
		},
		OnKey: func(ev protocol.KeyEvent) {
			c.withOpenWindow(ev.WindowID, ev.PID, true, func(s *bridge.Session) error {
				return s.SendKey(context.Background(), ev)
			})
		},
		OnText: func(ev protocol.TextEvent) {
			c.withOpenWindow(ev.WindowID, ev.PID, true, func(s *bridge.Session) error {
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
	enabled := c.preferences.FileDropEnabled && !c.closed && open && !entry.spec.IsPopup && entry.spec.PID == pid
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

func (c *Controller) withOpenWindow(id uint32, pid int32, keyboard bool, forward func(*bridge.Session) error) {
	c.mu.Lock()
	entry, open := c.open[id]
	s := c.session
	valid := !c.closed && s != nil && open && entry.spec.PID == pid && (!keyboard || c.focusBlocked[id] == 0)
	c.mu.Unlock()
	if valid {
		report(forward(s))
	}
}

func (c *Controller) focusWindow(id uint32, pid int32, retry bool) error {
	c.mu.Lock()
	if retry && c.focusBlocked[id] == 0 {
		c.mu.Unlock()
		return nil
	}
	_, pending := c.pendingOpen[id]
	if pending {
		// The native window can receive focus before its subscription is confirmed.
		c.mu.Unlock()
		c.windowOps.Lock()
		c.windowOps.Unlock()
		c.mu.Lock()
	}
	entry, open := c.open[id]
	s := c.session
	if c.closed || s == nil || !open || entry.spec.PID != pid {
		c.mu.Unlock()
		return nil
	}
	if c.agent == nil || !bridge.SupportsFocusAck(c.agent.AgentVersion) {
		c.mu.Unlock()
		return s.FocusWindowNoWait(context.Background(), id, pid)
	}
	c.focusAttempt++
	attempt := c.focusAttempt
	c.focusBlocked[id] = attempt
	c.mu.Unlock()

	if err := s.FocusWindow(context.Background(), id, pid); err != nil {
		return err
	}
	c.mu.Lock()
	if c.focusBlocked[id] == attempt {
		delete(c.focusBlocked, id)
	}
	c.mu.Unlock()
	return nil
}

func (c *Controller) restoreNativeWindow(s *bridge.Session, id uint32, pid int32) error {
	c.windowOps.Lock()
	defer c.windowOps.Unlock()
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
		}
	}
	delete(c.open, id)
	delete(c.stageParked, id)
	c.discardFrame(id)
	delete(c.focusBlocked, id)
	c.syncVMWindow()
	c.mu.Unlock()
	c.frameMu.Unlock()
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
		IsPopup: w.IsPopup, Borderless: c.preferences.WindowStyle == "borderless",
		InputMode: c.preferences.InputMode, CtrlToCmd: c.preferences.CtrlToCmd, WinToCmd: c.preferences.WinToCmd,
		FileDropEnabled: c.preferences.FileDropEnabled,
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
	return spec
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
	c.pendingOpen[id] = struct{}{}
	c.mu.Unlock()
	if !open {
		if err := c.host.OpenWindow(spec); err != nil {
			c.mu.Lock()
			delete(c.pendingOpen, id)
			delete(c.pendingFrames, id)
			c.mu.Unlock()
			return err
		}
	}
	_, err := s.SubscribeWindow(ctx, id, pid, c.host.WindowScaleMilli(id))
	c.frameMu.Lock()
	c.mu.Lock()
	frame, buffered := c.pendingFrames[id]
	delete(c.pendingOpen, id)
	delete(c.pendingFrames, id)
	_, registered := c.open[id]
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
			c.syncVMWindow()
			if buffered {
				c.queueFrame(frame)
			}
			delete(c.dismissed, id)
			if !open || root && !entry.root {
				c.signalWindows()
			}
		}
	}
	c.mu.Unlock()
	c.frameMu.Unlock()
	if err != nil {
		if open {
			return errors.Join(err, c.withdrawWindow(ctx, s, id, pid))
		}
		if cleanup {
			err = errors.Join(err, s.UnsubscribeWindow(context.Background(), id))
		}
		return errors.Join(err, c.host.CloseWindow(id))
	}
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
	delete(c.open, id)
	delete(c.stageParked, id)
	c.discardFrame(id)
	delete(c.loggedFrames, id)
	delete(c.focusBlocked, id)
	c.syncVMWindow()
	c.mu.Unlock()
	c.frameMu.Unlock()
	c.syncTrayState()
	return s.UnsubscribeWindow(ctx, id)
}

func (c *Controller) withdraw(ctx context.Context, s *bridge.Session, id uint32, pid int32) error {
	c.windowOps.Lock()
	defer c.windowOps.Unlock()
	return c.withdrawWindow(ctx, s, id, pid)
}

func (c *Controller) withdrawWindow(ctx context.Context, s *bridge.Session, id uint32, pid int32) error {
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
	var followers []uint32
	for followerID, follower := range c.open {
		if follower.ownerID == id && !follower.root {
			followers = append(followers, followerID)
		}
	}
	c.mu.Unlock()

	var err error
	if open {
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
	for id, entry := range c.open {
		c.dismissed[id] = entry.spec.PID
	}
	c.mu.Unlock()

	for _, id := range ids {
		report(c.removeWindow(context.Background(), s, id))
	}
	c.mu.Lock()
	c.vmManualHidden = nil
	c.syncVMWindow()
	c.mu.Unlock()
	c.syncTrayState()
}

func (c *Controller) openIDs() []uint32 {
	return append([]uint32{}, slices.Sorted(maps.Keys(c.open))...)
}
