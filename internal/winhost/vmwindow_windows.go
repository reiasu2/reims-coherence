package winhost

import (
	"log"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const (
	processQueryLimitedInformation = 0x1000
	swMinimize                     = 6
	swRestore                      = 9
)

var (
	enumWindows               = user32.NewProc("EnumWindows")
	isWindow                  = user32.NewProc("IsWindow")
	isWindowVisible           = user32.NewProc("IsWindowVisible")
	getWindowThreadProcessID  = user32.NewProc("GetWindowThreadProcessId")
	queryFullProcessImageName = kernel32.NewProc("QueryFullProcessImageNameW")
	enumVMWindow              = syscall.NewCallback(minimizeVMWindow)
)

// VMWindowHider tracks windows it minimized. Calls must be serialized.
type VMWindowHider struct {
	minimized map[uintptr]uint32
}

func (h *VMWindowHider) SetHidden(hide bool) {
	if hide {
		if h.minimized == nil {
			h.minimized = make(map[uintptr]uint32)
		}
		if ok, _, err := enumWindows.Call(enumVMWindow, uintptr(unsafe.Pointer(h))); ok == 0 {
			log.Printf("enumerate QEMU windows: %v", err)
		}
		return
	}
	for hwnd, pid := range h.minimized {
		valid, _, _ := isWindow.Call(hwnd)
		iconic, _, _ := isIconic.Call(hwnd)
		if valid != 0 && iconic != 0 && qemuWindowPID(hwnd) == pid {
			showWindow.Call(hwnd, swRestore)
		}
	}
	clear(h.minimized)
}

func minimizeVMWindow(hwnd uintptr, h *VMWindowHider) uintptr {
	visible, _, _ := isWindowVisible.Call(hwnd)
	iconic, _, _ := isIconic.Call(hwnd)
	if visible != 0 && iconic == 0 {
		if pid := qemuWindowPID(hwnd); pid != 0 {
			h.minimized[hwnd] = pid
			showWindow.Call(hwnd, swMinimize)
		}
	}
	return 1
}

func qemuWindowPID(hwnd uintptr) uint32 {
	var pid uint32
	if thread, _, _ := getWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&pid))); thread == 0 {
		return 0
	}
	process, err := syscall.OpenProcess(processQueryLimitedInformation, false, pid)
	if err != nil {
		return 0
	}
	defer syscall.CloseHandle(process)
	var path [32768]uint16
	size := uint32(len(path))
	if ok, _, _ := queryFullProcessImageName.Call(uintptr(process), 0,
		uintptr(unsafe.Pointer(&path[0])), uintptr(unsafe.Pointer(&size))); ok == 0 {
		return 0
	}
	switch strings.ToLower(filepath.Base(syscall.UTF16ToString(path[:size]))) {
	case "qemu-system-x86_64.exe", "qemu-system-aarch64.exe":
		return pid
	default:
		return 0
	}
}
