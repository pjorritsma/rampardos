package static

import "embed"

// favicon.ico is favicon.svg drawn at 16, 32 and 48 px (rsvg-convert),
// each stored as a PNG: redraw it when the SVG changes.
//
//go:embed css/*.css js/*.js webfonts/*.woff2 img/favicon.svg img/favicon.ico
var FS embed.FS
