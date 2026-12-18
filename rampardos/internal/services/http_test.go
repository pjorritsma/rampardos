package services

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lenisko/rampardos/internal/config"
)

// An upstream that sends headers and then stalls the body must not hold a
// download forever: tile and marker downloads run detached from the
// request (WithoutCancel), so the timeout is their only bound.
func TestDownloadFileTimeoutBoundsStalledBody(t *testing.T) {
	InitMetrics()
	InitHTTPService(&config.Config{HTTPMaxConns: 4})

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	path := filepath.Join(t.TempDir(), "tile.png")
	done := make(chan error, 1)
	// Configured, so the loopback test server is reachable at all:
	// through DownloadFile the address is refused before any byte is
	// read, and the test passed without ever reaching the timeout.
	go func() {
		done <- DownloadConfiguredFile(context.WithoutCancel(context.Background()), srv.URL, path, "image", 300*time.Millisecond)
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("stalled download succeeded")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("stalled download failed with %v, want the timeout", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stalled download still running after 5s: the timeout does not bound the body")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("partial download left at the target path: %v", err)
	}
	if left, _ := filepath.Glob(path + ".tmp.*"); len(left) != 0 {
		t.Fatalf("temp files left behind: %v", left)
	}
}

// imageServer answers every request with a small "image".
func imageServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// An external style's tile URL is the admin's choice, so its host may
// be an internal tile server, named by IP literal or not. A marker URL
// naming that same server is a requester's choice and stays refused —
// also after the configured fetch has left a connection to it open,
// which a shared transport would have reused without dialling.
func TestConfiguredDownloadReachesAnInternalHost(t *testing.T) {
	InitMetrics()
	InitHTTPService(&config.Config{HTTPMaxConns: 4})
	srv := imageServer(t, "tile")
	dir := t.TempDir()

	if err := DownloadFile(context.Background(), srv.URL, filepath.Join(dir, "marker.png"), "", time.Second); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("requester URL on loopback: %v, want ErrBlockedAddress", err)
	}

	tile := filepath.Join(dir, "tile.png")
	if err := DownloadConfiguredFile(context.Background(), srv.URL, tile, "image", time.Second); err != nil {
		t.Fatalf("configured URL on loopback refused: %v", err)
	}
	if got, _ := os.ReadFile(tile); string(got) != "tile" {
		t.Fatalf("tile content %q, want %q", got, "tile")
	}

	err := DownloadFile(context.Background(), srv.URL, filepath.Join(dir, "marker.png"), "", time.Second)
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("requester URL after a configured fetch of the same server: %v, want ErrBlockedAddress", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "marker.png")); !os.IsNotExist(statErr) {
		t.Fatal("a refused marker download left a file")
	}
}

// Only the configured host itself is let through. Where it redirects to
// is not the admin's choice, so that hop is judged like a requester's
// URL: a tile server cannot send this server to an internal address.
func TestConfiguredDownloadRedirectElsewhereIsRefused(t *testing.T) {
	InitMetrics()
	InitHTTPService(&config.Config{HTTPMaxConns: 4})

	internal := imageServer(t, "secret")
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL, http.StatusFound) // http://127.0.0.1:port
	}))
	defer redirector.Close()

	// Configured by name, so the redirect target (the IP literal) is a
	// different host even though both are this machine.
	_, port, err := net.SplitHostPort(strings.TrimPrefix(redirector.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "tile.png")
	err = DownloadConfiguredFile(context.Background(), "http://localhost:"+port+"/", path, "image", 2*time.Second)
	if !errors.Is(err, ErrBlockedAddress) {
		got, _ := os.ReadFile(path)
		t.Fatalf("redirect off the configured host: err %v, file %q; want ErrBlockedAddress", err, got)
	}
}

// The exemption is the configured URL's host for that one fetch. It is
// not a property of the client: without it, the configured dialer
// refuses exactly what the ordinary one does.
func TestConfiguredDialerStillGuardsOtherHosts(t *testing.T) {
	srv := imageServer(t, "tile")
	addr := strings.TrimPrefix(srv.URL, "http://")
	dial := NewAssetHostPolicy("").ConfiguredDialContext(&net.Dialer{Timeout: 2 * time.Second})

	if conn, err := dial(context.Background(), "tcp", addr); err == nil {
		conn.Close()
		t.Fatal("configured dialer reached loopback with no configured host")
	}
	if conn, err := dial(withConfiguredHost(context.Background(), "tiles.internal"), "tcp", addr); err == nil {
		conn.Close()
		t.Fatal("configured dialer reached loopback for a fetch configured for another host")
	}
	conn, err := dial(withConfiguredHost(context.Background(), "127.0.0.1"), "tcp", addr)
	if err != nil {
		t.Fatalf("configured host refused: %v", err)
	}
	conn.Close()

	// And the ordinary dialer ignores the mark altogether.
	plain := NewAssetHostPolicy("").DialContext(&net.Dialer{Timeout: 2 * time.Second})
	if conn, err := plain(withConfiguredHost(context.Background(), "127.0.0.1"), "tcp", addr); err == nil {
		conn.Close()
		t.Fatal("the requester-facing dialer honoured a configured host")
	}
}

// lowerAssetLimit sets the download limit for one test.
func lowerAssetLimit(t *testing.T, n int64) {
	t.Helper()
	prev := assetMaxBytes
	assetMaxBytes = n
	t.Cleanup(func() { assetMaxBytes = prev })
}

// A download is bounded in size, not only in time: a marker URL is the
// requester's choice and could name anything, and 30 seconds of a fast
// upstream is gigabytes on the cache disk. Both ways a server can send
// a body are covered — with a length announced, and without.
func TestDownloadRefusesAnOversizedBody(t *testing.T) {
	InitMetrics()
	InitHTTPService(&config.Config{HTTPMaxConns: 4})
	lowerAssetLimit(t, 1024)

	body := strings.Repeat("x", 4096)
	// Announces its length and then sends nothing: the refusal has to
	// come from the header alone. Reading the body to find out would
	// run into the timeout instead.
	announced := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Length", "4096")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer announced.Close()
	streamed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		for i := 0; i < 4; i++ { // flushed, so chunked: no length up front
			_, _ = w.Write([]byte(body[:1024]))
			w.(http.Flusher).Flush()
		}
	}))
	defer streamed.Close()

	for name, url := range map[string]string{"announced": announced.URL, "streamed": streamed.URL} {
		path := filepath.Join(t.TempDir(), "marker.png")
		err := DownloadConfiguredFile(context.Background(), url, path, "image", 2*time.Second)
		if !errors.Is(err, ErrAssetTooLarge) {
			t.Errorf("%s: error %v, want ErrAssetTooLarge", name, err)
		}
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Errorf("%s: an oversized download was kept", name)
		}
		if left, _ := filepath.Glob(path + ".tmp.*"); len(left) != 0 {
			t.Errorf("%s: temp files left behind: %v", name, left)
		}
	}
}

// A file of exactly the limit is not over it.
func TestDownloadAcceptsABodyAtTheLimit(t *testing.T) {
	InitMetrics()
	InitHTTPService(&config.Config{HTTPMaxConns: 4})
	lowerAssetLimit(t, 1024)

	srv := imageServer(t, strings.Repeat("x", 1024))
	path := filepath.Join(t.TempDir(), "tile.png")
	if err := DownloadConfiguredFile(context.Background(), srv.URL, path, "image", 2*time.Second); err != nil {
		t.Fatalf("download at the limit refused: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Size() != 1024 {
		t.Fatalf("file: %v, %v; want 1024 bytes", info, err)
	}
}
