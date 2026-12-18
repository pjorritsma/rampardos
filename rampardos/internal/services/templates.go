package services

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lenisko/rampardos/internal/fileutil"
)

// TemplatesController manages JSON templates
type TemplatesController struct {
	folder string
}

// NewTemplatesController creates a new templates controller
func NewTemplatesController(folder string) *TemplatesController {
	os.MkdirAll(folder, 0755)
	return &TemplatesController{folder: folder}
}

// GetTemplates returns a list of available templates
func (tc *TemplatesController) GetTemplates() ([]string, error) {
	entries, err := os.ReadDir(tc.folder)
	if err != nil {
		return nil, err
	}

	var templates []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasSuffix(entry.Name(), ".json") {
			// Skip testdata files
			if strings.HasSuffix(entry.Name(), ".testdata.json") {
				continue
			}
			name := strings.TrimSuffix(entry.Name(), ".json")
			// Skip preview files
			if strings.HasPrefix(name, "preview-") {
				continue
			}
			templates = append(templates, name)
		}
	}

	return templates, nil
}

// GetTemplateContent returns the content of a template
func (tc *TemplatesController) GetTemplateContent(name string) (string, error) {
	sanitized, err := SanitizeName(name)
	if err != nil {
		return "", fmt.Errorf("invalid template name: %w", err)
	}
	path := filepath.Join(tc.folder, sanitized+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// ErrTemplateExists is returned when a new or renamed template would
// replace one that already exists under that name.
var ErrTemplateExists = errors.New("a template with that name already exists")

// ErrInvalidTemplateName is returned for a name that cannot be a file name.
var ErrInvalidTemplateName = errors.New("invalid template name")

// maxTemplateVersions is how many replaced copies of one template are kept.
// Older ones are removed on save, so an editor saving every few minutes
// does not grow the folder for ever.
const maxTemplateVersions = 100

// TemplateVersion describes one copy of a template. For a replaced copy,
// Timestamp is when a save replaced it, and also the ID it is fetched by;
// for the live file it is the time it was last written.
type TemplateVersion struct {
	Timestamp int64 `json:"timestamp"`
	Size      int64 `json:"size"`
}

// TemplateHistory is the live template and the copies its saves replaced,
// newest first.
type TemplateHistory struct {
	Current  *TemplateVersion  `json:"current"`
	Versions []TemplateVersion `json:"versions"`
}

func (tc *TemplatesController) templatePath(sanitized string) string {
	return filepath.Join(tc.folder, sanitized+".json")
}

func (tc *TemplatesController) versionPath(sanitized string, timestamp int64) string {
	return filepath.Join(tc.folder, fmt.Sprintf("%s.json.%d", sanitized, timestamp))
}

func sanitizeTemplateName(name string) (string, error) {
	sanitized, err := SanitizeName(name)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidTemplateName, err)
	}
	return sanitized, nil
}

// SaveTemplate writes a template. A save that changes the content keeps the
// content it replaces as a version. A save under a new name (oldName set
// and different) moves the template, its versions and its test data, and,
// like a new template (oldName empty), may not replace another template.
func (tc *TemplatesController) SaveTemplate(name, oldName, content string) error {
	sanitized, err := sanitizeTemplateName(name)
	if err != nil {
		return err
	}
	path := tc.templatePath(sanitized)

	oldSanitized := ""
	if oldName != "" && oldName != name {
		if oldSanitized, err = sanitizeTemplateName(oldName); err != nil {
			return err
		}
	}
	if oldName == "" || oldSanitized != "" {
		if _, err := os.Stat(path); err == nil {
			return ErrTemplateExists
		}
	}

	// The content this save replaces: the template's own file, or on a
	// rename the file under the old name.
	previousPath := path
	if oldSanitized != "" {
		previousPath = tc.templatePath(oldSanitized)
	}
	previous, readErr := os.ReadFile(previousPath)

	if err := fileutil.AtomicWriteFile(path, []byte(content), 0644); err != nil {
		return err
	}

	if oldSanitized != "" {
		tc.moveHistory(oldSanitized, sanitized)
		if err := os.Remove(previousPath); err != nil && !os.IsNotExist(err) {
			slog.Warn("Failed to remove template under its old name", "template", oldSanitized, "error", err)
		}
	}

	// A failed backup must not fail the save — the user asked to write the
	// template, not to keep a copy — but it does need to be visible, because
	// silently skipping it leaves them believing a recovery point exists.
	// A save that changes nothing keeps no copy: it would be a version
	// identical to its neighbour.
	if readErr == nil && string(previous) != content {
		if err := tc.writeVersion(sanitized, previous); err != nil {
			slog.Warn("Failed to back up template before overwrite", "template", sanitized, "error", err)
		}
	}
	tc.pruneVersions(sanitized)
	return nil
}

// writeVersion stores a replaced copy. Two saves within one second would
// share a timestamp, and the second copy would overwrite the first, so the
// timestamp moves on to the first free second.
func (tc *TemplatesController) writeVersion(sanitized string, content []byte) error {
	timestamp := time.Now().Unix()
	for {
		f, err := os.OpenFile(tc.versionPath(sanitized, timestamp), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if os.IsExist(err) {
			timestamp++
			continue
		}
		if err != nil {
			return err
		}
		_, werr := f.Write(content)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			os.Remove(f.Name())
		}
		return werr
	}
}

// moveHistory renames a template's versions and test data to a new name.
// A version whose name is taken stays where it is.
func (tc *TemplatesController) moveHistory(from, to string) {
	versions, err := tc.listVersions(from)
	if err != nil {
		slog.Warn("Failed to list template versions to move", "template", from, "error", err)
	}
	for _, v := range versions {
		dst := tc.versionPath(to, v.Timestamp)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		if err := os.Rename(tc.versionPath(from, v.Timestamp), dst); err != nil {
			slog.Warn("Failed to move template version", "template", from, "to", to, "version", v.Timestamp, "error", err)
		}
	}

	src := filepath.Join(tc.folder, from+".testdata.json")
	dst := filepath.Join(tc.folder, to+".testdata.json")
	if _, err := os.Stat(dst); os.IsNotExist(err) {
		if err := os.Rename(src, dst); err != nil && !os.IsNotExist(err) {
			slog.Warn("Failed to move template test data", "template", from, "to", to, "error", err)
		}
	}
}

// pruneVersions removes all but the newest maxTemplateVersions versions.
func (tc *TemplatesController) pruneVersions(sanitized string) {
	versions, err := tc.listVersions(sanitized)
	if err != nil || len(versions) <= maxTemplateVersions {
		return
	}
	for _, v := range versions[maxTemplateVersions:] {
		if err := os.Remove(tc.versionPath(sanitized, v.Timestamp)); err != nil && !os.IsNotExist(err) {
			slog.Warn("Failed to remove old template version", "template", sanitized, "version", v.Timestamp, "error", err)
		}
	}
}

// listVersions returns a template's versions, newest first.
func (tc *TemplatesController) listVersions(sanitized string) ([]TemplateVersion, error) {
	entries, err := os.ReadDir(tc.folder)
	if err != nil {
		return nil, err
	}

	prefix := sanitized + ".json."
	versions := []TemplateVersion{}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		timestampStr, ok := strings.CutPrefix(entry.Name(), prefix)
		if !ok {
			continue
		}
		// Only a plain number: the ID must name this file again.
		timestamp, err := strconv.ParseInt(timestampStr, 10, 64)
		if err != nil || timestamp < 0 || strconv.FormatInt(timestamp, 10) != timestampStr {
			continue
		}
		v := TemplateVersion{Timestamp: timestamp}
		if info, err := entry.Info(); err == nil {
			v.Size = info.Size()
		}
		versions = append(versions, v)
	}

	sort.Slice(versions, func(i, j int) bool {
		return versions[i].Timestamp > versions[j].Timestamp
	})
	return versions, nil
}

// GetTemplateHistory returns the live template and its versions.
func (tc *TemplatesController) GetTemplateHistory(name string) (TemplateHistory, error) {
	sanitized, err := sanitizeTemplateName(name)
	if err != nil {
		return TemplateHistory{}, err
	}
	versions, err := tc.listVersions(sanitized)
	if err != nil {
		return TemplateHistory{}, err
	}
	history := TemplateHistory{Versions: versions}
	if info, err := os.Stat(tc.templatePath(sanitized)); err == nil {
		history.Current = &TemplateVersion{Timestamp: info.ModTime().Unix(), Size: info.Size()}
	}
	return history, nil
}

// GetTemplateVersionContent returns the content of a specific template version
func (tc *TemplatesController) GetTemplateVersionContent(name string, timestamp int64) (string, error) {
	sanitized, err := sanitizeTemplateName(name)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(tc.versionPath(sanitized, timestamp))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// DeleteTemplateVersion removes one version of a template.
func (tc *TemplatesController) DeleteTemplateVersion(name string, timestamp int64) error {
	sanitized, err := sanitizeTemplateName(name)
	if err != nil {
		return err
	}
	return os.Remove(tc.versionPath(sanitized, timestamp))
}

// DeleteTemplate removes a template and its test data
func (tc *TemplatesController) DeleteTemplate(name string) error {
	sanitized, err := SanitizeName(name)
	if err != nil {
		return fmt.Errorf("invalid template name: %w", err)
	}
	path := filepath.Join(tc.folder, sanitized+".json")
	err = os.Remove(path)
	if err != nil {
		return err
	}
	// Also remove test data if exists. The template itself is already
	// deleted, so a failure here leaves an orphaned test file rather than
	// an inconsistent template — worth reporting, not worth failing on.
	if err := tc.DeleteTestData(name); err != nil {
		slog.Warn("Failed to delete template test data", "template", name, "error", err)
	}
	return nil
}

// GetFolder returns the templates folder path
func (tc *TemplatesController) GetFolder() string {
	return tc.folder
}

// GetTestData returns the test data for a template
func (tc *TemplatesController) GetTestData(name string) (string, error) {
	sanitized, err := SanitizeName(name)
	if err != nil {
		return "", fmt.Errorf("invalid template name: %w", err)
	}
	path := filepath.Join(tc.folder, sanitized+".testdata.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return string(data), nil
}

// SaveTestData saves test data for a template
func (tc *TemplatesController) SaveTestData(name, content string) error {
	sanitized, err := SanitizeName(name)
	if err != nil {
		return fmt.Errorf("invalid template name: %w", err)
	}
	path := filepath.Join(tc.folder, sanitized+".testdata.json")
	return os.WriteFile(path, []byte(content), 0644)
}

// DeleteTestData removes test data for a template
func (tc *TemplatesController) DeleteTestData(name string) error {
	sanitized, err := SanitizeName(name)
	if err != nil {
		return fmt.Errorf("invalid template name: %w", err)
	}
	path := filepath.Join(tc.folder, sanitized+".testdata.json")
	err = os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
