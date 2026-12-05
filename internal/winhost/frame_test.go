package winhost

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"runtime"
	"strings"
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
			if want := tc.format != protocol.FrameFormatJPEG; b.highQuality != want {
				t.Errorf("highQuality = %v, want %v", b.highQuality, want)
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
		{"mismatched JPEG dimensions", 2, 1, 1000, protocol.FrameFormatJPEG, jpegData.Bytes()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeFrame(protocol.FramePacket{Width: tc.width, Height: tc.height, ScaleMilli: tc.scale, Format: tc.fmt, Payload: tc.payload})
			if err == nil {
				t.Fatal("invalid frame was accepted")
			}
		})
	}
}

func TestDecodeFrameJPEGColorChannels(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 49, 19))
	draw.Draw(img, image.Rect(0, 0, 16, 19), image.NewUniform(color.RGBA{R: 255, A: 255}), image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(16, 0, 32, 19), image.NewUniform(color.RGBA{G: 255, A: 255}), image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(32, 0, 49, 19), image.NewUniform(color.RGBA{B: 255, A: 255}), image.Point{}, draw.Src)
	var payload bytes.Buffer
	if err := jpeg.Encode(&payload, img, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	reference, err := jpeg.Decode(bytes.NewReader(payload.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reference.(*image.YCbCr); !ok {
		t.Fatalf("reference JPEG decoded as %T, want *image.YCbCr", reference)
	}
	// These exact values exercise the Go fallback's chroma upsampling.
	b, err := decodeFrameWithImageDecoder(protocol.FramePacket{
		Width: 49, Height: 19, ScaleMilli: 1000, Format: protocol.FrameFormatJPEG, Payload: payload.Bytes(),
	}, func([]byte, int, int) ([]byte, bool, error) {
		return nil, false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for y := 0; y < b.height; y++ {
		for x := 0; x < b.width; x++ {
			r, g, blue, _ := reference.At(x, y).RGBA()
			want := [4]byte{byte(blue >> 8), byte(g >> 8), byte(r >> 8), 255}
			if got := [4]byte(b.pixels[(y*b.width+x)*4:]); got != want {
				t.Fatalf("pixel (%d,%d) = %v, want %v", x, y, got, want)
			}
		}
	}
	for i, x := range []int{8, 24, 40} {
		pixel := b.pixels[(9*b.width+x)*4:][:4]
		for channel := 0; channel < 3; channel++ {
			if (channel == 2-i && pixel[channel] < 250) || (channel != 2-i && pixel[channel] > 5) {
				t.Errorf("color band %d has BGRA %v", i, pixel)
				break
			}
		}
	}
}

func TestDecodeFramePNGWithWIC(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 1, 2))
	img.SetNRGBA(0, 0, color.NRGBA{R: 240, G: 30, B: 10, A: 255})
	img.SetNRGBA(0, 1, color.NRGBA{R: 20, G: 180, B: 200, A: 127})
	var payload bytes.Buffer
	if err := png.Encode(&payload, img); err != nil {
		t.Fatal(err)
	}
	native, available, err := decodeImageWithWIC(payload.Bytes(), 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := runtime.GOOS == "windows" && runtime.GOARCH != "arm64"; available != want {
		t.Fatalf("WIC available = %v, want %v", available, want)
	}
	if !available {
		return
	}
	if want := []byte{10, 30, 240, 255, 200, 180, 20, 127}; !bytes.Equal(native, want) {
		t.Errorf("WIC PNG pixels = %v, want %v", native, want)
	}
	if _, _, err := decodeImageWithWIC(payload.Bytes(), 2, 1); err == nil || !strings.Contains(err.Error(), "do not match frame") {
		t.Errorf("WIC PNG size mismatch: %v", err)
	}
}

func TestDecodeFrameJPEGWithWIC(t *testing.T) {
	const width, height = 65, 33
	img := image.NewYCbCr(image.Rect(0, 0, width, height), image.YCbCrSubsampleRatio420)
	for y := range height {
		for x := range width {
			img.Y[img.YOffset(x, y)] = byte(60 + x + y*2)
		}
	}
	// Constant chroma isolates IDCT rounding from chroma upsampling.
	for i := range img.Cb {
		img.Cb[i], img.Cr[i] = 108, 153
	}
	var payload bytes.Buffer
	if err := jpeg.Encode(&payload, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	frame := protocol.FramePacket{
		Width: width, Height: height, ScaleMilli: 2000, Format: protocol.FrameFormatJPEG, Payload: payload.Bytes(),
	}
	native, available, err := decodeImageWithWIC(frame.Payload, width, height)
	if err != nil {
		t.Fatal(err)
	}
	if want := runtime.GOOS == "windows" && runtime.GOARCH != "arm64"; available != want {
		t.Fatalf("WIC available = %v, want %v", available, want)
	}
	reference, err := jpeg.Decode(bytes.NewReader(frame.Payload))
	if err != nil {
		t.Fatal(err)
	}
	want := decodedBGRA(reference, width, height)
	if available {
		if len(native) != len(want) {
			t.Fatalf("WIC decoded %d bytes, want %d", len(native), len(want))
		}
		for i, channel := range native {
			diff := int(channel) - int(want[i])
			if i%4 == 3 && diff != 0 || diff < -3 || diff > 3 {
				t.Fatalf("pixel %d channel %d = %d, want %d", i/4, i%4, channel, want[i])
			}
		}
		if _, _, err := decodeImageWithWIC(frame.Payload, width+1, height); err == nil || !strings.Contains(err.Error(), "do not match frame") {
			t.Errorf("WIC size mismatch: %v", err)
		}
		if _, _, err := decodeImageWithWIC(frame.Payload[:2], width, height); err == nil {
			t.Error("WIC accepted a truncated JPEG header")
		}
		want = native
	}
	for i := range 8 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			for range 16 {
				got, err := decodeFrame(frame)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got.pixels, want) {
					t.Fatal("decoded pixels differ from the selected decoder")
				}
			}
		})
	}
}

func TestDecodeDirtyJPEGAndApplyPatch(t *testing.T) {
	img := image.NewGray(image.Rect(0, 0, 2, 2))
	copy(img.Pix, []byte{30, 90, 150, 220})
	var payload bytes.Buffer
	if err := jpeg.Encode(&payload, img, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	frame := protocol.FramePacket{
		Width: 5, Height: 4, ScaleMilli: 1000, Format: protocol.FrameFormatDirtyJPEG,
		DirtyX: 2, DirtyY: 1, DirtyW: 2, DirtyH: 2, Payload: payload.Bytes(),
	}
	var native bool
	patch, err := decodeFrameWithImageDecoder(frame, func(data []byte, width, height int) ([]byte, bool, error) {
		if width != 2 || height != 2 {
			t.Fatalf("WIC dimensions = %dx%d, want 2x2", width, height)
		}
		pixels, available, err := decodeImageWithWIC(data, width, height)
		native = available && err == nil
		return pixels, available, err
	})
	if err != nil {
		t.Fatal(err)
	}
	defer recyclePixels(patch.pixels)
	if want := runtime.GOOS == "windows" && runtime.GOARCH != "arm64"; native != want {
		t.Fatalf("dirty JPEG used WIC = %v, want %v", native, want)
	}
	if !patch.isDirty || patch.highQuality || patch.width != 5 || patch.height != 4 ||
		patch.dirtyX != 2 || patch.dirtyY != 1 || patch.dirtyW != 2 || patch.dirtyH != 2 || len(patch.pixels) != 16 {
		t.Fatalf("decoded patch = %+v", patch)
	}
	fallback, err := decodeFrameWithImageDecoder(frame, func([]byte, int, int) ([]byte, bool, error) {
		return nil, true, errors.New("WIC decode failed")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer recyclePixels(fallback.pixels)
	for i, channel := range patch.pixels {
		if diff := int(channel) - int(fallback.pixels[i]); diff < -1 || diff > 1 || i%4 == 3 && diff != 0 {
			t.Fatalf("pixel %d channel %d = %d, Go JPEG decoder gives %d", i/4, i%4, channel, fallback.pixels[i])
		}
	}
	base := bitmap{width: 5, height: 4, pixels: bytes.Repeat([]byte{101}, 5*4*4)}
	want := bytes.Clone(base.pixels)
	copy(want[28:36], patch.pixels[:8])
	copy(want[48:56], patch.pixels[8:])
	if !applyDirtyPatch(&base, patch) || !bytes.Equal(base.pixels, want) {
		t.Fatalf("patched pixels = %v, want %v", base.pixels, want)
	}
	invalid := patch
	invalid.width++
	if applyDirtyPatch(&base, invalid) {
		t.Error("accepted a patch for a different canvas size")
	}
	invalid = patch
	invalid.dirtyX = base.width - 1
	if applyDirtyPatch(&base, invalid) || !bytes.Equal(base.pixels, want) {
		t.Error("out-of-bounds patch changed the canvas")
	}
	frame.DirtyW++
	if _, err := decodeFrame(frame); err == nil || !strings.Contains(err.Error(), "do not match frame") {
		t.Errorf("dirty JPEG dimension mismatch: %v", err)
	}
}

func TestDecodedYCbCrMatchesStandardColorConversion(t *testing.T) {
	for _, ratio := range []image.YCbCrSubsampleRatio{
		image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio444,
		image.YCbCrSubsampleRatio440,
	} {
		t.Run(ratio.String(), func(t *testing.T) {
			img := image.NewYCbCr(image.Rect(0, 0, 27, 19), ratio)
			for i := range img.Y {
				img.Y[i] = byte(i * 29)
			}
			for i := range img.Cb {
				img.Cb[i], img.Cr[i] = byte(i*47), byte(i*71+128)
			}
			for _, rect := range []image.Rectangle{
				img.Bounds(), image.Rect(1, 3, 25, 16), image.Rect(25, 17, 26, 18),
			} {
				cropped := img.SubImage(rect).(*image.YCbCr)
				pixels := decodedBGRA(cropped, rect.Dx(), rect.Dy())
				for y := range rect.Dy() {
					for x := range rect.Dx() {
						pixel := cropped.YCbCrAt(rect.Min.X+x, rect.Min.Y+y)
						r, g, b := color.YCbCrToRGB(pixel.Y, pixel.Cb, pixel.Cr)
						want := [4]byte{b, g, r, 255}
						if got := [4]byte(pixels[(y*rect.Dx()+x)*4:]); got != want {
							t.Fatalf("crop %v pixel (%d,%d) = %v, want %v", rect, x, y, got, want)
						}
					}
				}
			}
		})
	}
}

func TestDecodedPNGBGRAReusesPixels(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alpha byte
	}{
		{"RGBA", 255},
		{"NRGBA", 127},
	} {
		t.Run(tc.name, func(t *testing.T) {
			img := image.NewNRGBA(image.Rect(0, 0, 2, 1))
			img.SetNRGBA(0, 0, color.NRGBA{R: 240, G: 30, B: 10, A: tc.alpha})
			img.SetNRGBA(1, 0, color.NRGBA{R: 20, G: 30, B: 220, A: 255})
			var payload bytes.Buffer
			if err := png.Encode(&payload, img); err != nil {
				t.Fatal(err)
			}
			decoded, err := png.Decode(&payload)
			if err != nil {
				t.Fatal(err)
			}
			var original []byte
			switch decoded := decoded.(type) {
			case *image.RGBA:
				original = decoded.Pix
			case *image.NRGBA:
				original = decoded.Pix
			default:
				t.Fatalf("PNG decoded as %T, want a packed RGBA image", decoded)
			}
			pixels := decodedBGRA(decoded, 2, 1)
			if &pixels[0] != &original[0] {
				t.Fatal("conversion allocated a replacement pixel buffer")
			}
			if want := []byte{10, 30, 240, tc.alpha, 220, 30, 20, 255}; !bytes.Equal(pixels, want) {
				t.Fatalf("BGRA pixels = %v, want %v", pixels, want)
			}
		})
	}
}

func BenchmarkDecodeFrameImages(b *testing.B) {
	const width, height = 1920, 1080
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.NRGBA{R: 180, G: 90, B: 50, A: 255}), image.Point{}, draw.Src)
	for _, tc := range []struct {
		name   string
		format uint32
		encode func(*bytes.Buffer) error
	}{
		{"PNG", protocol.FrameFormatPNG, func(out *bytes.Buffer) error { return png.Encode(out, img) }},
		{"JPEG", protocol.FrameFormatJPEG, func(out *bytes.Buffer) error {
			return jpeg.Encode(out, img, &jpeg.Options{Quality: 86})
		}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var payload bytes.Buffer
			if err := tc.encode(&payload); err != nil {
				b.Fatal(err)
			}
			frame := protocol.FramePacket{Width: width, Height: height, ScaleMilli: 1000, Format: tc.format, Payload: payload.Bytes()}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := decodeFrame(frame); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkDecodeFrameHiDPI(b *testing.B) {
	const width, height = 2048, 1600
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.NRGBA{R: 180, G: 90, B: 50, A: 255}), image.Point{}, draw.Src)
	var payload bytes.Buffer
	if err := jpeg.Encode(&payload, img, &jpeg.Options{Quality: 86}); err != nil {
		b.Fatal(err)
	}
	frame := protocol.FramePacket{Width: width, Height: height, ScaleMilli: 2000, Format: protocol.FrameFormatJPEG, Payload: payload.Bytes()}
	b.Run("JPEG", func(b *testing.B) {
		for b.Loop() {
			if _, err := decodeFrame(frame); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("JPEGHeader", func(b *testing.B) {
		for b.Loop() {
			if _, err := jpeg.DecodeConfig(bytes.NewReader(frame.Payload)); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestDecodeFrameBudget(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	var pngData, jpegData bytes.Buffer
	if err := png.Encode(&pngData, img); err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(&jpegData, img, nil); err != nil {
		t.Fatal(err)
	}
	sof := bytes.Index(jpegData.Bytes(), []byte{0xff, 0xc0})
	if sof < 0 {
		t.Fatal("JPEG fixture has no frame header")
	}
	for _, tc := range []struct {
		name          string
		width, height uint32
	}{
		{"width", 8193, 1},
		{"height", 1, 8193},
		{"pixels", 4097, 2160},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, format := range []uint32{protocol.FrameFormatPNG, protocol.FrameFormatJPEG,
				protocol.FrameFormatBGRA32, protocol.FrameFormatZlibBGRA32} {
				_, err := decodeFrame(protocol.FramePacket{Format: format, Width: tc.width, Height: tc.height, ScaleMilli: 1000})
				if err == nil || !strings.Contains(err.Error(), "frame dimensions") {
					t.Errorf("format %d oversized packet: %v", format, err)
				}
			}
			pngHeader := bytes.Clone(pngData.Bytes())
			binary.BigEndian.PutUint32(pngHeader[16:], tc.width)
			binary.BigEndian.PutUint32(pngHeader[20:], tc.height)
			binary.BigEndian.PutUint32(pngHeader[29:], crc32.ChecksumIEEE(pngHeader[12:29]))
			jpegHeader := bytes.Clone(jpegData.Bytes())
			binary.BigEndian.PutUint16(jpegHeader[sof+5:], uint16(tc.height))
			binary.BigEndian.PutUint16(jpegHeader[sof+7:], uint16(tc.width))
			for format, payload := range map[uint32][]byte{protocol.FrameFormatPNG: pngHeader, protocol.FrameFormatJPEG: jpegHeader} {
				_, err := decodeFrame(protocol.FramePacket{Format: format, Width: 1, Height: 1, ScaleMilli: 1000, Payload: payload})
				if err == nil || !strings.Contains(err.Error(), "frame image: frame dimensions") {
					t.Errorf("format %d oversized image header: %v", format, err)
				}
			}
		})
	}
	for _, size := range [][2]uint64{{8192, 1}, {1, 8192}, {4096, 2160}} {
		if err := checkFrameDimensions(size[0], size[1]); err != nil {
			t.Errorf("valid frame size %v: %v", size, err)
		}
	}
}

func TestFitFrameRect(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		clientW, clientH, frameW, frameH int
		want                             [4]int
	}{
		{"same aspect ratio", 800, 600, 1600, 1200, [4]int{0, 0, 800, 600}},
		{"wide client", 1200, 600, 1600, 1200, [4]int{200, 0, 800, 600}},
		{"tall client", 800, 1000, 1600, 1200, [4]int{0, 200, 800, 600}},
		{"one extra pixel wide", 801, 600, 1600, 1200, [4]int{0, 0, 801, 600}},
		{"one extra pixel tall", 800, 601, 1600, 1200, [4]int{0, 0, 800, 601}},
		{"odd border width", 803, 600, 1600, 1200, [4]int{1, 0, 800, 600}},
		{"empty client", 0, 600, 1600, 1200, [4]int{}},
		{"empty frame", 800, 600, 0, 1200, [4]int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x, y, w, h := fitFrameRect(tc.clientW, tc.clientH, tc.frameW, tc.frameH)
			if got := [4]int{x, y, w, h}; got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestClientToLogical(t *testing.T) {
	retina := bitmap{width: 1600, height: 1200, scaleMilli: 2000}
	for _, tc := range []struct {
		name                   string
		frame                  bitmap
		x, y, clientW, clientH int
		wantX, wantY           float64
	}{
		{"1x", bitmap{width: 800, height: 600, scaleMilli: 1000}, 200, 150, 800, 600, 200, 150},
		{"Retina", retina, 400, 300, 1600, 1200, 200, 150},
		{"Retina at 150% display DPI", retina, 300, 225, 1200, 900, 200, 150},
		{"resized window", retina, 100, 375, 400, 750, 200, 300},
		{"wide top left", retina, 200, 0, 1200, 600, 0, 0},
		{"wide center", retina, 600, 300, 1200, 600, 400, 300},
		{"wide bottom right", retina, 1000, 600, 1200, 600, 800, 600},
		{"left border", retina, 100, 150, 1200, 600, 0, 150},
		{"right border", retina, 1100, 450, 1200, 600, 800, 450},
		{"tall top left", retina, 0, 200, 800, 1000, 0, 0},
		{"tall center", retina, 400, 500, 800, 1000, 400, 300},
		{"tall bottom right", retina, 800, 800, 800, 1000, 800, 600},
		{"top border", retina, 200, 100, 800, 1000, 200, 0},
		{"bottom border", retina, 600, 900, 800, 1000, 600, 600},
		{"outside client", retina, -10, 810, 100, 800, 0, 600},
		{"empty client", bitmap{width: 800, height: 600, scaleMilli: 1000}, 200, 100, 0, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, h := tc.frame.logicalSize()
			dstX, dstY, dstW, dstH := fitFrameRect(tc.clientW, tc.clientH, tc.frame.width, tc.frame.height)
			x, y := clientToLogical(tc.x, tc.y, dstX, dstY, dstW, dstH, w, h)
			if x != tc.wantX || y != tc.wantY {
				t.Fatalf("got (%g,%g), want (%g,%g)", x, y, tc.wantX, tc.wantY)
			}
		})
	}
}
