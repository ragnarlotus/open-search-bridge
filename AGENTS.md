# Development instructions

## Scope and language

- Use English for source code, filenames, comments, documentation, commit messages and pull requests.
- Keep the service focused on bridging existing web search APIs. Do not add a frontend, account management, web scraping, URL fetching, RAG, or unrelated features.
- Follow the agreed design in README.md; do not silently change its public contract or behavior.
- Keep decisions proportionate to the project. Favor clear, cohesive code over unnecessary layers, files, abstractions, and dependencies.

## Implementation

- Use Go 1.27.5 initially. Prefer the standard library, especially `net/http`, `encoding/json`, `log/slog`, and `database/sql`.
- Use `modernc.org/sqlite` for SQLite without CGO and `github.com/pelletier/go-toml/v2` for TOML. Do not introduce a web framework or ORM.
- Keep the HTTP API, provider adapters, provider selection, configuration and persistence responsibilities clear. The core must not depend on specific provider implementations. Register adapters at the application's initialization point.
- Validate configuration and incoming requests. Use request contexts, bounded HTTP operations and safe concurrent quota accounting. Cancelled or failed calls must follow the agreed failover and accounting behavior.
- Verify provider API contracts, error semantics and costs against official documentation before implementing or changing an adapter. Do not guess missing behavior.
- Never commit actual credentials or local database files. Keep the shipped default configuration tracked, preserve administrator overrides and exclude real configuration and secrets from Git. Do not log API keys or authorization headers.
- Keep changes within their intended scope. Document externally visible changes in README.md or the relevant documentation.

## Tests and Git workflow

- Use Go's standard testing tools and simulated providers; automated tests must not spend real provider credits.
- Add focused tests for new behavior and regressions, including concurrency where relevant. Format Go files with `gofmt` and run `go test ./...` and `go vet ./...` when code exists.
- Do not claim tests were run if they were not. Record any environment limitations in the pull request.
- Make changes on a separate branch and submit a pull request to `main`. Do not push commits directly to `main`, bypass its protection, or merge failing checks.
- Keep commits descriptive and reviewable. Update applicable documentation with the code that changes its behavior.
