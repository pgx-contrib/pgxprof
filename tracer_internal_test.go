package pgxprof

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type fakeRow struct {
	raw []byte
	err error
}

func (f fakeRow) Scan(dest ...any) error {
	if f.err != nil {
		return f.err
	}
	if len(dest) > 0 {
		if ptr, ok := dest[0].(*[]byte); ok {
			*ptr = f.raw
		}
	}
	return nil
}

type fakeTx struct {
	beginFn    func(ctx context.Context) (explainTx, error)
	queryRowFn func(ctx context.Context, sql string, args ...any) pgx.Row
	rolledBack bool
}

func (f *fakeTx) begin(ctx context.Context) (explainTx, error) {
	if f.beginFn != nil {
		return f.beginFn(ctx)
	}
	return &fakeTx{queryRowFn: f.queryRowFn}, nil
}

func (f *fakeTx) queryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if f.queryRowFn != nil {
		return f.queryRowFn(ctx, sql, args...)
	}
	return fakeRow{}
}

func (f *fakeTx) rollback(_ context.Context) error {
	f.rolledBack = true
	return nil
}

type fakeConn struct {
	status  byte
	beginFn func(ctx context.Context) (explainTx, error)
}

func (f *fakeConn) txStatus() byte { return f.status }

func (f *fakeConn) begin(ctx context.Context) (explainTx, error) {
	return f.beginFn(ctx)
}

var _ = ginkgo.Describe("stripComments", func() {
	ginkgo.It("strips line comments and block comments including nested block comments", func() {
		q := "-- lead\n/* outer /* inner */ still outer */ SELECT 1 -- trailing\n"
		Expect(strings.TrimSpace(stripComments(q))).To(Equal("SELECT 1"))
	})

	ginkgo.It("preserves comment-like sequences inside single and double quotes", func() {
		q := `SELECT '-- keep', '/* keep */', "col--name" FROM t`
		Expect(stripComments(q)).To(Equal(q))
	})

	ginkgo.It("handles lines larger than 64KB without truncation", func() {
		payload := strings.Repeat("a", 80*1024)
		q := "-- comment\nSELECT '" + payload + "'"
		got := strings.TrimSpace(stripComments(q))
		Expect(got).To(HavePrefix("SELECT '"))
		Expect(len(got)).To(BeNumerically(">", 80*1024))
	})
})

var _ = ginkgo.Describe("isProfilable", func() {
	ginkgo.DescribeTable("statement classification",
		func(sql string, expected bool) {
			Expect(isProfilable(sql)).To(Equal(expected))
		},
		ginkgo.Entry("SELECT", "SELECT 1", true),
		ginkgo.Entry("SELECT after block comment", "/* comment */ SELECT 1", true),
		ginkgo.Entry("WITH CTE", "WITH cte AS (SELECT 1) SELECT * FROM cte", true),
		ginkgo.Entry("INSERT", "INSERT INTO t VALUES (1)", true),
		ginkgo.Entry("UPDATE", "UPDATE t SET x = 1", true),
		ginkgo.Entry("DELETE", "DELETE FROM t", true),
		ginkgo.Entry("MERGE", "MERGE INTO t USING s ON t.id = s.id WHEN MATCHED THEN DELETE", true),
		ginkgo.Entry("VALUES", "VALUES (1, 2)", true),
		ginkgo.Entry("EXECUTE", "EXECUTE plan(1)", true),
		ginkgo.Entry("DECLARE", "DECLARE c CURSOR FOR SELECT 1", true),
		ginkgo.Entry("CREATE TABLE AS", "CREATE TABLE AS SELECT 1", true),
		ginkgo.Entry("CREATE MATERIALIZED VIEW", "CREATE MATERIALIZED VIEW mv AS SELECT 1", true),
		ginkgo.Entry("word boundary SELECTED", "SELECTED 1", false),
		ginkgo.Entry("word boundary VALUES_X", "VALUES_X (1)", false),
		ginkgo.Entry("word boundary WITHHOLD", "WITHHOLD 1", false),
		ginkgo.Entry("DDL CREATE TABLE", "CREATE TABLE foo (id int)", false),
		ginkgo.Entry("BEGIN", "BEGIN", false),
		ginkgo.Entry("EXPLAIN", "EXPLAIN SELECT 1", false),
		ginkgo.Entry("empty", "   -- only comment\n", false),
	)
})

var _ = ginkgo.Describe("isDML", func() {
	ginkgo.DescribeTable("DML detection",
		func(sql string, expected bool) {
			Expect(isDML(sql)).To(Equal(expected))
		},
		ginkgo.Entry("SELECT", "SELECT 1", false),
		ginkgo.Entry("SELECT with INSERT literal", "SELECT 'INSERT INTO t'", false),
		ginkgo.Entry("read-only WITH CTE", "WITH cte AS (SELECT 1) SELECT * FROM cte", false),
		ginkgo.Entry("mutating WITH CTE", "WITH moved AS (DELETE FROM a RETURNING *) INSERT INTO b SELECT * FROM moved", true),
		ginkgo.Entry("INSERT", "INSERT INTO t VALUES (1)", true),
		ginkgo.Entry("UPDATE", "UPDATE t SET a = 1", true),
		ginkgo.Entry("DELETE", "DELETE FROM t", true),
		ginkgo.Entry("MERGE", "MERGE INTO t USING s ON t.id = s.id WHEN MATCHED THEN DELETE", true),
		ginkgo.Entry("CREATE TABLE AS", "CREATE TABLE AS SELECT 1", true),
		ginkgo.Entry("CREATE MATERIALIZED VIEW", "CREATE MATERIALIZED VIEW mv AS SELECT 1", true),
	)
})

var _ = ginkgo.Describe("resolveOptions", func() {
	ginkgo.It("preserves default Explain when only @analyze is specified", func() {
		q := New(WithExplain(true), WithAnalyze(false))
		opts, err := q.resolveOptions("-- @analyze true\nSELECT 1")
		Expect(err).To(BeNil())
		Expect(opts).NotTo(BeNil())
		Expect(opts.Explain).To(BeTrue())
		Expect(opts.Analyze).To(BeTrue())
	})

	ginkgo.It("preserves default Explain when @analyze false overrides default Analyze true", func() {
		q := New(WithExplain(true), WithAnalyze(true))
		opts, err := q.resolveOptions("-- @analyze false\nSELECT 1")
		Expect(err).To(BeNil())
		Expect(opts).NotTo(BeNil())
		Expect(opts.Explain).To(BeTrue())
		Expect(opts.Analyze).To(BeFalse())
	})

	ginkgo.It("skips DML statements when Analyze is true by default", func() {
		q := New(WithExplain(true), WithAnalyze(true))
		Expect(q.resolveOptions("INSERT INTO t VALUES (1)")).To(BeNil())
		Expect(q.resolveOptions("UPDATE t SET a = 1")).To(BeNil())
		Expect(q.resolveOptions("DELETE FROM t")).To(BeNil())
		Expect(q.resolveOptions("WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d")).To(BeNil())
	})

	ginkgo.It("allows DML statements under Analyze when WithAllowDMLAnalyze(true) is set", func() {
		q := New(WithExplain(true), WithAnalyze(true), WithAllowDMLAnalyze(true))
		opts, err := q.resolveOptions("INSERT INTO t VALUES (1)")
		Expect(err).To(BeNil())
		Expect(opts).NotTo(BeNil())
		Expect(opts.Explain).To(BeTrue())
		Expect(opts.Analyze).To(BeTrue())
	})

	ginkgo.It("allows DML statements when Analyze is false", func() {
		q := New(WithExplain(true), WithAnalyze(false))
		opts, err := q.resolveOptions("INSERT INTO t VALUES (1)")
		Expect(err).To(BeNil())
		Expect(opts).NotTo(BeNil())
		Expect(opts.Explain).To(BeTrue())
		Expect(opts.Analyze).To(BeFalse())
	})

	ginkgo.It("returns an error on malformed directive", func() {
		q := New(WithExplain(true))
		opts, err := q.resolveOptions("-- @explain nope\nSELECT 1")
		Expect(opts).To(BeNil())
		Expect(err).NotTo(BeNil())
	})

	ginkgo.It("returns nil when no defaults and no directives, or when @explain false, or non-profilable", func() {
		q := New()
		opts, err := q.resolveOptions("SELECT 1")
		Expect(err).To(BeNil())
		Expect(opts).To(BeNil())

		qDefault := New(WithExplain(true))
		opts, err = qDefault.resolveOptions("-- @explain false\nSELECT 1")
		Expect(err).To(BeNil())
		Expect(opts).To(BeNil())

		opts, err = qDefault.resolveOptions("BEGIN")
		Expect(err).To(BeNil())
		Expect(opts).To(BeNil())
	})
})

var _ = ginkgo.Describe("filters and query name extraction", func() {
	ginkgo.It("applies Accept, Ignore, AcceptEvent, IgnoreEvent, and IgnoreSQLContains", func() {
		ctx := context.Background()

		cfg := newConfig(
			AcceptEvent("Query", "BatchQuery"),
			IgnoreSQLContains("pg_catalog", "healthcheck"),
		)
		Expect(cfg.matches(ctx, Event{Message: "Query", SQL: "SELECT 1"})).To(BeTrue())
		Expect(cfg.matches(ctx, Event{Message: "Query", SQL: ""})).To(BeTrue())
		Expect(cfg.matches(ctx, Event{Message: "Batch"})).To(BeFalse())
		Expect(cfg.matches(ctx, Event{Message: "Query", SQL: "SELECT * FROM pg_catalog.pg_tables"})).To(BeFalse())

		cfg2 := newConfig(
			IgnoreEvent("Batch"),
			Accept(func(_ context.Context, e Event) bool { return strings.HasPrefix(e.SQL, "SELECT") }),
			Ignore(func(_ context.Context, e Event) bool { return strings.Contains(e.SQL, "secret") }),
		)
		Expect(cfg2.matches(ctx, Event{Message: "Batch"})).To(BeFalse())
		Expect(cfg2.matches(ctx, Event{Message: "Query", SQL: "SELECT 1"})).To(BeTrue())
		Expect(cfg2.matches(ctx, Event{Message: "Query", SQL: "SELECT secret"})).To(BeFalse())
		Expect(cfg2.matches(ctx, Event{Message: "Query", SQL: "INSERT INTO t VALUES (1)"})).To(BeFalse())
	})

	ginkgo.It("extracts query name using defaultNameRegexp when enabled", func() {
		q := New()
		Expect(q.extractQueryName("-- name: GetUser\nSELECT 1")).To(Equal("GetUser"))
		Expect(q.extractQueryName("SELECT 1")).To(Equal(""))

		qDisabled := New(WithQueryName(false))
		Expect(qDisabled.extractQueryName("-- name: GetUser\nSELECT 1")).To(Equal(""))
	})
})

var _ = ginkgo.Describe("traceQueryWith and traceBatchWith", func() {
	validJSON := []byte(`[{"Plan":{"Node Type":"Result"},"Planning Time":0.1,"Execution Time":0.25}]`)

	ginkgo.It("profiles a query, sets internal context, rolls back tx, and respects WithArgs", func() {
		tx := &fakeTx{
			queryRowFn: func(ctx context.Context, sql string, _ ...any) pgx.Row {
				Expect(isInternalQuery(ctx)).To(BeTrue())
				Expect(sql).To(HavePrefix("EXPLAIN (FORMAT JSON) "))
				return fakeRow{raw: validJSON}
			},
		}
		conn := &fakeConn{
			status: 'I',
			beginFn: func(ctx context.Context) (explainTx, error) {
				Expect(isInternalQuery(ctx)).To(BeTrue())
				return tx, nil
			},
		}

		q := New(WithExplain(true), WithArgs(true))
		res, err := q.traceQueryWith(context.Background(), conn, pgx.TraceQueryStartData{
			SQL:  "-- name: GetOne\nSELECT $1",
			Args: []any{42},
		})
		Expect(err).To(BeNil())
		Expect(tx.rolledBack).To(BeTrue())
		Expect(res).NotTo(BeNil())
		Expect(res.Name).To(Equal("GetOne"))
		Expect(res.Args).To(Equal([]any{42}))
		Expect(res.Traces).To(HaveLen(1))
		Expect(res.Traces[0].ExecutionTime).To(Equal(0.25))
	})

	ginkgo.It("skips queries when connection is inside an active or failed transaction", func() {
		q := New(WithExplain(true))
		for _, status := range []byte{'T', 'E'} {
			conn := &fakeConn{status: status}
			res, err := q.traceQueryWith(context.Background(), conn, pgx.TraceQueryStartData{SQL: "SELECT 1"})
			Expect(err).To(BeNil())
			Expect(res).To(BeNil())
		}
	})

	ginkgo.It("returns errors on begin failure, query failure, and invalid JSON in traceQueryWith", func() {
		q := New(WithExplain(true))

		connBeginErr := &fakeConn{
			status:  'I',
			beginFn: func(context.Context) (explainTx, error) { return nil, errors.New("begin boom") },
		}
		_, err := q.traceQueryWith(context.Background(), connBeginErr, pgx.TraceQueryStartData{SQL: "SELECT 1"})
		Expect(err).To(MatchError("begin boom"))

		connQueryErr := &fakeConn{
			status: 'I',
			beginFn: func(context.Context) (explainTx, error) {
				return &fakeTx{queryRowFn: func(context.Context, string, ...any) pgx.Row {
					return fakeRow{err: errors.New("explain boom")}
				}}, nil
			},
		}
		_, err = q.traceQueryWith(context.Background(), connQueryErr, pgx.TraceQueryStartData{SQL: "SELECT 1"})
		Expect(err).To(MatchError("explain boom"))

		connBadJSON := &fakeConn{
			status: 'I',
			beginFn: func(context.Context) (explainTx, error) {
				return &fakeTx{queryRowFn: func(context.Context, string, ...any) pgx.Row {
					return fakeRow{raw: []byte(`{bad`)}
				}}, nil
			},
		}
		_, err = q.traceQueryWith(context.Background(), connBadJSON, pgx.TraceQueryStartData{SQL: "SELECT 1"})
		Expect(err).NotTo(BeNil())

		// Filtered out and non-profilable return nil, nil
		res, err := q.traceQueryWith(context.Background(), connBeginErr, pgx.TraceQueryStartData{SQL: "BEGIN"})
		Expect(err).To(BeNil())
		Expect(res).To(BeNil())
	})

	ginkgo.It("profiles batches and tolerates per-item savepoint, query, directive, and decode errors", func() {
		var errs []error
		q := New(
			WithExplain(true),
			WithArgs(true),
			IgnoreSQLContains("skip_me"),
			WithErrorHandler(func(_ context.Context, err error) {
				errs = append(errs, err)
			}),
		)

		callIdx := 0
		outerTx := &fakeTx{
			beginFn: func(context.Context) (explainTx, error) {
				callIdx++
				switch callIdx {
				case 1:
					return &fakeTx{queryRowFn: func(context.Context, string, ...any) pgx.Row {
						return fakeRow{raw: validJSON}
					}}, nil
				case 2:
					return nil, errors.New("sp begin failed")
				case 3:
					return &fakeTx{queryRowFn: func(context.Context, string, ...any) pgx.Row {
						return fakeRow{err: errors.New("sp query failed")}
					}}, nil
				default:
					return &fakeTx{queryRowFn: func(context.Context, string, ...any) pgx.Row {
						return fakeRow{raw: []byte(`not-json`)}
					}}, nil
				}
			},
		}
		conn := &fakeConn{
			status:  'I',
			beginFn: func(context.Context) (explainTx, error) { return outerTx, nil },
		}

		batch := &pgx.Batch{}
		batch.QueuedQueries = append(batch.QueuedQueries, nil)
		batch.Queue("SELECT 'skip_me'")
		batch.Queue("-- @explain badbool\nSELECT 1")
		batch.Queue("BEGIN")
		batch.Queue("-- name: GoodOne\nSELECT $1", 7)
		batch.Queue("SELECT 2")
		batch.Queue("SELECT 3")
		batch.Queue("SELECT 4")

		out, err := q.traceBatchWith(context.Background(), conn, pgx.TraceBatchStartData{Batch: batch})
		Expect(err).To(BeNil())
		Expect(outerTx.rolledBack).To(BeTrue())
		Expect(out).NotTo(BeNil())
		Expect(out.Queries).To(HaveLen(1))
		Expect(out.Queries[0].Name).To(Equal("GoodOne"))
		Expect(out.Queries[0].Args).To(Equal([]any{7}))
		Expect(errs).To(HaveLen(4))
	})

	ginkgo.It("handles empty batches, begin errors, and all-failing batches in traceBatchWith", func() {
		q := New(WithExplain(true))

		conn := &fakeConn{
			status:  'I',
			beginFn: func(context.Context) (explainTx, error) { return nil, errors.New("batch begin failed") },
		}
		// Empty batch -> nil, nil
		out, err := q.traceBatchWith(context.Background(), conn, pgx.TraceBatchStartData{Batch: &pgx.Batch{}})
		Expect(err).To(BeNil())
		Expect(out).To(BeNil())

		// Begin error -> error
		b := &pgx.Batch{}
		b.Queue("SELECT 1")
		_, err = q.traceBatchWith(context.Background(), conn, pgx.TraceBatchStartData{Batch: b})
		Expect(err).To(MatchError("batch begin failed"))

		// All items fail -> nil, nil
		connAllFail := &fakeConn{
			status: 'I',
			beginFn: func(context.Context) (explainTx, error) {
				return &fakeTx{
					beginFn: func(context.Context) (explainTx, error) {
						return nil, errors.New("sp fail")
					},
				}, nil
			},
		}
		out, err = q.traceBatchWith(context.Background(), connAllFail, pgx.TraceBatchStartData{Batch: b})
		Expect(err).To(BeNil())
		Expect(out).To(BeNil())
	})
})

var _ = ginkgo.Describe("internal helpers", func() {
	ginkgo.It("reuses package-level defaultReporter when Reporter is nil and returns custom reporter when set", func() {
		q := New()
		Expect(q.reporter()).To(BeIdenticalTo(defaultReporter))

		custom := NewWriterReporter(nil)
		qCustom := New(WithReporter(custom))
		Expect(qCustom.reporter()).To(BeIdenticalTo(custom))
	})

	ginkgo.It("handles zero-value QueryTracer safely", func() {
		var zero QueryTracer
		Expect(zero.cfg()).To(BeIdenticalTo(defaultConfig))
		Expect(zero.reporter()).To(BeIdenticalTo(defaultReporter))
	})

	ginkgo.It("invokes WithErrorHandler when set and is a no-op when unset", func() {
		var got error
		q := New(WithErrorHandler(func(_ context.Context, err error) {
			got = err
		}))
		q.handleError(context.Background(), context.Canceled)
		Expect(got).To(MatchError(context.Canceled))

		Expect(func() {
			New().handleError(context.Background(), context.Canceled)
		}).NotTo(Panic())
	})

	ginkgo.It("decodes valid EXPLAIN JSON and returns error on invalid JSON", func() {
		traces, err := decodeTraces([]byte(`[{"Plan":{"Node Type":"Result"},"Planning Time":0.1,"Execution Time":0.2}]`))
		Expect(err).To(BeNil())
		Expect(traces).To(HaveLen(1))
		Expect(traces[0].Plan.NodeType).To(Equal("Result"))

		_, err = decodeTraces([]byte(`not-json`))
		Expect(err).NotTo(BeNil())
	})

	ginkgo.It("handles escaped quotes, unterminated quotes, nested and unterminated block comments", func() {
		Expect(stripComments("SELECT 'it''s -- kept'")).To(Equal("SELECT 'it''s -- kept'"))
		Expect(stripComments("SELECT 'unterminated")).To(Equal("SELECT 'unterminated"))
		Expect(extractComments("/* outer /* inner */ tail */ SELECT 1")).To(ContainSubstring("outer /* inner */ tail"))
		Expect(extractComments("/* unterminated comment")).To(ContainSubstring("unterminated comment"))
		Expect(isDML("WITH c AS (SELECT 'INSERT' FROM t) SELECT * FROM c")).To(BeFalse())
	})

	ginkgo.It("rejects nil conn in canProfileConn and pgxExplainConn", func() {
		Expect(canProfileConn(nil)).To(BeFalse())
		Expect(canProfileConn(pgxExplainConn{})).To(BeFalse())
	})

	ginkgo.It("marks and detects internal query contexts for self-re-entrancy suppression", func() {
		Expect(isInternalQuery(nil)).To(BeFalse())
		Expect(isInternalQuery(context.Background())).To(BeFalse())
		Expect(isInternalQuery(withInternalQuery(nil))).To(BeTrue())
		Expect(isInternalQuery(withInternalQuery(context.Background()))).To(BeTrue())
	})
})
