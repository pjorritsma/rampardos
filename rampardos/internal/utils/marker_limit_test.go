package utils

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	stdpng "image/png"
	"os"
	"path/filepath"
	"testing"
)

// pngHeaderClaiming returns the start of a PNG whose header announces
// width×height: the signature and a valid IHDR chunk, nothing else. It
// is all a decoder reads before it allocates the image.
func pngHeaderClaiming(width, height uint32) []byte {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 6 // RGBA

	var buf bytes.Buffer
	buf.WriteString("\x89PNG\r\n\x1a\n")
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(ihdr)))
	chunk := append([]byte("IHDR"), ihdr...)
	buf.Write(chunk)
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	return buf.Bytes()
}

// A marker file comes from a URL the requester chose. A decoder
// allocates for the size the header claims before reading a pixel, so
// 33 bytes announcing 60000×60000 asked this server for ~13 GiB. The
// claim is checked first, and the image is never decoded.
func TestLoadMarkerImageRefusesAHugeClaimedSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bomb.png")
	if err := os.WriteFile(path, pngHeaderClaiming(60000, 60000), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadMarkerImage(path); !errors.Is(err, errMarkerTooLarge) {
		t.Fatalf("error %v, want errMarkerTooLarge", err)
	}

	// Just over the limit on one axis only: it is the product that counts.
	path = filepath.Join(t.TempDir(), "wide.png")
	if err := os.WriteFile(path, pngHeaderClaiming(maxMarkerPixels+1, 1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadMarkerImage(path); !errors.Is(err, errMarkerTooLarge) {
		t.Fatalf("wide image: error %v, want errMarkerTooLarge", err)
	}
}

// An ordinary marker still loads, pixels intact.
func TestLoadMarkerImageLoadsAnOrdinaryMarker(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 32, 48))
	src.Set(3, 4, color.NRGBA{R: 200, G: 10, B: 20, A: 255})
	var buf bytes.Buffer
	if err := stdpng.Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "marker.png")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	img, err := loadMarkerImage(path)
	if err != nil {
		t.Fatalf("ordinary marker refused: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 32 || b.Dy() != 48 {
		t.Fatalf("bounds %v, want 32x48", b)
	}
	if r, g, b, a := img.At(3, 4).RGBA(); r>>8 != 200 || g>>8 != 10 || b>>8 != 20 || a>>8 != 255 {
		t.Fatalf("pixel (3,4) = %d,%d,%d,%d", r>>8, g>>8, b>>8, a>>8)
	}
}
