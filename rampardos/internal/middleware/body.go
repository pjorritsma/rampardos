package middleware

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

// MaxBody bounds a request body in size and in time, and hands the
// handler a body that is already in memory.
//
// The render routes are public and decode their body as JSON, which
// holds the whole value in memory: without a bound, a handful of
// requests could carry gigabytes. The render limiter caps how many
// requests a client has in flight, not how large each is. And the
// server sets no read timeout (a dataset upload on the admin side runs
// for as long as it takes), so a body that trickled in, or stopped,
// held its connection and its limiter claim with nothing to end it:
// the request deadline is on the context, which a blocked read does not
// watch.
//
// maxBytes <= 0 leaves the size unbounded, readTimeout <= 0 the time.
//
// The body is read here, not left to the handler. One place then
// answers an oversize or stalled body with a 413 or a 408, where each
// handler would report its failed decode as invalid JSON; and the read
// deadline covers the body and nothing after it, being lifted as soon as
// the body is in. net/http lifts it as well when a body is read to its
// end; this does not lean on that.
func MaxBody(maxBytes int64, readTimeout time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body == nil || r.Body == http.NoBody {
				next.ServeHTTP(w, r)
				return
			}
			rc := http.NewResponseController(w)
			if readTimeout > 0 {
				// Not supported by every ResponseWriter (a test
				// recorder has no connection); the size bound holds
				// either way.
				_ = rc.SetReadDeadline(time.Now().Add(readTimeout))
			}
			// On every refusal below the deadline stays and the
			// connection is closed after the answer: what the server
			// still reads from it before closing must not wait on the
			// client either.
			if maxBytes > 0 && r.ContentLength > maxBytes {
				// Announced too large: refuse without reading any of it.
				w.Header().Set("Connection", "close")
				http.Error(w, "Request body too large", http.StatusRequestEntityTooLarge)
				return
			}

			src := r.Body
			if maxBytes > 0 {
				// A chunked body announces no length, so it is counted
				// as it is read.
				src = http.MaxBytesReader(w, r.Body, maxBytes)
			}
			body, err := io.ReadAll(src)
			if err != nil {
				w.Header().Set("Connection", "close")
				var tooBig *http.MaxBytesError
				var netErr net.Error
				switch {
				case errors.As(err, &tooBig):
					http.Error(w, "Request body too large", http.StatusRequestEntityTooLarge)
				case errors.Is(err, os.ErrDeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
					http.Error(w, "Timed out reading the request body", http.StatusRequestTimeout)
				default:
					http.Error(w, "Failed to read request body", http.StatusBadRequest)
				}
				return
			}
			if readTimeout > 0 {
				// The deadline was for the body: the handler may take
				// longer.
				_ = rc.SetReadDeadline(time.Time{})
			}

			r.Body = io.NopCloser(bytes.NewReader(body))
			next.ServeHTTP(w, r)
		})
	}
}
