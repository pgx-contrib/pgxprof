package pgxprof_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/pgx-contrib/pgxprof"
)

// ---------------------------------------------------------------------------
// Test doubles
// ---------------------------------------------------------------------------

type captureReporter struct {
	mu      sync.Mutex
	queries []*pgxprof.TraceQueryData
	batches []*pgxprof.TraceBatchData
}

func (c *captureReporter) Report(_ context.Context, t *pgxprof.TraceQueryData) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queries = append(c.queries, t)
}

func (c *captureReporter) ReportBatch(_ context.Context, t *pgxprof.TraceBatchData) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.batches = append(c.batches, t)
}

// ---------------------------------------------------------------------------
// Unit specs
// ---------------------------------------------------------------------------

var _ = Describe("QueryOptions", func() {
	Describe("String()", func() {
		It("returns empty string when nil", func() {
			var opts *pgxprof.QueryOptions
			Expect(opts.String()).To(Equal(""))
		})

		It("returns empty string when Explain is false", func() {
			Expect((&pgxprof.QueryOptions{}).String()).To(Equal(""))
		})

		It("emits EXPLAIN (FORMAT JSON) when only Explain is set", func() {
			Expect((&pgxprof.QueryOptions{Explain: true}).String()).
				To(Equal("EXPLAIN (FORMAT JSON)"))
		})

		It("emits EXPLAIN (ANALYZE, FORMAT JSON) when both are set", func() {
			Expect((&pgxprof.QueryOptions{Explain: true, Analyze: true}).String()).
				To(Equal("EXPLAIN (ANALYZE, FORMAT JSON)"))
		})

		It("emits all enabled EXPLAIN clauses in order", func() {
			opts := &pgxprof.QueryOptions{
				Explain:  true,
				Analyze:  true,
				Verbose:  true,
				Costs:    true,
				Settings: true,
				Buffers:  true,
				WAL:      true,
				Timing:   true,
			}
			Expect(opts.String()).To(Equal("EXPLAIN (ANALYZE, VERBOSE, COSTS, SETTINGS, BUFFERS, WAL, TIMING, FORMAT JSON)"))
		})

		It("suppresses Analyze when Explain is false", func() {
			Expect((&pgxprof.QueryOptions{Analyze: true}).String()).To(Equal(""))
		})
	})
})

var _ = Describe("ParseQueryOptions", func() {
	It("returns nil, nil when no directives are present", func() {
		opts, err := pgxprof.ParseQueryOptions("SELECT 1")
		Expect(err).To(BeNil())
		Expect(opts).To(BeNil())
	})

	It("parses @explain true", func() {
		opts, err := pgxprof.ParseQueryOptions("-- @explain true\nSELECT 1")
		Expect(err).To(BeNil())
		Expect(opts).NotTo(BeNil())
		Expect(opts.Explain).To(BeTrue())
		Expect(opts.Analyze).To(BeFalse())
	})

	It("parses @explain false", func() {
		opts, err := pgxprof.ParseQueryOptions("-- @explain false\nSELECT 1")
		Expect(err).To(BeNil())
		Expect(opts).NotTo(BeNil())
		Expect(opts.Explain).To(BeFalse())
	})

	It("parses combined @explain and @analyze", func() {
		opts, err := pgxprof.ParseQueryOptions("-- @explain true\n-- @analyze true\nSELECT 1")
		Expect(err).To(BeNil())
		Expect(opts.Explain).To(BeTrue())
		Expect(opts.Analyze).To(BeTrue())
	})

	It("parses @analyze on its own", func() {
		opts, err := pgxprof.ParseQueryOptions("-- @analyze true\nSELECT 1")
		Expect(err).To(BeNil())
		Expect(opts.Analyze).To(BeTrue())
		Expect(opts.Explain).To(BeFalse())
	})

	It("tolerates extra whitespace between directive and value", func() {
		opts, err := pgxprof.ParseQueryOptions("-- @explain    true\nSELECT 1")
		Expect(err).To(BeNil())
		Expect(opts.Explain).To(BeTrue())
	})

	It("returns error for invalid @explain value", func() {
		_, err := pgxprof.ParseQueryOptions("-- @explain maybe\nSELECT 1")
		Expect(err).NotTo(BeNil())
	})

	It("returns error for invalid @analyze value", func() {
		_, err := pgxprof.ParseQueryOptions("-- @analyze 5s\nSELECT 1")
		Expect(err).NotTo(BeNil())
	})

	It("parses directives inside block comments", func() {
		opts, err := pgxprof.ParseQueryOptions("/* @explain true @analyze true */ SELECT 1")
		Expect(err).To(BeNil())
		Expect(opts).NotTo(BeNil())
		Expect(opts.Explain).To(BeTrue())
		Expect(opts.Analyze).To(BeTrue())
	})

	It("parses directives case-insensitively", func() {
		opts, err := pgxprof.ParseQueryOptions("-- @EXPLAIN TRUE\n-- @Analyze False\nSELECT 1")
		Expect(err).To(BeNil())
		Expect(opts).NotTo(BeNil())
		Expect(opts.Explain).To(BeTrue())
		Expect(opts.Analyze).To(BeFalse())
	})

	It("ignores directives inside SQL string literals", func() {
		opts, err := pgxprof.ParseQueryOptions("SELECT '-- @explain true' AS txt, '/* @analyze true */' AS txt2")
		Expect(err).To(BeNil())
		Expect(opts).To(BeNil())
	})
})

var _ = Describe("QueryPlan JSON decoding", func() {
	It("decodes expanded EXPLAIN JSON fields including int64 row counts and buffer stats", func() {
		raw := `[{
			"Plan": {
				"Node Type": "Index Scan",
				"Join Type": "Inner",
				"Relation Name": "users",
				"Alias": "u",
				"Index Name": "users_pkey",
				"Index Cond": "(id = 1)",
				"Filter": "(active = true)",
				"Hash Cond": "(a.id = b.id)",
				"Plan Rows": 5000000000,
				"Actual Rows": 42,
				"Actual Loops": 3,
				"Shared Hit Blocks": 12,
				"Shared Read Blocks": 2,
				"Temp Read Blocks": 1,
				"Temp Written Blocks": 4
			},
			"Planning Time": 0.12,
			"Execution Time": 0.45
		}]`

		var traces []*pgxprof.QueryTrace
		Expect(json.Unmarshal([]byte(raw), &traces)).To(Succeed())
		Expect(traces).To(HaveLen(1))
		p := traces[0].Plan
		Expect(p.NodeType).To(Equal("Index Scan"))
		Expect(p.JoinType).To(Equal("Inner"))
		Expect(p.IndexName).To(Equal("users_pkey"))
		Expect(p.IndexCond).To(Equal("(id = 1)"))
		Expect(p.Filter).To(Equal("(active = true)"))
		Expect(p.HashCond).To(Equal("(a.id = b.id)"))
		Expect(p.PlanRows).To(Equal(int64(5000000000)))
		Expect(p.ActualRows).To(Equal(int64(42)))
		Expect(p.ActualLoops).To(Equal(int64(3)))
		Expect(p.SharedHitBlocks).To(Equal(int64(12)))
		Expect(p.SharedReadBlocks).To(Equal(int64(2)))
		Expect(p.TempReadBlocks).To(Equal(int64(1)))
		Expect(p.TempWrittenBlocks).To(Equal(int64(4)))
	})
})

var _ = Describe("WriterReporter", func() {
	var buf *bytes.Buffer

	BeforeEach(func() {
		buf = &bytes.Buffer{}
	})

	It("writes indented JSON for a single query", func() {
		r := pgxprof.NewWriterReporter(buf)
		r.Report(context.Background(), &pgxprof.TraceQueryData{
			Name:   "GetOne",
			Query:  "SELECT 1",
			Traces: []*pgxprof.QueryTrace{{ExecutionTime: 0.5}},
		})

		var decoded pgxprof.TraceQueryData
		Expect(json.Unmarshal(buf.Bytes(), &decoded)).To(Succeed())
		Expect(decoded.Name).To(Equal("GetOne"))
		Expect(decoded.Query).To(Equal("SELECT 1"))
		Expect(decoded.Traces).To(HaveLen(1))
		Expect(decoded.Traces[0].ExecutionTime).To(Equal(0.5))
		Expect(strings.Contains(buf.String(), "  ")).To(BeTrue())
		Expect(buf.String()).NotTo(ContainSubstring(`"Args"`))
	})

	It("writes indented JSON for a batch", func() {
		r := pgxprof.NewWriterReporter(buf)
		r.ReportBatch(context.Background(), &pgxprof.TraceBatchData{
			Queries: []*pgxprof.TraceQueryData{
				{Query: "SELECT 1"},
				{Query: "SELECT 2"},
			},
		})

		var decoded pgxprof.TraceBatchData
		Expect(json.Unmarshal(buf.Bytes(), &decoded)).To(Succeed())
		Expect(decoded.Queries).To(HaveLen(2))
	})

	It("is safe for concurrent use without interleaving JSON", func() {
		r := pgxprof.NewWriterReporter(buf)
		const workers = 16
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				r.Report(context.Background(), &pgxprof.TraceQueryData{
					Query:  "SELECT 1",
					Traces: []*pgxprof.QueryTrace{{ExecutionTime: 1.25}},
				})
			}()
		}
		wg.Wait()

		dec := json.NewDecoder(buf)
		count := 0
		for dec.More() {
			var decoded pgxprof.TraceQueryData
			Expect(dec.Decode(&decoded)).To(Succeed())
			Expect(decoded.Query).To(Equal("SELECT 1"))
			count++
		}
		Expect(count).To(Equal(workers))
	})
})

var _ = Describe("LoggerReporter", func() {
	It("emits a log record per query with configured level, message, name, and args", func() {
		buf := &bytes.Buffer{}
		logger := slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		r := pgxprof.NewLoggerReporter(
			pgxprof.WithLogger(logger),
			pgxprof.WithLevel(slog.LevelDebug),
			pgxprof.WithMessage("sql.profile"),
		)
		r.Report(context.Background(), &pgxprof.TraceQueryData{
			Name:  "GetSeven",
			Query: "SELECT 7",
			Args:  []any{42},
		})
		Expect(buf.String()).To(ContainSubstring(`"msg":"sql.profile"`))
		Expect(buf.String()).To(ContainSubstring(`"level":"DEBUG"`))
		Expect(buf.String()).To(ContainSubstring(`"name":"GetSeven"`))
		Expect(buf.String()).To(ContainSubstring(`"query":"SELECT 7"`))
		Expect(buf.String()).To(ContainSubstring(`"args":[42]`))
	})

	It("resolves logger from context when WithLoggerFromContext is set", func() {
		type ctxKey struct{}
		buf := &bytes.Buffer{}
		ctxLogger := slog.New(slog.NewJSONHandler(buf, nil))
		r := pgxprof.NewLoggerReporter(
			pgxprof.WithLoggerFromContext(func(ctx context.Context) *slog.Logger {
				if l, ok := ctx.Value(ctxKey{}).(*slog.Logger); ok {
					return l
				}
				return nil
			}),
		)
		ctx := context.WithValue(context.Background(), ctxKey{}, ctxLogger)
		r.Report(ctx, &pgxprof.TraceQueryData{Query: "SELECT 9"})
		Expect(buf.String()).To(ContainSubstring(`"query":"SELECT 9"`))
	})

	It("emits one log record per query in a batch", func() {
		buf := &bytes.Buffer{}
		r := pgxprof.NewLoggerReporter(
			pgxprof.WithLogger(slog.New(slog.NewJSONHandler(buf, nil))),
		)
		r.ReportBatch(context.Background(), &pgxprof.TraceBatchData{
			Queries: []*pgxprof.TraceQueryData{
				{Query: "SELECT 1"},
				{Query: "SELECT 2"},
			},
		})
		Expect(strings.Count(buf.String(), "\n")).To(Equal(2))
	})

	It("is nil-safe for nil traces, nil context, and zero-value LoggerReporter", func() {
		r := pgxprof.NewLoggerReporter(nil)
		var zero pgxprof.LoggerReporter
		Expect(func() {
			r.Report(nil, nil)
			r.ReportBatch(nil, nil)
			zero.Report(nil, &pgxprof.TraceQueryData{Query: "SELECT 1"})
		}).NotTo(Panic())
	})
})

var _ = Describe("QueryTracer nil & internal-query safety", func() {
	It("does not panic on nil receiver, zero-value tracer, nil conn, nil batch, or internal ctx", func() {
		ctx := context.Background()

		var nilTracer *pgxprof.QueryTracer
		Expect(func() {
			nilTracer.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
			nilTracer.TraceBatchStart(ctx, nil, pgx.TraceBatchStartData{})
		}).NotTo(Panic())

		t := pgxprof.New(
			nil,
			pgxprof.WithExplain(true),
			pgxprof.WithAnalyze(true),
			pgxprof.WithBuffers(true),
			pgxprof.WithVerbose(true),
			pgxprof.WithCosts(true),
			pgxprof.WithSettings(true),
			pgxprof.WithWAL(true),
			pgxprof.WithTiming(true),
			pgxprof.WithArgs(true),
			pgxprof.WithQueryName(true),
			pgxprof.WithNameRegexp(regexp.MustCompile(`--\s*q:\s*(\w+)`)),
			pgxprof.WithAllowDMLAnalyze(true),
			pgxprof.WithReporter(nil),
			pgxprof.WithErrorHandler(nil),
			pgxprof.WithFilter(nil),
			pgxprof.Ignore(nil),
			pgxprof.IgnoreSQLContains(""),
		)

		Expect(func() {
			t.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
			t.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})
			t.TraceBatchStart(ctx, nil, pgx.TraceBatchStartData{Batch: nil})
			t.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{})
			t.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})
		}).NotTo(Panic())

		filtered := pgxprof.New(
			pgxprof.WithExplain(true),
			pgxprof.IgnoreEvent("Query", "Batch"),
		)
		Expect(filtered.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})).To(Equal(ctx))
		Expect(filtered.TraceBatchStart(ctx, nil, pgx.TraceBatchStartData{})).To(Equal(ctx))
	})
})

// ---------------------------------------------------------------------------
// Integration specs (require PGX_DATABASE_URL)
// ---------------------------------------------------------------------------

var _ = Describe("Integration", Ordered, func() {
	var (
		ctx  context.Context
		pool *pgxpool.Pool
		rep  *captureReporter
	)

	newPool := func(tracer *pgxprof.QueryTracer) *pgxpool.Pool {
		dsn := os.Getenv("PGX_DATABASE_URL")
		if dsn == "" {
			Skip("PGX_DATABASE_URL not set")
		}
		cfg, err := pgxpool.ParseConfig(dsn)
		Expect(err).To(Succeed())
		cfg.ConnConfig.Tracer = tracer
		p, err := pgxpool.NewWithConfig(context.Background(), cfg)
		Expect(err).To(Succeed())
		return p
	}

	BeforeEach(func() {
		ctx = context.Background()
		rep = &captureReporter{}
	})

	AfterEach(func() {
		if pool != nil {
			pool.Close()
			pool = nil
		}
	})

	Describe("Query", func() {
		It("captures EXPLAIN with a populated ExecutionTime when defaults enable Analyze", func() {
			pool = newPool(pgxprof.New(
				pgxprof.WithExplain(true),
				pgxprof.WithAnalyze(true),
				pgxprof.WithReporter(rep),
			))

			var n int
			Expect(pool.QueryRow(ctx, "SELECT 1").Scan(&n)).To(Succeed())
			Expect(n).To(Equal(1))

			Expect(rep.queries).To(HaveLen(1))
			trace := rep.queries[0]
			Expect(trace.Query).To(Equal("SELECT 1"))
			Expect(trace.Traces).NotTo(BeEmpty())
			Expect(trace.Traces[0].ExecutionTime).To(BeNumerically(">", 0))
		})

		It("skips profiling when no defaults are set and no directives are present", func() {
			pool = newPool(pgxprof.New(pgxprof.WithReporter(rep)))

			var n int
			Expect(pool.QueryRow(ctx, "SELECT 2").Scan(&n)).To(Succeed())
			Expect(rep.queries).To(BeEmpty())
		})

		It("honours per-query directives without defaults", func() {
			pool = newPool(pgxprof.New(pgxprof.WithReporter(rep)))

			var n int
			query := "-- @explain true\n-- @analyze true\nSELECT 3"
			Expect(pool.QueryRow(ctx, query).Scan(&n)).To(Succeed())
			Expect(rep.queries).To(HaveLen(1))
			Expect(rep.queries[0].Traces[0].ExecutionTime).To(BeNumerically(">", 0))
		})
	})

	Describe("SendBatch", func() {
		It("produces one trace per profilable statement", func() {
			pool = newPool(pgxprof.New(
				pgxprof.WithExplain(true),
				pgxprof.WithAnalyze(true),
				pgxprof.WithReporter(rep),
			))

			batch := &pgx.Batch{}
			batch.Queue("SELECT 1")
			batch.Queue("SELECT 2")
			br := pool.SendBatch(ctx, batch)
			for range 2 {
				var n int
				Expect(br.QueryRow().Scan(&n)).To(Succeed())
			}
			Expect(br.Close()).To(Succeed())

			Expect(rep.batches).To(HaveLen(1))
			Expect(rep.batches[0].Queries).To(HaveLen(2))
			for _, q := range rep.batches[0].Queries {
				Expect(q.Traces).NotTo(BeEmpty())
				Expect(q.Traces[0].ExecutionTime).To(BeNumerically(">", 0))
			}
		})
	})
})
