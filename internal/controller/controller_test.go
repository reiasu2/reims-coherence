package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reiasu2/reims-coherence/internal/bridge"
	"github.com/reiasu2/reims-coherence/internal/protocol"
	"github.com/reiasu2/reims-coherence/internal/store"
	"github.com/reiasu2/reims-coherence/internal/winhost"
	"github.com/reiasu2/reims-coherence/internal/ws"
)

type memoryHost struct {
	mu            sync.Mutex
	windows       map[uint32]winhost.WindowSpec
	callbacks     winhost.Callbacks
	preferences   protocol.Preferences
	cursorChanged chan string
	frames        []protocol.FramePacket
	framePushed   chan struct{}
	windowUpdated chan winhost.WindowSpec
	beforePush    func(protocol.FramePacket)
	framesAtClose int
	tray          winhost.TrayState
	foreground    uint32
	target        protocol.CaptureTarget
}

func (m *memoryHost) OpenWindow(spec winhost.WindowSpec) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.windows[spec.WindowID] = spec
	return nil
}

func (m *memoryHost) UpdateWindow(spec winhost.WindowSpec) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.windows[spec.WindowID]; !ok {
		return fmt.Errorf("window %d is not open", spec.WindowID)
	}
	m.windows[spec.WindowID] = spec
	if m.windowUpdated != nil {
		m.windowUpdated <- spec
	}
	return nil
}

func (m *memoryHost) PushFrame(frame protocol.FramePacket) error {
	finish, err := m.PrepareFrame(frame)
	if err == nil {
		finish(true)
	}
	return err
}

func (m *memoryHost) PrepareFrame(frame protocol.FramePacket) (func(bool), error) {
	m.mu.Lock()
	beforePush := m.beforePush
	m.mu.Unlock()
	if beforePush != nil {
		beforePush(frame)
	}
	return func(present bool) {
		if !present {
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		m.frames = append(m.frames, frame)
		select {
		case m.framePushed <- struct{}{}:
		default:
		}
	}, nil
}

func (m *memoryHost) CloseWindow(id uint32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.windows, id)
	return nil
}

func (m *memoryHost) HasWindow(id uint32) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.windows[id]
	return ok
}

func (m *memoryHost) WindowBounds(id uint32) (x, y, width, height int, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	spec, open := m.windows[id]
	return spec.X, spec.Y, spec.Width, spec.Height, open && !spec.IsPopup
}

func (m *memoryHost) WindowCaptureTarget(id uint32) protocol.CaptureTarget {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.windows[id]; ok {
		return m.target
	}
	return protocol.CaptureTarget{}
}

func (m *memoryHost) OpenWindowIDs() []uint32 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]uint32{}, slices.Sorted(maps.Keys(m.windows))...)
}

func (m *memoryHost) SetPreferences(prefs protocol.Preferences) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.preferences = prefs
	for id, spec := range m.windows {
		spec.Borderless, spec.InputMode, spec.CtrlToCmd = prefs.WindowStyle == "borderless", prefs.InputMode, prefs.CtrlToCmd
		spec.AllowUpscaling = prefs.AllowUpscaling
		spec.WinToCmd = prefs.WinToCmd
		spec.FileDropEnabled = prefs.FileDropEnabled
		m.windows[id] = spec
	}
}

func (m *memoryHost) SetCursor(name string) {
	select {
	case m.cursorChanged <- name:
	default:
	}
}

func (m *memoryHost) SetTrayState(state winhost.TrayState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tray = state
}

func (m *memoryHost) BringToFront(id uint32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.windows[id]; !ok {
		return fmt.Errorf("window %d is not open", id)
	}
	m.foreground = id
	return nil
}

func (m *memoryHost) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.windows)
	m.framesAtClose = len(m.frames)
	return nil
}

func (m *memoryHost) spec(id uint32) winhost.WindowSpec {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.windows[id]
}

type fixture struct {
	*Controller
	t     *testing.T
	host  *memoryHost
	agent *ws.Conn
	ctx   context.Context
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	data, err := store.Open(filepath.Join(t.TempDir(), "coherence"))
	if err != nil {
		t.Fatal(err)
	}
	host := &memoryHost{windows: make(map[uint32]winhost.WindowSpec), framePushed: make(chan struct{}, 1), cursorChanged: make(chan string, 1)}
	c, err := start(data, 0, func(cb winhost.Callbacks) winhost.Manager {
		host.callbacks = cb
		return host
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return &fixture{Controller: c, t: t, host: host, ctx: ctx}
}

func (f *fixture) connect() {
	f.t.Helper()
	address := fmt.Sprintf("ws://127.0.0.1:%d/ws?token=%s", f.gateway.Port(), f.store.Config().Token)
	agent, err := ws.Dial(f.ctx, address, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	f.agent = agent
	stop := context.AfterFunc(f.ctx, func() { _ = agent.Close() })
	f.t.Cleanup(func() { stop(); _ = agent.Close() })
	f.waitForHost(func() bool {
		return f.invoke("status", "{}")["connected"] == true
	})
}

func (f *fixture) send(msg protocol.Message) {
	f.t.Helper()
	raw, err := protocol.EncodeMessage(msg)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.agent.WriteMessage(ws.Text, raw); err != nil {
		f.t.Fatal(err)
	}
}

func expect[T protocol.Message](f *fixture) T {
	f.t.Helper()
	msg, _, err := readHostMessage(f.agent)
	if err != nil {
		f.t.Fatal(err)
	}
	result, ok := msg.(T)
	if !ok {
		f.t.Fatalf("unexpected host command %T, want %T", msg, result)
	}
	return result
}

func readHostMessage(agent *ws.Conn) (protocol.Message, []byte, error) {
	op, raw, err := agent.ReadMessage()
	if err != nil {
		return nil, nil, fmt.Errorf("read host command: %w", err)
	}
	if op != ws.Text {
		return nil, nil, fmt.Errorf("read host command: opcode %d", op)
	}
	msg, err := protocol.DecodeMessage(raw)
	return msg, raw, err
}

func (f *fixture) expectFocus() (protocol.FocusWindow, string) {
	f.t.Helper()
	msg, raw, err := readHostMessage(f.agent)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, ok := msg.(*protocol.FocusWindow); !ok {
		f.t.Fatalf("unexpected host command %T, want focus_window", msg)
	}
	return f.decodeFocus(raw)
}

func (f *fixture) decodeFocus(raw []byte) (protocol.FocusWindow, string) {
	f.t.Helper()
	var req struct {
		protocol.FocusWindow
		RequestID string `json:"requestId"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		f.t.Fatal(err)
	}
	if req.RequestID == "" {
		f.t.Fatal("focus_window has no requestId")
	}
	return req.FocusWindow, req.RequestID
}

func (f *fixture) waitFor(ready func(*Controller) bool) {
	f.t.Helper()
	for {
		f.mu.Lock()
		ok, changed := ready(f.Controller), f.changed
		f.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-changed:
		case <-f.ctx.Done():
			f.t.Fatal(f.ctx.Err())
		}
	}
}

func (f *fixture) snapshot(marker int32, windows ...protocol.GuestWindow) {
	f.t.Helper()
	f.send(protocol.WindowsSnapshot{ActivePID: marker, Windows: windows})
	f.waitFor(func(c *Controller) bool { return c.activePID == marker })
}

func (f *fixture) invoke(command, args string) fields {
	f.t.Helper()
	value, err := f.Invoke(f.ctx, command, json.RawMessage(args))
	if err != nil {
		f.t.Fatalf("%s: %v", command, err)
	}
	return value.(fields)
}

type invocation struct {
	value any
	err   error
}

func (f *fixture) begin(command, args string) <-chan invocation {
	result := make(chan invocation, 1)
	go func() {
		value, err := f.Invoke(f.ctx, command, json.RawMessage(args))
		result <- invocation{value, err}
	}()
	return result
}

func (f *fixture) finish(result <-chan invocation) fields {
	f.t.Helper()
	select {
	case finished := <-result:
		if finished.err != nil {
			f.t.Fatal(finished.err)
		}
		return finished.value.(fields)
	case <-f.ctx.Done():
		f.t.Fatal(f.ctx.Err())
		return nil
	}
}

func (f *fixture) acceptSubscribe() *protocol.SubscribeWindow {
	f.t.Helper()
	req := expect[*protocol.SubscribeWindow](f)
	if req.RequestID == "" {
		f.t.Fatal("subscribe_window has no requestId")
	}
	f.send(protocol.CommandAckMessage{RequestID: req.RequestID, OK: true, PID: req.PID, WindowID: req.WindowID})
	return req
}

func (f *fixture) openWindowForTest(id uint32, pid int32) fields {
	f.t.Helper()
	result := f.begin("windows-open", fmt.Sprintf(`{"windowId":%d,"pid":%d}`, id, pid))
	equal(f.t, f.acceptSubscribe().WindowID, id)
	return f.finish(result)
}

func TestLateAppsSnapshotUpdatesWindowIcons(t *testing.T) {
	f := newFixture(t)
	updates := make(chan winhost.WindowSpec, 2)
	f.host.mu.Lock()
	f.host.windowUpdated = updates
	f.host.mu.Unlock()
	f.connect()
	f.snapshot(1,
		protocol.GuestWindow{ID: 10, PID: 1, BundleID: "COM.EXAMPLE.FIRST", AppName: "Browser", Width: 260, Height: 180},
		protocol.GuestWindow{ID: 20, PID: 2, BundleID: "com.example.second", AppName: "EDITOR", Width: 260, Height: 180},
	)
	f.openWindowForTest(10, 1)
	f.openWindowForTest(20, 2)
	equal(t, f.host.spec(10).IconPNGBase64, "")
	equal(t, f.host.spec(20).IconPNGBase64, "")

	f.send(protocol.AppsSnapshot{Apps: []protocol.GuestApp{
		{BundleID: "com.example.other", Name: "Browser", IconPNGBase64: "name-match"},
		{BundleID: "com.example.first", Name: "Different name", IconPNGBase64: "bundle-match"},
		{BundleID: "com.example.second", Name: "Without icon"},
		{Name: "Editor", IconPNGBase64: "fallback"},
	}})
	got := make(map[uint32]string)
	for range 2 {
		select {
		case spec := <-updates:
			got[spec.WindowID] = spec.IconPNGBase64
		case <-f.ctx.Done():
			t.Fatalf("timed out waiting for window icon updates, got %v", got)
		}
	}
	equal(t, got, map[uint32]string{10: "bundle-match", 20: "fallback"})
}

func (f *fixture) waitForHost(ready func() bool) {
	f.t.Helper()
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	for !ready() {
		select {
		case <-ticker.C:
		case <-f.ctx.Done():
			f.t.Fatal(f.ctx.Err())
		}
	}
}

func (f *fixture) waitForHostIDs(ids ...uint32) {
	f.t.Helper()
	f.waitForHost(func() bool { return slices.Equal(f.host.OpenWindowIDs(), ids) })
}

func (f *fixture) waitForFrames(count int) []protocol.FramePacket {
	f.t.Helper()
	for {
		f.host.mu.Lock()
		frames := slices.Clone(f.host.frames)
		f.host.mu.Unlock()
		if len(frames) >= count {
			return frames
		}
		select {
		case <-f.host.framePushed:
		case <-f.ctx.Done():
			f.t.Fatal(f.ctx.Err())
		}
	}
}

func equal(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestSidecarCommands(t *testing.T) {
	f := newFixture(t)
	token := f.store.Config().Token
	status := f.invoke("status", "")
	equal(t, status["connected"], false)
	equal(t, status["openWindowIds"], []uint32{})
	gateway := status["gateway"].(fields)
	equal(t, gateway["installCommand"], fmt.Sprintf("curl -fsSL \"http://10.0.2.2:%d/install?token=%s\" | sh", f.gateway.Port(), token))
	equal(t, gateway["tokenMasked"], token[:4]+"…"+token[len(token)-4:])
	equal(t, gateway["connectedSince"], "")
	equal(t, f.invoke("apps-list", `{"refresh":true}`)["apps"], []protocol.GuestApp{})

	equal(t, f.invoke("apps-pin", `{"bundleId":"com.test.app","pinned":true}`)["pinnedBundleIds"], []string{"com.test.app"})
	equal(t, f.invoke("apps-pin", `{"bundleId":"com.test.app","pinned":true}`)["pinnedBundleIds"], []string{"com.test.app"})
	for _, invalid := range []string{`{"name":" ","path":"/Applications/Test.app"}`, `{"name":"Test"}`} {
		if _, err := f.Invoke(f.ctx, "apps-custom-save", json.RawMessage(invalid)); err == nil {
			t.Fatal("invalid app saved")
		}
	}
	apps := f.invoke("apps-custom-save", `{"name":"Test","path":"/Applications/Test.app","args":["one"]}`)["customApps"].([]protocol.CustomApp)
	if len(apps) != 1 || apps[0].ID == "" {
		t.Fatalf("custom app lacks generated ID: %+v", apps)
	}
	apps = f.invoke("apps-custom-save", `{"name":"Other","bundleId":"com.test.other"}`)["customApps"].([]protocol.CustomApp)
	if len(apps) != 2 || apps[0].ID == apps[1].ID {
		t.Fatalf("generated IDs are not unique: %+v", apps)
	}
	updated := f.invoke("apps-custom-save", fmt.Sprintf(`{"id":%q,"name":"Updated","bundleId":"com.test.app"}`, apps[0].ID))
	equal(t, updated["customApps"].([]protocol.CustomApp)[0].Name, "Updated")
	equal(t, f.invoke("apps-custom-delete", fmt.Sprintf(`{"id":%q}`, apps[1].ID))["customApps"].([]protocol.CustomApp)[0].ID, apps[0].ID)

	f.connect()
	agent := protocol.AgentInfo{HostName: "test-mac", Permissions: protocol.Permissions{ScreenRecording: true}}
	f.send(protocol.Hello{AgentInfo: agent})
	w := protocol.GuestWindow{ID: 40, PID: 7, BundleID: "com.test.app", AppName: "Test", Width: 500, Height: 350, IsMain: true}
	f.snapshot(7, w)
	status = f.invoke("status", "{}")
	equal(t, status["connected"], true)
	equal(t, status["agent"], &agent)
	if _, err := time.Parse(time.RFC3339Nano, status["gateway"].(fields)["connectedSince"].(string)); err != nil {
		t.Fatal(err)
	}

	refreshApps := f.begin("apps-list", `{"refresh":true}`)
	listApps := expect[*protocol.ListApps](f)
	guestApps := []protocol.GuestApp{{Name: "Test", BundleID: w.BundleID, Path: "/Applications/Test.app"}}
	f.send(protocol.AppsSnapshot{RequestID: listApps.RequestID, Apps: guestApps})
	appList := f.finish(refreshApps)
	equal(t, appList["apps"], guestApps)
	equal(t, appList["pinnedBundleIds"], []string{w.BundleID})
	equal(t, len(appList["customApps"].([]protocol.CustomApp)), 1)

	refreshWindows := f.begin("windows-list", `{"refresh":true}`)
	listWindows := expect[*protocol.ListWindows](f)
	f.send(protocol.WindowsSnapshot{RequestID: listWindows.RequestID, Windows: []protocol.GuestWindow{w}, ActivePID: 7})
	equal(t, f.finish(refreshWindows)["windows"], []protocol.GuestWindow{w})

	target := protocol.CaptureTarget{TargetScaleMilli: 1500, TargetPixelWidth: 750, TargetPixelHeight: 525}
	f.host.mu.Lock()
	f.host.target = target
	f.host.mu.Unlock()
	opened := f.begin("windows-open", `{"windowId":40,"pid":7}`)
	subscribe := f.acceptSubscribe()
	equal(t, subscribe, &protocol.SubscribeWindow{RequestID: subscribe.RequestID, WindowID: 40, PID: 7, FollowPopups: true, MaxFPS: 60, Format: "png", CaptureTarget: target})
	equal(t, f.finish(opened)["openWindowIds"], []uint32{40})
	target = protocol.CaptureTarget{TargetScaleMilli: 2000, TargetPixelWidth: 999, TargetPixelHeight: 700}
	f.host.callbacks.OnResize(w.ID, w.PID, 500, 350, target)
	equal(t, expect[*protocol.ResizeWindow](f), &protocol.ResizeWindow{
		WindowID: w.ID, PID: w.PID, Width: 500, Height: 350, CaptureTarget: target,
	})
	f.send(protocol.CursorChanged{Cursor: "ibeam"})
	select {
	case got := <-f.host.cursorChanged:
		equal(t, got, "ibeam")
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	prefs := protocol.Preferences{WindowStyle: "borderless", AllowUpscaling: true, InputMode: "passthrough", CtrlToCmd: false}
	equal(t, f.invoke("settings-update", `{"windowStyle":"borderless","allowUpscaling":true,"inputMode":"passthrough","ctrlToCmd":false}`)["preferences"], prefs)
	state, err := f.store.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	equal(t, state.Preferences, prefs)
	if spec := f.host.spec(40); !spec.Borderless || !spec.AllowUpscaling || spec.InputMode != "passthrough" || spec.CtrlToCmd {
		t.Fatalf("preferences did not reach the window: %+v", spec)
	}
	for _, enabled := range []bool{true, false} {
		prefs.WinToCmd = enabled
		equal(t, f.invoke("settings-update", fmt.Sprintf(`{"winToCmd":%t}`, enabled))["preferences"], prefs)
		saved, err := f.store.LoadState()
		if err != nil {
			t.Fatal(err)
		}
		equal(t, saved.Preferences, prefs)
		spec := f.host.spec(40)
		equal(t, spec.BundleID, w.BundleID)
		equal(t, spec.WinToCmd, enabled)
	}

	equal(t, f.invoke("permissions-request", "{}")["requested"], true)
	_ = expect[*protocol.RequestPermissions](f)
	closed := f.begin("windows-close", `{"windowId":40,"closeInGuest":true}`)
	closeReq := expect[*protocol.CloseWindow](f)
	equal(t, closeReq, &protocol.CloseWindow{RequestID: closeReq.RequestID, WindowID: 40, PID: 7})
	f.send(protocol.CommandAckMessage{RequestID: closeReq.RequestID, OK: true, PID: 7, WindowID: 40})
	f.send(protocol.WindowClosed{WindowID: 40})
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, uint32(40))
	equal(t, f.finish(closed)["openWindowIds"], []uint32{})

	launch := f.begin("apps-launch", `{"path":"/Applications/Test.app","args":["one"],"autoPopOut":true}`)
	baseline := expect[*protocol.ListWindows](f)
	f.send(protocol.WindowsSnapshot{RequestID: baseline.RequestID, Windows: []protocol.GuestWindow{w}})
	launchCmd := expect[*protocol.LaunchApp](f)
	equal(t, launchCmd.Path, "/Applications/Test.app")
	equal(t, launchCmd.Args, []string{"one"})
	f.send(protocol.CommandAckMessage{RequestID: launchCmd.RequestID, OK: true, PID: w.PID})
	unrelated := protocol.GuestWindow{ID: 60, PID: 17, BundleID: "com.other", IsMain: true}
	newWindow := w
	newWindow.ID = 41
	f.snapshot(8, w, unrelated, newWindow)
	equal(t, f.acceptSubscribe().WindowID, uint32(41))
	equal(t, f.finish(launch), fields{"launched": true, "poppedWindowId": uint32(41)})
	equal(t, f.invoke("apps-pin", `{"bundleId":"com.test.app","pinned":false}`)["pinnedBundleIds"], []string{})
}

func TestWindowFollowingCallbacksAndDisconnect(t *testing.T) {
	f := newFixture(t)
	f.connect()
	f.send(protocol.Hello{AgentInfo: protocol.AgentInfo{AgentVersion: "0.1.1"}})
	main := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true, Title: "Main", Width: 600, Height: 300}
	child := protocol.GuestWindow{ID: 2, PID: 12, OwnerWindowID: 1, Title: "Child", X: 45, Y: 60, Width: 300, Height: 200}
	popup := protocol.GuestWindow{ID: 3, PID: 12, IsPopup: true, X: 24, Y: 39, Width: 150, Height: 100}
	other := protocol.GuestWindow{ID: 4, PID: 13, Width: 150, Height: 100}
	f.snapshot(1, main)
	f.openWindowForTest(main.ID, main.PID)

	main.Title, main.X, main.Y, main.Width, main.Height = "Renamed", 15, 20, 650, 350
	f.snapshot(2, main, child, popup, other)
	equal(t, f.acceptSubscribe().WindowID, child.ID)
	equal(t, f.acceptSubscribe().WindowID, popup.ID)
	f.waitFor(func(c *Controller) bool { return len(c.open) == 3 })
	equal(t, f.host.OpenWindowIDs(), []uint32{1, 2, 3})
	spec := f.host.spec(1)
	equal(t, spec.Title, "Renamed")
	equal(t, []int{spec.X, spec.Y, spec.Width, spec.Height}, []int{15, 20, 650, 350})
	if !f.host.spec(3).IsPopup || !f.host.spec(2).HasPosition {
		t.Fatal("popup or child window flags missing")
	}

	frame := protocol.FramePacket{WindowID: main.ID, Width: 1, Height: 1, Format: protocol.FrameFormatPNG, Payload: []byte{1}}
	if err := f.agent.WriteMessage(ws.Binary, protocol.EncodeFrame(frame)); err != nil {
		t.Fatal(err)
	}
	f.snapshot(3, main, child, popup, other)
	equal(t, f.waitForFrames(1), []protocol.FramePacket{frame})

	focused := make(chan struct{})
	go func() {
		f.host.callbacks.OnFocus(main.ID, main.PID)
		close(focused)
	}()
	focus, requestID := f.expectFocus()
	equal(t, focus.WindowID, main.ID)
	f.send(protocol.CommandAckMessage{RequestID: requestID, OK: true, WindowID: main.ID})
	<-focused
	f.waitForHost(func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.focusBlocked[main.ID] == 0
	})
	f.host.callbacks.OnResize(main.ID, main.PID, 800, 500, protocol.CaptureTarget{})
	equal(t, expect[*protocol.ResizeWindow](f).Width, 800)
	mouse := protocol.MouseEvent{WindowID: main.ID, PID: main.PID, Kind: "down", Button: "left", X: 2}
	f.host.callbacks.OnMouse(mouse)
	equal(t, expect[*protocol.InputMouse](f).MouseEvent, mouse)
	key := protocol.KeyEvent{WindowID: main.ID, PID: main.PID, Kind: "down", VKCode: 65}
	f.host.callbacks.OnKey(key)
	equal(t, expect[*protocol.InputKey](f).KeyEvent, key)
	in := protocol.TextEvent{WindowID: main.ID, PID: main.PID, Text: "你好"}
	f.host.callbacks.OnText(in)
	equal(t, expect[*protocol.InputText](f).TextEvent, in)

	f.snapshot(4, main, child, other)
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, popup.ID)
	equal(t, f.host.OpenWindowIDs(), []uint32{1, 2})
	f.send(protocol.WindowClosed{WindowID: child.ID})
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, child.ID)
	equal(t, f.host.OpenWindowIDs(), []uint32{1})

	popup.ID = 5
	f.snapshot(5, main, popup, other)
	equal(t, f.acceptSubscribe().WindowID, popup.ID)
	equal(t, f.invoke("windows-close", `{"windowId":1}`)["closed"], true)
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, main.ID)
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, popup.ID)
	equal(t, f.host.OpenWindowIDs(), []uint32{})

	f.openWindowForTest(main.ID, main.PID)
	f.snapshot(6, main, popup, other)
	equal(t, f.acceptSubscribe().WindowID, popup.ID)
	f.waitFor(func(c *Controller) bool { return len(c.open) == 2 })
	if err := f.host.CloseWindow(main.ID); err != nil {
		t.Fatal(err)
	}
	nativeClose := make(chan struct{})
	go func() {
		f.host.callbacks.OnClose(main.ID, main.PID, true)
		close(nativeClose)
	}()
	closeReq := expect[*protocol.CloseWindow](f)
	equal(t, closeReq.WindowID, main.ID)
	f.send(protocol.CommandAckMessage{RequestID: closeReq.RequestID, OK: true, PID: main.PID, WindowID: main.ID})
	f.snapshot(7, other)
	unsubscribed := []uint32{expect[*protocol.UnsubscribeWindow](f).WindowID, expect[*protocol.UnsubscribeWindow](f).WindowID}
	slices.Sort(unsubscribed)
	equal(t, unsubscribed, []uint32{main.ID, popup.ID})
	<-nativeClose
	equal(t, f.host.OpenWindowIDs(), []uint32{})

	f.snapshot(8, main, other)
	f.openWindowForTest(main.ID, main.PID)
	f.snapshot(9, main, popup, other)
	equal(t, f.acceptSubscribe().WindowID, popup.ID)
	f.waitFor(func(c *Controller) bool { return len(c.open) == 2 })
	if err := f.agent.Close(); err != nil {
		t.Fatal(err)
	}
	f.waitFor(func(c *Controller) bool { return c.session == nil })
	f.waitForHostIDs()
	equal(t, f.invoke("status", "{}")["openWindowIds"], []uint32{})
	equal(t, f.invoke("windows-list", "{}")["windows"], []protocol.GuestWindow{})

	f.connect()
	f.snapshot(10, main, popup)
	equal(t, f.host.OpenWindowIDs(), []uint32{})
}

func TestIsStageManagerThumbnail(t *testing.T) {
	for _, tt := range []struct {
		name                       string
		prevW, prevH, nextW, nextH int
		want                       bool
	}{
		{"minimum previous size and half scale", 320, 220, 160, 110, true},
		{"maximum thumbnail size and half scale", 520, 360, 260, 180, true},
		{"minimum positive thumbnail size", 320, 220, 1, 1, true},
		{"previous width below minimum", 319, 220, 140, 100, false},
		{"previous height below minimum", 320, 219, 140, 100, false},
		{"zero thumbnail width", 320, 220, 0, 100, false},
		{"negative thumbnail height", 320, 220, 140, -1, false},
		{"thumbnail width above maximum", 1000, 700, 261, 180, false},
		{"thumbnail height above maximum", 1000, 700, 260, 181, false},
		{"thumbnail wider than half", 320, 220, 161, 110, false},
		{"thumbnail taller than half", 320, 220, 160, 111, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			equal(t, isStageManagerThumbnail(tt.prevW, tt.prevH, tt.nextW, tt.nextH), tt.want)
		})
	}
}

func TestStageManagerKeepsWindowGeometryAndFreezesFrames(t *testing.T) {
	f := newFixture(t)
	f.connect()
	f.send(protocol.Hello{AgentInfo: protocol.AgentInfo{StageManagerEnabled: true}})
	w := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true, Title: "Main", X: 50, Y: 65, Width: 1000, Height: 700}
	f.snapshot(1, w)
	f.openWindowForTest(w.ID, w.PID)
	full := f.host.spec(w.ID)
	equal(t, f.invoke("status", "{}")["agent"], &protocol.AgentInfo{StageManagerEnabled: true})

	sendFrame := func(width, height uint32, payload byte) protocol.FramePacket {
		t.Helper()
		frame := protocol.FramePacket{WindowID: w.ID, Width: width, Height: height, Format: protocol.FrameFormatPNG, Payload: []byte{payload}}
		if err := f.agent.WriteMessage(ws.Binary, protocol.EncodeFrame(frame)); err != nil {
			t.Fatal(err)
		}
		return frame
	}
	first := sendFrame(1000, 700, 1)
	equal(t, f.waitForFrames(1), []protocol.FramePacket{first})

	thumbnail := w
	thumbnail.Title, thumbnail.X, thumbnail.Y, thumbnail.Width, thumbnail.Height = "Parked", 0, 110, 140, 120
	func() {
		f.frameMu.Lock()
		defer f.frameMu.Unlock()
		sendFrame(140, 120, 2)
		f.snapshot(2, thumbnail)
		parked := full
		parked.Title = thumbnail.Title
		f.waitForHost(func() bool { return f.host.spec(w.ID) == parked })

		// The cursor message confirms the reader handled the preceding frame.
		sendFrame(140, 120, 3)
		f.send(protocol.CursorChanged{Cursor: "crosshair"})
		select {
		case cursor := <-f.host.cursorChanged:
			equal(t, cursor, "crosshair")
		case <-f.ctx.Done():
			t.Fatal(f.ctx.Err())
		}
		f.mu.Lock()
		queued := len(f.frameOrder)
		f.mu.Unlock()
		equal(t, queued, 0)
	}()
	equal(t, f.waitForFrames(0), []protocol.FramePacket{first})

	f.snapshot(3, w)
	f.waitForHost(func() bool { return f.host.spec(w.ID) == full })
	resumed := sendFrame(1000, 700, 4)
	equal(t, f.waitForFrames(2), []protocol.FramePacket{first, resumed})

	f.snapshot(4, thumbnail)
	f.waitForHost(func() bool { return f.host.spec(w.ID).Title == thumbnail.Title })
	f.send(protocol.Hello{AgentInfo: protocol.AgentInfo{StageManagerEnabled: false}})
	f.waitForHost(func() bool { return f.host.spec(w.ID).Width == int(thumbnail.Width) })
}

func TestWindowResizesWhenStageManagerIsDisabled(t *testing.T) {
	f := newFixture(t)
	f.connect()
	f.send(protocol.Hello{AgentInfo: protocol.AgentInfo{StageManagerEnabled: false}})
	w := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true, Width: 1000, Height: 700}
	f.snapshot(1, w)
	f.openWindowForTest(w.ID, w.PID)

	w.Width, w.Height = 200, 150
	f.snapshot(2, w)
	f.waitForHost(func() bool {
		spec := f.host.spec(w.ID)
		return spec.Width == 200 && spec.Height == 150
	})
}

func TestWindowCommandsRespectGuestRejectionAndDisappearance(t *testing.T) {
	f := newFixture(t)
	f.connect()
	w := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true}
	f.snapshot(1, w)
	for _, previouslyOpen := range []bool{false, true} {
		if previouslyOpen {
			f.openWindowForTest(w.ID, w.PID)
		}
		open := f.begin("windows-open", `{"windowId":1,"pid":12}`)
		req := expect[*protocol.SubscribeWindow](f)
		equal(t, f.host.HasWindow(w.ID), true)
		f.send(protocol.Error{RequestID: req.RequestID, Code: "screen_recording_denied", Message: "Allow Screen Recording"})
		if previouslyOpen {
			equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, w.ID)
		}
		outcome := <-open
		if outcome.err == nil || !strings.Contains(outcome.err.Error(), "Allow Screen Recording") {
			t.Fatalf("open result: %+v", outcome)
		}
		equal(t, f.host.HasWindow(w.ID), false)
		equal(t, f.invoke("status", "{}")["openWindowIds"], []uint32{})
	}

	f.openWindowForTest(w.ID, w.PID)
	closeInGuest := f.begin("windows-close", `{"windowId":1,"closeInGuest":true}`)
	closeReq := expect[*protocol.CloseWindow](f)
	equal(t, f.finish(f.begin("status", "{}"))["openWindowIds"], []uint32{1})
	f.send(protocol.Error{
		RequestID: closeReq.RequestID, Code: "window_still_open", Message: "Window is awaiting confirmation",
	})
	outcome := <-closeInGuest
	if outcome.err == nil || !strings.Contains(outcome.err.Error(), "window_still_open") {
		t.Fatalf("close result: %+v", outcome)
	}
	equal(t, f.host.HasWindow(w.ID), true)

	closeInGuest = f.begin("windows-close", `{"windowId":1,"closeInGuest":true}`)
	closeReq = expect[*protocol.CloseWindow](f)
	f.send(protocol.CommandAckMessage{RequestID: closeReq.RequestID, OK: true, WindowID: w.ID})
	f.snapshot(2, w)
	select {
	case outcome := <-closeInGuest:
		t.Fatalf("close returned while guest window still exists: %+v", outcome)
	default:
	}
	equal(t, f.host.HasWindow(w.ID), true)
	f.snapshot(3)
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, w.ID)
	equal(t, f.finish(closeInGuest), fields{"closed": true, "openWindowIds": []uint32{}})
}

func TestCloseAckWithoutDisappearanceLeavesWindowOpen(t *testing.T) {
	f := newFixture(t)
	f.connect()
	w := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true}
	f.snapshot(1, w)
	f.openWindowForTest(w.ID, w.PID)

	ctx, cancel := context.WithTimeout(f.ctx, 500*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := f.Invoke(ctx, "windows-close", json.RawMessage(`{"windowId":1,"closeInGuest":true}`))
		done <- err
	}()
	req := expect[*protocol.CloseWindow](f)
	f.send(protocol.CommandAckMessage{RequestID: req.RequestID, OK: true, WindowID: w.ID})
	if err := <-done; err == nil || !strings.Contains(err.Error(), "window_still_open") {
		t.Fatalf("close result: %v", err)
	}
	equal(t, f.invoke("status", "{}")["openWindowIds"], []uint32{w.ID})
	equal(t, f.host.OpenWindowIDs(), []uint32{w.ID})
}

func TestPopupsFollowTheirOwnMainWindow(t *testing.T) {
	f := newFixture(t)
	f.connect()
	first := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true, X: 10.1, Y: 30.8}
	second := protocol.GuestWindow{ID: 2, PID: 12, X: 70.8, Y: 45.1}
	firstPopup := protocol.GuestWindow{ID: 3, PID: 12, OwnerWindowID: 1, IsPopup: true, X: 8.5, Y: 40.4}
	secondPopup := protocol.GuestWindow{ID: 4, PID: 12, OwnerWindowID: 2, IsPopup: true, X: 101.3, Y: 42.6}
	f.snapshot(1, first, second)
	f.openWindowForTest(first.ID, first.PID)
	f.openWindowForTest(second.ID, second.PID)
	f.snapshot(2, first, second, firstPopup, secondPopup)
	equal(t, f.acceptSubscribe().WindowID, firstPopup.ID)
	equal(t, f.acceptSubscribe().WindowID, secondPopup.ID)
	f.waitFor(func(c *Controller) bool { return len(c.open) == 4 })
	a, b := f.host.spec(firstPopup.ID), f.host.spec(secondPopup.ID)
	equal(t, a.OwnerWindowID, first.ID)
	equal(t, []int{a.OffsetX, a.OffsetY}, []int{-2, 10})
	equal(t, b.OwnerWindowID, second.ID)
	equal(t, []int{b.OffsetX, b.OffsetY}, []int{31, -3})

	second.X += 9
	f.snapshot(3, first, second, firstPopup, secondPopup)
	f.waitForHost(func() bool { return f.host.spec(secondPopup.ID).OffsetX == 22 })
	equal(t, f.invoke("windows-close", `{"windowId":1}`)["openWindowIds"], []uint32{2, 4})
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, first.ID)
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, firstPopup.ID)
	f.snapshot(4, first, second, firstPopup, secondPopup)
	f.waitForHostIDs(second.ID, secondPopup.ID)
}

func TestLaunchPopsOutReusedMainWindowForAcknowledgedPID(t *testing.T) {
	f := newFixture(t)
	f.connect()
	windows := []protocol.GuestWindow{
		{ID: 9, PID: 12, BundleID: "wrong.app", IsMain: true},
		{ID: 10, PID: 13, BundleID: "target.app"},
		{ID: 11, PID: 13, BundleID: "target.app", IsMain: true},
	}
	launch := f.begin("apps-launch", `{"bundleId":"wrong.app","path":"/Applications/Target.app","autoPopOut":true}`)
	type received struct {
		msg protocol.Message
		err error
	}
	first := make(chan received, 1)
	go func() {
		msg, _, err := readHostMessage(f.agent)
		first <- received{msg, err}
	}()
	var baseline *protocol.ListWindows
	select {
	case got := <-first:
		if got.err != nil {
			t.Fatal(got.err)
		}
		var ok bool
		baseline, ok = got.msg.(*protocol.ListWindows)
		if !ok {
			t.Fatalf("first host command: got %T, want list_windows", got.msg)
		}
	case got := <-launch:
		t.Fatalf("launch returned before list_windows: %+v", got)
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	f.send(protocol.WindowsSnapshot{RequestID: baseline.RequestID, Windows: windows})
	request := expect[*protocol.LaunchApp](f)
	f.send(protocol.CommandAckMessage{RequestID: request.RequestID, OK: true, PID: 13})
	equal(t, f.acceptSubscribe().WindowID, uint32(11))
	equal(t, f.finish(launch), fields{"launched": true, "poppedWindowId": uint32(11)})
}

func TestLaunchKeepsSuccessWhenSubscriptionIsRejected(t *testing.T) {
	f := newFixture(t)
	f.connect()
	launch := f.begin("apps-launch", `{"bundleId":"target.app","autoPopOut":true}`)
	baseline := expect[*protocol.ListWindows](f)
	f.send(protocol.WindowsSnapshot{RequestID: baseline.RequestID})
	request := expect[*protocol.LaunchApp](f)
	f.send(protocol.CommandAckMessage{RequestID: request.RequestID, OK: true, PID: 13})
	f.snapshot(1, protocol.GuestWindow{ID: 11, PID: 13, BundleID: "target.app", IsMain: true})
	subscribe := expect[*protocol.SubscribeWindow](f)
	f.send(protocol.Error{RequestID: subscribe.RequestID, Code: "screen_recording_denied", Message: "Allow Screen Recording"})
	equal(t, f.finish(launch), fields{
		"launched": true, "popOutError": "macOS agent screen_recording_denied: Allow Screen Recording",
	})
	equal(t, f.host.OpenWindowIDs(), []uint32{})
}

func TestLaunchKeepsSuccessWhenAgentDisconnectsAfterAck(t *testing.T) {
	f := newFixture(t)
	f.connect()
	launch := f.begin("apps-launch", `{"bundleId":"target.app","autoPopOut":true}`)
	baseline := expect[*protocol.ListWindows](f)
	f.send(protocol.WindowsSnapshot{RequestID: baseline.RequestID})
	request := expect[*protocol.LaunchApp](f)
	f.send(protocol.CommandAckMessage{RequestID: request.RequestID, OK: true, PID: 13})
	if err := f.agent.Close(); err != nil {
		t.Fatal(err)
	}
	equal(t, f.finish(launch), fields{"launched": true, "popOutError": bridge.ErrDisconnected.Error()})
}

func TestCanceledOpenUnsubscribesBeforeReopening(t *testing.T) {
	f := newFixture(t)
	f.connect()
	w := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true}
	f.snapshot(1, w)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := f.Invoke(ctx, "windows-open", json.RawMessage(`{"windowId":1,"pid":12}`))
		result <- err
	}()
	req := expect[*protocol.SubscribeWindow](f)
	cancel()
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, w.ID)
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("open returned %v, want context.Canceled", err)
	}
	equal(t, f.host.OpenWindowIDs(), []uint32{})
	f.send(protocol.CommandAckMessage{RequestID: req.RequestID, OK: true, WindowID: w.ID})
	f.openWindowForTest(w.ID, w.PID)
	equal(t, f.host.OpenWindowIDs(), []uint32{w.ID})
}

func TestSubscriptionDeliversFirstFrameBeforeOpenRegistration(t *testing.T) {
	f := newFixture(t)
	f.connect()
	w := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true}
	f.snapshot(1, w)
	frame := protocol.FramePacket{WindowID: w.ID, Width: 1, Height: 1, Format: protocol.FrameFormatPNG, Payload: []byte{1}}
	patch := protocol.FramePacket{
		WindowID: w.ID, Width: 1, Height: 1, Format: protocol.FrameFormatDirtyJPEG,
		DirtyW: 1, DirtyH: 1, Payload: []byte{2},
	}

	for index, accept := range []bool{false, true} {
		opened := f.begin("windows-open", `{"windowId":1,"pid":12}`)
		req := expect[*protocol.SubscribeWindow](f)
		func() {
			f.frameMu.Lock()
			defer f.frameMu.Unlock()
			if accept {
				f.send(protocol.CommandAckMessage{RequestID: req.RequestID, OK: true, WindowID: w.ID})
			}
			for _, payload := range []byte{0, 1} {
				packet := frame
				packet.Payload = []byte{payload}
				if err := f.agent.WriteMessage(ws.Binary, protocol.EncodeFrame(packet)); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.agent.WriteMessage(ws.Binary, protocol.EncodeFrame(patch)); err != nil {
				t.Fatal(err)
			}
			f.snapshot(int32(index+2), w)
			f.mu.Lock()
			buffered, registered := f.pendingOpen[w.ID].frames, len(f.open)
			f.mu.Unlock()
			equal(t, registered, 0)
			equal(t, buffered, frameQueue{full: frame, patches: []protocol.FramePacket{patch}})
			if !accept {
				f.send(protocol.Error{RequestID: req.RequestID, Code: "screen_recording_denied"})
			}
		}()
		outcome := <-opened
		equal(t, outcome.err == nil, accept)
		f.mu.Lock()
		pending := len(f.pendingOpen)
		f.mu.Unlock()
		equal(t, pending, 0)
		if accept {
			equal(t, f.waitForFrames(2), []protocol.FramePacket{frame, patch})
		} else {
			equal(t, len(f.waitForFrames(0)), 0)
		}
	}
}

func TestWindowVisibilityWhileSubscribing(t *testing.T) {
	f := newFixture(t)
	f.connect()
	w := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true}
	f.snapshot(1, w)
	opened := f.begin("windows-open", `{"windowId":1,"pid":12}`)
	req := expect[*protocol.SubscribeWindow](f)
	f.host.callbacks.OnMinimized(w.ID, w.PID, true)
	f.send(protocol.CommandAckMessage{RequestID: req.RequestID, OK: true, WindowID: w.ID})
	equal(t, *expect[*protocol.WindowVisibility](f), protocol.WindowVisibility{WindowID: w.ID, PID: w.PID, Minimized: true})
	f.finish(opened)
	f.host.callbacks.OnMinimized(w.ID, w.PID, false)
	equal(t, *expect[*protocol.WindowVisibility](f), protocol.WindowVisibility{WindowID: w.ID, PID: w.PID, Minimized: false})
}

func TestFrameWorkerKeepsLatestFrameForEachWindow(t *testing.T) {
	f := newFixture(t)
	f.connect()
	first := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true}
	second := protocol.GuestWindow{ID: 2, PID: 13, IsMain: true}
	f.snapshot(1, first, second)
	f.openWindowForTest(first.ID, first.PID)
	f.openWindowForTest(second.ID, second.PID)

	send, release := f.blockFirstFrame()
	send(first.ID, 1)
	send(first.ID, 2)
	secondLatest := send(second.ID, 3)
	equal(t, f.waitForFrames(1), []protocol.FramePacket{secondLatest})
	firstLatest := send(first.ID, 4)
	f.snapshot(2, first, second)
	release()
	equal(t, f.waitForFrames(2), []protocol.FramePacket{secondLatest, firstLatest})
}

func TestFrameWorkerDeliversDirtyPatchesInOrder(t *testing.T) {
	for _, replace := range []bool{false, true} {
		name := "preserve base and FIFO"
		if replace {
			name = "discard patches superseded by full frame"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.connect()
			w := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true}
			f.snapshot(1, w)
			f.openWindowForTest(w.ID, w.PID)
			send, release := f.blockFirstFrame()
			base := send(w.ID, 1)
			pushPatch := func(marker byte) protocol.FramePacket {
				patch := protocol.FramePacket{
					WindowID: w.ID, Width: 1, Height: 1, Format: protocol.FrameFormatDirtyJPEG,
					DirtyW: 1, DirtyH: 1, Payload: []byte{marker},
				}
				if err := f.agent.WriteMessage(ws.Binary, protocol.EncodeFrame(patch)); err != nil {
					t.Fatal(err)
				}
				return patch
			}
			want := []protocol.FramePacket{base}
			for i := range maxQueuedPatches + 1 {
				patch := pushPatch(byte(2 + i))
				if i < maxQueuedPatches {
					want = append(want, patch)
				}
			}
			if replace {
				want = []protocol.FramePacket{send(w.ID, 20), pushPatch(21), pushPatch(22)}
			}
			f.snapshot(2, w)
			release()
			f.waitForFrames(len(want))
			f.waitFor(func(c *Controller) bool { return len(c.frameInFlight) == 0 && len(c.queuedFrames) == 0 })
			equal(t, f.waitForFrames(0), want)
		})
	}
}

func TestCloseWaitsForFrameWorkerAndDiscardsQueuedFrames(t *testing.T) {
	f := newFixture(t)
	f.connect()
	w := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true}
	f.snapshot(1, w)
	f.openWindowForTest(w.ID, w.PID)

	send, release := f.blockFirstFrame()
	send(w.ID, 1)
	send(w.ID, 2)
	f.snapshot(2, w)
	closed := make(chan error, 1)
	go func() { closed <- f.Close() }()
	f.waitFor(func(c *Controller) bool { return c.closed && c.session == nil })
	f.mu.Lock()
	queued := len(f.queuedFrames) + len(f.frameOrder)
	f.mu.Unlock()
	equal(t, queued, 0)
	release()
	select {
	case err := <-closed:
		equal(t, err, nil)
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	select {
	case <-f.frameWorkerDone:
	default:
		t.Fatal("Close returned before the frame worker exited")
	}
	equal(t, len(f.waitForFrames(0)), 0)
	f.host.mu.Lock()
	framesAtClose := f.host.framesAtClose
	f.host.mu.Unlock()
	equal(t, framesAtClose, 0)
}

func (f *fixture) blockFirstFrame() (func(uint32, byte) protocol.FramePacket, func()) {
	f.t.Helper()
	started := make(chan struct{})
	blocked := make(chan struct{})
	release := sync.OnceFunc(func() { close(blocked) })
	f.t.Cleanup(release)
	f.host.mu.Lock()
	f.host.beforePush = func(frame protocol.FramePacket) {
		if frame.Payload[0] == 1 {
			close(started)
			<-blocked
		}
	}
	f.host.mu.Unlock()
	return func(id uint32, payload byte) protocol.FramePacket {
		frame := protocol.FramePacket{WindowID: id, Width: 1, Height: 1, Format: protocol.FrameFormatPNG, Payload: []byte{payload}}
		if err := f.agent.WriteMessage(ws.Binary, protocol.EncodeFrame(frame)); err != nil {
			f.t.Fatal(err)
		}
		if payload == 1 {
			select {
			case <-started:
			case <-f.ctx.Done():
				f.t.Fatal(f.ctx.Err())
			}
		}
		return frame
	}, release
}

func TestNativeCloseRejectionRestoresOwnedPopups(t *testing.T) {
	f := newFixture(t)
	f.connect()
	main := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true}
	popup := protocol.GuestWindow{ID: 2, PID: 12, IsPopup: true, OwnerWindowID: 1}
	gone := protocol.GuestWindow{ID: 3, PID: 12, IsPopup: true, OwnerWindowID: 1}
	f.snapshot(1, main)
	f.openWindowForTest(main.ID, main.PID)
	f.snapshot(2, main, popup, gone)
	equal(t, f.acceptSubscribe().WindowID, popup.ID)
	equal(t, f.acceptSubscribe().WindowID, gone.ID)
	f.waitFor(func(c *Controller) bool { return len(c.open) == 3 })

	for _, w := range []protocol.GuestWindow{popup, gone, main} {
		if err := f.host.CloseWindow(w.ID); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan struct{})
	go func() {
		f.host.callbacks.OnClose(popup.ID, popup.PID, false)
		f.host.callbacks.OnClose(gone.ID, gone.PID, false)
		f.host.callbacks.OnClose(main.ID, main.PID, true)
		close(done)
	}()
	req := expect[*protocol.CloseWindow](f)
	f.snapshot(3, main, popup)
	f.send(protocol.Error{RequestID: req.RequestID, Code: "window_still_open"})

	for {
		msg, _, err := readHostMessage(f.agent)
		if err != nil {
			t.Fatal(err)
		}
		if unsubscribed, ok := msg.(*protocol.UnsubscribeWindow); ok {
			equal(t, unsubscribed.WindowID, gone.ID)
			continue
		}
		subscribe, ok := msg.(*protocol.SubscribeWindow)
		if !ok {
			t.Fatalf("unexpected host command %T", msg)
		}
		equal(t, subscribe.WindowID, main.ID)
		f.send(protocol.CommandAckMessage{RequestID: subscribe.RequestID, OK: true, WindowID: main.ID})
		break
	}
	equal(t, f.acceptSubscribe().WindowID, popup.ID)
	<-done
	f.waitFor(func(c *Controller) bool { return slices.Equal(c.openIDs(), []uint32{main.ID, popup.ID}) })
	equal(t, f.host.OpenWindowIDs(), []uint32{main.ID, popup.ID})
	equal(t, f.host.spec(popup.ID).OwnerWindowID, main.ID)
}

func TestFocusRejectionBlocksKeyboardUntilConfirmed(t *testing.T) {
	f := newFixture(t)
	f.connect()
	f.send(protocol.Hello{AgentInfo: protocol.AgentInfo{AgentVersion: "0.1.1"}})
	w := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true}
	f.snapshot(1, w)
	f.openWindowForTest(w.ID, w.PID)
	key := protocol.KeyEvent{WindowID: w.ID, PID: w.PID, Kind: "down", VKCode: 'C'}
	in := protocol.TextEvent{WindowID: w.ID, PID: w.PID, Text: "你好"}
	mouse := protocol.MouseEvent{WindowID: w.ID, PID: w.PID, Kind: "down", Button: "left"}

	waitForFocus := func(blocked bool) {
		f.waitForHost(func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.focusRequests[w.ID] == nil && (f.focusBlocked[w.ID] != 0) == blocked
		})
	}
	f.host.callbacks.OnFocus(w.ID, w.PID)
	focus, id := f.expectFocus()
	equal(t, focus.WindowID, w.ID)
	f.host.callbacks.OnKey(key)
	f.host.callbacks.OnText(in)
	f.host.callbacks.OnResize(w.ID, w.PID, 100, 100, protocol.CaptureTarget{})
	equal(t, expect[*protocol.ResizeWindow](f).WindowID, w.ID)
	f.send(protocol.Error{RequestID: id, Code: "focus_failed"})
	waitForFocus(true)

	f.host.callbacks.OnMouse(mouse)
	var retryID string
	var click protocol.MouseEvent
	for range 2 {
		msg, raw, err := readHostMessage(f.agent)
		if err != nil {
			t.Fatal(err)
		}
		switch msg := msg.(type) {
		case *protocol.FocusWindow:
			focus, retryID = f.decodeFocus(raw)
			equal(t, focus.WindowID, w.ID)
		case *protocol.InputMouse:
			click = msg.MouseEvent
		default:
			t.Fatalf("unexpected reply to mouse down: %T", msg)
		}
	}
	equal(t, click, mouse)
	if retryID == "" {
		t.Fatal("mouse down did not retry focus")
	}
	f.host.callbacks.OnKey(key)
	f.host.callbacks.OnText(in)
	f.send(protocol.CommandAckMessage{RequestID: retryID, OK: true, WindowID: w.ID})
	waitForFocus(false)
	f.host.callbacks.OnKey(key)
	f.host.callbacks.OnText(in)
	equal(t, expect[*protocol.InputKey](f).KeyEvent, key)
	equal(t, expect[*protocol.InputText](f).TextEvent, in)
}

func TestOldAgentFocusAndKeyboardWithoutAck(t *testing.T) {
	f := newFixture(t)
	f.connect()
	f.send(protocol.Hello{AgentInfo: protocol.AgentInfo{AgentVersion: "0.1.0"}})
	w := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true}
	f.snapshot(1, w)
	f.openWindowForTest(w.ID, w.PID)
	f.host.callbacks.OnFocus(w.ID, w.PID)
	msg, raw, err := readHostMessage(f.agent)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, msg, &protocol.FocusWindow{WindowID: w.ID, PID: w.PID})
	var request struct {
		RequestID string `json:"requestId"`
	}
	if err := json.Unmarshal(raw, &request); err != nil {
		t.Fatal(err)
	}
	equal(t, request.RequestID, "")
	key := protocol.KeyEvent{WindowID: w.ID, PID: w.PID, Kind: "down", VKCode: 'C'}
	in := protocol.TextEvent{WindowID: w.ID, PID: w.PID, Text: "你好"}
	f.host.callbacks.OnKey(key)
	f.host.callbacks.OnText(in)
	equal(t, expect[*protocol.InputKey](f).KeyEvent, key)
	equal(t, expect[*protocol.InputText](f).TextEvent, in)
}

func TestAppsListDropsOnlyUnpinnedIconsAboveBudget(t *testing.T) {
	f := newFixture(t)
	f.connect()
	f.invoke("apps-pin", `{"bundleId":"pinned","pinned":true}`)
	refresh := f.begin("apps-list", `{"refresh":true}`)
	req := expect[*protocol.ListApps](f)
	apps := []protocol.GuestApp{
		{BundleID: "pinned", IconPNGBase64: "saved"},
		{BundleID: "unpinned", IconPNGBase64: strings.Repeat("A", 5<<20)},
	}
	f.send(protocol.AppsSnapshot{RequestID: req.RequestID, Apps: apps})
	result := f.finish(refresh)
	returned := result["apps"].([]protocol.GuestApp)
	equal(t, returned[0].IconPNGBase64, "saved")
	equal(t, returned[1].IconPNGBase64, "")
	f.mu.Lock()
	cachedSize := len(f.apps[1].IconPNGBase64)
	f.mu.Unlock()
	equal(t, cachedSize, 5<<20)
}
