package winhost

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

var (
	coCreateInstance     = ole32.NewProc("CoCreateInstance")
	coTaskMemFree        = ole32.NewProc("CoTaskMemFree")
	shGetKnownFolderPath = syscall.NewLazyDLL("shell32.dll").NewProc("SHGetKnownFolderPath")
	messageBox           = user32.NewProc("MessageBoxW")

	clsidShellLink  = syscall.GUID{Data1: 0x00021401, Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidShellLinkW   = syscall.GUID{Data1: 0x000214f9, Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidPersistFile  = syscall.GUID{Data1: 0x0000010b, Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	folderIDDesktop = syscall.GUID{Data1: 0xb4bfcc3a, Data2: 0xdb2c, Data3: 0x424c, Data4: [8]byte{0xb0, 0x29, 0x7f, 0xe9, 0x9a, 0x87, 0xc6, 0x41}}
)

type shellLinkW struct {
	vtable *struct {
		queryInterface, addRef, release                                     uintptr
		getPath, getIDList, setIDList                                       uintptr
		getDescription, setDescription                                      uintptr
		getWorkingDirectory, setWorkingDirectory                            uintptr
		getArguments, setArguments                                          uintptr
		getHotkey, setHotkey, getShowCmd, setShowCmd                        uintptr
		getIconLocation, setIconLocation, setRelativePath, resolve, setPath uintptr
	}
}

type persistFile struct {
	vtable *struct {
		queryInterface, addRef, release uintptr
		getClassID, isDirty, load, save uintptr
	}
}

func CreateDesktopShortcut(desktopDir, exePath, dataDir, name, iconPNGBase64 string, launch protocol.ShortcutLaunch) (string, error) {
	safeName := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune("\\/:*?\"<>|", r) {
			return -1
		}
		return r
	}, name))
	if safeName == "" {
		return "", errors.New("shortcut name is empty after removing invalid characters")
	}
	// A period separates the device name from its extension on Windows.
	switch prefix, _, _ := strings.Cut(safeName, "."); strings.ToUpper(strings.TrimRight(prefix, " ")) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9", "COM¹", "COM²", "COM³",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9", "LPT¹", "LPT²", "LPT³":
		if strings.Contains(safeName, ".") {
			safeName = "_" + safeName
		}
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := coInitializeEx.Call(0, 2) // COINIT_APARTMENTTHREADED
	if err := shortcutHRESULT("CoInitializeEx", hr); err != nil {
		return "", err
	}
	defer coUninitialize.Call()
	if desktopDir == "" {
		var err error
		desktopDir, err = desktopFolder()
		if err != nil {
			return "", err
		}
	}
	linkPath, err := filepath.Abs(filepath.Join(desktopDir, safeName+" (macOS).lnk"))
	if err != nil {
		return "", err
	}
	dataDir, err = filepath.Abs(dataDir)
	if err != nil {
		return "", err
	}
	args := []string{"--launch-shortcut", "--data-dir", dataDir, "--bundle-id", launch.BundleID, "--path", launch.Path}
	for _, arg := range launch.Args {
		args = append(args, "--arg", arg)
	}
	for i, arg := range args {
		args[i] = syscall.EscapeArg(arg)
	}

	var iconPath string
	if iconPNGBase64 != "" {
		pngData, err := base64.StdEncoding.DecodeString(iconPNGBase64)
		if err != nil {
			return "", fmt.Errorf("decode shortcut icon: %w", err)
		}
		ico, err := encodePNGAsICO(pngData)
		if err != nil {
			return "", err
		}
		dir := filepath.Join(dataDir, "icons")
		if err := os.MkdirAll(dir, 0700); err != nil {
			return "", err
		}
		iconPath = filepath.Join(dir, fmt.Sprintf("%x.ico", sha256.Sum256([]byte(launch.BundleID+"\x00"+launch.Path))))
		if err := os.WriteFile(iconPath, ico, 0600); err != nil {
			return "", err
		}
	}

	var link *shellLinkW
	hr, _, _ = coCreateInstance.Call(uintptr(unsafe.Pointer(&clsidShellLink)), 0, 1, // CLSCTX_INPROC_SERVER
		uintptr(unsafe.Pointer(&iidShellLinkW)), uintptr(unsafe.Pointer(&link)))
	if err := shortcutHRESULT("CoCreateInstance(IShellLinkW)", hr); err != nil {
		return "", err
	}
	defer func() { syscall.SyscallN(link.vtable.release, uintptr(unsafe.Pointer(link))) }()
	for _, property := range []struct {
		method      uintptr
		name, value string
	}{
		{link.vtable.setPath, "SetPath", exePath},
		{link.vtable.setArguments, "SetArguments", strings.Join(args, " ")},
		{link.vtable.setWorkingDirectory, "SetWorkingDirectory", filepath.Dir(exePath)},
		{link.vtable.setDescription, "SetDescription", safeName + " (macOS)"},
	} {
		value, err := syscall.UTF16PtrFromString(property.value)
		if err != nil {
			return "", fmt.Errorf("%s: %w", property.name, err)
		}
		hr, _, _ := syscall.SyscallN(property.method, uintptr(unsafe.Pointer(link)), uintptr(unsafe.Pointer(value)))
		if err := shortcutHRESULT(property.name, hr); err != nil {
			return "", err
		}
	}
	if iconPath != "" {
		value, err := syscall.UTF16PtrFromString(iconPath)
		if err != nil {
			return "", err
		}
		hr, _, _ = syscall.SyscallN(link.vtable.setIconLocation, uintptr(unsafe.Pointer(link)), uintptr(unsafe.Pointer(value)), 0)
		if err := shortcutHRESULT("SetIconLocation", hr); err != nil {
			return "", err
		}
	}
	hr, _, _ = syscall.SyscallN(link.vtable.setShowCmd, uintptr(unsafe.Pointer(link)), 7) // SW_SHOWMINNOACTIVE
	if err := shortcutHRESULT("SetShowCmd", hr); err != nil {
		return "", err
	}
	var file *persistFile
	hr, _, _ = syscall.SyscallN(link.vtable.queryInterface, uintptr(unsafe.Pointer(link)),
		uintptr(unsafe.Pointer(&iidPersistFile)), uintptr(unsafe.Pointer(&file)))
	if err := shortcutHRESULT("QueryInterface(IPersistFile)", hr); err != nil {
		return "", err
	}
	defer func() { syscall.SyscallN(file.vtable.release, uintptr(unsafe.Pointer(file))) }()
	path, err := syscall.UTF16PtrFromString(linkPath)
	if err != nil {
		return "", err
	}
	hr, _, _ = syscall.SyscallN(file.vtable.save, uintptr(unsafe.Pointer(file)), uintptr(unsafe.Pointer(path)), 1)
	if err := shortcutHRESULT("IPersistFile.Save", hr); err != nil {
		return "", err
	}
	return linkPath, nil
}

func desktopFolder() (string, error) {
	var path *uint16
	hr, _, _ := shGetKnownFolderPath.Call(uintptr(unsafe.Pointer(&folderIDDesktop)), 0, 0, uintptr(unsafe.Pointer(&path)))
	defer func() { coTaskMemFree.Call(uintptr(unsafe.Pointer(path))) }()
	if err := shortcutHRESULT("SHGetKnownFolderPath", hr); err != nil {
		home, homeErr := os.UserHomeDir()
		if homeErr != nil {
			return "", errors.Join(err, homeErr)
		}
		return filepath.Join(home, "Desktop"), nil
	}
	size := 0
	for *(*uint16)(unsafe.Add(unsafe.Pointer(path), size*2)) != 0 {
		size++
	}
	return syscall.UTF16ToString(unsafe.Slice(path, size)), nil
}

func shortcutHRESULT(method string, hr uintptr) error {
	if int32(hr) < 0 {
		return fmt.Errorf("%s: HRESULT %#08x", method, uint32(hr))
	}
	return nil
}

func ShowShortcutLaunchError() {
	message := syscall.StringToUTF16Ptr("请先启动 Reims-Go 和 macOS 虚拟机后再打开此快捷方式")
	title := syscall.StringToUTF16Ptr("Reims Coherence")
	messageBox.Call(0, uintptr(unsafe.Pointer(message)), uintptr(unsafe.Pointer(title)), 0x30) // MB_ICONWARNING
}
