package handlers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lenisko/rampardos/internal/models"
)

// Each component passed SizeError on its own, but their number was
// unbounded: eight maximal components asked for ~8 GiB of pixels. A
// multi may render at most what the largest single staticmap does.
func TestMultiStaticMapBoundsItsTotalSize(t *testing.T) {
	h := NewMultiStaticMapHandler(nil, newTestStatsController())
	grid := func(n, side, scale int) string {
		m := fmt.Sprintf(`{"direction":"first","map":{"style":"basic","latitude":1,"longitude":1,"zoom":10,"width":%d,"height":%d,"scale":%d}}`, side, side, scale)
		maps := make([]string, n)
		for i := range maps {
			maps[i] = m
		}
		return `{"grid":[{"direction":"first","maps":[` + strings.Join(maps, ",") + `]}]}`
	}

	for name, body := range map[string]string{
		"eight maximal maps": grid(8, 4096, 4),
		"two maximal maps":   grid(2, 4096, 4),
		"too many maps":      grid(maxMultiComponents+1, 10, 1),
	} {
		rec := httptest.NewRecorder()
		h.Post(rec, httptest.NewRequest(http.MethodPost, "/multistaticmap", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
}

func TestRenderedPixels(t *testing.T) {
	for _, c := range []struct {
		w, h  uint16
		scale uint8
		want  uint64
	}{
		{100, 50, 0, 5000}, // scale 0 renders as 1
		{100, 50, 1, 5000},
		{100, 50, 2, 20000},
		{4096, 4096, 4, maxMultiPixels},
	} {
		m := models.StaticMap{Width: c.w, Height: c.h, Scale: c.scale}
		if got := renderedPixels(m); got != c.want {
			t.Errorf("%dx%d@%d: %d pixels, want %d", c.w, c.h, c.scale, got, c.want)
		}
	}
}

// Components skip the staticmap handler's checks, the style's among
// them. A style that is not one path element is a bad parameter: it
// must be refused here, not handed to the renderer to fail on.
func TestMultiStaticMapRefusesAStyleThatIsNotOneName(t *testing.T) {
	h := NewMultiStaticMapHandler(nil, newTestStatsController())
	for _, style := range []string{"basic/.", "basic/", "./basic", "basic/../basic", "../Styles/basic", "..", ""} {
		body := fmt.Sprintf(`{"grid":[{"direction":"first","maps":[{"direction":"first","map":{"style":%q,"latitude":1,"longitude":1,"zoom":10,"width":100,"height":100,"scale":1}}]}]}`, style)
		rec := httptest.NewRecorder()
		h.Post(rec, httptest.NewRequest(http.MethodPost, "/multistaticmap", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Invalid style") {
			t.Errorf("style %q: status %d, body %q; want 400 Invalid style name", style, rec.Code, strings.TrimSpace(rec.Body.String()))
		}
	}
}
