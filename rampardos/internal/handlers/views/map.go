package views

import (
	"net/http"

	"github.com/lenisko/rampardos/internal/services"
)

// MapView renders the map viewer and the tile cache page.
type MapView struct {
	stylesController *services.StylesController
	templates        *TemplateRenderer
	centerLat        float64
	centerLng        float64
}

// NewMapView creates the map view. The map opens on the styles preview
// centre (PREVIEW_LATITUDE / PREVIEW_LONGITUDE).
func NewMapView(stylesController *services.StylesController, templates *TemplateRenderer, lat, lng float64) *MapView {
	return &MapView{stylesController: stylesController, templates: templates, centerLat: lat, centerLng: lng}
}

// MapStyle is a style as the map page lists it.
type MapStyle struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	External bool   `json:"external"`
}

// MapContext is the template context for the map page.
type MapContext struct {
	BaseContext
	PageID               string
	PageName             string
	Styles               []MapStyle
	CenterLat            float64
	CenterLng            float64
	MaxSeedTiles         int
	MaxExternalSeedTiles int
}

// TileCacheContext is the template context for the tile cache page.
type TileCacheContext struct {
	BaseContext
	PageID   string
	PageName string
}

func (v *MapView) styles(r *http.Request) []MapStyle {
	list, _ := v.stylesController.GetStyles(r.Context())
	out := make([]MapStyle, 0, len(list))
	for _, s := range list {
		out = append(out, MapStyle{ID: s.ID, Name: s.Name, External: s.IsExternal()})
	}
	return out
}

// Render handles GET /admin/map
func (v *MapView) Render(w http.ResponseWriter, r *http.Request) {
	v.templates.Render(w, "map.html", MapContext{
		BaseContext:          NewBaseContext(),
		PageID:               "map",
		PageName:             "Map",
		Styles:               v.styles(r),
		CenterLat:            v.centerLat,
		CenterLng:            v.centerLng,
		MaxSeedTiles:         services.MaxSeedTiles,
		MaxExternalSeedTiles: services.MaxExternalSeedTiles,
	})
}

// RenderTileCache handles GET /admin/tiles
func (v *MapView) RenderTileCache(w http.ResponseWriter, r *http.Request) {
	v.templates.Render(w, "tiles.html", TileCacheContext{
		BaseContext: NewBaseContext(),
		PageID:      "tiles",
		PageName:    "Tile cache",
	})
}
