package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Run trusted application-owned migrations during exclusive startup. Each
// migration's index plus one is its version. The pending batch and all version
// updates are committed or rolled back together.
func migrate(ctx context.Context, db *sql.DB, migrations []string) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin database migration: %w", err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, fmt.Errorf("rollback database migration: %w", rollbackErr))
		}
	}()

	var current int
	if err := tx.QueryRowContext(ctx, "PRAGMA main.user_version").Scan(&current); err != nil {
		return fmt.Errorf("read database schema version: %w", err)
	}
	target := len(migrations)
	if current < 0 || current > target {
		return fmt.Errorf("unsupported database schema version %d (supported: 0 through %d)", current, target)
	}
	for version := current + 1; version <= target; version++ {
		if _, err := tx.ExecContext(ctx, migrations[version-1]); err != nil {
			return fmt.Errorf("apply migration %d: %w", version, err)
		}
		// The version is an application-owned integer, never a user value.
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA main.user_version = %d", version)); err != nil {
			return fmt.Errorf("record migration %d: %w", version, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit database migrations: %w", err)
	}
	return nil
}

// Version 1: independent counters by provider and monthly period. Once
// released, retain this migration unchanged.
const initialSchema = `
CREATE TABLE provider_usage (
    provider TEXT NOT NULL CHECK (length(provider) > 0),
    period TEXT NOT NULL CHECK (length(period) > 0),
    requests INTEGER NOT NULL CHECK (requests >= 0),
    PRIMARY KEY (provider, period)
) WITHOUT ROWID;
`
