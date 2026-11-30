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
