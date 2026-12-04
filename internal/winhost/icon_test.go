package winhost

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func testIconPNG(t *testing.T, width, height int, red uint8) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	img.SetNRGBA(width/2, height/2, color.NRGBA{R: red, G: 80, B: 180, A: 128})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestDecodeIconPNG(t *testing.T) {
	data := testIconPNG(t, 48, 48, 255)
	encoded := base64.StdEncoding.EncodeToString(data)
	for _, input := range []string{encoded, "data:image/png;base64," + encoded} {
		decoded, err := decodeIconPNG(input)
		if err != nil || !bytes.Equal(decoded, data) {
			t.Fatalf("valid icon: got %d bytes, error %v", len(decoded), err)
		}
	}
	if decoded, err := decodeIconPNG(""); decoded != nil || err != nil {
		t.Fatalf("empty icon: got %v, %v", decoded, err)
	}
	for _, tc := range []struct {
		name, encoded string
	}{
		{"invalid base64", "!"},
		{"not a PNG", base64.StdEncoding.EncodeToString([]byte("not a PNG"))},
		{"too wide", base64.StdEncoding.EncodeToString(testIconPNG(t, 513, 48, 255))},
		{"too tall", base64.StdEncoding.EncodeToString(testIconPNG(t, 48, 513, 255))},
		{"too many bytes", base64.StdEncoding.EncodeToString(append(bytes.Clone(data), make([]byte, 1<<20)...))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if decoded, err := decodeIconPNG(tc.encoded); decoded != nil || err == nil {
				t.Fatalf("got %d bytes and error %v, want an error and no bytes", len(decoded), err)
			}
		})
	}
}
