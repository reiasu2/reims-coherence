package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/reiasu2/reims-coherence/internal/protocol"
	"github.com/reiasu2/reims-coherence/internal/store"
	"github.com/reiasu2/reims-coherence/internal/winhost"
	"github.com/reiasu2/reims-coherence/internal/ws"
)

type memoryHost struct {
	mu          sync.Mutex
	windows     map[uint32]winhost.WindowSpec
	callbacks   winhost.Callbacks
	preferences protocol.Preferences
	frames      []protocol.FramePacket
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
	return nil
}

func (m *memoryHost) PushFrame(frame protocol.FramePacket) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.frames = append(m.frames, frame)
	return nil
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
		m.windows[id] = spec
	}
}

func (m *memoryHost) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.windows)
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
	host := &memoryHost{windows: make(map[uint32]winhost.WindowSpec)}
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
	op, raw, err := f.agent.ReadMessage()
	if err != nil || op != ws.Text {
		f.t.Fatalf("read host command: opcode %d, error %v", op, err)
	}
	msg, err := protocol.DecodeMessage(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	result, ok := msg.(T)
	if !ok {
		f.t.Fatalf("unexpected host command %T, want %T", msg, result)
	}
	return result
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

	equal(t, f.invoke("windows-open", `{"windowId":40,"pid":7}`)["openWindowIds"], []uint32{40})
	equal(t, expect[*protocol.SubscribeWindow](f), &protocol.SubscribeWindow{WindowID: 40, PID: 7, FollowPopups: true, MaxFPS: 20, Format: "png"})
	prefs := protocol.Preferences{WindowStyle: "borderless", InputMode: "passthrough", CtrlToCmd: false}
	equal(t, f.invoke("settings-update", `{"windowStyle":"borderless","inputMode":"passthrough","ctrlToCmd":false}`)["preferences"], prefs)
	state, err := f.store.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	equal(t, state.Preferences, prefs)
	if spec := f.host.spec(40); !spec.Borderless || spec.InputMode != "passthrough" || spec.CtrlToCmd {
		t.Fatalf("preferences did not reach the window: %+v", spec)
	}

	equal(t, f.invoke("permissions-request", "{}")["requested"], true)
	_ = expect[*protocol.RequestPermissions](f)
	equal(t, f.invoke("windows-close", `{"windowId":40,"closeInGuest":true}`)["openWindowIds"], []uint32{})
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, uint32(40))
	equal(t, expect[*protocol.CloseWindow](f), &protocol.CloseWindow{WindowID: 40, PID: 7})

	launch := f.begin("apps-launch", `{"path":"/Applications/Test.app","args":["one"],"autoPopOut":true}`)
	baseline := expect[*protocol.ListWindows](f)
	f.send(protocol.WindowsSnapshot{RequestID: baseline.RequestID, Windows: []protocol.GuestWindow{w}})
	launchCmd := expect[*protocol.LaunchApp](f)
	equal(t, launchCmd.Path, "/Applications/Test.app")
	equal(t, launchCmd.Args, []string{"one"})
	barrier := expect[*protocol.ListWindows](f)
	f.send(protocol.WindowsSnapshot{RequestID: barrier.RequestID, Windows: []protocol.GuestWindow{w}})
	unrelated := protocol.GuestWindow{ID: 60, PID: 17, BundleID: "com.other", IsMain: true}
	newWindow := w
	newWindow.ID = 41
	f.snapshot(8, w, unrelated, newWindow)
	equal(t, f.finish(launch), fields{"launched": true, "poppedWindowId": uint32(41)})
	equal(t, expect[*protocol.SubscribeWindow](f).WindowID, uint32(41))
	equal(t, f.invoke("apps-pin", `{"bundleId":"com.test.app","pinned":false}`)["pinnedBundleIds"], []string{})
}

func TestWindowFollowingCallbacksAndDisconnect(t *testing.T) {
	f := newFixture(t)
	f.connect()
	main := protocol.GuestWindow{ID: 1, PID: 12, IsMain: true, Title: "Main", Width: 600, Height: 300}
	child := protocol.GuestWindow{ID: 2, PID: 12, OwnerWindowID: 1, Title: "Child", X: 45, Y: 60, Width: 300, Height: 200}
	popup := protocol.GuestWindow{ID: 3, PID: 12, IsPopup: true, X: 24, Y: 39, Width: 150, Height: 100}
	other := protocol.GuestWindow{ID: 4, PID: 13, Width: 150, Height: 100}
	f.snapshot(1, main)
	f.invoke("windows-open", `{"windowId":1,"pid":12}`)
	equal(t, expect[*protocol.SubscribeWindow](f).WindowID, main.ID)

	main.Title, main.X, main.Y, main.Width, main.Height = "Renamed", 15, 20, 650, 350
	f.snapshot(2, main, child, popup, other)
	equal(t, expect[*protocol.SubscribeWindow](f).WindowID, child.ID)
	equal(t, expect[*protocol.SubscribeWindow](f).WindowID, popup.ID)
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
	f.host.mu.Lock()
	frames := slices.Clone(f.host.frames)
	f.host.mu.Unlock()
	equal(t, frames, []protocol.FramePacket{frame})

	f.host.callbacks.OnFocus(main.ID, main.PID)
	equal(t, expect[*protocol.FocusWindow](f).WindowID, main.ID)
	f.host.callbacks.OnResize(main.ID, main.PID, 800, 500)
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
	equal(t, expect[*protocol.SubscribeWindow](f).WindowID, popup.ID)
	equal(t, f.invoke("windows-close", `{"windowId":1}`)["closed"], true)
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, main.ID)
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, popup.ID)
	equal(t, f.host.OpenWindowIDs(), []uint32{})

	f.invoke("windows-open", `{"windowId":1,"pid":12}`)
	equal(t, expect[*protocol.SubscribeWindow](f).WindowID, main.ID)
	f.snapshot(6, main, popup, other)
	equal(t, expect[*protocol.SubscribeWindow](f).WindowID, popup.ID)
	if err := f.host.CloseWindow(main.ID); err != nil {
		t.Fatal(err)
	}
	f.host.callbacks.OnClose(main.ID, main.PID, true)
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, main.ID)
	equal(t, expect[*protocol.CloseWindow](f).WindowID, main.ID)
	equal(t, expect[*protocol.UnsubscribeWindow](f).WindowID, popup.ID)
	equal(t, f.host.OpenWindowIDs(), []uint32{})

	f.invoke("windows-open", `{"windowId":1,"pid":12}`)
	equal(t, expect[*protocol.SubscribeWindow](f).WindowID, main.ID)
	f.snapshot(7, main, popup, other)
	equal(t, expect[*protocol.SubscribeWindow](f).WindowID, popup.ID)
	if err := f.agent.Close(); err != nil {
		t.Fatal(err)
	}
	f.waitFor(func(c *Controller) bool { return c.session == nil })
	equal(t, f.invoke("status", "{}")["openWindowIds"], []uint32{})
	equal(t, f.invoke("windows-list", "{}")["windows"], []protocol.GuestWindow{})

	f.connect()
	f.snapshot(8, main, popup)
	equal(t, f.host.OpenWindowIDs(), []uint32{})
}
