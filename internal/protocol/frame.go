package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	FrameFormatDirtyJPEG  uint32 = 5
	dirtyFrameHeaderBytes        = FrameHeaderBytes + 16

	MaxFrameDim    = 8192
	MaxFramePixels = 4096 * 2160
)

func (f FramePacket) ValidDirtyRect() bool {
	return f.DirtyW > 0 && f.DirtyH > 0 &&
		uint64(f.DirtyX)+uint64(f.DirtyW) <= uint64(f.Width) &&
		uint64(f.DirtyY)+uint64(f.DirtyH) <= uint64(f.Height)
}

// EncodeFrame returns nil when a dirty frame's rectangle is invalid.
func EncodeFrame(f FramePacket) []byte {
	headerBytes := FrameHeaderBytes
	if f.Format == FrameFormatDirtyJPEG {
		if !f.ValidDirtyRect() {
			return nil
		}
		headerBytes = dirtyFrameHeaderBytes
	}
	raw := make([]byte, headerBytes+len(f.Payload))
	copy(raw[:4], FrameMagic)
	binary.BigEndian.PutUint32(raw[4:8], f.WindowID)
	binary.BigEndian.PutUint32(raw[8:12], f.Width)
	binary.BigEndian.PutUint32(raw[12:16], f.Height)
	binary.BigEndian.PutUint32(raw[16:20], f.Format)
	binary.BigEndian.PutUint32(raw[20:24], f.ScaleMilli)
	binary.BigEndian.PutUint32(raw[24:28], f.Flags)
	if f.Format == FrameFormatDirtyJPEG {
		binary.BigEndian.PutUint32(raw[28:32], f.DirtyX)
		binary.BigEndian.PutUint32(raw[32:36], f.DirtyY)
		binary.BigEndian.PutUint32(raw[36:40], f.DirtyW)
		binary.BigEndian.PutUint32(raw[40:44], f.DirtyH)
	}
	copy(raw[headerBytes:], f.Payload)
	return raw
}

// DecodeFrame returns a payload backed by raw.
func DecodeFrame(raw []byte) (FramePacket, error) {
	if len(raw) < FrameHeaderBytes {
		return FramePacket{}, errors.New("incomplete RCFR header")
	}
	if string(raw[:4]) != FrameMagic {
		return FramePacket{}, errors.New("invalid RCFR magic")
	}
	f := FramePacket{
		WindowID:   binary.BigEndian.Uint32(raw[4:8]),
		Width:      binary.BigEndian.Uint32(raw[8:12]),
		Height:     binary.BigEndian.Uint32(raw[12:16]),
		Format:     binary.BigEndian.Uint32(raw[16:20]),
		ScaleMilli: binary.BigEndian.Uint32(raw[20:24]),
		Flags:      binary.BigEndian.Uint32(raw[24:28]),
	}
	if f.Width == 0 || f.Height == 0 || f.Width > MaxFrameDim || f.Height > MaxFrameDim ||
		f.Width*f.Height > MaxFramePixels {
		return FramePacket{}, fmt.Errorf("RCFR dimensions %dx%d exceed frame limits", f.Width, f.Height)
	}
	switch f.Format {
	case FrameFormatPNG, FrameFormatBGRA32, FrameFormatJPEG, FrameFormatZlibBGRA32:
		f.Payload = raw[FrameHeaderBytes:]
	case FrameFormatDirtyJPEG:
		if len(raw) < dirtyFrameHeaderBytes {
			return FramePacket{}, errors.New("incomplete RCFR dirty rectangle header")
		}
		f.DirtyX = binary.BigEndian.Uint32(raw[28:32])
		f.DirtyY = binary.BigEndian.Uint32(raw[32:36])
		f.DirtyW = binary.BigEndian.Uint32(raw[36:40])
		f.DirtyH = binary.BigEndian.Uint32(raw[40:44])
		if !f.ValidDirtyRect() {
			return FramePacket{}, errors.New("RCFR dirty rectangle outside frame bounds")
		}
		f.Payload = raw[dirtyFrameHeaderBytes:]
	default:
		return FramePacket{}, fmt.Errorf("unknown RCFR format %d", f.Format)
	}
	return f, nil
}
