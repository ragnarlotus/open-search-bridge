package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ragnarlotus/open-search-bridge/internal/config"
	"github.com/ragnarlotus/open-search-bridge/internal/search"
	"github.com/ragnarlotus/open-search-bridge/internal/storage"
	"github.com/ragnarlotus/open-search-bridge/providers"
)

const testAPIKey = "bridge-test-only"

type searchFunc func(context.Context, string, int) ([]providers.Result, error)

func (searchFunc) ValidateSearch(_ string, _ int) error { return nil }

func (f searchFunc) Search(ctx context.Context, query string, count int) ([]providers.Result, error) {
	return f(ctx, query, count)
}

func testHandler(t *testing.T, searcher Searcher) *Handler {
	t.Helper()
	h, err := New(searcher, testAPIKey, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func searchHTTP(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testAPIKey)
	r.Header.Set("Content-Type", "application/json")
	return r
}

func serve(h *Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func expectHTTPError(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if w.Code != status || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status=%d, content type=%q, body=%s; want status=%d and JSON", w.Code, w.Header().Get("Content-Type"), w.Body, status)
	}
	var response errorResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.Error != code {
		t.Fatalf("body=%s, err=%v; want error %q", w.Body, err, code)
	}
}

func TestNewRejectsInvalidDependenciesAndKey(t *testing.T) {
	searcher := searchFunc(func(context.Context, string, int) ([]providers.Result, error) {
		return nil, nil
	})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := New(nil, testAPIKey, logger); err == nil {
		t.Error("expected missing searcher error")
	}
	if _, err := New(searcher, testAPIKey, nil); err == nil {
		t.Error("expected missing logger error")
	}
	for _, key := range []string{"", " ", "test key", "test\nkey", "test\x00key"} {
		if _, err := New(searcher, key, logger); err == nil {
			t.Errorf("expected invalid key error for %q", key)
		}
	}
}

func TestOpenWebUIResponseContract(t *testing.T) {
	title, snippet := "Example title", "Example snippet"
	want := []providers.Result{
		{Link: "https://example.com/first", Title: &title, Snippet: &snippet},
		{Link: "https://example.com/second"},
	}
	r := searchHTTP(http.MethodPost, "/search", "{\"query\":\"Go SQLite\",\"count\":5}")
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	r.Header.Set("User-Agent", "Open WebUI")
	r.Header.Set("Authorization", "bearer "+testAPIKey)

	calls := 0
	h := testHandler(t, searchFunc(func(ctx context.Context, query string, count int) ([]providers.Result, error) {
		calls++
		if ctx != r.Context() || query != "Go SQLite" || count != 5 {
			t.Errorf("unexpected delegated request: query=%q count=%d", query, count)
		}
		return want, nil
	}))

	w := serve(h, r)
	if w.Code != http.StatusOK || calls != 1 || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status=%d calls=%d headers=%v body=%s", w.Code, calls, w.Header(), w.Body)
	}
	var results []providers.Result
	if err := json.Unmarshal(w.Body.Bytes(), &results); err != nil || !reflect.DeepEqual(results, want) {
		t.Fatalf("unexpected search response: %s (%v)", w.Body, err)
	}
	var raw []map[string]any
	wantJSON := []map[string]any{
		{"link": "https://example.com/first", "title": title, "snippet": snippet},
		{"link": "https://example.com/second", "title": nil, "snippet": nil},
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil || !reflect.DeepEqual(raw, wantJSON) {
		t.Fatalf("unexpected JSON fields: %s (%v)", w.Body, err)
	}
}

func TestSuccessfulEmptySearchIsAnArray(t *testing.T) {
	h := testHandler(t, searchFunc(func(context.Context, string, int) ([]providers.Result, error) {
		return nil, nil
	}))
	w := serve(h, searchHTTP(http.MethodPost, "/search", "{\"query\":\"test\",\"count\":1}"))
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("expected successful empty array; status=%d body=%s", w.Code, w.Body)
	}
}

func TestInvalidRequestsNeverReachSearch(t *testing.T) {
	h := testHandler(t, searchFunc(func(context.Context, string, int) ([]providers.Result, error) {
		t.Error("invalid request reached the search service")
		return nil, nil
	}))
	const valid = "{\"query\":\"test\",\"count\":1}"
	for _, tt := range []struct {
		name      string
		method    string
		path      string
		auth      []string
		mediaType string
		body      string
		status    int
		code      string
	}{
		{"unknown path", http.MethodPost, "/other", []string{"Bearer " + testAPIKey}, "application/json", valid, 404, "not-found"},
		{"wrong method", http.MethodGet, "/search", []string{"Bearer " + testAPIKey}, "application/json", valid, 405, "method-not-allowed"},
		{"missing auth", http.MethodPost, "/search", nil, "application/json", valid, 401, "unauthorized"},
		{"wrong auth", http.MethodPost, "/search", []string{"Bearer wrong-key"}, "application/json", valid, 401, "unauthorized"},
		{"wrong scheme", http.MethodPost, "/search", []string{"Basic " + testAPIKey}, "application/json", valid, 401, "unauthorized"},
		{"empty token", http.MethodPost, "/search", []string{"Bearer "}, "application/json", valid, 401, "unauthorized"},
		{"duplicate auth", http.MethodPost, "/search", []string{"Bearer " + testAPIKey, "Bearer other"}, "application/json", valid, 401, "unauthorized"},
		{"missing media type", http.MethodPost, "/search", []string{"Bearer " + testAPIKey}, "", valid, 415, "unsupported-media-type"},
		{"wrong media type", http.MethodPost, "/search", []string{"Bearer " + testAPIKey}, "text/plain", valid, 415, "unsupported-media-type"},
		{"oversized body", http.MethodPost, "/search", []string{"Bearer " + testAPIKey}, "application/json", strings.Repeat(" ", maxRequestBytes+1), 413, "request-too-large"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := searchHTTP(tt.method, tt.path, tt.body)
			r.Header.Del("Authorization")
			for _, value := range tt.auth {
				r.Header.Add("Authorization", value)
			}
			r.Header.Set("Content-Type", tt.mediaType)
			w := serve(h, r)
			expectHTTPError(t, w, tt.status, tt.code)
			if tt.status == http.StatusUnauthorized && w.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Error("missing Bearer authentication challenge")
			}
			if tt.status == http.StatusMethodNotAllowed && w.Header().Get("Allow") != http.MethodPost {
				t.Error("missing allowed method header")
			}
		})
	}

	for _, body := range []string{
		"", "{", "null", "[]", "{\"query\":\"test\"}", "{\"count\":1}", "{\"query\":\" \",\"count\":1}",
		"{\"query\":123,\"count\":1}", "{\"query\":\"test\",\"count\":\"1\"}", "{\"query\":\"test\",\"count\":1.5}",
		"{\"query\":\"test\",\"count\":0}", "{\"query\":\"test\",\"count\":-1}", "{\"query\":\"test\",\"count\":null}",
		"{\"query\":\"test\",\"count\":1,\"other\":true}", valid + valid, valid + "garbage",
	} {
		t.Run(body, func(t *testing.T) {
			w := serve(h, searchHTTP(http.MethodPost, "/search", body))
			expectHTTPError(t, w, http.StatusBadRequest, "invalid-request")
		})
	}

	// Content length may be unknown (for example, chunked input).
	r := searchHTTP(http.MethodPost, "/search", strings.Repeat(" ", maxRequestBytes+1))
	r.ContentLength = -1
	expectHTTPError(t, serve(h, r), http.StatusRequestEntityTooLarge, "request-too-large")
}

func TestSearchErrorMappingAndLogRedaction(t *testing.T) {
	tests := []struct {
		err    error
		status int
		code   string
	}{
		{search.ErrInvalidSearch, 400, "invalid-request"},
		{search.ErrNoProviderAvailable, 503, "no-provider-available"},
		{search.ErrSearchFailed, 502, "search-failed"},
		{context.DeadlineExceeded, 504, "request-timeout"},
		{errors.New("database failure"), 500, "internal-error"},
	}
	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			var logs bytes.Buffer
			h, err := New(searchFunc(func(context.Context, string, int) ([]providers.Result, error) {
				return nil, fmt.Errorf("private-error-marker: %w", tt.err)
			}), testAPIKey, slog.New(slog.NewTextHandler(&logs, nil)))
			if err != nil {
				t.Fatal(err)
			}
			w := serve(h, searchHTTP(http.MethodPost, "/search", "{\"query\":\"private-query-marker\",\"count\":1}"))
			expectHTTPError(t, w, tt.status, tt.code)
			if !strings.Contains(logs.String(), "code="+tt.code) {
				t.Errorf("expected safe diagnostic code in logs: %s", logs.String())
			}
			for _, secret := range []string{"private-error-marker", "private-query-marker", testAPIKey} {
				if strings.Contains(w.Body.String(), secret) || strings.Contains(logs.String(), secret) {
					t.Error("HTTP response or logs exposed sensitive request data")
				}
			}
		})
	}
}

func TestSearchCancellationAndDeadline(t *testing.T) {
	h := testHandler(t, searchFunc(func(ctx context.Context, _ string, _ int) ([]providers.Result, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}))
	r := searchHTTP(http.MethodPost, "/search", "{\"query\":\"test\",\"count\":1}")
	ctx, cancel := context.WithCancel(r.Context())
	cancel()
	w := serve(h, r.WithContext(ctx))
	if w.Body.Len() != 0 {
		t.Fatalf("cancelled request wrote a response: %s", w.Body)
	}
	timedOut, stop := context.WithDeadline(r.Context(), time.Now().Add(-time.Second))
	defer stop()
	r = searchHTTP(http.MethodPost, "/search", "{\"query\":\"test\",\"count\":1}")
	expectHTTPError(t, serve(h, r.WithContext(timedOut)), http.StatusGatewayTimeout, "request-timeout")
}

func TestHTTPIntegrationWithSearchCoordinator(t *testing.T) {
	store, err := storage.Open(context.Background(), t.TempDir(), "quota.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	cfg := config.Config{
		Balancer: config.BalancerConfig{
			Strategy:               "priority",
			Order:                  []string{"a", "b"},
			FailureThreshold:       3,
			CooldownSeconds:        60,
			ProviderTimeoutSeconds: 30,
		},
		Providers: map[string]config.ProviderConfig{
			"a": {Enabled: true, Weight: 1, MonthlyLimit: 1, MonthlyResetDay: 1},
			"b": {Enabled: true, Weight: 1, MonthlyLimit: 1, MonthlyResetDay: 1},
		},
	}
	calls := make([]string, 0, 2)
	coordinator, err := search.New(cfg, map[string]providers.Provider{
		"a": searchFunc(func(context.Context, string, int) ([]providers.Result, error) {
			calls = append(calls, "a")
			return nil, errors.New("simulated failure")
		}),
		"b": searchFunc(func(context.Context, string, int) ([]providers.Result, error) {
			calls = append(calls, "b")
			return []providers.Result{{Link: "https://example.com/result"}}, nil
		}),
	}, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	h := testHandler(t, coordinator)
	const body = "{\"query\":\"test\",\"count\":1}"
	w := serve(h, searchHTTP(http.MethodPost, "/search", body))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "https://example.com/result") || !reflect.DeepEqual(calls, []string{"a", "b"}) {
		t.Fatalf("expected sequential failover result: status=%d body=%s calls=%v", w.Code, w.Body, calls)
	}
	expectHTTPError(t, serve(h, searchHTTP(http.MethodPost, "/search", body)), http.StatusServiceUnavailable, "no-provider-available")
	if len(calls) != 2 {
		t.Fatalf("exhausted providers were contacted: %v", calls)
	}
}

// deadlineRecorder implements the write-deadline operation exposed by
// real net/http response writers.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (r *deadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	r.deadline = deadline
	return nil
}

func TestResponseWriteDeadlineBeginsAfterSearch(t *testing.T) {
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	h := testHandler(t, searchFunc(func(context.Context, string, int) ([]providers.Result, error) {
		if !w.deadline.IsZero() {
			t.Error("response deadline was set before the search completed")
		}
		return nil, nil
	}))
	before := time.Now()
	h.ServeHTTP(w, searchHTTP(http.MethodPost, "/search", "{\"query\":\"test\",\"count\":1}"))
	after := time.Now()
	if w.Code != http.StatusOK || w.deadline.Before(before.Add(responseTimeout)) || w.deadline.After(after.Add(responseTimeout)) {
		t.Fatalf("unexpected response deadline: status=%d deadline=%v", w.Code, w.deadline)
	}
}
