package services

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lenisko/rampardos/internal/models"
)

func TestStyleOfPrefersLongestKnownID(t *testing.T) {
	ids := []string{"osm-bright", "osm", "dark"} // sorted longest first, as sortedIDs does
	cases := map[string]string{
		"osm-bright-14-8420-5390-1.png":     "osm-bright",
		"osm-14-8420-5390-2.png":            "osm",
		"osm-14-8420-5390-1-256.webp":       "osm",
		"dark-0-0-0-1.png":                  "dark",
		"gone-14-1-1-1.png":                 otherStyle,
		"osm-bright-extra-14-1-1-1.png":     otherStyle,
		"osm-14-8420-5390-1.png.tmp-123456": otherStyle,
	}
	for name, want := range cases {
		if got, _ := styleOf(name, ids); got != want {
			t.Errorf("styleOf(%q) = %q, want %q", name, got, want)
		}
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTileCacheScanAndPurge(t *testing.T) {
	dir := t.TempDir()
	files := map[string]int{
		"osm-1-0-0-1.png":        10,
		"osm-2-1-1-1.png":        20,
		"osm-bright-1-0-0-1.png": 5,
		"old-3-1-1-1.png":        7,
	}
	for name, size := range files {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m := NewTileCacheManager(dir, func() []string { return []string{"osm", "osm-bright"} })

	if err := m.StartScan(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !m.Status().Running })
	st := m.Status()
	if st.TotalFiles != 4 || st.TotalBytes != 42 {
		t.Fatalf("totals = %d files / %d bytes", st.TotalFiles, st.TotalBytes)
	}
	got := map[string]TileCacheStyleUsage{}
	for _, u := range st.Styles {
		got[u.Style] = u
	}
	if got["osm"].Files != 2 || got["osm"].Bytes != 30 || got["osm-bright"].Files != 1 || got[otherStyle].Files != 1 {
		t.Fatalf("per style = %+v", st.Styles)
	}

	if err := m.StartPurge("osm"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !m.Status().Running })
	st = m.Status()
	if st.LastPurge == nil || st.LastPurge.Files != 2 || st.LastPurge.Bytes != 30 {
		t.Fatalf("purge result = %+v", st.LastPurge)
	}
	left, _ := os.ReadDir(dir)
	if len(left) != 2 {
		t.Fatalf("%d files left, want osm-bright and the orphan", len(left))
	}
	if _, err := os.Stat(filepath.Join(dir, "osm-bright-1-0-0-1.png")); err != nil {
		t.Fatal("purging osm removed an osm-bright tile")
	}
}

// A style lookup that fails after StartPurge's check must not turn every
// file into "unknown": the purge uses the IDs StartPurge checked.
func TestTileCachePurgeUnknownSurvivesLaterLookupFailure(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"osm-1-0-0-1.png", "osm-bright-1-0-0-1.png", "old-3-1-1-1.png"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int32
	m := NewTileCacheManager(dir, func() []string {
		if calls.Add(1) == 1 {
			return []string{"osm", "osm-bright"}
		}
		return nil // the style lookup fails from here on
	})

	if err := m.StartPurge(otherStyle); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !m.Status().Running })
	if st := m.Status(); st.LastPurge == nil || st.LastPurge.Files != 1 {
		t.Fatalf("purge result = %+v, want only the orphan removed", st.LastPurge)
	}
	for _, name := range []string{"osm-1-0-0-1.png", "osm-bright-1-0-0-1.png"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("purging unknown files removed %s", name)
		}
	}
}

func TestTileCachePurgeRefusesUnsafeInput(t *testing.T) {
	m := NewTileCacheManager(t.TempDir(), func() []string { return nil })
	if err := m.StartPurge("../etc"); err == nil {
		t.Fatal("accepted a path as style")
	}
	if err := m.StartPurge(otherStyle); err == nil {
		t.Fatal("purged unknown files with no styles known")
	}
}

func TestCountSeedTiles(t *testing.T) {
	world := SeedRequest{Bounds: [4]float64{-180, -85, 180, 85}, MinZoom: 0, MaxZoom: 2}
	if n := CountSeedTiles(world); n != 1+4+16 {
		t.Fatalf("world z0-2 = %d, want 21", n)
	}
	// A small box stays one tile at low zoom.
	box := SeedRequest{Bounds: [4]float64{5.10, 52.08, 5.12, 52.10}, MinZoom: 10, MaxZoom: 10}
	if n := CountSeedTiles(box); n != 1 {
		t.Fatalf("box z10 = %d, want 1", n)
	}
}

func TestSeedRequestValidate(t *testing.T) {
	bad := []SeedRequest{
		{Style: "", Bounds: [4]float64{0, 0, 1, 1}},
		{Style: "a/b", Bounds: [4]float64{0, 0, 1, 1}},
		{Style: "osm", Bounds: [4]float64{1, 0, 0, 1}},
		{Style: "osm", Bounds: [4]float64{0, 0, 1, 1}, MinZoom: 5, MaxZoom: 4},
		{Style: "osm", Bounds: [4]float64{0, 0, 1, 1}, TileSize: 300},
		{Style: "osm", Bounds: [4]float64{0, 0, 1, 1}, Scale: 9},
	}
	for i, r := range bad {
		if err := r.Validate(); err == nil {
			t.Errorf("case %d accepted: %+v", i, r)
		}
	}
	ok := SeedRequest{Style: "osm", Bounds: [4]float64{0, 0, 1, 1}, MinZoom: 3, MaxZoom: 5}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if ok.Scale != 1 || ok.TileSize != 512 || ok.Format != models.ImageFormatPNG || ok.Concurrency != 2 {
		t.Fatalf("defaults not filled: %+v", ok)
	}
}

func TestSeederRunsEveryTileOnce(t *testing.T) {
	var mu sync.Mutex
	seen := map[[3]int]int{}
	gen := func(ctx context.Context, style string, z, x, y int, scale uint8, format models.ImageFormat, tileSize int) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		seen[[3]int{z, x, y}]++
		if x == 0 && z == 2 {
			return false, errors.New("boom")
		}
		return z == 0, nil
	}
	s := NewTileSeeder(gen)
	total, err := s.Start(SeedRequest{Style: "osm", Bounds: [4]float64{-180, -85, 180, 85}, MinZoom: 0, MaxZoom: 2, Concurrency: 3})
	if err != nil || total != 21 {
		t.Fatalf("start: total %d err %v", total, err)
	}
	waitFor(t, func() bool { return !s.Status().Running })
	st := s.Status()
	if st.Done != 21 || st.Cached != 1 || st.Failed != 4 || st.Generated != 16 || st.LastError == "" {
		t.Fatalf("status = %+v", st)
	}
	for k, n := range seen {
		if n != 1 {
			t.Fatalf("tile %v generated %d times", k, n)
		}
	}
}

func TestSeederRefusesHugeJobsAndCancels(t *testing.T) {
	block := make(chan struct{})
	s := NewTileSeeder(func(ctx context.Context, _ string, _, _, _ int, _ uint8, _ models.ImageFormat, _ int) (bool, error) {
		select {
		case <-block:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		return false, nil
	})
	if _, err := s.Start(SeedRequest{Style: "osm", Bounds: [4]float64{-180, -85, 180, 85}, MinZoom: 0, MaxZoom: 12}); err == nil {
		t.Fatal("accepted a planet-wide z12 job")
	}
	if _, err := s.Start(SeedRequest{Style: "osm", Bounds: [4]float64{-180, -85, 180, 85}, MinZoom: 0, MaxZoom: 4}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Start(SeedRequest{Style: "osm", Bounds: [4]float64{0, 0, 1, 1}}); !errors.Is(err, ErrSeedRunning) {
		t.Fatalf("second start while running: %v", err)
	}
	s.Cancel()
	waitFor(t, func() bool { return !s.Status().Running })
	if st := s.Status(); !st.Cancelled || st.Done >= st.Total {
		t.Fatalf("cancel: %+v", st)
	}
	close(block)
}

func TestReadMBTilesInfo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nl.mbtiles")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE metadata (name TEXT, value TEXT);
		INSERT INTO metadata VALUES ('name','Netherlands'),('format','pbf'),('minzoom','0'),('maxzoom','14'),
		('bounds','3.2,50.7,7.3,53.6'),('center','5.3,52.1,7'),('attribution','<a href="x">OSM</a>'),
		('json','{"vector_layers":[{"id":"water"},{"id":"roads"}]}');`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	info, err := ReadMBTilesInfo(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "Netherlands" || info.Format != "pbf" || *info.MinZoom != 0 || *info.MaxZoom != 14 ||
		len(info.Bounds) != 4 || info.Bounds[3] != 53.6 || len(info.VectorLayers) != 2 || info.FileSize == 0 {
		t.Fatalf("info = %+v", info)
	}
}

// GetDatasetInfo serves from a cache: a caller changing its result must
// not change what the next caller gets (TileJSON, coverage, seeding).
func TestGetDatasetInfoReturnsIndependentCopies(t *testing.T) {
	dc := NewDatasetsController(t.TempDir(), func() error { return nil })
	path := filepath.Join(dc.GetListFolder(), "nl.mbtiles")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE metadata (name TEXT, value TEXT);
		INSERT INTO metadata VALUES ('minzoom','0'),('maxzoom','14'),('bounds','3.2,50.7,7.3,53.6'),
		('center','5.3,52.1,7'),('json','{"vector_layers":[{"id":"water"}]}');`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ { // first read fills the cache, second is served from it
		info, err := dc.GetDatasetInfo("nl")
		if err != nil {
			t.Fatal(err)
		}
		if info.Bounds[0] != 3.2 || info.Center[0] != 5.3 || *info.MaxZoom != 14 || *info.MinZoom != 0 || info.VectorLayers[0] != "water" {
			t.Fatalf("read %d sees an earlier caller's changes: %+v", i, info)
		}
		info.Bounds[0], info.Center[0], *info.MaxZoom, *info.MinZoom, info.VectorLayers[0] = 0, 0, 99, 99, "changed"
	}
	info, err := dc.GetDatasetInfo("nl")
	if err != nil {
		t.Fatal(err)
	}
	if info.Bounds[0] != 3.2 || *info.MaxZoom != 14 || info.VectorLayers[0] != "water" {
		t.Fatalf("cached info changed by callers: %+v", info)
	}
}
