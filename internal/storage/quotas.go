package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Usage returns the recorded request count for one provider and period.
// A period that has never been used has an implicit count of zero. The
// caller determines the applicable monthly period.
func (s *Store) Usage(ctx context.Context, provider, period string) (int64, error) {
	if err := validateQuotaKey(provider, period); err != nil {
		return 0, err
	}
	var requests int64
	err := s.db.QueryRowContext(ctx, `
SELECT requests FROM provider_usage WHERE provider = ? AND period = ?
`, provider, period).Scan(&requests)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read provider usage: %w", err)
	}
	return requests, nil
}

// TryReserve atomically reserves one request if the provider's recorded
// usage is below limit. False means that no quota remains. The reservation
// is persisted before returning true; no external request is made here.
func (s *Store) TryReserve(ctx context.Context, provider, period string, limit int64) (bool, error) {
	if err := validateQuotaKey(provider, period); err != nil {
		return false, err
	}
	if limit < 0 {
		return false, fmt.Errorf("monthly limit: must be nonnegative")
	}
	if limit == 0 {
		return false, nil
	}

	// SQLite serializes this single write. The conditional update is a
	// no-op when the counter is exhausted, even across connections.
	result, err := s.db.ExecContext(ctx, `
INSERT INTO provider_usage (provider, period, requests)
VALUES (?, ?, 1)
ON CONFLICT (provider, period) DO UPDATE SET requests = provider_usage.requests + 1
WHERE provider_usage.requests < ?
`, provider, period, limit)
	if err != nil {
		return false, fmt.Errorf("reserve provider quota: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read quota reservation outcome: %w", err)
	}
	return rows == 1, nil
}

func validateQuotaKey(provider, period string) error {
	if strings.TrimSpace(provider) == "" || strings.TrimSpace(period) == "" {
		return fmt.Errorf("quota reservation requires a provider and period")
	}
	return nil
}
