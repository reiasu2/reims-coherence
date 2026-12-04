//go:build windows

package winhost

import (
	"fmt"
	"unsafe"
)

func createWindowIcon(png []byte, size int) (uintptr, error) {
	icon, _, err := createIconFromResourceEx.Call(uintptr(unsafe.Pointer(&png[0])), uintptr(len(png)),
		1, 0x00030000, uintptr(size), uintptr(size), 0)
	if icon == 0 {
		return 0, fmt.Errorf("create %dpx window icon: %w", size, err)
	}
	return icon, nil
}

func (w *nativeWindow) updateIcons(encoded string) {
	data, err := decodeIconPNG(encoded)
	if err != nil {
		w.manager.recordError(err)
		return
	}
	var big, small uintptr
	if data != nil {
		big, err = createWindowIcon(data, w.toPixels(32))
		if err != nil {
			w.manager.recordError(err)
			return
		}
		small, err = createWindowIcon(data, w.toPixels(16))
		if err != nil {
			w.manager.recordError(err)
			w.destroyIcon(big)
			return
		}
	}
	sendMessage.Call(w.hwnd, wmSetIcon, iconBig, big)
	sendMessage.Call(w.hwnd, wmSetIcon, iconSmall, small)
	w.releaseIcons()
	w.bigIcon, w.smallIcon = big, small
}

func (w *nativeWindow) releaseIcons() {
	big, small := w.bigIcon, w.smallIcon
	w.bigIcon, w.smallIcon = 0, 0
	w.destroyIcon(big)
	w.destroyIcon(small)
}

func (w *nativeWindow) destroyIcon(icon uintptr) {
	if icon != 0 {
		if ok, _, err := destroyIcon.Call(icon); ok == 0 {
			w.manager.recordError(fmt.Errorf("destroy window %d icon: %w", w.spec.WindowID, err))
		}
	}
}
