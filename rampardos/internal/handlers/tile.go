package handlers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/go-chi/chi/v5"
	"github.com/lenisko/rampardos/internal/fileutil"
	"github.com/lenisko/rampardos/internal/models"
	"github.com/lenisko/rampardos/internal/services"
	"github.com/lenisko/rampardos/internal/services/renderer"
)

// TileHandler handles tile requests
type TileHandler struct {
	renderer         renderer.Renderer
	statsController  *services.StatsController
	stylesController stylesControllerGetExternal
	sfg              singleflight.Group // dedup concurrent tile fetches
}

// NewTileHandler creates a new tile handler
func NewTileHandler(r renderer.Renderer, statsController *services.StatsController, stylesController *services.StylesController) *TileHandler {
	return &TileHandler{
		renderer:         r,
		statsController:  statsController,
		stylesController: stylesController,
	}
}

// TileResult contains the result of tile generation
type TileResult struct {
	Path   string
	Cached bool
}

// maxTileZoom is the deepest /tile zoom served, as for static maps and
// seeding.
const maxTileZoom = 22

// Get handles GET /tile/:style/:z/:x/:y/:scale/:format[?tileSize=256|512]
func (h *TileHandler) Get(w http.ResponseWriter, r *http.Request) {
	style := chi.URLParam(r, "style")
	zStr := chi.URLParam(r, "z")
	xStr := chi.URLParam(r, "x")
	yStr := chi.URLParam(r, "y")
	scaleStr := chi.URLParam(r, "scale")
	formatStr := chi.URLParam(r, "format")

	// Defence-in-depth: the style is embedded into the cache filename
	// and (for local styles) passed to the renderer's style lookup,
	// which itself joins it into a filesystem path. Reject any value
	// that isn't a strict identifier.
	if _, err := services.SanitizeName(style); err != nil {
		services.GlobalMetrics.RecordValidationError("tile", "style")
		http.Error(w, "Invalid style parameter", http.StatusBadRequest)
		return
	}

	// Coordinates outside the tile pyramid would each render and cache a
	// junk tile, under a name the tile cache page cannot attribute to the
	// style, so a crawler could fill the disk with them.
	z, err := strconv.Atoi(zStr)
	if err != nil || z < 0 || z > maxTileZoom {
		services.GlobalMetrics.RecordValidationError("tile", "z")
		http.Error(w, fmt.Sprintf("Invalid z parameter (0-%d)", maxTileZoom), http.StatusBadRequest)
		return
	}
	last := 1<<z - 1

	x, err := strconv.Atoi(xStr)
	if err != nil || x < 0 || x > last {
		services.GlobalMetrics.RecordValidationError("tile", "x")
		http.Error(w, fmt.Sprintf("Invalid x parameter (0-%d at z%d)", last, z), http.StatusBadRequest)
		return
	}

	y, err := strconv.Atoi(yStr)
	if err != nil || y < 0 || y > last {
		services.GlobalMetrics.RecordValidationError("tile", "y")
		http.Error(w, fmt.Sprintf("Invalid y parameter (0-%d at z%d)", last, z), http.StatusBadRequest)
		return
	}

	scale, err := strconv.ParseUint(scaleStr, 10, 8)
	if err != nil || scale < 1 || scale > models.MaxScale {
		services.GlobalMetrics.RecordValidationError("tile", "scale")
		http.Error(w, fmt.Sprintf("Invalid scale parameter (1-%d)", models.MaxScale), http.StatusBadRequest)
		return
	}

	format := models.ImageFormat(formatStr)
	if !format.IsValid() {
		services.GlobalMetrics.RecordValidationError("tile", "format")
		http.Error(w, "Invalid format parameter", http.StatusBadRequest)
		return
	}

	tileSize, err := parseTileSize(r.URL.Query().Get("tileSize"))
	if err != nil {
		services.GlobalMetrics.RecordValidationError("tile", "tileSize")
		http.Error(w, "Invalid tileSize parameter (must be 256 or 512)", http.StatusBadRequest)
		return
	}
	// External styles are proxied, not rendered: we can't change the
	// size of whatever the upstream provider returns.
	if tileSize != renderer.TileSizePx && h.stylesController.GetExternalStyle(style) != nil {
		services.GlobalMetrics.RecordValidationError("tile", "tileSize")
		http.Error(w, "tileSize is only supported for local styles", http.StatusBadRequest)
		return
	}

	h.generateTileAndResponse(w, r, style, z, x, y, uint8(scale), format, tileSize)
}

// parseTileSize accepts an empty value (the 512 default), "512" or "256".
func parseTileSize(s string) (int, error) {
	switch s {
	case "", strconv.Itoa(renderer.TileSizePx):
		return renderer.TileSizePx, nil
	case strconv.Itoa(renderer.SmallTileSizePx):
		return renderer.SmallTileSizePx, nil
	}
	return 0, fmt.Errorf("unsupported tile size %q", s)
}

// tileCachePath returns the on-disk cache path for a tile. 512 tiles
// keep the historical style-z-x-y-scale.format name so existing caches
// stay valid (and static_map.go / image_utils_native.go parse that
// shape); other sizes get a -<size> suffix. Static maps only ever
// stitch 512 tiles, so those parsers never see a suffixed name.
func tileCachePath(style string, z, x, y int, scale uint8, format models.ImageFormat, tileSize int) string {
	if tileSize == renderer.TileSizePx {
		return fmt.Sprintf("Cache/Tile/%s-%d-%d-%d-%d.%s", style, z, x, y, scale, format)
	}
	return fmt.Sprintf("Cache/Tile/%s-%d-%d-%d-%d-%d.%s", style, z, x, y, scale, tileSize, format)
}

// GenerateTile generates a tile and returns the result. Concurrent
// requests for the same tile are deduplicated via singleflight: only
// one goroutine downloads/renders, the rest wait for its result.
// tileSize is renderer.TileSizePx or renderer.SmallTileSizePx; only
// local styles honour the latter.
func (h *TileHandler) GenerateTile(ctx context.Context, style string, z, x, y int, scale uint8, format models.ImageFormat, tileSize int) (*TileResult, error) {
	res, _, err := h.generateTile(ctx, style, z, x, y, scale, format, tileSize, true)
	return res, err
}

// SeedTile is GenerateTile for the tile seeder: the tile lands under the
// same cache name, but it is not counted as served traffic. A 200k-tile
// seed otherwise raised the dashboard's tile count by 200k, swung the
// hit ratios and drew a fake spike in the tile-generate metrics. A tile
// already cached is still touched, so the cache cleaner keeps it.
func (h *TileHandler) SeedTile(ctx context.Context, style string, z, x, y int, scale uint8, format models.ImageFormat, tileSize int) (*TileResult, error) {
	res, _, err := h.generateTile(ctx, style, z, x, y, scale, format, tileSize, false)
	return res, err
}

// generateTile also reports ran: whether this call rendered or
// downloaded the tile itself. It is false for a tile already on disk
// and for a singleflight follower, and it is what the tile rate limit
// charges on (TileResult.Cached is false for a follower too).
func (h *TileHandler) generateTile(ctx context.Context, style string, z, x, y int, scale uint8, format models.ImageFormat, tileSize int, served bool) (res *TileResult, ran bool, err error) {
	tileSize = renderer.NormalizeTileSize(tileSize)
	path := tileCachePath(style, z, x, y, scale, format, tileSize)

	start := time.Now()
	if _, err := os.Stat(path); err == nil {
		if served {
			h.statsController.TileServed(false, path, style)
			services.GlobalMetrics.RecordTileGenerate(style, services.TileSourceCache, time.Since(start).Seconds())
		} else {
			h.statsController.TileSeeded(path)
		}
		return &TileResult{Path: path, Cached: true}, false, nil
	}

	// singleflight: only one goroutine generates a given tile at a time.
	// Others wait and get the same result (or the same error). The
	// leader times its own work inside the callback; followers
	// piggyback on the leader's result and do not double-count.
	var sfSource string
	var sfStart time.Time
	// The shared generation must outlive the leader's request: a leader
	// that disconnects would otherwise fail every follower waiting on
	// the same tile (see CLAUDE.md, "Singleflight cancellation").
	genCtx := context.WithoutCancel(ctx)
	_, err, _ = h.sfg.Do(path, func() (any, error) {
		// Double-check cache inside singleflight (another request may
		// have populated it between our outer check and acquiring the
		// singleflight slot).
		if _, err := os.Stat(path); err == nil {
			return nil, nil
		}

		sfStart = time.Now()

		if extStyle := h.stylesController.GetExternalStyle(style); extStyle != nil {
			scaleString := ""
			if scale != 1 {
				scaleString = fmt.Sprintf("@%dx", scale)
			}
			tileURL := extStyle.URL
			tileURL = strings.ReplaceAll(tileURL, "{z}", strconv.Itoa(z))
			tileURL = strings.ReplaceAll(tileURL, "{x}", strconv.Itoa(x))
			tileURL = strings.ReplaceAll(tileURL, "{y}", strconv.Itoa(y))
			tileURL = strings.ReplaceAll(tileURL, "{scale}", strconv.FormatUint(uint64(scale), 10))
			tileURL = strings.ReplaceAll(tileURL, "{@scale}", scaleString)
			tileURL = strings.ReplaceAll(tileURL, "{format}", string(format))

			sfSource = services.TileSourceExternal
			// Configured, not Download: the URL is the external
			// style's, which an admin registered, and only the tile
			// numbers in it come from the request. Its host may be an
			// internal tile server.
			return nil, services.DownloadConfiguredFile(genCtx, tileURL, path, "image", services.AssetDownloadTimeout)
		}

		sfSource = services.TileSourceLocal
		encoded, err := h.renderer.Render(genCtx, renderer.Request{
			StyleID: style,
			Z:       z, X: x, Y: y,
			Scale:    scale,
			Format:   format,
			TileSize: tileSize,
		})
		if err != nil {
			return nil, err
		}
		return nil, fileutil.AtomicWriteFile(path, encoded, 0o644)
	})
	// The callback sets sfSource, and singleflight runs it in the
	// leader's own call only.
	ran = sfSource != ""
	if ran && served {
		services.GlobalMetrics.RecordTileGenerate(style, sfSource, time.Since(sfStart).Seconds())
	}

	if err != nil {
		return nil, ran, fmt.Errorf("failed to generate tile %s/%d/%d/%d: %w", style, z, x, y, err)
	}

	if served {
		h.statsController.TileServed(true, path, style)
	}
	return &TileResult{Path: path, Cached: false}, ran, nil
}

func (h *TileHandler) generateTileAndResponse(w http.ResponseWriter, r *http.Request, style string, z, x, y int, scale uint8, format models.ImageFormat, tileSize int) {
	startTime := time.Now()
	services.GlobalMetrics.IncrementInFlight("tile")
	defer services.GlobalMetrics.DecrementInFlight("tile")

	result, ran, err := h.generateTile(r.Context(), style, z, x, y, scale, format, tileSize, true)
	// The tile rate limit charges for a tile this request rendered or
	// downloaded. One served from the disk cache, or shared with the
	// request that was already generating it, is free.
	chargeRender(r, ran, err)
	if err != nil {
		// Client disconnects shouldn't be reported as server errors.
		if errors.Is(err, context.Canceled) {
			return
		}
		slog.Error("Failed to generate tile", "error", err, "style", style, "z", z, "x", x, "y", y)
		services.GlobalMetrics.RecordError("tile", "generation_failed")
		status := http.StatusInternalServerError
		if errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		// Generic body — internal error text may contain filesystem
		// paths or renderer internals that public callers shouldn't see.
		http.Error(w, "Failed to generate tile", status)
		return
	}

	duration := time.Since(startTime).Seconds()
	slog.Debug("Served tile", "cached", result.Cached)
	services.GlobalMetrics.RecordRequest("tile", style, result.Cached, duration)

	serveFile(w, r, result.Path)
}
