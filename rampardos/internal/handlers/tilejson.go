package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/lenisko/rampardos/internal/models"
	"github.com/lenisko/rampardos/internal/services"
	"github.com/lenisko/rampardos/internal/services/renderer"
)

const (
	// tileJSONMaxZoomLocal is the deepest /tile zoom TileJSON offers
	// for a local style. The renderer overzooms vector data past the
	// dataset's own maxzoom, so this is not the dataset's maxzoom.
	tileJSONMaxZoomLocal = 22
	// tileJSONMaxZoomExternal is where most XYZ providers stop; past
	// it a client overzooms on its side instead of fetching 404s.
	tileJSONMaxZoomExternal = 19
)

// tileJSONStyles is the part of StylesController TileJSON needs.
type tileJSONStyles interface {
	GetStyles(ctx context.Context) ([]models.Style, error)
}

// TileJSON is a TileJSON 3.0 document. TileSize is not in the spec,
// but several clients read it, and the 512 default needs it said.
type TileJSON struct {
	TileJSON    string    `json:"tilejson"`
	Name        string    `json:"name"`
	Scheme      string    `json:"scheme"`
	Tiles       []string  `json:"tiles"`
	TileSize    int       `json:"tileSize"`
	MinZoom     int       `json:"minzoom"`
	MaxZoom     int       `json:"maxzoom"`
	Bounds      []float64 `json:"bounds,omitempty"`
	Center      []float64 `json:"center,omitempty"`
	Attribution string    `json:"attribution,omitempty"`
}

// TileJSONHandler serves GET /tile/{style}.json.
type TileJSONHandler struct {
	styles    tileJSONStyles
	datasets  func() ([]*services.MBTilesInfo, error) // active datasets
	publicURL string
}

// NewTileJSONHandler creates the handler. datasets returns the active
// datasets' metadata, for local styles' bounds and attribution.
// publicURL, when set, is the base of the tile URLs; otherwise the
// request's scheme and host are used.
func NewTileJSONHandler(styles tileJSONStyles, datasets func() ([]*services.MBTilesInfo, error), publicURL string) *TileJSONHandler {
	return &TileJSONHandler{styles: styles, datasets: datasets, publicURL: strings.TrimSuffix(publicURL, "/")}
}

// Get handles GET /tile/{file}, where file is <style>.json. The route
// takes the whole segment because style IDs may contain dots, which
// chi's "{style}.json" would split at the first one.
//
// Query: scale (default 1), format (default DEFAULT_IMAGE_FORMAT) and
// tileSize (512 or 256, local styles only) pick the tile URL, the same
// parameters /tile takes.
func (h *TileJSONHandler) Get(w http.ResponseWriter, r *http.Request) {
	styleID, ok := strings.CutSuffix(chi.URLParam(r, "file"), ".json")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if _, err := services.SanitizeName(styleID); err != nil {
		http.Error(w, "Invalid style parameter", http.StatusBadRequest)
		return
	}
	styles, err := h.styles.GetStyles(r.Context())
	if err != nil {
		slog.Error("TileJSON: listing styles failed", "error", err)
		http.Error(w, "Failed to list styles", http.StatusInternalServerError)
		return
	}
	var style *models.Style
	for i := range styles {
		if styles[i].ID == styleID {
			style = &styles[i]
			break
		}
	}
	if style == nil {
		http.Error(w, "Unknown style", http.StatusNotFound)
		return
	}

	q := r.URL.Query()
	scale := uint64(1)
	if s := q.Get("scale"); s != "" {
		scale, err = strconv.ParseUint(s, 10, 8)
		if err != nil || scale < 1 || scale > models.MaxScale {
			http.Error(w, fmt.Sprintf("Invalid scale parameter (1-%d)", models.MaxScale), http.StatusBadRequest)
			return
		}
	}
	format := models.GetDefaultImageFormat()
	if f := q.Get("format"); f != "" {
		format = models.ImageFormat(f)
	}
	if !format.IsValid() {
		http.Error(w, "Invalid format parameter", http.StatusBadRequest)
		return
	}
	tileSize, err := parseTileSize(q.Get("tileSize"))
	if err != nil {
		http.Error(w, "Invalid tileSize parameter (must be 256 or 512)", http.StatusBadRequest)
		return
	}
	external := style.IsExternal()
	if external && tileSize != renderer.TileSizePx {
		http.Error(w, "tileSize is only supported for local styles", http.StatusBadRequest)
		return
	}

	tileURL := h.baseURL(r) + "/tile/" + url.PathEscape(style.ID) + "/{z}/{x}/{y}/" +
		strconv.FormatUint(scale, 10) + "/" + string(format)
	if tileSize != renderer.TileSizePx {
		tileURL += "?tileSize=" + strconv.Itoa(tileSize)
	}
	doc := TileJSON{
		TileJSON: "3.0.0",
		Name:     style.Name,
		Scheme:   "xyz",
		Tiles:    []string{tileURL},
		TileSize: tileSize,
		MaxZoom:  tileJSONMaxZoomLocal,
	}
	if external {
		// Proxied as the upstream serves them, which for XYZ
		// providers is 256 px; the admin map shows them so too.
		doc.TileSize = renderer.SmallTileSizePx
		doc.MaxZoom = tileJSONMaxZoomExternal
	} else {
		h.addCoverage(&doc, tileSize)
	}

	w.Header().Set("Content-Type", "application/json")
	// Depends on the active datasets and on forwarded headers: let
	// caches keep it, but always ask again.
	w.Header().Set("Cache-Control", "no-cache")
	_ = json.NewEncoder(w).Encode(doc)
}

// addCoverage fills bounds, center and attribution from the active
// datasets. Unknown coverage leaves them out, which TileJSON reads as
// the whole world.
func (h *TileJSONHandler) addCoverage(doc *TileJSON, tileSize int) {
	if h.datasets == nil {
		return
	}
	infos, err := h.datasets()
	if err != nil {
		slog.Warn("TileJSON: reading dataset metadata failed", "error", err)
		return
	}
	if rects, ok := services.CoverageOf(infos); ok {
		b := rects[0]
		for _, c := range rects[1:] {
			b = [4]float64{min(b[0], c[0]), min(b[1], c[1]), max(b[2], c[2]), max(b[3], c[3])}
		}
		doc.Bounds = b[:]
	}
	if len(infos) == 1 && len(infos[0].Center) >= 2 {
		c := infos[0].Center
		doc.Center = []float64{c[0], c[1]}
		if len(c) >= 3 {
			// mbtiles zooms are vector tile zooms, which are /tile
			// zooms at 512 px; a 256 px tile is one zoom deeper.
			z := c[2]
			if tileSize == renderer.SmallTileSizePx {
				z++
			}
			doc.Center = append(doc.Center, z)
		}
	}
	seen := map[string]bool{}
	var parts []string
	for _, in := range infos {
		if a := strings.TrimSpace(in.Attribution); a != "" && !seen[a] {
			seen[a] = true
			parts = append(parts, a)
		}
	}
	doc.Attribution = strings.Join(parts, " ")
}

// baseURL is PUBLIC_URL, or the scheme and host the client used,
// honouring a reverse proxy's X-Forwarded-Proto and X-Forwarded-Host.
func (h *TileJSONHandler) baseURL(r *http.Request) string {
	if h.publicURL != "" {
		return h.publicURL
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := strings.ToLower(firstHeaderValue(r, "X-Forwarded-Proto")); p == "http" || p == "https" {
		scheme = p
	}
	host := r.Host
	if fh := firstHeaderValue(r, "X-Forwarded-Host"); fh != "" && !strings.ContainsAny(fh, "/\\ @") {
		host = fh
	}
	return scheme + "://" + host
}

// firstHeaderValue returns the first comma-separated value of a header,
// trimmed: proxies append to these.
func firstHeaderValue(r *http.Request, name string) string {
	v, _, _ := strings.Cut(r.Header.Get(name), ",")
	return strings.TrimSpace(v)
}
