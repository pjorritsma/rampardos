package services

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSaveTemplateKeepsReplacedContentAsVersion(t *testing.T) {
	tc := NewTemplatesController(t.TempDir())
	if err := tc.SaveTemplate("pokemon", "", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := tc.SaveTemplate("pokemon", "pokemon", "v2"); err != nil {
		t.Fatal(err)
	}

	history, err := tc.GetTemplateHistory("pokemon")
	if err != nil {
		t.Fatal(err)
	}
	if history.Current == nil || history.Current.Size != 2 {
		t.Fatalf("current = %+v, want the live file of 2 bytes", history.Current)
	}
	if len(history.Versions) != 1 {
		t.Fatalf("versions = %+v, want one", history.Versions)
	}
	got, err := tc.GetTemplateVersionContent("pokemon", history.Versions[0].Timestamp)
	if err != nil || got != "v1" {
		t.Fatalf("version content = %q, %v; want v1", got, err)
	}
}

// A save that changes nothing would add a version identical to its
// neighbour.
func TestSaveTemplateUnchangedKeepsNoVersion(t *testing.T) {
	tc := NewTemplatesController(t.TempDir())
	for i := 0; i < 3; i++ {
		if err := tc.SaveTemplate("pokemon", "pokemon", "same"); err != nil {
			t.Fatal(err)
		}
	}
	history, _ := tc.GetTemplateHistory("pokemon")
	if len(history.Versions) != 0 {
		t.Fatalf("versions = %+v, want none", history.Versions)
	}
}

// Saves within one second used to share a version name, and the second
// overwrote the first one's copy.
func TestSaveTemplateRapidSavesKeepEveryVersion(t *testing.T) {
	tc := NewTemplatesController(t.TempDir())
	for i := 0; i < 5; i++ {
		if err := tc.SaveTemplate("pokemon", "pokemon", fmt.Sprintf("v%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	history, _ := tc.GetTemplateHistory("pokemon")
	if len(history.Versions) != 4 {
		t.Fatalf("got %d versions, want 4", len(history.Versions))
	}
	// Newest first: v3, v2, v1, v0.
	for i, v := range history.Versions {
		got, _ := tc.GetTemplateVersionContent("pokemon", v.Timestamp)
		if want := fmt.Sprintf("v%d", 3-i); got != want {
			t.Errorf("version %d = %q, want %q", i, got, want)
		}
	}
}

func TestSaveTemplatePrunesOldestVersions(t *testing.T) {
	dir := t.TempDir()
	tc := NewTemplatesController(dir)
	if err := os.WriteFile(filepath.Join(dir, "pokemon.json"), []byte("live"), 0644); err != nil {
		t.Fatal(err)
	}
	for ts := int64(1); ts <= maxTemplateVersions+5; ts++ {
		if err := os.WriteFile(tc.versionPath("pokemon", ts), []byte("old"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := tc.SaveTemplate("pokemon", "pokemon", "new"); err != nil {
		t.Fatal(err)
	}
	history, _ := tc.GetTemplateHistory("pokemon")
	if len(history.Versions) != maxTemplateVersions {
		t.Fatalf("got %d versions, want %d", len(history.Versions), maxTemplateVersions)
	}
	oldest := history.Versions[len(history.Versions)-1].Timestamp
	if oldest != 7 {
		t.Errorf("oldest kept = %d, want 7 (1..6 pruned: 105 old + 1 new copy)", oldest)
	}
}

func TestSaveTemplateRenameMovesHistoryAndTestData(t *testing.T) {
	dir := t.TempDir()
	tc := NewTemplatesController(dir)
	if err := tc.SaveTemplate("old", "", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := tc.SaveTemplate("old", "old", "v2"); err != nil {
		t.Fatal(err)
	}
	if err := tc.SaveTestData("old", `{"a":1}`); err != nil {
		t.Fatal(err)
	}

	if err := tc.SaveTemplate("new", "old", "v3"); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(dir, "old.json")); !os.IsNotExist(err) {
		t.Errorf("old.json still there: %v", err)
	}
	if got := readFile(t, filepath.Join(dir, "new.json")); got != "v3" {
		t.Errorf("new.json = %q, want v3", got)
	}
	if got, _ := tc.GetTestData("new"); got != `{"a":1}` {
		t.Errorf("test data = %q, want it moved", got)
	}
	history, _ := tc.GetTemplateHistory("new")
	var contents []string
	for _, v := range history.Versions {
		c, _ := tc.GetTemplateVersionContent("new", v.Timestamp)
		contents = append(contents, c)
	}
	if fmt.Sprint(contents) != "[v2 v1]" {
		t.Errorf("versions under the new name = %v, want [v2 v1]", contents)
	}
	if old, _ := tc.GetTemplateHistory("old"); len(old.Versions) != 0 || old.Current != nil {
		t.Errorf("old name still has history: %+v", old)
	}
}

func TestSaveTemplateRefusesToReplaceAnother(t *testing.T) {
	dir := t.TempDir()
	tc := NewTemplatesController(dir)
	for _, name := range []string{"a", "b"} {
		if err := tc.SaveTemplate(name, "", name); err != nil {
			t.Fatal(err)
		}
	}
	if err := tc.SaveTemplate("b", "", "new"); !errors.Is(err, ErrTemplateExists) {
		t.Errorf("new template over b: err = %v, want ErrTemplateExists", err)
	}
	if err := tc.SaveTemplate("b", "a", "renamed"); !errors.Is(err, ErrTemplateExists) {
		t.Errorf("rename a to b: err = %v, want ErrTemplateExists", err)
	}
	if got := readFile(t, filepath.Join(dir, "b.json")); got != "b" {
		t.Errorf("b.json = %q, want it untouched", got)
	}
	if got := readFile(t, filepath.Join(dir, "a.json")); got != "a" {
		t.Errorf("a.json = %q, want it untouched", got)
	}
}

func TestTemplateVersionsIgnoreOtherFiles(t *testing.T) {
	dir := t.TempDir()
	tc := NewTemplatesController(dir)
	for _, name := range []string{"a.json", "a.json.10", "a.json.json", "a.json.json.20", "a.json.x", "a.json.+30", "a.json.040", "ab.json.50"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	history, err := tc.GetTemplateHistory("a")
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Versions) != 1 || history.Versions[0].Timestamp != 10 {
		t.Errorf("versions of a = %+v, want only 10", history.Versions)
	}
}

func TestDeleteTemplateVersion(t *testing.T) {
	tc := NewTemplatesController(t.TempDir())
	_ = tc.SaveTemplate("a", "", "v1")
	_ = tc.SaveTemplate("a", "a", "v2")
	history, _ := tc.GetTemplateHistory("a")
	ts := history.Versions[0].Timestamp

	if err := tc.DeleteTemplateVersion("a", ts); err != nil {
		t.Fatal(err)
	}
	if err := tc.DeleteTemplateVersion("a", ts); !os.IsNotExist(err) {
		t.Errorf("second delete: err = %v, want not-exist", err)
	}
	if err := tc.DeleteTemplateVersion("../a", ts); !errors.Is(err, ErrInvalidTemplateName) {
		t.Errorf("traversal: err = %v, want ErrInvalidTemplateName", err)
	}
	if history, _ := tc.GetTemplateHistory("a"); len(history.Versions) != 0 {
		t.Errorf("versions after delete = %+v", history.Versions)
	}
}
