package views

import (
	"net/http"

	"github.com/lenisko/rampardos/internal/middleware"
)

// LoginContext is the template context for the login page.
type LoginContext struct {
	BaseContext
	PageID   string
	PageName string
	middleware.LoginPageData
}

// LoginRenderer returns the renderer AdminAuth uses for its login page.
func LoginRenderer(r *TemplateRenderer) middleware.LoginRenderer {
	return func(w http.ResponseWriter, status int, data middleware.LoginPageData) {
		r.RenderStatus(w, "login.html", status, LoginContext{
			BaseContext:   BaseContext{HideNav: true},
			PageID:        "login",
			PageName:      "Log in",
			LoginPageData: data,
		})
	}
}
