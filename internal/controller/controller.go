package controller

import (
	"context"
	"errors"
	"fmt"
	"log"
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
	window protocol.GuestWindow
	root   bool
}

func Start(data *store.Store, newManager func(winhost.Callbacks) winhost.Manager) (*Controller, error) {
	return start(data, data.Config().Port, newManager)
}

func start(data *store.Store, port int, newManager func(winhost.Callbacks) winhost.Manager) (*Controller, error) {
	state, err := data.LoadState()
	if err != nil {
		return nil, err
	}
	c := &Controller{
		store: data, open: make(map[uint32]openWindow), dismissed: make(map[uint32]int32),
		preferences: state.Preferences, changed: make(chan struct{}),
	}
	c.host = newManager(c.windowCallbacks())
	c.host.SetPreferences(state.Preferences)
	config := data.Config()
	gateway, err := bridge.Start(agentembed.InstallOptions{Port: port, Token: config.Token}, c.gatewayCallbacks())
	if err != nil {
		return nil, errors.Join(err, c.host.Close())
	}
	c.gateway = gateway
	return c, nil
}

// Close waits for gateway callbacks before shutting down the native window manager.
func (c *Controller) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		c.closeErr = errors.Join(c.gateway.Close(), c.host.Close())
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
			defer c.mu.Unlock()
			if c.session != s {
				return
			}
			for _, id := range c.host.OpenWindowIDs() {
				report(c.host.CloseWindow(id))
			}
			clear(c.open)
			clear(c.dismissed)
			c.session, c.agent, c.apps, c.windows, c.activePID = nil, nil, nil, nil, 0
			c.signalWindows()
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
				c.applySnapshot(s, msg)
			case *protocol.WindowClosed:
				c.windows = slices.DeleteFunc(c.windows, func(w protocol.GuestWindow) bool { return w.ID == msg.WindowID })
				delete(c.dismissed, msg.WindowID)
				if entry, ok := c.open[msg.WindowID]; ok {
					ctx := context.Background()
					report(c.removeWindow(ctx, s, msg.WindowID))
					report(c.closeFollowers(ctx, s, entry.window.PID))
				}
				c.signalWindows()
			case *protocol.Error:
				log.Printf("macOS agent %s: %s", msg.Code, msg.Message)
			}
		},
		OnFrame: func(s *bridge.Session, frame protocol.FramePacket) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if _, open := c.open[frame.WindowID]; open && !c.closed && c.session == s {
				report(c.host.PushFrame(frame))
			}
		},
	}
}

func (c *Controller) signalWindows() {
	close(c.changed)
	c.changed = make(chan struct{})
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
			if !byUser {
				return
			}
			c.withOpenWindow(id, pid, func(s *bridge.Session) error {
				if c.host.HasWindow(id) {
					return nil
				}
				ctx := context.Background()
				delete(c.open, id)
				c.dismissed[id] = pid
				return errors.Join(s.UnsubscribeWindow(ctx, id), s.CloseWindow(ctx, id, pid), c.closeFollowers(ctx, s, pid))
			})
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
	defer c.mu.Unlock()
	entry, open := c.open[id]
	if !c.closed && c.session != nil && open && entry.window.PID == pid {
		report(forward(c.session))
	}
}

func (c *Controller) applySnapshot(s *bridge.Session, snapshot *protocol.WindowsSnapshot) {
	c.windows, c.activePID = slices.Clone(snapshot.Windows), snapshot.ActivePID
	current := make(map[uint32]protocol.GuestWindow, len(c.windows))
	for _, w := range c.windows {
		current[w.ID] = w
	}
	for id, pid := range c.dismissed {
		if w, exists := current[id]; !exists || w.PID != pid {
			delete(c.dismissed, id)
		}
	}

	ctx := context.Background()
	for id, entry := range c.open {
		if w, exists := current[id]; !exists || w.PID != entry.window.PID {
			report(c.removeWindow(ctx, s, id))
		}
	}
	active := make(map[int32]bool)
	for id, entry := range c.open {
		if w, exists := current[id]; exists && w.PID == entry.window.PID && entry.root && !w.IsPopup {
			active[w.PID] = true
		}
	}
	for _, w := range c.windows {
		if entry, exists := c.open[w.ID]; exists {
			if entry.window.PID != w.PID {
				continue
			}
			if !entry.root && !active[w.PID] {
				report(c.removeWindow(ctx, s, w.ID))
				continue
			}
			if entry.window != w {
				if err := c.host.UpdateWindow(c.windowSpec(w)); err != nil {
					report(err)
					continue
				}
				entry.window = w
				c.open[w.ID] = entry
			}
			continue
		}
		if _, dismissed := c.dismissed[w.ID]; active[w.PID] && !dismissed {
			report(c.openWindow(ctx, s, w, false))
		}
	}
	c.signalWindows()
}

func (c *Controller) windowSpec(w protocol.GuestWindow) winhost.WindowSpec {
	return winhost.WindowSpec{
		WindowID: w.ID, PID: w.PID, Title: w.Title, AppName: w.AppName,
		Width: int(w.Width), Height: int(w.Height), X: int(w.X), Y: int(w.Y), HasPosition: true,
		IsPopup: w.IsPopup, Borderless: c.preferences.WindowStyle == "borderless",
		InputMode: c.preferences.InputMode, CtrlToCmd: c.preferences.CtrlToCmd,
	}
}

func (c *Controller) openWindow(ctx context.Context, s *bridge.Session, w protocol.GuestWindow, root bool) error {
	if entry, exists := c.open[w.ID]; exists {
		if entry.window.PID != w.PID {
			return fmt.Errorf("window %d is still open for process %d", w.ID, entry.window.PID)
		}
		entry.root = entry.root || root
		c.open[w.ID] = entry
		return nil
	}
	if err := c.host.OpenWindow(c.windowSpec(w)); err != nil {
		return err
	}
	if err := s.SubscribeWindow(ctx, w.ID, w.PID); err != nil {
		return errors.Join(err, c.host.CloseWindow(w.ID))
	}
	c.open[w.ID] = openWindow{window: w, root: root}
	delete(c.dismissed, w.ID)
	return nil
}

func (c *Controller) removeWindow(ctx context.Context, s *bridge.Session, id uint32) error {
	if err := c.host.CloseWindow(id); err != nil {
		return err
	}
	delete(c.open, id)
	return s.UnsubscribeWindow(ctx, id)
}

func (c *Controller) closeFollowers(ctx context.Context, s *bridge.Session, pid int32) error {
	for _, entry := range c.open {
		if entry.window.PID == pid && entry.root && !entry.window.IsPopup {
			return nil
		}
	}
	var err error
	for id, entry := range c.open {
		if entry.window.PID == pid && !entry.root {
			err = errors.Join(err, c.removeWindow(ctx, s, id))
		}
	}
	return err
}

func (c *Controller) openIDs() []uint32 {
	return append([]uint32{}, c.host.OpenWindowIDs()...)
}
