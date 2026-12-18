package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	custommw "github.com/lenisko/rampardos/internal/middleware"
	"github.com/lenisko/rampardos/internal/models"
	"github.com/lenisko/rampardos/internal/services/renderer"
)

// limitedTileRouter serves /tile through a tile limiter, as main.go
// wires it.
func limitedTileRouter(h *TileHandler, burst float64) http.Handler {
	l := custommw.NewRenderLimiter(custommw.RenderLimitConfig{PerMinute: 60, Burst: burst})
	r := chi.NewRouter()
	r.With(custommw.RenderLimit(l, nil)).Get("/tile/{style}/{z}/{x}/{y}/{scale}/{format}", h.Get)
	return r
}

func stubTileHandler(r renderer.Renderer) *TileHandler {
	return &TileHandler{
		renderer:         r,
		statsController:  newTestStatsController(),
		stylesController: stubStylesController{},
	}
}

func tileStatus(h http.Handler, path string) int {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code
}

// clearTiles removes a test style's tiles now and when the test ends:
// the tile cache is on disk and outlives a run.
func clearTiles(t *testing.T, style string) {
	t.Helper()
	clear := func() {
		files, _ := filepath.Glob("Cache/Tile/" + style + "-*")
		for _, f := range files {
			os.Remove(f)
		}
	}
	clear()
	t.Cleanup(clear)
}

// /tile draws on a budget like /staticmap does: a tile this request
// rendered costs a token, one already on disk costs nothing. Without
// the limit a sweep over tile coordinates filled the render queue that
// the staticmap limit was there to share out.
func TestTileRateLimitChargesRenderedTilesOnly(t *testing.T) {
	clearTiles(t, "limited")
	fake := &renderer.Fake{Canned: []byte{0x89, 'P', 'N', 'G', 0, 0, 0, 0}}
	h := limitedTileRouter(stubTileHandler(fake), 3)

	if code := tileStatus(h, "/tile/limited/5/1/1/1/png"); code != http.StatusOK {
		t.Fatalf("first tile: status %d, want 200", code)
	}
	// The same tile again is served from disk, however often.
	for i := range 20 {
		if code := tileStatus(h, "/tile/limited/5/1/1/1/png"); code != http.StatusOK {
			t.Fatalf("cached tile, request %d: status %d, want 200", i+1, code)
		}
	}
	// Two more fresh tiles spend the rest of the burst of 3.
	for _, path := range []string{"/tile/limited/5/2/1/1/png", "/tile/limited/5/3/1/1/png"} {
		if code := tileStatus(h, path); code != http.StatusOK {
			t.Fatalf("%s: status %d, want 200", path, code)
		}
	}
	if code := tileStatus(h, "/tile/limited/5/4/1/1/png"); code != http.StatusTooManyRequests {
		t.Fatalf("fourth fresh tile at burst 3: status %d, want 429", code)
	}
	if n := len(fake.Snapshot()); n != 3 {
		t.Fatalf("renderer called %d times, want 3", n)
	}
}

// A style that does not exist is a rejected parameter, and those are
// free: the renderer learns it from one stat. Any other failure is
// work the request ran, and is charged.
func TestTileRateLimitDoesNotChargeAnUnknownStyle(t *testing.T) {
	clearTiles(t, "nostyle")
	clearTiles(t, "broken")
	var failure error
	fake := &renderer.Fake{RenderFn: func(context.Context, renderer.Request) ([]byte, error) {
		return nil, failure
	}}
	h := limitedTileRouter(stubTileHandler(fake), 2)

	failure = fmt.Errorf("%w %q", renderer.ErrUnknownStyle, "nostyle")
	for i := range 10 {
		path := fmt.Sprintf("/tile/nostyle/5/%d/1/1/png", i)
		if code := tileStatus(h, path); code != http.StatusInternalServerError {
			t.Fatalf("unknown style, request %d: status %d, want 500", i+1, code)
		}
	}

	failure = errors.New("render failed")
	for i := range 2 {
		tileStatus(h, fmt.Sprintf("/tile/broken/5/%d/1/1/png", i))
	}
	if code := tileStatus(h, "/tile/broken/5/9/1/1/png"); code != http.StatusTooManyRequests {
		t.Fatalf("third failed render at burst 2: status %d, want 429", code)
	}
}

// Concurrent requests for one tile share one render, and only the
// request that ran it reports so. The others are followers: their
// result is not Cached either, which is why the charge is not on that.
func TestSharedTileIsGeneratedByOneCaller(t *testing.T) {
	clearTiles(t, "shared")
	const N = 8
	started := make(chan struct{}, N)
	reached := make(chan struct{}, N)
	gate := make(chan struct{})
	fake := &renderer.Fake{RenderFn: func(context.Context, renderer.Request) ([]byte, error) {
		reached <- struct{}{}
		<-gate
		return []byte{0x89, 'P', 'N', 'G', 0, 0, 0, 0}, nil
	}}
	h := stubTileHandler(fake)

	var ranCount atomic.Int32
	var wg sync.WaitGroup
	for range N {
		wg.Go(func() {
			started <- struct{}{}
			_, ran, err := h.generateTile(context.Background(), "shared", 5, 1, 1, 1, models.ImageFormatPNG, renderer.TileSizePx, true)
			if err != nil {
				t.Errorf("generateTile: %v", err)
			}
			if ran {
				ranCount.Add(1)
			}
		})
	}
	for range N {
		<-started
	}
	<-reached
	time.Sleep(20 * time.Millisecond)
	close(gate)
	wg.Wait()

	if got := ranCount.Load(); got != 1 {
		t.Fatalf("%d of %d callers reported ran, want 1", got, N)
	}
	if n := len(fake.Snapshot()); n != 1 {
		t.Fatalf("renderer called %d times, want 1", n)
	}
}
