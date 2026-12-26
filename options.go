package pgxprof

import (
	"context"
	"regexp"
)

// defaultNameRegexp is the default regular expression used to extract the
// query name from a leading SQL comment.
var defaultNameRegexp = regexp.MustCompile(`^\s*--\s+name:\s+(\w+)`)

// Option configures a [QueryTracer].
type Option func(*config)

type config struct {
	options         QueryOptions
	hasDefaultOpts  bool
	reporter        Reporter
	nameRegexp      *regexp.Regexp
	withArgs        bool
	withQueryName   bool
	allowDMLAnalyze bool
	errorHandler    func(ctx context.Context, err error)
	filters         []Filter
}

var defaultConfig = newConfig()

func newConfig(opts ...Option) *config {
	cfg := &config{
		nameRegexp:    defaultNameRegexp,
		withQueryName: true,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	return cfg
}

func (c *config) matches(ctx context.Context, event Event) bool {
	for _, fn := range c.filters {
		if !fn(ctx, event) {
			return false
		}
	}
	return true
}

// WithExplain enables or disables default EXPLAIN profiling for every
// profilable statement (disabled by default unless per-query directives are
// present).
func WithExplain(enabled bool) Option {
	return func(c *config) {
		c.options.Explain = enabled
		c.hasDefaultOpts = true
	}
}

// WithAnalyze enables or disables the ANALYZE clause (executes the query to
// collect runtime statistics; disabled by default). Ignored unless Explain is
// enabled.
func WithAnalyze(enabled bool) Option {
	return func(c *config) {
		c.options.Analyze = enabled
		c.hasDefaultOpts = true
	}
}

// WithBuffers enables or disables the BUFFERS clause in EXPLAIN output
// (disabled by default).
func WithBuffers(enabled bool) Option {
	return func(c *config) {
		c.options.Buffers = enabled
		c.hasDefaultOpts = true
	}
}

// WithVerbose enables or disables the VERBOSE clause in EXPLAIN output
// (disabled by default).
func WithVerbose(enabled bool) Option {
	return func(c *config) {
		c.options.Verbose = enabled
		c.hasDefaultOpts = true
	}
}

// WithCosts enables or disables the COSTS clause in EXPLAIN output.
func WithCosts(enabled bool) Option {
	return func(c *config) {
		c.options.Costs = enabled
		c.hasDefaultOpts = true
	}
}

// WithSettings enables or disables the SETTINGS clause in EXPLAIN output
// (disabled by default).
func WithSettings(enabled bool) Option {
	return func(c *config) {
		c.options.Settings = enabled
		c.hasDefaultOpts = true
	}
}

// WithWAL enables or disables the WAL clause in EXPLAIN output (disabled by
// default).
func WithWAL(enabled bool) Option {
	return func(c *config) {
		c.options.WAL = enabled
		c.hasDefaultOpts = true
	}
}

// WithTiming enables or disables the TIMING clause in EXPLAIN output.
func WithTiming(enabled bool) Option {
	return func(c *config) {
		c.options.Timing = enabled
		c.hasDefaultOpts = true
	}
}

// WithReporter sets the [Reporter] that receives captured traces. Passing nil
// leaves the default stdout [WriterReporter] in place.
func WithReporter(r Reporter) Option {
	return func(c *config) {
		if r != nil {
			c.reporter = r
		}
	}
}

// WithArgs enables or disables attaching bound query arguments to reported
// [TraceQueryData] (disabled by default to avoid leaking sensitive values).
func WithArgs(enabled bool) Option {
	return func(c *config) {
		c.withArgs = enabled
	}
}

// WithQueryName enables or disables extracting [TraceQueryData.Name] from SQL
// comments matching the configured name regexp (enabled by default).
func WithQueryName(enabled bool) Option {
	return func(c *config) {
		c.withQueryName = enabled
	}
}

// WithNameRegexp overrides the regular expression used when [WithQueryName] is
// enabled. By default, leading "-- name: <Name>" SQL comments are matched.
// Passing nil is ignored.
func WithNameRegexp(re *regexp.Regexp) Option {
	return func(c *config) {
		if re != nil {
			c.nameRegexp = re
		}
	}
}

// WithAllowDMLAnalyze permits EXPLAIN ANALYZE on mutating DML statements
// (INSERT, UPDATE, DELETE, MERGE, CREATE TABLE AS, CREATE MATERIALIZED VIEW,
// and mutating WITH CTEs). Disabled by default to prevent unintended locks or
// non-transactional side effects.
func WithAllowDMLAnalyze(enabled bool) Option {
	return func(c *config) {
		c.allowDMLAnalyze = enabled
	}
}

// WithErrorHandler registers a callback invoked when profiling a statement
// fails (e.g. EXPLAIN error, invalid directive, or JSON decode failure).
// Passing nil is ignored.
func WithErrorHandler(fn func(ctx context.Context, err error)) Option {
	return func(c *config) {
		if fn != nil {
			c.errorHandler = fn
		}
	}
}
