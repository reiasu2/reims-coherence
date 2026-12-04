package winhost

import (
	"unicode"
	"unicode/utf16"
)

type keyModifiers struct {
	ctrl, alt, shift, cmd bool
}

const (
	vkLeftWin  = 0x5b
	vkRightWin = 0x5c
)

func (m keyModifiers) withWinToCmd(enabled, winDown bool) keyModifiers {
	m.cmd = m.cmd || enabled && winDown
	return m
}

func (m keyModifiers) names(ctrlToCmd bool) []string {
	var names []string
	if m.cmd || m.ctrl && ctrlToCmd && !m.alt {
		names = append(names, "cmd")
	}
	if m.ctrl && (!ctrlToCmd || m.alt) {
		names = append(names, "ctrl")
	}
	if m.alt {
		names = append(names, "alt")
	}
	if m.shift {
		names = append(names, "shift")
	}
	return names
}

func usesText(inputMode string, vk uint32, printable bool, mods keyModifiers) bool {
	if inputMode != "host_ime" {
		return false
	}
	const vkProcessKey = 0xe5 // The IME owns this keystroke.
	return vk == vkProcessKey || printable && !isModifierKey(vk) && mods.ctrl == mods.alt && !mods.cmd
}

func isModifierKey(vk uint32) bool {
	switch vk {
	case 0x10, 0x11, 0x12, 0x14, vkLeftWin, vkRightWin, 0xa0, 0xa1, 0xa2, 0xa3, 0xa4, 0xa5:
		return true
	}
	return false
}

func isCtrlToCmdMappedKey(vk uint32) bool {
	if vk >= 'A' && vk <= 'Z' || vk >= '0' && vk <= '9' {
		return true
	}
	switch vk {
	case 0xba, 0xbb, 0xbc, 0xbd, 0xbe, 0xbf, 0xc0, 0xdb, 0xdc, 0xdd, 0xde, 0xdf: // OEM punctuation
		return true
	case 0x08, 0x09, 0x0d, 0x20, 0x23, 0x24, 0x25, 0x26, 0x27, 0x28, 0x2e: // Editing and navigation
		return true
	}
	return false
}

func textInput(inputMode string, unit uint16, pending *uint16) string {
	if inputMode != "host_ime" {
		return ""
	}
	if unit >= 0xd800 && unit <= 0xdbff {
		*pending = unit
		return ""
	}
	previous := *pending
	*pending = 0
	if unit >= 0xdc00 && unit <= 0xdfff {
		if previous == 0 {
			return ""
		}
		return string(utf16.DecodeRune(rune(previous), rune(unit)))
	}
	if unicode.IsPrint(rune(unit)) {
		return string(rune(unit))
	}
	return ""
}
