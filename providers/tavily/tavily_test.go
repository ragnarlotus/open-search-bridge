package tavily

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ragnarlotus/open-search-bridge/providers"
)

const testAPIKey = "tvly-test-only"

func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	client, err := New(testAPIKey)
	if err != nil {
		t.Fatal(err)
	}
	client.endpoint = server.URL + "/search"
	return client
}

func TestNewRejectsInvalidCredentials(t *testing.T) {
	for _, key := range []string{"", " ", "test key", "test\nkey", "test\x00key"} {
		if _, err := New(key); err == nil {
			t.Errorf("expected invalid credential rejection for %q", key)
		}
	}
	client, err := New(testAPIKey)
	if err != nil {
		t.Fatal(err)
	}
	if client.endpoint != searchEndpoint {
		t.Fatalf("unexpected default endpoint: %s", client.endpoint)
	}
}

func TestSearchRequestAndNormalization(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/search" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+testAPIKey {
			t.Error("unexpected authorization header")
		}
		if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != "application/json" {
			t.Error("expected JSON request and response")
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("invalid request JSON: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		want := map[string]any{
			"query":               `Go "SQLite"`,
			"search_depth":        "basic",
			"max_results":         float64(3),
			"auto_parameters":     false,
			"include_answer":      false,
			"include_raw_content": false,
			"include_images":      false,
		}
		if !reflect.DeepEqual(payload, want) {
			t.Errorf("payload = %v; want %v", payload, want)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"results":[
			{"url":"https://example.com/first","title":"First","content":"First snippet","score":0.95},
			{"url":"not-a-link","title":"Unusable"},
			{"url":"https://example.com/second","title":null},
			{"url":"http://example.com/third","content":"Third snippet"}
		],"response_time":0.23}`)
	})

	results, err := client.Search(context.Background(), "Go \"SQLite\"", 3)
	if err != nil {
		t.Fatal(err)
	}
	title, firstSnippet, thirdSnippet := "First", "First snippet", "Third snippet"
	want := []providers.Result{
		{Link: "https://example.com/first", Title: &title, Snippet: &firstSnippet},
		{Link: "https://example.com/second"},
		{Link: "http://example.com/third", Snippet: &thirdSnippet},
	}
	if !reflect.DeepEqual(results, want) {
		t.Fatalf("results = %+v; want %+v", results, want)
	}
}

func TestSearchCapsResultCountWithoutExtraRequests(t *testing.T) {
	var calls atomic.Int32
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var payload searchRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.MaxResults != maxResults {
			t.Errorf("expected max_results=%d; got %d, %v", maxResults, payload.MaxResults, err)
		}
		records := make([]searchResult, maxResults+1)
		for i := range records {
			records[i].URL = "https://example.com/result"
		}
		json.NewEncoder(w).Encode(searchResponse{Results: records})
	})
	results, err := client.Search(context.Background(), "query", 50)
	if err != nil || len(results) != maxResults || calls.Load() != 1 {
		t.Fatalf("results=%d, calls=%d, err=%v; want %d results and one call", len(results), calls.Load(), err, maxResults)
	}
}

func TestSearchEmptyAndMalformedResponses(t *testing.T) {
	tests := []struct {
		name         string
		body         string
		wantCategory string
	}{
		{"empty results", `{"results":[]}`, ""},
		{"missing results", `{"query":"test"}`, "invalid-response"},
		{"null results", `{"results":null}`, "invalid-response"},
		{"wrong results type", `{"results":{}}`, "invalid-response"},
		{"invalid JSON", `{"results":[`, "invalid-response"},
		{"trailing data", `{"results":[]}{"results":[]}`, "invalid-response"},
		{"invalid URLs", `{"results":[{"url":"javascript:alert(1)"},{"url":"https://user:pass@example.com/"},{"url":"https://"}]}`, "invalid-result-urls"},
		{"oversized body", strings.Repeat(" ", maxResponseBytes+1), "response-too-large"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, tt.body)
			})
			results, err := client.Search(context.Background(), "query", 1)
			if tt.wantCategory != "" {
				if err == nil {
					t.Fatalf("expected error; got %v", results)
				}
				if got := providers.ErrorCategory(err); got != tt.wantCategory {
					t.Errorf("error category = %q; want %q", got, tt.wantCategory)
				}
				return
			}
			if err != nil || results == nil || len(results) != 0 {
				t.Fatalf("expected empty successful response; got %v, %v", results, err)
			}
		})
	}
}

func TestSearchReturnsSafeHTTPStatusErrors(t *testing.T) {
	for _, code := range []int{400, 401, 429, 432, 433, 434, 500, 503} {
		client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			io.WriteString(w, "sensitive-body-marker "+testAPIKey)
		})
		_, err := client.Search(context.Background(), "query", 1)
		var status *providers.HTTPStatusError
		if !errors.As(err, &status) || status.StatusCode != code {
			t.Errorf("expected status %d; got %v", code, err)
		} else if strings.Contains(err.Error(), "sensitive-body-marker") || strings.Contains(err.Error(), testAPIKey) {
			t.Error("error leaked upstream response content")
		}
	}
}

func TestSearchDoesNotFollowRedirects(t *testing.T) {
	var calls atomic.Int32
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	})
	_, err := client.Search(context.Background(), "query", 1)
	var status *providers.HTTPStatusError
	if !errors.As(err, &status) || status.StatusCode != http.StatusTemporaryRedirect || calls.Load() != 1 {
		t.Fatalf("expected one request and redirect status; got calls=%d, err=%v", calls.Load(), err)
	}
}

func TestSearchCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client := newTestClient(t, func(_ http.ResponseWriter, r *http.Request) {
		cancel()
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
	})
	if _, err := client.Search(ctx, "query", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation; got %v", err)
	}
}

func TestSearchInvalidInputDoesNotContactAPI(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("invalid search contacted API")
		w.WriteHeader(http.StatusInternalServerError)
	})
	if _, err := client.Search(context.Background(), " ", 1); err == nil {
		t.Error("expected blank query error")
	}
	if _, err := client.Search(context.Background(), "query", 0); err == nil {
		t.Error("expected invalid count error")
	}
}
