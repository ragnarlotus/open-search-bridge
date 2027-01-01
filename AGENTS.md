# Development instructions

## Scope and language

- Use English for source code, filenames, comments, documentation, commit messages and pull requests.
- Keep the service focused on bridging existing web search APIs. Do not add a frontend, account management, web scraping, URL fetching, RAG, or unrelated features.
- Follow the agreed behavior in README.md and the design in docs/architecture.md. Do not silently change approved contracts or architectural decisions.

## Design principles

- Apply SOLID, Clean Code, DRY, KISS and YAGNI pragmatically. Prefer clear, cohesive code and meaningful names over unnecessary abstractions, fragmentation or layers.
- Organize packages and files by significant functional responsibilities. Avoid generic directories such as `utils/`, `helpers/`, `models/`, `services/` and `interfaces/` unless a specific need justifies them.
- Use direct package dependencies when sufficient. Introduce interfaces only when they provide a concrete benefit; keep dependencies acyclic.
- The target repository layout is not a requirement to create empty packages or files. Create them as their responsibilities are implemented.
- Keep changes within their intended scope. Update relevant documentation when behavior or architecture changes; use Git and GitHub Actions for historical changes and validation records.

## Implementation

- Use Go 1.27.5 initially, updating to newer compatible stable releases as appropriate. Prefer the standard library, especially `net/http`, `encoding/json`, `log/slog`, and `database/sql`.
- Use `modernc.org/sqlite` for SQLite without CGO and `github.com/BurntSushi/toml` for TOML. Do not introduce a web framework or ORM.
- Keep the HTTP API, search coordination, configuration, persistence and provider adapters clearly separated. The core must not depend on specific provider implementations. Keep the provider contract and adapters in the top-level `providers/` directory and register the adapters explicitly in the executable's initialization point.
- Validate configuration and incoming requests. Use request contexts, bounded HTTP operations and safe concurrent quota accounting. Cancelled or failed calls must follow the agreed failover and accounting behavior.
- Verify provider API contracts, error semantics and costs against official documentation before implementing or changing an adapter. Do not guess missing behavior.
- Never commit actual credentials or local database files. Keep the shipped default configuration tracked, preserve administrator overrides and exclude real configuration and secrets from Git at any directory level. Build release executables from trusted, clean checkouts; `defaults.go` embeds the tracked default file and the configuration loader must reject changes to the installed default file before startup. Do not log API keys or authorization headers.

## Tests and Git workflow

- Use Go's standard testing tools and simulated providers; automated tests must not spend real provider credits.
- Add focused tests for new behavior and regressions, including concurrency where relevant. Format Go files with `gofmt`.
- Make changes on a separate branch and submit a pull request to `main`. Do not push commits directly to `main` or bypass its protection.
- Run GitHub Actions on pull requests to `main`, without redundant full suites on branch pushes or after merging. When Go code exists, validate it using `go test ./...`, `go vet ./...`, and compilation with `CGO_ENABLED=0`.
- Checks are informational, not required status checks. Report failures and their implications accurately; a failed check does not automatically prevent a merge. The maintainer decides whether a pull request is ready to merge.
- Do not claim tests were run if they were not. Record any environment limitations in the pull request.
- Keep commits descriptive and reviewable.
