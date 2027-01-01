// Package opensearchbridge provides the shipped default configuration
// embedded at build time. The file stays at the repository root.
package opensearchbridge

import _ "embed"

//go:embed config.default.toml
var defaultConfig string

// MatchesDefaultConfig compares the installed file byte for byte with the
// default configuration included in this executable at build time.
func MatchesDefaultConfig(data []byte) bool {
	return string(data) == defaultConfig
}
