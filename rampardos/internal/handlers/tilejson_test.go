package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/lenisko/rampardos/internal/models"
	"github.com/lenisko/rampardos/internal/services"
)

type stubStyleList []models.Style

func (s stubStyleList) GetStyles(context.Context) ([]models.Style, error) { return s, nil }

func getTileJSON(t *testing.T, h *TileJSONHandler, target string, hdr map[string]string) (*httptest.ResponseRecorder, TileJSON) {
	t.Helper()
	r := chi.NewRouter()
	r.Get("/tile/{style}/{z}/{x}/{y}/{scale}/{format}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	r.Get("/tile/{file}", h.Get)
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	var doc TileJSON
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
	}
	return rec, doc
}

func TestTileJSON(t *testing.T) {
	ext := true
	styles := stubStyleList{
		{ID: "osm.bright", Name: "OSM Bright"},
		{ID: "sat", Name: "Satellite", External: &ext},
	}
	datasets := func() ([]*services.MBTilesInfo, error) {
		return []*services.MBTilesInfo{{
			Bounds:      []float64{3.2, 50.7, 7.3, 53.6},
			Center:      []float64{5.3, 52.1, 7},
			Attribution: "(c) OSM",
		}}, nil
	}
	h := NewTileJSONHandler(styles, datasets, "")

	// A dotted style ID resolves; defaults are scale 1, 512 px.
	rec, doc := getTileJSON(t, h, "/tile/osm.bright.json", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if want := "http://example.com/tile/osm.bright/{z}/{x}/{y}/1/png"; doc.Tiles[0] != want {
		t.Fatalf("tiles = %q, want %q", doc.Tiles[0], want)
	}
	if doc.TileSize != 512 || doc.Name != "OSM Bright" || doc.Attribution != "(c) OSM" ||
		!reflect.DeepEqual(doc.Bounds, []float64{3.2, 50.7, 7.3, 53.6}) || !reflect.DeepEqual(doc.Center, []float64{5.3, 52.1, 7}) {
		t.Fatalf("doc = %+v", doc)
	}

	// 256-px tiles: the query is carried over and the centre zoom is one
	// deeper. A proxy's forwarded scheme and host are used.
	_, doc = getTileJSON(t, h, "/tile/osm.bright.json?tileSize=256&scale=2&format=webp", map[string]string{
		"X-Forwarded-Proto": "https", "X-Forwarded-Host": "maps.example.org, internal:9000",
	})
	if want := "https://maps.example.org/tile/osm.bright/{z}/{x}/{y}/2/webp?tileSize=256"; len(doc.Tiles) == 0 || doc.Tiles[0] != want {
		t.Fatalf("tiles = %v, want %q", doc.Tiles, want)
	}
	if doc.TileSize != 256 || len(doc.Center) != 3 || doc.Center[2] != 8 {
		t.Fatalf("256 doc = %+v", doc)
	}

	// External styles: no dataset coverage, 256-px upstream tiles.
	_, doc = getTileJSON(t, h, "/tile/sat.json", nil)
	if doc.Bounds != nil || doc.Attribution != "" || doc.TileSize != 256 || doc.MaxZoom != tileJSONMaxZoomExternal {
		t.Fatalf("external doc = %+v", doc)
	}

	for target, code := range map[string]int{
		"/tile/sat.json?tileSize=256":      http.StatusBadRequest,
		"/tile/missing.json":               http.StatusNotFound,
		"/tile/osm.bright":                 http.StatusNotFound,
		"/tile/osm.bright.json?scale=0":    http.StatusBadRequest,
		"/tile/osm.bright.json?format=gif": http.StatusBadRequest,
		"/tile/osm/1/2/3/1/png":            http.StatusTeapot, // tiles still route to the tile handler
	} {
		if rec, _ := getTileJSON(t, h, target, nil); rec.Code != code {
			t.Errorf("%s: status %d, want %d", target, rec.Code, code)
		}
	}

	// PUBLIC_URL wins over the request.
	_, doc = getTileJSON(t, NewTileJSONHandler(styles, datasets, "https://tiles.example/base/"), "/tile/osm.bright.json", nil)
	if want := "https://tiles.example/base/tile/osm.bright/{z}/{x}/{y}/1/png"; doc.Tiles[0] != want {
		t.Fatalf("public URL tiles = %q", doc.Tiles[0])
	}
}
