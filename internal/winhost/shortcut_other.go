//go:build !windows

package winhost

import (
	"errors"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

func CreateDesktopShortcut(_, _, _, _, _ string, _ protocol.ShortcutLaunch) (string, error) {
	return "", errors.New("desktop shortcuts are available on Windows")
}

func ShowShortcutLaunchError() {}
