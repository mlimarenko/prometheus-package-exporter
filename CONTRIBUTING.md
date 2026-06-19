# Contributing

Contributions are welcome.

## Development Setup

```bash
go test ./...
go build -o prometheus-package-exporter .
```

Keep changes small and focused. Include tests for parser behavior, package-manager command handling, and metric semantics when applicable.

## Pull Requests

- Explain the behavior change and the package managers affected.
- Keep the default scrape path read-only unless a flag explicitly opts into mutations.
- Update `README.md` when adding flags, metrics, package-manager behavior, or release artifacts.
- Run `go test ./...` before opening a pull request.

## Package Manager Safety

The exporter must not refresh repository metadata by default. Any command that mutates package-manager state must be behind an explicit flag or interval.
