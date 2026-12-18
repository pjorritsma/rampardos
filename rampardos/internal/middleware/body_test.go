package middleware

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// countingReader counts the bytes read from it and announces no length.
type countingReader struct {
	r    io.Reader
	read atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read.Add(int64(n))
	return n, err
}

func TestMaxBodyHandsOnABodyWithinTheLimit(t *testing.T) {
	const body = `{"style":"a"}`
	var got string
	h := MaxBody(64, time.Second)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		w.WriteHeader(http.StatusTeapot)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/staticmap", strings.NewReader(body)))
	if rec.Code != http.StatusTeapot || got != body {
		t.Fatalf("status = %d, handler body = %q; want 418 and the request's body", rec.Code, got)
	}
}

func TestMaxBodyLeavesBodylessRequestsAlone(t *testing.T) {
	called := false
	h := MaxBody(1, time.Second)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/staticmap?style=a", nil))
	if !called {
		t.Fatal("a GET without a body did not reach the handler")
	}
}

func TestMaxBodyRefusesAnOversizeBody(t *testing.T) {
	const limit = 16
	big := strings.Repeat("x", 4096)

	t.Run("announced", func(t *testing.T) {
		// Content-Length says it is too large: refused without a read.
		src := &countingReader{r: strings.NewReader(big)}
		r := httptest.NewRequest(http.MethodPost, "/staticmap", src)
		r.ContentLength = int64(len(big))
		called := false
		rec := httptest.NewRecorder()
		MaxBody(limit, time.Second)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })).ServeHTTP(rec, r)

		if rec.Code != http.StatusRequestEntityTooLarge || called {
			t.Fatalf("status = %d, handler called = %v; want 413 and no handler", rec.Code, called)
		}
		if n := src.read.Load(); n != 0 {
			t.Fatalf("read %d bytes of a body announced as too large", n)
		}
	})

	t.Run("chunked", func(t *testing.T) {
		// No length announced: counted while reading, and the read
		// stops near the limit, not at the end of the body.
		src := &countingReader{r: strings.NewReader(big)}
		r := httptest.NewRequest(http.MethodPost, "/staticmap", src)
		r.ContentLength = -1
		called := false
		rec := httptest.NewRecorder()
		MaxBody(limit, time.Second)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })).ServeHTTP(rec, r)

		if rec.Code != http.StatusRequestEntityTooLarge || called {
			t.Fatalf("status = %d, handler called = %v; want 413 and no handler", rec.Code, called)
		}
		if n := src.read.Load(); n >= int64(len(big)) {
			t.Fatalf("read all %d bytes of a body over the %d byte limit", n, limit)
		}
	})

	t.Run("unlimited", func(t *testing.T) {
		// 0 turns the size bound off.
		var got int
		r := httptest.NewRequest(http.MethodPost, "/staticmap", strings.NewReader(big))
		MaxBody(0, time.Second)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			got = len(b)
		})).ServeHTTP(httptest.NewRecorder(), r)
		if got != len(big) {
			t.Fatalf("handler read %d bytes, want %d", got, len(big))
		}
	})
}

// A body that stops arriving must not hold the request: the request
// deadline is on the context, which a blocked read does not watch. The
// logger wraps the ResponseWriter as it does in the server, so this also
// covers the read deadline reaching the connection through it.
func TestMaxBodyTimesOutAStalledBody(t *testing.T) {
	var called atomic.Bool
	srv := httptest.NewServer(RequestLogger()(MaxBody(1<<20, 150*time.Millisecond)(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called.Store(true) }))))
	defer srv.Close()

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// Ten bytes promised, three sent, then silence.
	fmt.Fprint(conn, "POST /staticmap HTTP/1.1\r\nHost: test\r\nContent-Length: 10\r\n\r\nabc")

	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no answer to a stalled body: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("status = %d, want 408", resp.StatusCode)
	}
	if called.Load() {
		t.Fatal("handler ran on half a body")
	}
}

// The read deadline bounds the body, not the request: a handler that
// works for longer than it must not have its context cancelled when the
// deadline passes.
func TestMaxBodyDeadlineDoesNotBoundTheHandler(t *testing.T) {
	const timeout = 100 * time.Millisecond
	srv := httptest.NewServer(RequestLogger()(MaxBody(1<<20, timeout)(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
				http.Error(w, "request cancelled: "+r.Context().Err().Error(), http.StatusInternalServerError)
			case <-time.After(4 * timeout):
				w.WriteHeader(http.StatusNoContent)
			}
		}))))
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/staticmap", "application/json", strings.NewReader(`{"style":"a"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		msg, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d (%s), want 204: the handler outlived the body's read deadline", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
}
