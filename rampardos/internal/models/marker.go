package models

import (
	"path/filepath"
	"strings"
)

// Marker represents a marker to be drawn on a static map. Width and
// Height bound the marker box: the image is scaled to fit inside it
// with its aspect ratio kept, then centred on the point.
type Marker struct {
	URL         string  `json:"url"`
	FallbackURL string  `json:"fallback_url,omitempty"`
	Height      uint16  `json:"height"`
	Width       uint16  `json:"width"`
	Latitude    float64 `json:"latitude"`
	Longitude   float64 `json:"longitude"`
	XOffset     int16   `json:"x_offset,omitempty"`
	YOffset     int16   `json:"y_offset,omitempty"`
}

// IsRemoteMarkerURL reports whether a marker's url (or fallback_url) is
// fetched over http(s) rather than read from Markers/.
func IsRemoteMarkerURL(u string) bool {
	return strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://")
}

// PathError reports a url or fallback_url that names a local marker
// outside Markers/, or "" when both are URLs, absent, or names inside
// it.
//
// A local marker is read from "Markers/" + the name as the request
// gives it, on a public, unauthenticated route. With "../" in the name
// any image the server could read (cached maps, tiles, sprites) was
// drawn onto the map and returned. The check is lexical: a name may use
// subfolders, and a symlink an operator put inside Markers/ still
// works, since a requester cannot create one.
func (m Marker) PathError() string {
	for _, name := range []string{m.URL, m.FallbackURL} {
		if name == "" || IsRemoteMarkerURL(name) {
			continue
		}
		if !filepath.IsLocal(name) {
			return "Invalid marker: a local marker must name a file inside Markers/"
		}
	}
	return ""
}
