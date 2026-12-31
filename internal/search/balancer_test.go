package search

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/ragnarlotus/open-search-bridge/internal/config"
	"github.com/ragnarlotus/open-search-bridge/providers"
)

type simulatedProvider struct {
	name string
}

func (simulatedProvider) ValidateSearch(_ string, _ int) error { return nil }

func (p simulatedProvider) Search(_ context.Context, _ string, _ int) ([]providers.Result, error) {
	return []providers.Result{{Link: "https://example.com/" + p.name}}, nil
}

func testBalancerConfig(strategy string) (config.Config, map[string]providers.Provider) {
	cfg := config.Config{
		Balancer: config.BalancerConfig{
			Strategy:               strategy,
			Order:                  []string{"a", "b", "c", "disabled"},
			FailureThreshold:       3,
			CooldownSeconds:        60,
			ProviderTimeoutSeconds: 30,
		},
		Providers: map[string]config.ProviderConfig{
			"a":        {Enabled: true, Weight: 3, MonthlyLimit: 100, MonthlyResetDay: 1},
			"b":        {Enabled: true, Weight: 2, MonthlyLimit: 100, MonthlyResetDay: 1},
			"c":        {Enabled: true, Weight: 1, MonthlyLimit: 100, MonthlyResetDay: 1},
			"disabled": {Enabled: false, Weight: 1, MonthlyResetDay: 1},
		},
	}
	registered := map[string]providers.Provider{
		"a": simulatedProvider{name: "a"},
		"b": simulatedProvider{name: "b"},
		"c": simulatedProvider{name: "c"},
	}
	return cfg, registered
}

func makeTestBalancer(t *testing.T, strategy string) *balancer {
	t.Helper()
	cfg, registered := testBalancerConfig(strategy)
	b, err := newBalancer(cfg, registered)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func expectSequence(t *testing.T, b *balancer, eligible map[string]int64, want ...string) {
	t.Helper()
	for i, name := range want {
		entry, ok := b.selectProvider(eligible, nil, true)
		if !ok || entry.name != name {
			t.Fatalf("selection %d: got (%q, %v); want %q", i+1, entry.name, ok, name)
		}
		// Verify the selected registration refers to the intended simulated
		// adapter and the configured quota is preserved with the selection.
		results, err := entry.adapter.Search(context.Background(), "test", 1)
		if err != nil || len(results) != 1 || results[0].Link != "https://example.com/"+name {
			t.Fatalf("selection %d: invalid adapter result: %v, %v", i+1, results, err)
		}
		if entry.monthlyLimit != 100 {
			t.Fatalf("selection %d: unexpected monthly limit %d", i+1, entry.monthlyLimit)
		}
	}
}

func TestDistributionStrategies(t *testing.T) {
	eligible := map[string]int64{"a": 0, "b": 0, "c": 0, "disabled": 0}
	tests := []struct {
		strategy string
		want     []string
	}{
		{"priority", []string{"a", "a", "a", "a", "a", "a"}},
		{"round-robin", []string{"a", "b", "c", "a", "b", "c"}},
		{"smooth-weighted-round-robin", []string{"a", "b", "a", "c", "b", "a"}},
	}
	for _, tt := range tests {
		t.Run(tt.strategy, func(t *testing.T) {
			b := makeTestBalancer(t, tt.strategy)
			expectSequence(t, b, eligible, tt.want...)
			expectSequence(t, b, eligible, tt.want...)
		})
	}
}

func TestPriorityUsesFirstAvailableAndReinstatesPreferredProvider(t *testing.T) {
	b := makeTestBalancer(t, "priority")
	expectSequence(t, b, map[string]int64{"b": 0, "c": 0}, "b", "b")
	expectSequence(t, b, map[string]int64{"c": 0}, "c")
	expectSequence(t, b, map[string]int64{"a": 0, "b": 0}, "a")
}

func TestRoundRobinSkipsUnavailableProvidersWithoutLosingPosition(t *testing.T) {
	b := makeTestBalancer(t, "round-robin")
	all := map[string]int64{"a": 0, "b": 0, "c": 0}
	expectSequence(t, b, all, "a")
	expectSequence(t, b, map[string]int64{"a": 0, "c": 0}, "c", "a")
	if _, ok := b.selectProvider(nil, nil, true); ok {
		t.Fatal("expected no provider when no candidates are eligible")
	}
	expectSequence(t, b, all, "b", "c")
}

func TestSmoothWeightedRoundRobinRecalculatesAfterAvailabilityChanges(t *testing.T) {
	b := makeTestBalancer(t, "smooth-weighted-round-robin")
	all := map[string]int64{"a": 0, "b": 0, "c": 0}
	expectSequence(t, b, all, "a")
	// The remaining 2:1 weights form a new balanced sequence.
	expectSequence(t, b, map[string]int64{"b": 0, "c": 0}, "b", "c", "b")
	// Returning to the original set starts fresh, without stale debt.
	expectSequence(t, b, all, "a", "b", "a", "c", "b", "a")
}

func TestNoAvailableOrEnabledProviders(t *testing.T) {
	for _, strategy := range []string{"priority", "round-robin", "smooth-weighted-round-robin", "quota-proportional"} {
		t.Run(strategy, func(t *testing.T) {
			b := makeTestBalancer(t, strategy)
			if _, ok := b.selectProvider(map[string]int64{"disabled": 0, "unknown": 0}, nil, true); ok {
				t.Fatal("disabled or unregistered provider was selected")
			}
			cfg, registered := testBalancerConfig(strategy)
			for name, settings := range cfg.Providers {
				settings.Enabled = false
				cfg.Providers[name] = settings
			}
			empty, err := newBalancer(cfg, registered)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := empty.selectProvider(map[string]int64{"a": 0}, nil, true); ok {
				t.Fatal("provider selected with none enabled")
			}
		})
	}
}

func TestConcurrentWeightedSelectionPreservesRatios(t *testing.T) {
	b := makeTestBalancer(t, "smooth-weighted-round-robin")
	eligible := map[string]int64{"a": 0, "b": 0, "c": 0}
	const workers = 12
	const perWorker = 10
	results := make(chan string, workers*perWorker)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		go func() {
			<-start
			for j := 0; j < perWorker; j++ {
				entry, _ := b.selectProvider(eligible, nil, true)
				results <- entry.name
			}
		}()
	}
	close(start)
	counts := make(map[string]int)
	for i := 0; i < workers*perWorker; i++ {
		counts[<-results]++
	}
	if counts["a"] != 60 || counts["b"] != 40 || counts["c"] != 20 {
		t.Fatalf("unexpected distribution: %v", counts)
	}
}

func TestBalancerRejectsMissingAdaptersAndExcessiveWeight(t *testing.T) {
	cfg, registered := testBalancerConfig("priority")
	delete(registered, "b")
	if _, err := newBalancer(cfg, registered); err == nil || !strings.Contains(err.Error(), "registered adapter") {
		t.Fatalf("expected missing adapter error; got %v", err)
	}

	cfg, registered = testBalancerConfig("smooth-weighted-round-robin")
	settings := cfg.Providers["a"]
	settings.Weight = math.MaxInt32
	cfg.Providers["a"] = settings
	if _, err := newBalancer(cfg, registered); err == nil || !strings.Contains(err.Error(), "weights exceed") {
		t.Fatalf("expected combined weight limit error; got %v", err)
	}
}

func TestWeightedFailoverDoesNotAdvanceOrResetPrimarySequence(t *testing.T) {
	b := makeTestBalancer(t, "smooth-weighted-round-robin")
	all := map[string]int64{"a": 0, "b": 0, "c": 0}
	expectSequence(t, b, all, "a")
	entry, ok := b.selectProvider(all, map[string]bool{"a": true}, false)
	if !ok || entry.name != "b" {
		t.Fatalf("expected fallback to b; got %q, %v", entry.name, ok)
	}
	expectSequence(t, b, all, "b", "a", "c", "b", "a")
}

func TestWeightedRequestExclusionPreservesExistingScores(t *testing.T) {
	cfg, registered := testBalancerConfig("smooth-weighted-round-robin")
	settings := cfg.Providers["b"]
	settings.Weight = 1
	cfg.Providers["b"] = settings
	settings = cfg.Providers["c"]
	settings.Enabled = false
	cfg.Providers["c"] = settings
	b, err := newBalancer(cfg, registered)
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]int64{"a": 0, "b": 0}
	expectSequence(t, b, all, "a")
	// Selecting the only compatible provider must not reset a's state.
	entry, ok := b.selectProvider(all, map[string]bool{"a": true}, true)
	if !ok || entry.name != "b" {
		t.Fatalf("expected compatible b; got %q, %v", entry.name, ok)
	}
	expectSequence(t, b, all, "a", "b", "a")
}

func TestQuotaProportionalDistributionAndExclusions(t *testing.T) {
	cfg, registered := testBalancerConfig("quota-proportional")
	for name, limit := range map[string]int64{"a": 250, "b": 500, "c": 1000} {
		settings := cfg.Providers[name]
		settings.MonthlyLimit = limit
		cfg.Providers[name] = settings
	}
	b, err := newBalancer(cfg, registered)
	if err != nil {
		t.Fatal(err)
	}
	// The intentionally different configured weights must be ignored.
	usage := map[string]int64{"a": 0, "b": 0, "c": 0}
	for i, want := range []string{"a", "b", "c", "c", "b", "c", "c", "a", "b", "c", "c", "b", "c", "c"} {
		entry, ok := b.selectProvider(usage, nil, true)
		if !ok || entry.name != want {
			t.Fatalf("selection %d: got %q, %v; want %q", i+1, entry.name, ok, want)
		}
		usage[entry.name]++
	}
	if usage["a"] != 2 || usage["b"] != 4 || usage["c"] != 8 {
		t.Fatalf("unexpected distribution: %v", usage)
	}
	entry, ok := b.selectProvider(map[string]int64{"a": 25, "b": 25, "c": 25}, map[string]bool{"c": true}, true)
	if !ok || entry.name != "b" {
		t.Fatalf("expected least-consumed compatible b; got %q, %v", entry.name, ok)
	}
	entry, ok = b.selectProvider(map[string]int64{"a": 25}, nil, true)
	if !ok || entry.name != "a" {
		t.Fatalf("expected only available a; got %q, %v", entry.name, ok)
	}
}

func TestLessConsumedComparesFractionsExactly(t *testing.T) {
	tests := []struct {
		used, limit, otherUsed, otherLimit int64
		want                              bool
	}{
		{1, 3, 2, 6, false},
		{2, 6, 1, 3, false},
		{1, 3, 3, 8, true},
		{0, math.MaxInt64, 1, math.MaxInt64, true},
		{math.MaxInt64 - 2, math.MaxInt64 - 1, math.MaxInt64 - 1, math.MaxInt64, true},
		{math.MaxInt64 - 1, math.MaxInt64, math.MaxInt64 - 2, math.MaxInt64 - 1, false},
	}
	for _, tt := range tests {
		if got := lessConsumed(tt.used, tt.limit, tt.otherUsed, tt.otherLimit); got != tt.want {
			t.Errorf("lessConsumed(%d/%d, %d/%d) = %v; want %v", tt.used, tt.limit, tt.otherUsed, tt.otherLimit, got, tt.want)
		}
	}
}
