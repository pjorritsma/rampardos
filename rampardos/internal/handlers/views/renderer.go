package views

import (
	"bytes"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/lenisko/rampardos/internal/services"
	"github.com/lenisko/rampardos/internal/templates"
)

// TemplateRenderer handles HTML template rendering
// Each page template is parsed separately with base.html to avoid block name conflicts
type TemplateRenderer struct {
	funcMap   template.FuncMap
	templates map[string]*template.Template
}

// NewTemplateRenderer creates a template renderer from embedded templates
func NewTemplateRenderer() (*TemplateRenderer, error) {
	funcMap := template.FuncMap{
		"eq": func(a, b any) bool {
			return a == b
		},
		"upper": strings.ToUpper,
		"num":   formatCount,
		"initial": func(s string) string {
			for _, r := range s {
				return strings.ToUpper(string(r))
			}
			return "?"
		},
	}

	r := &TemplateRenderer{
		funcMap:   funcMap,
		templates: make(map[string]*template.Template),
	}

	// Read base template from embedded FS
	baseContent, err := fs.ReadFile(templates.FS, "base.html")
	if err != nil {
		return nil, err
	}

	// Parse each page template separately with base
	entries, err := fs.ReadDir(templates.FS, ".")
	if err != nil {
		return nil, err
	}

	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == "base.html" || entry.Name() == "embed.go" {
			continue
		}
		if len(entry.Name()) < 5 || entry.Name()[len(entry.Name())-5:] != ".html" {
			continue
		}

		pageContent, err := fs.ReadFile(templates.FS, entry.Name())
		if err != nil {
			return nil, err
		}

		// Parse base first, then page template (page overrides base's empty blocks)
		tmpl, err := template.New("base").Funcs(funcMap).Parse(string(baseContent))
		if err != nil {
			return nil, err
		}

		_, err = tmpl.New(entry.Name()).Parse(string(pageContent))
		if err != nil {
			return nil, err
		}

		r.templates[entry.Name()] = tmpl
	}

	return r, nil
}

// adminUsername is shown in the sidebar's account menu.
var adminUsername = "admin"

// SetAdminUsername sets the name the account menu shows.
func SetAdminUsername(name string) {
	if name != "" {
		adminUsername = name
	}
}

// BaseContext contains common fields for all page contexts
type BaseContext struct {
	DebugEnabled bool
	AdminUser    string
	// HideNav renders the page without the navigation bar (login page).
	HideNav bool
}

// NewBaseContext creates a BaseContext with current runtime settings
func NewBaseContext() BaseContext {
	debugEnabled := false
	if services.GlobalRuntimeSettings != nil {
		debugEnabled = services.GlobalRuntimeSettings.IsDebugEnabled()
	}
	return BaseContext{DebugEnabled: debugEnabled, AdminUser: adminUsername}
}

// Render renders a template with the given context
func (r *TemplateRenderer) Render(w http.ResponseWriter, name string, data any) {
	r.RenderStatus(w, name, http.StatusOK, data)
}

// RenderStatus renders a template with the given context and status code.
func (r *TemplateRenderer) RenderStatus(w http.ResponseWriter, name string, status int, data any) {
	tmpl, ok := r.templates[name]
	if !ok {
		slog.Error("Template not found", "name", name)
		http.Error(w, "Template not found", http.StatusInternalServerError)
		return
	}

	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "base", data); err != nil {
		slog.Error("Failed to render template", "name", name, "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

// formatCount groups thousands for display: 1234567 -> "1,234,567".
func formatCount(n uint64) string {
	s := strconv.FormatUint(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
