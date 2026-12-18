package middleware

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lenisko/rampardos/internal/services"
)

// captureDebug turns debug mode on and returns what the body logger
// prints. The test's end restores both, and the default logger, which
// the runtime settings replace along with the level.
func captureDebug(t *testing.T) *bytes.Buffer {
	t.Helper()
	prevSettings, prevOut, prevLog := services.GlobalRuntimeSettings, debugOut, slog.Default()
	services.InitGlobalRuntimeSettings(true)
	var buf bytes.Buffer
	debugOut = &buf
	t.Cleanup(func() {
		services.GlobalRuntimeSettings, debugOut = prevSettings, prevOut
		slog.SetDefault(prevLog)
	})
	return &buf
}

// bodyEcho records the body the handler was given.
func bodyEcho(got *string, called *bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*got, *called = string(b), true
	})
}

// With debug on, the login form went to stdout: username and password.
// Nothing under /admin may be logged, wherever the logger is mounted.
func TestDebugRequestBodyNeverLogsAdminRequests(t *testing.T) {
	out := captureDebug(t)
	const form = "username=admin&password=hunter2-secret"

	for _, path := range []string{LoginPath, "/admin", "/admin/api/styles/external/add"} {
		var got string
		var called bool
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		DebugRequestBody()(bodyEcho(&got, &called)).ServeHTTP(httptest.NewRecorder(), r)

		if !called || got != form {
			t.Fatalf("%s: handler got body %q (called %v), want it untouched", path, got, called)
		}
		if out.Len() != 0 {
			t.Fatalf("%s: logged %q, want nothing", path, out.String())
		}
	}
}

func TestDebugRequestBodyLogsRenderBodies(t *testing.T) {
	out := captureDebug(t)
	const body = `{"style":"klokantech-basic","zoom":15}`

	var got string
	var called bool
	r := httptest.NewRequest(http.MethodPost, "/staticmap", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	DebugRequestBody()(bodyEcho(&got, &called)).ServeHTTP(httptest.NewRecorder(), r)

	if !called || got != body {
		t.Fatalf("handler got body %q (called %v), want the request's", got, called)
	}
	if logged := out.String(); !strings.Contains(logged, "POST /staticmap") || !strings.Contains(logged, body) {
		t.Fatalf("logged %q, want the method, path and body", logged)
	}
}

func TestDebugRequestBodyIsSilentWhenDebugIsOff(t *testing.T) {
	out := captureDebug(t)
	services.GlobalRuntimeSettings.SetDebugEnabled(false)

	var got string
	var called bool
	r := httptest.NewRequest(http.MethodPost, "/staticmap", strings.NewReader("{}"))
	DebugRequestBody()(bodyEcho(&got, &called)).ServeHTTP(httptest.NewRecorder(), r)

	if !called || got != "{}" || out.Len() != 0 {
		t.Fatalf("called %v, body %q, logged %q; want the body passed on and nothing logged", called, got, out.String())
	}
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

// A body the logger could not read is spent: the handler must not be
// handed the remains as if they were the request.
func TestDebugRequestBodyAnswersWhenTheBodyCannotBeRead(t *testing.T) {
	captureDebug(t)

	cases := []struct {
		name string
		body func(w http.ResponseWriter) io.ReadCloser
		want int
	}{
		{"too large", func(w http.ResponseWriter) io.ReadCloser {
			return http.MaxBytesReader(w, io.NopCloser(strings.NewReader("0123456789")), 4)
		}, http.StatusRequestEntityTooLarge},
		{"broken", func(http.ResponseWriter) io.ReadCloser {
			return io.NopCloser(failingReader{errors.New("connection reset")})
		}, http.StatusBadRequest},
	}
	for _, tc := range cases {
		var got string
		var called bool
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/staticmap", nil)
		r.Body = tc.body(rec)
		DebugRequestBody()(bodyEcho(&got, &called)).ServeHTTP(rec, r)

		if called {
			t.Fatalf("%s: handler ran with body %q", tc.name, got)
		}
		if rec.Code != tc.want {
			t.Fatalf("%s: status = %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
}
