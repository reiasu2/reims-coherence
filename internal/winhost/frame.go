package winhost

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

type bitmap struct {
	width, height int
	scaleMilli    uint32
	pixels        []byte
}

func checkFrameDimensions(width, height uint64) error {
	if width == 0 || height == 0 || width > protocol.MaxFrameDim || height > protocol.MaxFrameDim || width*height > protocol.MaxFramePixels {
		return fmt.Errorf("frame dimensions %dx%d outside limits (%d per side, %d pixels)", width, height, protocol.MaxFrameDim, protocol.MaxFramePixels)
	}
	return nil
}

func decodeFrame(frame protocol.FramePacket) (bitmap, error) {
	if err := checkFrameDimensions(uint64(frame.Width), uint64(frame.Height)); err != nil {
		return bitmap{}, err
	}
	if frame.ScaleMilli == 0 {
		return bitmap{}, errors.New("invalid frame scale 0")
	}
	b := bitmap{width: int(frame.Width), height: int(frame.Height), scaleMilli: frame.ScaleMilli}
	size := b.width * b.height * 4
	switch frame.Format {
	case protocol.FrameFormatBGRA32:
		if len(frame.Payload) != size {
			return bitmap{}, fmt.Errorf("BGRA frame has %d bytes, want %d", len(frame.Payload), size)
		}
		b.pixels = bytes.Clone(frame.Payload)
	case protocol.FrameFormatZlibBGRA32:
		reader, err := zlib.NewReader(bytes.NewReader(frame.Payload))
		if err != nil {
			return bitmap{}, fmt.Errorf("open zlib BGRA frame: %w", err)
		}
		pixels, err := io.ReadAll(io.LimitReader(reader, int64(size)+1))
		closeErr := reader.Close()
		if err := errors.Join(err, closeErr); err != nil {
			return bitmap{}, fmt.Errorf("read zlib BGRA frame: %w", err)
		}
		if len(pixels) != size {
			return bitmap{}, fmt.Errorf("zlib BGRA frame has %d decoded bytes, want %d", len(pixels), size)
		}
		b.pixels = pixels
	case protocol.FrameFormatPNG, protocol.FrameFormatJPEG:
		decode, decodeConfig := png.Decode, png.DecodeConfig
		if frame.Format == protocol.FrameFormatJPEG {
			decode, decodeConfig = jpeg.Decode, jpeg.DecodeConfig
		}
		reader := bytes.NewReader(frame.Payload)
		config, err := decodeConfig(reader)
		if err != nil {
			return bitmap{}, fmt.Errorf("read frame image dimensions: %w", err)
		}
		if err := checkFrameDimensions(uint64(config.Width), uint64(config.Height)); err != nil {
			return bitmap{}, fmt.Errorf("frame image: %w", err)
		}
		if config.Width != b.width || config.Height != b.height {
			return bitmap{}, fmt.Errorf("image dimensions %dx%d do not match frame %dx%d", config.Width, config.Height, b.width, b.height)
		}
		reader.Reset(frame.Payload)
		img, err := decode(reader)
		if err != nil {
			return bitmap{}, fmt.Errorf("decode frame image: %w", err)
		}
		b.pixels = decodedBGRA(img, b.width, b.height)
	default:
		return bitmap{}, fmt.Errorf("unknown frame format %d", frame.Format)
	}
	return b, nil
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
		pixels := make([]byte, size)
		bounds := img.Bounds()
		for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
			luma := img.Y[img.YOffset(bounds.Min.X, y):][:width]
			row := pixels[(y-bounds.Min.Y)*stride:][:stride]
			for x, yy := range luma {
				chroma := img.COffset(bounds.Min.X+x, y)
				r, g, b := color.YCbCrToRGB(yy, img.Cb[chroma], img.Cr[chroma])
				pixel := row[x*4:][:4]
				pixel[0], pixel[1], pixel[2], pixel[3] = b, g, r, 255
			}
		}
		return pixels
	}
	if pixels == nil {
		rgba := image.NewNRGBA(image.Rect(0, 0, width, height))
		draw.Draw(rgba, rgba.Bounds(), img, img.Bounds().Min, draw.Src)
		pixels = rgba.Pix
	}
	for i := 0; i < len(pixels); i += 4 {
		pixels[i], pixels[i+2] = pixels[i+2], pixels[i]
	}
	return pixels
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
