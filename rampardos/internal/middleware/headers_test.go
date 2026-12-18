package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNoSniff(t *testing.T) {
	rec := httptest.NewRecorder()
	NoSniff(okHandler).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/tile/a/1/2/3/1/png", nil))
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if rec.Code != http.StatusTeapot {
		t.Fatalf("status = %d: the handler did not run", rec.Code)
	}
}

func TestAdminHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	AdminHeaders(okHandler).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/stats", nil))

	h := rec.Header()
	if got := h.Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", got)
	}
	if got := h.Get("Content-Security-Policy"); !strings.Contains(got, "frame-ancestors 'none'") {
		t.Errorf("Content-Security-Policy = %q, want frame-ancestors 'none'", got)
	}
	if got := h.Get("Referrer-Policy"); got != "same-origin" {
		t.Errorf("Referrer-Policy = %q, want same-origin", got)
	}
	if got := h.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

// no-store is a default: the font preview sets its own Cache-Control so
// the browser may keep the file.
func TestAdminHeadersLetAHandlerChooseItsCaching(t *testing.T) {
	rec := httptest.NewRecorder()
	AdminHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "private, no-cache")
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/api/fonts/file/Roboto", nil))

	if got := rec.Header().Get("Cache-Control"); got != "private, no-cache" {
		t.Fatalf("Cache-Control = %q, want the handler's", got)
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q, want DENY", got)
	}
}
