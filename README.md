# pgxprof

[![CI](https://github.com/pgx-contrib/pgxprof/actions/workflows/ci.yml/badge.svg)](https://github.com/pgx-contrib/pgxprof/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/pgx-contrib/pgxprof?include_prereleases)](https://github.com/pgx-contrib/pgxprof/releases)
[![Go Reference](https://pkg.go.dev/badge/github.com/pgx-contrib/pgxprof.svg)](https://pkg.go.dev/github.com/pgx-contrib/pgxprof)
[![License](https://img.shields.io/github/license/pgx-contrib/pgxprof)](LICENSE)
[![Go Version](https://img.shields.io/github/go-mod/go-version/pgx-contrib/pgxprof)](go.mod)
[![pgx Version](https://img.shields.io/badge/pgx-v5-blue)](https://github.com/jackc/pgx)

Query profiler for [pgx v5](https://github.com/jackc/pgx).

## Features

- Transparent `EXPLAIN (FORMAT JSON)` wrapping for `Query`, `QueryRow`, `Exec`, and `SendBatch` (via `pgx.QueryTracer` / `pgx.BatchTracer`) with functional `With*` options (`WithExplain`, `WithAnalyze`, `WithBuffers`, `WithVerbose`, `WithCosts`, `WithSettings`, `WithWAL`, `WithTiming`)
- Inline SQL comment directives (`@explain`, `@analyze`) that override defaults per statement
- Composable event and SQL filters (`WithFilter`, `Accept`, `Ignore`, `AcceptEvent`, `IgnoreEvent`, `IgnoreSQLContains`)
- Safe defaults: bound query arguments are omitted unless `WithArgs(true)` is set, DML statements are skipped under `Analyze` unless `WithAllowDMLAnalyze(true)` is set, and active `pgx.Tx` transactions are skipped automatically
- Composes with [`github.com/jackc/pgx/v5/multitracer`](https://pkg.go.dev/github.com/jackc/pgx/v5/multitracer) alongside `pgxotel`, `pgxslog`, and `pgxprom` (use `IgnoreSQLContains("EXPLAIN")` on sibling tracers if you want to omit profiler `EXPLAIN` statements from logs/spans/metrics; `pgxprof` uses its own internal context key rather than `pgxtrace.WithInternalQuery`, so sibling tracers in `pgxtrace.CompositeTracer` still see `EXPLAIN` queries unless filtered)
- Decoded `QueryPlan` / `QueryTrace` Go structs with `int64` row/loop counts, index/filter/join metadata, and buffer statistics
- Pluggable `Reporter` interface with thread-safe `WriterReporter` (JSON) and `LoggerReporter` (`log/slog` with configurable level, message, and context-logger resolution)

## Installation

```bash
go get github.com/pgx-contrib/pgxprof
```

## Usage

### Basic pool setup

```go
config, err := pgxpool.ParseConfig(os.Getenv("PGX_DATABASE_URL"))
if err != nil {
    panic(err)
}

config.ConnConfig.Tracer = pgxprof.New(
    pgxprof.WithExplain(true),
    pgxprof.WithAnalyze(true),
    pgxprof.WithBuffers(true),
    pgxprof.WithReporter(pgxprof.NewLoggerReporter(
        pgxprof.WithLogger(slog.Default()),
    )),
)

pool, err := pgxpool.NewWithConfig(ctx, config)
```

### Per-query annotations

Embed profiler directives in SQL comments (`-- ...` or `/* ... */`). Directives override the matching default field for that statement:

```sql
-- name: ActiveUsers
-- @explain true
-- @analyze true
SELECT id, name FROM users WHERE active = true
```

```go
rows, err := pool.Query(ctx, `
    -- @explain true
    -- @analyze true
    SELECT id, name FROM users WHERE active = $1`, true)
```

### Custom reporter

Implement the `Reporter` interface to ship traces anywhere:

```go
type Reporter interface {
    Report(ctx context.Context, trace *TraceQueryData)
    ReportBatch(ctx context.Context, trace *TraceBatchData)
}
```

## Options

Additional `QueryTracer` options: `WithQueryName` (enabled by default, matching leading `-- name: <Name>` comments), `WithNameRegexp`, `WithArgs`, `WithAllowDMLAnalyze`, and `WithErrorHandler`.

Additional exported types and helpers: `NewWriterReporter`, `ParseQueryOptions`, `QueryOptions`, `TraceQueryData`, `TraceBatchData`, `Event`, and `Filter`.

## Annotation directives

Directive values are parsed case-insensitively with `strconv.ParseBool` (accepting `true`/`false`, `1`/`0`, `t`/`f`, etc.).

| Directive | Value | Description |
|---|---|---|
| `@explain` | `true` / `false` (any `strconv.ParseBool` value) | Wrap the query in `EXPLAIN`. Required for profiling. |
| `@analyze` | `true` / `false` (any `strconv.ParseBool` value) | Add the `ANALYZE` clause. Ignored when `@explain` is `false`. |

## Performance caveat

`EXPLAIN ANALYZE` **executes the query** inside a transaction that `pgxprof`
rolls back, so profiling runs every matching statement twice: once for the
caller and once for the plan. This roughly doubles per-query latency and
database load.

Use `pgxprof` in development and staging environments, or gate it behind
per-query directives so only the queries you're investigating pay the cost.

## Development

### DevContainer

Open in VS Code with the Dev Containers extension. The environment provides Go,
PostgreSQL 18, and Nix automatically.

```
PGX_DATABASE_URL=postgres://vscode@postgres:5432/pgxprof?sslmode=disable
```

### Nix

```bash
nix develop          # enter shell with Go
go tool ginkgo run -r --race
```

### Run tests

```bash
# Unit tests only (no database required)
go tool ginkgo run -r --race

# With integration tests
export PGX_DATABASE_URL="postgres://localhost/pgxprof?sslmode=disable"
go tool ginkgo run -r --race
```

## License

[MIT](LICENSE)
