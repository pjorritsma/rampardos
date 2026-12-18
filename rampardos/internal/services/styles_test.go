package services

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/lenisko/rampardos/internal/models"
)

// TestAnalyzeUsageReadsDirectoryStyleJSON pins the path convention
// after the flat-layout migration: analyzeUsage must read
// <folder>/<id>/style.json, not the legacy flat <folder>/<id>.json.
// Once promoteFlatStyleFiles has run at startup, only the directory
// path is populated; the pre-migration path no longer exists.
func TestAnalyzeUsageReadsDirectoryStyleJSON(t *testing.T) {
	folder := t.TempDir()
	styleDir := filepath.Join(folder, "analyze")
	if err := os.MkdirAll(styleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	style := []byte(`{
		"version": 8,
		"layers": [
			{"id":"l1","type":"symbol","layout":{"text-font":["Roboto Regular"],"icon-image":"marker-15"}},
			{"id":"l2","type":"background","paint":{"background-pattern":"grid"}}
		]
	}`)
	if err := os.WriteFile(filepath.Join(styleDir, "style.json"), style, 0o644); err != nil {
		t.Fatal(err)
	}

	sc := &StylesController{folder: folder}
	got := sc.analyzeUsage("analyze")

	if !slices.Contains(got.fonts, "Roboto Regular") {
		t.Errorf("expected Roboto Regular in fonts, got %v", got.fonts)
	}
	wantIcons := []string{"marker-15", "grid"}
	for _, icon := range wantIcons {
		if !slices.Contains(got.icons, icon) {
			t.Errorf("expected %q in icons, got %v", icon, got.icons)
		}
	}
}

// Names with {field} tokens are filled in per feature, so the analysis
// matched them literally and listed "{class}_11" as missing from a sprite
// full of "bus_11"-style icons.
func TestAnalyzeStyleMatchesTokenIconsAsPatterns(t *testing.T) {
	folder := t.TempDir()
	styleDir := filepath.Join(folder, "tokens")
	if err := os.MkdirAll(styleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	style := []byte(`{
		"version": 8,
		"layers": [
			{"id":"poi","type":"symbol","layout":{"icon-image":"{class}_11"}},
			{"id":"shield","type":"symbol","layout":{"icon-image":"road_{ref_length}"}},
			{"id":"us","type":"symbol","layout":{"icon-image":"{network}_shield_{ref_length}"}},
			{"id":"star","type":"symbol","layout":{"icon-image":"star_11"}},
			{"id":"oneway","type":"symbol","layout":{"icon-image":"oneway"}},
			{"id":"water","type":"fill","paint":{"fill-pattern":"wave"}}
		]
	}`)
	sprite := []byte(`{"bus_11":{},"road_1":{},"star_11":{},"wave":{}}`)
	if err := os.WriteFile(filepath.Join(styleDir, "style.json"), style, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(styleDir, "sprite.json"), sprite, 0o644); err != nil {
		t.Fatal(err)
	}

	sc := &StylesController{folder: folder, fontsController: NewFontsController(t.TempDir())}
	got := sc.analyzeStyle("tokens").MissingIcons

	want := []string{"oneway", "{network}_shield_{ref_length}"}
	if !slices.Equal(got, want) {
		t.Errorf("missing icons = %v, want %v", got, want)
	}
}

// An external style's ID is written into the tile cache's file names,
// so it must be a single path element: with "../" in it, tiles were
// written wherever the ID pointed.
func TestExternalStyleIDMustBeOnePathElement(t *testing.T) {
	external := true
	ext := func(id string) models.Style {
		return models.Style{ID: id, Name: id, External: &external, URL: "https://tiles.example.com/{z}/{x}/{y}.png"}
	}

	// Configured or saved earlier with such an ID: left out at start.
	sc := NewStylesController([]models.Style{ext("../../outside"), ext("sat")}, t.TempDir(), nil)
	if sc.GetExternalStyle("../../outside") != nil {
		t.Error("an external style with a path in its ID was loaded")
	}
	if sc.GetExternalStyle("sat") == nil {
		t.Error("a well-formed external style was not loaded")
	}

	for _, id := range []string{"../../outside", "a/b", "sat/.", "..", ""} {
		if err := sc.AddExternalStyle(ext(id)); err == nil {
			t.Errorf("AddExternalStyle(%q) succeeded", id)
		}
		if sc.GetExternalStyle(id) != nil {
			t.Errorf("%q was stored despite the error", id)
		}
	}
	if err := sc.AddExternalStyle(ext("osm.carto-2")); err != nil {
		t.Errorf("a well-formed ID was refused: %v", err)
	}
}
