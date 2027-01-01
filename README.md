# Open Search Bridge

Lightweight, self-hosted web search API aggregator with configurable load balancing, quota management and automatic failover across search providers.

Open Search Bridge is designed to work with Open WebUI and other HTTP clients without requiring changes to the client. It delegates web searches to existing search APIs; it is not a search engine, a scraper, or a web content loader.

**Status:** Initial development. The Go module, shared provider contract, configuration loader, SQLite quota storage, provider selection strategies, search coordination with failover, the Tavily and Firecrawl adapters, and focused tests are in place. The application can be built and started as a standalone HTTP service. Native installation instructions and an example systemd unit are available; live deployment validation is pending.

## Features

- Independent provider adapters, initially Tavily and Firecrawl, with multiple separately configured instances of each adapter.
- Configurable provider activation, ordering, weights and monthly request limits.
- Local, persistent quota accounting and automatic monthly quota renewal.
- Sequential failover and configurable temporary blocking after consecutive failures.
- A common search result format, file-based configuration and diagnostic logging.
- Native deployment as a lightweight Go executable managed by systemd on Linux, including Debian 13.

## Build and run

From a clean checkout of the intended version, with the supported Go toolchain installed. The build embeds the tracked `config.default.toml`, so do not edit it before compiling:

~~~sh
mkdir -p bin
CGO_ENABLED=0 go build -o bin/open-search-bridge ./cmd/open-search-bridge
test -e secrets.toml || cp secrets.example.toml secrets.toml
chmod 600 secrets.toml
~~~

Set a bridge API key and enable the desired providers using `config.toml` and `secrets.toml` as described below. Keep the shipped default configuration unchanged. Then start the executable:

~~~sh
./bin/open-search-bridge --config-dir .
~~~

`--config-dir` selects the directory containing the three TOML files and defaults to the current working directory. Relative database paths resolve against that directory. The process validates configuration and enabled adapters and initializes SQLite before accepting requests. If no providers are enabled, it starts with a warning and searches return HTTP 503. Check the command's options using `--help`.

Logs use structured text on standard error, suitable for the systemd journal. See [diagnostic logging](#diagnostic-logging) for levels and recorded fields. The service listens on `127.0.0.1:8080` by default, using HTTP. Bind to a wider network only where needed; use a trusted network or TLS termination to protect the Bearer token in transit. SIGINT and SIGTERM initiate graceful shutdown, with up to 30 seconds for active requests to finish.

## Native installation

For a persistent Linux installation, including Debian 13 and an LXC environment with systemd, follow the [native installation guide](docs/installation.md). It covers the service account, the self-contained `/opt/open-search-bridge` installation layout with separate configuration and state subdirectories, installation of the [example systemd unit](deploy/systemd/open-search-bridge.service), no-credit smoke checks, Open WebUI integration and safe upgrades.

## HTTP API

The search contract has been checked against the [external search implementation](https://github.com/open-webui/open-webui/blob/v0.14.3/backend/open_webui/retrieval/web/external.py) and [result model](https://github.com/open-webui/open-webui/blob/v0.14.3/backend/open_webui/retrieval/web/main.py) in Open WebUI v0.14.3. Clients send an HTTP POST request to `/search`.

```http
POST /search
Content-Type: application/json
Authorization: Bearer <bridge-api-key>
```

```json
{
  "query": "Go SQLite concurrent transactions",
  "count": 5
}
```

The response is a JSON array with no enclosing object:

```json
[
  {
    "link": "https://example.com/article",
    "title": "SQLite transactions",
    "snippet": "An introduction to concurrent transactions."
  }
]
```

A successful search with no results returns an empty array (`[]`), not `null`. The bridge API key is separate from the provider API keys. The request must contain a nonblank string `query` and a positive integer `count`. Requests must use JSON and contain exactly one JSON object with the documented fields; the body is limited to 64 KiB. Individual providers may return fewer than the requested number of results.

Errors return an HTTP status and a small JSON object with an application-owned error code (for example, `{"error":"no-provider-available"}`).

| HTTP status | Error code | Meaning |
| --- | --- | --- |
| 400 | `invalid-request` | Invalid JSON or search parameters, or no enabled instance supports the request. |
| 401 | `unauthorized` | Missing or invalid bridge Bearer token. |
| 404 | `not-found` | Unknown path. |
| 405 | `method-not-allowed` | Search requires POST. |
| 413 | `request-too-large` | Request exceeds the body limit. |
| 415 | `unsupported-media-type` | Content type is not JSON. |
| 502 | `search-failed` | All attempted providers failed. |
| 503 | `no-provider-available` | No eligible provider remains before any attempt. |
| 504 | `request-timeout` | Incoming search deadline expired. |
| 500 | `internal-error` | Unexpected bridge failure, such as a quota store error. |

Open WebUI v0.14.3 treats non-success HTTP responses as empty search results in its external search integration; the error code remains available to other HTTP clients and in bridge logs. The endpoint does not expose upstream credentials or error bodies. URL content retrieval and RAG are outside the scope of the bridge.

## Search behavior

The bridge selects one eligible provider instance per search. An instance must be enabled, within its quota, not temporarily blocked and able to handle the request according to its adapter's local validation. Unsupported requests do not reserve quota or count as failures for that instance. If enabled instances exist but none supports the request, the bridge returns HTTP 400. If compatible instances are blocked or exhausted, HTTP 503 applies before any attempt. On failure, it tries another eligible instance; each instance can be attempted at most once for the same search, even if several instances use the same adapter. A successful response with no results is not a failure. No periodic provider probes or concurrent fan-out are planned.

### Distribution strategies

| Strategy | Behavior |
| --- | --- |
| `priority` | Select the first eligible provider in the configured order. |
| `round-robin` | Cycle through eligible providers in the configured order (default). |
| `smooth-weighted-round-robin` | Distribute primary selections smoothly according to configured weights. |
| `quota-proportional` | Select the eligible instance with the smallest fraction of its monthly quota already consumed. |

Ordering is explicit, and weights are independent of monthly limits. The default weight is 1. The balancer retains selection state across requests and resolves ties in configured order. Smooth weighted scores restart only when global availability changes (quota or cooldown), not for request-specific exclusions. Failover selects the best remaining candidate without advancing the primary SWRR sequence. For a primary selection, incompatible instances retain their scores without gaining selection credit.

The quota-proportional strategy ignores configured weights and uses the exact fraction `recorded usage / monthly_limit` for each eligible instance's current quota period. It therefore includes previously reserved attempts, including failed attempts, and continues proportionally after a restart. For monthly limits of 250, 500 and 1000, the resulting allocation is 1:2:4 while all three are available, compatible and start at zero. Independently reset periods or previously uneven usage change the selection to favor the least-consumed share. Selection and quota reservation are serialized within the service process, but provider network requests can proceed concurrently.

The SQLite storage records usage per provider and period across restarts. Each new period starts with zero recorded usage without a scheduled reset job; previous periods remain available for diagnostics. The storage supports atomic quota reservations that cannot exceed the configured limit under concurrent requests. Each admitted provider instance attempt reserves one local request after local request validation and before invoking the adapter, including failed attempts, timeouts and cancellations after reservation. These are local request counts, not a conversion to provider credits. Each instance has a configurable monthly reset day (1–31, default 1) at midnight UTC; shorter months use their last day. Provider errors trigger failover and count toward temporary blocking. A successful response resets the failure streak. Client cancellation stops failover without penalizing the provider. The existing failure policy is shared by adapters; their API-specific error details are handled individually.

### Tavily

The adapter uses the [Tavily Search API](https://docs.tavily.com/documentation/api-reference/endpoint/search) with `search_depth = basic`, which costs one API credit per search. Automatic parameter selection, generated answers, raw content and images are disabled. The API supports at most 20 results per call; larger requested counts are capped without issuing extra requests. Set the local monthly request limit according to the credits available for this deployment. Other use of the same Tavily account is not tracked by the bridge.

The adapter maps URLs, titles and content snippets to the common result format. It preserves relevance order, skips unusable URLs and treats a nonempty response with no usable URLs as an error. Empty result arrays are successful. HTTP errors, malformed responses and transport failures trigger the existing failover policy. Upstream HTTP status codes are logged without raw response bodies or credentials. Tavily-specific search options beyond basic search are not currently exposed.

### Firecrawl

The adapter uses the [Firecrawl v2 Search API](https://docs.firecrawl.dev/api-reference/endpoint/search) in the Instant lane, requesting web results only. The bridge caps each search at 10 results to stay in the standard two-credit band. Firecrawl supports up to 100 results, but larger requests would increase the credit cost. Page scraping, domain tools and generated highlights are not requested; plain descriptions are used for snippets. Additional result groups are ignored. Queries over the documented 500-character limit are rejected rather than truncated. Such queries exclude Firecrawl instances for that request before reserving quota or updating failure state.

Supply a Firecrawl API key to use your account, or explicitly leave `api_key = ""` in the Firecrawl credential table for the documented keyless mode. Keyless limits are shared by public IP and enforced daily by Firecrawl; the bridge's monthly request limit does not replace those limits. No automatic change from authenticated to keyless mode occurs on failure.

The adapter applies the same normalization, empty-result, bounded-response and sequential failover policies as Tavily. Firecrawl's HTTP status codes (including 402 for insufficient credits and 429 for rate limits) are recorded safely. No external credit or quota API is queried.

## Configuration

Configuration is loaded from the following files:

| File | Version controlled | Purpose |
| --- | --- | --- |
| `config.default.toml` | Yes | Shipped defaults. |
| `config.toml` | No | Administrator overrides of individual settings. |
| `secrets.example.toml` | Yes | Placeholder credential example. |
| `secrets.toml` | No | Bridge and provider credentials. |

At startup, the installed `config.default.toml` must be a readable regular file whose bytes exactly match the defaults embedded in the executable at build time. A missing, modified or non-regular file (including a symbolic link) prevents startup before overrides, credentials or SQLite are loaded. Even whitespace or comment changes are rejected. Move local changes to `config.toml` and restore the matching shipped file; the service never restores or overwrites it automatically. Git is not needed at runtime. Builds must use unmodified defaults from the intended source version.

The loader combines defaults and optional overrides by individual key. Nested tables merge recursively; arrays (including the explicit provider order) and scalar values replace their defaults. The separate secrets file is required. Unknown common settings, invalid values and missing credential tables are rejected during configuration loading. Enabled adapters validate their specific credential requirements during startup. Changes require a restart.

The shipped configuration contains two disabled instances, `tavily` and `firecrawl`, with explicit `adapter` values, a weight of 1 and no positive monthly limit assigned. Enable a provider by supplying a positive limit in `config.toml` and a credential table in `secrets.toml`. The adapter determines whether a nonempty key is required. A zero limit is permitted only while a provider is disabled. The enabled instance names must occur exactly once in the configured order. Disabled instances may be omitted from that order.

For example, to enable Tavily and listen on an explicit network address:

```toml
[server]
host = "0.0.0.0"

[providers.tavily]
enabled = true
monthly_limit = 1000
```

### Multiple instances of the same adapter

The instance name (the key under `providers`) identifies its configuration, credentials, quota, health state and position in the balancer order. The `adapter` setting selects the compiled implementation. The shipped instance names remain unchanged; their settings can be overridden individually. For a new instance, explicitly supply its adapter, activation, weight, monthly limit and reset day. For example, an administrator could add two Firecrawl instances in `config.toml`:

```toml
[balancer]
order = ["firecrawl-keyless", "firecrawl-account"]

[providers.firecrawl-keyless]
adapter = "firecrawl"
enabled = true
monthly_limit = 250
monthly_reset_day = 1
weight = 1

[providers.firecrawl-account]
adapter = "firecrawl"
enabled = true
monthly_limit = 1000
monthly_reset_day = 1
weight = 4
```

Add credential tables with the same instance names to `secrets.toml`, retaining the bridge key in `[server]`:

```toml
[providers.firecrawl-keyless]
api_key = ""

[providers.firecrawl-account]
api_key = "YOUR_API_KEY"
```

These monthly limits are illustrative local request budgets, not provider plan limits. The instance name is the persistent quota identity: renaming it creates a separate local counter. Distinct instances may still share an upstream account or IP-based limit; configure their combined local budgets accordingly because the bridge does not detect or consolidate shared upstream quotas. Authentication and the adapter's own supported request restrictions apply independently to each configured instance.

Copy `secrets.example.toml` to `secrets.toml`, set the bridge API key and the credentials for each enabled provider (Tavily requires a nonempty key; Firecrawl also accepts an empty key for keyless mode), and restrict file access to the service account (for example, mode `0600` on Linux). Real credentials must never be committed or logged. The default failure threshold is three consecutive failures, with a 60-second cooldown and a 30-second timeout per provider attempt; the default bind address is `127.0.0.1:8080`. These settings are configurable. The database path is a persistent filesystem path; relative paths resolve against the directory containing `config.default.toml`. SQLite creates new database files with owner-only permissions and rejects existing database directories writable by group or others.

## Diagnostic logging

Set `logging.level` in `config.toml` to control the minimum severity (default `INFO`):

| Level | Diagnostic information |
| --- | --- |
| `DEBUG` | Search start and end, request compatibility, cooldown and quota exclusions, quota reservations, provider attempts and cancellations. |
| `INFO` | Successful searches with attempt number, result count and elapsed milliseconds; reaching a monthly request limit; expiration of a cooldown. |
| `WARN` | Failed provider attempts with a safe error category and upstream HTTP status when available; temporary blocking after consecutive failures. |
| `ERROR` | Internal failures, including failed quota storage operations (operation, instance, period and numeric SQLite result code when available), and unsuccessful HTTP responses with a server-error status. |

A process-local `search_id` correlates the coordinator's diagnostic records for concurrent searches and their sequential attempts. IDs restart when the service restarts. Cooldown expiry is logged when first observed during a search. It means an instance is eligible for another attempt, not that an upstream health probe succeeded. Exhausted quotas and excluded providers are reported at DEBUG on subsequent requests; reaching the limit during reservation is reported at INFO.

Adapter error categories distinguish request construction, transport, timeout, HTTP status, response reads, response size, malformed responses and unusable results. Unknown errors are recorded as `unknown`, never as raw exception text. The bridge does not log query strings, result content, authentication headers, API keys, raw provider responses or raw quota storage error messages. HTTP error codes and provider selection behavior are unchanged.

## Architecture

The service uses Go, its standard HTTP library and SQLite. Provider adapters are compiled into the executable. See [docs/architecture.md](docs/architecture.md) for the approved package structure, dependency boundaries and implementation decisions.

## Development

Automated tests cover the HTTP contract, balancing, quotas, configuration and failover using simulated providers and local databases. API calls to real providers are reserved for deliberate integration tests.

Development and CI initially use Go 1.27.5. GitHub Actions runs tests, static analysis and compilation with CGO disabled on pull requests to `main`. These checks are informational and are not required status checks for merging. Changes must still go through a pull request.

See [AGENTS.md](AGENTS.md) for development conventions.

## License

MIT. See [LICENSE](LICENSE).
