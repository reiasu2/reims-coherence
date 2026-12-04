package winhost

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/png"
	"testing"
)

func shortcutPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestEncodePNGAsICO(t *testing.T) {
	data := shortcutPNG(t, 256, 48)
	ico, err := encodePNGAsICO(data)
	if err != nil {
		t.Fatal(err)
	}
	header := []byte{0, 0, 1, 0, 1, 0, 0, 48, 0, 0, 1, 0, 32, 0, 0, 0, 0, 0, 22, 0, 0, 0}
	binary.LittleEndian.PutUint32(header[14:18], uint32(len(data)))
	if !bytes.Equal(ico, append(header, data...)) {
		t.Fatalf("unexpected ICO header or PNG payload: %x", ico)
	}
	for _, invalid := range [][]byte{[]byte("invalid PNG"), shortcutPNG(t, 257, 1), shortcutPNG(t, 1, 257)} {
		if _, err := encodePNGAsICO(invalid); err == nil {
			t.Error("accepted an invalid shortcut PNG")
		}
	}
}
