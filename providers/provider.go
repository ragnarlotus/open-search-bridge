// Package providers defines the shared search provider contract.
package providers

import (
	"context"
	"fmt"
)

// Result is a normalized search result. Missing titles and snippets are nullable.
type Result struct {
	Link    string  `json:"link"`
	Title   *string `json:"title"`
	Snippet *string `json:"snippet"`
}

// Provider executes a search using a single search API.
type Provider interface {
	// ValidateSearch checks whether this instance supports the request.
	// It must be safe for concurrent calls and must not perform I/O or
	// mutate state. An error excludes the instance for this request only.
	ValidateSearch(query string, count int) error

	// Search returns normalized results or an error. A successful search may
	// return no results. The context carries cancellation and the deadline.
	Search(ctx context.Context, query string, count int) ([]Result, error)
}

// HTTPStatusError carries only the upstream HTTP status for safe logging.
// Adapters must not include response bodies or credentials in this error.
type HTTPStatusError struct {
	StatusCode int
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("provider returned HTTP status %d", e.StatusCode)
}
