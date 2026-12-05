package controller

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reiasu2/reims-coherence/internal/agentembed"
	"github.com/reiasu2/reims-coherence/internal/protocol"
	"github.com/reiasu2/reims-coherence/internal/store"
	"github.com/reiasu2/reims-coherence/internal/winhost"
)

func TestTraySettingsAndCallbacks(t *testing.T) {
	f := newFixture(t)
	hider := &recordingVMHider{}
	f.mu.Lock()
	f.vmHider = hider
	f.mu.Unlock()
	tray := func() winhost.TrayState {
		f.host.mu.Lock()
		defer f.host.mu.Unlock()
		return f.host.tray
	}
	equal(t, tray(), winhost.TrayState{Preferences: f.state.Preferences})
	equal(t, f.invoke("status", "{}")["preferences"].(protocol.Preferences).TrayIconEnabled, false)
	f.invoke("settings-update", `{"trayIconEnabled":true,"autoHideVMWindow":true}`)
	equal(t, tray().Enabled, true)
	f.connect()
	first := protocol.GuestWindow{ID: 1, PID: 10, AppName: "Editor", Title: "Draft"}
	popup := protocol.GuestWindow{ID: 2, PID: 10, IsPopup: true, OwnerWindowID: first.ID}
	f.snapshot(1, first, popup)
	app := protocol.GuestApp{BundleID: "com.example.editor", Name: "Editor", Path: "/Applications/Editor.app"}
	f.send(protocol.AppsSnapshot{Apps: []protocol.GuestApp{app}})
	f.waitForHost(func() bool { return len(tray().Apps) == 1 })
	equal(t, tray().Windows, []winhost.TrayWindow{{ID: first.ID, PID: first.PID, AppName: first.AppName, Title: first.Title}})
	f.invoke("apps-pin", `{"bundleId":"com.example.editor","pinned":true}`)
	equal(t, tray().Apps, []winhost.TrayApp{{BundleID: app.BundleID, Name: app.Name, Path: app.Path, Pinned: true}})
	f.snapshot(2, first)

	cb := f.host.callbacks
	cb.OnTrayOpenWindow(first.ID, first.PID)
	equal(t, f.acceptSubscribe().WindowID, first.ID)
	f.waitForHost(func() bool { return tray().Windows[0].Open })
	equal(t, tray().VMWindowHidden, true)
	cb.OnTrayOpenWindow(first.ID, first.PID)
	f.host.mu.Lock()
	foreground := f.host.foreground
	f.host.mu.Unlock()
	equal(t, foreground, first.ID)
	cb.OnTrayToggleVMWindow()
	equal(t, tray().VMWindowHidden, false)
	cb.OnRetract(first.ID, first.PID)
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, first.ID)
	equal(t, tray().Windows[0].Open, false)

	cb.OnTrayLaunchApp(app.BundleID, app.Path)
	baseline := expect[*protocol.ListWindows](f)
	f.send(protocol.WindowsSnapshot{RequestID: baseline.RequestID, Windows: []protocol.GuestWindow{first}})
	launch := expect[*protocol.LaunchApp](f)
	equal(t, launch.BundleID, app.BundleID)
	equal(t, launch.Path, app.Path)
	second := protocol.GuestWindow{ID: 3, PID: 10, AppName: app.Name, Title: "New draft"}
	f.send(protocol.CommandAckMessage{RequestID: launch.RequestID, OK: true, PID: second.PID})
	f.snapshot(3, first, second)
	equal(t, f.acceptSubscribe().WindowID, second.ID)
	f.waitForHost(func() bool {
		windows := tray().Windows
		return len(windows) == 2 && windows[1].Open
	})
	equal(t, tray().VMWindowHidden, false)
	cb.OnTrayToggleVMWindow()
	equal(t, tray().VMWindowHidden, true)
	f.openWindowForTest(first.ID, first.PID)
	cb.OnRetractAll()
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, first.ID)
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, second.ID)
	equal(t, f.host.OpenWindowIDs(), []uint32{})
	equal(t, tray().VMWindowHidden, false)
	equal(t, tray().Windows[0].Open || tray().Windows[1].Open, false)
	f.vmHideMu.Lock()
	lastVMCall := hider.calls[len(hider.calls)-1]
	f.vmHideMu.Unlock()
	equal(t, lastVMCall, false)

	if err := f.agent.Close(); err != nil {
		t.Fatal(err)
	}
	f.waitForHost(func() bool { return !tray().Connected })
	equal(t, tray(), winhost.TrayState{Enabled: true, Preferences: f.state.Preferences})
	prefs := f.invoke("settings-update", `{"trayIconEnabled":false}`)["preferences"].(protocol.Preferences)
	equal(t, prefs.TrayIconEnabled, false)
	equal(t, tray(), winhost.TrayState{Preferences: prefs})
}

func TestAutoPopOutNewWindows(t *testing.T) {
	f := newFixture(t)
	f.connect()
	old := protocol.GuestWindow{ID: 1, PID: 10, Width: 600, Height: 400}
	newWindow := protocol.GuestWindow{ID: 2, PID: 20, Width: 600, Height: 400}
	popup := protocol.GuestWindow{ID: 3, PID: 30, IsPopup: true, Width: 160, Height: 130}
	f.snapshot(1, old)
	prefs := f.invoke("settings-update", `{"autoPopOutNewWindows":true}`)["preferences"].(protocol.Preferences)
	equal(t, prefs.AutoPopOutNewWindows, true)
	f.snapshot(2, old, popup, newWindow)
	equal(t, f.acceptSubscribe().WindowID, newWindow.ID)
	f.waitFor(func(c *Controller) bool { return len(c.open) == 1 })
	f.host.callbacks.OnRetract(newWindow.ID, newWindow.PID)
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, newWindow.ID)

	another := protocol.GuestWindow{ID: 4, PID: 40, Width: 500, Height: 400}
	f.snapshot(3, old, newWindow, popup, another)
	equal(t, f.acceptSubscribe().WindowID, another.ID)
	f.waitFor(func(c *Controller) bool { return c.open[another.ID].spec.PID == another.PID })

	func() {
		f.windowOps.Lock()
		defer f.windowOps.Unlock()
		f.snapshot(4, old)
		f.snapshot(5, old, newWindow)
	}()
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, another.ID)
	equal(t, f.acceptSubscribe().WindowID, newWindow.ID)
	f.waitFor(func(c *Controller) bool { return c.open[newWindow.ID].spec.PID == newWindow.PID })

	if err := f.agent.Close(); err != nil {
		t.Fatal(err)
	}
	f.waitFor(func(c *Controller) bool { return c.session == nil })
	f.waitForHostIDs()
	f.connect()
	// Force snapshot coalescing while the reconciliation worker is busy.
	func() {
		f.windowOps.Lock()
		defer f.windowOps.Unlock()
		f.snapshot(6)
		f.snapshot(7, old)
		f.snapshot(8, old, newWindow)
	}()
	equal(t, f.acceptSubscribe().WindowID, newWindow.ID)
	f.waitFor(func(c *Controller) bool { return c.open[newWindow.ID].spec.PID == newWindow.PID })
}

func TestRememberWindowLayout(t *testing.T) {
	f := newFixture(t)
	f.connect()
	editor := protocol.GuestWindow{ID: 10, PID: 12, BundleID: " Com.Example.Editor ", Width: 600, Height: 400, X: 9, Y: 10}
	finder := protocol.GuestWindow{ID: 20, PID: 23, AppName: " Finder ", Width: 500, Height: 400, X: 20, Y: 30}
	other := protocol.GuestWindow{ID: 30, PID: 33, BundleID: "com.example.other", Width: 400, Height: 300}
	f.snapshot(1, editor, finder, other)
	f.openWindowForTest(editor.ID, editor.PID)

	layouts := func() []protocol.WindowLayout {
		t.Helper()
		state, err := f.store.LoadState()
		if err != nil {
			t.Fatal(err)
		}
		return state.WindowLayouts
	}
	equal(t, layouts(), []protocol.WindowLayout{})
	prefs := f.invoke("settings-update", `{"rememberWindowLayout":true}`)["preferences"].(protocol.Preferences)
	equal(t, prefs.RememberWindowLayout, true)
	wantEditor := protocol.WindowLayout{Key: "com.example.editor", X: 9, Y: 10, Width: 600, Height: 400, Open: true}
	equal(t, layouts(), []protocol.WindowLayout{wantEditor})

	move := func(w protocol.GuestWindow, x, y, width, height int) {
		f.host.mu.Lock()
		spec := f.host.windows[w.ID]
		spec.X, spec.Y, spec.Width, spec.Height = x, y, width, height
		f.host.windows[w.ID] = spec
		f.host.mu.Unlock()
	}
	wantEditor.X, wantEditor.Y, wantEditor.Width, wantEditor.Height = -640, 180, 700, 520
	move(editor, wantEditor.X, wantEditor.Y, wantEditor.Width, wantEditor.Height)
	f.host.callbacks.OnBoundsChanged(editor.ID, editor.PID, wantEditor.X, wantEditor.Y, wantEditor.Width, wantEditor.Height)
	equal(t, layouts(), []protocol.WindowLayout{wantEditor})

	f.openWindowForTest(finder.ID, finder.PID)
	move(finder, 125, 95, 490, 315)
	f.host.callbacks.OnRetract(finder.ID, finder.PID)
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, finder.ID)
	wantFinder := protocol.WindowLayout{Key: "app:finder", X: 125, Y: 95, Width: 490, Height: 315}
	equal(t, layouts(), []protocol.WindowLayout{wantEditor, wantFinder})
	f.openWindowForTest(other.ID, other.PID)
	move(other, 44, 55, 400, 300)
	closeOther := f.begin("windows-close", `{"windowId":30,"closeInGuest":true}`)
	closeReq := expect[*protocol.CloseWindow](f)
	f.send(protocol.CommandAckMessage{RequestID: closeReq.RequestID, OK: true, WindowID: other.ID})
	f.send(protocol.WindowClosed{WindowID: other.ID})
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, other.ID)
	f.finish(closeOther)
	wantOther := protocol.WindowLayout{Key: other.BundleID, X: 44, Y: 55, Width: 400, Height: 300}
	equal(t, layouts(), []protocol.WindowLayout{wantEditor, wantFinder, wantOther})

	if err := f.agent.Close(); err != nil {
		t.Fatal(err)
	}
	f.waitFor(func(c *Controller) bool { return c.session == nil })
	f.waitForHostIDs()
	equal(t, layouts(), []protocol.WindowLayout{wantEditor, wantFinder, wantOther})
	f.connect()
	editor.ID, editor.PID, editor.IsMain = 100, 102, true
	secondary := editor
	secondary.ID, secondary.IsMain = 101, false
	finder.ID, other.ID = 200, 300
	editor.Width, editor.Height = float64(wantEditor.Width), float64(wantEditor.Height)
	f.snapshot(2)
	f.snapshot(3, finder, secondary, other, editor)
	equal(t, f.acceptSubscribe().WindowID, editor.ID)
	f.waitFor(func(c *Controller) bool { return len(c.open) == 1 })
	spec := f.host.spec(editor.ID)
	equal(t, []int{spec.X, spec.Y, spec.Width, spec.Height}, []int{wantEditor.X, wantEditor.Y, wantEditor.Width, wantEditor.Height})
	equal(t, f.host.OpenWindowIDs(), []uint32{editor.ID})
	f.host.callbacks.OnRetractAll()
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, editor.ID)
	wantEditor.Open = false
	equal(t, layouts(), []protocol.WindowLayout{wantFinder, wantOther, wantEditor})

	if err := f.agent.Close(); err != nil {
		t.Fatal(err)
	}
	f.waitFor(func(c *Controller) bool { return c.session == nil })
	f.connect()
	f.snapshot(4, editor, finder, other)
	f.waitForHost(func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.seededWindows
	})
	f.windowOps.Lock()
	defer f.windowOps.Unlock()
	equal(t, f.host.OpenWindowIDs(), []uint32{})
}

func TestTrayTogglePreference(t *testing.T) {
	f := newFixture(t)
	want := f.invoke("settings-update", `{"trayIconEnabled":true}`)["preferences"].(protocol.Preferences)
	for _, setting := range []struct {
		key   string
		value *bool
	}{
		{"autoHideVMWindow", &want.AutoHideVMWindow},
		{"winToCmd", &want.WinToCmd},
		{"autoPopOutNewWindows", &want.AutoPopOutNewWindows},
		{"rememberWindowLayout", &want.RememberWindowLayout},
		{"fileDropEnabled", &want.FileDropEnabled},
	} {
		for _, enabled := range []bool{true, false} {
			*setting.value = enabled
			f.host.callbacks.OnTrayTogglePreference(setting.key)
			f.waitForHost(func() bool {
				f.host.mu.Lock()
				defer f.host.mu.Unlock()
				return f.host.tray.Preferences == want && f.host.preferences == want
			})
			state, err := f.store.LoadState()
			if err != nil {
				t.Fatal(err)
			}
			equal(t, state.Preferences, want)
		}
	}
}

func TestNativeCloseWithoutAXControlRetracts(t *testing.T) {
	for _, code := range []string{"window_control_failed", "window_control_unavailable", "close_failed"} {
		t.Run(code, func(t *testing.T) {
			f := newFixture(t)
			f.connect()
			window := protocol.GuestWindow{ID: 1, PID: 12}
			f.snapshot(1, window)
			f.openWindowForTest(window.ID, window.PID)
			if err := f.host.CloseWindow(window.ID); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				f.host.callbacks.OnClose(window.ID, window.PID, true)
				close(done)
			}()
			req := expect[*protocol.CloseWindow](f)
			f.send(protocol.Error{RequestID: req.RequestID, Code: code})
			equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, window.ID)
			select {
			case <-done:
			case <-f.ctx.Done():
				t.Fatal(f.ctx.Err())
			}
			equal(t, f.host.OpenWindowIDs(), []uint32{})
			equal(t, f.invoke("windows-list", "{}")["windows"], []protocol.GuestWindow{window})
		})
	}
}

func TestFileDropPreferenceAndTransfer(t *testing.T) {
	f := newFixture(t)
	equal(t, f.invoke("status", "{}")["expectedAgentVersion"], agentembed.AgentVersion)
	f.connect()
	window := protocol.GuestWindow{ID: 42, PID: 123, IsMain: true}
	second := protocol.GuestWindow{ID: 43, PID: 123}
	f.snapshot(123, window, second)
	f.openWindowForTest(window.ID, window.PID)
	equal(t, f.host.spec(window.ID).FileDropEnabled, false)

	prefs := f.invoke("settings-update", `{"fileDropEnabled":true}`)["preferences"].(protocol.Preferences)
	state, err := f.store.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	equal(t, prefs.FileDropEnabled, true)
	equal(t, state.Preferences, prefs)
	equal(t, f.host.spec(window.ID).FileDropEnabled, true)
	f.openWindowForTest(second.ID, second.PID)
	equal(t, f.host.spec(second.ID).FileDropEnabled, true)

	dir := t.TempDir()
	valid := filepath.Join(dir, "a.png")
	if err := os.WriteFile(valid, []byte{1, 2}, 0o600); err != nil {
		t.Fatal(err)
	}
	oversized := filepath.Join(dir, "oversized.png")
	file, err := os.Create(oversized)
	if err != nil {
		t.Fatal(err)
	}
	truncateErr := file.Truncate((32 << 20) + 1)
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if truncateErr != nil {
		t.Fatal(truncateErr)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		f.host.callbacks.OnFileDrop(window.ID, window.PID, []string{dir, oversized, valid})
	}()
	req := expect[*protocol.DropFiles](f)
	if req.RequestID == "" {
		t.Fatal("drop_files has no requestId")
	}
	equal(t, req.WindowID, window.ID)
	equal(t, req.PID, window.PID)
	if req.DropID == "" {
		t.Fatal("drop_files has no dropId")
	}
	equal(t, req.Files, []protocol.DroppedFile{{Name: "a.png", Size: 2}})
	select {
	case <-done:
	case <-f.ctx.Done():
		t.Fatal("file-drop callback blocked while waiting for ACK")
	}

	mouse := protocol.MouseEvent{WindowID: window.ID, PID: window.PID, Kind: "move", X: 1, Y: 2}
	f.host.callbacks.OnMouse(mouse)
	equal(t, expect[*protocol.InputMouse](f).MouseEvent, mouse)

	address := fmt.Sprintf("http://127.0.0.1:%d/agent/drop/%s/0?token=%s", f.gateway.Port(), req.DropID, f.store.Config().Token)
	download, err := http.NewRequestWithContext(f.ctx, http.MethodGet, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(download)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	if err := errors.Join(err, res.Body.Close()); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK || !bytes.Equal(body, []byte{1, 2}) {
		t.Fatalf("drop download: status=%s body=%x", res.Status, body)
	}
	f.send(protocol.CommandAckMessage{RequestID: req.RequestID, OK: true})
	f.dropWG.Wait()
	notice := f.invoke("status", "{}")["lastDropNotice"].(protocol.DropNotice)
	equal(t, notice.Code, "drop_skipped")
	equal(t, notice.SkippedCount, 2)
	equal(t, notice.Message, "skipped 1 folder(s) or non-regular file(s), 1 file(s) over 32 MiB")
	res, err = http.DefaultClient.Do(download)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	equal(t, res.StatusCode, http.StatusNotFound)

	f.host.callbacks.OnFileDrop(window.ID, window.PID, []string{dir, oversized})
	f.dropWG.Wait()
	equal(t, f.invoke("status", "{}")["lastDropNotice"].(protocol.DropNotice).SkippedCount, 2)

	f.host.callbacks.OnFileDrop(window.ID, window.PID, slices.Repeat([]string{valid}, 12))
	req = expect[*protocol.DropFiles](f)
	equal(t, len(req.Files), 10)
	f.send(protocol.CommandAckMessage{RequestID: req.RequestID, OK: true})
	f.dropWG.Wait()
	notice = f.invoke("status", "{}")["lastDropNotice"].(protocol.DropNotice)
	equal(t, notice.Code, "drop_skipped")
	equal(t, notice.SkippedCount, 2)
	equal(t, notice.Message, "skipped 2 file(s) beyond the 10-file limit")

	f.host.callbacks.OnFileDrop(window.ID, window.PID, []string{dir, valid})
	req = expect[*protocol.DropFiles](f)
	f.send(protocol.CommandAckMessage{RequestID: req.RequestID, Code: "drop_failed", Message: "transfer rejected"})
	f.dropWG.Wait()
	notice = f.invoke("status", "{}")["lastDropNotice"].(protocol.DropNotice)
	equal(t, notice.Code, "drop_failed")
	equal(t, notice.Message, "macOS agent drop_failed: transfer rejected")
	equal(t, notice.SkippedCount, 0)
	if age := time.Now().UnixMilli() - notice.TS; age < 0 || age >= 20_000 {
		t.Fatalf("drop notice age = %d ms", age)
	}
	f.mu.Lock()
	f.lastDropNotice.TS = time.Now().UnixMilli() - 20_000
	f.mu.Unlock()
	equal(t, f.invoke("status", "{}")["lastDropNotice"], nil)

	f.host.callbacks.OnFileDrop(window.ID, window.PID, []string{valid})
	req = expect[*protocol.DropFiles](f)
	f.send(protocol.CommandAckMessage{RequestID: req.RequestID, OK: true})
	f.dropWG.Wait()
	f.mu.Lock()
	remaining := f.lastDropNotice
	f.mu.Unlock()
	equal(t, remaining, (*protocol.DropNotice)(nil))

	f.invoke("settings-update", `{"fileDropEnabled":false}`)
	equal(t, f.host.spec(window.ID).FileDropEnabled, false)
	equal(t, f.host.spec(second.ID).FileDropEnabled, false)
}

func TestFileDropWithoutGatewayUsesBase64(t *testing.T) {
	f := newFixture(t)
	f.connect()
	window := protocol.GuestWindow{ID: 42, PID: 123, IsMain: true}
	f.snapshot(window.PID, window)
	f.openWindowForTest(window.ID, window.PID)
	f.mu.Lock()
	c := &Controller{
		session: f.session,
		open:    map[uint32]openWindow{window.ID: f.open[window.ID]},
		state:   store.State{Preferences: protocol.Preferences{FileDropEnabled: true}},
	}
	f.mu.Unlock()
	path := filepath.Join(t.TempDir(), "a.png")
	if err := os.WriteFile(path, []byte{1, 2}, 0o600); err != nil {
		t.Fatal(err)
	}
	c.windowCallbacks().OnFileDrop(window.ID, window.PID, []string{path})
	t.Cleanup(func() {
		_ = f.agent.Close()
		c.dropWG.Wait()
	})
	req := expect[*protocol.DropFiles](f)
	equal(t, req.DropID, "")
	equal(t, req.Files, []protocol.DroppedFile{{Name: "a.png", DataBase64: "AQI="}})
	f.send(protocol.CommandAckMessage{RequestID: req.RequestID, OK: true})
	c.dropWG.Wait()
}

func TestMenuBarCommands(t *testing.T) {
	f := newFixture(t)
	equal(t, f.invoke("menu-bar-list", "{}"), fields{
		"connected": false, "pid": int32(0), "appName": "", "menus": []protocol.MenuItem{},
	})
	f.connect()
	popup := protocol.GuestWindow{ID: 1, PID: 10, IsPopup: true}
	first := protocol.GuestWindow{ID: 2, PID: 20, AppName: "Browser", IsMain: true}
	active := protocol.GuestWindow{ID: 3, PID: 30, AppName: "Editor", IsMain: true}
	f.snapshot(active.PID, popup, first, active)
	menus := []protocol.MenuItem{
		{Title: "File", Enabled: true, Path: []int{1}, Children: []protocol.MenuItem{
			{Title: "New", Enabled: true, Shortcut: "⌘N", Path: []int{1, 0}},
		}},
	}
	list := func(args string, want protocol.GuestWindow) {
		t.Helper()
		result := f.begin("menu-bar-list", args)
		req := expect[*protocol.ListMenuBar](f)
		if req.RequestID == "" {
			t.Fatal("list_menu_bar has no requestId")
		}
		equal(t, req.PID, want.PID)
		f.send(protocol.MenuBarSnapshot{RequestID: req.RequestID, PID: req.PID, Menus: menus})
		equal(t, f.finish(result), fields{
			"connected": true, "pid": want.PID, "appName": want.AppName, "menus": menus,
		})
	}
	list(`{"pid":0}`, active)
	list(`{"pid":20}`, first)
	f.snapshot(0, popup, first, active)
	list("{}", first)
	f.openWindowForTest(active.ID, active.PID)
	list("{}", active)

	result := f.begin("menu-bar-press", `{"pid":30,"path":[1,0]}`)
	req := expect[*protocol.PressMenuItem](f)
	if req.RequestID == "" {
		t.Fatal("press_menu_item has no requestId")
	}
	equal(t, req.PID, active.PID)
	equal(t, req.Path, []int{1, 0})
	f.send(protocol.CommandAckMessage{RequestID: req.RequestID, OK: true, PID: req.PID})
	equal(t, f.finish(result), fields{"pressed": true})
}

type recordingVMHider struct{ calls []bool }

func (h *recordingVMHider) SetHidden(hide bool) {
	h.calls = append(h.calls, hide)
}

func TestAutoHideVMWindowLifecycle(t *testing.T) {
	f := newFixture(t)
	hider := &recordingVMHider{}
	f.mu.Lock()
	f.vmHider = hider
	f.mu.Unlock()
	check := func(want ...bool) {
		t.Helper()
		f.vmHideMu.Lock()
		defer f.vmHideMu.Unlock()
		equal(t, hider.calls, want)
		hider.calls = nil
	}
	f.connect()
	first := protocol.GuestWindow{ID: 1, PID: 10, IsMain: true}
	second := protocol.GuestWindow{ID: 2, PID: 20, IsMain: true}
	f.snapshot(1, first, second)
	f.openWindowForTest(first.ID, first.PID)
	check(false)

	prefs := f.invoke("settings-update", "{\"autoHideVMWindow\":true,\"desktopShortcutsEnabled\":true}")["preferences"].(protocol.Preferences)
	if !prefs.AutoHideVMWindow || !prefs.DesktopShortcutsEnabled {
		t.Fatalf("settings were not enabled: %+v", prefs)
	}
	state, err := f.store.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	equal(t, state.Preferences, prefs)
	check(true)

	f.openWindowForTest(second.ID, second.PID)
	check(true)
	f.invoke("windows-close", "{\"windowId\":1}")
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, first.ID)
	check(true)
	prefs = f.invoke("settings-update", "{\"autoHideVMWindow\":false}")["preferences"].(protocol.Preferences)
	if prefs.AutoHideVMWindow || !prefs.DesktopShortcutsEnabled {
		t.Fatalf("partial settings update: %+v", prefs)
	}
	check(false)
	f.invoke("settings-update", "{\"autoHideVMWindow\":true}")
	check(true)
	f.invoke("windows-close", "{\"windowId\":2}")
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, second.ID)
	check(false)

	f.openWindowForTest(first.ID, first.PID)
	check(true)
	if err := f.agent.Close(); err != nil {
		t.Fatal(err)
	}
	f.waitFor(func(c *Controller) bool { return c.session == nil })
	f.waitForHost(func() bool { return !f.host.HasWindow(first.ID) })
	check(false)
	f.connect()
	f.snapshot(2, first)
	f.openWindowForTest(first.ID, first.PID)
	check(true)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	check(false, false) // Close restores first, followed by gateway disconnect.
}

func TestShortcutLaunchAuthorizationAndPopOut(t *testing.T) {
	f := newFixture(t)
	url := fmt.Sprintf("http://127.0.0.1:%d/shortcut/launch", f.gateway.Port())
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	post := func(token string) (int, error) {
		req, err := http.NewRequestWithContext(f.ctx, http.MethodPost, url,
			strings.NewReader("{\"bundleId\":\"com.apple.Safari\",\"path\":\"/Applications/Safari.app\",\"args\":[\"\",\"--option\",\"a b\"]}"))
		if err != nil {
			return 0, err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, resp.Body.Close()
	}
	f.connect()
	for _, token := range []string{"", strings.Repeat("0", len(f.store.Config().Token))} {
		status, err := post(token)
		if err != nil || status != http.StatusUnauthorized {
			t.Fatalf("invalid authorization response = %d, %v", status, err)
		}
	}
	result := make(chan error, 1)
	go func() {
		status, err := post(f.store.Config().Token)
		if err == nil && status != http.StatusNoContent {
			err = fmt.Errorf("shortcut launch HTTP status = %d", status)
		}
		result <- err
	}()

	baseline := expect[*protocol.ListWindows](f)
	f.send(protocol.WindowsSnapshot{RequestID: baseline.RequestID})
	request := expect[*protocol.LaunchApp](f)
	equal(t, request.BundleID, "com.apple.Safari")
	equal(t, request.Path, "/Applications/Safari.app")
	equal(t, request.Args, []string{"", "--option", "a b"})
	f.send(protocol.CommandAckMessage{RequestID: request.RequestID, OK: true, PID: 13})
	f.snapshot(1, protocol.GuestWindow{ID: 11, PID: 13, IsMain: true})
	equal(t, f.acceptSubscribe().WindowID, uint32(11))
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	equal(t, f.host.OpenWindowIDs(), []uint32{11})
}
