package controller

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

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
		f.mu.Lock()
		defer f.mu.Unlock()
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
	post := func(token string) (int, error) {
		req, err := http.NewRequestWithContext(f.ctx, http.MethodPost, url,
			strings.NewReader("{\"bundleId\":\"com.apple.Safari\",\"path\":\"/Applications/Safari.app\",\"args\":[\"\",\"--option\",\"a b\"]}"))
		if err != nil {
			return 0, err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err
		}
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
