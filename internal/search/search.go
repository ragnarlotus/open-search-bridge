package search

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/ragnarlotus/open-search-bridge/internal/config"
	"github.com/ragnarlotus/open-search-bridge/internal/storage"
	"github.com/ragnarlotus/open-search-bridge/providers"
)

var (
	ErrInvalidSearch       = errors.New("invalid or unsupported search request")
	ErrNoProviderAvailable = errors.New("no search provider available")
	ErrSearchFailed        = errors.New("all attempted search providers failed")
)

type providerHealth struct {
	failures     int64
	blockedUntil time.Time
	generation   uint64
}

// Service coordinates provider searches, durable quota reservations and
// temporary blocking. It is safe for concurrent searches.
type Service struct {
	balancer  *balancer
	store     *storage.Store
	logger    *slog.Logger
	threshold int64
	cooldown  time.Duration
	timeout   time.Duration
	now       func() time.Time

	mu     sync.Mutex
	health map[string]providerHealth
}

// New assembles the search service from validated configuration and
// registered provider adapters.
func New(cfg config.Config, registered map[string]providers.Provider, store *storage.Store, logger *slog.Logger) (*Service, error) {
	if store == nil || logger == nil {
		return nil, errors.New("search requires a quota store and logger")
	}
	b, err := newBalancer(cfg, registered)
	if err != nil {
		return nil, err
	}
	return &Service{
		balancer:  b,
		store:     store,
		logger:    logger,
		threshold: cfg.Balancer.FailureThreshold,
		cooldown:  time.Duration(cfg.Balancer.CooldownSeconds) * time.Second,
		timeout:   time.Duration(cfg.Balancer.ProviderTimeoutSeconds) * time.Second,
		now:       time.Now,
		health:    make(map[string]providerHealth),
	}, nil
}

// Search invokes one provider at a time, never retrying the same provider
// for this request. A reservation is retained even if the attempt fails.
func (s *Service) Search(ctx context.Context, query string, count int) ([]providers.Result, error) {
	if strings.TrimSpace(query) == "" || count <= 0 {
		return nil, ErrInvalidSearch
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Check request-specific restrictions before selection or quota
	// reservation. A locally unsupported request is not a provider failure.
	excluded := make(map[string]bool, len(s.balancer.entries))
	for _, entry := range s.balancer.entries {
		if err := entry.adapter.ValidateSearch(query, count); err != nil {
			excluded[entry.name] = true
			s.logger.Debug("provider does not support search request", "provider", entry.name)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(s.balancer.entries) > 0 && len(excluded) == len(s.balancer.entries) {
		return nil, ErrInvalidSearch
	}

	attempts := 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		eligible, err := s.eligibleProviders(ctx, excluded)
		if err != nil {
			return nil, err
		}
		entry, ok := s.balancer.selectProvider(eligible)
		if !ok {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if attempts > 0 {
				return nil, fmt.Errorf("%w (%d attempts)", ErrSearchFailed, attempts)
			}
			return nil, ErrNoProviderAvailable
		}
		excluded[entry.name] = true

		// Recheck availability because another search may have blocked
		// this provider after the eligibility snapshot was taken.
		now := s.now()
		generation, available := s.admit(entry.name, now)
		if !available {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		reserved, err := s.store.TryReserve(ctx, entry.name, quotaPeriod(now, entry.monthlyResetDay), entry.monthlyLimit)
		if err != nil {
			return nil, err
		}
		if !reserved {
			// A concurrent request may have consumed the last slot.
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		attempts++
		attemptCtx, cancel := context.WithTimeout(ctx, s.timeout)
		results, err := entry.adapter.Search(attemptCtx, query, count)
		deadlineErr := attemptCtx.Err()
		cancel()
		if err := ctx.Err(); err != nil {
			s.logger.Debug("search cancelled", "provider", entry.name)
			return nil, err
		}
		if err == nil {
			err = deadlineErr
		}
		s.recordOutcome(entry.name, generation, err == nil)

		if err == nil {
			if len(results) > count {
				results = results[:count]
			}
			if results == nil {
				results = []providers.Result{}
			}
			s.logger.Info("provider search succeeded", "provider", entry.name, "results", len(results))
			return results, nil
		}

		// Provider errors may include credentials or response bodies.
		// Record only safe diagnostic fields at the coordination boundary.
		attributes := []any{"provider", entry.name, "timeout", errors.Is(err, context.DeadlineExceeded), "attempt", attempts}
		var statusErr *providers.HTTPStatusError
		if errors.As(err, &statusErr) && statusErr != nil {
			attributes = append(attributes, "http_status", statusErr.StatusCode)
		}
		s.logger.Warn("provider search failed", attributes...)
	}
}

func (s *Service) eligibleProviders(ctx context.Context, excluded map[string]bool) (map[string]bool, error) {
	eligible := make(map[string]bool, len(s.balancer.entries))
	now := s.now()
	for _, entry := range s.balancer.entries {
		if excluded[entry.name] {
			continue
		}
		if _, available := s.admit(entry.name, now); !available {
			continue
		}
		used, err := s.store.Usage(ctx, entry.name, quotaPeriod(now, entry.monthlyResetDay))
		if err != nil {
			return nil, err
		}
		eligible[entry.name] = used < entry.monthlyLimit
	}
	return eligible, nil
}

// Admit returns the current health generation and whether a provider is
// available. Already admitted searches may finish during a cooldown.
func (s *Service) admit(name string, now time.Time) (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	h := s.health[name]
	return h.generation, !now.Before(h.blockedUntil)
}

func (s *Service) recordOutcome(name string, generation uint64, success bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	h := s.health[name]
	if h.generation != generation {
		// Ignore results from calls admitted before the latest block.
		return
	}
	if success {
		h.failures = 0
	} else {
		h.failures++
		if h.failures >= s.threshold {
			h.failures = 0
			h.blockedUntil = s.now().Add(s.cooldown)
			h.generation++
			s.logger.Warn("provider temporarily blocked", "provider", name, "until", h.blockedUntil.UTC())
		}
	}
	s.health[name] = h
}

// quotaPeriod identifies the month in which the current quota cycle
// began, in UTC. A reset day beyond the month's length is clamped to
// its final day, including leap years.
func quotaPeriod(now time.Time, resetDay int) string {
	now = now.UTC()
	year, month, day := now.Date()
	lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if day < min(resetDay, lastDay) {
		now = time.Date(year, month-1, 1, 0, 0, 0, 0, time.UTC)
	}
	return now.Format("2006-01")
}
