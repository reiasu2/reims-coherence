package controller

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"slices"
	"sync"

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

	closeOnce sync.Once
	closeErr  error

	windowOps  sync.Mutex
	reconcile  chan struct{}
	workerDone chan struct{}

	mu          sync.Mutex
	closed      bool
	session     *bridge.Session
	agent       *protocol.AgentInfo
	apps        []protocol.GuestApp
	windows     []protocol.GuestWindow
	activePID   int32
	open        map[uint32]openWindow
	dismissed   map[uint32]int32
	preferences protocol.Preferences
	changed     chan struct{}
}

type openWindow struct {
	spec    winhost.WindowSpec
	ownerID uint32
	root    bool
}

func Start(data *store.Store, newManager func(winhost.Callbacks) winhost.Manager) (*Controller, error) {
	return start(data, data.Config().Port, newManager)
}

func StartContext(ctx context.Context, data *store.Store, newManager func(winhost.Callbacks) winhost.Manager) (*Controller, error) {
	return startContext(ctx, data, data.Config().Port, newManager)
}

func start(data *store.Store, port int, newManager func(winhost.Callbacks) winhost.Manager) (*Controller, error) {
	return startContext(context.Background(), data, port, newManager)
}

func startContext(ctx context.Context, data *store.Store, port int, newManager func(winhost.Callbacks) winhost.Manager) (*Controller, error) {
	state, err := data.LoadState()
	if err != nil {
		return nil, err
	}
	c := &Controller{
		store: data, open: make(map[uint32]openWindow), dismissed: make(map[uint32]int32),
		preferences: state.Preferences, changed: make(chan struct{}),
		reconcile: make(chan struct{}, 1), workerDone: make(chan struct{}),
	}
	c.host = newManager(c.windowCallbacks())
	c.host.SetPreferences(state.Preferences)
	config := data.Config()
	gateway, err := bridge.StartWithOptions(ctx, bridge.Options{
		InstallOptions: agentembed.InstallOptions{Port: port, Token: config.Token},
	}, c.gatewayCallbacks())
	if err != nil {
		return nil, errors.Join(err, c.host.Close())
	}
	c.gateway = gateway
	go c.followWindows()
	return c, nil
}

// Close waits for gateway callbacks before shutting down the native window manager.
func (c *Controller) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.signalWindows()
		c.mu.Unlock()
		gatewayErr := c.gateway.Close()
		<-c.workerDone
		c.windowOps.Lock()
		c.closeErr = errors.Join(gatewayErr, c.host.Close())
		c.windowOps.Unlock()
	})
	return c.closeErr
}

func (c *Controller) gatewayCallbacks() bridge.Callbacks {
	return bridge.Callbacks{
		OnConnect: func(s *bridge.Session) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if !c.closed {
				c.session = s
			}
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
			clear(c.dismissed)
			c.signalWindows()
			c.mu.Unlock()

			c.windowOps.Lock()
			for _, id := range ids {
				report(c.host.CloseWindow(id))
			}
			c.windowOps.Unlock()
		},
		OnMessage: func(s *bridge.Session, message protocol.Message) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.closed || c.session != s {
				return
			}
			switch msg := message.(type) {
			case *protocol.Hello:
				c.agent = &msg.AgentInfo
			case *protocol.AppsSnapshot:
				c.apps = msg.Apps
			case *protocol.WindowsSnapshot:
				c.windows, c.activePID = slices.Clone(msg.Windows), msg.ActivePID
				c.signalWindows()
			case *protocol.WindowClosed:
				c.windows = slices.DeleteFunc(c.windows, func(w protocol.GuestWindow) bool { return w.ID == msg.WindowID })
				delete(c.dismissed, msg.WindowID)
				c.signalWindows()
			case *protocol.Error:
				if msg.RequestID == "" {
					log.Printf("macOS agent %s: %s", msg.Code, msg.Message)
				}
			}
		},
		OnFrame: func(s *bridge.Session, frame protocol.FramePacket) {
			c.mu.Lock()
			_, open := c.open[frame.WindowID]
			show := open && !c.closed && c.session == s
			c.mu.Unlock()
			if show {
				report(c.host.PushFrame(frame))
			}
		},
	}
}

func (c *Controller) signalWindows() {
	close(c.changed)
	c.changed = make(chan struct{})
	select {
	case c.reconcile <- struct{}{}:
	default:
	}
}

func report(err error) {
	if err != nil {
		log.Printf("Coherence: %v", err)
	}
}

func (c *Controller) windowCallbacks() winhost.Callbacks {
	return winhost.Callbacks{
		OnFocus: func(id uint32, pid int32) {
			c.withOpenWindow(id, pid, func(s *bridge.Session) error {
				return s.FocusWindow(context.Background(), id, pid)
			})
		},
		OnResize: func(id uint32, pid int32, width, height int) {
			c.withOpenWindow(id, pid, func(s *bridge.Session) error {
				return s.ResizeWindow(context.Background(), id, pid, width, height)
			})
		},
		OnClose: func(id uint32, pid int32, byUser bool) {
			if byUser && !c.host.HasWindow(id) {
				c.withOpenWindow(id, pid, func(s *bridge.Session) error {
					err := c.closeWindowInGuest(context.Background(), s, id, pid)
					if err != nil {
						c.windowOps.Lock()
						defer c.windowOps.Unlock()
						c.mu.Lock()
						entry, open := c.open[id]
						w, exists := c.guestWindow(id, pid)
						restore := !c.closed && c.session == s && open && exists && entry.spec.PID == pid
						spec := c.windowSpec(w, c.windowOwner(w))
						c.mu.Unlock()
						if restore {
							return errors.Join(err, c.host.OpenWindow(spec))
						}
						return err
					}
					return c.withdraw(context.Background(), s, id, pid)
				})
			}
		},
		OnMouse: func(ev protocol.MouseEvent) {
			c.withOpenWindow(ev.WindowID, ev.PID, func(s *bridge.Session) error {
				return s.SendMouse(context.Background(), ev)
			})
		},
		OnKey: func(ev protocol.KeyEvent) {
			c.withOpenWindow(ev.WindowID, ev.PID, func(s *bridge.Session) error {
				return s.SendKey(context.Background(), ev)
			})
		},
		OnText: func(ev protocol.TextEvent) {
			c.withOpenWindow(ev.WindowID, ev.PID, func(s *bridge.Session) error {
				return s.SendText(context.Background(), ev)
			})
		},
	}
}

func (c *Controller) withOpenWindow(id uint32, pid int32, forward func(*bridge.Session) error) {
	c.mu.Lock()
	entry, open := c.open[id]
	s := c.session
	valid := !c.closed && s != nil && open && entry.spec.PID == pid
	c.mu.Unlock()
	if valid {
		report(forward(s))
	}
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
		WindowID: w.ID, PID: w.PID, Title: w.Title, AppName: w.AppName,
		Width: int(w.Width), Height: int(w.Height), X: int(w.X), Y: int(w.Y), HasPosition: true,
		IsPopup: w.IsPopup, Borderless: c.preferences.WindowStyle == "borderless",
		InputMode: c.preferences.InputMode, CtrlToCmd: c.preferences.CtrlToCmd,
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
	c.mu.Unlock()

	if open && entry.spec.PID != pid {
		return fmt.Errorf("window %d is still open for process %d", id, entry.spec.PID)
	}
	if !open {
		if err := c.host.OpenWindow(spec); err != nil {
			return err
		}
	}
	_, err := s.SubscribeWindow(ctx, id, pid)
	if err == nil {
		c.mu.Lock()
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
			delete(c.dismissed, id)
			if !open || root && !entry.root {
				c.signalWindows()
			}
		}
		c.mu.Unlock()
	}
	if err != nil {
		if open {
			return errors.Join(err, c.withdrawWindow(ctx, s, id, pid))
		}
		return errors.Join(err, c.host.CloseWindow(id))
	}
	return nil
}

func (c *Controller) removeWindow(ctx context.Context, s *bridge.Session, id uint32) error {
	if err := c.host.CloseWindow(id); err != nil {
		return err
	}
	c.mu.Lock()
	delete(c.open, id)
	c.mu.Unlock()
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

func (c *Controller) openIDs() []uint32 {
	return append([]uint32{}, slices.Sorted(maps.Keys(c.open))...)
}
