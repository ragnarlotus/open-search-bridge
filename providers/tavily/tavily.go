// Package tavily adapts the Tavily Search API to the shared provider contract.
package tavily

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

	"github.com/ragnarlotus/open-search-bridge/providers"
)

const (
	searchEndpoint   = "https://api.tavily.com/search"
	maxResults       = 20
	maxResponseBytes = 4 << 20
)

// Client is a concurrent-safe Tavily search adapter.
type Client struct {
	apiKey   string
	endpoint string
	client   *http.Client
}

var _ providers.Provider = (*Client)(nil)

// New creates a Tavily adapter without performing any external request.
// Search deadlines are supplied by the caller's context.
func New(apiKey string) (*Client, error) {
	if apiKey == "" || strings.IndexFunc(apiKey, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 {
		return nil, errors.New("tavily: API key is required without whitespace or control characters")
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
	Query             string `json:"query"`
	SearchDepth       string `json:"search_depth"`
	MaxResults        int    `json:"max_results"`
	AutoParameters    bool   `json:"auto_parameters"`
	IncludeAnswer     bool   `json:"include_answer"`
	IncludeRawContent bool   `json:"include_raw_content"`
	IncludeImages     bool   `json:"include_images"`
}

type searchResponse struct {
	Results []searchResult `json:"results"`
}

type searchResult struct {
	URL     string  `json:"url"`
	Title   *string `json:"title"`
	Content *string `json:"content"`
}

// ValidateSearch checks locally whether the adapter can handle a request.
func (c *Client) ValidateSearch(query string, count int) error {
	if strings.TrimSpace(query) == "" || count <= 0 {
		return errors.New("tavily: query must not be blank and count must be positive")
	}
	return nil
}

// Search makes at most one basic Tavily search request. Counts above the
// API's limit are capped rather than issuing additional paid requests.
func (c *Client) Search(ctx context.Context, query string, count int) ([]providers.Result, error) {
	if err := c.ValidateSearch(query, count); err != nil {
		return nil, err
	}

	limit := min(count, maxResults)
	payload, err := json.Marshal(searchRequest{
		Query:       query,
		SearchDepth: "basic",
		MaxResults:  limit,
	})
	if err != nil {
		return nil, errors.New("tavily: failed to encode search request")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("tavily: failed to construct search request")
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("tavily: search request failed")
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
		return nil, errors.New("tavily: failed to read search response")
	}
	if len(body) > maxResponseBytes {
		return nil, errors.New("tavily: search response exceeds size limit")
	}

	var response searchResponse
	if err := json.Unmarshal(body, &response); err != nil || response.Results == nil {
		return nil, errors.New("tavily: invalid search response")
	}

	results := make([]providers.Result, 0, min(len(response.Results), limit))
	for _, result := range response.Results {
		link, err := url.Parse(result.URL)
		if err != nil || (link.Scheme != "http" && link.Scheme != "https") || link.Hostname() == "" || link.User != nil {
			continue
		}
		results = append(results, providers.Result{
			Link:    result.URL,
			Title:   result.Title,
			Snippet: result.Content,
		})
		if len(results) == limit {
			break
		}
	}
	if len(response.Results) > 0 && len(results) == 0 {
		return nil, errors.New("tavily: search response contains no valid result URLs")
	}
	return results, nil
}
