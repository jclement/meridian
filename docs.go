// Package meridian embeds the same public API guide shipped with the repository.
package meridian

import _ "embed"

//go:embed AGENTS.md
var AgentsGuide string
