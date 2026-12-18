package renderer

import (
	"errors"
	"testing"

	"github.com/lenisko/rampardos/internal/models"
)

// The handlers refuse scales above models.MaxScale; getOrCreatePool is
// the backstop, so a caller that skips them cannot build a pool that
// renders scale² times the pixels.
func TestGetOrCreatePoolRefusesScaleAboveMax(t *testing.T) {
	r := &GoPoolRenderer{pools: map[string]*goStylePool{}}
	if _, err := r.getOrCreatePool("basic", models.MaxScale+1); err == nil {
		t.Fatal("built a pool above the maximum scale")
	}
	if len(r.pools) != 0 {
		t.Fatal("a refused scale left a pool behind")
	}
}

// A style with no style.json is reported as ErrUnknownStyle, from a
// stat and before any pool is built. The handlers rely on both: they
// do not charge the rate limit for it, as for any rejected parameter.
func TestGetOrCreatePoolNamesAnUnknownStyle(t *testing.T) {
	r := &GoPoolRenderer{pools: map[string]*goStylePool{}}
	r.cfg.StylesDir = t.TempDir()
	_, err := r.getOrCreatePool("no-such-style", 1)
	if !errors.Is(err, ErrUnknownStyle) {
		t.Fatalf("error %v, want ErrUnknownStyle", err)
	}
	if len(r.pools) != 0 {
		t.Fatal("an unknown style left a pool behind")
	}
}
