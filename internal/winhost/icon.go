package winhost

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image/png"
	"strings"
)

func decodeIconPNG(encoded string) ([]byte, error) {
	if encoded == "" {
		return nil, nil
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, "data:image/png;base64,"))
	if err != nil {
		return nil, fmt.Errorf("decode icon base64: %w", err)
	}
	if len(data) > 1<<20 {
		return nil, fmt.Errorf("icon PNG is %d bytes, exceeds 1 MiB", len(data))
	}
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("read icon PNG: %w", err)
	}
	if config.Width < 1 || config.Width > 512 || config.Height < 1 || config.Height > 512 {
		return nil, fmt.Errorf("invalid icon PNG dimensions %dx%d", config.Width, config.Height)
	}
	return data, nil
}
