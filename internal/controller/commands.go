package controller

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/reiasu2/reims-coherence/internal/bridge"
	"github.com/reiasu2/reims-coherence/internal/protocol"
	"github.com/reiasu2/reims-coherence/internal/store"
)

type fields = map[string]any

func decodeArgs[T any](raw json.RawMessage) (T, error) {
	var args T
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return args, fmt.Errorf("invalid command arguments: %w", err)
		}
	}
	return args, nil
}

func (c *Controller) Invoke(ctx context.Context, command string, raw json.RawMessage) (any, error) {
	switch command {
	case "status":
		return c.status()
	case "apps-list", "windows-list":
		args, err := decodeArgs[struct{ Refresh bool }](raw)
		if err != nil {
			return nil, err
		}
		return c.list(ctx, command, args.Refresh)
	case "apps-pin", "apps-custom-save", "apps-custom-delete":
		return c.updateApps(command, raw)
	case "apps-launch":
		args, err := decodeArgs[launchArgs](raw)
		if err != nil {
			return nil, err
		}
		return c.launch(ctx, args)
	case "windows-open":
		args, err := decodeArgs[struct {
			WindowID uint32
			PID      int32
		}](raw)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.session == nil || c.closed {
			return nil, bridge.ErrDisconnected
		}
		for _, w := range c.windows {
			if w.ID == args.WindowID && w.PID == args.PID {
				if err := c.openWindow(ctx, c.session, w, true); err != nil {
					return nil, err
				}
				return fields{"opened": true, "openWindowIds": c.openIDs()}, nil
			}
		}
		return nil, fmt.Errorf("window %d not found for process %d", args.WindowID, args.PID)
	case "windows-close":
		args, err := decodeArgs[struct {
			WindowID     uint32
			CloseInGuest bool
		}](raw)
		if err != nil {
			return nil, err
		}
		return c.closeWindow(ctx, args.WindowID, args.CloseInGuest)
	case "settings-update":
		return c.updateSettings(raw)
	case "permissions-request":
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.session == nil || c.closed {
			return nil, bridge.ErrDisconnected
		}
		if err := c.session.RequestPermissions(ctx); err != nil {
			return nil, err
		}
		return fields{"requested": true}, nil
	default:
		return nil, fmt.Errorf("unknown Coherence command %q", command)
	}
}

func (c *Controller) status() (fields, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.store.LoadState()
	if err != nil {
		return nil, err
	}
	token := c.store.Config().Token
	port := c.gateway.Port()
	since := ""
	if c.session != nil {
		since = c.session.ConnectedSince().Format(time.RFC3339Nano)
	}
	return fields{
		"connected": c.session != nil, "agent": c.agent,
		"gateway": fields{
			"port": port, "hostForGuest": bridge.HostForGuest,
			"tokenMasked": token[:4] + "…" + token[len(token)-4:],
			"installCommand": fmt.Sprintf("curl -fsSL \"http://%s:%d/install?token=%s\" | sh",
				bridge.HostForGuest, port, url.QueryEscape(token)),
			"connectedSince": since,
		},
		"pinnedBundleIds": state.PinnedBundleIDs, "customApps": state.CustomApps,
		"openWindowIds": c.openIDs(), "preferences": state.Preferences,
	}, nil
}

func (c *Controller) list(ctx context.Context, command string, refresh bool) (fields, error) {
	c.mu.Lock()
	session := c.session
	c.mu.Unlock()
	if refresh && session != nil {
		if command == "apps-list" {
			if _, err := session.RequestApps(ctx); err != nil {
				return nil, err
			}
		} else if _, err := session.RequestWindows(ctx); err != nil {
			return nil, err
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if command == "windows-list" {
		return fields{
			"connected": c.session != nil, "activePid": c.activePID,
			"windows": append([]protocol.GuestWindow{}, c.windows...), "openWindowIds": c.openIDs(),
		}, nil
	}
	state, err := c.store.LoadState()
	if err != nil {
		return nil, err
	}
	return fields{
		"connected": c.session != nil, "apps": append([]protocol.GuestApp{}, c.apps...),
		"pinnedBundleIds": state.PinnedBundleIDs, "customApps": state.CustomApps,
	}, nil
}

func (c *Controller) updateApps(command string, raw json.RawMessage) (fields, error) {
	switch command {
	case "apps-pin":
		args, err := decodeArgs[struct {
			BundleID string
			Pinned   bool
		}](raw)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(args.BundleID) == "" {
			return nil, errors.New("bundleId is required")
		}
		state, err := c.store.UpdateState(func(s *store.State) error {
			if args.Pinned {
				if !slices.Contains(s.PinnedBundleIDs, args.BundleID) {
					s.PinnedBundleIDs = append(s.PinnedBundleIDs, args.BundleID)
				}
			} else {
				s.PinnedBundleIDs = slices.DeleteFunc(s.PinnedBundleIDs, func(id string) bool { return id == args.BundleID })
			}
			return nil
		})
		return fields{"pinnedBundleIds": state.PinnedBundleIDs}, err
	case "apps-custom-save":
		app, err := decodeArgs[protocol.CustomApp](raw)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(app.Name) == "" ||
			(strings.TrimSpace(app.BundleID) == "" && strings.TrimSpace(app.Path) == "") {
			return nil, errors.New("name and either bundleId or path are required")
		}
		state, err := c.store.UpdateState(func(s *store.State) error {
			if app.ID == "" {
				for {
					app.ID = rand.Text()
					if !slices.ContainsFunc(s.CustomApps, func(saved protocol.CustomApp) bool { return saved.ID == app.ID }) {
						break
					}
				}
			} else if i := slices.IndexFunc(s.CustomApps, func(saved protocol.CustomApp) bool { return saved.ID == app.ID }); i >= 0 {
				s.CustomApps[i] = app
				return nil
			}
			s.CustomApps = append(s.CustomApps, app)
			return nil
		})
		return fields{"customApps": state.CustomApps}, err
	default:
		args, err := decodeArgs[struct{ ID string }](raw)
		if err != nil {
			return nil, err
		}
		state, err := c.store.UpdateState(func(s *store.State) error {
			s.CustomApps = slices.DeleteFunc(s.CustomApps, func(saved protocol.CustomApp) bool { return saved.ID == args.ID })
			return nil
		})
		return fields{"customApps": state.CustomApps}, err
	}
}

func (c *Controller) closeWindow(ctx context.Context, id uint32, closeInGuest bool) (fields, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, bridge.ErrDisconnected
	}
	if entry, exists := c.open[id]; exists {
		err := c.removeWindow(ctx, c.session, id)
		if _, stillOpen := c.open[id]; stillOpen {
			return nil, err
		}
		c.dismissed[id] = entry.window.PID
		if closeInGuest {
			err = errors.Join(err, c.session.CloseWindow(ctx, id, entry.window.PID))
		}
		if err := errors.Join(err, c.closeFollowers(ctx, c.session, entry.window.PID)); err != nil {
			return nil, err
		}
	} else if closeInGuest {
		if c.session == nil {
			return nil, bridge.ErrDisconnected
		}
		i := slices.IndexFunc(c.windows, func(w protocol.GuestWindow) bool { return w.ID == id })
		if i < 0 {
			return nil, fmt.Errorf("window %d not found", id)
		}
		if err := c.session.CloseWindow(ctx, id, c.windows[i].PID); err != nil {
			return nil, err
		}
	}
	return fields{"closed": true, "openWindowIds": c.openIDs()}, nil
}

func (c *Controller) updateSettings(raw json.RawMessage) (fields, error) {
	args, err := decodeArgs[struct {
		WindowStyle *string
		InputMode   *string
		CtrlToCmd   *bool
	}](raw)
	if err != nil {
		return nil, err
	}
	if args.WindowStyle != nil && *args.WindowStyle != "native" && *args.WindowStyle != "borderless" {
		return nil, errors.New("windowStyle must be native or borderless")
	}
	if args.InputMode != nil && *args.InputMode != "host_ime" && *args.InputMode != "passthrough" {
		return nil, errors.New("inputMode must be host_ime or passthrough")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.store.UpdateState(func(s *store.State) error {
		if args.WindowStyle != nil {
			s.Preferences.WindowStyle = *args.WindowStyle
		}
		if args.InputMode != nil {
			s.Preferences.InputMode = *args.InputMode
		}
		if args.CtrlToCmd != nil {
			s.Preferences.CtrlToCmd = *args.CtrlToCmd
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	c.preferences = state.Preferences
	if !c.closed {
		c.host.SetPreferences(state.Preferences)
	}
	return fields{"preferences": state.Preferences}, nil
}

type launchArgs struct {
	BundleID   string
	Path       string
	Args       []string
	AutoPopOut bool
}

func (c *Controller) launch(ctx context.Context, args launchArgs) (fields, error) {
	if strings.TrimSpace(args.BundleID) == "" && strings.TrimSpace(args.Path) == "" {
		return nil, errors.New("bundleId or path is required")
	}
	c.mu.Lock()
	s := c.session
	bundleID := args.BundleID
	if bundleID == "" {
		for _, app := range c.apps {
			if app.Path == args.Path {
				bundleID = app.BundleID
				break
			}
		}
	}
	c.mu.Unlock()
	if s == nil {
		return nil, bridge.ErrDisconnected
	}
	var baseline *protocol.WindowsSnapshot
	if args.AutoPopOut {
		var err error
		baseline, err = s.RequestWindows(ctx)
		if err != nil {
			return nil, err
		}
	}
	if err := s.LaunchApp(ctx, args.BundleID, args.Path, args.Args); err != nil {
		return nil, err
	}
	result := fields{"launched": true}
	if !args.AutoPopOut {
		return result, nil
	}

	known := make(map[uint32]int32, len(baseline.Windows))
	for _, w := range baseline.Windows {
		known[w.ID] = w.PID
	}
	appName := strings.TrimSuffix(path.Base(strings.TrimRight(args.Path, "/")), ".app")
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	for {
		c.mu.Lock()
		if c.session != s || c.closed {
			c.mu.Unlock()
			return nil, bridge.ErrDisconnected
		}
		var candidate protocol.GuestWindow
		for _, w := range c.windows {
			matches := w.BundleID == bundleID
			if bundleID == "" {
				matches = strings.EqualFold(w.AppName, appName)
			}
			if pid, existed := known[w.ID]; (!existed || pid != w.PID) && !w.IsPopup && matches {
				if candidate.ID == 0 || w.IsMain {
					candidate = w
				}
				if w.IsMain {
					break
				}
			}
		}
		if candidate.ID != 0 {
			err := c.openWindow(ctx, s, candidate, true)
			c.mu.Unlock()
			if err != nil {
				return nil, err
			}
			result["poppedWindowId"] = candidate.ID
			return result, nil
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
		case <-timer.C:
			return result, nil
		case <-s.Done():
			return nil, bridge.ErrDisconnected
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
