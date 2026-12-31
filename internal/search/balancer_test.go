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

func expectSequence(t *testing.T, b *balancer, eligible map[string]bool, want ...string) {
	t.Helper()
	for i, name := range want {
		entry, ok := b.selectProvider(eligible)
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
	eligible := map[string]bool{"a": true, "b": true, "c": true, "disabled": true}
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
	expectSequence(t, b, map[string]bool{"b": true, "c": true}, "b", "b")
	expectSequence(t, b, map[string]bool{"c": true}, "c")
	expectSequence(t, b, map[string]bool{"a": true, "b": true}, "a")
}

func TestRoundRobinSkipsUnavailableProvidersWithoutLosingPosition(t *testing.T) {
	b := makeTestBalancer(t, "round-robin")
	all := map[string]bool{"a": true, "b": true, "c": true}
	expectSequence(t, b, all, "a")
	expectSequence(t, b, map[string]bool{"a": true, "c": true}, "c", "a")
	if _, ok := b.selectProvider(nil); ok {
		t.Fatal("expected no provider when no candidates are eligible")
	}
	expectSequence(t, b, all, "b", "c")
}

func TestSmoothWeightedRoundRobinRecalculatesAfterAvailabilityChanges(t *testing.T) {
	b := makeTestBalancer(t, "smooth-weighted-round-robin")
	all := map[string]bool{"a": true, "b": true, "c": true}
	expectSequence(t, b, all, "a")
	// The remaining 2:1 weights form a new balanced sequence.
	expectSequence(t, b, map[string]bool{"b": true, "c": true}, "b", "c", "b")
	// Returning to the original set starts fresh, without stale debt.
	expectSequence(t, b, all, "a", "b", "a", "c", "b", "a")
}

func TestNoAvailableOrEnabledProviders(t *testing.T) {
	for _, strategy := range []string{"priority", "round-robin", "smooth-weighted-round-robin"} {
		t.Run(strategy, func(t *testing.T) {
			b := makeTestBalancer(t, strategy)
			if _, ok := b.selectProvider(map[string]bool{"disabled": true, "unknown": true}); ok {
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
			if _, ok := empty.selectProvider(map[string]bool{"a": true}); ok {
				t.Fatal("provider selected with none enabled")
			}
		})
	}
}

func TestConcurrentWeightedSelectionPreservesRatios(t *testing.T) {
	b := makeTestBalancer(t, "smooth-weighted-round-robin")
	eligible := map[string]bool{"a": true, "b": true, "c": true}
	const workers = 12
	const perWorker = 10
	results := make(chan string, workers*perWorker)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		go func() {
			<-start
			for j := 0; j < perWorker; j++ {
				entry, _ := b.selectProvider(eligible)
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
