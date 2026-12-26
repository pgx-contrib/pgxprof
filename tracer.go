// Package pgxprof provides [QueryTracer], a PostgreSQL EXPLAIN query profiler
// for pgx v5.
//
// Construct a tracer with [New] and functional [Option]s, then assign it to
// [pgx.ConnConfig.Tracer] (directly or via [github.com/jackc/pgx/v5/multitracer]).
// Synthetic EXPLAIN transactions are marked internally so QueryTracer never
// re-enters itself.
package pgxprof

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jackc/pgx/v5"
)

type internalQueryKey struct{}

func withInternalQuery(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, internalQueryKey{}, true)
}

func isInternalQuery(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(internalQueryKey{}).(bool)
	return v
}

var (
	_ pgx.QueryTracer = (*QueryTracer)(nil)
	_ pgx.BatchTracer = (*QueryTracer)(nil)

	defaultReporter Reporter = &WriterReporter{}
)

// QueryTracer profiles pgx queries by wrapping them in EXPLAIN (FORMAT JSON)
// and reporting the decoded plan. Create instances with [New].
//
// Profiling runs synchronously before the real query executes, roughly
// doubling per-query latency when Analyze is enabled. QueryTracer is intended
// for development and debugging, not production hot paths.
//
// Queries executed inside an already-active transaction (pgx.Tx) are skipped
// so profiling never interferes with or rolls back the caller's transaction.
type QueryTracer struct {
	config *config
}

// New constructs a [*QueryTracer] configured with opts.
func New(opts ...Option) *QueryTracer {
	return &QueryTracer{config: newConfig(opts...)}
}

func (q *QueryTracer) cfg() *config {
	if q == nil || q.config == nil {
		return defaultConfig
	}
	return q.config
}

// TraceQueryStart implements [pgx.QueryTracer].
func (q *QueryTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if q == nil || isInternalQuery(ctx) {
		return ctx
	}
	trace, err := q.traceQuery(ctx, conn, data)
	if err != nil {
		q.handleError(ctx, err)
		return ctx
	}
	if trace == nil {
		return ctx
	}
	q.reporter().Report(ctx, trace)
	return ctx
}

// TraceQueryEnd implements [pgx.QueryTracer].
func (q *QueryTracer) TraceQueryEnd(_ context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
}

// TraceBatchStart implements [pgx.BatchTracer].
func (q *QueryTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if q == nil || isInternalQuery(ctx) {
		return ctx
	}
	trace, err := q.traceBatch(ctx, conn, data)
	if err != nil {
		q.handleError(ctx, err)
		return ctx
	}
	if trace == nil {
		return ctx
	}
	q.reporter().ReportBatch(ctx, trace)
	return ctx
}

// TraceBatchQuery implements [pgx.BatchTracer].
func (q *QueryTracer) TraceBatchQuery(_ context.Context, _ *pgx.Conn, _ pgx.TraceBatchQueryData) {
}

// TraceBatchEnd implements [pgx.BatchTracer].
func (q *QueryTracer) TraceBatchEnd(_ context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
}

func (q *QueryTracer) reporter() Reporter {
	if r := q.cfg().reporter; r != nil {
		return r
	}
	return defaultReporter
}

func (q *QueryTracer) handleError(ctx context.Context, err error) {
	if fn := q.cfg().errorHandler; fn != nil {
		fn(ctx, err)
	}
}

func (q *QueryTracer) extractQueryName(sql string) string {
	cfg := q.cfg()
	if !cfg.withQueryName || cfg.nameRegexp == nil {
		return ""
	}
	m := cfg.nameRegexp.FindStringSubmatch(sql)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

type explainConn interface {
	txStatus() byte
	begin(ctx context.Context) (explainTx, error)
}

type explainTx interface {
	begin(ctx context.Context) (explainTx, error)
	queryRow(ctx context.Context, sql string, args ...any) pgx.Row
	rollback(ctx context.Context) error
}

type pgxExplainConn struct {
	conn *pgx.Conn
}

func (p pgxExplainConn) txStatus() byte {
	if p.conn == nil || p.conn.PgConn() == nil {
		return 0
	}
	return p.conn.PgConn().TxStatus()
}

func (p pgxExplainConn) begin(ctx context.Context) (explainTx, error) {
	tx, err := p.conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return pgxExplainTx{tx: tx}, nil
}

type pgxExplainTx struct {
	tx pgx.Tx
}

func (p pgxExplainTx) begin(ctx context.Context) (explainTx, error) {
	tx, err := p.tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return pgxExplainTx{tx: tx}, nil
}

func (p pgxExplainTx) queryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return p.tx.QueryRow(ctx, sql, args...)
}

func (p pgxExplainTx) rollback(ctx context.Context) error {
	return p.tx.Rollback(ctx)
}

func canProfileConn(conn explainConn) bool {
	if conn == nil {
		return false
	}
	// Only profile when the connection is idle ('I'); skip when already
	// inside an active ('T') or failed ('E') transaction so conn.Begin /
	// tx.Rollback never corrupt the caller's transaction.
	return conn.txStatus() == 'I'
}

func (q *QueryTracer) traceQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) (*TraceQueryData, error) {
	if conn == nil {
		return nil, nil
	}
	return q.traceQueryWith(ctx, pgxExplainConn{conn: conn}, data)
}

func (q *QueryTracer) traceQueryWith(ctx context.Context, conn explainConn, data pgx.TraceQueryStartData) (*TraceQueryData, error) {
	cfg := q.cfg()
	if !cfg.matches(ctx, Event{Message: "Query", SQL: data.SQL}) {
		return nil, nil
	}
	if !canProfileConn(conn) {
		return nil, nil
	}

	opts, err := q.resolveOptions(data.SQL)
	if err != nil || opts == nil || !opts.Explain {
		return nil, err
	}

	internalCtx := withInternalQuery(ctx)
	tx, err := conn.begin(internalCtx)
	if err != nil {
		return nil, err
	}
	defer tx.rollback(internalCtx)

	explained := opts.String() + " " + data.SQL

	var raw []byte
	if err := tx.queryRow(internalCtx, explained, data.Args...).Scan(&raw); err != nil {
		return nil, err
	}

	traces, err := decodeTraces(raw)
	if err != nil {
		return nil, err
	}

	res := &TraceQueryData{
		Name:   q.extractQueryName(data.SQL),
		Query:  data.SQL,
		Traces: traces,
	}
	if cfg.withArgs {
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
	if conn == nil {
		return nil, nil
	}
	return q.traceBatchWith(ctx, pgxExplainConn{conn: conn}, data)
}

func (q *QueryTracer) traceBatchWith(ctx context.Context, conn explainConn, data pgx.TraceBatchStartData) (*TraceBatchData, error) {
	cfg := q.cfg()
	if !cfg.matches(ctx, Event{Message: "Batch"}) {
		return nil, nil
	}
	if !canProfileConn(conn) || data.Batch == nil {
		return nil, nil
	}

	var items []batchItem
	for _, queued := range data.Batch.QueuedQueries {
		if queued == nil {
			continue
		}
		if !cfg.matches(ctx, Event{Message: "BatchQuery", SQL: queued.SQL}) {
			continue
		}
		opts, err := q.resolveOptions(queued.SQL)
		if err != nil {
			q.handleError(ctx, err)
			continue
		}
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

	internalCtx := withInternalQuery(ctx)
	tx, err := conn.begin(internalCtx)
	if err != nil {
		return nil, err
	}
	defer tx.rollback(internalCtx)

	out := &TraceBatchData{Queries: make([]*TraceQueryData, 0, len(items))}
	for _, item := range items {
		sp, err := tx.begin(internalCtx)
		if err != nil {
			q.handleError(ctx, err)
			continue
		}
		var raw []byte
		err = sp.queryRow(internalCtx, item.explained, item.args...).Scan(&raw)
		_ = sp.rollback(internalCtx)
		if err != nil {
			q.handleError(ctx, err)
			continue
		}
		traces, err := decodeTraces(raw)
		if err != nil {
			q.handleError(ctx, err)
			continue
		}
		entry := &TraceQueryData{
			Name:   q.extractQueryName(item.origSQL),
			Query:  item.origSQL,
			Traces: traces,
		}
		if cfg.withArgs {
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
// is enabled (unless WithAllowDMLAnalyze is set) returns (nil, nil).
func (q *QueryTracer) resolveOptions(sql string) (*QueryOptions, error) {
	stripped := stripComments(sql)
	if !isProfilableStripped(stripped) {
		return nil, nil
	}
	explain, analyze, err := parseQueryDirectives(sql)
	if err != nil {
		return nil, err
	}

	cfg := q.cfg()
	if explain == nil && analyze == nil && !cfg.hasDefaultOpts {
		return nil, nil
	}

	opts := cfg.options
	if explain != nil {
		opts.Explain = *explain
	}
	if analyze != nil {
		opts.Analyze = *analyze
	}
	if !opts.Explain {
		return nil, nil
	}
	if opts.Analyze && !cfg.allowDMLAnalyze && isDMLStripped(stripped) {
		return nil, nil
	}
	return &opts, nil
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
	// Name is the query name extracted from a leading SQL comment when
	// [WithQueryName] is enabled.
	Name string `json:"Name,omitempty"`
	// Query is the original SQL as submitted by the caller, without the
	// EXPLAIN prefix.
	Query string `json:"Query"`
	// Args is the argument list bound to the query when [WithArgs] is enabled.
	Args []any `json:"Args,omitempty"`
	// Traces is the decoded EXPLAIN output.
	Traces []*QueryTrace `json:"Traces"`
}
