package winhost

import (
	"strings"
	"testing"
)

func TestWindowAppUserModelID(t *testing.T) {
	const prefix = "ReimsCoherence."
	for _, tc := range []struct{ bundleID, appName, want string }{
		{"com.apple.Safari", "Browser", prefix + "com.apple.Safari"},
		{"com.Example.A-b_9", "", prefix + "com.Example.A-b_9"},
		{"", "My 浏览器 App! 9", prefix + "MyApp9"},
		{"", "", prefix + "Window"},
		{"", "浏览器", prefix + "Window"},
		{"!" + strings.Repeat("a", 129), "", prefix + strings.Repeat("a", 128-len(prefix))},
	} {
		if got := windowAppUserModelID(tc.bundleID, tc.appName); got != tc.want {
			t.Errorf("windowAppUserModelID(%q, %q) = %q, want %q", tc.bundleID, tc.appName, got, tc.want)
		}
	}
}

func TestCursorResourceID(t *testing.T) {
	for name, want := range map[string]uintptr{
		"arrow": 32512, "ibeam": 32513, "pointer": 32649, "ew-resize": 32644,
		"ns-resize": 32645, "crosshair": 32515, "not-allowed": 32648, "unknown": 32512, "": 32512,
	} {
		if got := cursorResourceID(name); got != want {
			t.Errorf("cursorResourceID(%q) = %d, want %d", name, got, want)
		}
	}
}

func TestWinToCmdModifiers(t *testing.T) {
	for _, tc := range []struct{ enabled, winDown, systemCmd, wantCmd bool }{
		{false, false, false, false},
		{false, true, false, false},
		{true, false, false, false},
		{true, true, false, true},
		{false, false, true, true},
		{true, false, true, true},
	} {
		mods := keyModifiers{ctrl: true, shift: true, cmd: tc.systemCmd}
		got := mods.withWinToCmd(tc.enabled, tc.winDown)
		mods.cmd = tc.wantCmd
		if got != mods {
			t.Errorf("merge %v: got %+v, want %+v", tc, got, mods)
		}
	}
	if usesText("host_ime", 'C', true, (keyModifiers{}).withWinToCmd(true, true)) {
		t.Error("Win+C consumed as text instead of a Cmd shortcut")
	}
}
