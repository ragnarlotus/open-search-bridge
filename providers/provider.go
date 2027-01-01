// Package providers defines the shared search provider contract.
package providers

import (
	"context"
	"errors"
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

// Shared error identities let the coordinator classify failures without
// exposing adapter-specific error text. Adapters may wrap these errors.
var (
	ErrInvalidRequest    = errors.New("query must not be blank and count must be positive")
	ErrQueryTooLong      = errors.New("query exceeds the maximum length")
	ErrEncodeRequest     = errors.New("failed to encode search request")
	ErrConstructRequest  = errors.New("failed to construct search request")
	ErrTransport         = errors.New("search request failed")
	ErrResponseRead      = errors.New("failed to read search response")
	ErrResponseTooLarge  = errors.New("search response exceeds size limit")
	ErrInvalidResponse   = errors.New("invalid search response")
	ErrInvalidResultURLs = errors.New("search response contains no valid result URLs")
)

// ErrorCategory returns only application-owned diagnostic labels. It never
// returns error text, even when an unknown adapter error wraps another error.
func ErrorCategory(err error) string {
	var status *HTTPStatusError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.As(err, &status) && status != nil:
		return "http-status"
	case errors.Is(err, ErrInvalidRequest):
		return "invalid-request"
	case errors.Is(err, ErrQueryTooLong):
		return "query-too-long"
	case errors.Is(err, ErrEncodeRequest), errors.Is(err, ErrConstructRequest):
		return "request-build"
	case errors.Is(err, ErrTransport):
		return "transport"
	case errors.Is(err, ErrResponseRead):
		return "response-read"
	case errors.Is(err, ErrResponseTooLarge):
		return "response-too-large"
	case errors.Is(err, ErrInvalidResponse):
		return "invalid-response"
	case errors.Is(err, ErrInvalidResultURLs):
		return "invalid-result-urls"
	default:
		return "unknown"
	}
}
