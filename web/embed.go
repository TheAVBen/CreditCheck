// Package web holds the static UI, embedded into the binary.
package web

import "embed"

//go:embed index.html app.js app.css tokens.css fonts
var FS embed.FS
