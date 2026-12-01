package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/lenisko/rampardos/internal/services/renderer"
)

// Coordinates outside the tile pyramid each rendered and cached a junk
// tile under a name the tile cache page cannot attribute to the style.
func TestTileRefusesCoordinatesOutsideThePyramid(t *testing.T) {
	fake := &renderer.Fake{}
	h := NewTileHandler(fake, newTestStatsController(), nil)
	r := chi.NewRouter()
	r.Get("/tile/{style}/{z}/{x}/{y}/{scale}/{format}", h.Get)

	for _, path := range []string{
		"/tile/basic/-1/0/0/1/png", // negative zoom
		"/tile/basic/23/0/0/1/png", // past the deepest zoom
		"/tile/basic/0/1/0/1/png",  // z0 has only tile 0/0
		"/tile/basic/5/32/0/1/png", // x = 2^5
		"/tile/basic/5/0/32/1/png", // y = 2^5
		"/tile/basic/5/-1/0/1/png", // negative x
		"/tile/basic/5/9999/9999/1/png",
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", path, rec.Code)
		}
	}
	if calls := fake.Snapshot(); len(calls) != 0 {
		t.Fatalf("renderer called %d times for refused coordinates", len(calls))
	}
}
