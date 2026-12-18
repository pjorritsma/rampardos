package models

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// MaxScale is the largest pixel ratio a request may ask for. The
// renderer builds a worker pool per (style, scale) and renders scale²
// times the pixels, so one request with an unbounded scale could ask
// for a frame of gigabytes, and a sweep of scales for hundreds of pools.
const MaxScale = 4

// MaxStaticMapSide is the largest width or height, in logical pixels, of
// a static map, alone or as a multistaticmap component.
const MaxStaticMapSide = 4096

// FormatError reports a format this server will not serve, or "" when
// the request carries none or a supported one.
//
// The format is not only an encoder choice: Path() and BasePath()
// interpolate it into a filesystem path, which handlePregenerateResponseBytes
// hands to AtomicWriteFile (MkdirAll + create + rename) for
// ?pregenerate=true. An unchecked value is therefore caller-controlled
// input inside a path on a public, unauthenticated endpoint, and
// EncodeImage falls back to PNG for an extension it doesn't know, so
// nothing downstream refuses it first. /tile has always checked
// IsValid(); the staticmap paths now check the same way.
func (s StaticMap) FormatError() string {
	if s.Format == nil || s.Format.IsValid() {
		return ""
	}
	return "Invalid format (png, jpg, jpeg or webp)"
}

// MarkerError reports the first marker whose local name points outside
// Markers/ (see Marker.PathError), or "" when there is none.
func (s StaticMap) MarkerError() string {
	for _, m := range s.Markers {
		if msg := m.PathError(); msg != "" {
			return msg
		}
	}
	return ""
}

// SizeError reports a static map too large to render (width, height or
// scale), or "" when it is within the limits.
func (s StaticMap) SizeError() string {
	if s.Width > MaxStaticMapSide || s.Height > MaxStaticMapSide {
		return fmt.Sprintf("Dimensions too large (max %dx%d)", MaxStaticMapSide, MaxStaticMapSide)
	}
	if s.Scale > MaxScale {
		return fmt.Sprintf("Scale too large (max %d)", MaxScale)
	}
	return ""
}

// StaticMap represents a static map request
type StaticMap struct {
	Style     string       `json:"style"`
	Latitude  float64      `json:"latitude"`
	Longitude float64      `json:"longitude"`
	Zoom      float64      `json:"zoom"`
	Width     uint16       `json:"width"`
	Height    uint16       `json:"height"`
	Scale     uint8        `json:"scale"`
	Format    *ImageFormat `json:"format,omitempty"`
	Bearing   *float64     `json:"bearing,omitempty"`
	Pitch     *float64     `json:"pitch,omitempty"`
	Markers   []Marker     `json:"markers,omitempty"`
	Polygons  []Polygon    `json:"polygons,omitempty"`
	Circles   []Circle     `json:"circles,omitempty"`
}

// GetFormat returns the format or the configured default.
// If OverrideClientFormat is true, always returns the server default.
func (s *StaticMap) GetFormat() ImageFormat {
	if s.Format != nil && !GetOverrideClientFormat() {
		return *s.Format
	}
	return GetDefaultImageFormat()
}

// Path returns the cache path for this static map
func (s *StaticMap) Path() string {
	return fmt.Sprintf("Cache/Static/%s.%s", s.PersistentHash(), s.GetFormat())
}

// PersistentHash generates a stable hash for cache key using a normalized form
// so that nil Format == resolved default format, and Scale 0 == Scale 1.
func (s *StaticMap) PersistentHash() string {
	norm := *s
	// Drop the raw Format pointer; resolved format is captured below.
	norm.Format = nil
	scale := norm.Scale
	if scale == 0 {
		scale = 1
	}
	norm.Scale = scale

	type hashable struct {
		StaticMap
		ResolvedFormat ImageFormat `json:"_fmt"`
	}
	data, _ := json.Marshal(hashable{StaticMap: norm, ResolvedFormat: s.GetFormat()})
	hash := sha256.Sum256(data)
	encoded := base64.StdEncoding.EncodeToString(hash[:])
	return strings.ReplaceAll(encoded, "/", "_")
}

// WithoutDrawables returns a copy without markers, polygons, circles
func (s *StaticMap) WithoutDrawables() StaticMap {
	return StaticMap{
		Style:     s.Style,
		Latitude:  s.Latitude,
		Longitude: s.Longitude,
		Zoom:      s.Zoom,
		Width:     s.Width,
		Height:    s.Height,
		Scale:     s.Scale,
		Format:    s.Format,
		Bearing:   s.Bearing,
		Pitch:     s.Pitch,
	}
}

// BasePath returns the cache path for the base map (without drawables)
func (s *StaticMap) BasePath() string {
	base := s.WithoutDrawables()
	return fmt.Sprintf("Cache/Static/%s.%s", base.PersistentHash(), s.GetFormat())
}
