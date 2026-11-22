// Package web embeds the built operator UI (web/dist, produced by `make web`).
package web

import "embed"

// Dist holds the built UI. It contains only .gitkeep until `make web` runs.
//
//go:embed all:dist
var Dist embed.FS
