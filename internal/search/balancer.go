// Package search coordinates provider selection and search execution.
package search

import (
	"fmt"
	"math"
	"sync"

	"github.com/ragnarlotus/open-search-bridge/internal/config"
	"github.com/ragnarlotus/open-search-bridge/providers"
)

type providerEntry struct {
	name            string
	adapter         providers.Provider
	weight          int64
	monthlyLimit    int64
	monthlyResetDay int
}

// balancer owns selection state for the immutable, ordered set of enabled
// providers. The search coordinator supplies current eligibility; selection
// never performs database or network I/O.
type balancer struct {
	mu           sync.Mutex
	strategy     string
	entries      []providerEntry
	next         int
	current      []int64
	lastEligible []bool
}

// The sum bound leaves headroom for signed smooth weighted scores even
// with many participating providers. It does not constrain monthly quotas.
const maxTotalWeight = int64(math.MaxInt32)

// newBalancer receives validated configuration and explicitly registered
// adapters. Every enabled provider must have a concrete implementation.
func newBalancer(cfg config.Config, registered map[string]providers.Provider) (*balancer, error) {
	switch cfg.Balancer.Strategy {
	case "priority", "round-robin", "smooth-weighted-round-robin":
	default:
		return nil, fmt.Errorf("unsupported balancing strategy")
	}

	b := &balancer{strategy: cfg.Balancer.Strategy}
	var totalWeight int64
	for _, name := range cfg.Balancer.Order {
		settings := cfg.Providers[name]
		if !settings.Enabled {
			continue
		}
		adapter := registered[name]
		if adapter == nil {
			return nil, fmt.Errorf("enabled provider %q has no registered adapter", name)
		}
		if settings.Weight <= 0 {
			return nil, fmt.Errorf("provider %q has an invalid weight", name)
		}
		if b.strategy == "smooth-weighted-round-robin" {
			if settings.Weight > maxTotalWeight-totalWeight {
				return nil, fmt.Errorf("combined enabled provider weights exceed %d", maxTotalWeight)
			}
			totalWeight += settings.Weight
		}
		b.entries = append(b.entries, providerEntry{
			name:            name,
			adapter:         adapter,
			weight:          settings.Weight,
			monthlyLimit:    settings.MonthlyLimit,
			monthlyResetDay: settings.MonthlyResetDay,
		})
	}
	if b.strategy == "smooth-weighted-round-robin" {
		b.current = make([]int64, len(b.entries))
		b.lastEligible = make([]bool, len(b.entries))
	}
	return b, nil
}

// selectProvider chooses exactly one enabled provider from the supplied
// eligibility snapshot. Missing entries are ineligible. The caller must not
// mutate the snapshot during selection. The returned entry is a copy;
// its adapter is invoked outside the lock by the search coordinator.
func (b *balancer) selectProvider(eligible map[string]bool) (providerEntry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	switch b.strategy {
	case "priority":
		for _, entry := range b.entries {
			if eligible[entry.name] {
				return entry, true
			}
		}
	case "round-robin":
		for offset := 0; offset < len(b.entries); offset++ {
			index := (b.next + offset) % len(b.entries)
			entry := b.entries[index]
			if eligible[entry.name] {
				b.next = (index + 1) % len(b.entries)
				return entry, true
			}
		}
	case "smooth-weighted-round-robin":
		return b.selectWeighted(eligible)
	}
	return providerEntry{}, false
}

// selectWeighted is called with the selection mutex held.
func (b *balancer) selectWeighted(eligible map[string]bool) (providerEntry, bool) {
	// Rebalance from fresh scores on changes in availability. Unavailable
	// providers build up no credit or debt while they are excluded.
	changed := false
	for i, entry := range b.entries {
		available := eligible[entry.name]
		if b.lastEligible[i] != available {
			changed = true
			b.lastEligible[i] = available
		}
	}
	if changed {
		clear(b.current)
	}

	best := -1
	var total int64
	for i, entry := range b.entries {
		if !eligible[entry.name] {
			continue
		}
		b.current[i] += entry.weight
		total += entry.weight
		// Strict comparison preserves configured order on equal scores.
		if best < 0 || b.current[i] > b.current[best] {
			best = i
		}
	}
	if best < 0 {
		return providerEntry{}, false
	}
	b.current[best] -= total
	return b.entries[best], true
}
