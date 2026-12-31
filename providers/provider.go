// Package providers defines the shared search provider contract.
package providers

import "context"

// Result is a normalized search result. Missing titles and snippets are nullable.
type Result struct {
	Link    string  `json:"link"`
	Title   *string `json:"title"`
	Snippet *string `json:"snippet"`
}

// Provider executes a search using a single search API.
type Provider interface {
	// Search returns normalized results or an error. A successful search may
	// return no results. The context carries cancellation and the deadline.
	Search(ctx context.Context, query string, count int) ([]Result, error)
}
