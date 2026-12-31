package storage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openTestStore(t *testing.T, dir, path string) *Store {
	t.Helper()
	store, err := Open(context.Background(), dir, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close SQLite: %v", err)
		}
	})
	return store
}

func TestOpenInitializesPersistentDatabase(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join("state", "quota # ?.db")
	store := openTestStore(t, dir, path)

	info, err := os.Stat(filepath.Join(dir, path))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		t.Fatalf("database file mode = %v; want owner-only regular file", info.Mode())
	}
	var version, busyTimeout, foreignKeys int
	var journal string
	if err := store.db.QueryRowContext(ctx, "PRAGMA main.user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatal(err)
	}
	if version != 1 || journal != "wal" || busyTimeout != 5000 || foreignKeys != 1 {
		t.Fatalf("unexpected SQLite initialization: version=%d journal=%s busy_timeout=%d foreign_keys=%d", version, journal, busyTimeout, foreignKeys)
	}
}

func TestMigrationRollsBackEntirePendingBatch(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t, t.TempDir(), "quota.db")
	migrations := []string{
		initialSchema,
		"CREATE TABLE pending (id INTEGER PRIMARY KEY);",
		"CREATE TABLE pending (id INTEGER PRIMARY KEY);",
	}
	if err := migrate(ctx, store.db, migrations); err == nil {
		t.Fatal("expected second pending migration to fail")
	}
	var version, tables int
	if err := store.db.QueryRowContext(ctx, "PRAGMA main.user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name = 'pending'").Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if version != 1 || tables != 0 {
		t.Fatalf("failed migration did not roll back: version=%d pending tables=%d", version, tables)
	}
}

func TestOpenRejectsUnsupportedSchema(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := openTestStore(t, dir, "quota.db")
	if _, err := store.db.ExecContext(ctx, "PRAGMA main.user_version = 999"); err != nil {
		t.Fatal(err)
	}
	// Close the connection before opening the same persistent database again.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, dir, "quota.db")
	if reopened != nil {
		_ = reopened.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "unsupported database schema version") {
		t.Fatalf("expected unsupported schema error, got %v", err)
	}
}

func TestOpenRejectsInMemoryPath(t *testing.T) {
	if store, err := Open(context.Background(), t.TempDir(), ":memory:"); err == nil {
		_ = store.Close()
		t.Fatal("expected an error for an in-memory database")
	}
}

func TestSQLiteErrorCode(t *testing.T) {
	store := openTestStore(t, t.TempDir(), "quota.db")
	_, err := store.db.ExecContext(context.Background(), "SELECT * FROM nonexistent_test_table")
	if err == nil {
		t.Fatal("expected SQLite error")
	}
	if code, ok := SQLiteErrorCode(fmt.Errorf("wrapped private detail: %w", err)); !ok || code != 1 {
		t.Fatalf("expected SQLITE_ERROR code 1; got %d, %v", code, ok)
	}
	if _, ok := SQLiteErrorCode(context.Canceled); ok {
		t.Fatal("a context error must not be reported as a SQLite result code")
	}
}
