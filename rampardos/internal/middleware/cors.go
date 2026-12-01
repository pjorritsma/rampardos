package middleware

import (
	"net/http"
	"slices"
	"strings"
)

// CORS lets browser clients on other origins read public responses:
// tiles, TileJSON and the style list. MapLibre GL and OpenLayers'
// WebGL layers fetch raster tiles instead of using <img>, so without it
// they cannot show this server's tiles at all.
//
// origins is "*" or a list of exact origins (scheme://host[:port]); an
// empty list disables the middleware. Credentials are never allowed:
// the routes it wraps are public, so a wildcard exposes nothing a
// server-side fetch could not get. Keep it off the admin routes.
func CORS(origins []string) func(http.Handler) http.Handler {
	if len(origins) == 0 {
		return func(next http.Handler) http.Handler { return next }
	}
	wildcard := slices.Contains(origins, "*")
	allowed := make(map[string]bool, len(origins))
	for _, o := range origins {
		allowed[strings.TrimSuffix(o, "/")] = true
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			origin := r.Header.Get("Origin")
			if wildcard {
				h.Set("Access-Control-Allow-Origin", "*")
			} else {
				// The answer depends on Origin: shared caches must
				// not hand one origin's response to another.
				h.Add("Vary", "Origin")
				if origin != "" && allowed[origin] {
					h.Set("Access-Control-Allow-Origin", origin)
				}
			}

			if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
				h.Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
				if req := r.Header.Get("Access-Control-Request-Headers"); req != "" {
					h.Set("Access-Control-Allow-Headers", req)
				}
				h.Set("Access-Control-Max-Age", "86400")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ParseOrigins splits a comma-separated CORS_ALLOWED_ORIGINS value.
// "off" or "none" (or nothing) disables CORS.
func ParseOrigins(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" || strings.EqualFold(s, "off") || strings.EqualFold(s, "none") {
		return nil
	}
	var out []string
	for _, o := range strings.Split(s, ",") {
		if o = strings.TrimSuffix(strings.TrimSpace(o), "/"); o != "" {
			out = append(out, o)
		}
	}
	return out
}
