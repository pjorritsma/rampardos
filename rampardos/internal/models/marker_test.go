package models

import "testing"

func TestMarkerPathError(t *testing.T) {
	cases := []struct {
		name     string
		url      string
		fallback string
		refused  bool
	}{
		{"file in Markers", "pokeball.png", "", false},
		{"subfolder", "pokemon/25.png", "", false},
		{"dot steps that stay inside", "pokemon/../25.png", "", false},
		{"no url", "", "", false},
		{"https URL", "https://example.com/../m.png", "", false},
		{"http URL", "http://example.com/m.png", "", false},
		{"parent folder", "../Cache/Static/x.png", "", true},
		{"escape via subfolder", "pokemon/../../x.png", "", true},
		{"absolute path", "/etc/x.png", "", true},
		{"bare parent", "..", "", true},
		{"fallback leaves Markers", "https://example.com/m.png", "../x.png", true},
		{"fallback inside Markers", "https://example.com/m.png", "default.png", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Marker{URL: tc.url, FallbackURL: tc.fallback}.PathError() != ""
			if got != tc.refused {
				t.Errorf("url %q fallback %q: refused %v, want %v", tc.url, tc.fallback, got, tc.refused)
			}
		})
	}
}

func TestStaticMapMarkerErrorChecksEveryMarker(t *testing.T) {
	s := StaticMap{Markers: []Marker{{URL: "ok.png"}, {URL: "../x.png"}}}
	if s.MarkerError() == "" {
		t.Fatal("a later marker leaving Markers/ was not refused")
	}
	if (StaticMap{Markers: []Marker{{URL: "ok.png"}}}).MarkerError() != "" {
		t.Fatal("a marker inside Markers/ was refused")
	}
}
