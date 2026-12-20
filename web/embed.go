// Package web holds the web panel. The hub serves FS at "/".
// Only production files are embedded: web/dev (mock, screenshots, reference
// photos) stays out.
package web

import "embed"

//go:embed index.html assets vendor
var FS embed.FS
