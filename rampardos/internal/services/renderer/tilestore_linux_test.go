package renderer

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/klauspost/compress/gzip"
)

// buildTestMbtiles writes a minimal mbtiles with one gzipped tile at
// XYZ z=2 x=1 y=1 (TMS row 2) and metadata for TileJSON synthesis.
func buildTestMbtiles(t *testing.T) (path string, tileBody []byte) {
	t.Helper()
	return buildTestMbtilesWith(t, []byte("not-really-mvt-but-recognizable-payload"))
}

// buildTestMbtilesWith is buildTestMbtiles with a chosen tile body.
func buildTestMbtilesWith(t *testing.T, tileBody []byte) (path string, _ []byte) {
	t.Helper()
	dir := t.TempDir()
	path = filepath.Join(dir, "test.mbtiles")

	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write(tileBody); err != nil {
		t.Fatalf("gzip: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}

	stmts := []string{
		`CREATE TABLE tiles (zoom_level INTEGER, tile_column INTEGER, tile_row INTEGER, tile_data BLOB)`,
		`CREATE TABLE metadata (name TEXT, value TEXT)`,
		`INSERT INTO metadata VALUES ('name','test')`,
		`INSERT INTO metadata VALUES ('format','pbf')`,
		`INSERT INTO metadata VALUES ('minzoom','0')`,
		`INSERT INTO metadata VALUES ('maxzoom','14')`,
		`INSERT INTO metadata VALUES ('bounds','-8.1,49.9,1.8,60.9')`,
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	// XYZ (2,1,1) → TMS row = (1<<2 - 1) - 1 = 2.
	if _, err := db.Exec(`INSERT INTO tiles VALUES (2, 1, 2, ?)`, gz.Bytes()); err != nil {
		t.Fatalf("insert tile: %v", err)
	}
	return path, tileBody
}

func TestTileStoreGetFlipsTMSAndGunzips(t *testing.T) {
	path, want := buildTestMbtiles(t)
	s, err := newTileStore(path, 1<<20)
	if err != nil {
		t.Fatalf("newTileStore: %v", err)
	}
	defer s.Close()

	data, found, err := s.Get(2, 1, 1)
	if err != nil || !found {
		t.Fatalf("Get(2,1,1) = found=%v err=%v", found, err)
	}
	if !bytes.Equal(data, want) {
		t.Fatalf("Get returned %q, want decompressed %q", data, want)
	}

	// Second read must come from the LRU and return the same bytes.
	again, found, err := s.Get(2, 1, 1)
	if err != nil || !found {
		t.Fatalf("cached Get = found=%v err=%v", found, err)
	}
	if !bytes.Equal(again, want) {
		t.Fatalf("cached Get returned %q, want %q", again, want)
	}

	// Missing tile is found=false, not an error.
	if _, found, err := s.Get(2, 0, 0); err != nil || found {
		t.Fatalf("missing tile: found=%v err=%v, want false/nil", found, err)
	}
}

func TestTileStoreLRUEvictsByBytes(t *testing.T) {
	path, _ := buildTestMbtiles(t)
	// A cache too small for even one tile still serves reads; it just
	// evicts immediately and stays within bounds.
	s, err := newTileStore(path, 8)
	if err != nil {
		t.Fatalf("newTileStore: %v", err)
	}
	defer s.Close()
	if _, found, err := s.Get(2, 1, 1); err != nil || !found {
		t.Fatalf("Get with tiny cache: found=%v err=%v", found, err)
	}
	s.cmu.Lock()
	size, entries := s.sizeBytes, s.lru.Len()
	s.cmu.Unlock()
	if size > 8 || entries != 0 {
		t.Fatalf("cache exceeded bound: %d bytes, %d entries", size, entries)
	}
}

func TestTileStoreTileJSON(t *testing.T) {
	path, _ := buildTestMbtiles(t)
	s, err := newTileStore(path, 1<<20)
	if err != nil {
		t.Fatalf("newTileStore: %v", err)
	}
	defer s.Close()

	tj, err := s.TileJSON()
	if err != nil {
		t.Fatalf("TileJSON: %v", err)
	}
	if tj["maxzoom"] != 14 || tj["minzoom"] != 0 {
		t.Fatalf("TileJSON zooms = %v/%v, want 0/14", tj["minzoom"], tj["maxzoom"])
	}
	tiles, ok := tj["tiles"].([]any)
	if !ok || len(tiles) != 1 || tiles[0] != tileURLPrefix+"{z}/{x}/{y}.pbf" {
		t.Fatalf("TileJSON tiles = %v", tj["tiles"])
	}
	if _, ok := tj["bounds"].([]any); !ok {
		t.Fatalf("TileJSON bounds missing: %v", tj["bounds"])
	}
}

func TestTileStoreReopenFollowsSymlink(t *testing.T) {
	pathA, _ := buildTestMbtiles(t)
	dir := t.TempDir()
	link := filepath.Join(dir, "Combined.mbtiles")
	if err := os.Symlink(pathA, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	s, err := newTileStore(link, 1<<20)
	if err != nil {
		t.Fatalf("newTileStore: %v", err)
	}
	defer s.Close()
	if _, found, _ := s.Get(2, 1, 1); !found {
		t.Fatal("tile missing before reopen")
	}
	if _, err := s.Reopen(); err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	if _, found, _ := s.Get(2, 1, 1); !found {
		t.Fatal("tile missing after reopen")
	}
}

// A Reopen that fails, say because the symlink briefly points at a file
// that is not there, must leave the store on the previous dataset.
// Closing the old handles before opening the new ones left every later
// uncached read failing with "sql: statement is closed".
func TestTileStoreFailedReopenKeepsPreviousDataset(t *testing.T) {
	pathA, want := buildTestMbtiles(t)
	link := filepath.Join(t.TempDir(), "Combined.mbtiles")
	if err := os.Symlink(pathA, link); err != nil {
		t.Fatal(err)
	}
	s, err := newTileStore(link, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing.mbtiles"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reopen(); err == nil {
		t.Fatal("Reopen onto a missing file succeeded")
	}

	got, found, err := s.Get(2, 1, 1)
	if err != nil || !found {
		t.Fatalf("Get after a failed Reopen: found=%v err=%v, want the previous dataset's tile", found, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("Get after a failed Reopen = %q, want %q", got, want)
	}
}

// A read that queried the old dataset and finishes after a Reopen must
// not land in the new dataset's cache, or renders would be served the
// old tile until it was evicted.
func TestTileStoreReadFromBeforeReopenIsNotCached(t *testing.T) {
	pathA, oldBody := buildTestMbtiles(t)
	pathB, newBody := buildTestMbtilesWith(t, []byte("the-new-dataset-tile"))
	link := filepath.Join(t.TempDir(), "Combined.mbtiles")
	if err := os.Symlink(pathA, link); err != nil {
		t.Fatal(err)
	}
	s, err := newTileStore(link, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// The first Get has queried dataset A when the dataset switches.
	s.afterQuery = func() {
		s.afterQuery = nil
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(pathB, link); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Reopen(); err != nil {
			t.Fatal(err)
		}
	}
	got, _, err := s.Get(2, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, oldBody) {
		t.Fatalf("in-flight Get = %q, want the old tile it queried", got)
	}

	got, _, err = s.Get(2, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, newBody) {
		t.Fatalf("Get after Reopen = %q, want the new dataset's %q", got, newBody)
	}
}

func TestParseTileURL(t *testing.T) {
	cases := []struct {
		in      string
		z, x, y uint32
		ok      bool
	}{
		{tileURLPrefix + "14/8190/5447.pbf", 14, 8190, 5447, true},
		{tileURLPrefix + "0/0/0.pbf", 0, 0, 0, true},
		{tileURLPrefix + "14/8190.pbf", 0, 0, 0, false},
		{tileURLPrefix + "a/b/c.pbf", 0, 0, 0, false},
		{tileURLPrefix + "99/0/0.pbf", 0, 0, 0, false},
		// Outside the zoom's pyramid. z0/x=2^29 also packed to the same
		// LRU key as z1/0/0 and was served that tile.
		{tileURLPrefix + "0/536870912/0.pbf", 0, 0, 0, false},
		{tileURLPrefix + "0/1/0.pbf", 0, 0, 0, false},
		{tileURLPrefix + "5/0/32.pbf", 0, 0, 0, false},
		{tileURLPrefix + "30/0/0.pbf", 0, 0, 0, false},
		{tileURLPrefix + "5/31/31.pbf", 5, 31, 31, true},
		{tileURLPrefix + "29/536870911/0.pbf", 29, 536870911, 0, true},
		{tileURLPrefix + "2/4/0.pbf", 0, 0, 0, false},
		{tileURLPrefix + "2/0/4.pbf", 0, 0, 0, false},
		{"https://tiles.example/14/8190/5447.pbf", 0, 0, 0, false},
	}
	for _, c := range cases {
		z, x, y, ok := parseTileURL(c.in)
		if ok != c.ok || z != c.z || x != c.x || y != c.y {
			t.Errorf("parseTileURL(%q) = %d/%d/%d ok=%v, want %d/%d/%d ok=%v",
				c.in, z, x, y, ok, c.z, c.x, c.y, c.ok)
		}
	}
}

// A reload racing shutdown may reopen after Close. The store must stay
// closed rather than install fresh handles nothing will close.
func TestTileStoreReopenAfterCloseStaysClosed(t *testing.T) {
	path, _ := buildTestMbtiles(t)
	s, err := newTileStore(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := s.Reopen(); err == nil {
		t.Fatal("Reopen after Close succeeded")
	}
	if s.db != nil || s.stmt != nil {
		t.Fatal("Reopen after Close installed new handles")
	}
}

// buildMbtilesNoMaxzoom writes an mbtiles whose metadata has no maxzoom,
// with tiles at zooms 2 and 5.
func buildMbtilesNoMaxzoom(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nomax.mbtiles")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE tiles (zoom_level INTEGER, tile_column INTEGER, tile_row INTEGER, tile_data BLOB)`,
		`CREATE TABLE metadata (name TEXT, value TEXT)`,
		`INSERT INTO metadata VALUES ('name','nomax')`,
		`INSERT INTO tiles VALUES (2, 1, 2, x'00')`,
		`INSERT INTO tiles VALUES (5, 3, 4, x'00')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	return path
}

// With no maxzoom in the metadata, the deepest zoom in the tiles table
// is the overzoom ceiling, as it was for the native mbtiles source.
func TestTileStoreTileJSONMaxzoomFromTiles(t *testing.T) {
	s, err := newTileStore(buildMbtilesNoMaxzoom(t), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tj, err := s.TileJSON()
	if err != nil {
		t.Fatalf("TileJSON: %v", err)
	}
	if tj["maxzoom"] != 5 {
		t.Fatalf("maxzoom = %v, want 5 from the tiles table", tj["maxzoom"])
	}
}

// A Reopen onto a dataset whose TileJSON cannot be built must not swap:
// the pools are rebuilt from the TileJSON Reopen returns, so swapping the
// store alone would serve the new dataset under the old zoom range.
func TestTileStoreReopenWithUnusableMetadataKeepsPreviousDataset(t *testing.T) {
	pathA, want := buildTestMbtiles(t)
	pathB := filepath.Join(t.TempDir(), "nometa.mbtiles")
	db, err := sql.Open("sqlite3", pathB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE tiles (zoom_level INTEGER, tile_column INTEGER, tile_row INTEGER, tile_data BLOB)`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	link := filepath.Join(t.TempDir(), "Combined.mbtiles")
	if err := os.Symlink(pathA, link); err != nil {
		t.Fatal(err)
	}
	s, err := newTileStore(link, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(pathB, link); err != nil {
		t.Fatal(err)
	}
	if tj, err := s.Reopen(); err == nil {
		t.Fatalf("Reopen onto a dataset without metadata succeeded: %v", tj)
	}
	got, found, err := s.Get(2, 1, 1)
	if err != nil || !found || !bytes.Equal(got, want) {
		t.Fatalf("Get after the refused Reopen = %q found=%v err=%v, want the previous dataset's tile", got, found, err)
	}
}

// The gzip trailer's ISIZE presized the output buffer unchecked: a
// corrupt one claimed up to 4 GiB. A tile is refused past maxTileBytes.
func TestGunzipTileDistrustsTheSizeTrailer(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write([]byte("small tile")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	blob := gz.Bytes()
	binary.LittleEndian.PutUint32(blob[len(blob)-4:], 0xFFFFFFF0) // lying ISIZE

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, _ = gunzipTile(blob) // the CRC/size check may fail; it must not allocate 4 GiB
	runtime.ReadMemStats(&after)
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 2*maxTilePrealloc {
		t.Fatalf("gunzip allocated %d bytes for a 10-byte tile", grew)
	}

	// A tile that really decompresses past the limit is refused.
	gz.Reset()
	zw = gzip.NewWriter(&gz)
	if _, err := zw.Write(make([]byte, maxTileBytes+1)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := gunzipTile(gz.Bytes()); err == nil {
		t.Fatal("accepted a tile past maxTileBytes")
	}
}
