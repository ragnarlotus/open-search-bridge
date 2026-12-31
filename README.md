# Open Search Bridge

Lightweight, self-hosted web search API aggregator with configurable load balancing, quota management and automatic failover across search providers.

Open Search Bridge is designed to work with Open WebUI and other HTTP clients without requiring changes to the client. It delegates web searches to existing search APIs; it is not a search engine, a scraper, or a web content loader.

**Status:** Initial development. The Go module, shared provider contract, configuration loader, SQLite quota storage, provider selection strategies, search coordination with failover, the Tavily adapter and focused tests are in place. The HTTP service, Firecrawl adapter and installation instructions are not available yet.

## Planned features

- Independent provider adapters, initially Tavily and Firecrawl.
- Configurable provider activation, ordering, weights and monthly request limits.
- Local, persistent quota accounting and automatic monthly quota renewal.
- Sequential failover and configurable temporary blocking after consecutive failures.
- A common search result format, file-based configuration and diagnostic logging.
- Native deployment as a lightweight Go executable managed by systemd on Linux, including Debian 13.

## HTTP API

The search contract has been checked against the source of Open WebUI v0.14.3. Clients send an HTTP POST request to `/search`.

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

A successful search with no results returns an empty array. The bridge API key is separate from the provider API keys. URL content retrieval and RAG are outside the scope of the bridge.

## Search behavior

The bridge selects one eligible provider per search. A provider must be enabled, within its quota and not temporarily blocked. On failure, it tries another eligible provider; each provider can be attempted at most once for the same search. A successful response with no results is not a failure. No periodic provider probes or concurrent fan-out are planned.

### Distribution strategies

| Strategy | Behavior |
| --- | --- |
| `priority` | Select the first eligible provider in the configured order. |
| `round-robin` | Cycle through eligible providers in the configured order (default). |
| `smooth-weighted-round-robin` | Distribute requests smoothly according to configured weights. |

Ordering is explicit, and weights are independent of monthly limits. The default weight is 1. The balancer retains selection state across requests, excludes unavailable providers and uses configured order to resolve weighted ties. Smooth weighted scores restart when the eligible set changes so unavailable providers do not accumulate selection credit.

The SQLite storage records usage per provider and period across restarts. Each new period starts with zero recorded usage without a scheduled reset job; previous periods remain available for diagnostics. The storage supports atomic quota reservations that cannot exceed the configured limit under concurrent requests. Each admitted provider attempt reserves one local request before invoking the adapter, including failed attempts, timeouts and cancellations after reservation. These are local request counts, not a conversion to provider credits. Each provider has a configurable monthly reset day (1–31, default 1) at midnight UTC; shorter months use their last day. Provider errors trigger failover and count toward temporary blocking. A successful response resets the failure streak. Client cancellation stops failover without penalizing the provider. The existing failure policy is shared by adapters; their API-specific error details are handled individually.

### Tavily

The adapter uses the [Tavily Search API](https://docs.tavily.com/documentation/api-reference/endpoint/search) with `search_depth = basic`, which costs one API credit per search. Automatic parameter selection, generated answers, raw content and images are disabled. The API supports at most 20 results per call; larger requested counts are capped without issuing extra requests. Set the local monthly request limit according to the credits available for this deployment. Other use of the same Tavily account is not tracked by the bridge.

The adapter maps URLs, titles and content snippets to the common result format. It preserves relevance order, skips unusable URLs and treats a nonempty response with no usable URLs as an error. Empty result arrays are successful. HTTP errors, malformed responses and transport failures trigger the existing failover policy. Upstream HTTP status codes are logged without raw response bodies or credentials. Tavily-specific search options beyond basic search are not currently exposed.

## Configuration

Configuration is loaded from the following files:

| File | Version controlled | Purpose |
| --- | --- | --- |
| `config.default.toml` | Yes | Shipped defaults. |
| `config.toml` | No | Administrator overrides of individual settings. |
| `secrets.example.toml` | Yes | Placeholder credential example. |
| `secrets.toml` | No | Bridge and provider credentials. |

The loader combines defaults and optional overrides by individual key. Nested tables merge recursively; arrays (including the explicit provider order) and scalar values replace their defaults. The separate secrets file is required. Unknown common settings, invalid values and missing required keys are rejected before the service starts. Changes require a restart.

Both initial providers are disabled by default, with a weight of 1 and no positive monthly limit assigned. Enable a provider by supplying a positive limit in `config.toml` and its API key in `secrets.toml`. A zero limit is permitted only while a provider is disabled. The enabled providers must occur exactly once in the configured order. Disabled providers may be omitted from that order.

For example, to enable Tavily and listen on an explicit network address:

```toml
[server]
host = "0.0.0.0"

[providers.tavily]
enabled = true
monthly_limit = 1000
```

Copy `secrets.example.toml` to `secrets.toml`, set the bridge API key and a key for each enabled provider, and restrict file access to the service account (for example, mode `0600` on Linux). Real credentials must never be committed or logged. The default failure threshold is three consecutive failures, with a 60-second cooldown and a 30-second timeout per provider attempt; the default bind address is `127.0.0.1:8080`. These settings are configurable. The database path is a persistent filesystem path; relative paths resolve against the directory containing `config.default.toml`. SQLite creates new database files with owner-only permissions and rejects existing database directories writable by group or others.

## Architecture

The service uses Go, its standard HTTP library and SQLite. Provider adapters are compiled into the executable. See [docs/architecture.md](docs/architecture.md) for the approved package structure, dependency boundaries and implementation decisions.

## Development

Automated tests will cover the HTTP contract, balancing, quotas, configuration and failover using simulated providers and local databases. API calls to real providers are reserved for deliberate integration tests.

Development and CI initially use Go 1.27.5. GitHub Actions runs tests, static analysis and compilation with CGO disabled on pull requests to `main`. These checks are informational and are not required status checks for merging. Changes must still go through a pull request.

See [AGENTS.md](AGENTS.md) for development conventions.

## License

MIT. See [LICENSE](LICENSE).
