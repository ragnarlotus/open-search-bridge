// Package storage owns persistent SQLite state.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"modernc.org/sqlite"
)

// Store owns the initialized SQLite connection pool.
type Store struct {
	db *sql.DB
}

// Open resolves a database file relative to configDir (the directory of
// config.default.toml), opens SQLite and applies pending migrations. The
// caller owns the returned store and must close it on shutdown.
func Open(ctx context.Context, configDir, path string) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(path) == "" || path == ":memory:" || strings.HasPrefix(path, "file:") {
		return nil, fmt.Errorf("database.path: must be a persistent filesystem path")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(configDir, path)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	dir := filepath.Dir(absolute)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("inspect database directory: %w", err)
	}
	if info.Mode().Perm()&0022 != 0 {
		return nil, fmt.Errorf("database directory: must not be writable by group or others")
	}

	// Never truncate an existing database or silently change its permissions.
	// Reject symlinks and other nonregular database or sidecar files.
	for _, name := range []string{absolute, absolute + "-wal", absolute + "-shm", absolute + "-journal"} {
		info, err := os.Lstat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect database file: %w", err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return nil, fmt.Errorf("database file: must be a regular file with owner-only permissions")
		}
	}
	file, err := os.OpenFile(absolute, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("open database file: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("close database file: %w", err)
	}

	uriPath := filepath.ToSlash(absolute)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	u := url.URL{Scheme: "file", Path: uriPath}
	query := u.Query()
	// The driver applies these pragmas to each physical connection.
	query.Add("_pragma", "foreign_keys(1)")
	query.Add("_pragma", "busy_timeout(5000)")
	u.RawQuery = query.Encode()

	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("open SQLite: %w", err)
	}
	// Quota operations are short and write-heavy; one connection is
	// sufficient. No provider HTTP requests will run inside a transaction.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	var journal string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("enable SQLite WAL: %w", err)
	}
	if journal != "wal" {
		_ = db.Close()
		return nil, fmt.Errorf("SQLite did not enable WAL mode")
	}
	if err := migrate(ctx, db, []string{initialSchema}); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Close releases the store's database connections.
func (s *Store) Close() error {
	return s.db.Close()
}

// SQLiteErrorCode exposes the numeric driver result code for diagnostics
// without exposing the underlying error text or database contents.
func SQLiteErrorCode(err error) (int, bool) {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) && sqliteErr != nil {
		return sqliteErr.Code(), true
	}
	return 0, false
}
