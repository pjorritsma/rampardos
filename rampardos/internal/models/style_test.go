package models

import "testing"

func TestValidStyleID(t *testing.T) {
	for id, want := range map[string]bool{
		"basic":            true,
		"klokantech-basic": true,
		"osm.bright":       true, // IDs may contain dots
		"My Style_2":       true,
		"a..b":             true, // one element, whatever it looks like
		"":                 false,
		".":                false,
		"..":               false,
		"basic/.":          false,
		"basic/":           false,
		"./basic":          false,
		"basic/../basic":   false,
		"../Fonts":         false,
		"/etc":             false,
		`basic\.`:          false,
		"basic\x00":        false,
	} {
		if got := ValidStyleID(id); got != want {
			t.Errorf("ValidStyleID(%q) = %v, want %v", id, got, want)
		}
	}
}
