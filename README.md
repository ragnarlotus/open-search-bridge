# Open Search Bridge

Lightweight, self-hosted web search API aggregator with configurable load balancing, quota management and automatic failover across search providers.

Open Search Bridge is designed to work with Open WebUI and other HTTP clients without requiring changes to the client. It delegates web searches to existing search APIs; it is not a search engine, a scraper, or a web content loader.

**Status:** Initial development. The interface and design described below are planned; no executable or installation instructions are available yet.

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

## Architecture

The service uses Go (initial toolchain: 1.27.5), the standard HTTP library, SQLite through `database/sql` and `modernc.org/sqlite`, and TOML via `github.com/pelletier/go-toml/v2`. No web framework, ORM, dynamic plugins, external database service, or Docker installation is required.

Provider adapters implement a common Go interface and are registered at application startup. Their responsibilities are provider-specific authentication, requests, response and error interpretation, and result normalization. Adding a provider requires a new adapter, registration and recompilation, not changes to the balancing or quota logic.

The core selects one eligible provider per search. A provider must be enabled, within its quota and not temporarily blocked. On failure, it tries another eligible provider; each provider can be attempted at most once for the same search. A successful response with no results is not a failure. No periodic provider probes or concurrent fan-out are planned.

### Distribution strategies

| Strategy | Behavior |
| --- | --- |
| `priority` | Select the first eligible provider in the configured order. |
| `round-robin` | Cycle through eligible providers in the configured order (default). |
| `smooth-weighted-round-robin` | Distribute requests smoothly according to configured weights. |

Ordering is explicit, and weights are independent of monthly limits. The default weight is 1.

Quota counters are stored per provider and monthly period. Each new period starts with zero recorded usage without a scheduled reset job; previous periods remain available for diagnostics. Quota checks and reservations must be safe under concurrent requests. Exact provider-specific accounting and error classification will be established during development against the relevant API documentation.

## Configuration

The following files will be used once configuration support is implemented:

| File | Version controlled | Purpose |
| --- | --- | --- |
| `config.default.toml` | Yes | Shipped defaults. |
| `config.toml` | No | Administrator overrides of individual settings. |
| `secrets.example.toml` | Yes | Placeholder credential example. |
| `secrets.toml` | No | Bridge and provider credentials. |

Configuration is read and validated at startup. Unknown or invalid settings must be rejected; changes are applied by restarting the service. Real credentials must never be committed or logged.

## Development

Automated tests will cover the HTTP contract, balancing, quotas, configuration and failover using simulated providers and local databases. API calls to real providers are reserved for deliberate integration tests.

See [AGENTS.md](AGENTS.md) for development conventions.

## License

MIT. See [LICENSE](LICENSE).
