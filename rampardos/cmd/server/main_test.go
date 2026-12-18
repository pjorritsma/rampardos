package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	custommw "github.com/lenisko/rampardos/internal/middleware"
	"github.com/lenisko/rampardos/internal/static"
)

// TestDetachRequestTimeoutStripsDeadline pins the pprof wiring
// invariant: the detachRequestTimeout middleware must hide the
// upstream REQUEST_TIMEOUT deadline from wrapped handlers so
// pprof.Profile / pprof.Trace can honour `?seconds=N` past the
// global timeout.
func TestDetachRequestTimeoutStripsDeadline(t *testing.T) {
	var observedDeadline bool
	handler := detachRequestTimeout(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, observedDeadline = r.Context().Deadline()
	}))

	req := httptest.NewRequest(http.MethodGet, pprofPath+"/profile?seconds=60", nil)
	ctx, cancel := context.WithTimeout(req.Context(), 10*time.Millisecond)
	defer cancel()
	req = req.WithContext(ctx)

	handler.ServeHTTP(httptest.NewRecorder(), req)

	if observedDeadline {
		t.Fatal("handler saw a deadline on ctx — detachRequestTimeout must strip the parent deadline")
	}
}

func TestWeakAdminPassword(t *testing.T) {
	for _, tc := range []struct {
		user, pass string
		weak       bool
	}{
		{"", "", false},                              // dashboard off: nothing to warn about
		{"admin", "", false},                         // off as well
		{"admin", "hunter2", true},                   // short
		{"administrator", "Administrator", true},     // the username
		{"admin", "eleven-char", true},               // one short of the minimum
		{"admin", "twelve-chars", false},             // the minimum
		{"admin", "X2vK9qLm4RtY7wPz8NbA3cDe", false}, // long and random
	} {
		if got := weakAdminPassword(tc.user, tc.pass) != ""; got != tc.weak {
			t.Errorf("weakAdminPassword(%q, %q): weak = %v, want %v", tc.user, tc.pass, got, tc.weak)
		}
	}
}

// pprofRouter mounts pprof the way main does: on the admin router,
// behind the login.
func pprofRouter() http.Handler {
	auth := custommw.NewAdminAuth(custommw.AdminAuthConfig{Username: "admin", Password: "secret"})
	r := chi.NewRouter()
	r.Route("/admin", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(auth.Middleware)
			mountPprof(r)
		})
	})
	return r
}

func pprofGet(h http.Handler, path string, login bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if login {
		req.SetBasicAuth("admin", "secret")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// pprof answered anyone at /debug/pprof. It is an admin route now.
func TestPprofNeedsTheAdminLogin(t *testing.T) {
	h := pprofRouter()

	for _, path := range []string{"/", "/goroutine?debug=1", "/heap", "/cmdline", "/profile?seconds=1", "/trace?seconds=1", "/symbol"} {
		rec := pprofGet(h, pprofPath+path, false)
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), custommw.LoginPath) {
			t.Errorf("%s without a login: status = %d, Location = %q; want a redirect to the login",
				path, rec.Code, rec.Header().Get("Location"))
		}
	}

	// The old, open location is gone.
	for _, path := range []string{"/debug/pprof/", "/debug/pprof/goroutine?debug=1", "/debug/pprof/cmdline"} {
		if rec := pprofGet(h, path, true); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", path, rec.Code)
		}
	}
}

// pprof.Index cuts the literal "/debug/pprof/" off the path to find the
// profile's name. Mounted under /admin without stripping that prefix,
// every profile URL answered with the index page.
func TestPprofServesProfilesUnderAdmin(t *testing.T) {
	h := pprofRouter()

	for path, want := range map[string]string{
		"/":                  "Types of profiles available",
		"/goroutine?debug=1": "goroutine profile:",
		"/heap?debug=1":      "heap profile:",
	} {
		rec := pprofGet(h, pprofPath+path, true)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			body := rec.Body.String()
			if len(body) > 200 {
				body = body[:200]
			}
			t.Errorf("%s: status = %d, body starts %q; want 200 with %q", path, rec.Code, body, want)
		}
	}
}

// /favicon.ico answered 204, so every tab showed the browser's blank icon.
func TestFaviconIsAnIcon(t *testing.T) {
	rec := httptest.NewRecorder()
	serveFavicon(rec, httptest.NewRequest(http.MethodGet, "/favicon.ico", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "image/x-icon" {
		t.Errorf("Content-Type = %q, want image/x-icon", got)
	}
	// An ICO file: reserved 0, type 1, then the number of images, each
	// with a 16-byte entry giving its size and where its data starts.
	ico := rec.Body.Bytes()
	if len(ico) < 6 || !bytes.Equal(ico[:4], []byte{0, 0, 1, 0}) {
		t.Fatalf("body is not an ICO file: starts % x", ico[:min(len(ico), 6)])
	}
	count := int(binary.LittleEndian.Uint16(ico[4:6]))
	if count == 0 || len(ico) < 6+16*count {
		t.Fatalf("ICO names %d images in %d bytes", count, len(ico))
	}
	png := []byte("\x89PNG\r\n\x1a\n")
	for i := range count {
		entry := ico[6+16*i : 6+16*(i+1)]
		size := int(binary.LittleEndian.Uint32(entry[8:12]))
		offset := int(binary.LittleEndian.Uint32(entry[12:16]))
		if offset+size > len(ico) {
			t.Fatalf("image %d runs past the end of the file", i)
		}
		if !bytes.HasPrefix(ico[offset:offset+size], png) {
			t.Errorf("image %d is not a PNG", i)
		}
	}
}

// The pages link to the SVG under /static, so it has to be in the embedded
// files and has to parse.
func TestFaviconSVGIsEmbedded(t *testing.T) {
	f, err := static.FS.Open("img/favicon.svg")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	dec := xml.NewDecoder(f)
	var root string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("favicon.svg does not parse: %v", err)
		}
		if el, ok := tok.(xml.StartElement); ok && root == "" {
			root = el.Name.Local
		}
	}
	if root != "svg" {
		t.Errorf("root element = %q, want svg", root)
	}
}
