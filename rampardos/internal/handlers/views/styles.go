package views

import (
	"net/http"

	"github.com/lenisko/rampardos/internal/models"
	"github.com/lenisko/rampardos/internal/services"
)

// StylesView renders style pages
type StylesView struct {
	stylesController *services.StylesController
	templates        *TemplateRenderer
	previewLatitude  float64
	previewLongitude float64
	contentVersion   func() int64
}

// NewStylesView creates a new styles view. previewLat/Lng set the
// centre of the thumbnail renders on /admin/styles; they're wired
// from PREVIEW_LATITUDE/PREVIEW_LONGITUDE via the config loader.
// contentVersion versions the thumbnail URLs: staticmap responses are
// cached for a year, so a reload must change the URL to refresh them.
func NewStylesView(stylesController *services.StylesController, templates *TemplateRenderer, previewLat, previewLng float64, contentVersion func() int64) *StylesView {
	return &StylesView{
		stylesController: stylesController,
		templates:        templates,
		previewLatitude:  previewLat,
		previewLongitude: previewLng,
		contentVersion:   contentVersion,
	}
}

// StylesContext is the template context for styles page
type StylesContext struct {
	BaseContext
	PageID           string
	PageName         string
	Styles           []models.Style
	PreviewLatitude  float64
	PreviewLongitude float64
	ContentVersion   int64
}

// StylesAddExternalContext is the template context for add external style page
type StylesAddExternalContext struct {
	BaseContext
	PageID   string
	PageName string
}

// StylesAddLocalContext is the template context for add local style page
type StylesAddLocalContext struct {
	BaseContext
	PageID   string
	PageName string
}

// Render handles GET /admin/styles
func (v *StylesView) Render(w http.ResponseWriter, r *http.Request) {
	styles, _ := v.stylesController.GetStylesWithAnalysis(r.Context())

	ctx := StylesContext{
		BaseContext:      NewBaseContext(),
		PageID:           "styles",
		PageName:         "Styles",
		Styles:           styles,
		PreviewLatitude:  v.previewLatitude,
		PreviewLongitude: v.previewLongitude,
		ContentVersion:   v.contentVersion(),
	}

	v.templates.Render(w, "styles.html", ctx)
}

// RenderAddExternal handles GET /admin/styles/external/add
func (v *StylesView) RenderAddExternal(w http.ResponseWriter, r *http.Request) {
	ctx := StylesAddExternalContext{
		BaseContext: NewBaseContext(),
		PageID:      "styles",
		PageName:    "Add External Style",
	}

	v.templates.Render(w, "styles_add_external.html", ctx)
}

// RenderAddLocal handles GET /admin/styles/local/add
func (v *StylesView) RenderAddLocal(w http.ResponseWriter, r *http.Request) {
	ctx := StylesAddLocalContext{
		BaseContext: NewBaseContext(),
		PageID:      "styles",
		PageName:    "Add Local Style",
	}

	v.templates.Render(w, "styles_add_local.html", ctx)
}
