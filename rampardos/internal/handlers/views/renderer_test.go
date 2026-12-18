package views

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lenisko/rampardos/internal/middleware"
	"github.com/lenisko/rampardos/internal/models"
)

// html/template reports escaping errors (a branch ending in another
// context, an action in an unsupported spot) only when a page executes,
// so render every admin page once with representative data.
func TestAdminPagesRender(t *testing.T) {
	r, err := NewTemplateRenderer()
	if err != nil {
		t.Fatalf("NewTemplateRenderer: %v", err)
	}

	external := true
	base := BaseContext{DebugEnabled: true, AdminUser: "admin"}
	pages := map[string]any{
		"stats.html": StatsContext{
			BaseContext: base, PageID: "stats", PageName: "Stats",
			TileHitRatios: []CacheStatDisplay{{Key: "osm", Cached: 1, Total: 2, Percent: "50"}},
			CacheSizes:    []CacheSizeDisplay{{Folder: "Tile", Size: "1 MB"}},
			ErrorsByCategory: ErrorsByCategoryDisplay{
				HTTP: ErrorCategoryDisplay{Errors: []DailyErrorDisplay{{Date: "2026-01-01", Count: 3}}},
			},
		},
		"datasets.html": DatasetsContext{
			BaseContext: base, PageID: "datasets", PageName: "Datasets", IsCombined: true,
			Datasets: []DatasetItem{
				{Name: "a'b<c>", Status: "complete", IsActive: true},
				{Name: "dl", Status: "downloading", Progress: 42},
				{Name: "bad", Status: "error", Error: "it's <broken>"},
			},
		},
		"datasets_add.html": DatasetsAddContext{BaseContext: base, PageID: "datasets", OpenFreeMapURL: "https://x/20260101_x.mbtiles"},
		"fonts.html":        FontsContext{BaseContext: base, PageID: "fonts", Fonts: []string{"Noto Sans Regular"}},
		"fonts_add.html":    FontsAddContext{BaseContext: base, PageID: "fonts"},
		"styles.html": StylesContext{
			BaseContext: base, PageID: "styles", ContentVersion: 7,
			Styles: []models.Style{
				{ID: "basic", Name: "Basic", Analysis: &models.StyleAnalysis{}},
				{ID: "sat", Name: "Sat", External: &external},
			},
		},
		"styles_add_external.html": StylesAddExternalContext{BaseContext: base, PageID: "styles"},
		"styles_add_local.html":    StylesAddLocalContext{BaseContext: base, PageID: "styles"},
		"templates.html":           TemplatesListContext{BaseContext: base, PageID: "templates", Templates: []string{"pokemon"}},
		"templates_edit.html":      TemplatesEditContext{BaseContext: base, PageID: "templates", TemplateName: "pokemon", TemplateContent: "{}"},
		"convert.html":             ConvertContext{BaseContext: base, PageID: "convert"},
		"map.html": MapContext{
			BaseContext: base, PageID: "map", CenterLat: 52.1, CenterLng: 5.1,
			Styles: []MapStyle{{ID: "basic", Name: "Basic <b>"}, {ID: "sat", Name: "Sat", External: true}},
		},
		"tiles.html": TileCacheContext{BaseContext: base, PageID: "tiles"},
		"login.html": LoginContext{
			BaseContext:   BaseContext{HideNav: true},
			PageID:        "login",
			LoginPageData: middleware.LoginPageData{Next: "/admin/fonts", Username: "admin", Error: "Invalid"},
		},
	}

	for name, data := range pages {
		rec := httptest.NewRecorder()
		r.Render(rec, name, data)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status %d: %s", name, rec.Code, rec.Body.String())
			continue
		}
		body := rec.Body.String()
		for _, icon := range []string{`href="/favicon.ico"`, `href="/static/img/favicon.svg"`} {
			if !strings.Contains(body, `<link rel="icon" `+icon) {
				t.Errorf("%s: no icon link with %s", name, icon)
			}
		}
		if name == "login.html" {
			if strings.Contains(body, `href="/admin/datasets"`) {
				t.Errorf("login page shows the navigation bar")
			}
			continue
		}
		if !strings.Contains(body, `action="/admin/logout"`) {
			t.Errorf("%s: no logout control", name)
		}
		// /metrics wants a bearer token, which a browser cannot send:
		// the menu links to the copy behind the login.
		if strings.Contains(body, `href="/metrics"`) || !strings.Contains(body, `href="/admin/metrics"`) {
			t.Errorf("%s: the metrics link must point at /admin/metrics", name)
		}
	}

	// Every page template must be covered above.
	for name := range r.templates {
		if _, ok := pages[name]; !ok {
			t.Errorf("page %s is not rendered by this test", name)
		}
	}
}

func TestStylesPreviewURLIsVersioned(t *testing.T) {
	r, err := NewTemplateRenderer()
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	r.Render(rec, "styles.html", StylesContext{
		ContentVersion: 12345,
		Styles:         []models.Style{{ID: "basic", Name: "Basic"}},
	})
	body := rec.Body.String()
	if !strings.Contains(body, "v=12345") || !strings.Contains(body, `loading="lazy"`) {
		t.Fatalf("preview img not versioned/lazy:\n%s", body)
	}
}
