package winhost

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

func TestCreateDesktopShortcut(t *testing.T) {
	desktop, dataDir := t.TempDir(), t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	png := shortcutPNG(t, 32, 32)
	path, err := CreateDesktopShortcut(desktop, exe, dataDir, "Sa:fari?", base64.StdEncoding.EncodeToString(png),
		protocol.ShortcutLaunch{BundleID: "com.apple.Safari", Path: "/Applications/Safari.app", Args: []string{"", "a b", "--option"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(desktop, "Safari (macOS).lnk"); path != want {
		t.Fatalf("shortcut path = %q, want %q", path, want)
	}
	link, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	header := []byte{0x4c, 0, 0, 0, 0x01, 0x14, 0x02, 0, 0, 0, 0, 0, 0xc0, 0, 0, 0, 0, 0, 0, 0x46}
	if !bytes.HasPrefix(link, header) {
		t.Fatal("COM did not produce a Shell Link header")
	}
	icons, err := filepath.Glob(filepath.Join(dataDir, "icons", "*.ico"))
	if err != nil || len(icons) != 1 {
		t.Fatalf("shortcut icons = %v, %v", icons, err)
	}
	icon, err := os.ReadFile(icons[0])
	if err != nil || !bytes.HasSuffix(icon, png) {
		t.Fatalf("shortcut icon is missing the PNG payload: %v", err)
	}
}
