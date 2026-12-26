//go:build windows

package winhost

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

func TestWindowsPendingUpdatesWhileUIIsBusy(t *testing.T) {
	m := NewManager(Callbacks{}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := m.OpenWindow(WindowSpec{WindowID: 1, PID: 2, Width: 100, Height: 100, IsPopup: true}); err != nil {
		t.Fatal(err)
	}
	frame := protocol.FramePacket{
		WindowID: 1, Width: 1, Height: 1, ScaleMilli: 1000,
		Format: protocol.FrameFormatBGRA32, Payload: []byte{1, 2, 3, 255},
	}
	if err := m.PushFrame(frame); err != nil {
		t.Fatal(err)
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewNRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	imageFrame := frame
	imageFrame.Format, imageFrame.Payload = protocol.FrameFormatPNG, encoded.Bytes()

	started, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	uiResult := make(chan error, 1)
	go func() {
		uiResult <- m.submit(func() error {
			close(started)
			<-resume
			if got := m.open[1].frame.pixels; !bytes.Equal(got, frame.Payload) {
				return fmt.Errorf("displayed pixels changed while the UI was busy: %v", got)
			}
			return nil
		}, false)
	}()
	select {
	case <-started:
	case err := <-uiResult:
		t.Fatalf("UI did not start: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("UI did not start")
	}

	result := make(chan error, 1)
	latest := frame
	latest.Payload = []byte{8, 9, 10, 255}
	go func() {
		decodeResults := make(chan error, 3)
		for range 3 {
			go func() { decodeResults <- m.PushFrame(imageFrame) }()
		}
		var err error
		for range 3 {
			err = errors.Join(err, <-decodeResults)
		}
		m.SetCursor("crosshair")
		m.SetTrayState(TrayState{Connected: true})
		result <- errors.Join(err, m.PushFrame(latest))
	}()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pending updates waited for the UI thread")
	}
	release()
	if err := <-uiResult; err != nil {
		t.Fatal(err)
	}
	if err := m.submit(func() error {
		if got := m.open[1].frame.pixels; !bytes.Equal(got, latest.Payload) {
			return fmt.Errorf("latest pixels = %v, want %v", got, latest.Payload)
		}
		if m.cursorID != cursorResourceID("crosshair") || !m.trayState.Connected {
			return errors.New("cursor or tray update was lost")
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsDirtyFramesApplyInOrderAndInvalidateUnion(t *testing.T) {
	m := NewManager(Callbacks{}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := m.OpenWindow(WindowSpec{WindowID: 1, Width: 40, Height: 40, IsPopup: true}); err != nil {
		t.Fatal(err)
	}
	validateRect := user32.NewProc("ValidateRect")
	getUpdateRect := user32.NewProc("GetUpdateRect")
	if err := m.submit(func() error {
		w := m.open[1]
		width, height := w.client.width(), w.client.height()
		base := protocol.FramePacket{
			WindowID: 1, Width: uint32(width), Height: uint32(height), ScaleMilli: 1000,
			Format: protocol.FrameFormatBGRA32, Payload: make([]byte, width*height*4),
		}
		patch := func(x, y uint32, shade byte) error {
			img := image.NewGray(image.Rect(0, 0, 2, 1))
			copy(img.Pix, []byte{shade, shade})
			var payload bytes.Buffer
			if err := jpeg.Encode(&payload, img, nil); err != nil {
				return err
			}
			frame := base
			frame.Format, frame.Payload = protocol.FrameFormatDirtyJPEG, payload.Bytes()
			frame.DirtyX, frame.DirtyY, frame.DirtyW, frame.DirtyH = x, y, 2, 1
			return m.PushFrame(frame)
		}
		if err := patch(0, 0, 200); err != nil {
			return err
		}
		if err := m.PushFrame(base); err != nil {
			return err
		}
		m.dispatch()
		if !bytes.Equal(w.frame.pixels, base.Payload) {
			return errors.New("new full frame retained an older patch")
		}
		if ok, _, err := validateRect.Call(w.hwnd, 0); ok == 0 {
			return err
		}
		if err := errors.Join(patch(2, 3, 80), patch(3, 3, 160), patch(8, 1, 120)); err != nil {
			return err
		}
		m.dispatch()
		var update winRect
		ok, _, _ := getUpdateRect.Call(w.hwnd, uintptr(unsafe.Pointer(&update)), 0)
		if want := (winRect{left: 2, top: 1, right: 10, bottom: 4}); ok == 0 || update != want {
			return fmt.Errorf("dirty update = %+v, want %+v", update, want)
		}
		for _, p := range [][3]int{{2, 3, 80}, {3, 3, 160}, {4, 3, 160}, {8, 1, 120}, {9, 1, 120}, {5, 3, 0}} {
			if got := w.frame.pixels[(p[1]*width+p[0])*4]; got != byte(p[2]) {
				return fmt.Errorf("pixel (%d,%d) = %d, want %d", p[0], p[1], got, p[2])
			}
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsFirstWindowVisibleAfterHiddenStartup(t *testing.T) {
	const childEnv = "REIMS_TEST_HIDDEN_STARTUP_CHILD"
	if os.Getenv(childEnv) != "1" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe, "-test.run=^TestWindowsFirstWindowVisibleAfterHiddenStartup$")
		cmd.Env = append(os.Environ(), childEnv+"=1")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hidden-startup subprocess: %v\n%s", err, output)
		}
		return
	}

	m := NewManager(Callbacks{}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	spec := WindowSpec{WindowID: 1, Title: "Coherence hidden startup test", Width: 260, Height: 180}
	if err := m.OpenWindow(spec); err != nil {
		t.Fatal(err)
	}
	if err := m.submit(func() error {
		if visible, _, _ := isWindowVisible.Call(m.open[spec.WindowID].hwnd); visible == 0 {
			return errors.New("first window is hidden after OpenWindow")
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsAppUserModelIDAndDWM(t *testing.T) {
	m := NewManager(Callbacks{}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	spec := WindowSpec{
		WindowID: 1, Title: "Coherence appearance test", Width: 260, Height: 180,
		BundleID: "com.example.First", Borderless: true,
	}
	if err := m.OpenWindow(spec); err != nil {
		t.Fatal(err)
	}
	clearVariant := ole32.NewProc("PropVariantClear")
	checkID := func(want string) {
		t.Helper()
		if err := m.submit(func() error {
			store, err := windowPropertyStore(m.open[spec.WindowID].hwnd)
			if err != nil {
				return err
			}
			defer store.release()
			var value propVariant
			hr, _, _ := syscall.SyscallN(store.vtable.getValue, uintptr(unsafe.Pointer(store)),
				uintptr(unsafe.Pointer(&appUserModelIDKey)), uintptr(unsafe.Pointer(&value)))
			if int32(hr) < 0 {
				return fmt.Errorf("get AppUserModelID: HRESULT %#08x", uint32(hr))
			}
			defer clearVariant.Call(uintptr(unsafe.Pointer(&value)))
			if want == "" && value.kind == 0 {
				return nil
			}
			if value.kind != vtLPWSTR {
				return fmt.Errorf("unexpected AppUserModelID variant type %d", value.kind)
			}
			for i, wantUnit := range syscall.StringToUTF16(want) {
				got := *(*uint16)(unsafe.Add(unsafe.Pointer(value.text), i*2))
				if got != wantUnit {
					return fmt.Errorf("AppUserModelID UTF-16 unit %d = %#x, want %#x (%q)", i, got, wantUnit, want)
				}
			}
			return nil
		}, false); err != nil {
			t.Fatal(err)
		}
	}
	checkID("ReimsCoherence.com.example.First")
	spec.BundleID = "com.example.Second"
	if err := m.UpdateWindow(spec); err != nil {
		t.Fatal(err)
	}
	checkID("ReimsCoherence.com.example.Second")
	if err := m.submit(func() error {
		w := m.open[spec.WindowID]
		for _, tc := range []struct {
			command   uintptr
			maximized bool
		}{{3, true}, {9, false}} { // SW_MAXIMIZE and SW_RESTORE
			showWindow.Call(w.hwnd, tc.command)
			if w.dwmMaximized != tc.maximized {
				return fmt.Errorf("DWM maximized = %t, want %t", w.dwmMaximized, tc.maximized)
			}
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	spec.Borderless = false
	if err := m.UpdateWindow(spec); err != nil {
		t.Fatal(err)
	}
	if err := m.submit(func() error {
		m.open[spec.WindowID].setAppUserModelID("")
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	checkID("")
}

func TestWindowsWinToCmdHookLifecycle(t *testing.T) {
	var events []protocol.KeyEvent
	m := NewManager(Callbacks{OnKey: func(ev protocol.KeyEvent) { events = append(events, ev) }}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	spec := WindowSpec{WindowID: 1, Title: "Coherence Win to Cmd test", Width: 260, Height: 180, WinToCmd: true}
	if err := m.OpenWindow(spec); err != nil {
		t.Fatal(err)
	}
	if err := m.submit(func() error {
		if m.keyboardHook == 0 {
			return errors.New("keyboard hook not installed")
		}
		w := m.open[spec.WindowID]
		w.mappedWinKey(physicalKey{vk: vkLeftWin}, true)
		w.mappedWinKey(physicalKey{vk: vkRightWin}, true)
		w.message(wmKillFocus, 0, 0)
		if m.winOwner != nil || m.winDown != [2]physicalKey{} {
			return errors.New("Win keys stayed pressed after focus loss")
		}
		w.mappedWinKey(physicalKey{vk: vkLeftWin}, true)
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	m.SetPreferences(protocol.Preferences{})
	callbacksDrained := make(chan []protocol.KeyEvent, 1)
	if err := m.submit(func() error {
		if m.keyboardHook != 0 || m.winOwner != nil || m.winDown != [2]physicalKey{} {
			return errors.New("keyboard hook or Win key state left after disabling Win to Cmd")
		}
		m.notify(func() { callbacksDrained <- slices.Clone(events) })
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	var got []protocol.KeyEvent
	select {
	case got = <-callbacksDrained:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for key callbacks")
	}
	wantKinds := []string{"down", "down", "up", "up", "down", "up"}
	wantKeys := []uint32{vkLeftWin, vkRightWin, vkLeftWin, vkRightWin, vkLeftWin, vkLeftWin}
	if len(got) != len(wantKinds) {
		t.Fatalf("key events = %+v", got)
	}
	for i, ev := range got {
		if ev.Kind != wantKinds[i] || ev.VKCode != wantKeys[i] {
			t.Fatalf("key event %d = %+v", i, ev)
		}
	}
	if !slices.Contains(got[2].Modifiers, "cmd") || slices.Contains(got[3].Modifiers, "cmd") || slices.Contains(got[5].Modifiers, "cmd") {
		t.Fatalf("unexpected Cmd modifiers after release: %+v", got)
	}
}

func TestWindowsWindowIcons(t *testing.T) {
	m := NewManager(Callbacks{}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	spec := WindowSpec{
		WindowID: 1, Title: "Coherence icon test", Width: 260, Height: 180,
		IconPNGBase64: base64.StdEncoding.EncodeToString(testIconPNG(t, 48, 48, 255)),
	}
	if err := m.OpenWindow(spec); err != nil {
		t.Fatal(err)
	}
	readIcons := func() [2]uintptr {
		t.Helper()
		var icons [2]uintptr
		if err := m.submit(func() error {
			w := m.open[spec.WindowID]
			icons[0], _, _ = sendMessage.Call(w.hwnd, wmGetIcon, iconBig, 0)
			icons[1], _, _ = sendMessage.Call(w.hwnd, wmGetIcon, iconSmall, 0)
			if icons != [2]uintptr{w.bigIcon, w.smallIcon} {
				return fmt.Errorf("WM_GETICON returned %v, owned handles are [%#x %#x]", icons, w.bigIcon, w.smallIcon)
			}
			return nil
		}, false); err != nil {
			t.Fatal(err)
		}
		return icons
	}
	first := readIcons()
	if first[0] == 0 || first[1] == 0 || first[0] == first[1] {
		t.Fatalf("expected distinct Win32 icon handles, got %v", first)
	}
	spec.Title = "Renamed"
	if err := m.UpdateWindow(spec); err != nil {
		t.Fatal(err)
	}
	if got := readIcons(); got != first {
		t.Fatalf("title update changed icons from %v to %v", first, got)
	}
	replacement := base64.StdEncoding.EncodeToString(testIconPNG(t, 48, 48, 0))
	spec.IconPNGBase64 = replacement
	if err := m.UpdateWindow(spec); err != nil {
		t.Fatal(err)
	}
	second := readIcons()
	if second[0] == 0 || second[1] == 0 || second[0] == first[0] || second[1] == first[1] {
		t.Fatalf("expected replacement icons, got %v after %v", second, first)
	}
	spec.IconPNGBase64 = ""
	if err := m.UpdateWindow(spec); err != nil {
		t.Fatal(err)
	}
	if got := readIcons(); got != [2]uintptr{} {
		t.Fatalf("expected cleared icons, got %v", got)
	}
	spec.IconPNGBase64 = replacement
	if err := m.UpdateWindow(spec); err != nil {
		t.Fatal(err)
	}
	if got := readIcons(); got[0] == 0 || got[1] == 0 {
		t.Fatalf("expected icons to be mounted before closing, got %v", got)
	}
	if err := m.CloseWindow(spec.WindowID); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsManagerLifecycle(t *testing.T) {
	type closedWindow struct {
		id        uint32
		pid       int32
		byUser    bool
		stillOpen bool
	}
	const count = 9
	closed := make(chan closedWindow, count)
	resized := make(chan [4]int, count)
	var mgr Manager
	mgr = NewManager(Callbacks{
		OnClose: func(id uint32, pid int32, byUser bool) {
			closed <- closedWindow{id, pid, byUser, mgr.HasWindow(id)}
		},
		OnResize: func(id uint32, pid int32, width, height int, target protocol.CaptureTarget) {
			if target != mgr.WindowCaptureTarget(id) {
				t.Errorf("unexpected resize target %+v", target)
			}
			resized <- [4]int{int(id), int(pid), width, height}
		},
	})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	m := mgr.(*windowsManager)
	frame := protocol.FramePacket{
		Width: 2, Height: 2, ScaleMilli: 2000, Format: protocol.FrameFormatBGRA32,
		Payload: bytes.Repeat([]byte{40, 80, 160, 255}, 4),
	}
	var wg sync.WaitGroup
	for id := uint32(1); id <= count; id++ {
		wg.Go(func() {
			spec := WindowSpec{
				WindowID: id, PID: int32(id) + 100, Title: "Coherence", Width: 260, Height: 180,
				X: int(id) * 15, Y: int(id) * 15, HasPosition: true, IsPopup: id%3 == 0,
				Borderless: id%3 == 2, InputMode: "host_ime",
			}
			if err := mgr.OpenWindow(spec); err != nil {
				t.Errorf("open %d: %v", id, err)
				return
			}
			f := frame
			f.WindowID = id
			if err := mgr.PushFrame(f); err != nil {
				t.Errorf("push %d: %v", id, err)
			}
			if !mgr.HasWindow(id) {
				t.Errorf("window %d is missing", id)
			}
			spec.Title = "Updated Coherence"
			spec.Width += 30
			if err := mgr.UpdateWindow(spec); err != nil {
				t.Errorf("update %d: %v", id, err)
			}
		})
	}
	wg.Wait()
	if ids := mgr.OpenWindowIDs(); !slices.Equal(ids, []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9}) {
		t.Fatalf("open windows = %v", ids)
	}

	handles := make([]uintptr, count+1)
	handles[0] = m.wake
	readTitle := user32.NewProc("GetWindowTextW")
	updateNative := user32.NewProc("UpdateWindow")
	if err := m.submit(func() error {
		for id, w := range m.open {
			handles[id] = w.hwnd
			wantStyle, wantEx := w.spec.styles()
			style, _, _ := getWindowLong.Call(w.hwnd, gwlStyle)
			ex, _, _ := getWindowLong.Call(w.hwnd, gwlExStyle)
			if uint32(style)&(wsPopup|wsOverlappedWindow|wsVisible) != uint32(wantStyle)|wsVisible ||
				ex&(wsExTopmost|wsExNoActivate|wsExToolWindow) != wantEx {
				return fmt.Errorf("window %d unexpected styles %#x / %#x", id, style, ex)
			}
			if w.client.width() != w.toPixels(290) || w.client.height() != w.toPixels(180) {
				return fmt.Errorf("window %d client size %dx%d at %d DPI", id, w.client.width(), w.client.height(), w.dpi)
			}
			target := mgr.WindowCaptureTarget(id)
			if target.TargetPixelWidth != w.client.width() || target.TargetPixelHeight != w.client.height() || target.TargetScaleMilli != (w.dpi*1000+48)/96 {
				return fmt.Errorf("window %d stale capture target %+v after guest resize", id, target)
			}
			title := make([]uint16, 32)
			length, _, err := readTitle.Call(w.hwnd, uintptr(unsafe.Pointer(&title[0])), uintptr(len(title)))
			if length != uintptr(len("Updated Coherence")) || title[0] != 'U' {
				return fmt.Errorf("window %d did not get its updated title: %v", id, err)
			}
			if w.frame.scaleMilli != 2000 || w.frame.width != 2 || !bytes.Equal(w.frame.pixels, frame.Payload) {
				return fmt.Errorf("window %d cached unexpected frame %+v", id, w.frame)
			}
			if ok, _, err := updateNative.Call(w.hwnd); ok == 0 {
				return fmt.Errorf("paint window %d: %w", id, err)
			}
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}

	mgr.SetPreferences(protocol.Preferences{WindowStyle: "borderless", InputMode: "passthrough", CtrlToCmd: true})
	if err := m.submit(func() error {
		for id, w := range m.open {
			style, _, _ := getWindowLong.Call(w.hwnd, gwlStyle)
			if !w.spec.Borderless || w.spec.InputMode != "passthrough" || !w.spec.CtrlToCmd || style&wsPopup == 0 {
				return fmt.Errorf("window %d did not switch preferences", id)
			}
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	mgr.SetPreferences(protocol.Preferences{WindowStyle: "native", InputMode: "host_ime"})
	if err := m.submit(func() error {
		w := m.open[1]
		for range 2 {
			if err := w.placeClient(false, true, false, false, w.toPixels(310), w.toPixels(190), false); err != nil {
				return err
			}
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-resized:
		if ev != [4]int{1, 101, 310, 190} {
			t.Fatalf("unexpected resize callback %v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for resize callback")
	}
	if ok, _, err := postMessage.Call(handles[1], wmClose, 0, 0); ok == 0 {
		t.Fatalf("post user close: %v", err)
	}
	for id := uint32(2); id < count; id++ {
		wg.Go(func() {
			if err := mgr.CloseWindow(id); err != nil {
				t.Errorf("close %d: %v", id, err)
			}
		})
	}
	wg.Wait()

	checkClosed := func(n int, wantUserClose bool) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for range n {
			select {
			case ev := <-closed:
				if ev.pid != int32(ev.id)+100 || ev.byUser != (ev.id == 1 && wantUserClose) || ev.stillOpen {
					t.Errorf("unexpected close callback %+v", ev)
				}
			case <-deadline:
				t.Fatal("timed out waiting for close callbacks")
			}
		}
	}
	checkClosed(count-1, true)
	if ids := mgr.OpenWindowIDs(); !slices.Equal(ids, []uint32{count}) {
		t.Fatalf("remaining windows = %v", ids)
	}
	for range 3 {
		wg.Go(func() {
			if err := mgr.Close(); err != nil {
				t.Errorf("manager close: %v", err)
			}
		})
	}
	wg.Wait()
	checkClosed(1, false)
	select {
	case ev := <-resized:
		t.Errorf("duplicate resize callback %v", ev)
	default:
	}
	select {
	case <-m.done:
	default:
		t.Fatal("UI loop is still running")
	}
	isWindow := user32.NewProc("IsWindow")
	for _, hwnd := range handles {
		if exists, _, _ := isWindow.Call(hwnd); exists != 0 {
			t.Errorf("window %#x survived shutdown", hwnd)
		}
	}
	if err := mgr.OpenWindow(WindowSpec{WindowID: 99, Width: 200, Height: 150}); !errors.Is(err, errClosed) {
		t.Errorf("OpenWindow after Close = %v", err)
	}
}

func TestWindowsNativeFrameScale(t *testing.T) {
	clicks := make(chan protocol.MouseEvent, 1)
	m := NewManager(Callbacks{OnMouse: func(event protocol.MouseEvent) {
		if event.Kind == "down" {
			clicks <- event
		}
	}}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	spec := WindowSpec{WindowID: 1, Width: 877, Height: 409, Borderless: true}
	if err := m.OpenWindow(spec); err != nil {
		t.Fatal(err)
	}
	onUI := func(run func(*nativeWindow) error) {
		t.Helper()
		if err := m.submit(func() error { return run(m.open[1]) }, false); err != nil {
			t.Fatal(err)
		}
	}
	changeDPI := func(dpi, width, height int) {
		t.Helper()
		onUI(func(w *nativeWindow) error {
			rect := winRect{right: int32(width), bottom: int32(height)}
			sendMessage.Call(w.hwnd, wmDPIChanged, uintptr(dpi|dpi<<16), uintptr(unsafe.Pointer(&rect)))
			return nil
		})
	}
	push := func(width, height, scale uint32) {
		t.Helper()
		if err := m.PushFrame(protocol.FramePacket{WindowID: 1, Width: width, Height: height, ScaleMilli: scale,
			Format: protocol.FrameFormatBGRA32, Payload: make([]byte, width*height*4)}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(width, height, scale int) {
		t.Helper()
		onUI(func(w *nativeWindow) error {
			want := protocol.CaptureTarget{TargetScaleMilli: scale, TargetPixelWidth: width, TargetPixelHeight: height}
			if got := m.WindowCaptureTarget(1); got != want || w.client.width() != width || w.client.height() != height {
				return fmt.Errorf("client %+v, capture target %+v, want %+v", w.client, got, want)
			}
			if w.toLogical(width) != spec.Width || w.toLogical(height) != spec.Height {
				return fmt.Errorf("changed guest dimensions to %d × %d", w.toLogical(width), w.toLogical(height))
			}
			return nil
		})
	}
	// Resizable windows are capped at the desktop's maximum tracking size.
	// Keep the recorded pixel dimensions even on small CI desktops.
	onUI(func(w *nativeWindow) error {
		style, _, _ := getWindowLong.Call(w.hwnd, gwlStyle)
		return w.setStyle(gwlStyle, style&^wsThickFrame)
	})
	changeDPI(144, 1316, 614)
	check(1316, 614, 1500)
	push(877, 408, 1000)
	check(1316, 614, 1500)
	push(877, 409, 1000)
	check(877, 409, 1500)
	m.SetPreferences(protocol.Preferences{WindowStyle: "borderless", AllowUpscaling: true})
	check(1316, 614, 1500)
	m.SetPreferences(protocol.Preferences{WindowStyle: "borderless"})
	check(877, 409, 1500)
	onUI(func(w *nativeWindow) error {
		if err := w.placeClient(false, true, false, false, 977, 449, false); err != nil {
			return err
		}
		if x, y, width, height := w.frameRect(); x != 50 || y != 20 || width != 877 || height != 409 {
			return fmt.Errorf("centered frame (%d, %d) %dx%d", x, y, width, height)
		}
		if w.inFrame(winPoint{x: 49, y: 20}) || !w.inFrame(winPoint{x: 50, y: 20}) {
			return errors.New("incorrect hit testing at native frame edge")
		}
		popup := WindowSpec{OffsetX: 12, OffsetY: 27}
		x, y, err := popup.screenPosition(w)
		if err != nil {
			return err
		}
		var origin winPoint
		if ok, _, err := clientToScreen.Call(w.hwnd, uintptr(unsafe.Pointer(&origin))); ok == 0 {
			return err
		}
		if x-int(origin.x) != 62 || y-int(origin.y) != 47 {
			return fmt.Errorf("popup origin (%d, %d) relative to %+v", x, y, origin)
		}
		if err := w.placeClient(false, true, false, false, 877, 409, false); err != nil {
			return err
		}
		w.emitMouse(winPoint{x: 876, y: 408}, "down", "left", 1, 0, 0)
		return nil
	})
	select {
	case click := <-clicks:
		if click.X != 876 || click.Y != 408 {
			t.Fatalf("native click at (%g, %g)", click.X, click.Y)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("missing click")
	}
	changeDPI(192, 1169, 545)
	check(877, 409, 2000)
	push(1754, 818, 2000)
	check(1754, 818, 2000)
	changeDPI(144, 1316, 614)
	push(1316, 614, 1501)
	check(1316, 614, 1500)
	push(895, 425, 1000)
	check(1316, 614, 1500)
	spec.Width, spec.Height = 895, 425
	if err := m.UpdateWindow(spec); err != nil {
		t.Fatal(err)
	}
	check(895, 425, 1500)

	// Terminal on macOS 26: the visible capture is smaller than the 175% client.
	spec.Width, spec.Height = 877, 499
	if err := m.UpdateWindow(spec); err != nil {
		t.Fatal(err)
	}
	changeDPI(168, 1535, 873)
	push(1521, 866, 1734)
	check(1535, 873, 1750)
	onUI(func(w *nativeWindow) error {
		x, y, width, height := w.frameRect()
		if x != 7 || y != 3 || width != 1521 || height != 866 {
			return fmt.Errorf("fractional frame (%d, %d) %dx%d, want (7, 3) 1521x866", x, y, width, height)
		}
		if w.inFrame(winPoint{x: 6, y: 3}) || w.inFrame(winPoint{x: 7, y: 869}) || !w.inFrame(winPoint{x: 1527, y: 868}) {
			return errors.New("fractional frame hit test does not match the displayed pixels")
		}
		var origin winPoint
		if ok, _, err := clientToScreen.Call(w.hwnd, uintptr(unsafe.Pointer(&origin))); ok == 0 {
			return err
		}
		popup := WindowSpec{OffsetX: 800, OffsetY: 450}
		px, py, err := popup.screenPosition(w)
		if err != nil {
			return err
		}
		if px-int(origin.x) != 7+1387 || py-int(origin.y) != 3+781 {
			return fmt.Errorf("fractional popup origin (%d, %d) relative to %+v", px, py, origin)
		}
		w.emitMouse(winPoint{x: 1527, y: 868}, "down", "left", 1, 0, 0)
		return nil
	})
	select {
	case click := <-clicks:
		if math.Abs(click.X-1520.0*877/1521) > 1e-6 || math.Abs(click.Y-865.0*499/866) > 1e-6 {
			t.Fatalf("fractional click at (%g, %g)", click.X, click.Y)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("missing fractional click")
	}
	m.SetPreferences(protocol.Preferences{WindowStyle: "borderless", AllowUpscaling: true})
	onUI(func(w *nativeWindow) error {
		if _, _, width, height := w.frameRect(); width != 1533 || height != 873 {
			return fmt.Errorf("explicit enlargement = %dx%d", width, height)
		}
		return nil
	})
}

func TestWindowsCaptureTargetKeepsPhysicalResize(t *testing.T) {
	type resize struct {
		width, height int
		target        protocol.CaptureTarget
	}
	changes := make(chan resize, 4)
	clicks := make(chan protocol.MouseEvent, 1)
	m := NewManager(Callbacks{
		OnMouse: func(event protocol.MouseEvent) {
			if event.Kind == "down" {
				clicks <- event
			}
		},
		OnResize: func(_ uint32, _ int32, width, height int, target protocol.CaptureTarget) {
			changes <- resize{width, height, target}
		},
	}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	spec := WindowSpec{WindowID: 1, Width: 240, Height: 160, Borderless: true}
	if err := m.OpenWindow(spec); err != nil {
		t.Fatal(err)
	}
	checkResize := func(pixels int) {
		t.Helper()
		want := resize{241, 160, protocol.CaptureTarget{TargetScaleMilli: 2000, TargetPixelWidth: pixels, TargetPixelHeight: 320}}
		select {
		case got := <-changes:
			if got != want || m.WindowCaptureTarget(1) != want.target {
				t.Fatalf("resize = %+v, cached = %+v, want %+v", got, m.WindowCaptureTarget(1), want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("missing resize to %d pixels", pixels)
		}
	}
	if err := m.submit(func() error {
		w := m.open[1]
		initial := m.WindowCaptureTarget(1)
		if initial.TargetPixelWidth != w.client.width() || initial.TargetPixelHeight != w.client.height() || initial.TargetScaleMilli != (w.dpi*1000+48)/96 {
			return fmt.Errorf("initial target = %+v", initial)
		}
		suggested := winRect{left: 20, top: 20, right: 501, bottom: 340}
		sendMessage.Call(w.hwnd, wmDPIChanged, 192|192<<16, uintptr(unsafe.Pointer(&suggested)))
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	checkResize(481)
	spec.Width = 241
	if err := m.UpdateWindow(spec); err != nil {
		t.Fatal(err)
	}
	if got := m.WindowCaptureTarget(1); got.TargetPixelWidth != 481 {
		t.Fatalf("guest echo changed the physical width to %d", got.TargetPixelWidth)
	}
	if err := m.PushFrame(protocol.FramePacket{WindowID: 1, Width: 481, Height: 320, ScaleMilli: 1996,
		Format: protocol.FrameFormatBGRA32, Payload: make([]byte, 481*320*4)}); err != nil {
		t.Fatal(err)
	}
	if err := m.submit(func() error {
		w := m.open[1]
		if w.frame.width != 481 {
			return fmt.Errorf("frame width = %d", w.frame.width)
		}
		w.emitMouse(winPoint{x: 240, y: 319}, "down", "left", 1, 0, 0)
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	select {
	case click := <-clicks:
		if math.Abs(click.X-240.0*241/481) > 1e-6 || click.Y != 159.5 {
			t.Fatalf("odd-width click at (%g, %g)", click.X, click.Y)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("missing click")
	}
	if err := m.submit(func() error {
		return m.open[1].placeClient(false, true, false, false, 482, 320, false)
	}, false); err != nil {
		t.Fatal(err)
	}
	checkResize(482)
}

func TestClampRectToWorkArea(t *testing.T) {
	work := winRect{left: -1000, top: 40, right: 0, bottom: 740}
	for _, tc := range []struct {
		name                              string
		work                              winRect
		x, y, width, height, wantX, wantY int
	}{
		{"right edge", work, -40, 200, 200, 150, -200, 200},
		{"bottom edge", work, -400, 700, 200, 150, -400, 590},
		{"left and top edges", work, -1200, 0, 200, 150, -1000, 40},
		{"oversized", work, -600, 500, 1001, 701, -1000, 40},
		{"exact fit", work, -600, 500, 1000, 700, -1000, 40},
		{"fits", work, -600, 500, 200, 150, -600, 500},
		{"empty work area", winRect{bottom: 740}, -600, 500, 200, 150, -600, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x, y := clampRectToWorkArea(tc.x, tc.y, tc.width, tc.height, tc.work)
			if x != tc.wantX || y != tc.wantY {
				t.Fatalf("position = (%d, %d), want (%d, %d)", x, y, tc.wantX, tc.wantY)
			}
		})
	}
}

func TestWindowsInitialPositionUsesWorkArea(t *testing.T) {
	work := monitorWorkAreaAt(0, 0, 0)
	if work.width() <= 0 || work.height() <= 0 {
		t.Fatalf("invalid work area: %+v", work)
	}
	m := NewManager(Callbacks{}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	spec := WindowSpec{
		WindowID: 1, HasPosition: true, X: int(work.right) - 1, Y: int(work.bottom) - 1,
		Width: 250, Height: 180,
	}
	if err := m.OpenWindow(spec); err != nil {
		t.Fatal(err)
	}
	if err := m.submit(func() error {
		w := m.open[spec.WindowID]
		var rect winRect
		if ok, _, err := getWindowRect.Call(w.hwnd, uintptr(unsafe.Pointer(&rect))); ok == 0 {
			return err
		}
		if rect.right != work.right || rect.bottom != work.bottom || rect.left < work.left || rect.top < work.top {
			return fmt.Errorf("window bounds %+v do not fit the bottom right of work area %+v", rect, work)
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsBoundsAfterSizeMove(t *testing.T) {
	type changedBounds struct {
		id                  uint32
		pid                 int32
		x, y, width, height int
	}
	changes := make(chan changedBounds, 2)
	m := NewManager(Callbacks{
		OnBoundsChanged: func(id uint32, pid int32, x, y, width, height int) {
			changes <- changedBounds{id, pid, x, y, width, height}
		},
	}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := m.OpenWindow(WindowSpec{WindowID: 1, PID: 42, Width: 240, Height: 160, Borderless: true}); err != nil {
		t.Fatal(err)
	}
	if err := m.OpenWindow(WindowSpec{WindowID: 2, PID: 42, Width: 120, Height: 90, IsPopup: true, OwnerWindowID: 1}); err != nil {
		t.Fatal(err)
	}
	drained := make(chan struct{})
	if err := m.submit(func() error {
		w := m.open[1]
		if ok, _, err := setWindowPos.Call(w.hwnd, 0, 70, 100, 0, 0, swpNoSize|swpNoZOrder|swpNoActivate); ok == 0 {
			return fmt.Errorf("move window for bounds test: %w", err)
		}
		w.updating = true
		sendMessage.Call(w.hwnd, wmExitSizeMove, 0, 0)
		w.updating = false
		sendMessage.Call(w.hwnd, wmExitSizeMove, 0, 0)
		sendMessage.Call(m.open[2].hwnd, wmExitSizeMove, 0, 0)
		m.notify(func() { close(drained) })
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	x, y, width, height, ok := m.WindowBounds(1)
	if !ok || x != 70 || y != 100 || width != 240 || height != 160 {
		t.Fatalf("bounds = %d, %d, %d, %d, %t", x, y, width, height, ok)
	}
	if _, _, _, _, ok := m.WindowBounds(2); ok {
		t.Fatal("returned popup bounds")
	}
	select {
	case <-drained:
	case <-time.After(5 * time.Second):
		t.Fatal("bounds callbacks did not drain")
	}
	if len(changes) != 1 {
		t.Fatalf("bounds callback count = %d, want 1", len(changes))
	}
	if got, want := <-changes, (changedBounds{1, 42, x, y, width, height}); got != want {
		t.Fatalf("bounds callback = %+v, want %+v", got, want)
	}
}

func TestWindowsGuestPositionUpdatesKeepNormalWindowInPlace(t *testing.T) {
	m := NewManager(Callbacks{}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	work := monitorWorkAreaAt(0, 0, 0)
	spec := WindowSpec{WindowID: 1, Width: 100, Height: 100, HasPosition: true, X: int(work.left) + 30, Y: int(work.top) + 30}
	if err := m.OpenWindow(spec); err != nil {
		t.Fatal(err)
	}
	var before, after winRect
	if err := m.submit(func() error {
		hwnd := m.open[spec.WindowID].hwnd
		if ok, _, err := setWindowPos.Call(hwnd, 0, uintptr(spec.X+50), uintptr(spec.Y+50), 0, 0, swpNoSize|swpNoZOrder|swpNoActivate); ok == 0 {
			return err
		}
		if ok, _, err := getWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&before))); ok == 0 {
			return err
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	spec.X += 100
	spec.Y += 100
	if err := m.UpdateWindow(spec); err != nil {
		t.Fatal(err)
	}
	if err := m.submit(func() error {
		if ok, _, err := getWindowRect.Call(m.open[spec.WindowID].hwnd, uintptr(unsafe.Pointer(&after))); ok == 0 {
			return err
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("guest update moved normal window from %+v to %+v", before, after)
	}
}

func TestWindowsPaintFrameRect(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	createDC := gdi32.NewProc("CreateCompatibleDC")
	deleteDC := gdi32.NewProc("DeleteDC")
	createDIB := gdi32.NewProc("CreateDIBSection")
	selectObject := gdi32.NewProc("SelectObject")
	flush := gdi32.NewProc("GdiFlush")
	dc, _, err := createDC.Call(0)
	if dc == 0 {
		t.Fatal(err)
	}
	defer deleteDC.Call(dc)
	const width, height = 12, 10
	header := winBitmapHeader{size: uint32(unsafe.Sizeof(winBitmapHeader{})), width: width, height: -height, planes: 1, bits: 32}
	var bits unsafe.Pointer
	handle, _, err := createDIB.Call(dc, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if handle == 0 {
		t.Fatal(err)
	}
	defer deleteObject.Call(handle)
	previous, _, err := selectObject.Call(dc, handle)
	if previous == 0 || previous == ^uintptr(0) {
		t.Fatal(err)
	}
	defer selectObject.Call(dc, previous)
	surface := unsafe.Slice((*byte)(bits), width*height*4)
	frame := bitmap{width: 8, height: 6, pixels: make([]byte, 8*6*4)}
	for y := range frame.height {
		for x := range frame.width {
			copy(frame.pixels[(y*frame.width+x)*4:], []byte{byte(x * 17), byte(y * 23), byte(x + y*frame.width), 255})
		}
	}
	dst := winRect{left: 2, top: 1, right: 10, bottom: 7}
	for _, update := range []winRect{
		{0, 0, 5, 4}, {8, 5, 12, 10}, {4, 3, 7, 5}, {2, 3, 10, 5}, dst, {0, 7, 12, 10},
	} {
		for i := range surface {
			surface[i] = 0xcc
		}
		if err := paintFrameRect(dc, frame, dst, update); err != nil {
			t.Fatalf("paint %+v: %v", update, err)
		}
		if ok, _, err := flush.Call(); ok == 0 {
			t.Fatal(err)
		}
		for y := range int32(height) {
			for x := range int32(width) {
				want := [3]byte{0xcc, 0xcc, 0xcc}
				if x >= dst.left && x < dst.right && y >= dst.top && y < dst.bottom &&
					x >= update.left && x < update.right && y >= update.top && y < update.bottom {
					want = [3]byte(frame.pixels[(int(y-dst.top)*frame.width+int(x-dst.left))*4:])
				}
				if got := [3]byte(surface[(y*width+x)*4:]); got != want {
					t.Fatalf("update %+v pixel (%d,%d) = %v, want %v", update, x, y, got, want)
				}
			}
		}
	}
}

func TestWindowsPopupCapturedWithOwner(t *testing.T) {
	m := NewManager(Callbacks{}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	owner := WindowSpec{WindowID: 1, PID: 42, Width: 1102, Height: 699}
	popup := WindowSpec{WindowID: 2, PID: 42, Width: 140, Height: 211, IsPopup: true, OwnerWindowID: 1, OffsetX: 250, OffsetY: 120}
	for _, spec := range []WindowSpec{owner, popup} {
		if err := m.OpenWindow(spec); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool) {
		t.Helper()
		if err := m.submit(func() error {
			w := m.open[2]
			if visible, _, _ := isWindowVisible.Call(w.hwnd); (visible != 0) != want {
				return fmt.Errorf("popup visible = %v, want %v", visible != 0, want)
			}
			return nil
		}, false); err != nil {
			t.Error(err)
		}
	}
	push := func(width, height, scale uint32) {
		t.Helper()
		if err := m.PushFrame(protocol.FramePacket{WindowID: 2, Width: width, Height: height, ScaleMilli: scale,
			Format: protocol.FrameFormatBGRA32, Payload: make([]byte, width*height*4)}); err != nil {
			t.Fatal(err)
		}
	}
	check(false)
	// Terminal on macOS 26 sends the entire owner including the menu at 0.223x.
	push(245, 156, 223)
	check(false)
	if err := m.submit(func() error {
		showWindow.Call(m.open[1].hwnd, 6) // SW_MINIMIZE
		showWindow.Call(m.open[1].hwnd, 9) // SW_RESTORE
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	check(false)
	push(245, 369, 1750)
	check(true)
	push(245, 156, 223)
	check(false)
	push(70, 106, 500)
	check(true)
}

func TestWindowsOwnedPopups(t *testing.T) {
	m := NewManager(Callbacks{}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	open := func(spec WindowSpec) {
		t.Helper()
		spec.PID, spec.Width, spec.Height, spec.HasPosition = 42, 250, 180, true
		if err := m.OpenWindow(spec); err != nil {
			t.Fatal(err)
		}
		if spec.IsPopup {
			if err := m.PushFrame(protocol.FramePacket{WindowID: spec.WindowID, Width: 250, Height: 180, ScaleMilli: 1000,
				Format: protocol.FrameFormatBGRA32, Payload: make([]byte, 250*180*4)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	open(WindowSpec{WindowID: 1, X: 120, Y: 120})
	open(WindowSpec{WindowID: 2, X: 460, Y: 120})
	popupSpec := WindowSpec{WindowID: 3, IsPopup: true, OwnerWindowID: 1, OffsetX: -13, OffsetY: 21, X: 12, Y: 13}
	open(popupSpec)
	open(WindowSpec{WindowID: 4, IsPopup: true, OwnerWindowID: 2, OffsetX: 10, OffsetY: 20})
	open(WindowSpec{WindowID: 5, IsPopup: true, OwnerWindowID: 99, X: 44, Y: 55})

	getWindow := user32.NewProc("GetWindow")
	isVisible := user32.NewProc("IsWindowVisible")
	isWindow := user32.NewProc("IsWindow")
	var handles [7]uintptr
	if err := m.submit(func() error {
		for id, w := range m.open {
			handles[id] = w.hwnd
		}
		check := func(id uint32, owner *nativeWindow, visible bool) error {
			popup := m.open[id]
			var hwnd uintptr
			x, y := popup.spec.X, popup.spec.Y
			if owner != nil {
				hwnd = owner.hwnd
				var origin winPoint
				if ok, _, err := clientToScreen.Call(hwnd, uintptr(unsafe.Pointer(&origin))); ok == 0 {
					return err
				}
				x = int(origin.x) + int(math.Round(float64(popup.spec.OffsetX)*float64(owner.dpi)/96))
				y = int(origin.y) + int(math.Round(float64(popup.spec.OffsetY)*float64(owner.dpi)/96))
			}
			gotOwner, _, _ := getWindow.Call(popup.hwnd, 4) // GW_OWNER
			if gotOwner != hwnd {
				return fmt.Errorf("popup %d owner = %#x, want %#x", id, gotOwner, hwnd)
			}
			if owner != nil {
				below := popup.hwnd
				for below != 0 && below != owner.hwnd {
					below, _, _ = getWindow.Call(below, 2) // GW_HWNDNEXT
				}
				if below == 0 {
					return fmt.Errorf("popup %d is below its owner", id)
				}
			}
			if got, _, _ := isVisible.Call(popup.hwnd); (got != 0) != visible {
				return fmt.Errorf("popup %d visibility = %v, want %v", id, got != 0, visible)
			}
			if visible {
				var rect winRect
				if ok, _, err := getWindowRect.Call(popup.hwnd, uintptr(unsafe.Pointer(&rect))); ok == 0 {
					return err
				}
				x, y = clampRectToWorkArea(x, y, rect.width(), rect.height(), monitorWorkAreaAt(x, y, hwnd))
				if int(rect.left) != x || int(rect.top) != y {
					return fmt.Errorf("popup %d position = (%d, %d), want (%d, %d)", id, rect.left, rect.top, x, y)
				}
			}
			return nil
		}
		first, second := m.open[1], m.open[2]
		if err := errors.Join(check(3, first, true), check(4, second, true), check(5, nil, true)); err != nil {
			return err
		}
		actualDPI := first.dpi
		first.dpi = 144 // Exercise 150% offset scaling on a single-monitor test machine.
		if ok, _, err := setWindowPos.Call(first.hwnd, 0, 180, 190, 0, 0, swpNoZOrder|swpNoActivate|swpNoSize); ok == 0 {
			return err
		}
		if err := errors.Join(check(3, first, true), check(4, second, true)); err != nil {
			return err
		}
		first.dpi = actualDPI
		if ok, _, err := setWindowPos.Call(first.hwnd, 0, 0, 0, 325, 238, swpNoZOrder|swpNoActivate|swpNoMove); ok == 0 {
			return err
		}
		if err := check(3, first, true); err != nil {
			return err
		}
		showWindow.Call(first.hwnd, 6) // SW_MINIMIZE
		if err := errors.Join(check(3, first, false), check(4, second, true)); err != nil {
			return err
		}
		if err := m.create(WindowSpec{WindowID: 6, IsPopup: true, OwnerWindowID: 1, OffsetX: 7, OffsetY: -10, Width: 200, Height: 150}); err != nil {
			return err
		}
		handles[6] = m.open[6].hwnd
		if err := m.open[6].presentFrames(pendingFrame{full: bitmap{
			width: 200, height: 150, scaleMilli: 1000, pixels: make([]byte, 200*150*4),
		}}); err != nil {
			return err
		}
		if err := check(6, first, false); err != nil {
			return err
		}
		showWindow.Call(first.hwnd, 9) // SW_RESTORE
		if err := errors.Join(check(3, first, true), check(6, first, true)); err != nil {
			return err
		}
		popup := m.open[3]
		spec := popup.spec
		work := monitorWorkAreaAt(0, 0, first.hwnd)
		spec.OffsetX, spec.OffsetY = work.width(), work.height()
		if err := popup.update(spec); err != nil {
			return err
		}
		if err := check(3, first, true); err != nil {
			return err
		}
		spec.OwnerWindowID = 2
		if err := popup.update(spec); err != nil {
			return err
		}
		if err := check(3, second, true); err != nil {
			return err
		}
		spec.OwnerWindowID = 1
		if err := popup.update(spec); err != nil {
			return err
		}
		return check(3, first, true)
	}, false); err != nil {
		t.Fatal(err)
	}
	if err := m.CloseWindow(1); err != nil {
		t.Fatal(err)
	}
	if ids := m.OpenWindowIDs(); !slices.Equal(ids, []uint32{2, 4, 5}) {
		t.Errorf("windows after closing first owner = %v", ids)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	for _, hwnd := range handles[1:] {
		if exists, _, _ := isWindow.Call(hwnd); exists != 0 {
			t.Errorf("window %#x survived shutdown", hwnd)
		}
	}
}

func TestWindowsBorderlessClicksAndPhysicalKeys(t *testing.T) {
	keys := make(chan protocol.KeyEvent, 24)
	mouse := make(chan protocol.MouseEvent, 8)
	m := NewManager(Callbacks{
		OnKey: func(ev protocol.KeyEvent) { keys <- ev },
		OnMouse: func(ev protocol.MouseEvent) {
			if ev.Kind == "down" || ev.Kind == "up" {
				mouse <- ev
			}
		},
	}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := m.OpenWindow(WindowSpec{WindowID: 1, Width: 250, Height: 180, X: 100, Y: 100,
		HasPosition: true, Borderless: true, CtrlToCmd: true, InputMode: "passthrough"}); err != nil {
		t.Fatal(err)
	}
	pack := func(pt winPoint) uintptr { return uintptr(uint16(pt.x)) | uintptr(uint16(pt.y))<<16 }
	physical := []struct {
		message, vk, wantVK, scan uint32
		extended                  bool
	}{
		{wmKeyDown, 0x0d, 0x0d, 0x1c, false},
		{wmKeyDown, 0x0d, 0x0d, 0x1c, true},
		{wmKeyDown, 0x74, 0x74, 0x3f, false},
		{wmKeyDown, 0x10, 0xa0, 0x2a, false},
		{wmKeyDown, 0x10, 0xa1, 0x36, false},
		{wmKeyDown, 0x11, 0xa2, 0x1d, false},
		{wmKeyDown, 0x11, 0xa3, 0x1d, true},
		{wmSysKeyDown, 0x12, 0xa4, 0x38, false},
		{wmSysKeyDown, 0x12, 0xa5, 0x38, true},
	}
	var wantKeys []protocol.KeyEvent
	setKeyboardState := user32.NewProc("SetKeyboardState")
	if err := m.submit(func() (err error) {
		var saved, state [256]byte
		if ok, _, callErr := getKeyboardState.Call(uintptr(unsafe.Pointer(&saved))); ok == 0 {
			return callErr
		}
		defer func() {
			if ok, _, callErr := setKeyboardState.Call(uintptr(unsafe.Pointer(&saved))); ok == 0 {
				err = errors.Join(err, callErr)
			}
		}()
		state[0x11], state[0xa2] = 0x80, 0x80
		if ok, _, callErr := setKeyboardState.Call(uintptr(unsafe.Pointer(&state))); ok == 0 {
			return callErr
		}
		w := m.open[1]
		for _, tc := range []struct {
			client winPoint
			hit    uintptr
		}{
			{winPoint{20, 10}, htClient},
			{winPoint{2, 20}, htLeft},
		} {
			client := tc.client
			screen := client
			if ok, _, err := clientToScreen.Call(w.hwnd, uintptr(unsafe.Pointer(&screen))); ok == 0 {
				return err
			}
			if hit, _, _ := sendMessage.Call(w.hwnd, wmNCHitTest, 0, pack(screen)); hit != tc.hit {
				return fmt.Errorf("point %+v returned hit code %d, want %d", client, hit, tc.hit)
			}
			sendMessage.Call(w.hwnd, wmLeftDown, 1, pack(client))
			sendMessage.Call(w.hwnd, wmLeftUp, 0, pack(client))
		}
		sendMessage.Call(w.hwnd, wmKeyDown, 'C', 0x2e<<16)
		sendMessage.Call(w.hwnd, wmKeyUp, 'C', 0x2e<<16)
		wantKeys = append(wantKeys,
			protocol.KeyEvent{WindowID: 1, VKCode: 'C', ScanCode: 0x2e, Kind: "down", Modifiers: []string{"cmd"}},
			protocol.KeyEvent{WindowID: 1, VKCode: 'C', ScanCode: 0x2e, Kind: "up", Modifiers: []string{"cmd"}})
		for _, kind := range []string{"down", "up"} {
			for _, key := range physical {
				message, param := key.message, uintptr(key.scan)<<16
				if kind == "up" {
					message++
				}
				if key.extended {
					param |= 1 << 24
				}
				sendMessage.Call(w.hwnd, uintptr(message), uintptr(key.vk), param)
				mods := []string{"ctrl"}
				if key.vk == 0x0d {
					mods = []string{"cmd"}
				}
				wantKeys = append(wantKeys, protocol.KeyEvent{WindowID: 1, VKCode: key.wantVK,
					Kind: kind, ScanCode: key.scan, Extended: key.extended, Modifiers: mods})
			}
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for _, want := range wantKeys {
		select {
		case got := <-keys:
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("key = %+v, want %+v", got, want)
			}
		case <-deadline:
			t.Fatalf("missing key callback %+v", want)
		}
	}
	for _, pt := range []winPoint{{20, 10}, {2, 20}} {
		for _, kind := range []string{"down", "up"} {
			select {
			case got := <-mouse:
				if got.WindowID != 1 || got.Kind != kind || got.Button != "left" ||
					!slices.Equal(got.Modifiers, []string{"ctrl"}) || got.X <= 0 || got.Y <= 0 {
					t.Fatalf("point %+v click = %+v", pt, got)
				}
			case <-deadline:
				t.Fatalf("missing %s callback for %+v", kind, pt)
			}
		}
	}
}

func TestWindowsAltGrTranslation(t *testing.T) {
	text := make(chan string, 4)
	keys := make(chan protocol.KeyEvent, 4)
	m := NewManager(Callbacks{
		OnText: func(ev protocol.TextEvent) { text <- ev.Text },
		OnKey:  func(ev protocol.KeyEvent) { keys <- ev },
	}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := m.OpenWindow(WindowSpec{WindowID: 1, Width: 250, Height: 180, InputMode: "host_ime", CtrlToCmd: true}); err != nil {
		t.Fatal(err)
	}
	loadLayout := user32.NewProc("LoadKeyboardLayoutW")
	unloadLayout := user32.NewProc("UnloadKeyboardLayout")
	activateLayout := user32.NewProc("ActivateKeyboardLayout")
	getLayout := user32.NewProc("GetKeyboardLayout")
	getLayouts := user32.NewProc("GetKeyboardLayoutList")
	setKeyboardState := user32.NewProc("SetKeyboardState")
	var saved [256]byte
	var oldLayout, addedLayout uintptr
	if err := m.submit(func() error {
		oldLayout, _, _ = getLayout.Call(0)
		if ok, _, err := getKeyboardState.Call(uintptr(unsafe.Pointer(&saved))); ok == 0 {
			return err
		}
		count, _, err := getLayouts.Call(0, 0)
		if count == 0 {
			return fmt.Errorf("list keyboard layouts: %w", err)
		}
		layouts := make([]uintptr, count)
		if n, _, err := getLayouts.Call(count, uintptr(unsafe.Pointer(&layouts[0]))); n == 0 {
			return fmt.Errorf("read keyboard layouts: %w", err)
		}
		layout, _, err := loadLayout.Call(uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("00000407"))), 0x80) // KLF_NOTELLSHELL
		if layout == 0 {
			return fmt.Errorf("load German layout: %w", err)
		}
		if !slices.Contains(layouts, layout) {
			addedLayout = layout
		}
		t.Cleanup(func() {
			if err := m.submit(func() error {
				var err error
				if prev, _, callErr := activateLayout.Call(oldLayout, 0); prev == 0 {
					err = fmt.Errorf("restore keyboard layout: %w", callErr)
				}
				if ok, _, callErr := setKeyboardState.Call(uintptr(unsafe.Pointer(&saved))); ok == 0 {
					err = errors.Join(err, fmt.Errorf("restore keyboard state: %w", callErr))
				}
				if addedLayout != 0 {
					if ok, _, callErr := unloadLayout.Call(addedLayout); ok == 0 {
						err = errors.Join(err, fmt.Errorf("unload German layout: %w", callErr))
					}
				}
				return err
			}, false); err != nil {
				t.Error(err)
			}
		})
		if prev, _, err := activateLayout.Call(layout, 0); prev == 0 {
			return fmt.Errorf("activate German layout: %w", err)
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	if err := m.submit(func() error {
		var state [256]byte
		state[0x11], state[0xa2], state[0x12], state[0xa5] = 0x80, 0x80, 0x80, 0x80
		if ok, _, err := setKeyboardState.Call(uintptr(unsafe.Pointer(&state))); ok == 0 {
			return fmt.Errorf("set AltGr state: %w", err)
		}
		hwnd := m.open[1].hwnd
		for _, evt := range [][3]uintptr{
			{wmKeyDown, 'Q', 0x10<<16 | 1}, {wmKeyUp, 'Q', 0x10<<16 | 1<<31 | 1},
			{wmKeyDown, 0x70, 0x3b<<16 | 1}, {wmKeyUp, 0x70, 0x3b<<16 | 1<<31 | 1},
		} {
			if ok, _, err := postMessage.Call(hwnd, evt[0], evt[1], evt[2]); ok == 0 {
				return fmt.Errorf("post AltGr test event: %w", err)
			}
		}
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for _, kind := range []string{"down", "up"} {
		select {
		case got := <-keys:
			if got.Kind != kind || got.VKCode != 0x70 || !slices.Equal(got.Modifiers, []string{"ctrl", "alt"}) {
				t.Fatalf("AltGr non-text key = %+v", got)
			}
		case <-deadline:
			t.Fatalf("missing AltGr non-text key %s", kind)
		}
	}
	select {
	case got := <-text:
		if got != "@" {
			t.Fatalf("AltGr+Q = %q, want @", got)
		}
	case <-deadline:
		t.Fatal("AltGr+Q did not produce text")
	}
}

func TestWindowsCallbackQueue(t *testing.T) {
	m := &windowsManager{callbackCond: sync.NewCond(&sync.Mutex{})}
	const first, second = 1, 2
	var got []string
	add := func(windowID uint32, kind callbackKind, name string) {
		m.enqueueCallback(callbackEntry{windowID: windowID, kind: kind, run: func() { got = append(got, name) }})
	}
	add(first, callbackMouseMove, "old move")
	add(first, callbackMouseMove, "latest move")
	add(second, callbackMouseMove, "other window")
	add(first, callbackResize, "old size")
	add(first, callbackResize, "latest size")
	add(first, callbackCritical, "mouse down")
	add(first, callbackResize, "size after click")
	m.callbacksEnded = true
	m.runCallbacks()
	want := []string{"latest move", "other window", "latest size", "mouse down", "size after click"}
	if !slices.Equal(got, want) {
		t.Fatalf("delivered callbacks = %v, want %v", got, want)
	}

	got = nil
	for range maxPendingCallbacks {
		add(first, callbackMouseMove, "move")
		add(first, callbackResize, "size")
	}
	for _, name := range []string{"key down", "mouse down", "focus", "mouse up", "key up", "close"} {
		add(first, callbackCritical, name)
	}
	if count := len(m.callbackQueue); count != maxPendingCallbacks {
		t.Fatalf("backlogged callbacks = %d, want %d", count, maxPendingCallbacks)
	}
	m.runCallbacks()
	if want := []string{"key down", "mouse down", "focus", "mouse up", "key up", "close"}; !slices.Equal(got[len(got)-len(want):], want) {
		t.Fatalf("critical callback order after backlog = %v", got)
	}
	got = nil
	for range maxPendingCallbacks + 1 {
		add(first, callbackCritical, "key")
	}
	add(first, callbackMouseMove, "discarded move")
	m.runCallbacks()
	if len(got) != maxPendingCallbacks+1 || slices.Contains(got, "discarded move") {
		t.Fatalf("unexpected callbacks under critical-only load = %d", len(got))
	}
}

func TestWindowsScrollCallbacksAccumulateInOrder(t *testing.T) {
	var got []protocol.MouseEvent
	m := &windowsManager{
		cb:             Callbacks{OnMouse: func(ev protocol.MouseEvent) { got = append(got, ev) }},
		callbackCond:   sync.NewCond(&sync.Mutex{}),
		callbacksEnded: true,
	}
	scroll := func(ev protocol.MouseEvent) {
		m.enqueueCallback(callbackEntry{windowID: ev.WindowID, kind: callbackMouseScroll, mouse: ev})
	}
	first := protocol.MouseEvent{Kind: "scroll", WindowID: 1, X: 3, Y: 5, DeltaX: 120, DeltaY: -240}
	second := protocol.MouseEvent{Kind: "scroll", WindowID: 1, X: 7, Y: 9, DeltaX: -40, DeltaY: 120, Modifiers: []string{}}
	modified := protocol.MouseEvent{Kind: "scroll", WindowID: 1, DeltaY: 120, Modifiers: []string{"shift"}}
	otherWindow := protocol.MouseEvent{Kind: "scroll", WindowID: 2, DeltaY: -120, Modifiers: []string{"shift"}}
	click := protocol.MouseEvent{Kind: "down", WindowID: 2}
	move := protocol.MouseEvent{Kind: "move", WindowID: 2}
	scroll(first)
	scroll(second)
	scroll(modified)
	scroll(otherWindow)
	m.notify(func() { m.cb.OnMouse(click) })
	scroll(otherWindow)
	m.enqueueCallback(callbackEntry{windowID: move.WindowID, kind: callbackMouseMove, run: func() { m.cb.OnMouse(move) }})
	scroll(otherWindow)
	if count := len(m.callbackQueue); count != 7 {
		t.Fatalf("queued callbacks = %d, want 7", count)
	}
	m.runCallbacks()
	merged := protocol.MouseEvent{Kind: "scroll", WindowID: 1, X: 7, Y: 9, DeltaX: 80, DeltaY: -120}
	want := []protocol.MouseEvent{merged, modified, otherWindow, click, otherWindow, move, otherWindow}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("delivered callbacks = %+v, want %+v", got, want)
	}

	got = nil
	for range maxPendingCallbacks - 1 {
		m.notify(func() {})
	}
	scroll(otherWindow)
	m.enqueueCallback(callbackEntry{windowID: move.WindowID, kind: callbackMouseMove, run: func() { m.cb.OnMouse(move) }})
	scroll(otherWindow)
	m.runCallbacks()
	if want := []protocol.MouseEvent{otherWindow, otherWindow}; !reflect.DeepEqual(got, want) {
		t.Fatalf("scrolls under queue pressure = %+v, want %+v", got, want)
	}
}

func TestWindowsInputMessages(t *testing.T) {
	type inputEvent struct {
		mouse protocol.MouseEvent
		key   protocol.KeyEvent
		text  protocol.TextEvent
	}
	events := make(chan inputEvent, 32)
	m := NewManager(Callbacks{
		OnMouse: func(ev protocol.MouseEvent) {
			if ev.Kind != "move" {
				events <- inputEvent{mouse: ev}
			}
		},
		OnKey:  func(ev protocol.KeyEvent) { events <- inputEvent{key: ev} },
		OnText: func(ev protocol.TextEvent) { events <- inputEvent{text: ev} },
	}).(*windowsManager)
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	spec := WindowSpec{WindowID: 42, PID: 123, Title: "Coherence Input", Width: 240, Height: 180, X: 30, Y: 30, IsPopup: true, InputMode: "host_ime"}
	if err := m.OpenWindow(spec); err != nil {
		t.Fatal(err)
	}
	target := m.WindowCaptureTarget(42)
	frame := protocol.FramePacket{
		WindowID: 42, Width: uint32(target.TargetPixelWidth), Height: uint32(target.TargetPixelHeight),
		ScaleMilli: uint32(target.TargetScaleMilli), Format: protocol.FrameFormatBGRA32,
		Payload: make([]byte, target.TargetPixelWidth*target.TargetPixelHeight*4),
	}
	if err := m.PushFrame(frame); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	expect := func(want inputEvent) {
		t.Helper()
		select {
		case ev := <-events:
			if !reflect.DeepEqual(ev, want) {
				t.Fatalf("received %#v, want %#v", ev, want)
			}
		case <-deadline:
			t.Fatalf("no callback for %#v", want)
		}
	}
	sendMessage := user32.NewProc("SendMessageW")
	if err := m.submit(func() error {
		w := m.open[42]
		ma, _, _ := sendMessage.Call(w.hwnd, wmMouseActivate, 0, 0)
		if ma != 3 {
			return fmt.Errorf("popup returned mouse activation code %d", ma)
		}
		sendMessage.Call(w.hwnd, wmLeftDouble, 0, 0)
		sendMessage.Call(w.hwnd, wmLeftUp, 0, 0)
		sendMessage.Call(w.hwnd, wmChar, '你', 0)
		sendMessage.Call(w.hwnd, wmIMEChar, '好', 0)
		sendMessage.Call(w.hwnd, wmKeyDown, 0x70, 0) // F1
		sendMessage.Call(w.hwnd, wmKeyUp, 0x70, 0)
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	expect(inputEvent{mouse: protocol.MouseEvent{WindowID: 42, PID: 123, Kind: "down", Button: "left", ClickCount: 2}})
	expect(inputEvent{mouse: protocol.MouseEvent{WindowID: 42, PID: 123, Kind: "up", Button: "left", ClickCount: 2}})
	expect(inputEvent{text: protocol.TextEvent{WindowID: 42, PID: 123, Text: "你"}})
	expect(inputEvent{text: protocol.TextEvent{WindowID: 42, PID: 123, Text: "好"}})
	expect(inputEvent{key: protocol.KeyEvent{WindowID: 42, PID: 123, Kind: "down", VKCode: 0x70}})
	expect(inputEvent{key: protocol.KeyEvent{WindowID: 42, PID: 123, Kind: "up", VKCode: 0x70}})

	spec.InputMode = "passthrough"
	if err := m.UpdateWindow(spec); err != nil {
		t.Fatal(err)
	}
	if err := m.submit(func() error {
		hwnd := m.open[42].hwnd
		sendMessage.Call(hwnd, wmKeyDown, 'A', 0)
		sendMessage.Call(hwnd, wmChar, 'a', 0)
		sendMessage.Call(hwnd, wmKeyUp, 'A', 0)
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	expect(inputEvent{key: protocol.KeyEvent{WindowID: 42, PID: 123, Kind: "down", VKCode: 'A'}})
	expect(inputEvent{key: protocol.KeyEvent{WindowID: 42, PID: 123, Kind: "up", VKCode: 'A'}})
}
