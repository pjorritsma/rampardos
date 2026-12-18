package models

import "strings"

// ValidStyleID reports whether id can name a style: a single path
// element. A style ID is joined into filesystem paths as it is written
// (a local style's folder, the tile cache's file names for every
// style), so with a separator in it those paths lead wherever the ID
// points. The renderer holds local IDs to a narrower set still
// (renderer.PrepareStyle); this is the rule for all of them, external
// ones included.
func ValidStyleID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	return !strings.ContainsAny(id, "/\\\x00")
}

// StyleAnalysis contains analysis results for a style
type StyleAnalysis struct {
	MissingFonts []string `json:"missingFonts"`
	MissingIcons []string `json:"missingIcons"`
}

// Style represents a map style
type Style struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	External *bool          `json:"external,omitempty"`
	URL      string         `json:"url,omitempty"`
	Analysis *StyleAnalysis `json:"analysis,omitempty"`
}

// RemovingURL returns a copy without the URL field
func (s Style) RemovingURL() Style {
	return Style{
		ID:       s.ID,
		Name:     s.Name,
		External: s.External,
	}
}

// IsExternal returns true if this is an external style
func (s Style) IsExternal() bool {
	return s.External != nil && *s.External
}
