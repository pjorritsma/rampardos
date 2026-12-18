package handlers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/lenisko/rampardos/internal/models"
	"github.com/lenisko/rampardos/internal/services"
	"github.com/lenisko/rampardos/internal/services/renderer"
)

// Every scale is its own renderer pool and renders scale² times the
// pixels: /tile at scale 255 asked for a ~68 GB frame. Requests above
// models.MaxScale are refused before anything renders.
func TestTileRefusesScaleAboveMax(t *testing.T) {
	fake := &renderer.Fake{}
	h := NewTileHandler(fake, newTestStatsController(), nil)
	r := chi.NewRouter()
	r.Get("/tile/{style}/{z}/{x}/{y}/{scale}/{format}", h.Get)

	for _, scale := range []int{models.MaxScale + 1, 255} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tile/basic/10/1/1/%d/png", scale), nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("scale %d: status %d, want 400", scale, rec.Code)
		}
	}
	if calls := fake.Snapshot(); len(calls) != 0 {
		t.Fatalf("renderer called %d times for refused scales", len(calls))
	}
}

func TestTileJSONRefusesScaleAboveMax(t *testing.T) {
	h := NewTileJSONHandler(stubStyleList{{ID: "basic", Name: "Basic"}},
		func() ([]*services.MBTilesInfo, error) { return nil, nil }, "")
	rec, _ := getTileJSON(t, h, fmt.Sprintf("/tile/basic.json?scale=%d", models.MaxScale+1), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
}

// Multistaticmap components skip the staticmap handler's validation, so
// a component's size must be checked by the multi handler itself.
func TestMultiStaticMapRefusesOversizedComponent(t *testing.T) {
	h := NewMultiStaticMapHandler(nil, newTestStatsController())
	for name, m := range map[string]string{
		"scale": `{"style":"basic","latitude":1,"longitude":1,"zoom":10,"width":100,"height":100,"scale":255}`,
		"width": `{"style":"basic","latitude":1,"longitude":1,"zoom":10,"width":60000,"height":100,"scale":1}`,
	} {
		body := `{"grid":[{"direction":"first","maps":[{"direction":"first","map":` + m + `}]}]}`
		rec := httptest.NewRecorder()
		h.Post(rec, httptest.NewRequest(http.MethodPost, "/multistaticmap", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
}

// The format lands in Path()/BasePath(), which ?pregenerate=true hands
// to AtomicWriteFile (MkdirAll + create + rename). An unsupported value
// must be refused before any path is built, so a caller cannot steer
// that write with path separators. EncodeImage falls back to PNG for an
// extension it does not know, so nothing downstream refuses it first.
func TestStaticMapRefusesUnsupportedFormat(t *testing.T) {
	fake := &renderer.Fake{}
	h := NewStaticMapHandler(fake, nil, newTestStatsController(), nil)

	for name, format := range map[string]string{
		"traversal": "png/../../../etc/cron.d/x",
		"separator": "png/x",
		"unknown":   "tiff",
	} {
		rec := httptest.NewRecorder()
		url := "/staticmap?style=basic&latitude=1&longitude=1&zoom=10" +
			"&width=100&height=100&scale=1&pregenerate=true&format=" + format
		h.Get(rec, httptest.NewRequest(http.MethodGet, url, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s (%q): status %d, want 400", name, format, rec.Code)
		}
	}
	if calls := fake.Snapshot(); len(calls) != 0 {
		t.Fatalf("renderer called %d times for refused formats", len(calls))
	}

	// The supported set still passes this check.
	for _, format := range []string{"png", "jpg", "jpeg", "webp"} {
		m := models.ImageFormat(format)
		if msg := (models.StaticMap{Format: &m}).FormatError(); msg != "" {
			t.Errorf("format %q refused: %s", format, msg)
		}
	}
	// No format at all means the server default, not a rejection.
	if msg := (models.StaticMap{}).FormatError(); msg != "" {
		t.Errorf("absent format refused: %s", msg)
	}
}

// Components skip the staticmap handler, and each has a Path() of its
// own, so the multi handler checks their formats itself.
func TestMultiStaticMapRefusesUnsupportedFormat(t *testing.T) {
	h := NewMultiStaticMapHandler(nil, newTestStatsController())
	component := `{"style":"basic","latitude":1,"longitude":1,"zoom":10,` +
		`"width":100,"height":100,"scale":1,"format":"png/../../../etc/cron.d/x"}`

	for name, body := range map[string]string{
		"component": `{"grid":[{"direction":"first","maps":[{"direction":"first","map":` + component + `}]}]}`,
		"composite": `{"format":"png/../../../etc/cron.d/x","grid":[]}`,
	} {
		rec := httptest.NewRecorder()
		h.Post(rec, httptest.NewRequest(http.MethodPost, "/multistaticmap", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
}

// A local marker is read from "Markers/" + its name, so a name with
// "../" drew any image the server could read onto a public map. The
// staticmap handler refuses it before anything renders, and the multi
// handler does so for each component, which skips the staticmap
// handler's checks.
func TestStaticMapRefusesMarkerOutsideMarkersFolder(t *testing.T) {
	fake := &renderer.Fake{}
	h := NewStaticMapHandler(fake, nil, newTestStatsController(), nil)
	for name, marker := range map[string]string{
		"url":      `{"url":"../Cache/Static/x.png","latitude":1,"longitude":1,"width":10,"height":10}`,
		"fallback": `{"url":"https://example.com/m.png","fallback_url":"../x.png","latitude":1,"longitude":1,"width":10,"height":10}`,
	} {
		body := `{"style":"basic","latitude":1,"longitude":1,"zoom":10,"width":100,"height":100,"markers":[` + marker + `]}`
		rec := httptest.NewRecorder()
		h.Post(rec, httptest.NewRequest(http.MethodPost, "/staticmap", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
	if calls := fake.Snapshot(); len(calls) != 0 {
		t.Fatalf("renderer called %d times for refused markers", len(calls))
	}
}

func TestMultiStaticMapRefusesMarkerOutsideMarkersFolder(t *testing.T) {
	h := NewMultiStaticMapHandler(nil, newTestStatsController())
	component := `{"style":"basic","latitude":1,"longitude":1,"zoom":10,"width":100,"height":100,` +
		`"markers":[{"url":"../Cache/Static/x.png","latitude":1,"longitude":1,"width":10,"height":10}]}`
	body := `{"grid":[{"direction":"first","maps":[{"direction":"first","map":` + component + `}]}]}`
	rec := httptest.NewRecorder()
	h.Post(rec, httptest.NewRequest(http.MethodPost, "/multistaticmap", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
}

func TestStaticMapSizeError(t *testing.T) {
	ok := models.StaticMap{Width: 4096, Height: 4096, Scale: models.MaxScale}
	if msg := ok.SizeError(); msg != "" {
		t.Fatalf("limits refused: %s", msg)
	}
	for _, m := range []models.StaticMap{
		{Width: 100, Height: 100, Scale: models.MaxScale + 1},
		{Width: 4097, Height: 100, Scale: 1},
		{Width: 100, Height: 4097, Scale: 1},
	} {
		if m.SizeError() == "" {
			t.Errorf("%+v accepted", m)
		}
	}
}
