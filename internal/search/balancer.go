// Package search coordinates provider selection and search execution.
package search

import (
	"fmt"
	"math"
	"math/bits"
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
	case "priority", "round-robin", "smooth-weighted-round-robin", "quota-proportional":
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

// selectProvider chooses one provider from the globally available usage
// snapshot, excluding instances that cannot be tried for this request.
// The presence of an entry in available indicates available quota and health.
// A retry must not advance the global SWRR sequence. No I/O is performed.
func (b *balancer) selectProvider(available map[string]int64, excluded map[string]bool, firstAttempt bool) (providerEntry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	switch b.strategy {
	case "priority":
		for _, entry := range b.entries {
			if _, ok := available[entry.name]; ok && !excluded[entry.name] {
				return entry, true
			}
		}
	case "round-robin":
		for offset := 0; offset < len(b.entries); offset++ {
			index := (b.next + offset) % len(b.entries)
			entry := b.entries[index]
			if _, ok := available[entry.name]; ok && !excluded[entry.name] {
				b.next = (index + 1) % len(b.entries)
				return entry, true
			}
		}
	case "smooth-weighted-round-robin":
		return b.selectWeighted(available, excluded, firstAttempt)
	case "quota-proportional":
		return b.selectProportional(available, excluded)
	}
	return providerEntry{}, false
}

// selectWeighted is called with the selection mutex held.
func (b *balancer) selectWeighted(available map[string]int64, excluded map[string]bool, firstAttempt bool) (providerEntry, bool) {
	// Reset scores only for genuine changes in global availability.
	// Request-specific exclusions must not be mistaken for cooldown or
	// quota exhaustion.
	changed := false
	for i, entry := range b.entries {
		_, globallyAvailable := available[entry.name]
		if b.lastEligible[i] != globallyAvailable {
			changed = true
			b.lastEligible[i] = globallyAvailable
		}
	}
	if changed {
		clear(b.current)
	}

	best := -1
	var bestScore, total int64
	for i, entry := range b.entries {
		if _, ok := available[entry.name]; !ok || excluded[entry.name] {
			continue
		}
		score := b.current[i] + entry.weight
		total += entry.weight
		// Strict comparison preserves configured order on equal scores.
		if best < 0 || score > bestScore {
			best = i
			bestScore = score
		}
		if firstAttempt {
			b.current[i] = score
		}
	}
	if best < 0 {
		return providerEntry{}, false
	}
	// Failover selects the best remaining candidate without advancing the
	// primary sequence. Incompatible providers retain their existing scores.
	if firstAttempt {
		b.current[best] -= total
	}
	return b.entries[best], true
}

// selectProportional chooses the least-consumed share of its monthly quota.
// The caller supplies recorded usage including previously reserved attempts.
func (b *balancer) selectProportional(available map[string]int64, excluded map[string]bool) (providerEntry, bool) {
	best := -1
	for i, entry := range b.entries {
		used, ok := available[entry.name]
		if !ok || excluded[entry.name] {
			continue
		}
		if best < 0 || lessConsumed(used, entry.monthlyLimit, available[b.entries[best].name], b.entries[best].monthlyLimit) {
			best = i
		}
	}
	if best < 0 {
		return providerEntry{}, false
	}
	return b.entries[best], true
}

// Compare nonnegative fractions exactly using full-width cross products.
// Quotas are int64, so ordinary multiplication could overflow and converting
// to float64 could lose the distinction between nearly equal fractions.
func lessConsumed(used, limit, otherUsed, otherLimit int64) bool {
	leftHi, leftLo := bits.Mul64(uint64(used), uint64(otherLimit))
	rightHi, rightLo := bits.Mul64(uint64(otherUsed), uint64(limit))
	return leftHi < rightHi || (leftHi == rightHi && leftLo < rightLo)
}
