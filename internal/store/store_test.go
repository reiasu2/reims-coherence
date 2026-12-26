package store

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

func TestStoreEmptyAndReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "plugin-data")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := s.Config()
	token, err := hex.DecodeString(cfg.Token)
	if err != nil || len(token) != 32 || cfg.Port < 38420 || cfg.Port > 39420 {
		t.Fatal("stored configuration has an invalid port or token")
	}
	state, err := s.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(state)
	if err != nil || string(raw) != `{"pinnedBundleIds":[],"customApps":[],"preferences":{"windowStyle":"native","inputMode":"host_ime","allowUpscaling":false,"ctrlToCmd":true,"winToCmd":false,"autoHideVMWindow":false,"desktopShortcutsEnabled":false,"fileDropEnabled":false,"trayIconEnabled":false,"autoPopOutNewWindows":false,"rememberWindowLayout":false}}` {
		t.Fatalf("empty state = %s, %v", raw, err)
	}
	if _, err := s.UpdateState(func(state *State) error {
		state.PinnedBundleIDs = append(state.PinnedBundleIDs, "com.apple.Safari")
		state.CustomApps = append(state.CustomApps, protocol.CustomApp{ID: "one", Name: "Safari", BundleID: "com.apple.Safari"})
		state.Preferences = protocol.Preferences{WindowStyle: "borderless", InputMode: "passthrough", CtrlToCmd: true}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Config() != cfg {
		t.Fatal("configuration changed after reopening")
	}
	state, err = reopened.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(state.PinnedBundleIDs, []string{"com.apple.Safari"}) ||
		len(state.CustomApps) != 1 || state.CustomApps[0].BundleID != "com.apple.Safari" ||
		state.Preferences != (protocol.Preferences{WindowStyle: "borderless", InputMode: "passthrough", CtrlToCmd: true}) {
		t.Fatalf("reopened state = %+v", state)
	}
}

func TestStoreWindowLayouts(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"preferences":{"winToCmd":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	state, err := s.LoadState()
	if err != nil || state.WindowLayouts == nil || len(state.WindowLayouts) != 0 || !state.Preferences.WinToCmd ||
		state.Preferences.AutoPopOutNewWindows || state.Preferences.RememberWindowLayout {
		t.Fatalf("legacy state = %+v, %v", state, err)
	}
	recent := protocol.WindowLayout{Key: "app.0", X: -50, Y: 24, Width: 600, Height: 450, Open: true}
	if _, err := s.UpdateState(func(state *State) error {
		for i := range maxWindowLayouts + 2 {
			state.WindowLayouts = append(state.WindowLayouts, protocol.WindowLayout{Key: fmt.Sprintf("app.%d", i)})
		}
		state.WindowLayouts = append(state.WindowLayouts, recent)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	state, err = s.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	want := make([]protocol.WindowLayout, 0, maxWindowLayouts)
	for i := 3; i < maxWindowLayouts+2; i++ {
		want = append(want, protocol.WindowLayout{Key: fmt.Sprintf("app.%d", i)})
	}
	want = append(want, recent)
	if !slices.Equal(state.WindowLayouts, want) {
		t.Fatalf("reopened layouts = %+v", state.WindowLayouts)
	}
}

func TestStoreConcurrentUpdates(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	const count = 20
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			id := fmt.Sprintf("app.%d", i)
			s, err := Open(dir)
			if err != nil {
				t.Error(err)
				return
			}
			if _, err := s.UpdateState(func(state *State) error {
				state.PinnedBundleIDs = append(state.PinnedBundleIDs, id)
				return nil
			}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	state, err := s.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.PinnedBundleIDs) != count {
		t.Fatalf("lost updates: %v", state.PinnedBundleIDs)
	}
	rejected := errors.New("update rejected")
	if _, err := s.UpdateState(func(state *State) error {
		state.PinnedBundleIDs = nil
		return rejected
	}); !errors.Is(err, rejected) {
		t.Fatalf("update error = %v", err)
	}
	state, err = s.LoadState()
	if err != nil || len(state.PinnedBundleIDs) != count {
		t.Fatalf("failed update was persisted: %v, %v", state.PinnedBundleIDs, err)
	}
}

func TestStoreRejectsCorruptJSON(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	bad := []byte(`{"pinnedBundleIds":[`)
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, bad, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoadState(); err == nil {
		t.Fatal("loaded corrupt state")
	}
	if _, err := s.UpdateState(func(*State) error {
		t.Fatal("called update on corrupt state")
		return nil
	}); err == nil {
		t.Fatal("updated corrupt state")
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != string(bad) {
		t.Fatalf("corrupt state changed: %s, %v", raw, err)
	}
	for _, bad := range []string{`{`, `null`, `{"port":1,"token":"abcd"}`} {
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(dir); err == nil {
			t.Errorf("accepted config %s", bad)
		}
	}
}
