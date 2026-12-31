package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/ragnarlotus/open-search-bridge/internal/config"
	"github.com/ragnarlotus/open-search-bridge/internal/logging"
	"github.com/ragnarlotus/open-search-bridge/internal/search"
	"github.com/ragnarlotus/open-search-bridge/internal/server"
	"github.com/ragnarlotus/open-search-bridge/internal/storage"
	"github.com/ragnarlotus/open-search-bridge/providers"
	"github.com/ragnarlotus/open-search-bridge/providers/firecrawl"
	"github.com/ragnarlotus/open-search-bridge/providers/tavily"
)

const shutdownTimeout = 30 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "open-search-bridge:", err)
		os.Exit(1)
	}
}

// run initializes all application dependencies before binding the listener.
// The caller owns the signal context.
func run(ctx context.Context, args []string, output io.Writer) (runErr error) {
	flags := flag.NewFlagSet("open-search-bridge", flag.ContinueOnError)
	flags.SetOutput(output)
	configDir := flags.String("config-dir", ".", "directory containing config.default.toml, config.toml and secrets.toml")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if *configDir == "" {
		return errors.New("config-dir must not be empty")
	}

	dir, err := filepath.Abs(*configDir)
	if err != nil {
		return fmt.Errorf("resolve configuration directory: %w", err)
	}
	cfg, secrets, err := config.Load(
		filepath.Join(dir, "config.default.toml"),
		filepath.Join(dir, "config.toml"),
		filepath.Join(dir, "secrets.toml"),
	)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	logger, err := logging.New(cfg.Logging.Level, output)
	if err != nil {
		return err
	}
	registered, err := registerProviders(cfg, secrets)
	if err != nil {
		return err
	}
	if len(registered) == 0 {
		logger.Warn("no providers are enabled")
	}

	store, err := storage.Open(ctx, dir, cfg.Database.Path)
	if err != nil {
		return fmt.Errorf("initialize quota storage: %w", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("close quota storage: %w", err))
		}
	}()

	coordinator, err := search.New(cfg, registered, store, logger)
	if err != nil {
		return fmt.Errorf("initialize search coordinator: %w", err)
	}
	handler, err := server.New(coordinator, secrets.Server.APIKey, logger)
	if err != nil {
		return fmt.Errorf("initialize HTTP handler: %w", err)
	}

	address := net.JoinHostPort(cfg.Server.Host, strconv.Itoa(cfg.Server.Port))
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, "tcp", address)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", address, err)
	}
	logger.Info("application initialized", "providers", len(registered), "strategy", cfg.Balancer.Strategy)
	return serveHTTP(ctx, listener, handler, logger, shutdownTimeout)
}

// registerProviders constructs an independent adapter for each enabled
// configured instance. Instance names own credentials, quotas and health;
// the adapter type selects the shared implementation.
func registerProviders(cfg config.Config, secrets config.Secrets) (map[string]providers.Provider, error) {
	registered := make(map[string]providers.Provider)
	for _, name := range cfg.Balancer.Order {
		settings := cfg.Providers[name]
		if !settings.Enabled {
			continue
		}
		var adapter providers.Provider
		var err error
		switch settings.Adapter {
		case "tavily":
			adapter, err = tavily.New(secrets.Providers[name].APIKey)
		case "firecrawl":
			adapter, err = firecrawl.New(secrets.Providers[name].APIKey)
		default:
			return nil, fmt.Errorf("enabled provider %q has no registered adapter %q", name, settings.Adapter)
		}
		if err != nil {
			return nil, fmt.Errorf("initialize provider %q: %w", name, err)
		}
		registered[name] = adapter
	}
	return registered, nil
}

// serveHTTP stops accepting new connections on cancellation and allows
// in-flight requests to finish before the shutdown deadline.
func serveHTTP(ctx context.Context, listener net.Listener, handler http.Handler, logger *slog.Logger, gracePeriod time.Duration) error {
	// Active requests must not be cancelled immediately by the signal.
	// Their independent base context is cancelled on forced shutdown.
	requestContext, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32 << 10,
		// The handler sets its write deadline when the response is ready.
		// A fixed server WriteTimeout would also include provider searches.
		BaseContext: func(_ net.Listener) context.Context {
			return requestContext
		},
		ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}

	served := make(chan error, 1)
	logger.Info("HTTP server listening", "address", listener.Addr().String())
	defer logger.Info("HTTP server stopped")
	go func() {
		served <- srv.Serve(listener)
	}()

	select {
	case err := <-served:
		cancelRequests()
		closeErr := srv.Close()
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		return errors.Join(err, closeErr)
	case <-ctx.Done():
		logger.Info("shutdown requested")
		shutdownContext, cancel := context.WithTimeout(context.Background(), gracePeriod)
		shutdownErr := srv.Shutdown(shutdownContext)
		cancel()

		var closeErr error
		if shutdownErr != nil {
			logger.Warn("graceful shutdown interrupted; closing active connections")
			cancelRequests()
			closeErr = srv.Close()
		}

		// Serve returns as soon as shutdown begins, but the store must
		// remain open until graceful shutdown has finished.
		serveErr := <-served
		if errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil
		}
		return errors.Join(shutdownErr, closeErr, serveErr)
	}
}
