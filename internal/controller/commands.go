package controller

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/reiasu2/reims-coherence/internal/agentembed"
	"github.com/reiasu2/reims-coherence/internal/bridge"
	"github.com/reiasu2/reims-coherence/internal/protocol"
	"github.com/reiasu2/reims-coherence/internal/store"
	"github.com/reiasu2/reims-coherence/internal/winhost"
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
		return c.status(ctx)
	case "vms-list":
		vms, err := c.hostVMs(ctx)
		if err != nil {
			return nil, err
		}
		return fields{"vms": vms}, nil
	case "install-type":
		args, err := decodeArgs[installTypeArgs](raw)
		if err != nil {
			return nil, err
		}
		return c.installType(ctx, args)
	case "apps-list", "windows-list":
		args, err := decodeArgs[struct{ Refresh bool }](raw)
		if err != nil {
			return nil, err
		}
		return c.list(ctx, command, args.Refresh)
	case "apps-pin", "apps-custom-save", "apps-custom-delete":
		return c.updateApps(command, raw)
	case "apps-shortcut":
		return c.createShortcut(raw)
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
		session := c.session
		c.mu.Unlock()
		if session == nil {
			return nil, bridge.ErrDisconnected
		}
		if err := c.openWindow(ctx, session, args.WindowID, args.PID); err != nil {
			return nil, err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		return fields{"opened": true, "openWindowIds": c.openIDs()}, nil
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
	case "menu-bar-list":
		args, err := decodeArgs[struct {
			PID int32 `json:"pid"`
		}](raw)
		if err != nil {
			return nil, err
		}
		return c.listMenuBar(ctx, args.PID)
	case "menu-bar-press":
		args, err := decodeArgs[struct {
			PID  int32 `json:"pid"`
			Path []int `json:"path"`
		}](raw)
		if err != nil {
			return nil, err
		}
		if args.PID <= 0 || len(args.Path) == 0 {
			return nil, errors.New("positive pid and non-empty path are required")
		}
		c.mu.Lock()
		session := c.session
		c.mu.Unlock()
		if session == nil {
			return nil, bridge.ErrDisconnected
		}
		if _, err := session.PressMenuItem(ctx, args.PID, args.Path); err != nil {
			return nil, err
		}
		return fields{"pressed": true}, nil
	case "permissions-request":
		c.mu.Lock()
		session, closed := c.session, c.closed
		c.mu.Unlock()
		if session == nil || closed {
			return nil, bridge.ErrDisconnected
		}
		if err := session.RequestPermissions(ctx); err != nil {
			return nil, err
		}
		return fields{"requested": true}, nil
	default:
		return nil, fmt.Errorf("unknown Coherence command %q", command)
	}
}

func (c *Controller) listMenuBar(ctx context.Context, pid int32) (fields, error) {
	c.mu.Lock()
	session := c.session
	if pid <= 0 {
		pid = c.activePID
	}
	if pid <= 0 {
		var first, popped int32
		for _, w := range c.windows {
			if w.IsPopup || w.PID <= 0 {
				continue
			}
			if first == 0 {
				first = w.PID
			}
			if _, open := c.open[w.ID]; open {
				if w.IsMain {
					popped = w.PID
					break
				}
				if popped == 0 {
					popped = w.PID
				}
			}
		}
		pid = popped
		if pid == 0 {
			pid = first
		}
	}
	var appName string
	for _, w := range c.windows {
		if w.PID == pid && !w.IsPopup {
			appName = w.AppName
			break
		}
	}
	c.mu.Unlock()
	result := fields{"connected": session != nil, "pid": pid, "appName": appName, "menus": []protocol.MenuItem{}}
	if session == nil || pid <= 0 {
		return result, nil
	}
	snapshot, err := session.RequestMenuBar(ctx, pid)
	if err != nil {
		return nil, err
	}
	result["menus"] = append([]protocol.MenuItem{}, snapshot.Menus...)
	return result, nil
}

func (c *Controller) createShortcut(raw json.RawMessage) (fields, error) {
	args, err := decodeArgs[struct {
		Name string `json:"name"`
		protocol.ShortcutLaunch
	}](raw)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(args.Name) == "" ||
		(strings.TrimSpace(args.BundleID) == "" && strings.TrimSpace(args.Path) == "") {
		return nil, errors.New("name and either bundleId or path are required")
	}
	c.mu.Lock()
	if !c.state.Preferences.DesktopShortcutsEnabled {
		c.mu.Unlock()
		return nil, errors.New("desktop shortcuts are disabled")
	}
	var icon string
	for _, app := range c.apps {
		if app.IconPNGBase64 == "" {
			continue
		}
		if args.Path != "" && app.Path == args.Path {
			icon = app.IconPNGBase64
			break
		}
		if icon == "" && args.BundleID != "" && strings.EqualFold(app.BundleID, args.BundleID) {
			icon = app.IconPNGBase64
		}
	}
	c.mu.Unlock()
	exePath, err := os.Executable()
	if err != nil {
		return nil, err
	}
	path, err := winhost.CreateDesktopShortcut("", exePath, c.store.Dir(), args.Name, icon, args.ShortcutLaunch)
	if err != nil {
		return nil, err
	}
	return fields{"created": true, "path": path}, nil
}

func (c *Controller) status(ctx context.Context) (fields, error) {
	vms := []HostVM{}
	if c.hostRPC != nil {
		listCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		defer cancel()
		if listed, err := c.hostVMs(listCtx); err != nil {
			report(err)
		} else {
			vms = listed
		}
	}
	token := c.store.Config().Token
	port := c.gateway.Port()
	since := ""
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session != nil {
		since = c.session.ConnectedSince().Format(time.RFC3339Nano)
	}
	result := fields{
		"connected": c.session != nil, "agent": c.agent,
		"expectedAgentVersion": agentembed.AgentVersion,
		"gateway": fields{
			"port": port, "hostForGuest": bridge.HostForGuest,
			"tokenMasked":    token[:4] + "…" + token[len(token)-4:],
			"installCommand": installCommand(port, token),
			"connectedSince": since,
		},
		"pinnedBundleIds": slices.Clone(c.state.PinnedBundleIDs), "customApps": slices.Clone(c.state.CustomApps),
		"openWindowIds": c.openIDs(), "preferences": c.state.Preferences,
		"vms": vms,
	}
	if notice := c.lastDropNotice; notice != nil && time.Now().UnixMilli()-notice.TS < 20_000 {
		result["lastDropNotice"] = *notice
	}
	return result, nil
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
	if command == "windows-list" {
		result := fields{
			"connected": c.session != nil, "activePid": c.activePID,
			"windows": append([]protocol.GuestWindow{}, c.windows...), "openWindowIds": c.openIDs(),
		}
		c.mu.Unlock()
		return result, nil
	}
	connected, apps := c.session != nil, append([]protocol.GuestApp{}, c.apps...)
	pinned, custom := slices.Clone(c.state.PinnedBundleIDs), slices.Clone(c.state.CustomApps)
	c.mu.Unlock()
	result := fields{
		"connected": connected, "apps": apps,
		"pinnedBundleIds": pinned, "customApps": custom,
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if len(payload) > 5<<20 {
		for i := range apps {
			if !slices.Contains(pinned, apps[i].BundleID) {
				apps[i].IconPNGBase64 = ""
			}
		}
		payload, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		if len(payload) > 6<<20 {
			return nil, errors.New("app list exceeds the 6 MiB response budget after removing unpinned icons")
		}
	}
	return result, nil
}

func (c *Controller) updateState(update func(*store.State) error) (store.State, error) {
	// Publish successful writes in their persistence order without holding c.mu during disk I/O.
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	state, err := c.store.UpdateState(update)
	if err == nil {
		c.mu.Lock()
		c.state = store.State{
			PinnedBundleIDs: slices.Clone(state.PinnedBundleIDs),
			CustomApps:      slices.Clone(state.CustomApps),
			Preferences:     state.Preferences,
			WindowLayouts:   slices.Clone(state.WindowLayouts),
		}
		c.mu.Unlock()
	}
	return state, err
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
		state, err := c.updateState(func(s *store.State) error {
			if args.Pinned {
				if !slices.Contains(s.PinnedBundleIDs, args.BundleID) {
					s.PinnedBundleIDs = append(s.PinnedBundleIDs, args.BundleID)
				}
			} else {
				s.PinnedBundleIDs = slices.DeleteFunc(s.PinnedBundleIDs, func(id string) bool { return id == args.BundleID })
			}
			return nil
		})
		if err == nil {
			c.syncTrayState()
		}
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
		state, err := c.updateState(func(s *store.State) error {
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
		state, err := c.updateState(func(s *store.State) error {
			s.CustomApps = slices.DeleteFunc(s.CustomApps, func(saved protocol.CustomApp) bool { return saved.ID == args.ID })
			return nil
		})
		return fields{"customApps": state.CustomApps}, err
	}
}

func (c *Controller) closeWindow(ctx context.Context, id uint32, closeInGuest bool) (fields, error) {
	c.windowOps.Lock()
	defer c.windowOps.Unlock()
	c.mu.Lock()
	s, closed := c.session, c.closed
	entry, open := c.open[id]
	w, exists := c.guestWindow(id, 0)
	c.mu.Unlock()
	if closed || closeInGuest && s == nil {
		return nil, bridge.ErrDisconnected
	}
	pid := w.PID
	if open {
		pid = entry.spec.PID
	}
	if closeInGuest && exists {
		if w.PID != pid {
			return nil, fmt.Errorf("window %d now belongs to process %d", id, w.PID)
		}
		if err := c.closeWindowInGuest(ctx, s, id, pid); err != nil {
			return nil, err
		}
	}
	if open {
		if err := c.withdrawWindow(ctx, s, id, pid, true); err != nil {
			return nil, err
		}
	} else if closeInGuest && exists && !w.IsPopup {
		c.mu.Lock()
		layout, found := c.savedWindowLayout(layoutKey(w))
		remember := c.state.Preferences.RememberWindowLayout
		c.mu.Unlock()
		if remember && found && layout.Open {
			layout.Open = false
			report(c.saveWindowLayouts(layout))
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return fields{"closed": true, "openWindowIds": c.openIDs()}, nil
}

func (c *Controller) closeWindowInGuest(ctx context.Context, s *bridge.Session, id uint32, pid int32) (err error) {
	start := time.Now()
	defer func() { err = commandError("close_window", id, pid, start, err) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	reply := make(chan error, 1)
	go func() {
		_, err := s.CloseWindow(ctx, id, pid)
		reply <- err
	}()

	for {
		c.mu.Lock()
		current, changed := !c.closed && c.session == s, c.changed
		_, exists := c.guestWindow(id, pid)
		c.mu.Unlock()
		switch {
		case !current:
			return bridge.ErrDisconnected
		case !exists:
			return nil
		}
		select {
		case err := <-reply:
			if err != nil {
				return err
			}
			reply = nil
		case <-changed:
		case <-ctx.Done():
			return fmt.Errorf("window_still_open: window %d: %w", id, ctx.Err())
		}
	}
}

func (c *Controller) updateSettings(raw json.RawMessage) (fields, error) {
	args, err := decodeArgs[struct {
		WindowStyle             *string
		AllowUpscaling          *bool `json:"allowUpscaling"`
		InputMode               *string
		CtrlToCmd               *bool
		WinToCmd                *bool `json:"winToCmd"`
		AutoHideVMWindow        *bool `json:"autoHideVMWindow"`
		DesktopShortcutsEnabled *bool `json:"desktopShortcutsEnabled"`
		FileDropEnabled         *bool `json:"fileDropEnabled"`
		TrayIconEnabled         *bool `json:"trayIconEnabled"`
		AutoPopOutNewWindows    *bool `json:"autoPopOutNewWindows"`
		RememberWindowLayout    *bool `json:"rememberWindowLayout"`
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
	prefs, err := c.changePreferences(func(prefs *protocol.Preferences) error {
		if args.WindowStyle != nil {
			prefs.WindowStyle = *args.WindowStyle
		}
		if args.AllowUpscaling != nil {
			prefs.AllowUpscaling = *args.AllowUpscaling
		}
		if args.InputMode != nil {
			prefs.InputMode = *args.InputMode
		}
		if args.CtrlToCmd != nil {
			prefs.CtrlToCmd = *args.CtrlToCmd
		}
		if args.WinToCmd != nil {
			prefs.WinToCmd = *args.WinToCmd
		}
		if args.AutoHideVMWindow != nil {
			prefs.AutoHideVMWindow = *args.AutoHideVMWindow
		}
		if args.DesktopShortcutsEnabled != nil {
			prefs.DesktopShortcutsEnabled = *args.DesktopShortcutsEnabled
		}
		if args.FileDropEnabled != nil {
			prefs.FileDropEnabled = *args.FileDropEnabled
		}
		if args.TrayIconEnabled != nil {
			prefs.TrayIconEnabled = *args.TrayIconEnabled
		}
		if args.AutoPopOutNewWindows != nil {
			prefs.AutoPopOutNewWindows = *args.AutoPopOutNewWindows
		}
		if args.RememberWindowLayout != nil {
			prefs.RememberWindowLayout = *args.RememberWindowLayout
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return fields{"preferences": prefs}, nil
}

func (c *Controller) toggleTrayPreference(key string) error {
	_, err := c.changePreferences(func(prefs *protocol.Preferences) error {
		switch key {
		case "autoHideVMWindow":
			prefs.AutoHideVMWindow = !prefs.AutoHideVMWindow
		case "winToCmd":
			prefs.WinToCmd = !prefs.WinToCmd
		case "autoPopOutNewWindows":
			prefs.AutoPopOutNewWindows = !prefs.AutoPopOutNewWindows
		case "rememberWindowLayout":
			prefs.RememberWindowLayout = !prefs.RememberWindowLayout
		case "fileDropEnabled":
			prefs.FileDropEnabled = !prefs.FileDropEnabled
		default:
			return fmt.Errorf("unknown tray preference %q", key)
		}
		return nil
	})
	return err
}

func (c *Controller) changePreferences(change func(*protocol.Preferences) error) (protocol.Preferences, error) {
	c.windowOps.Lock()
	defer c.windowOps.Unlock()
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return protocol.Preferences{}, bridge.ErrDisconnected
	}
	var seed bool
	state, err := c.updateState(func(s *store.State) error {
		previous := s.Preferences
		if err := change(&s.Preferences); err != nil {
			return err
		}
		seed = !previous.AutoPopOutNewWindows && s.Preferences.AutoPopOutNewWindows
		if !previous.RememberWindowLayout && s.Preferences.RememberWindowLayout {
			c.mu.Lock()
			var ordinary []openWindow
			for _, id := range c.openIDs() {
				if entry := c.open[id]; entry.root && !entry.spec.IsPopup {
					ordinary = append(ordinary, entry)
				}
			}
			c.mu.Unlock()
			for _, entry := range ordinary {
				s.WindowLayouts = append(s.WindowLayouts, c.snapshotWindowLayout(entry, true))
			}
		}
		return nil
	})
	if err != nil {
		return protocol.Preferences{}, err
	}
	c.mu.Lock()
	if seed {
		clear(c.seenWindows)
		for _, w := range c.windows {
			if !w.IsPopup {
				c.seenWindows[w.ID] = w.PID
			}
		}
	}
	closed = c.closed
	c.mu.Unlock()
	c.syncVMWindow()
	if !closed {
		c.host.SetPreferences(state.Preferences)
		c.syncTrayState()
	}
	return state.Preferences, nil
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
	s, closed := c.session, c.closed
	c.mu.Unlock()
	if s == nil || closed {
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
	ack, err := s.LaunchApp(ctx, args.BundleID, args.Path, args.Args)
	if err != nil {
		return nil, err
	}
	result := fields{"launched": true}
	if !args.AutoPopOut {
		return result, nil
	}
	if ack.PID <= 0 {
		result["popOutError"] = "macOS agent did not return the launched process ID"
		return result, nil
	}

	known := make(map[uint32]bool, len(baseline.Windows))
	for _, w := range baseline.Windows {
		if w.PID == ack.PID && !w.IsPopup {
			known[w.ID] = true
		}
	}
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	waiting := true
	for {
		c.mu.Lock()
		if c.session != s || c.closed {
			c.mu.Unlock()
			result["popOutError"] = bridge.ErrDisconnected.Error()
			return result, nil
		}
		var newWindow, existingWindow protocol.GuestWindow
		for _, w := range c.windows {
			if w.PID != ack.PID || w.IsPopup {
				continue
			}
			if known[w.ID] {
				if existingWindow.ID == 0 || w.IsMain {
					existingWindow = w
				}
			} else if newWindow.ID == 0 || w.IsMain {
				newWindow = w
			}
		}
		changed := c.changed
		c.mu.Unlock()

		candidate := newWindow
		if candidate.ID == 0 && !waiting {
			candidate = existingWindow
		}
		if candidate.ID != 0 {
			if err := c.openWindow(ctx, s, candidate.ID, candidate.PID); err != nil {
				result["popOutError"] = err.Error()
				return result, nil
			}
			result["poppedWindowId"] = candidate.ID
			return result, nil
		}
		if !waiting {
			result["popOutError"] = fmt.Sprintf("no window found for process %d", ack.PID)
			return result, nil
		}
		select {
		case <-changed:
		case <-timer.C:
			waiting = false
		case <-s.Done():
			result["popOutError"] = bridge.ErrDisconnected.Error()
			return result, nil
		case <-ctx.Done():
			result["popOutError"] = ctx.Err().Error()
			return result, nil
		}
	}
}
