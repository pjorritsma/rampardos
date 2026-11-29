package services

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	_ "github.com/mattn/go-sqlite3"
)

// MBTilesInfo is what the admin dashboard shows about a dataset: the
// mbtiles metadata table, parsed where the spec gives it a shape.
type MBTilesInfo struct {
	Name         string    `json:"name"`
	FileName     string    `json:"fileName"`
	FileSize     int64     `json:"fileSize"`
	Format       string    `json:"format,omitempty"`
	Type         string    `json:"type,omitempty"`
	Version      string    `json:"version,omitempty"`
	Description  string    `json:"description,omitempty"`
	Attribution  string    `json:"attribution,omitempty"`
	MinZoom      *int      `json:"minzoom,omitempty"`
	MaxZoom      *int      `json:"maxzoom,omitempty"`
	Bounds       []float64 `json:"bounds,omitempty"` // west, south, east, north
	Center       []float64 `json:"center,omitempty"` // lon, lat, zoom
	VectorLayers []string  `json:"vectorLayers,omitempty"`
}

// ReadMBTilesInfo reads the metadata of an mbtiles file without
// touching its tiles table, so it is cheap even for a planet dump.
func ReadMBTilesInfo(path string) (*MBTilesInfo, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// Read-only: the file may be the live dataset the renderer serves.
	dsn := (&url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro"}).String()
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	rows, err := db.Query("SELECT name, value FROM metadata")
	if err != nil {
		return nil, fmt.Errorf("read mbtiles metadata: %w", err)
	}
	defer rows.Close()
	meta := make(map[string]string)
	for rows.Next() {
		var name, value sql.NullString
		if err := rows.Scan(&name, &value); err != nil {
			return nil, err
		}
		meta[name.String] = value.String
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	info := parseMBTilesMetadata(meta)
	info.FileName = filepath.Base(path)
	info.FileSize = st.Size()
	return info, nil
}

func parseMBTilesMetadata(meta map[string]string) *MBTilesInfo {
	info := &MBTilesInfo{
		Name:        meta["name"],
		Format:      meta["format"],
		Type:        meta["type"],
		Version:     meta["version"],
		Description: meta["description"],
		Attribution: meta["attribution"],
	}
	if v, err := strconv.Atoi(strings.TrimSpace(meta["minzoom"])); err == nil {
		info.MinZoom = &v
	}
	if v, err := strconv.Atoi(strings.TrimSpace(meta["maxzoom"])); err == nil {
		info.MaxZoom = &v
	}
	if b := parseFloats(meta["bounds"]); len(b) == 4 {
		info.Bounds = b
	}
	if c := parseFloats(meta["center"]); len(c) >= 2 {
		info.Center = c
	}
	// Vector mbtiles keep their layer list in a JSON blob.
	if js := meta["json"]; js != "" {
		var doc struct {
			VectorLayers []struct {
				ID string `json:"id"`
			} `json:"vector_layers"`
		}
		if json.Unmarshal([]byte(js), &doc) == nil {
			for _, l := range doc.VectorLayers {
				if l.ID != "" {
					info.VectorLayers = append(info.VectorLayers, l.ID)
				}
			}
		}
	}
	return info
}

func parseFloats(s string) []float64 {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]float64, 0, len(parts))
	for _, p := range parts {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil {
			return nil
		}
		out = append(out, f)
	}
	return out
}

// GetDatasetInfo returns the metadata of one dataset in the list folder.
func (dc *DatasetsController) GetDatasetInfo(name string) (*MBTilesInfo, error) {
	sanitized, err := SanitizeName(name)
	if err != nil {
		return nil, err
	}
	info, err := ReadMBTilesInfo(filepath.Join(dc.listFolder, sanitized+".mbtiles"))
	if err != nil {
		return nil, err
	}
	if info.Name == "" {
		info.Name = sanitized
	}
	return info, nil
}
