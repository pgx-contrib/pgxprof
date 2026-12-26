package pgxprof

import (
	"strings"

	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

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
		q := &QueryTracer{Options: &QueryOptions{Explain: true, Analyze: false}}
		opts := q.resolveOptions("-- @analyze true\nSELECT 1")
		Expect(opts).NotTo(BeNil())
		Expect(opts.Explain).To(BeTrue())
		Expect(opts.Analyze).To(BeTrue())
	})

	ginkgo.It("preserves default Explain when @analyze false overrides default Analyze true", func() {
		q := &QueryTracer{Options: &QueryOptions{Explain: true, Analyze: true}}
		opts := q.resolveOptions("-- @analyze false\nSELECT 1")
		Expect(opts).NotTo(BeNil())
		Expect(opts.Explain).To(BeTrue())
		Expect(opts.Analyze).To(BeFalse())
	})

	ginkgo.It("skips DML statements when Analyze is true", func() {
		q := &QueryTracer{Options: &QueryOptions{Explain: true, Analyze: true}}
		Expect(q.resolveOptions("INSERT INTO t VALUES (1)")).To(BeNil())
		Expect(q.resolveOptions("UPDATE t SET a = 1")).To(BeNil())
		Expect(q.resolveOptions("DELETE FROM t")).To(BeNil())
		Expect(q.resolveOptions("WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d")).To(BeNil())
	})

	ginkgo.It("allows DML statements when Analyze is false", func() {
		q := &QueryTracer{Options: &QueryOptions{Explain: true, Analyze: false}}
		opts := q.resolveOptions("INSERT INTO t VALUES (1)")
		Expect(opts).NotTo(BeNil())
		Expect(opts.Explain).To(BeTrue())
		Expect(opts.Analyze).To(BeFalse())
	})

	ginkgo.It("returns nil on malformed directive", func() {
		q := &QueryTracer{Options: &QueryOptions{Explain: true}}
		Expect(q.resolveOptions("-- @explain nope\nSELECT 1")).To(BeNil())
	})
})

var _ = ginkgo.Describe("internal helpers", func() {
	ginkgo.It("reuses package-level defaultReporter when Reporter is nil", func() {
		q := &QueryTracer{}
		Expect(q.reporter()).To(BeIdenticalTo(defaultReporter))
	})

	ginkgo.It("rejects nil conn in canProfileConn", func() {
		Expect(canProfileConn(nil)).To(BeFalse())
	})
})
