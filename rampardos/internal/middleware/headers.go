package middleware

import "net/http"

// adminCSP restricts what an admin page may be embedded in and where it
// may send a form. It names no script or style sources: the pages use
// inline scripts and handlers, which a script-src that is worth having
// would refuse.
const adminCSP = "frame-ancestors 'none'; base-uri 'self'; form-action 'self'; object-src 'none'"

// NoSniff tells browsers to believe the Content-Type of every response
// and not guess one from the bytes. This server stores and serves bytes
// that other people chose (uploaded fonts, marker images, upstream
// tiles), and a guessed type is how such a file becomes a page or a
// script on this origin.
func NoSniff(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

// AdminHeaders sets the response headers every admin route should carry.
//
//   - No framing. The session cookie is SameSite=Lax, which keeps it out
//     of a frame on another site but not out of one on a sibling
//     subdomain, and a click inside the framed dashboard is a same-origin
//     request that CrossOriginProtection lets through.
//   - No Referer to other sites: admin URLs name templates and styles.
//   - no-store, so a shared cache never keeps a logged-in page and the
//     browser does not show one from its history after logout. It is a
//     default: a handler that sets its own Cache-Control replaces it.
func AdminHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", adminCSP)
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}
