package services

import (
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// tileFileSuffix matches what follows "<style>-" in a tile cache file
// name: z-x-y-scale[-size].format (see handlers.tileCachePath).
var tileFileSuffix = regexp.MustCompile(`^\d+-\d+-\d+-\d+(-\d+)?\.[a-z]+$`)

// otherStyle groups cache files that match no known style, such as
// tiles of a style that was deleted.
const otherStyle = "(unknown)"

// TileCacheStyleUsage is the disk use of one style in the tile cache.
type TileCacheStyleUsage struct {
	Style string `json:"style"`
	Files int64  `json:"files"`
	Bytes int64  `json:"bytes"`
	Known bool   `json:"known"`
}

// TileCacheStatus is the state of the tile cache manager.
type TileCacheStatus struct {
	Running    bool                  `json:"running"`
	Task       string                `json:"task,omitempty"` // "scan" or "purge:<style>"
	Progress   int64                 `json:"progress"`       // files looked at by the running task
	ScannedAt  *time.Time            `json:"scannedAt,omitempty"`
	TotalFiles int64                 `json:"totalFiles"`
	TotalBytes int64                 `json:"totalBytes"`
	Styles     []TileCacheStyleUsage `json:"styles"`
	LastPurge  *TilePurgeResult      `json:"lastPurge,omitempty"`
	Error      string                `json:"error,omitempty"`
}

// TilePurgeResult reports a finished purge.
type TilePurgeResult struct {
	Style    string    `json:"style"`
	Files    int64     `json:"files"`
	Bytes    int64     `json:"bytes"`
	Finished time.Time `json:"finished"`
}

// ErrTileCacheBusy is returned when a scan or purge is already running.
var ErrTileCacheBusy = errors.New("a tile cache scan or purge is already running")

// TileCacheManager reports and purges the on-disk tile cache per style.
// The folder can hold millions of files, so both operations run in the
// background, one at a time, and the dashboard polls Status.
type TileCacheManager struct {
	folder   string
	styleIDs func() []string

	mu       sync.Mutex
	status   TileCacheStatus
	progress int64 // guarded by mu; copied into status on read
}

// NewTileCacheManager manages folder (normally Cache/Tile). styleIDs
// lists the installed style IDs, used to attribute files to a style:
// IDs may contain '-', so the file name alone is ambiguous.
func NewTileCacheManager(folder string, styleIDs func() []string) *TileCacheManager {
	return &TileCacheManager{folder: folder, styleIDs: styleIDs, status: TileCacheStatus{Styles: []TileCacheStyleUsage{}}}
}

// Status returns a snapshot of the current state.
func (m *TileCacheManager) Status() TileCacheStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.status
	s.Progress = m.progress
	s.Styles = append([]TileCacheStyleUsage(nil), m.status.Styles...)
	return s
}

func (m *TileCacheManager) begin(task string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.status.Running {
		return ErrTileCacheBusy
	}
	m.status.Running = true
	m.status.Task = task
	m.status.Error = ""
	m.progress = 0
	return nil
}

func (m *TileCacheManager) tick() {
	m.mu.Lock()
	m.progress++
	m.mu.Unlock()
}

// StartScan counts files and bytes per style in the background.
func (m *TileCacheManager) StartScan() error {
	if err := m.begin("scan"); err != nil {
		return err
	}
	go func() {
		usage, err := m.scan()
		now := time.Now()
		m.mu.Lock()
		defer m.mu.Unlock()
		m.status.Running = false
		m.status.Task = ""
		if err != nil {
			m.status.Error = err.Error()
			return
		}
		m.status.ScannedAt = &now
		m.status.Styles = usage
		m.status.TotalFiles, m.status.TotalBytes = 0, 0
		for _, u := range usage {
			m.status.TotalFiles += u.Files
			m.status.TotalBytes += u.Bytes
		}
	}()
	return nil
}

// StartPurge deletes every cached tile of one style in the background.
// style may be otherStyle to remove files no installed style owns.
func (m *TileCacheManager) StartPurge(style string) error {
	// The IDs are read once and the purge uses this same list: a second
	// lookup in the background could fail after the check below passed,
	// and with no IDs every file counts as unknown.
	ids := m.sortedIDs()
	if style != otherStyle {
		if _, err := SanitizeName(style); err != nil {
			return err
		}
	} else if len(ids) == 0 {
		// With no styles known every file counts as unknown; refuse
		// rather than empty the whole cache on a failed style lookup.
		return errors.New("no styles are known, refusing to purge unknown files")
	}
	if err := m.begin("purge:" + style); err != nil {
		return err
	}
	go func() {
		res, err := m.purge(style, ids)
		m.mu.Lock()
		defer m.mu.Unlock()
		m.status.Running = false
		m.status.Task = ""
		if err != nil {
			m.status.Error = err.Error()
		}
		m.status.LastPurge = res
		// Keep the last scan, minus what was just removed. Tiles written
		// since the scan can make the purge exceed it, so clamp at zero
		// and total from the rows rather than subtracting.
		m.status.TotalFiles, m.status.TotalBytes = 0, 0
		for i := range m.status.Styles {
			u := &m.status.Styles[i]
			if u.Style == style {
				u.Files = max(0, u.Files-res.Files)
				u.Bytes = max(0, u.Bytes-res.Bytes)
			}
			m.status.TotalFiles += u.Files
			m.status.TotalBytes += u.Bytes
		}
	}()
	return nil
}

// styleOf attributes a cache file name to a style: the longest known
// ID that is followed by a well-formed tile suffix, else otherStyle.
func styleOf(name string, ids []string) (string, bool) {
	for _, id := range ids { // sorted longest first
		if strings.HasPrefix(name, id+"-") && tileFileSuffix.MatchString(name[len(id)+1:]) {
			return id, true
		}
	}
	return otherStyle, false
}

func (m *TileCacheManager) sortedIDs() []string {
	ids := append([]string(nil), m.styleIDs()...)
	sort.Slice(ids, func(i, j int) bool { return len(ids[i]) > len(ids[j]) })
	return ids
}

// walk calls fn for each regular file in the cache folder, reading the
// directory in batches so millions of entries never sit in memory.
func (m *TileCacheManager) walk(fn func(entry fs.DirEntry)) error {
	dir, err := os.Open(m.folder)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer dir.Close()
	for {
		entries, err := dir.ReadDir(1024)
		for _, e := range entries {
			if e.Type().IsRegular() && !strings.HasPrefix(e.Name(), ".") {
				fn(e)
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (m *TileCacheManager) scan() ([]TileCacheStyleUsage, error) {
	ids := m.sortedIDs()
	byStyle := make(map[string]*TileCacheStyleUsage)
	for _, id := range ids {
		byStyle[id] = &TileCacheStyleUsage{Style: id, Known: true}
	}
	err := m.walk(func(e fs.DirEntry) {
		m.tick()
		style, _ := styleOf(e.Name(), ids)
		u := byStyle[style]
		if u == nil {
			u = &TileCacheStyleUsage{Style: style}
			byStyle[style] = u
		}
		u.Files++
		if info, err := e.Info(); err == nil {
			u.Bytes += info.Size()
		}
	})
	if err != nil {
		return nil, err
	}
	out := make([]TileCacheStyleUsage, 0, len(byStyle))
	for _, u := range byStyle {
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Bytes != out[j].Bytes {
			return out[i].Bytes > out[j].Bytes
		}
		return out[i].Style < out[j].Style
	})
	return out, nil
}

// purge removes the files of style, attributed with ids (sorted longest
// first) as StartPurge checked them.
func (m *TileCacheManager) purge(style string, ids []string) (*TilePurgeResult, error) {
	res := &TilePurgeResult{Style: style}
	matches := func(name string) bool {
		s, _ := styleOf(name, ids)
		return s == style
	}
	err := m.walk(func(e fs.DirEntry) {
		m.tick()
		if !matches(e.Name()) {
			return
		}
		var size int64
		if info, err := e.Info(); err == nil {
			size = info.Size()
		}
		// The cache cleaner may remove the same file concurrently.
		if err := os.Remove(filepath.Join(m.folder, e.Name())); err == nil {
			res.Files++
			res.Bytes += size
		} else if !os.IsNotExist(err) {
			slog.Warn("Tile cache purge: remove failed", "file", e.Name(), "error", err)
		}
	})
	if GlobalTileImageCache != nil {
		GlobalTileImageCache.RemoveFunc(func(key string) bool { return matches(filepath.Base(key)) })
	}
	res.Finished = time.Now()
	slog.Info("Tile cache purged", "style", style, "files", res.Files, "bytes", res.Bytes)
	return res, err
}
