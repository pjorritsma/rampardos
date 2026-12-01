package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lenisko/rampardos/internal/services"
	"github.com/lenisko/rampardos/internal/services/renderer"
)

// DatasetsHandler handles dataset-related requests
type DatasetsHandler struct {
	datasetsController *services.DatasetsController
	downloadManager    *services.DownloadManager
	renderer           renderer.Renderer
}

// NewDatasetsHandler creates a new datasets handler
func NewDatasetsHandler(datasetsController *services.DatasetsController, r renderer.Renderer) *DatasetsHandler {
	h := &DatasetsHandler{
		datasetsController: datasetsController,
		renderer:           r,
	}

	// Create download manager with completion callback
	h.downloadManager = services.NewDownloadManager(func(name string, err error) {
		if err != nil {
			slog.Error("Download failed", "name", name, "error", err)
			return
		}

		slog.Info("Download complete, marking as uncombined", "name", name)
		h.datasetsController.MarkUncombined(name)
		h.datasetsController.UpdateDatasetSize(name)
	})

	return h
}

// DownloadRequest is the body of POST /admin/api/datasets/download.
type DownloadRequest struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// Download handles POST /admin/api/datasets/download: it starts a
// background download of an .mbtiles URL into the dataset list. Progress
// comes from GET /admin/api/datasets/downloads.
//
// A POST, not a WebSocket: a WebSocket opens with a GET, which
// CrossOriginProtection never checks, and this starts a download of up
// to a planet extract.
func (h *DatasetsHandler) Download(w http.ResponseWriter, r *http.Request) {
	var req DownloadRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	u, err := url.Parse(req.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		http.Error(w, "Invalid URL", http.StatusBadRequest)
		return
	}
	// Sanitize name to prevent path traversal
	sanitized, err := services.SanitizeName(strings.TrimSpace(req.Name))
	if err != nil {
		http.Error(w, "Invalid dataset name", http.StatusBadRequest)
		return
	}

	path := filepath.Join(h.datasetsController.GetListFolder(), sanitized+".mbtiles")
	if err := h.downloadManager.StartDownload(sanitized, req.URL, path); err != nil {
		slog.Error("Failed to start download", "error", err)
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}

	slog.Info("Download started in background", "name", sanitized)
	w.WriteHeader(http.StatusAccepted)
}

// GetDownloadStatus handles GET /admin/api/datasets/downloads
func (h *DatasetsHandler) GetDownloadStatus(w http.ResponseWriter, r *http.Request) {
	downloads := h.downloadManager.GetAllDownloads()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(downloads)
}

// GetDownloadManager returns the download manager for use by views
func (h *DatasetsHandler) GetDownloadManager() *services.DownloadManager {
	return h.downloadManager
}

// ClearDownload handles POST /admin/api/datasets/downloads/{name}/clear
func (h *DatasetsHandler) ClearDownload(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	h.downloadManager.ClearDownload(name)
	w.WriteHeader(http.StatusOK)
}

// CancelDownload handles POST /admin/api/datasets/downloads/{name}/cancel
func (h *DatasetsHandler) CancelDownload(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if err := h.downloadManager.CancelDownload(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	slog.Info("Download cancelled", "name", name)
	w.WriteHeader(http.StatusOK)
}

// CombineRequest represents the request body for combining datasets
type CombineRequest struct {
	Datasets []string `json:"datasets"`
}

// Combine handles POST /admin/api/datasets/combine
func (h *DatasetsHandler) Combine(w http.ResponseWriter, r *http.Request) {
	var req CombineRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if len(req.Datasets) < 2 {
		http.Error(w, "At least 2 datasets required", http.StatusBadRequest)
		return
	}

	slog.Info("Combining mbtiles", "datasets", req.Datasets)
	if err := h.datasetsController.CombineSelected(req.Datasets); err != nil {
		slog.Error("Combine failed", "error", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	h.datasetsController.ClearUncombined()
	slog.Info("Combine complete")
	w.WriteHeader(http.StatusOK)
}

// SetActive handles POST /admin/api/datasets/{name}/activate
func (h *DatasetsHandler) SetActive(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	slog.Info("Setting active dataset", "name", name)
	if err := h.datasetsController.SetActive(name); err != nil {
		slog.Error("SetActive failed", "error", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	slog.Info("Dataset activated", "name", name)
	w.WriteHeader(http.StatusOK)
}

// Delete handles DELETE /admin/api/datasets/{name}. A DELETE, not a
// WebSocket, so CrossOriginProtection checks it (see Download).
func (h *DatasetsHandler) Delete(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	slog.Info("Deleting dataset", "name", name)

	if err := h.datasetsController.DeleteDataset(name); err != nil {
		slog.Error("Delete failed", "error", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Clear from download manager to remove from UI
	h.downloadManager.ClearDownload(name)
	w.WriteHeader(http.StatusOK)
}

// ReloadTileserver handles POST /admin/api/datasets/reload-tileserver
func (h *DatasetsHandler) ReloadTileserver(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	if err := h.renderer.ReloadStyles(ctx); err != nil {
		slog.Error("Renderer reload failed", "error", err)
		http.Error(w, "Failed to reload renderer: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if cleaner := services.GetCacheCleaner("Tile"); cleaner != nil {
		cleaner.ScheduleDropAll()
	}
	slog.Info("Renderer reloaded")
	w.WriteHeader(http.StatusOK)
}

// Add handles POST /admin/api/datasets/add (file upload).
//
// mbtiles can be tens-to-hundreds of gigabytes (planet extracts). To
// avoid filling /tmp inside the container (Go's default multipart
// spool location), we bypass r.ParseMultipartForm and iterate the
// multipart body manually with r.MultipartReader. The file part is
// streamed straight into a spool file inside the datasets list
// folder — same filesystem as the final destination — so
// CommitDataset finalises via a single atomic rename, no copy.
//
// No MaxBytesReader cap: this is an admin endpoint and operators
// upload planet-scale extracts intentionally. The size guard is the
// operator's disk quota on the datasets volume.
func (h *DatasetsHandler) Add(w http.ResponseWriter, r *http.Request) {
	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "Expected multipart upload", http.StatusBadRequest)
		return
	}

	var (
		name      string
		spoolPath string
	)
	cleanup := func() {
		if spoolPath != "" {
			os.Remove(spoolPath)
		}
	}

	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			cleanup()
			http.Error(w, "Failed to read multipart body", http.StatusBadRequest)
			return
		}

		switch part.FormName() {
		case "name":
			// Bounded read — name is a short identifier; a 1KB cap
			// rejects pathological inputs without prejudging valid ones.
			buf, readErr := io.ReadAll(io.LimitReader(part, 1024))
			part.Close()
			if readErr != nil {
				cleanup()
				http.Error(w, "Failed to read name", http.StatusBadRequest)
				return
			}
			name = strings.TrimSpace(string(buf))
		case "file":
			if spoolPath != "" {
				// Reject duplicate "file" parts — silently overwriting
				// the first spool would leak it on disk.
				part.Close()
				cleanup()
				http.Error(w, "Multiple file parts", http.StatusBadRequest)
				return
			}
			spoolPath, err = h.datasetsController.SpoolUpload(part)
			part.Close()
			if err != nil {
				slog.Error("Spool dataset upload", "error", err)
				http.Error(w, "Failed to receive upload", http.StatusInternalServerError)
				return
			}
		default:
			part.Close()
		}
	}

	if name == "" {
		cleanup()
		http.Error(w, "Missing name", http.StatusBadRequest)
		return
	}
	if spoolPath == "" {
		http.Error(w, "Missing file", http.StatusBadRequest)
		return
	}

	if err := h.datasetsController.CommitDataset(name, spoolPath); err != nil {
		slog.Error("Commit dataset", "error", err, "name", name)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}
