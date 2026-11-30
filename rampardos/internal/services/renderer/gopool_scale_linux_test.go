package renderer

import (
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
