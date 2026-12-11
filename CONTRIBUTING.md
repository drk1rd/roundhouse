# Contributing

Thanks for your interest in Roundhouse. Bug reports, fixes and features are
welcome.

## Before you start

- For anything larger than a small fix, open an issue first so we can agree
  on the approach.
- Security problems go through private reporting, not issues. See
  [SECURITY.md](SECURITY.md).

## Development setup

Requirements: Go (the version in `go.mod`), Node.js 24, and Docker for the
database tests.

```bash
git clone https://github.com/drk1rd/roundhouse && cd roundhouse
(cd web && npm ci && npm run build)   # the console, embedded into the binary
go test -race ./...
```

Tests that need Postgres, Redis or ClickHouse run when these point at
throwaway instances. Each Postgres test uses its own schema.

```bash
docker run -d --name rh-pg -p 55432:5432 -e POSTGRES_PASSWORD=test -e POSTGRES_DB=roundhouse postgres:17-alpine
docker run -d --name rh-redis -p 56379:6379 redis:7-alpine
export ROUNDHOUSE_TEST_DATABASE_URL='postgres://postgres:test@127.0.0.1:55432/roundhouse?sslmode=disable'
export ROUNDHOUSE_TEST_REDIS_URL='redis://127.0.0.1:56379/0'
go test -race -count=1 ./...
```

For the console with hot reload, run a gateway on port 8080 and then
`npm run dev` in `web/`.

`test/fakeupstream` is a scriptable fake provider. It can return 429, 401 and
5xx errors, delay the first token, drop a stream partway through or hang.
Failover tests use it for every path; use it for new ones too.

## Before you open a pull request

```bash
gofmt -l .                      # must print nothing
go vet ./...
go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0 run ./...
go test -race -count=1 ./...
```

- Keep changes focused, with tests for new behaviour.
- New configuration needs defaults, validation in `config.Validate`, an entry
  in `roundhouse.example.yaml` and in `docs/configuration.md`.
- Add a line to `CHANGELOG.md` under an `Unreleased` heading.
- Commit messages: a short imperative summary line, then what changed and
  why.

By contributing you agree that your contributions are licensed under the
Apache License 2.0.
