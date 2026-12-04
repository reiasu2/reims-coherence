package winhost

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image/png"
)

func encodePNGAsICO(pngData []byte) ([]byte, error) {
	config, err := png.DecodeConfig(bytes.NewReader(pngData))
	if err != nil {
		return nil, fmt.Errorf("read shortcut PNG: %w", err)
	}
	if config.Width < 1 || config.Width > 256 || config.Height < 1 || config.Height > 256 {
		return nil, fmt.Errorf("shortcut PNG dimensions must be 1–256 pixels, got %dx%d", config.Width, config.Height)
	}
	const headerSize = 22
	ico := make([]byte, headerSize+len(pngData))
	binary.LittleEndian.PutUint16(ico[2:4], 1)               // icon
	binary.LittleEndian.PutUint16(ico[4:6], 1)               // image count
	ico[6], ico[7] = byte(config.Width), byte(config.Height) // 256 is encoded as zero.
	binary.LittleEndian.PutUint16(ico[10:12], 1)             // color planes
	binary.LittleEndian.PutUint16(ico[12:14], 32)
	binary.LittleEndian.PutUint32(ico[14:18], uint32(len(pngData)))
	binary.LittleEndian.PutUint32(ico[18:22], headerSize)
	copy(ico[headerSize:], pngData)
	return ico, nil
}
