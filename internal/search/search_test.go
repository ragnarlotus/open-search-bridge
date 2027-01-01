package search

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ragnarlotus/open-search-bridge/internal/config"
	"github.com/ragnarlotus/open-search-bridge/internal/storage"
	"github.com/ragnarlotus/open-search-bridge/providers"
)

type providerFunc func(context.Context, string, int) ([]providers.Result, error)

func (providerFunc) ValidateSearch(_ string, _ int) error { return nil }

func (f providerFunc) Search(ctx context.Context, query string, count int) ([]providers.Result, error) {
	return f(ctx, query, count)
}

func searchTestConfig() config.Config {
	return config.Config{
		Balancer: config.BalancerConfig{
			Strategy:               "priority",
			Order:                  []string{"a", "b"},
			FailureThreshold:       2,
			CooldownSeconds:        60,
			ProviderTimeoutSeconds: 30,
		},
		Providers: map[string]config.ProviderConfig{
			"a": {Enabled: true, Weight: 1, MonthlyLimit: 10, MonthlyResetDay: 1},
			"b": {Enabled: true, Weight: 1, MonthlyLimit: 10, MonthlyResetDay: 1},
		},
	}
}

func makeSearchService(t *testing.T, cfg config.Config, registered map[string]providers.Provider) *Service {
	t.Helper()
	store, err := storage.Open(context.Background(), t.TempDir(), "quota.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	s, err := New(cfg, registered, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time {
		return time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	}
	return s
}

func expectSearch(t *testing.T, s *Service, name string) {
	t.Helper()
	results, err := s.Search(context.Background(), "query", 1)
	if err != nil || len(results) != 1 || results[0].Link != "https://example.com/"+name {
		t.Fatalf("expected result from %s; got %v, %v", name, results, err)
	}
}

func expectUsage(t *testing.T, s *Service, name, period string, want int64) {
	t.Helper()
	used, err := s.store.Usage(context.Background(), name, period)
	if err != nil || used != want {
		t.Fatalf("usage %s/%s: got %d, %v; want %d", name, period, used, err, want)
	}
}

func TestSearchExhaustionAndMonthlyRenewal(t *testing.T) {
	cfg := searchTestConfig()
	for name, settings := range cfg.Providers {
		settings.MonthlyLimit = 1
		settings.MonthlyResetDay = 15
		cfg.Providers[name] = settings
	}
	s := makeSearchService(t, cfg, map[string]providers.Provider{
		"a": simulatedProvider{name: "a"},
		"b": simulatedProvider{name: "b"},
	})
	now := time.Date(2026, 12, 14, 23, 59, 59, 0, time.UTC)
	s.now = func() time.Time { return now }

	expectSearch(t, s, "a")
	expectSearch(t, s, "b")
	if _, err := s.Search(context.Background(), "query", 1); !errors.Is(err, ErrNoProviderAvailable) {
		t.Fatalf("expected quota exhaustion; got %v", err)
	}
	expectUsage(t, s, "a", "2026-11", 1)
	expectUsage(t, s, "b", "2026-11", 1)

	now = now.Add(time.Second)
	expectSearch(t, s, "a")
	expectUsage(t, s, "a", "2026-12", 1)
	expectUsage(t, s, "b", "2026-12", 0)
	expectUsage(t, s, "a", "2026-11", 1)
}

func TestSearchFailoverAndSuccessfulEmptyResult(t *testing.T) {
	var calls []string
	s := makeSearchService(t, searchTestConfig(), map[string]providers.Provider{
		"a": providerFunc(func(context.Context, string, int) ([]providers.Result, error) {
			calls = append(calls, "a")
			return nil, errors.New("simulated failure")
		}),
		"b": providerFunc(func(_ context.Context, query string, count int) ([]providers.Result, error) {
			calls = append(calls, "b")
			if query != "query" || count != 3 {
				t.Fatalf("unexpected provider request: %q, %d", query, count)
			}
			return nil, nil
		}),
	})
	results, err := s.Search(context.Background(), "query", 3)
	if err != nil || results == nil || len(results) != 0 {
		t.Fatalf("expected non-nil empty success; got %v, %v", results, err)
	}
	if len(calls) != 2 || calls[0] != "a" || calls[1] != "b" {
		t.Fatalf("unexpected failover sequence: %v", calls)
	}
	expectUsage(t, s, "a", "2026-12", 1)
	expectUsage(t, s, "b", "2026-12", 1)
}

func TestSearchAllAttemptsFailOnlyOnce(t *testing.T) {
	fail := providerFunc(func(context.Context, string, int) ([]providers.Result, error) {
		return nil, errors.New("simulated failure")
	})
	s := makeSearchService(t, searchTestConfig(), map[string]providers.Provider{"a": fail, "b": fail})
	if _, err := s.Search(context.Background(), "query", 1); !errors.Is(err, ErrSearchFailed) {
		t.Fatalf("expected search failure; got %v", err)
	}
	expectUsage(t, s, "a", "2026-12", 1)
	expectUsage(t, s, "b", "2026-12", 1)
}

func TestSearchCooldownAndRecovery(t *testing.T) {
	failing := true
	calls := 0
	s := makeSearchService(t, searchTestConfig(), map[string]providers.Provider{
		"a": providerFunc(func(ctx context.Context, query string, count int) ([]providers.Result, error) {
			calls++
			if failing {
				return nil, errors.New("simulated failure")
			}
			return simulatedProvider{name: "a"}.Search(ctx, query, count)
		}),
		"b": simulatedProvider{name: "b"},
	})
	now := s.now()
	s.now = func() time.Time { return now }

	expectSearch(t, s, "b")
	failing = false
	expectSearch(t, s, "a") // Success resets the consecutive-failure streak.
	failing = true
	expectSearch(t, s, "b")
	expectSearch(t, s, "b") // Second consecutive failure starts cooldown.
	expectSearch(t, s, "b")
	if calls != 4 {
		t.Fatalf("blocked provider was invoked: calls=%d", calls)
	}
	now = now.Add(59 * time.Second)
	expectSearch(t, s, "b")
	if calls != 4 {
		t.Fatal("provider returned before cooldown expired")
	}
	now = now.Add(time.Second)
	failing = false
	expectSearch(t, s, "a")
	expectUsage(t, s, "a", "2026-12", 5)
}

func TestHealthIgnoresOutcomesFromBeforeLatestBlock(t *testing.T) {
	cfg := searchTestConfig()
	cfg.Balancer.FailureThreshold = 1
	s := makeSearchService(t, cfg, map[string]providers.Provider{
		"a": simulatedProvider{name: "a"},
		"b": simulatedProvider{name: "b"},
	})
	now := s.now()
	s.now = func() time.Time { return now }
	generation, _ := s.admit("a", now)
	s.recordOutcome("a", generation, false)
	now = now.Add(60 * time.Second)
	current, available := s.admit("a", now)
	if !available || current == generation {
		t.Fatal("expected a new generation after cooldown")
	}
	s.recordOutcome("a", generation, false)
	if _, available := s.admit("a", now); !available {
		t.Fatal("stale failure blocked a recovered provider")
	}
}

func TestSearchCancellationAndInvalidInput(t *testing.T) {
	cfg := searchTestConfig()
	cfg.Balancer.FailureThreshold = 1
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	s := makeSearchService(t, cfg, map[string]providers.Provider{
		"a": providerFunc(func(context.Context, string, int) ([]providers.Result, error) {
			cancel()
			return nil, context.Canceled
		}),
		"b": simulatedProvider{name: "b"},
	})
	if _, err := s.Search(ctx, " ", 1); !errors.Is(err, ErrInvalidSearch) {
		t.Fatalf("expected invalid search; got %v", err)
	}
	if _, err := s.Search(ctx, "query", 0); !errors.Is(err, ErrInvalidSearch) {
		t.Fatalf("expected invalid count; got %v", err)
	}
	expectUsage(t, s, "a", "2026-12", 0)
	if _, err := s.Search(ctx, "query", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation; got %v", err)
	}
	if _, err := s.Search(ctx, "query", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected pre-cancelled search; got %v", err)
	}
	expectUsage(t, s, "a", "2026-12", 1)
	expectUsage(t, s, "b", "2026-12", 0)
	if _, available := s.admit("a", s.now()); !available {
		t.Fatal("client cancellation blocked a provider")
	}
}

func TestSearchTimeoutTriggersFailover(t *testing.T) {
	cfg := searchTestConfig()
	cfg.Balancer.FailureThreshold = 1
	s := makeSearchService(t, cfg, map[string]providers.Provider{
		"a": providerFunc(func(ctx context.Context, _ string, _ int) ([]providers.Result, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}),
		"b": simulatedProvider{name: "b"},
	})
	s.timeout = 20 * time.Millisecond
	expectSearch(t, s, "b")
	expectUsage(t, s, "a", "2026-12", 1)
	expectUsage(t, s, "b", "2026-12", 1)
	if _, available := s.admit("a", s.now()); available {
		t.Fatal("timed-out provider was not blocked")
	}
}

func TestConcurrentSearchesNeverExceedQuota(t *testing.T) {
	cfg := searchTestConfig()
	cfg.Providers["a"] = config.ProviderConfig{Enabled: true, Weight: 1, MonthlyLimit: 4, MonthlyResetDay: 1}
	cfg.Providers["b"] = config.ProviderConfig{Enabled: false, Weight: 1, MonthlyResetDay: 1}
	var calls atomic.Int64
	s := makeSearchService(t, cfg, map[string]providers.Provider{
		"a": providerFunc(func(ctx context.Context, query string, count int) ([]providers.Result, error) {
			calls.Add(1)
			return simulatedProvider{name: "a"}.Search(ctx, query, count)
		}),
	})
	const workers = 16
	start := make(chan struct{})
	outcomes := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			<-start
			_, err := s.Search(context.Background(), "query", 1)
			outcomes <- err
		}()
	}
	close(start)
	successes := 0
	for i := 0; i < workers; i++ {
		err := <-outcomes
		if err == nil {
			successes++
		} else if !errors.Is(err, ErrNoProviderAvailable) {
			t.Errorf("unexpected concurrent search error: %v", err)
		}
	}
	if successes != 4 || calls.Load() != 4 {
		t.Fatalf("successes=%d, invocations=%d; want 4 each", successes, calls.Load())
	}
	expectUsage(t, s, "a", "2026-12", 4)
}

func TestQuotaPeriod(t *testing.T) {
	tests := []struct {
		now      string
		resetDay int
		want     string
	}{
		{"2027-01-01T00:00:00Z", 1, "2027-01"},
		{"2027-01-01T00:01:00+01:00", 1, "2026-12"},
		{"2027-01-14T23:59:59Z", 15, "2026-12"},
		{"2027-01-15T00:00:00Z", 15, "2027-01"},
		{"2027-02-27T23:59:59Z", 31, "2027-01"},
		{"2027-02-28T00:00:00Z", 31, "2027-02"},
		{"2028-02-28T23:59:59Z", 31, "2028-01"},
		{"2028-02-29T00:00:00Z", 31, "2028-02"},
		{"2028-03-30T23:59:59Z", 31, "2028-02"},
		{"2028-03-31T00:00:00Z", 31, "2028-03"},
	}
	for _, tt := range tests {
		now, err := time.Parse(time.RFC3339, tt.now)
		if err != nil {
			t.Fatal(err)
		}
		if got := quotaPeriod(now, tt.resetDay); got != tt.want {
			t.Errorf("quotaPeriod(%s, %d) = %s; want %s", tt.now, tt.resetDay, got, tt.want)
		}
	}
}

func TestSearchLogsHTTPStatusWithoutRawError(t *testing.T) {
	s := makeSearchService(t, searchTestConfig(), map[string]providers.Provider{
		"a": providerFunc(func(context.Context, string, int) ([]providers.Result, error) {
			return nil, fmt.Errorf("sensitive-error-marker: %w", &providers.HTTPStatusError{StatusCode: 432})
		}),
		"b": simulatedProvider{name: "b"},
	})
	var logs bytes.Buffer
	s.logger = slog.New(slog.NewTextHandler(&logs, nil))

	expectSearch(t, s, "b")
	if !strings.Contains(logs.String(), "http_status=432") {
		t.Errorf("expected upstream status in logs: %s", logs.String())
	}
	if strings.Contains(logs.String(), "sensitive-error-marker") {
		t.Error("logs contain raw provider error")
	}
}

type validatedProvider struct {
	providerFunc
	validate func(string, int) error
}

func (p validatedProvider) ValidateSearch(query string, count int) error {
	return p.validate(query, count)
}

func TestUnsupportedSearchSkipsInstanceWithoutQuotaOrHealthPenalty(t *testing.T) {
	cfg := searchTestConfig()
	cfg.Balancer.FailureThreshold = 1
	cfg.Providers["a"] = config.ProviderConfig{Adapter: "simulated", Enabled: true, Weight: 1, MonthlyLimit: 2, MonthlyResetDay: 1}
	cfg.Providers["b"] = config.ProviderConfig{Adapter: "simulated", Enabled: true, Weight: 1, MonthlyLimit: 2, MonthlyResetDay: 1}

	firstCalls := 0
	s := makeSearchService(t, cfg, map[string]providers.Provider{
		"a": validatedProvider{
			providerFunc: func(ctx context.Context, query string, count int) ([]providers.Result, error) {
				firstCalls++
				return simulatedProvider{name: "a"}.Search(ctx, query, count)
			},
			validate: func(query string, _ int) error {
				if len(query) > 5 {
					return errors.New("simulated input restriction")
				}
				return nil
			},
		},
		"b": validatedProvider{
			providerFunc: simulatedProvider{name: "b"}.Search,
			validate:     func(string, int) error { return nil },
		},
	})

	for i := 0; i < 2; i++ {
		results, err := s.Search(context.Background(), "longer", 1)
		if err != nil || len(results) != 1 || results[0].Link != "https://example.com/b" {
			t.Fatalf("expected compatible instance response: %v, %v", results, err)
		}
	}
	if _, err := s.Search(context.Background(), "longer", 1); !errors.Is(err, ErrNoProviderAvailable) {
		t.Fatalf("expected compatible instance quota exhaustion; got %v", err)
	}
	if firstCalls != 0 {
		t.Fatalf("incompatible instance was invoked %d times", firstCalls)
	}
	expectUsage(t, s, "a", "2026-12", 0)
	expectUsage(t, s, "b", "2026-12", 2)
	if _, available := s.admit("a", s.now()); !available {
		t.Fatal("unsupported search blocked an instance")
	}
	expectSearch(t, s, "a")
	expectUsage(t, s, "a", "2026-12", 1)
}

func TestAllInstancesRejectSearchBeforeReservation(t *testing.T) {
	reject := validatedProvider{
		providerFunc: func(context.Context, string, int) ([]providers.Result, error) {
			t.Error("unsupported request invoked adapter")
			return nil, errors.New("unexpected invocation")
		},
		validate: func(string, int) error { return errors.New("unsupported input") },
	}
	s := makeSearchService(t, searchTestConfig(), map[string]providers.Provider{"a": reject, "b": reject})
	if _, err := s.Search(context.Background(), "query", 1); !errors.Is(err, ErrInvalidSearch) {
		t.Fatalf("expected invalid search when no instance supports it; got %v", err)
	}
	for _, name := range []string{"a", "b"} {
		expectUsage(t, s, name, "2026-12", 0)
		if _, available := s.admit(name, s.now()); !available {
			t.Fatalf("instance %s was blocked", name)
		}
	}
}

func TestInstancesOfSameAdapterHaveIndependentQuotaAndHealth(t *testing.T) {
	cfg := searchTestConfig()
	cfg.Balancer.FailureThreshold = 1
	cfg.Providers["a"] = config.ProviderConfig{Adapter: "simulated", Enabled: true, Weight: 1, MonthlyLimit: 2, MonthlyResetDay: 1}
	cfg.Providers["b"] = config.ProviderConfig{Adapter: "simulated", Enabled: true, Weight: 1, MonthlyLimit: 1, MonthlyResetDay: 1}
	failing := true
	s := makeSearchService(t, cfg, map[string]providers.Provider{
		"a": providerFunc(func(ctx context.Context, query string, count int) ([]providers.Result, error) {
			if failing {
				return nil, errors.New("simulated instance failure")
			}
			return simulatedProvider{name: "a"}.Search(ctx, query, count)
		}),
		"b": providerFunc(simulatedProvider{name: "b"}.Search),
	})
	now := s.now()
	s.now = func() time.Time { return now }

	expectSearch(t, s, "b")
	expectUsage(t, s, "a", "2026-12", 1)
	expectUsage(t, s, "b", "2026-12", 1)
	if _, available := s.admit("a", now); available {
		t.Fatal("failing instance was not blocked")
	}
	if _, available := s.admit("b", now); !available {
		t.Fatal("failure blocked a different instance of the same adapter")
	}
	if _, err := s.Search(context.Background(), "query", 1); !errors.Is(err, ErrNoProviderAvailable) {
		t.Fatalf("expected blocked and exhausted instances to be unavailable; got %v", err)
	}

	now = now.Add(60 * time.Second)
	failing = false
	expectSearch(t, s, "a")
	expectUsage(t, s, "a", "2026-12", 2)
	expectUsage(t, s, "b", "2026-12", 1)
}

func TestQuotaProportionalConcurrentReservations(t *testing.T) {
	cfg, _ := testBalancerConfig("quota-proportional")
	for name, limit := range map[string]int64{"a": 250, "b": 500, "c": 1000} {
		settings := cfg.Providers[name]
		settings.MonthlyLimit = limit
		cfg.Providers[name] = settings
	}

	const total = 14
	entered := make(chan string, total)
	release := make(chan struct{})
	registered := make(map[string]providers.Provider)
	for _, name := range []string{"a", "b", "c"} {
		registered[name] = providerFunc(func(ctx context.Context, query string, count int) ([]providers.Result, error) {
			entered <- name
			select {
			case <-release:
				return simulatedProvider{name: name}.Search(ctx, query, count)
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
	}
	s := makeSearchService(t, cfg, registered)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := make(chan struct{})
	outcomes := make(chan error, total)
	for i := 0; i < total; i++ {
		go func() {
			<-start
			_, err := s.Search(ctx, "query", 1)
			outcomes <- err
		}()
	}
	close(start)

	// All requests must enter their network phase before any completes.
	// This also verifies that selection never holds the lock during I/O.
	counts := make(map[string]int64)
	received := 0
collect:
	for received < total {
		select {
		case name := <-entered:
			counts[name]++
			received++
		case <-ctx.Done():
			break collect
		}
	}
	close(release)
	for i := 0; i < total; i++ {
		if err := <-outcomes; err != nil {
			t.Errorf("concurrent search failed: %v", err)
		}
	}
	if received != total || counts["a"] != 2 || counts["b"] != 4 || counts["c"] != 8 {
		t.Fatalf("unexpected concurrent distribution: received %d, counts %v", received, counts)
	}
	for name, want := range map[string]int64{"a": 2, "b": 4, "c": 8} {
		expectUsage(t, s, name, "2026-12", want)
	}
}

func TestQuotaProportionalUsesRecordedFailedAttempts(t *testing.T) {
	cfg := searchTestConfig()
	cfg.Balancer.Strategy = "quota-proportional"
	settings := cfg.Providers["b"]
	settings.MonthlyLimit = 20
	cfg.Providers["b"] = settings

	registered := map[string]providers.Provider{
		"a": providerFunc(func(context.Context, string, int) ([]providers.Result, error) {
			return nil, errors.New("simulated failure")
		}),
		"b": simulatedProvider{name: "b"},
	}
	s := makeSearchService(t, cfg, registered)
	expectSearch(t, s, "b") // a is selected first, fails, and consumes one request.
	expectUsage(t, s, "a", "2026-12", 1)
	expectUsage(t, s, "b", "2026-12", 1)

	// Reconstructing the coordinator loses transient state but not quota
	// history. b has consumed 5% and a 10%; b must be selected first.
	restarted, err := New(cfg, registered, s.store, s.logger)
	if err != nil {
		t.Fatal(err)
	}
	restarted.now = s.now
	expectSearch(t, restarted, "b")
	expectUsage(t, restarted, "a", "2026-12", 1)
	expectUsage(t, restarted, "b", "2026-12", 2)
}

func TestQuotaProportionalRespectsIndependentResetDays(t *testing.T) {
	cfg := searchTestConfig()
	cfg.Balancer.Strategy = "quota-proportional"
	settings := cfg.Providers["b"]
	settings.MonthlyResetDay = 15
	cfg.Providers["b"] = settings

	s := makeSearchService(t, cfg, map[string]providers.Provider{
		"a": simulatedProvider{name: "a"},
		"b": simulatedProvider{name: "b"},
	})
	now := time.Date(2026, 12, 14, 23, 59, 59, 0, time.UTC)
	s.now = func() time.Time { return now }
	for i := 0; i < 5; i++ {
		reserved, err := s.store.TryReserve(context.Background(), "b", "2026-11", 10)
		if err != nil || !reserved {
			t.Fatalf("seed b quota: %v, %v", reserved, err)
		}
	}
	expectSearch(t, s, "a")
	now = now.Add(time.Second)
	expectSearch(t, s, "b") // b's new period is unused; a has consumed 10%.
	expectUsage(t, s, "a", "2026-12", 1)
	expectUsage(t, s, "b", "2026-11", 5)
	expectUsage(t, s, "b", "2026-12", 1)
}

func TestWeightedPrimarySequenceSurvivesIntermittentFailure(t *testing.T) {
	cfg := searchTestConfig()
	cfg.Balancer.Strategy = "smooth-weighted-round-robin"
	settings := cfg.Providers["a"]
	settings.Weight = 3
	cfg.Providers["a"] = settings

	var calls []string
	aCalls := 0
	s := makeSearchService(t, cfg, map[string]providers.Provider{
		"a": providerFunc(func(ctx context.Context, query string, count int) ([]providers.Result, error) {
			calls = append(calls, "a")
			aCalls++
			if aCalls%2 == 1 {
				return nil, errors.New("intermittent failure")
			}
			return simulatedProvider{name: "a"}.Search(ctx, query, count)
		}),
		"b": providerFunc(func(ctx context.Context, query string, count int) ([]providers.Result, error) {
			calls = append(calls, "b")
			return simulatedProvider{name: "b"}.Search(ctx, query, count)
		}),
	})

	for i, want := range []string{"a", "a", "b", "a", "a", "a", "b", "a"} {
		calls = nil
		if _, err := s.Search(context.Background(), "query", 1); err != nil {
			t.Fatalf("search %d: %v", i+1, err)
		}
		if len(calls) == 0 || calls[0] != want {
			t.Fatalf("search %d: calls %v; want primary %s", i+1, calls, want)
		}
	}
}

func TestSearchDiagnosticLogsTrackAttemptsWithoutSensitiveData(t *testing.T) {
	cfg := searchTestConfig()
	cfg.Balancer.FailureThreshold = 1
	settings := cfg.Providers["b"]
	settings.MonthlyLimit = 1
	cfg.Providers["b"] = settings

	failing := true
	s := makeSearchService(t, cfg, map[string]providers.Provider{
		"a": providerFunc(func(ctx context.Context, query string, count int) ([]providers.Result, error) {
			if failing {
				return nil, fmt.Errorf("private-error-marker: %w", providers.ErrTransport)
			}
			return simulatedProvider{name: "a"}.Search(ctx, query, count)
		}),
		"b": providerFunc(func(context.Context, string, int) ([]providers.Result, error) {
			return []providers.Result{{Link: "https://example.com/private-result-marker"}}, nil
		}),
	})
	var logs bytes.Buffer
	s.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	now := s.now()
	s.now = func() time.Time { return now }

	if _, err := s.Search(context.Background(), "private-query-marker", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Search(context.Background(), "private-query-marker", 1); !errors.Is(err, ErrNoProviderAvailable) {
		t.Fatalf("expected blocked/exhausted instances; got %v", err)
	}
	now = now.Add(60 * time.Second)
	failing = false
	expectSearch(t, s, "a")
	expectSearch(t, s, "a")

	output := logs.String()
	for _, want := range []string{
		"search_id=1", "search_id=2", "search_id=3", "search_id=4",
		"search_id=1 provider=a category=transport", "search_id=1 provider=b attempt=2 results=1",
		"attempt=1", "duration_ms=",
		"provider temporarily blocked", "failure_threshold=1",
		"provider monthly quota reached", "period=2026-12", "limit=1",
		"reason=cooldown", "reason=quota-exhausted", "provider cooldown expired",
		"reason=no-provider-available",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("missing diagnostic %q: %s", want, output)
		}
	}
	if strings.Count(output, "provider cooldown expired") != 1 {
		t.Errorf("cooldown expiration should be logged once: %s", output)
	}
	if strings.Count(output, "provider monthly quota reached") != 1 {
		t.Errorf("quota exhaustion should be logged once on reaching the limit: %s", output)
	}
	for _, marker := range []string{"private-error-marker", "private-query-marker", "private-result-marker"} {
		if strings.Contains(output, marker) {
			t.Errorf("diagnostic logs contain sensitive marker %q", marker)
		}
	}
}

func TestUnsupportedSearchLogsSafeReason(t *testing.T) {
	reject := validatedProvider{
		providerFunc: func(context.Context, string, int) ([]providers.Result, error) {
			t.Error("unsupported request invoked adapter")
			return nil, errors.New("unexpected invocation")
		},
		validate: func(string, int) error { return fmt.Errorf("private-marker: %w", providers.ErrQueryTooLong) },
	}
	s := makeSearchService(t, searchTestConfig(), map[string]providers.Provider{"a": reject, "b": reject})
	var logs bytes.Buffer
	s.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if _, err := s.Search(context.Background(), "query", 1); !errors.Is(err, ErrInvalidSearch) {
		t.Fatalf("expected invalid search; got %v", err)
	}
	if output := logs.String(); !strings.Contains(output, "reason=query-too-long") || strings.Contains(output, "private-marker") {
		t.Errorf("unexpected diagnostic: %s", output)
	}
}

func TestQuotaStorageFailureLogsOperation(t *testing.T) {
	s := makeSearchService(t, searchTestConfig(), map[string]providers.Provider{
		"a": simulatedProvider{name: "a"},
		"b": simulatedProvider{name: "b"},
	})
	var logs bytes.Buffer
	s.logger = slog.New(slog.NewTextHandler(&logs, nil))
	if err := s.store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Search(context.Background(), "query", 1); err == nil {
		t.Fatal("expected closed quota store error")
	}
	if output := logs.String(); !strings.Contains(output, "level=ERROR") ||
		!strings.Contains(output, "operation=read-usage") || !strings.Contains(output, "provider=a") ||
		strings.Contains(output, "database is closed") {
		t.Errorf("unexpected storage diagnostic: %s", output)
	}

	logs.Reset()
	logQuotaError(context.Background(), s.logger, errors.New("private-storage-marker"), "reserve", "a", "2026-12")
	if output := logs.String(); !strings.Contains(output, "operation=reserve") || strings.Contains(output, "private-storage-marker") {
		t.Errorf("unexpected reservation diagnostic: %s", output)
	}
}
