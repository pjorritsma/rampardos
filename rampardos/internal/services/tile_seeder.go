package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lenisko/rampardos/internal/models"
)

// MaxSeedTiles caps one seed job. A planet-wide z14 seed is hundreds of
// millions of tiles; the dashboard is for warming a region, not that.
const MaxSeedTiles = 250000

// MaxExternalSeedTiles caps a seed job for an external style. Those
// tiles are downloaded from a third-party server, which rate-limits or
// blocks bulk fetching (and its terms often forbid it).
const MaxExternalSeedTiles = 2000

// maxMercatorLat is the latitude where Web Mercator tiles end.
const maxMercatorLat = 85.05112878

// TileGenerator renders or downloads one tile into the tile cache and
// reports whether it was already cached. The tile handler's
// GenerateTile fits it.
type TileGenerator func(ctx context.Context, style string, z, x, y int, scale uint8, format models.ImageFormat, tileSize int) (cached bool, err error)

// SeedRequest describes a region to pre-generate. Zooms are /tile
// zooms (XYZ addressing), Bounds are west, south, east, north.
type SeedRequest struct {
	Style       string             `json:"style"`
	Bounds      [4]float64         `json:"bounds"`
	MinZoom     int                `json:"minZoom"`
	MaxZoom     int                `json:"maxZoom"`
	Scale       uint8              `json:"scale"`
	TileSize    int                `json:"tileSize"`
	Format      models.ImageFormat `json:"format"`
	Concurrency int                `json:"concurrency"`
	// ClipToCoverage asks to seed only tiles that overlap the active
	// datasets. The handler resolves it into Coverage.
	ClipToCoverage bool `json:"clipToCoverage"`
	// Coverage, when non-nil, limits the job to tiles that overlap one
	// of these west, south, east, north rectangles. Empty but non-nil
	// means nothing to seed. Set server-side, never from the client.
	Coverage [][4]float64 `json:"-"`
}

// SeedStatus is a snapshot of the current or last seed job.
type SeedStatus struct {
	Running    bool         `json:"running"`
	Request    *SeedRequest `json:"request,omitempty"`
	Total      int64        `json:"total"`
	Done       int64        `json:"done"`
	Generated  int64        `json:"generated"`
	Cached     int64        `json:"cached"`
	Failed     int64        `json:"failed"`
	LastError  string       `json:"lastError,omitempty"`
	Cancelled  bool         `json:"cancelled"`
	StartedAt  *time.Time   `json:"startedAt,omitempty"`
	FinishedAt *time.Time   `json:"finishedAt,omitempty"`
}

// ErrSeedRunning is returned when a job is already running.
var ErrSeedRunning = errors.New("a seed job is already running")

// ErrSeedEmpty is returned for a job that covers no tiles: its area
// lies outside the dataset coverage it was clipped to.
var ErrSeedEmpty = errors.New("the area does not overlap the active dataset: nothing to seed")

// TileSeeder runs one seed job at a time in the background.
type TileSeeder struct {
	generate TileGenerator

	mu     sync.Mutex
	status SeedStatus
	cancel context.CancelFunc

	done, generated, cached, failed atomic.Int64
}

// NewTileSeeder creates a seeder that fills the cache through generate.
func NewTileSeeder(generate TileGenerator) *TileSeeder {
	return &TileSeeder{generate: generate}
}

// Status returns a snapshot of the current or last job.
func (s *TileSeeder) Status() SeedStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.status
	st.Done = s.done.Load()
	st.Generated = s.generated.Load()
	st.Cached = s.cached.Load()
	st.Failed = s.failed.Load()
	return st
}

// Cancel stops the running job, if any.
func (s *TileSeeder) Cancel() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
}

// Validate checks a request and fills defaults.
func (r *SeedRequest) Validate() error {
	if _, err := SanitizeName(r.Style); err != nil {
		return fmt.Errorf("invalid style: %w", err)
	}
	w, south, e, n := r.Bounds[0], r.Bounds[1], r.Bounds[2], r.Bounds[3]
	for _, v := range r.Bounds {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return errors.New("bounds must be numbers")
		}
	}
	if w < -180 || e > 180 || w >= e {
		return errors.New("bounds: west must be less than east, both within -180..180")
	}
	if south < -90 || n > 90 || south >= n {
		return errors.New("bounds: south must be less than north, both within -90..90")
	}
	if r.MinZoom < 0 || r.MaxZoom > 22 || r.MinZoom > r.MaxZoom {
		return errors.New("zoom range must be within 0..22 with min <= max")
	}
	if r.Scale == 0 {
		r.Scale = 1
	}
	if r.Scale > models.MaxScale {
		return fmt.Errorf("scale must be 1..%d", models.MaxScale)
	}
	if r.TileSize == 0 {
		r.TileSize = 512
	}
	if r.TileSize != 256 && r.TileSize != 512 {
		return errors.New("tileSize must be 256 or 512")
	}
	if r.Format == "" {
		r.Format = models.ImageFormatPNG
	}
	if !r.Format.IsValid() {
		return errors.New("invalid format")
	}
	if r.Concurrency <= 0 {
		r.Concurrency = 2
	}
	if r.Concurrency > 8 {
		r.Concurrency = 8
	}
	return nil
}

// tileRange returns the XYZ tile columns and rows covering the bounds
// at zoom z.
func tileRange(b [4]float64, z int) (x0, x1, y0, y1 int) {
	n := 1 << z
	clampLat := func(lat float64) float64 { return math.Max(-maxMercatorLat, math.Min(maxMercatorLat, lat)) }
	lonToX := func(lon float64) int {
		x := int(math.Floor((lon + 180) / 360 * float64(n)))
		return max(0, min(n-1, x))
	}
	latToY := func(lat float64) int {
		r := clampLat(lat) * math.Pi / 180
		y := int(math.Floor((1 - math.Log(math.Tan(r)+1/math.Cos(r))/math.Pi) / 2 * float64(n)))
		return max(0, min(n-1, y))
	}
	return lonToX(b[0]), lonToX(b[2]), latToY(b[3]), latToY(b[1])
}

// tileRect is an inclusive range of tile columns and rows.
type tileRect struct{ x0, x1, y0, y1 int }

// intersectBounds returns the overlap of two west, south, east, north
// rectangles, and false when they do not overlap.
func intersectBounds(a, b [4]float64) ([4]float64, bool) {
	o := [4]float64{max(a[0], b[0]), max(a[1], b[1]), min(a[2], b[2]), min(a[3], b[3])}
	return o, o[0] < o[2] && o[1] < o[3]
}

// seedRects returns the tile ranges a request covers at zoom z: its
// bounds, or, with Coverage, the overlap with each coverage rectangle.
// The ranges may overlap one another.
func seedRects(r SeedRequest, z int) []tileRect {
	if r.Coverage == nil {
		x0, x1, y0, y1 := tileRange(r.Bounds, z)
		return []tileRect{{x0, x1, y0, y1}}
	}
	out := make([]tileRect, 0, len(r.Coverage))
	for _, c := range r.Coverage {
		b, ok := intersectBounds(r.Bounds, c)
		if !ok {
			continue
		}
		x0, x1, y0, y1 := tileRange(b, z)
		out = append(out, tileRect{x0, x1, y0, y1})
	}
	return out
}

// tileSpan is a run of columns that the same rows cover.
type tileSpan struct {
	x0, x1 int      // inclusive columns
	ys     [][2]int // disjoint, sorted, inclusive row ranges
}

// tileSpans splits possibly overlapping ranges into column runs, each
// with its merged rows, so every tile is counted and visited once. No
// range starts or ends inside a run, so the rows are the same for every
// column in it.
func tileSpans(rects []tileRect) []tileSpan {
	edges := make([]int, 0, 2*len(rects))
	for _, r := range rects {
		edges = append(edges, r.x0, r.x1+1)
	}
	slices.Sort(edges)
	edges = slices.Compact(edges)

	var out []tileSpan
	for i := 0; i+1 < len(edges); i++ {
		x := edges[i]
		var ys [][2]int
		for _, r := range rects {
			if r.x0 <= x && x <= r.x1 {
				ys = append(ys, [2]int{r.y0, r.y1})
			}
		}
		if len(ys) == 0 {
			continue
		}
		out = append(out, tileSpan{x0: x, x1: edges[i+1] - 1, ys: mergeRanges(ys)})
	}
	return out
}

// mergeRanges sorts inclusive ranges and joins those that overlap or
// touch.
func mergeRanges(rs [][2]int) [][2]int {
	slices.SortFunc(rs, func(a, b [2]int) int { return a[0] - b[0] })
	out := rs[:1]
	for _, r := range rs[1:] {
		last := &out[len(out)-1]
		if r[0] <= last[1]+1 {
			last[1] = max(last[1], r[1])
			continue
		}
		out = append(out, r)
	}
	return out
}

// CountSeedTiles returns how many tiles a request covers.
func CountSeedTiles(r SeedRequest) int64 {
	var total int64
	for z := r.MinZoom; z <= r.MaxZoom; z++ {
		for _, sp := range tileSpans(seedRects(r, z)) {
			var rows int64
			for _, y := range sp.ys {
				rows += int64(y[1] - y[0] + 1)
			}
			total += int64(sp.x1-sp.x0+1) * rows
		}
		if total > math.MaxInt32 {
			return total
		}
	}
	return total
}

// Start validates req and runs it in the background.
func (s *TileSeeder) Start(req SeedRequest) (int64, error) {
	if err := req.Validate(); err != nil {
		return 0, err
	}
	total := CountSeedTiles(req)
	if total == 0 {
		return 0, ErrSeedEmpty
	}
	if total > MaxSeedTiles {
		return total, fmt.Errorf("%d tiles is more than the %d a seed job may cover; pick a smaller area or zoom range", total, MaxSeedTiles)
	}

	s.mu.Lock()
	if s.status.Running {
		s.mu.Unlock()
		return 0, ErrSeedRunning
	}
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	reqCopy := req
	s.status = SeedStatus{Running: true, Request: &reqCopy, Total: total, StartedAt: &now}
	s.cancel = cancel
	s.done.Store(0)
	s.generated.Store(0)
	s.cached.Store(0)
	s.failed.Store(0)
	s.mu.Unlock()

	slog.Info("Tile seed started", "style", req.Style, "zoom", fmt.Sprintf("%d-%d", req.MinZoom, req.MaxZoom), "tiles", total)
	go s.run(ctx, req)
	return total, nil
}

type seedTile struct{ z, x, y int }

func (s *TileSeeder) run(ctx context.Context, req SeedRequest) {
	tiles := make(chan seedTile)
	var wg sync.WaitGroup
	var lastErr atomic.Value
	for i := 0; i < req.Concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range tiles {
				cached, err := s.generate(ctx, req.Style, t.z, t.x, t.y, req.Scale, req.Format, req.TileSize)
				switch {
				case err != nil:
					if ctx.Err() == nil {
						s.failed.Add(1)
						lastErr.Store(err.Error())
					}
				case cached:
					s.cached.Add(1)
				default:
					s.generated.Add(1)
				}
				s.done.Add(1)
			}
		}()
	}

feed:
	for z := req.MinZoom; z <= req.MaxZoom; z++ {
		for _, sp := range tileSpans(seedRects(req, z)) {
			for x := sp.x0; x <= sp.x1; x++ {
				for _, ys := range sp.ys {
					for y := ys[0]; y <= ys[1]; y++ {
						select {
						case tiles <- seedTile{z, x, y}:
						case <-ctx.Done():
							break feed
						}
					}
				}
			}
		}
	}
	close(tiles)
	wg.Wait()

	cancelled := ctx.Err() != nil
	now := time.Now()
	s.mu.Lock()
	s.status.Running = false
	s.status.FinishedAt = &now
	s.status.Cancelled = cancelled
	if v, ok := lastErr.Load().(string); ok {
		s.status.LastError = v
	}
	s.cancel()
	s.cancel = nil
	s.mu.Unlock()
	slog.Info("Tile seed finished", "style", req.Style, "done", s.done.Load(), "generated", s.generated.Load(),
		"cached", s.cached.Load(), "failed", s.failed.Load(), "cancelled", cancelled)
}
