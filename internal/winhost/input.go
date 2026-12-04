package winhost

import (
	"unicode"
	"unicode/utf16"
)

type keyModifiers struct {
	ctrl, alt, shift, cmd bool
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
	return vk == vkProcessKey || printable && !mods.ctrl && !mods.alt && !mods.cmd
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
