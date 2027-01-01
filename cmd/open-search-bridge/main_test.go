package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ragnarlotus/open-search-bridge/internal/config"
	"github.com/ragnarlotus/open-search-bridge/providers/firecrawl"
	"github.com/ragnarlotus/open-search-bridge/providers/tavily"
)

func TestRunHelpAndInvalidArguments(t *testing.T) {
	var output bytes.Buffer
	if err := run(context.Background(), []string{"--help"}, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "config-dir") {
		t.Fatalf("unexpected help: %s", output.String())
	}
	for _, args := range [][]string{{"--unknown"}, {"unexpected"}, {"--config-dir", ""}} {
		if err := run(context.Background(), args, io.Discard); err == nil {
			t.Errorf("expected argument error for %v", args)
		}
	}
}

func TestRunRejectsMissingConfiguration(t *testing.T) {
	err := run(context.Background(), []string{"--config-dir", t.TempDir()}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "load configuration") {
		t.Fatalf("expected configuration loading error; got %v", err)
	}
}

func TestRunRejectsModifiedDefaultsBeforeInitialization(t *testing.T) {
	dir := t.TempDir()
	defaults, err := os.ReadFile(filepath.Join("..", "..", "config.default.toml"))
	if err != nil {
		t.Fatal(err)
	}
	defaults = append(defaults, []byte("\n# local edit\n")...)
	if err := os.WriteFile(filepath.Join(dir, "config.default.toml"), defaults, 0600); err != nil {
		t.Fatal(err)
	}
	// The integrity error must take precedence even over missing credentials.
	err = run(context.Background(), []string{"--config-dir", dir}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "differs from the defaults embedded in this executable") {
		t.Fatalf("expected integrity error before initialization; got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "open-search-bridge.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("quota database should not have been created: %v", err)
	}
}

func TestRegisterEnabledAdaptersOnly(t *testing.T) {
	cfg := config.Config{
		Balancer: config.BalancerConfig{Order: []string{"tavily", "firecrawl-keyless", "firecrawl-account", "disabled"}},
		Providers: map[string]config.ProviderConfig{
			"tavily":            {Adapter: "tavily", Enabled: true},
			"firecrawl-keyless": {Adapter: "firecrawl", Enabled: true},
			"firecrawl-account": {Adapter: "firecrawl", Enabled: true},
			"disabled":          {Adapter: "unknown", Enabled: false},
		},
	}
	secrets := config.Secrets{Providers: map[string]config.Credential{
		"tavily":            {APIKey: "tvly-test-only"},
		"firecrawl-keyless": {APIKey: ""},
		"firecrawl-account": {APIKey: "fc-test-only"},
	}}
	registered, err := registerProviders(cfg, secrets)
	if err != nil {
		t.Fatal(err)
	}
	if len(registered) != 3 {
		t.Fatalf("expected three registered instances; got %d", len(registered))
	}
	if _, ok := registered["tavily"].(*tavily.Client); !ok {
		t.Error("Tavily adapter was not registered")
	}
	keyless, keylessOK := registered["firecrawl-keyless"].(*firecrawl.Client)
	account, accountOK := registered["firecrawl-account"].(*firecrawl.Client)
	if !keylessOK || !accountOK || keyless == account {
		t.Fatal("expected independent Firecrawl instances")
	}

	secrets.Providers["tavily"] = config.Credential{}
	if _, err := registerProviders(cfg, secrets); err == nil || !strings.Contains(err.Error(), "tavily") {
		t.Fatalf("expected missing Tavily credential error; got %v", err)
	}
	cfg.Providers["tavily"] = config.ProviderConfig{}
	cfg.Providers["disabled"] = config.ProviderConfig{Adapter: "unknown", Enabled: true}
	if _, err := registerProviders(cfg, secrets); err == nil || !strings.Contains(err.Error(), "no registered adapter") {
		t.Fatalf("expected unknown enabled provider error; got %v", err)
	}
}

func TestRunRejectsMissingTavilyKeyBeforeOpeningStorage(t *testing.T) {
	dir := t.TempDir()
	defaults, err := os.ReadFile(filepath.Join("..", "..", "config.default.toml"))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"config.default.toml": defaults,
		"config.toml":         []byte("[providers.tavily]\nenabled = true\nmonthly_limit = 10\n"),
		"secrets.toml":        []byte("[server]\napi_key = \"bridge-test-only\"\n[providers.tavily]\napi_key = \"\"\n"),
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	err = run(context.Background(), []string{"--config-dir", dir}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "initialize provider \"tavily\"") {
		t.Fatalf("expected Tavily validation error; got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "open-search-bridge.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("quota database should not have been created: %v", err)
	}
}

func startTestServer(t *testing.T, handler http.Handler, gracePeriod time.Duration) (string, context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	go func() {
		done <- serveHTTP(ctx, listener, handler, logger, gracePeriod)
	}()
	return "http://" + listener.Addr().String(), cancel, done
}

type responseOutcome struct {
	status int
	body   string
	err    error
}

func getAsync(url string) <-chan responseOutcome {
	outcomes := make(chan responseOutcome, 1)
	go func() {
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Get(url)
		if err != nil {
			outcomes <- responseOutcome{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		outcomes <- responseOutcome{status: resp.StatusCode, body: string(body), err: err}
	}()
	return outcomes
}

func TestGracefulShutdownCompletesActiveRequests(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
			if r.Context().Err() != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			io.WriteString(w, "completed")
		case <-r.Context().Done():
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	url, stop, done := startTestServer(t, handler, 2*time.Second)
	outcomes := getAsync(url)
	select {
	case <-started:
	case outcome := <-outcomes:
		t.Fatalf("request did not start: %+v", outcome)
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach server")
	}

	stop()
	close(release)
	select {
	case outcome := <-outcomes:
		if outcome.err != nil || outcome.status != http.StatusOK || outcome.body != "completed" {
			t.Fatalf("active request did not complete successfully: %+v", outcome)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("active request did not finish")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("graceful shutdown failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
}

func TestForcedShutdownCancelsActiveRequests(t *testing.T) {
	started := make(chan struct{})
	cancelled := make(chan struct{})
	handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(cancelled)
	})
	url, stop, done := startTestServer(t, handler, 40*time.Millisecond)
	outcomes := getAsync(url)
	select {
	case <-started:
	case outcome := <-outcomes:
		t.Fatalf("request did not start: %+v", outcome)
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach server")
	}

	stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected shutdown deadline error; got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop after shutdown deadline")
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("active request context was not cancelled")
	}
	select {
	case <-outcomes:
	case <-time.After(5 * time.Second):
		t.Fatal("client request did not finish")
	}
}
