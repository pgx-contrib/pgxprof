package pgxprof

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jackc/pgx/v5"
)

var (
	_ pgx.QueryTracer = (*QueryTracer)(nil)
	_ pgx.BatchTracer = (*QueryTracer)(nil)

	defaultReporter Reporter = &WriterReporter{}
)

// QueryTracer profiles pgx queries by wrapping them in
// EXPLAIN (ANALYZE, FORMAT JSON) and reporting the decoded plan.
//
// Profiling runs synchronously before the real query executes, roughly
// doubling per-query latency. QueryTracer is intended for development and
// debugging, not production hot paths.
//
// Queries executed inside an already-active transaction (pgx.Tx) are skipped
// so profiling never interferes with or rolls back the caller's transaction.
type QueryTracer struct {
	// Options is the default set of EXPLAIN options applied to every
	// profilable statement. Per-query directives such as
	//
	//	-- @explain true
	//	-- @analyze true
	//
	// override these defaults for the statement in which they appear.
	// When Options is nil and no directives are present, the statement
	// is not profiled.
	Options *QueryOptions
	// Reporter receives the captured traces. When nil, a shared
	// WriterReporter that writes JSON to os.Stdout is used.
	Reporter Reporter
	// IncludeArgs controls whether bound query arguments are attached to
	// reported TraceQueryData. Disabled by default to avoid leaking
	// sensitive values.
	IncludeArgs bool
}

// TraceQueryStart implements pgx.QueryTracer.
func (q *QueryTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if q == nil {
		return ctx
	}
	trace, err := q.traceQuery(ctx, conn, data)
	if err != nil || trace == nil {
		return ctx
	}
	q.reporter().Report(ctx, trace)
	return ctx
}

// TraceQueryEnd implements pgx.QueryTracer.
func (q *QueryTracer) TraceQueryEnd(_ context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
}

// TraceBatchStart implements pgx.BatchTracer.
func (q *QueryTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if q == nil {
		return ctx
	}
	trace, err := q.traceBatch(ctx, conn, data)
	if err != nil || trace == nil {
		return ctx
	}
	q.reporter().ReportBatch(ctx, trace)
	return ctx
}

// TraceBatchQuery implements pgx.BatchTracer.
func (q *QueryTracer) TraceBatchQuery(_ context.Context, _ *pgx.Conn, _ pgx.TraceBatchQueryData) {
}

// TraceBatchEnd implements pgx.BatchTracer.
func (q *QueryTracer) TraceBatchEnd(_ context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
}

func (q *QueryTracer) reporter() Reporter {
	if q.Reporter != nil {
		return q.Reporter
	}
	return defaultReporter
}

func canProfileConn(conn *pgx.Conn) bool {
	if conn == nil {
		return false
	}
	pgConn := conn.PgConn()
	if pgConn == nil {
		return false
	}
	// Only profile when the connection is idle ('I'); skip when already
	// inside an active ('T') or failed ('E') transaction so conn.Begin /
	// tx.Rollback never corrupt the caller's transaction.
	return pgConn.TxStatus() == 'I'
}

func (q *QueryTracer) traceQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) (*TraceQueryData, error) {
	if !canProfileConn(conn) {
		return nil, nil
	}

	opts := q.resolveOptions(data.SQL)
	if opts == nil || !opts.Explain {
		return nil, nil
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	explained := opts.String() + " " + data.SQL

	var raw []byte
	if err := tx.QueryRow(ctx, explained, data.Args...).Scan(&raw); err != nil {
		return nil, err
	}

	traces, err := decodeTraces(raw)
	if err != nil {
		return nil, err
	}

	res := &TraceQueryData{
		Query:  data.SQL,
		Traces: traces,
	}
	if q.IncludeArgs {
		res.Args = data.Args
	}
	return res, nil
}

type batchItem struct {
	explained string
	origSQL   string
	args      []any
}

func (q *QueryTracer) traceBatch(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) (*TraceBatchData, error) {
	if !canProfileConn(conn) || data.Batch == nil {
		return nil, nil
	}

	var items []batchItem
	for _, queued := range data.Batch.QueuedQueries {
		if queued == nil {
			continue
		}
		opts := q.resolveOptions(queued.SQL)
		if opts == nil || !opts.Explain {
			continue
		}
		items = append(items, batchItem{
			explained: opts.String() + " " + queued.SQL,
			origSQL:   queued.SQL,
			args:      queued.Arguments,
		})
	}
	if len(items) == 0 {
		return nil, nil
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	out := &TraceBatchData{Queries: make([]*TraceQueryData, 0, len(items))}
	for _, item := range items {
		sp, err := tx.Begin(ctx)
		if err != nil {
			continue
		}
		var raw []byte
		err = sp.QueryRow(ctx, item.explained, item.args...).Scan(&raw)
		_ = sp.Rollback(ctx)
		if err != nil {
			continue
		}
		traces, err := decodeTraces(raw)
		if err != nil {
			continue
		}
		entry := &TraceQueryData{
			Query:  item.origSQL,
			Traces: traces,
		}
		if q.IncludeArgs {
			entry.Args = item.args
		}
		out.Queries = append(out.Queries, entry)
	}
	if len(out.Queries) == 0 {
		return nil, nil
	}
	return out, nil
}

// resolveOptions returns the effective QueryOptions for a statement.
// Inline directives override individual fields of the tracer defaults. A
// statement that is not profilable (DDL, empty, etc.) or is DML when Analyze
// is enabled returns nil.
func (q *QueryTracer) resolveOptions(sql string) *QueryOptions {
	stripped := stripComments(sql)
	if !isProfilableStripped(stripped) {
		return nil
	}
	explain, analyze, err := parseQueryDirectives(sql)
	if err != nil {
		return nil
	}

	if explain == nil && analyze == nil {
		if q.Options == nil {
			return nil
		}
		opts := *q.Options
		if !opts.Explain || (opts.Analyze && isDMLStripped(stripped)) {
			return nil
		}
		return &opts
	}

	var opts QueryOptions
	if q.Options != nil {
		opts = *q.Options
	}
	if explain != nil {
		opts.Explain = *explain
	}
	if analyze != nil {
		opts.Analyze = *analyze
	}
	if !opts.Explain || (opts.Analyze && isDMLStripped(stripped)) {
		return nil
	}
	return &opts
}

func isProfilable(query string) bool {
	return isProfilableStripped(stripComments(query))
}

func isProfilableStripped(stripped string) bool {
	w1, rest := nextSQLWord(stripped)
	switch w1 {
	case "SELECT", "WITH", "INSERT", "UPDATE", "DELETE", "MERGE", "VALUES", "EXECUTE", "DECLARE":
		return true
	case "CREATE":
		w2, rest2 := nextSQLWord(rest)
		w3, _ := nextSQLWord(rest2)
		if w2 == "TABLE" && w3 == "AS" {
			return true
		}
		if w2 == "MATERIALIZED" && w3 == "VIEW" {
			return true
		}
		return false
	default:
		return false
	}
}

func isDML(query string) bool {
	return isDMLStripped(stripComments(query))
}

func isDMLStripped(stripped string) bool {
	w1, rest := nextSQLWord(stripped)
	switch w1 {
	case "INSERT", "UPDATE", "DELETE", "MERGE":
		return true
	case "CREATE":
		w2, rest2 := nextSQLWord(rest)
		w3, _ := nextSQLWord(rest2)
		return (w2 == "TABLE" && w3 == "AS") || (w2 == "MATERIALIZED" && w3 == "VIEW")
	case "WITH":
		// A CTE can wrap INSERT/UPDATE/DELETE/MERGE; scan tokens outside
		// string literals and quoted identifiers.
		return containsDMLKeyword(rest)
	default:
		return false
	}
}

func containsDMLKeyword(s string) bool {
	i := 0
	for i < len(s) {
		c := s[i]
		if c == '\'' || c == '"' {
			i = skipQuoted(s, i, c)
			continue
		}
		if isIdentStart(c) {
			start := i
			i++
			for i < len(s) && isIdentPart(s[i]) {
				i++
			}
			switch strings.ToUpper(s[start:i]) {
			case "INSERT", "UPDATE", "DELETE", "MERGE":
				return true
			}
			continue
		}
		i++
	}
	return false
}

func nextSQLWord(s string) (word string, rest string) {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r' || s[i] == '\f' || s[i] == '\v') {
		i++
	}
	if i >= len(s) || !isIdentStart(s[i]) {
		return "", ""
	}
	start := i
	i++
	for i < len(s) && isIdentPart(s[i]) {
		i++
	}
	return strings.ToUpper(s[start:i]), s[i:]
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

func skipQuoted(s string, i int, quote byte) int {
	i++ // skip opening quote
	for i < len(s) {
		if s[i] == quote {
			if i+1 < len(s) && s[i+1] == quote {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return i
}

// stripComments removes SQL line comments (-- ...) and block comments
// (/* ... */, including PostgreSQL nested block comments) while preserving
// single-quoted string literals and double-quoted identifiers.
func stripComments(query string) string {
	var b strings.Builder
	b.Grow(len(query))
	i := 0
	for i < len(query) {
		c := query[i]
		if c == '\'' || c == '"' {
			end := skipQuoted(query, i, c)
			b.WriteString(query[i:end])
			i = end
			continue
		}
		if c == '-' && i+1 < len(query) && query[i+1] == '-' {
			i += 2
			for i < len(query) && query[i] != '\n' {
				i++
			}
			if i < len(query) {
				b.WriteByte('\n')
				i++
			}
			continue
		}
		if c == '/' && i+1 < len(query) && query[i+1] == '*' {
			depth := 1
			i += 2
			for i < len(query) && depth > 0 {
				if query[i] == '/' && i+1 < len(query) && query[i+1] == '*' {
					depth++
					i += 2
				} else if query[i] == '*' && i+1 < len(query) && query[i+1] == '/' {
					depth--
					i += 2
				} else {
					i++
				}
			}
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

// extractComments returns the concatenated text of all SQL line (-- ...) and
// block (/* ... */) comments in query, ignoring string literals and quoted
// identifiers.
func extractComments(query string) string {
	var b strings.Builder
	i := 0
	for i < len(query) {
		c := query[i]
		if c == '\'' || c == '"' {
			i = skipQuoted(query, i, c)
			continue
		}
		if c == '-' && i+1 < len(query) && query[i+1] == '-' {
			i += 2
			start := i
			for i < len(query) && query[i] != '\n' {
				i++
			}
			b.WriteString(query[start:i])
			b.WriteByte('\n')
			if i < len(query) {
				i++
			}
			continue
		}
		if c == '/' && i+1 < len(query) && query[i+1] == '*' {
			depth := 1
			i += 2
			start := i
			for i < len(query) && depth > 0 {
				if query[i] == '/' && i+1 < len(query) && query[i+1] == '*' {
					depth++
					i += 2
				} else if query[i] == '*' && i+1 < len(query) && query[i+1] == '/' {
					depth--
					if depth == 0 {
						b.WriteString(query[start:i])
						b.WriteByte('\n')
					}
					i += 2
				} else {
					i++
				}
			}
			if depth > 0 {
				b.WriteString(query[start:i])
				b.WriteByte('\n')
			}
			continue
		}
		i++
	}
	return b.String()
}

func decodeTraces(raw []byte) ([]*QueryTrace, error) {
	var traces []*QueryTrace
	if err := json.Unmarshal(raw, &traces); err != nil {
		return nil, err
	}
	return traces, nil
}

// TraceBatchData contains the profiling output for a pgx batch.
type TraceBatchData struct {
	// Queries is the per-statement trace data.
	Queries []*TraceQueryData `json:"Queries"`
}

// TraceQueryData contains the profiling output for a single query.
type TraceQueryData struct {
	// Query is the original SQL as submitted by the caller, without the
	// EXPLAIN prefix.
	Query string `json:"Query"`
	// Args is the argument list bound to the query when IncludeArgs is enabled.
	Args []any `json:"Args,omitempty"`
	// Traces is the decoded EXPLAIN output.
	Traces []*QueryTrace `json:"Traces"`
}
