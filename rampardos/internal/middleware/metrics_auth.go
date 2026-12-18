package middleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/lenisko/rampardos/internal/services"
)

// MetricsAuth guards the Prometheus endpoint with a bearer token.
//
// The metrics are not neutral numbers: their labels carry style IDs,
// dataset names and the upstream hosts this server fetches from, and
// the renderer gauges describe the deployment's capacity. On a server
// whose only port is the public one, that is not something to hand to
// anybody who asks.
//
// An empty token closes the endpoint rather than opening it. A reader
// without the token cannot tell a guarded endpoint from a disabled one
// — both answer 404 — so scanning for it reveals nothing either way.
//
// Like the admin login, a refusal never sends WWW-Authenticate: a
// browser would answer with its own credentials dialog, and cache what
// it was given.
func MetricsAuth(token string, next http.Handler) http.Handler {
	if token == "" {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		})
	}
	// Hash once: comparing digests keeps the check independent of the
	// supplied value's length.
	want := sha256.Sum256([]byte(token))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !metricsTokenOK(r, want) {
			// Its own label: under the admin login's it read as
			// failed dashboard logins.
			if services.GlobalMetrics != nil {
				services.GlobalMetrics.RecordHTTPError("metrics_auth", http.StatusNotFound)
			}
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// metricsTokenOK accepts the token as a bearer credential, which is
// what Prometheus' own `authorization` scrape config sends.
func metricsTokenOK(r *http.Request, want [32]byte) bool {
	const prefix = "Bearer "
	h := r.Header.Get("Authorization")
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return false
	}
	got := sha256.Sum256([]byte(strings.TrimSpace(h[len(prefix):])))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}
