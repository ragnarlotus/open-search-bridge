package storage

import (
	"context"
	"testing"
	"time"
)

func reserve(t *testing.T, store *Store, provider, period string, limit int64, want bool) {
	t.Helper()
	ok, err := store.TryReserve(context.Background(), provider, period, limit)
	if err != nil || ok != want {
		t.Fatalf("reserve %s/%s limit=%d: got (%v, %v); want (%v, nil)", provider, period, limit, ok, err, want)
	}
}

func checkUsage(t *testing.T, store *Store, provider, period string, want int64) {
	t.Helper()
	got, err := store.Usage(context.Background(), provider, period)
	if err != nil || got != want {
		t.Fatalf("usage %s/%s: got (%d, %v); want (%d, nil)", provider, period, got, err, want)
	}
}

func TestQuotasPersistAndRemainIndependentByProviderAndPeriod(t *testing.T) {
	dir := t.TempDir()
	store := openTestStore(t, dir, "quota.db")
	checkUsage(t, store, "tavily", "2026-12", 0)
	reserve(t, store, "tavily", "2026-12", 2, true)
	reserve(t, store, "tavily", "2026-12", 2, true)
	reserve(t, store, "tavily", "2026-12", 2, false)
	reserve(t, store, "tavily", "2026-12", 1, false)
	reserve(t, store, "firecrawl", "2026-12", 0, false)
	checkUsage(t, store, "firecrawl", "2026-12", 0)
	reserve(t, store, "firecrawl", "2026-12", 1, true)
	reserve(t, store, "tavily", "2027-01", 2, true)

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openTestStore(t, dir, "quota.db")
	checkUsage(t, reopened, "tavily", "2026-12", 2)
	checkUsage(t, reopened, "tavily", "2027-01", 1)
	checkUsage(t, reopened, "firecrawl", "2026-12", 1)
	reserve(t, reopened, "tavily", "2026-12", 3, true)
	checkUsage(t, reopened, "tavily", "2026-12", 3)
}

func TestConcurrentReservationsRespectQuotaAcrossConnections(t *testing.T) {
	dir := t.TempDir()
	first := openTestStore(t, dir, "quota.db")
	second := openTestStore(t, dir, "quota.db")
	stores := []*Store{first, second}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	const total = 64
	const limit = 7
	type outcome struct {
		reserved bool
		err      error
	}
	results := make(chan outcome, total)
	start := make(chan struct{})
	for i := 0; i < total; i++ {
		store := stores[i%len(stores)]
		go func() {
			<-start
			ok, err := store.TryReserve(ctx, "tavily", "2026-12", limit)
			results <- outcome{reserved: ok, err: err}
		}()
	}
	close(start)

	var reserved int
	for i := 0; i < total; i++ {
		result := <-results
		if result.err != nil {
			t.Errorf("concurrent quota reservation: %v", result.err)
		}
		if result.reserved {
			reserved++
		}
	}
	if reserved != limit {
		t.Errorf("reserved %d requests; want %d", reserved, limit)
	}
	checkUsage(t, first, "tavily", "2026-12", limit)
	checkUsage(t, second, "tavily", "2026-12", limit)
}

func TestQuotaRejectsInvalidInputs(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t, t.TempDir(), "quota.db")
	for _, key := range []struct{ provider, period string }{
		{"", "2026-12"},
		{"tavily", ""},
	} {
		if _, err := store.TryReserve(ctx, key.provider, key.period, 1); err == nil {
			t.Error("expected invalid quota key to fail")
		}
		if _, err := store.Usage(ctx, key.provider, key.period); err == nil {
			t.Error("expected invalid usage key to fail")
		}
	}
	if _, err := store.TryReserve(ctx, "tavily", "2026-12", -1); err == nil {
		t.Error("expected negative limit to fail")
	}
	checkUsage(t, store, "tavily", "2026-12", 0)
}
