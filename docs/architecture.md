# Implementation architecture

This document records the approved package boundaries, dependency direction and implementation decisions. [README.md](../README.md) defines the project scope and observable search contract. The layout below is a target, not a claim that the packages are already implemented.

## Repository layout

```text
open-search-bridge/
├── .github/
│   └── workflows/
│       └── ci.yml
├── cmd/
│   └── open-search-bridge/
│       └── main.go
├── internal/
│   ├── config/
│   ├── logging/
│   ├── server/
│   ├── search/
│   └── storage/
├── providers/
│   ├── tavily/
│   └── firecrawl/
├── deploy/
│   └── systemd/
│       └── open-search-bridge.service
├── docs/
│   ├── architecture.md
│   └── installation.md
├── .gitignore
├── AGENTS.md
├── config.default.toml
├── defaults.go
├── secrets.example.toml
├── go.mod
├── go.sum
├── LICENSE
└── README.md
```

Use one Go module and one executable. Keep implementation details under `internal/`, except for the deliberately separate provider extension packages and the root-level default configuration embedding file. Go's embed directive can only reference files within its package directory or subdirectories, so `defaults.go` belongs next to the tracked `config.default.toml` rather than duplicating or moving the defaults. Create packages and files only as their responsibilities are implemented. The layout is not intended to impose a file per operation or a package per small responsibility.

## Responsibilities and dependencies

```text
                         HTTP clients
                              |
                              v
                           server
                              |
                              v
                           search
                         /        \
                        v          v
                    storage     providers
                        |      (common contract)
                        v
                      SQLite

          cmd/open-search-bridge assembles the service:
          config, logging, storage, search, server,
          and the concrete Tavily and Firecrawl adapters.
```

| Package | Responsibility |
| --- | --- |
| `cmd/open-search-bridge` | Load configuration, initialize logging and persistence, construct and register adapters, assemble dependencies and manage the service lifecycle. |
| Module root (`defaults.go`) | Embed the shipped default configuration and compare it byte for byte with the file supplied at startup. |
| `internal/config` | Verify, load, merge and validate TOML configuration and credentials. |
| `internal/logging` | Configure structured diagnostic logging. |
| `internal/server` | HTTP transport, bridge authentication, incoming request validation and JSON responses. |
| `internal/search` | Coordinate searches, selection strategies, quota policy, availability and sequential failover. |
| `internal/storage` | SQLite lifecycle, migrations, persistent quota counters and atomic quota operations. |
| `providers` | Shared provider interface and common provider request/result contracts. |
| `providers/tavily` | Tavily-specific API requests, credentials, responses and errors. |
| `providers/firecrawl` | Firecrawl-specific API requests, credentials, responses and errors. |

The server delegates searches to the search core. The core depends on the provider contract and the persistence operations it needs, not on concrete provider adapters. Concrete adapters implement the provider contract; they do not depend on the search core or storage. The executable is the composition point. Configuration and logging support the application without owning search behavior.

Keep balancer algorithms, quota eligibility and failover within the search package by default. Separate related files when useful, but do not add packages or interface layers solely for separation. Depend on packages directly when sufficient and introduce interfaces where they enable actual substitution or testing.

## Provider extension model

The top-level `providers/` directory is the extension boundary. The location makes these packages importable outside the module, unlike packages inside `internal/`; it does not imply a stable external Go library API.

All adapters are statically included in the executable through ordinary Go imports and explicit registration at startup. An instance is a named configuration entry with an explicit adapter type. The executable constructs a separate adapter object for each enabled instance, using its own credentials. Instance names are the keys for ordering, quota counters and health state; several instance names can select the same adapter implementation. There is no runtime plugin discovery, dynamic library loading, separate module per provider, or requirement to change the search core when introducing an adapter. Adding a provider consists of implementing its package, registering it at initialization and recompiling.

The common configuration loader owns common settings and merging. Each enabled instance must have its own credential table; the common loader checks credential syntax, while each adapter validates whether an empty key is permitted during startup. This supports authenticated and keyless APIs without adding provider-specific conditions to configuration or selection. Each adapter owns its provider-specific option validation, authentication, API request construction, error interpretation and normalization to the common result format. Adding provider-specific options must not require changes to the common selection algorithms.

## Technology decisions

- Go 1.27.5 is the initial development and CI toolchain. The module's minimum Go directive will be determined by the actual supported language and dependency requirements, separately from the CI toolchain version.
- Use the standard HTTP, JSON, logging and SQL packages. No external web framework or ORM is needed.
- Use `github.com/BurntSushi/toml`, consistent with Postela, for TOML decoding and unknown-key identification. The application owns per-setting overrides and validation of the merged configuration.
- Use SQLite through `database/sql` and `modernc.org/sqlite` v1.64.0 (the version used in Postela), without CGO. Keep persistence in one package with direct, parameterized SQL and no generic repository layer.
- Native Linux deployment under systemd is the target, including Debian 13. No Docker or external database services are required.

## Configuration and persistence

Load the tracked `config.default.toml`, override individual settings from untracked `config.toml`, and load credentials from untracked `secrets.toml`. Validate effective configuration before starting the service; configuration is applied on restart. The packaged defaults and the example secrets file must never contain real credentials. Compile the exact tracked defaults from a clean checkout using `go:embed`. At configuration loading, require the installed default file to be a readable regular file (not a symbolic link), compare its bytes against the embedded version, and decode only the verified bytes. A missing or mismatched file aborts startup before overrides, credentials or persistence are initialized. No Git checkout or separate hash file is required at runtime, and no files are restored automatically. The check protects against local edits and mismatched versions; it is not a signature check or a substitute for building from trusted, unmodified source.

Persist quota usage by provider instance name and monthly period in SQLite. The existing provider column stores that name, so distinct instances of the same adapter have independent counters without a schema change. An unseen period starts at zero; previous periods remain available for diagnostics. A selection must not exceed the configured limit when concurrent requests arrive. Check and reserve the available quota atomically using a conditional SQLite UPSERT: insert a new counter or increment the existing one only when below the configured limit. The store owns a connection pool initially limited to one connection, with WAL mode, foreign-key enforcement and a five-second busy timeout. Its constructor resolves relative database paths against the default configuration directory, initializes the database and migrates before returning an initialized store. No external provider call runs inside a database transaction. The coordinator serializes the availability/usage snapshot, selection and atomic reservation within one service process, using a consistent UTC quota-period timestamp for the snapshot and reservation. It releases that lock before calling provider APIs; the SQLite conditional UPSERT still prevents over-reservation across connections. The search core uses a per-provider monthly reset day (1–31, default 1) at midnight UTC. In shorter months the reset occurs on the last day. The period key is the UTC year and month in which the current quota cycle began. Each admitted attempt reserves one request after local request validation and before invoking the adapter; reservations are retained on errors, timeouts and cancellation after reservation. A database error stops the search rather than issuing an unaccounted external call.

Use `PRAGMA user_version` as the application schema version, with zero representing an uninitialized schema and consecutive positive versions representing applied migrations. Run pending migrations at startup before serving requests. Transactional schema changes and their version updates must succeed together. Refuse an unsupported newer schema; abort startup on a failed migration rather than serving with an inconsistent database.

## Search coordination

The search core uses the explicitly configured provider order and one of four strategies:

- `priority`: select the first eligible provider.
- `round-robin`: select eligible providers cyclically in the configured order (default).
- `smooth-weighted-round-robin`: distribute primary selections smoothly by configured weights.
- `quota-proportional`: select the eligible instance with the smallest fraction of its monthly quota consumed, independently of configured weights.

Weights default to 1 and are independent of monthly limits. The implemented balancer snapshots the ordered, enabled provider registrations and owns selection state behind a mutex. The search coordinator supplies an eligibility snapshot; the balancer performs no database or network I/O and returns a selected adapter and its configuration. Round robin preserves its cursor when providers are unavailable. Smooth weighted round robin resets its accumulated scores only when global availability changes and breaks equal-score ties in configured order. The coordinator supplies a global availability snapshot separately from request-specific exclusions. Local incompatibility freezes the excluded instances' scores, and failover chooses a remaining candidate without advancing the primary weighted sequence. Quota-proportional selection compares recorded usage divided by each instance's monthly limit using exact, overflow-safe integer cross products, resolving equal fractions in configured order. It reads the instance's current period usage, including failed attempts, and needs no additional persisted selection state. Combined enabled weights for the weighted strategy must not exceed 2,147,483,647 to keep arithmetic bounded. Before selection, the core asks each enabled instance to validate the search request using its adapter's side-effect-free, concurrency-safe validation method. Unsupported instances are excluded only for this request, without reserving quota or updating health. If enabled instances exist but none supports the request, return an invalid-search error; if compatible instances exist but none is available, return the existing no-provider-available error before any attempt. Selection also excludes disabled, quota-exhausted and temporarily blocked instances. The search core applies sequential failover, with at most one attempt per instance per incoming search. A successful empty result is a valid response and stops failover.

Temporary blocking uses configurable consecutive-failure thresholds and cooldowns. Providers become eligible again when the cooldown expires. Health state is in memory; successful attempts reset the consecutive-failure count. Calls admitted before a block may finish, but their outcomes cannot alter the new health generation. Client cancellation stops failover without penalizing provider health. Each call receives a configurable timeout (30 seconds by default) and must honor its request context. No periodic API probes or simultaneous fan-out are planned.

Provider errors trigger failover and count toward the consecutive-failure threshold unless the incoming request was cancelled. Adapters may return shared error identities and the shared HTTP status error, allowing the core to record only application-owned diagnostic categories and numeric status codes without exposing raw provider errors, response bodies or credentials. Provider-specific interpretation belongs in each adapter. Both initial adapters treat non-200 HTTP responses as failures, perform no redirects or retries, and use the caller's context for the deadline. Their response readers are limited to 4 MiB. Firecrawl also requires a successful response envelope and the web results array. It accepts a configured empty key for keyless mode, but does not fall back to keyless mode after an authenticated failure. The adapters request only search results and cap counts to avoid unnecessary credit expenditure (Tavily basic: 20; Firecrawl Instant: 10).

## HTTP transport

The HTTP handler implements only `POST /search`. The contract is verified against the external-search implementation and SearchResult model in Open WebUI v0.14.3. It accepts a Bearer token, a JSON object with a nonblank query and a positive integer count, and returns a bare JSON array of normalized search results. The handler rejects unknown JSON fields, additional JSON values and bodies above 64 KiB. The token comparison uses fixed-length SHA-256 digests and constant-time comparison. No credential, query, raw request body, search result content or upstream error body is included in diagnostic logs. The search coordinator assigns a process-local search ID and includes it in per-search diagnostic records. It logs safe exclusion reasons, quota reservations, provider attempt numbers and elapsed time, success counts and typed error categories. Global state transition messages report reaching a quota or cooldown expiry without implying a successful probe. Storage errors are logged at the coordination boundary with the operation, instance, period and numeric SQLite result code if available; raw SQL and driver error text are not logged.

The transport depends on the search operation through a small interface implemented by the search service, allowing HTTP contract tests with simulated responses. It passes the request context directly to search coordination and does not perform selection, quota accounting, retries or failover itself. Disconnected clients stop the search through cancellation. Errors are mapped to the statuses documented in README.md; internal details are not returned. Listening sockets, HTTP connection timeouts and graceful shutdown belong to the executable's lifecycle.

## Application lifecycle

The executable uses the standard flag package and accepts `--config-dir` (current directory by default). It loads the three TOML paths, initializes a structured text logger on standard error at the configured level, constructs only enabled registered adapters, opens and migrates SQLite, builds the coordinator and handler, and binds the configured TCP address. Invalid configuration, initialization or bind failures return a nonzero process exit status. No provider API requests are issued during initialization. A configuration with no enabled providers is allowed and logs a warning.

HTTP connection limits are a five-second header-read timeout, 15-second request-read timeout, 60-second idle timeout and a configured maximum header size of 32 KiB. Responses receive a ten-second write deadline when serialization is about to begin, rather than a fixed server write timeout that includes the entire sequential provider search. The configured per-provider deadlines remain authoritative during search execution.

SIGINT and SIGTERM stop accepting new requests, close idle connections and allow active requests to complete for up to 30 seconds. On expiry, the process cancels active request contexts and closes their connections. SQLite remains open throughout graceful shutdown and is closed after the HTTP server stops; a forced shutdown reports a nonzero exit status. The executable runs in the foreground and leaves service supervision and TLS termination to deployment infrastructure.

The [native installation guide](installation.md) and example systemd unit use a dedicated service identity and a self-contained installation under `/opt/open-search-bridge`, with a root-owned executable in `bin/`, root-owned configuration in `config/` and private persistent state in `data/`. A symbolic link in `/usr/local/bin` provides command-line access; the application-local unit in `deploy/systemd/` is copied into `/etc/systemd/system/`. The installed configuration overrides `database.path` with an absolute data-directory path. The default configuration remains unmodified and the service unit supervises the application without a PID file, external database or container runtime.
