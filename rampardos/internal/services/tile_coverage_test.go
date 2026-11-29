package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/lenisko/rampardos/internal/models"
)

func TestCountSeedTilesClipsToCoverage(t *testing.T) {
	// The world at z2 is a 4×4 grid of 90°-wide tiles. Column 2 is
	// 0..90°E, row 1 is 0..66°N, row 2 is 0..66°S.
	world := SeedRequest{Bounds: [4]float64{-180, -85, 180, 85}, MinZoom: 2, MaxZoom: 2}

	one := world
	one.Coverage = [][4]float64{{10, 10, 20, 20}}
	if n := CountSeedTiles(one); n != 1 {
		t.Fatalf("one box = %d, want 1", n)
	}

	// Two overlapping boxes: the shared tile counts once.
	overlap := world
	overlap.Coverage = [][4]float64{{10, 10, 100, 20}, {50, 10, 60, 20}}
	if n := CountSeedTiles(overlap); n != 2 {
		t.Fatalf("overlapping boxes = %d, want 2", n)
	}

	// An L shape: column 2 rows 1-2, plus column 3 row 1.
	ell := world
	ell.Coverage = [][4]float64{{10, -20, 20, 20}, {10, 10, 100, 20}}
	if n := CountSeedTiles(ell); n != 3 {
		t.Fatalf("L shape = %d, want 3", n)
	}

	// Coverage outside the request: nothing.
	away := SeedRequest{Bounds: [4]float64{0, 0, 1, 1}, MinZoom: 5, MaxZoom: 8, Coverage: [][4]float64{{100, 10, 110, 20}}}
	if n := CountSeedTiles(away); n != 0 {
		t.Fatalf("disjoint coverage = %d, want 0", n)
	}
}

func TestSeederClipsToCoverage(t *testing.T) {
	var mu sync.Mutex
	seen := map[[3]int]int{}
	s := NewTileSeeder(func(_ context.Context, _ string, z, x, y int, _ uint8, _ models.ImageFormat, _ int) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		seen[[3]int{z, x, y}]++
		return false, nil
	})
	req := SeedRequest{Style: "osm", Bounds: [4]float64{-180, -85, 180, 85}, MinZoom: 2, MaxZoom: 2,
		Coverage: [][4]float64{{10, -20, 20, 20}, {10, 10, 100, 20}}}
	total, err := s.Start(req)
	if err != nil || total != 3 {
		t.Fatalf("start: total %d err %v", total, err)
	}
	waitFor(t, func() bool { return !s.Status().Running })
	want := [][3]int{{2, 2, 1}, {2, 2, 2}, {2, 3, 1}}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != len(want) {
		t.Fatalf("seeded %v, want %v", seen, want)
	}
	for _, k := range want {
		if seen[k] != 1 {
			t.Fatalf("tile %v seeded %d times (all: %v)", k, seen[k], seen)
		}
	}

	empty := SeedRequest{Style: "osm", Bounds: [4]float64{0, 0, 1, 1}, Coverage: [][4]float64{}}
	if _, err := s.Start(empty); !errors.Is(err, ErrSeedEmpty) {
		t.Fatalf("empty coverage: %v", err)
	}
}

func TestCoverageOf(t *testing.T) {
	nl := &MBTilesInfo{Bounds: []float64{3.2, 50.7, 7.3, 53.6}}
	be := &MBTilesInfo{Bounds: []float64{2.5, 49.5, 6.4, 51.5}}
	if rects, ok := CoverageOf([]*MBTilesInfo{nl, be}); !ok || len(rects) != 2 || rects[1][3] != 51.5 {
		t.Fatalf("two datasets: %v %v", rects, ok)
	}
	unknown := [][]*MBTilesInfo{
		nil,
		{nl, {}}, // one without bounds
		{{Bounds: []float64{170, -10, -170, 10}}}, // crosses the antimeridian
		{{Bounds: []float64{-200, -10, 10, 10}}},  // out of range
	}
	for i, infos := range unknown {
		if _, ok := CoverageOf(infos); ok {
			t.Errorf("case %d: coverage reported known", i)
		}
	}
}

func TestActiveDatasetsFollowCombineState(t *testing.T) {
	dir := t.TempDir()
	dc := NewDatasetsController(dir, nil)
	for _, n := range []string{"nl", "be"} {
		if err := os.WriteFile(filepath.Join(dir, "List", n+".mbtiles"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dc.mu.Lock()
	dc.activeDataset = "nl"
	dc.mu.Unlock()
	if !dc.IsDatasetActive("nl") || dc.IsDatasetActive("be") {
		t.Fatal("single active dataset")
	}
	dc.mu.Lock()
	dc.activeDataset, dc.isCombined = "", true
	dc.mu.Unlock()
	dc.MarkUncombined("be")
	if !dc.IsDatasetActive("nl") || dc.IsDatasetActive("be") {
		t.Fatal("combined: a dataset added after the combine must not count as active")
	}
}
