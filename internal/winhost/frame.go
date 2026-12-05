package winhost

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"slices"
	"sync"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

type bitmap struct {
	width, height                  int
	scaleMilli                     uint32
	pixels                         []byte
	highQuality, isDirty           bool
	dirtyX, dirtyY, dirtyW, dirtyH int
}

const (
	maxPooledPixelBuffers = 12
	maxPooledPixelBytes   = 128 << 20
)

var pixelPool = struct {
	sync.Mutex
	buffers [][]byte
	bytes   int
}{buffers: make([][]byte, 0, maxPooledPixelBuffers)}

func acquirePixels(size int) []byte {
	pixelPool.Lock()
	best := -1
	for i, pixels := range pixelPool.buffers {
		if cap(pixels) >= size && cap(pixels) <= 2*size &&
			(best < 0 || cap(pixels) < cap(pixelPool.buffers[best])) {
			best = i
		}
	}
	if best >= 0 {
		pixels := pixelPool.buffers[best]
		pixelPool.buffers = slices.Delete(pixelPool.buffers, best, best+1)
		pixelPool.bytes -= cap(pixels)
		pixelPool.Unlock()
		return pixels[:size]
	}
	pixelPool.Unlock()
	return make([]byte, size)
}

func recyclePixels(pixels []byte) {
	if cap(pixels) == 0 || cap(pixels) > maxPooledPixelBytes {
		return
	}
	pixelPool.Lock()
	for len(pixelPool.buffers) == maxPooledPixelBuffers || pixelPool.bytes+cap(pixels) > maxPooledPixelBytes {
		pixelPool.bytes -= cap(pixelPool.buffers[0])
		pixelPool.buffers = slices.Delete(pixelPool.buffers, 0, 1)
	}
	pixelPool.buffers = append(pixelPool.buffers, pixels)
	pixelPool.bytes += cap(pixels)
	pixelPool.Unlock()
}

func checkFrameDimensions(width, height uint64) error {
	if width == 0 || height == 0 || width > protocol.MaxFrameDim || height > protocol.MaxFrameDim || width*height > protocol.MaxFramePixels {
		return fmt.Errorf("frame dimensions %dx%d outside limits (%d per side, %d pixels)", width, height, protocol.MaxFrameDim, protocol.MaxFramePixels)
	}
	return nil
}

func decodeFrame(frame protocol.FramePacket) (bitmap, error) {
	return decodeFrameWithImageDecoder(frame, decodeImageWithWIC)
}

func decodeFrameWithImageDecoder(frame protocol.FramePacket, nativeDecode func([]byte, int, int) ([]byte, bool, error)) (bitmap, error) {
	if err := checkFrameDimensions(uint64(frame.Width), uint64(frame.Height)); err != nil {
		return bitmap{}, err
	}
	if frame.ScaleMilli == 0 {
		return bitmap{}, errors.New("invalid frame scale 0")
	}
	b := bitmap{
		width: int(frame.Width), height: int(frame.Height), scaleMilli: frame.ScaleMilli,
		highQuality: frame.Format != protocol.FrameFormatJPEG && frame.Format != protocol.FrameFormatDirtyJPEG,
		isDirty:     frame.Format == protocol.FrameFormatDirtyJPEG,
	}
	width, height := b.width, b.height
	if b.isDirty {
		if !frame.ValidDirtyRect() {
			return bitmap{}, errors.New("dirty rectangle outside frame bounds")
		}
		b.dirtyX, b.dirtyY = int(frame.DirtyX), int(frame.DirtyY)
		width, height = int(frame.DirtyW), int(frame.DirtyH)
		b.dirtyW, b.dirtyH = width, height
	}
	size := width * height * 4
	switch frame.Format {
	case protocol.FrameFormatBGRA32:
		if len(frame.Payload) != size {
			return bitmap{}, fmt.Errorf("BGRA frame has %d bytes, want %d", len(frame.Payload), size)
		}
		b.pixels = acquirePixels(size)
		copy(b.pixels, frame.Payload)
	case protocol.FrameFormatZlibBGRA32:
		reader, err := zlib.NewReader(bytes.NewReader(frame.Payload))
		if err != nil {
			return bitmap{}, fmt.Errorf("open zlib BGRA frame: %w", err)
		}
		pixels := acquirePixels(size)
		n, err := io.ReadFull(reader, pixels)
		if err == nil {
			// Read through the checksum and reject oversized output without allocating it.
			var extra [1]byte
			var more int
			more, err = io.ReadFull(reader, extra[:])
			n += more
		}
		closeErr := reader.Close()
		if closeErr != nil || err != nil && err != io.EOF && (err != io.ErrUnexpectedEOF || n >= size) {
			recyclePixels(pixels)
			return bitmap{}, fmt.Errorf("read zlib BGRA frame: %w", errors.Join(err, closeErr))
		}
		if n != size || err != io.EOF {
			recyclePixels(pixels)
			return bitmap{}, fmt.Errorf("zlib BGRA frame has %d decoded bytes, want %d", n, size)
		}
		b.pixels = pixels
	case protocol.FrameFormatPNG, protocol.FrameFormatJPEG, protocol.FrameFormatDirtyJPEG:
		decode, decodeConfig := png.Decode, png.DecodeConfig
		if frame.Format != protocol.FrameFormatPNG {
			decode, decodeConfig = jpeg.Decode, jpeg.DecodeConfig
		}
		// Validate the encoded dimensions before either decoder can allocate its image.
		reader := bytes.NewReader(frame.Payload)
		config, err := decodeConfig(reader)
		if err != nil {
			return bitmap{}, fmt.Errorf("read frame image dimensions: %w", err)
		}
		if err := checkFrameDimensions(uint64(config.Width), uint64(config.Height)); err != nil {
			return bitmap{}, fmt.Errorf("frame image: %w", err)
		}
		if config.Width != width || config.Height != height {
			return bitmap{}, fmt.Errorf("image dimensions %dx%d do not match frame %dx%d", config.Width, config.Height, width, height)
		}
		pixels, available, err := nativeDecode(frame.Payload, width, height)
		if err != nil && !b.isDirty {
			return bitmap{}, err
		}
		if available && err == nil {
			b.pixels = pixels
			break
		}
		reader.Reset(frame.Payload)
		img, err := decode(reader)
		if err != nil {
			return bitmap{}, fmt.Errorf("decode frame image: %w", err)
		}
		if bounds := img.Bounds(); bounds.Dx() != width || bounds.Dy() != height {
			return bitmap{}, fmt.Errorf("image dimensions %dx%d do not match frame %dx%d", bounds.Dx(), bounds.Dy(), width, height)
		}
		b.pixels = decodedBGRA(img, width, height)
	default:
		return bitmap{}, fmt.Errorf("unknown frame format %d", frame.Format)
	}
	return b, nil
}

func applyDirtyPatch(dst *bitmap, patch bitmap) bool {
	if !patch.isDirty || dst.width != patch.width || dst.height != patch.height ||
		dst.width <= 0 || dst.height <= 0 || len(dst.pixels)/4/dst.width < dst.height ||
		patch.dirtyW <= 0 || patch.dirtyH <= 0 || patch.dirtyX < 0 || patch.dirtyY < 0 ||
		patch.dirtyX > dst.width-patch.dirtyW || patch.dirtyY > dst.height-patch.dirtyH {
		return false
	}
	stride := patch.dirtyW * 4
	if len(patch.pixels) < stride*patch.dirtyH {
		return false
	}
	for row := range patch.dirtyH {
		offset := ((patch.dirtyY+row)*dst.width + patch.dirtyX) * 4
		copy(dst.pixels[offset:][:stride], patch.pixels[row*stride:][:stride])
	}
	return true
}

func decodedBGRA(img image.Image, width, height int) []byte {
	stride := width * 4
	size := stride * height
	var pixels []byte
	switch img := img.(type) {
	case *image.NRGBA:
		if img.Stride == stride && img.Rect.Min == (image.Point{}) {
			pixels = img.Pix[:size]
		}
	case *image.RGBA:
		// The PNG and JPEG decoders only return RGBA for opaque images.
		if img.Stride == stride && img.Rect.Min == (image.Point{}) {
			pixels = img.Pix[:size]
		}
	case *image.YCbCr:
		return decodedYCbCr(img, width, height)
	}
	if pixels == nil {
		pixels = acquirePixels(size)
		rgba := image.NRGBA{Pix: pixels, Stride: stride, Rect: image.Rect(0, 0, width, height)}
		draw.Draw(&rgba, rgba.Bounds(), img, img.Bounds().Min, draw.Src)
	}
	for i := 0; i < len(pixels); i += 4 {
		pixels[i], pixels[i+2] = pixels[i+2], pixels[i]
	}
	return pixels
}

func decodedYCbCr(img *image.YCbCr, width, height int) []byte {
	stride := width * 4
	pixels := acquirePixels(stride * height)
	bounds := img.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		luma := img.Y[img.YOffset(bounds.Min.X, y):][:width]
		row := pixels[(y-bounds.Min.Y)*stride:][:stride]
		chroma := img.COffset(bounds.Min.X, y)
		if img.SubsampleRatio == image.YCbCrSubsampleRatio444 {
			cb, cr := img.Cb[chroma:][:width], img.Cr[chroma:][:width]
			for x, yy := range luma {
				blue, green, red := ycbcrChroma(cb[x], cr[x])
				binary.LittleEndian.PutUint32(row[x*4:], ycbcrPixel(yy, blue, green, red))
			}
			continue
		}
		if bounds.Min.X >= 0 && (img.SubsampleRatio == image.YCbCrSubsampleRatio420 || img.SubsampleRatio == image.YCbCrSubsampleRatio422) {
			// Two adjacent columns share chroma, starting at an even image coordinate.
			if bounds.Min.X%2 != 0 {
				blue, green, red := ycbcrChroma(img.Cb[chroma], img.Cr[chroma])
				binary.LittleEndian.PutUint32(row, ycbcrPixel(luma[0], blue, green, red))
				luma, row = luma[1:], row[4:]
				chroma++
			}
			pairs := len(luma) / 2
			cb, cr := img.Cb[chroma:][:pairs], img.Cr[chroma:][:pairs]
			for x, cc := range cb {
				blue, green, red := ycbcrChroma(cc, cr[x])
				y := luma[x*2:][:2]
				first, second := ycbcrPixel(y[0], blue, green, red), ycbcrPixel(y[1], blue, green, red)
				binary.LittleEndian.PutUint64(row[x*8:], uint64(first)|uint64(second)<<32)
			}
			if len(luma)%2 != 0 {
				blue, green, red := ycbcrChroma(img.Cb[chroma+pairs], img.Cr[chroma+pairs])
				binary.LittleEndian.PutUint32(row[pairs*8:], ycbcrPixel(luma[pairs*2], blue, green, red))
			}
			continue
		}
		for x, yy := range luma {
			chroma := img.COffset(bounds.Min.X+x, y)
			r, g, b := color.YCbCrToRGB(yy, img.Cb[chroma], img.Cr[chroma])
			pixel := row[x*4:][:4]
			pixel[0], pixel[1], pixel[2], pixel[3] = b, g, r, 255
		}
	}
	return pixels
}

func ycbcrChroma(cb, cr byte) (blue, green, red int32) {
	u, v := int32(cb)-128, int32(cr)-128
	return 116130 * u, -22554*u - 46802*v, 91881 * v
}

func ycbcrPixel(y byte, blue, green, red int32) uint32 {
	// Match color.YCbCrToRGB's luma-dependent rounding and saturation.
	luma := int32(y) * 0x10101
	b := ycbcrChannel(luma + blue)
	g := ycbcrChannel(luma + green)
	r := ycbcrChannel(luma + red)
	return b | g<<8 | r<<16 | 0xff000000
}

func ycbcrChannel(value int32) uint32 {
	if uint32(value) < 256<<16 {
		return uint32(value) >> 16
	}
	return uint32(^(value >> 31)) & 255
}

func fitFrameRect(clientWidth, clientHeight, frameWidth, frameHeight int) (dstX, dstY, dstW, dstH int) {
	if clientWidth <= 0 || clientHeight <= 0 || frameWidth <= 0 || frameHeight <= 0 {
		return 0, 0, 0, 0
	}
	widthProduct := int64(clientWidth) * int64(frameHeight)
	heightProduct := int64(clientHeight) * int64(frameWidth)
	if widthProduct > heightProduct {
		if widthProduct-heightProduct <= int64(frameHeight) {
			return 0, 0, clientWidth, clientHeight
		}
		dstW = max(1, int((heightProduct+int64(frameHeight)/2)/int64(frameHeight)))
		return (clientWidth - dstW) / 2, 0, dstW, clientHeight
	}
	if heightProduct-widthProduct <= int64(frameWidth) {
		return 0, 0, clientWidth, clientHeight
	}
	dstH = max(1, int((widthProduct+int64(frameWidth)/2)/int64(frameWidth)))
	return 0, (clientHeight - dstH) / 2, clientWidth, dstH
}

func clientToLogical(x, y, dstX, dstY, dstW, dstH int, width, height float64) (float64, float64) {
	if dstW <= 0 || dstH <= 0 {
		return 0, 0
	}
	return float64(min(max(x-dstX, 0), dstW)) / float64(dstW) * width,
		float64(min(max(y-dstY, 0), dstH)) / float64(dstH) * height
}

func (b bitmap) logicalSize() (float64, float64) {
	return float64(b.width) * 1000 / float64(b.scaleMilli), float64(b.height) * 1000 / float64(b.scaleMilli)
}
