package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lenisko/rampardos/internal/models"
	"github.com/lenisko/rampardos/internal/services"
	"github.com/lenisko/rampardos/internal/utils"
	"golang.org/x/sync/singleflight"
)

const (
	// maxMultiComponents bounds the maps in one multistaticmap.
	maxMultiComponents = 16
	// maxMultiPixels bounds the rendered pixels of all its maps
	// together: the largest single staticmap (MaxStaticMapSide² at
	// MaxScale), so a multi never costs more than one staticmap may.
	maxMultiPixels = models.MaxStaticMapSide * models.MaxStaticMapSide * models.MaxScale * models.MaxScale
)

// renderedPixels is the pixel count a map renders: its logical size
// times scale² (scale 0 renders as 1).
func renderedPixels(m models.StaticMap) uint64 {
	scale := uint64(max(m.Scale, 1))
	return uint64(m.Width) * uint64(m.Height) * scale * scale
}

// MultiStaticMapHandler handles multi static map requests
type MultiStaticMapHandler struct {
	staticMapHandler *StaticMapHandler
	statsController  *services.StatsController
	sfg              singleflight.Group
}

// NewMultiStaticMapHandler creates a new multi static map handler
func NewMultiStaticMapHandler(staticMapHandler *StaticMapHandler, statsController *services.StatsController) *MultiStaticMapHandler {
	return &MultiStaticMapHandler{
		staticMapHandler: staticMapHandler,
		statsController:  statsController,
	}
}

// Get handles GET /multistaticmap
func (h *MultiStaticMapHandler) Get(w http.ResponseWriter, r *http.Request) {
	var multiStaticMap models.MultiStaticMap
	if err := parseMultiQueryParams(r, &multiStaticMap); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	h.handleRequest(w, r, multiStaticMap)
}

// Post handles POST /multistaticmap
func (h *MultiStaticMapHandler) Post(w http.ResponseWriter, r *http.Request) {
	var multiStaticMap models.MultiStaticMap
	if err := json.NewDecoder(r.Body).Decode(&multiStaticMap); err != nil {
		http.Error(w, "Invalid JSON body", http.StatusBadRequest)
		return
	}

	h.handleRequest(w, r, multiStaticMap)
}

// GetTemplate handles GET /multistaticmap/:template
func (h *MultiStaticMapHandler) GetTemplate(w http.ResponseWriter, r *http.Request) {
	template := chi.URLParam(r, "template")
	if template == "" {
		http.Error(w, "Missing template", http.StatusBadRequest)
		return
	}
	services.GlobalMetrics.RecordTemplateRender(template, "get", "multistaticmap")

	multiStaticMap, err := h.renderTemplate(r, template, r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	h.handleRequest(w, r, *multiStaticMap)
}

// PostTemplate handles POST /multistaticmap/:template
func (h *MultiStaticMapHandler) PostTemplate(w http.ResponseWriter, r *http.Request) {
	template := chi.URLParam(r, "template")
	if template == "" {
		http.Error(w, "Missing template", http.StatusBadRequest)
		return
	}
	services.GlobalMetrics.RecordTemplateRender(template, "post", "multistaticmap")

	var context map[string]any
	if err := json.NewDecoder(r.Body).Decode(&context); err != nil {
		http.Error(w, "Invalid JSON body", http.StatusBadRequest)
		return
	}

	multiStaticMap, err := h.renderTemplateWithContext(template, context)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	h.handleRequest(w, r, *multiStaticMap)
}

// GetPregenerated handles GET /multistaticmap/pregenerated/:id
func (h *MultiStaticMapHandler) GetPregenerated(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := services.SanitizeName(id); err != nil {
		http.Error(w, "Invalid id", http.StatusBadRequest)
		return
	}

	h.handlePregeneratedRequest(w, r, id)
}

// HandleRequest handles a multi static map request (exported for templates controller)
func (h *MultiStaticMapHandler) HandleRequest(w http.ResponseWriter, r *http.Request, multiStaticMap models.MultiStaticMap) {
	h.handleRequest(w, r, multiStaticMap)
}

func (h *MultiStaticMapHandler) handleRequest(w http.ResponseWriter, r *http.Request, multiStaticMap models.MultiStaticMap) {
	// Before Path(): the composite's format is interpolated into the
	// path ?pregenerate=true writes to, so an unsupported one is
	// refused before any path is built. Components carry their own
	// formats into their own paths and are checked below, next to
	// their size limits.
	if msg := multiStaticMap.FormatError(); msg != "" {
		services.GlobalMetrics.RecordValidationError("multistaticmap", "format")
		http.Error(w, msg, http.StatusBadRequest)
		return
	}

	path := multiStaticMap.Path()
	startTime := time.Now()

	services.GlobalMetrics.IncrementInFlight("multistaticmap")
	defer services.GlobalMetrics.DecrementInFlight("multistaticmap")

	nocache := r.URL.Query().Get("nocache") == "true"
	pregenerate := r.URL.Query().Get("pregenerate") == "true"
	ttlStr := r.URL.Query().Get("ttl")
	var ttlSeconds int
	if ttlStr != "" {
		ttlSeconds, _ = strconv.Atoi(ttlStr)
	}
	if nocache && pregenerate && ttlSeconds == 0 {
		// nocache+pregenerate: force fresh, but the returned URL still
		// needs time for the consumer to fetch the file.
		ttlSeconds = 30
	}

	// Conditional GET short-circuit. Same contract as the staticmap
	// path: URL → bytes is deterministic, so a matching If-None-Match
	// means the client already holds the bytes we would render. Skip
	// the entire generate+combine pipeline (more expensive than the
	// single-staticmap path because it composes N components) and
	// return 304. Pregenerate excluded — its 200 response is JSON,
	// not the image.
	if !pregenerate {
		setStaticMapCacheHeaders(w, path)
		if servedNotModified(w, r) {
			return
		}
	}

	// Collect all maps to generate. Components skip the single
	// staticmap handler's validation, so the size limits are checked
	// here: an unbounded scale or size would let one request render a
	// frame of gigabytes. Each component's format is checked for the
	// same reason: a component has its own Path() and BasePath(), so
	// its format reaches a filesystem path of its own.
	var mapsToGenerate []models.StaticMap
	var totalPixels uint64
	for _, grid := range multiStaticMap.Grid {
		for _, m := range grid.Maps {
			if msg := m.Map.FormatError(); msg != "" {
				services.GlobalMetrics.RecordValidationError("multistaticmap", "format")
				http.Error(w, msg, http.StatusBadRequest)
				return
			}
			// A component's markers are read from Markers/ like a
			// staticmap's, so a name leaving that folder is refused here
			// as well.
			if msg := m.Map.MarkerError(); msg != "" {
				services.GlobalMetrics.RecordValidationError("multistaticmap", "marker")
				http.Error(w, msg, http.StatusBadRequest)
				return
			}
			if msg := m.Map.SizeError(); msg != "" {
				services.GlobalMetrics.RecordError("multistaticmap", sizeErrorLabel(m.Map))
				http.Error(w, msg, http.StatusBadRequest)
				return
			}
			// The staticmap handler's style check is skipped as well,
			// and a component's style is joined into paths as it is
			// written. The renderer refused "basic/." only once it
			// was building a pool for it: a failed render, logged,
			// charged and answered with a 500, for what is a bad
			// parameter.
			if !models.ValidStyleID(m.Map.Style) {
				services.GlobalMetrics.RecordValidationError("multistaticmap", "style")
				http.Error(w, "Invalid style name", http.StatusBadRequest)
				return
			}
			mapsToGenerate = append(mapsToGenerate, m.Map)
			totalPixels += renderedPixels(m.Map)
		}
	}
	// Each component passing SizeError is not enough: their number was
	// unbounded, and eight maximal ones asked for ~8 GiB. A multi may
	// cost at most what the largest single staticmap does.
	if len(mapsToGenerate) > maxMultiComponents {
		services.GlobalMetrics.RecordError("multistaticmap", "too_many_maps")
		http.Error(w, fmt.Sprintf("Too many maps (max %d)", maxMultiComponents), http.StatusBadRequest)
		return
	}
	if totalPixels > maxMultiPixels {
		services.GlobalMetrics.RecordError("multistaticmap", "dimensions_too_large")
		http.Error(w, fmt.Sprintf("Maps too large together (max %d rendered pixels)", uint64(maxMultiPixels)), http.StatusBadRequest)
		return
	}
	mapCount := len(mapsToGenerate)

	// singleflight: deduplicate the entire generate+combine operation
	// for identical multistaticmap requests. Detach the caller's
	// cancellation so a leader disconnect does not abort the shared
	// composite render for concurrent followers. sfgResult carries
	// the cached flag back out so the handler can populate
	// rampardos_cache_hits_total{type="multistaticmap"} correctly.
	type sfgResult struct {
		img    image.Image
		cached bool
	}
	genCtx := context.WithoutCancel(r.Context())
	// rendered: this request ran the composition itself. singleflight
	// runs the callback in the leader's own call only, so a follower
	// sharing the result leaves it false — and is not charged, where
	// its cached=false would have billed every joiner for one render.
	rendered := false
	v, sfErr, _ := h.sfg.Do(path, func() (any, error) {
		if !nocache && services.GlobalCompositeImageCache != nil {
			if cached, ok := services.GlobalCompositeImageCache.Get(services.CompositeKindMulti, path); ok {
				return sfgResult{img: cached, cached: true}, nil
			}
		}
		rendered = true

		componentImages := make([]image.Image, len(mapsToGenerate))
		var wg sync.WaitGroup
		var genErr error
		var errOnce sync.Once
		sem := make(chan struct{}, 5)

		for i, staticMap := range mapsToGenerate {
			wg.Add(1)
			go func(idx int, sm models.StaticMap) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				img, _, err := h.staticMapHandler.GenerateStaticMap(genCtx, sm, nocache)
				if err != nil {
					errOnce.Do(func() { genErr = err })
					return
				}
				componentImages[idx] = img
			}(i, staticMap)
		}
		wg.Wait()

		if genErr != nil {
			return nil, genErr
		}

		composed, err := utils.GenerateMultiStaticMapFromImages(multiStaticMap, componentImages)
		if err != nil {
			return nil, err
		}
		if services.GlobalCompositeImageCache != nil {
			services.GlobalCompositeImageCache.Add(services.CompositeKindMulti, path, composed)
		}
		return sfgResult{img: composed, cached: false}, nil
	})

	// Same contract as the staticmap path: only work this request ran
	// is charged — and a composition that failed is still work it ran.
	chargeRender(r, rendered, sfErr)
	if sfErr != nil {
		slog.Error("Failed to generate multi-static map", "error", sfErr)
		services.GlobalMetrics.RecordError("multistaticmap", "generation_failed")
		http.Error(w, sfErr.Error(), http.StatusInternalServerError)
		return
	}
	res := v.(sfgResult)
	composed := res.img
	cached := res.cached
	encoded, err := utils.EncodeImage(composed, filepath.Ext(path))
	if err != nil {
		slog.Error("Failed to encode multi-static map", "error", err)
		services.GlobalMetrics.RecordError("multistaticmap", "encode_failed")
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	duration := time.Since(startTime).Seconds()
	h.statsController.StaticMapServed(!cached, path, "multi")
	services.GlobalMetrics.RecordRequest("multistaticmap", "multi", cached, duration)

	ttl := effectiveTTL(ttlSeconds)
	slog.Debug("Served multi-static map", "file", filepath.Base(path), "maps", mapCount, "duration", duration, "ttl", ttlSeconds, "nocache", nocache)
	h.generateResponse(w, r, multiStaticMap, path, encoded, ttl, path)
}

func (h *MultiStaticMapHandler) handlePregeneratedRequest(w http.ResponseWriter, r *http.Request, id string) {
	path := fmt.Sprintf("Cache/StaticMulti/%s", id)
	regeneratablePath := fmt.Sprintf("Cache/Regeneratable/%s.json", filepath.Base(path))

	// Check if exists
	if _, err := os.Stat(path); err == nil {
		slog.Debug("Served multi-static map (pregenerated)")
		serveFile(w, r, path)
		return
	}

	// Check for regeneratable
	if _, err := os.Stat(regeneratablePath); os.IsNotExist(err) {
		http.Error(w, "No regeneratable found with this id", http.StatusNotFound)
		return
	}

	// Load and regenerate
	data, err := os.ReadFile(regeneratablePath)
	if err != nil {
		http.Error(w, "Failed to read regeneratable", http.StatusInternalServerError)
		return
	}

	var multiStaticMap models.MultiStaticMap
	if err := json.Unmarshal(data, &multiStaticMap); err != nil {
		http.Error(w, "Failed to parse regeneratable", http.StatusInternalServerError)
		return
	}

	h.handleRequest(w, r, multiStaticMap)
}

func (h *MultiStaticMapHandler) generateResponse(w http.ResponseWriter, r *http.Request, multiStaticMap models.MultiStaticMap, path string, encoded []byte, ttl time.Duration, basePath string) {
	if handlePregenerateResponseBytes(w, r, path, multiStaticMap, encoded, ttl, basePath) {
		return
	}
	serveStaticMapBytes(w, r, path, encoded)
}

func (h *MultiStaticMapHandler) renderTemplate(_ *http.Request, template string, params map[string][]string) (*models.MultiStaticMap, error) {
	context := make(map[string]any)
	for k, v := range params {
		if len(v) == 1 {
			context[k] = v[0]
		} else {
			context[k] = v
		}
	}
	return h.renderTemplateWithContext(template, context)
}

func (h *MultiStaticMapHandler) renderTemplateWithContext(templateName string, context map[string]any) (*models.MultiStaticMap, error) {
	var multiStaticMap models.MultiStaticMap
	if err := renderTemplateToStruct(templateName, context, &multiStaticMap, "multistaticmap_template"); err != nil {
		return nil, err
	}
	return &multiStaticMap, nil
}

func parseMultiQueryParams(r *http.Request, multiStaticMap *models.MultiStaticMap) error {
	gridJSON := r.URL.Query().Get("grid")
	if gridJSON == "" {
		return fmt.Errorf("missing grid parameter")
	}

	if err := json.Unmarshal([]byte(gridJSON), &multiStaticMap.Grid); err != nil {
		return fmt.Errorf("invalid grid JSON: %w", err)
	}

	return nil
}
