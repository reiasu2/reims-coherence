package winhost

import (
	"bytes"
	"compress/zlib"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

func TestDecodeFrame(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 1, 2))
	img.SetNRGBA(0, 0, color.NRGBA{R: 240, G: 30, B: 10, A: 255})
	img.SetNRGBA(0, 1, color.NRGBA{R: 20, G: 180, B: 200, A: 127})
	want := []byte{10, 30, 240, 255, 200, 180, 20, 127}
	var pngData, compressed bytes.Buffer
	if err := png.Encode(&pngData, img); err != nil {
		t.Fatal(err)
	}
	writer := zlib.NewWriter(&compressed)
	if _, err := writer.Write(want); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	// JPEG is lossy. Compare each pixel to the standard decoder's RGB output.
	var jpegData bytes.Buffer
	if err := jpeg.Encode(&jpegData, img, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	decodedJPEG, err := jpeg.Decode(bytes.NewReader(jpegData.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	var jpegBGRA []byte
	for y := 0; y < 2; y++ {
		r, g, b, _ := decodedJPEG.At(0, y).RGBA()
		jpegBGRA = append(jpegBGRA, byte(b>>8), byte(g>>8), byte(r>>8), 255)
	}
	for _, tc := range []struct {
		name          string
		format        uint32
		payload, want []byte
	}{
		{"PNG", protocol.FrameFormatPNG, pngData.Bytes(), want},
		{"BGRA", protocol.FrameFormatBGRA32, bytes.Clone(want), want},
		{"ZlibBGRA", protocol.FrameFormatZlibBGRA32, compressed.Bytes(), want},
		{"JPEG", protocol.FrameFormatJPEG, jpegData.Bytes(), jpegBGRA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := decodeFrame(protocol.FramePacket{
				WindowID: 42, Width: 1, Height: 2, ScaleMilli: 2000, Format: tc.format, Payload: tc.payload,
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.format == protocol.FrameFormatBGRA32 {
				tc.payload[0] = 0
			}
			if b.width != 1 || b.height != 2 || b.scaleMilli != 2000 || !bytes.Equal(b.pixels, tc.want) {
				t.Fatalf("decoded %+v, want 1x2 at scale 2000 with pixels %v", b, tc.want)
			}
		})
	}
	badChecksum := bytes.Clone(compressed.Bytes())
	badChecksum[len(badChecksum)-1] ^= 1
	for _, tc := range []struct {
		name                      string
		width, height, scale, fmt uint32
		payload                   []byte
	}{
		{"zero width", 0, 1, 1000, protocol.FrameFormatBGRA32, nil},
		{"size overflow", ^uint32(0) >> 1, ^uint32(0) >> 1, 1000, protocol.FrameFormatBGRA32, nil},
		{"zero scale", 1, 2, 0, protocol.FrameFormatBGRA32, want},
		{"unknown format", 1, 2, 1000, 23, want},
		{"short BGRA", 1, 2, 1000, protocol.FrameFormatBGRA32, want[:7]},
		{"long BGRA", 1, 1, 1000, protocol.FrameFormatBGRA32, want},
		{"bad zlib", 1, 2, 1000, protocol.FrameFormatZlibBGRA32, []byte{0}},
		{"zlib checksum", 1, 2, 1000, protocol.FrameFormatZlibBGRA32, badChecksum},
		{"short zlib", 1, 3, 1000, protocol.FrameFormatZlibBGRA32, compressed.Bytes()},
		{"long zlib", 1, 1, 1000, protocol.FrameFormatZlibBGRA32, compressed.Bytes()},
		{"bad PNG", 1, 2, 1000, protocol.FrameFormatPNG, []byte{0}},
		{"bad JPEG", 1, 2, 1000, protocol.FrameFormatJPEG, []byte{0}},
		{"mismatched dimensions", 2, 1, 1000, protocol.FrameFormatPNG, pngData.Bytes()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeFrame(protocol.FramePacket{Width: tc.width, Height: tc.height, ScaleMilli: tc.scale, Format: tc.fmt, Payload: tc.payload})
			if err == nil {
				t.Fatal("invalid frame was accepted")
			}
		})
	}
}

func TestClientToLogical(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		frame                  bitmap
		x, y, clientW, clientH int
		wantX, wantY           float64
	}{
		{"1x", bitmap{width: 800, height: 600, scaleMilli: 1000}, 200, 150, 800, 600, 200, 150},
		{"Retina", bitmap{width: 1600, height: 1200, scaleMilli: 2000}, 400, 300, 1600, 1200, 200, 150},
		{"Retina at 150% display DPI", bitmap{width: 1600, height: 1200, scaleMilli: 2000}, 300, 225, 1200, 900, 200, 150},
		{"resized window", bitmap{width: 1600, height: 1200, scaleMilli: 2000}, 100, 375, 400, 750, 200, 300},
		{"clamp", bitmap{width: 1600, height: 1200, scaleMilli: 2000}, -10, 810, 100, 800, 0, 600},
		{"empty client", bitmap{width: 800, height: 600, scaleMilli: 1000}, 200, 100, 0, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, h := tc.frame.logicalSize()
			x, y := clientToLogical(tc.x, tc.y, tc.clientW, tc.clientH, w, h)
			if x != tc.wantX || y != tc.wantY {
				t.Fatalf("got (%g,%g), want (%g,%g)", x, y, tc.wantX, tc.wantY)
			}
		})
	}
}
