package winhost

import (
	"slices"
	"testing"
)

func TestInputRoutes(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		vk         uint32
		printable  bool
		mods       keyModifiers
		text       bool
	}{
		{"host letter", "host_ime", 'A', true, keyModifiers{}, true},
		{"shifted letter", "host_ime", 'A', true, keyModifiers{shift: true}, true},
		{"control shortcut", "host_ime", 'C', true, keyModifiers{ctrl: true}, false},
		{"alt shortcut", "host_ime", 'A', true, keyModifiers{alt: true}, false},
		{"AltGr character", "host_ime", 'Q', true, keyModifiers{ctrl: true, alt: true}, true},
		{"Ctrl+Alt shortcut", "host_ime", 0x70, false, keyModifiers{ctrl: true, alt: true}, false},
		{"command shortcut", "host_ime", 'A', true, keyModifiers{cmd: true}, false},
		{"function key", "host_ime", 0x70, false, keyModifiers{}, false},
		{"control character key", "host_ime", 0x0d, false, keyModifiers{}, false},
		{"IME conversion key", "host_ime", 0xe5, false, keyModifiers{}, true},
		{"passthrough letter", "passthrough", 'A', true, keyModifiers{}, false},
		{"passthrough function key", "passthrough", 0x70, false, keyModifiers{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := usesText(tc.mode, tc.vk, tc.printable, tc.mods); got != tc.text {
				t.Fatalf("usesText = %v, want %v", got, tc.text)
			}
		})
	}
	var pending uint16
	for _, tc := range []struct {
		mode string
		unit uint16
		want string
	}{
		{"host_ime", 'A', "A"},
		{"host_ime", '你', "你"},
		{"host_ime", ' ', " "},
		{"host_ime", '\r', ""},
		{"host_ime", 0x03, ""},
		{"host_ime", 0xd83d, ""},
		{"host_ime", 0xde00, "😀"},
		{"host_ime", 0xde00, ""},
		{"passthrough", 'A', ""},
		{"passthrough", '你', ""},
	} {
		if got := textInput(tc.mode, tc.unit, &pending); got != tc.want {
			t.Errorf("%s U+%04X produced %q, want %q", tc.mode, tc.unit, got, tc.want)
		}
	}
}

func TestModifierMapping(t *testing.T) {
	for _, tc := range []struct {
		mods  keyModifiers
		mapIt bool
		want  []string
	}{
		{keyModifiers{}, true, nil},
		{keyModifiers{ctrl: true}, false, []string{"ctrl"}},
		{keyModifiers{ctrl: true}, true, []string{"cmd"}},
		{keyModifiers{ctrl: true, shift: true}, true, []string{"cmd", "shift"}},
		{keyModifiers{ctrl: true, alt: true, shift: true}, true, []string{"ctrl", "alt", "shift"}},
		{keyModifiers{ctrl: true, cmd: true}, true, []string{"cmd"}},
	} {
		if got := tc.mods.names(tc.mapIt); !slices.Equal(got, tc.want) {
			t.Errorf("%+v with CtrlToCmd=%v produced %v, want %v", tc.mods, tc.mapIt, got, tc.want)
		}
	}
}

func TestCtrlToCmdMappedKeys(t *testing.T) {
	mods := keyModifiers{ctrl: true}
	for _, vk := range []uint32{'A', 'C', 'Z', '0', '9', 0xba, 0xbb, 0xbc, 0xbd, 0xbe, 0xbf, 0xc0, 0xdb, 0xdc, 0xdd, 0xde, 0xdf, 0x08, 0x09, 0x0d, 0x20, 0x23, 0x24, 0x25, 0x26, 0x27, 0x28, 0x2e} {
		if got := mods.names(isCtrlToCmdMappedKey(vk)); !slices.Equal(got, []string{"cmd"}) {
			t.Errorf("Ctrl+VK %#x: got %v, want cmd", vk, got)
		}
	}
	for _, vk := range []uint32{0x11, 0x21, 0x60, 0x74, 0xe2} {
		if got := mods.names(isCtrlToCmdMappedKey(vk)); !slices.Equal(got, []string{"ctrl"}) {
			t.Errorf("Ctrl+VK %#x: got %v, want ctrl", vk, got)
		}
	}
	for vk := uint32(0x70); vk <= 0x87; vk++ {
		if isCtrlToCmdMappedKey(vk) {
			t.Errorf("function key VK %#x is mapped", vk)
		}
	}
}
