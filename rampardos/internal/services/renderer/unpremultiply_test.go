package renderer

import (
	"bytes"
	"testing"
)

func TestUnpremultiplyRGBAInPlace(t *testing.T) {
	pix := []byte{
		0, 0, 0, 0, // transparent
		10, 20, 30, 255, // opaque: unchanged
		64, 32, 0, 128, // half alpha: channels double (rounded)
		1, 1, 1, 3, // low alpha: rounding
	}
	want := []byte{
		0, 0, 0, 0,
		10, 20, 30, 255,
		128, 64, 0, 128,
		85, 85, 85, 3,
	}

	unpremultiplyRGBA(pix)

	if !bytes.Equal(pix, want) {
		t.Errorf("got %v, want %v", pix, want)
	}
}

// A channel above its alpha must clamp to 255, not wrap: (11*255+5)/10
// is 281, which a byte conversion turned into 25, a dark speck on what
// should be a near-white anti-aliased edge.
func TestUnpremultiplyClampsChannelsAboveAlpha(t *testing.T) {
	pix := []byte{11, 10, 200, 10}
	unpremultiplyRGBA(pix)
	if want := []byte{255, 255, 255, 10}; !bytes.Equal(pix, want) {
		t.Errorf("got %v, want %v", pix, want)
	}
}
