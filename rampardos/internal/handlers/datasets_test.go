package handlers

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/lenisko/rampardos/internal/services"
	"github.com/lenisko/rampardos/internal/services/renderer"
)

// Dataset download and delete are a POST and a DELETE, routed as in
// cmd/server, so CrossOriginProtection checks them; as WebSockets they
// opened with an unchecked GET.
func newDatasetsRouter(t *testing.T) (http.Handler, string) {
	t.Helper()
	dir := t.TempDir()
	dc := services.NewDatasetsController(dir, func() error { return nil })
	h := NewDatasetsHandler(dc, &renderer.Fake{})
	r := chi.NewRouter()
	r.Use(http.NewCrossOriginProtection().Handler)
	r.Post("/admin/api/datasets/download", h.Download)
	r.Delete("/admin/api/datasets/{name}", h.Delete)
	return r, filepath.Join(dir, "List")
}

func TestDatasetDeleteRemovesTheFile(t *testing.T) {
	r, list := newDatasetsRouter(t)
	path := filepath.Join(list, "belgium.mbtiles")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/admin/api/datasets/belgium", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("dataset file still there")
	}
}

func TestDatasetDeleteRefusesCrossSite(t *testing.T) {
	r, list := newDatasetsRouter(t)
	path := filepath.Join(list, "belgium.mbtiles")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodDelete, "/admin/api/datasets/belgium", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site delete: status %d, want 403", rec.Code)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("a cross-site request deleted the dataset")
	}
}

func TestDatasetDownloadValidatesInput(t *testing.T) {
	r, _ := newDatasetsRouter(t)
	for name, body := range map[string]string{
		"not json":    `name=x`,
		"bad name":    `{"name":"../etc","url":"https://example.com/x.mbtiles"}`,
		"file scheme": `{"name":"x","url":"file:///etc/passwd"}`,
		"no host":     `{"name":"x","url":"https:///x.mbtiles"}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/admin/api/datasets/download", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
}
