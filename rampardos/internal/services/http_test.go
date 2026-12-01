package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	go func() {
		done <- DownloadFile(context.WithoutCancel(context.Background()), srv.URL, path, "image", 300*time.Millisecond)
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("stalled download succeeded")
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
