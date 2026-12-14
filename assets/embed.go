// Package assets provides the bundled styles, glyphs and sprites.
package assets

import "embed"

// Files holds the built-in map assets. Per-instance files can override these paths.
//
//go:embed styles fonts sprites
var Files embed.FS
