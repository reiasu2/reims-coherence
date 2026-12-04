//go:build windows

package winhost

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	ole32                 = syscall.NewLazyDLL("ole32.dll")
	coInitializeEx        = ole32.NewProc("CoInitializeEx")
	coUninitialize        = ole32.NewProc("CoUninitialize")
	shGetPropertyStore    = syscall.NewLazyDLL("shell32.dll").NewProc("SHGetPropertyStoreForWindow")
	dwmapi                = syscall.NewLazyDLL("dwmapi.dll")
	dwmSetWindowAttribute = dwmapi.NewProc("DwmSetWindowAttribute")
	dwmExtendFrame        = dwmapi.NewProc("DwmExtendFrameIntoClientArea")

	iidPropertyStore  = syscall.GUID{Data1: 0x886d8eeb, Data2: 0x8cf2, Data3: 0x4446, Data4: [8]byte{0x8d, 0x02, 0xcd, 0xba, 0x1d, 0xbd, 0xcf, 0x99}}
	appUserModelIDKey = propertyKey{
		format: syscall.GUID{Data1: 0x9f4c2855, Data2: 0x9f79, Data3: 0x4b39, Data4: [8]byte{0xa8, 0xd0, 0xe1, 0xd4, 0x2d, 0xe1, 0xd5, 0xf3}},
		id:     5,
	}
)

const (
	vtLPWSTR            = 31
	dwmCornerPreference = 33
	dwmCornerDefault    = 0
	dwmCornerDoNotRound = 1
	dwmCornerRound      = 2
	eInvalidArg         = 0x80070057
)

type propertyKey struct {
	format syscall.GUID
	id     uint32
}

type propVariant struct {
	kind         uint16
	reserved     [3]uint16
	text         *uint16
	unionPadding uintptr
}

type propertyStore struct {
	vtable *struct {
		queryInterface, addRef, release             uintptr
		getCount, getAt, getValue, setValue, commit uintptr
	}
}

func windowPropertyStore(hwnd uintptr) (*propertyStore, error) {
	var store *propertyStore
	hr, _, _ := shGetPropertyStore.Call(hwnd, uintptr(unsafe.Pointer(&iidPropertyStore)), uintptr(unsafe.Pointer(&store)))
	if int32(hr) < 0 {
		return nil, fmt.Errorf("SHGetPropertyStoreForWindow: HRESULT %#08x", uint32(hr))
	}
	return store, nil
}

func (store *propertyStore) release() {
	syscall.SyscallN(store.vtable.release, uintptr(unsafe.Pointer(store)))
}

func (w *nativeWindow) setAppUserModelID(id string) {
	store, err := windowPropertyStore(w.hwnd)
	if err != nil {
		w.manager.recordError(fmt.Errorf("window %d AppUserModelID: %w", w.spec.WindowID, err))
		return
	}
	defer store.release()
	var value propVariant // VT_EMPTY removes the window property.
	if id != "" {
		value.kind = vtLPWSTR
		value.text = syscall.StringToUTF16Ptr(id)
	}
	hr, _, _ := syscall.SyscallN(store.vtable.setValue, uintptr(unsafe.Pointer(store)),
		uintptr(unsafe.Pointer(&appUserModelIDKey)), uintptr(unsafe.Pointer(&value)))
	if int32(hr) < 0 {
		w.manager.recordError(fmt.Errorf("window %d AppUserModelID SetValue: HRESULT %#08x", w.spec.WindowID, uint32(hr)))
		return
	}
	w.hasAppUserModelID = id != ""
	hr, _, _ = syscall.SyscallN(store.vtable.commit, uintptr(unsafe.Pointer(store)))
	if int32(hr) < 0 {
		w.manager.recordError(fmt.Errorf("window %d AppUserModelID Commit: HRESULT %#08x", w.spec.WindowID, uint32(hr)))
	}
}

func (w *nativeWindow) refreshDWM(maximized bool) {
	w.dwmMaximized = maximized
	corner := uint32(dwmCornerDefault)
	margins := struct{ left, right, top, bottom int32 }{}
	if w.spec.Borderless && !w.spec.IsPopup {
		corner = dwmCornerDoNotRound
		if !maximized {
			corner = dwmCornerRound
			margins.bottom = 1
		}
	}
	// Windows versions before 11 can reject the corner preference as an invalid attribute.
	hr, _, _ := dwmSetWindowAttribute.Call(w.hwnd, dwmCornerPreference, uintptr(unsafe.Pointer(&corner)), unsafe.Sizeof(corner))
	if int32(hr) < 0 && uint32(hr) != eInvalidArg {
		w.manager.recordError(fmt.Errorf("window %d DwmSetWindowAttribute: HRESULT %#08x", w.spec.WindowID, uint32(hr)))
	}
	hr, _, _ = dwmExtendFrame.Call(w.hwnd, uintptr(unsafe.Pointer(&margins)))
	if int32(hr) < 0 {
		w.manager.recordError(fmt.Errorf("window %d DwmExtendFrameIntoClientArea: HRESULT %#08x", w.spec.WindowID, uint32(hr)))
	}
}
