package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"

	"github.com/go-chi/chi/v5"
	"github.com/lenisko/rampardos/internal/models"
	"github.com/lenisko/rampardos/internal/services"
	"github.com/lenisko/rampardos/internal/services/renderer"
)

// TilesAdminHandler serves the admin API for dataset details, the
// per-style tile cache and tile seeding.
type TilesAdminHandler struct {
	datasets *services.DatasetsController
	styles   *services.StylesController
	cache    *services.TileCacheManager
	seeder   *services.TileSeeder
}

// NewTilesAdminHandler wires the cache manager and seeder to the tile
// handler, so seeded tiles land exactly where /tile looks for them.
func NewTilesAdminHandler(datasets *services.DatasetsController, styles *services.StylesController, tiles *TileHandler) *TilesAdminHandler {
	styleIDs := func() []string {
		list, err := styles.GetStyles(context.Background())
		if err != nil {
			slog.Warn("Tile cache: listing styles failed", "error", err)
			return nil
		}
		ids := make([]string, 0, len(list))
		for _, s := range list {
			ids = append(ids, s.ID)
		}
		return ids
	}
	generate := func(ctx context.Context, style string, z, x, y int, scale uint8, format models.ImageFormat, tileSize int) (bool, error) {
		res, err := tiles.GenerateTile(ctx, style, z, x, y, scale, format, tileSize)
		if err != nil {
			return false, err
		}
		return res.Cached, nil
	}
	return &TilesAdminHandler{
		datasets: datasets,
		styles:   styles,
		cache:    services.NewTileCacheManager("Cache/Tile", styleIDs),
		seeder:   services.NewTileSeeder(generate),
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"reason": msg})
}

// DatasetInfo handles GET /admin/api/datasets/{name}/info
func (h *TilesAdminHandler) DatasetInfo(w http.ResponseWriter, r *http.Request) {
	info, err := h.datasets.GetDatasetInfo(chi.URLParam(r, "name"))
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, os.ErrNotExist) {
			status = http.StatusNotFound
		}
		writeJSONError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// DatasetInfos handles GET /admin/api/datasets/info: every dataset's
// metadata, for drawing coverage on the map.
func (h *TilesAdminHandler) DatasetInfos(w http.ResponseWriter, r *http.Request) {
	names, err := h.datasets.GetDatasets()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	type item struct {
		*services.MBTilesInfo
		Dataset string `json:"dataset"`
		Active  bool   `json:"active"`
		Error   string `json:"error,omitempty"`
	}
	out := make([]item, 0, len(names))
	for _, n := range names {
		it := item{Dataset: n, Active: h.datasets.IsDatasetActive(n)}
		info, err := h.datasets.GetDatasetInfo(n)
		if err != nil {
			it.Error = err.Error()
			it.MBTilesInfo = &services.MBTilesInfo{Name: n}
		} else {
			it.MBTilesInfo = info
		}
		out = append(out, it)
	}
	writeJSON(w, http.StatusOK, out)
}

// CacheStatus handles GET /admin/api/tiles/cache
func (h *TilesAdminHandler) CacheStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.cache.Status())
}

// CacheScan handles POST /admin/api/tiles/cache/scan
func (h *TilesAdminHandler) CacheScan(w http.ResponseWriter, r *http.Request) {
	if err := h.cache.StartScan(); err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, h.cache.Status())
}

// CachePurge handles DELETE /admin/api/tiles/cache/{style}
func (h *TilesAdminHandler) CachePurge(w http.ResponseWriter, r *http.Request) {
	err := h.cache.StartPurge(chi.URLParam(r, "style"))
	switch {
	case errors.Is(err, services.ErrTileCacheBusy):
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, h.cache.Status())
}

// SeedStatus handles GET /admin/api/tiles/seed
func (h *TilesAdminHandler) SeedStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.seeder.Status())
}

// seedPlan is a checked seed request with the limit that applies to it.
type seedPlan struct {
	req   services.SeedRequest
	limit int64
	// clipped is true when the request was limited to dataset coverage.
	clipped bool
}

// planSeed decodes and checks a seed request the way SeedStart runs
// it, so the estimate and the job agree. Every error is the client's.
func (h *TilesAdminHandler) planSeed(w http.ResponseWriter, r *http.Request) (seedPlan, error) {
	var req services.SeedRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		return seedPlan{}, fmt.Errorf("invalid JSON: %w", err)
	}
	if !h.styleExists(r.Context(), req.Style) {
		return seedPlan{}, errors.New("unknown style")
	}
	if err := req.Validate(); err != nil {
		return seedPlan{}, err
	}
	if h.styles.GetExternalStyle(req.Style) != nil {
		// External styles are proxied at the upstream's size; /tile
		// serves them only under the default (512) name.
		if req.TileSize != renderer.TileSizePx {
			return seedPlan{}, errors.New("tileSize is only supported for local styles")
		}
		// Downloads hit a third-party server: keep jobs small and
		// sequential. Its coverage is not the datasets'.
		req.Concurrency = 1
		req.ClipToCoverage = false
		return seedPlan{req: req, limit: services.MaxExternalSeedTiles}, nil
	}
	plan := seedPlan{limit: services.MaxSeedTiles}
	if req.ClipToCoverage {
		// Unknown coverage seeds the whole area rather than nothing.
		if infos, err := h.datasets.ActiveDatasetInfos(); err != nil {
			slog.Warn("Tile seed: reading dataset coverage failed, not clipping", "error", err)
		} else if rects, ok := services.CoverageOf(infos); ok {
			req.Coverage = rects
			plan.clipped = true
		}
	}
	plan.req = req
	return plan, nil
}

// SeedEstimate handles POST /admin/api/tiles/seed/estimate: how many
// tiles a seed request covers, with and without the coverage clip.
func (h *TilesAdminHandler) SeedEstimate(w http.ResponseWriter, r *http.Request) {
	plan, err := h.planSeed(w, r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	total := services.CountSeedTiles(plan.req)
	unclipped := total
	if plan.clipped {
		whole := plan.req
		whole.Coverage = nil
		unclipped = services.CountSeedTiles(whole)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"total":     total,
		"unclipped": unclipped,
		"limit":     plan.limit,
		"clipped":   plan.clipped,
	})
}

// SeedStart handles POST /admin/api/tiles/seed
func (h *TilesAdminHandler) SeedStart(w http.ResponseWriter, r *http.Request) {
	plan, err := h.planSeed(w, r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if plan.limit < services.MaxSeedTiles {
		if n := services.CountSeedTiles(plan.req); n > plan.limit {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"reason": fmt.Sprintf("%d tiles is more than the %d an external style may seed: its tiles are downloaded from a third-party server", n, plan.limit),
				"total":  n,
			})
			return
		}
	}
	total, err := h.seeder.Start(plan.req)
	switch {
	case errors.Is(err, services.ErrSeedRunning):
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeJSON(w, http.StatusBadRequest, map[string]any{"reason": err.Error(), "total": total})
		return
	}
	writeJSON(w, http.StatusAccepted, h.seeder.Status())
}

// SeedCancel handles POST /admin/api/tiles/seed/cancel
func (h *TilesAdminHandler) SeedCancel(w http.ResponseWriter, r *http.Request) {
	h.seeder.Cancel()
	writeJSON(w, http.StatusOK, h.seeder.Status())
}

func (h *TilesAdminHandler) styleExists(ctx context.Context, id string) bool {
	list, err := h.styles.GetStyles(ctx)
	if err != nil {
		return false
	}
	for _, s := range list {
		if s.ID == id {
			return true
		}
	}
	return false
}
