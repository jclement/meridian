// Package mapsrv embeds the same public API guide shipped with the repository.
package mapsrv

import _ "embed"

//go:embed AGENTS.md
var AgentsGuide string
