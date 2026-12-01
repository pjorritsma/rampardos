package services

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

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

// infoCacheEntry is a dataset's metadata, valid while the file keeps
// the size and modification time it had when it was read.
type infoCacheEntry struct {
	size    int64
	modTime time.Time
	info    MBTilesInfo
}

// mbtilesInfoCache keeps parsed metadata per file path. TileJSON reads
// it on every request, and opening SQLite for that each time is waste.
var mbtilesInfoCache sync.Map // path -> infoCacheEntry

// GetDatasetInfo returns the metadata of one dataset in the list folder.
// The result is a copy the caller may change.
func (dc *DatasetsController) GetDatasetInfo(name string) (*MBTilesInfo, error) {
	sanitized, err := SanitizeName(name)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dc.listFolder, sanitized+".mbtiles")
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if v, ok := mbtilesInfoCache.Load(path); ok {
		if e := v.(infoCacheEntry); e.size == st.Size() && e.modTime.Equal(st.ModTime()) {
			return e.info.clone(), nil
		}
	}
	info, err := ReadMBTilesInfo(path)
	if err != nil {
		return nil, err
	}
	if info.Name == "" {
		info.Name = sanitized
	}
	mbtilesInfoCache.Store(path, infoCacheEntry{size: st.Size(), modTime: st.ModTime(), info: *info})
	return info.clone(), nil
}

// clone copies i deeply. A struct copy alone shares the slices and the
// zoom pointers with the cached entry, so a caller changing its bounds
// would change every later TileJSON, coverage clip and seed estimate.
func (i MBTilesInfo) clone() *MBTilesInfo {
	c := i
	if i.MinZoom != nil {
		v := *i.MinZoom
		c.MinZoom = &v
	}
	if i.MaxZoom != nil {
		v := *i.MaxZoom
		c.MaxZoom = &v
	}
	c.Bounds = slices.Clone(i.Bounds)
	c.Center = slices.Clone(i.Center)
	c.VectorLayers = slices.Clone(i.VectorLayers)
	return &c
}

// IsDatasetActive reports whether the renderer serves name: it is the
// active dataset, or datasets are combined and name was not added
// since. A combine of selected datasets is not recorded, so then every
// dataset that predates it counts as active: callers use this to
// limit work to where there is data, and over-counting only limits
// less.
func (dc *DatasetsController) IsDatasetActive(name string) bool {
	dc.mu.RLock()
	defer dc.mu.RUnlock()
	if dc.isCombined {
		return !dc.uncombined[name]
	}
	return dc.activeDataset != "" && name == dc.activeDataset
}

// ActiveDatasetInfos returns the metadata of every active dataset (see
// IsDatasetActive). A dataset whose metadata cannot be read is
// reported as an error, so callers don't take a partial answer for
// the whole coverage.
func (dc *DatasetsController) ActiveDatasetInfos() ([]*MBTilesInfo, error) {
	names, err := dc.GetDatasets()
	if err != nil {
		return nil, err
	}
	var out []*MBTilesInfo
	for _, n := range names {
		if !dc.IsDatasetActive(n) {
			continue
		}
		info, err := dc.GetDatasetInfo(n)
		if err != nil {
			return nil, fmt.Errorf("dataset %s: %w", n, err)
		}
		out = append(out, info)
	}
	return out, nil
}

// CoverageOf returns the bounds of each dataset, as west, south, east,
// north. ok is false when the coverage is unknown: no datasets, or one
// without usable bounds (missing, or crossing the antimeridian). Then
// callers must not clip anything to it.
func CoverageOf(infos []*MBTilesInfo) (rects [][4]float64, ok bool) {
	if len(infos) == 0 {
		return nil, false
	}
	for _, in := range infos {
		b := in.Bounds
		if len(b) != 4 || b[0] < -180 || b[2] > 180 || b[0] >= b[2] || b[1] < -90 || b[3] > 90 || b[1] >= b[3] {
			return nil, false
		}
		rects = append(rects, [4]float64{b[0], b[1], b[2], b[3]})
	}
	return rects, true
}
