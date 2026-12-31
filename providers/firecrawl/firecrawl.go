// Package firecrawl adapts the Firecrawl Search API to the shared provider contract.
package firecrawl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ragnarlotus/open-search-bridge/providers"
)

const (
	searchEndpoint   = "https://api.firecrawl.dev/v2/search"
	maxResults       = 10
	maxQueryLength   = 500
	maxResponseBytes = 4 << 20
)

// Client is a concurrent-safe Firecrawl search adapter.
type Client struct {
	apiKey   string
	endpoint string
	client   *http.Client
}

var _ providers.Provider = (*Client)(nil)

// New creates a Firecrawl adapter without performing any external request.
// An empty API key selects Firecrawl's documented keyless mode.
// Search deadlines are supplied by the caller's context.
func New(apiKey string) (*Client, error) {
	if strings.IndexFunc(apiKey, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 {
		return nil, errors.New("firecrawl: API key must not contain whitespace or control characters")
	}

	return &Client{
		apiKey:   apiKey,
		endpoint: searchEndpoint,
		client: &http.Client{
			// A search must not follow redirects or send credentials to
			// a different endpoint.
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

type searchRequest struct {
	Query       string   `json:"query"`
	Limit       int      `json:"limit"`
	Sources     []string `json:"sources"`
	Lane        string   `json:"lane"`
	DomainTools bool     `json:"domainTools"`
	Highlights  bool     `json:"highlights"`
}

type searchResponse struct {
	Success bool       `json:"success"`
	Data    searchData `json:"data"`
}

type searchData struct {
	Web []searchResult `json:"web"`
}

type searchResult struct {
	URL         string  `json:"url"`
	Title       *string `json:"title"`
	Description *string `json:"description"`
}

// ValidateSearch checks locally whether the adapter can handle a request.
func (c *Client) ValidateSearch(query string, count int) error {
	if strings.TrimSpace(query) == "" || count <= 0 {
		return errors.New("firecrawl: query must not be blank and count must be positive")
	}
	if utf8.RuneCountInString(query) > maxQueryLength {
		return errors.New("firecrawl: query exceeds the maximum length")
	}
	return nil
}

// Search makes at most one Firecrawl Instant search request. Cap the
// requested count at ten to stay within the two-credit search band.
// Do not request page scraping, paid sources or supplemental data tools.
func (c *Client) Search(ctx context.Context, query string, count int) ([]providers.Result, error) {
	if err := c.ValidateSearch(query, count); err != nil {
		return nil, err
	}

	limit := min(count, maxResults)
	payload, err := json.Marshal(searchRequest{
		Query:   query,
		Limit:   limit,
		Sources: []string{"web"},
		Lane:    "instant",
	})
	if err != nil {
		return nil, errors.New("firecrawl: failed to encode search request")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("firecrawl: failed to construct search request")
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("firecrawl: search request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, &providers.HTTPStatusError{StatusCode: resp.StatusCode}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("firecrawl: failed to read search response")
	}
	if len(body) > maxResponseBytes {
		return nil, errors.New("firecrawl: search response exceeds size limit")
	}

	var response searchResponse
	if err := json.Unmarshal(body, &response); err != nil || !response.Success || response.Data.Web == nil {
		return nil, errors.New("firecrawl: invalid search response")
	}

	results := make([]providers.Result, 0, min(len(response.Data.Web), limit))
	for _, result := range response.Data.Web {
		link, err := url.Parse(result.URL)
		if err != nil || (link.Scheme != "http" && link.Scheme != "https") || link.Hostname() == "" || link.User != nil {
			continue
		}
		results = append(results, providers.Result{
			Link:    result.URL,
			Title:   result.Title,
			Snippet: result.Description,
		})
		if len(results) == limit {
			break
		}
	}
	if len(response.Data.Web) > 0 && len(results) == 0 {
		return nil, errors.New("firecrawl: search response contains no valid result URLs")
	}
	return results, nil
}
