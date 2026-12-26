package pgxprof

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"sync"
)

// Reporter receives profiling data produced by [QueryTracer]. Implementations
// must be safe for concurrent use.
type Reporter interface {
	// Report delivers the trace for a single query.
	Report(ctx context.Context, trace *TraceQueryData)
	// ReportBatch delivers the traces for a pgx batch.
	ReportBatch(ctx context.Context, trace *TraceBatchData)
}

var (
	_ Reporter = (*WriterReporter)(nil)
	_ Reporter = (*LoggerReporter)(nil)
)

// WriterReporter writes indented JSON traces to Writer. If Writer is nil,
// os.Stdout is used. Safe for concurrent use.
type WriterReporter struct {
	Writer io.Writer
	mu     sync.Mutex
}

// NewWriterReporter returns a [*WriterReporter] writing indented JSON to w.
// When w is nil, os.Stdout is used.
func NewWriterReporter(w io.Writer) *WriterReporter {
	return &WriterReporter{Writer: w}
}

// Report implements [Reporter].
func (r *WriterReporter) Report(_ context.Context, trace *TraceQueryData) {
	r.encode(trace)
}

// ReportBatch implements [Reporter].
func (r *WriterReporter) ReportBatch(_ context.Context, trace *TraceBatchData) {
	r.encode(trace)
}

func (r *WriterReporter) encode(v any) {
	r.mu.Lock()
	defer r.mu.Unlock()

	w := r.Writer
	if w == nil {
		w = os.Stdout
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

// LoggerReporterOption configures a [LoggerReporter].
type LoggerReporterOption func(*loggerConfig)

type loggerConfig struct {
	logger            *slog.Logger
	loggerFromContext func(ctx context.Context) *slog.Logger
	level             slog.Level
	message           string
}

var defaultLoggerConfig = newLoggerConfig()

func newLoggerConfig(opts ...LoggerReporterOption) *loggerConfig {
	cfg := &loggerConfig{
		level:   slog.LevelInfo,
		message: "pgxprof.query",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	return cfg
}

// WithLogger sets the base [*slog.Logger] used by [LoggerReporter]. When nil or
// unset, [slog.Default] is resolved dynamically on each call.
func WithLogger(logger *slog.Logger) LoggerReporterOption {
	return func(c *loggerConfig) {
		c.logger = logger
	}
}

// WithLoggerFromContext sets a hook to resolve a per-call [*slog.Logger] from
// ctx. If unset or if fn returns nil, the logger set via [WithLogger] (or
// [slog.Default]) is used.
func WithLoggerFromContext(fn func(ctx context.Context) *slog.Logger) LoggerReporterOption {
	return func(c *loggerConfig) {
		c.loggerFromContext = fn
	}
}

// WithLevel sets the [slog.Level] used for emitted profiling records (default
// [slog.LevelInfo]).
func WithLevel(level slog.Level) LoggerReporterOption {
	return func(c *loggerConfig) {
		c.level = level
	}
}

// WithMessage sets the log message emitted by [LoggerReporter] (default
// "pgxprof.query"). Empty strings are ignored.
func WithMessage(msg string) LoggerReporterOption {
	return func(c *loggerConfig) {
		if msg != "" {
			c.message = msg
		}
	}
}

// LoggerReporter emits traces through an [*slog.Logger]. Create instances with
// [NewLoggerReporter]. A zero-value LoggerReporter logs at [slog.LevelInfo]
// through [slog.Default].
type LoggerReporter struct {
	config *loggerConfig
}

// NewLoggerReporter constructs a [*LoggerReporter] configured with opts.
func NewLoggerReporter(opts ...LoggerReporterOption) *LoggerReporter {
	return &LoggerReporter{config: newLoggerConfig(opts...)}
}

func (r *LoggerReporter) cfg() *loggerConfig {
	if r == nil || r.config == nil {
		return defaultLoggerConfig
	}
	return r.config
}

// Report implements [Reporter].
func (r *LoggerReporter) Report(ctx context.Context, trace *TraceQueryData) {
	if trace == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cfg := r.cfg()
	attrs := make([]slog.Attr, 0, 4)
	if trace.Name != "" {
		attrs = append(attrs, slog.String("name", trace.Name))
	}
	attrs = append(attrs, slog.String("query", trace.Query))
	if len(trace.Args) > 0 {
		attrs = append(attrs, slog.Any("args", trace.Args))
	}
	attrs = append(attrs, slog.Any("traces", trace.Traces))
	r.resolveLogger(ctx).LogAttrs(ctx, cfg.level, cfg.message, attrs...)
}

// ReportBatch implements [Reporter].
func (r *LoggerReporter) ReportBatch(ctx context.Context, trace *TraceBatchData) {
	if trace == nil {
		return
	}
	for _, q := range trace.Queries {
		r.Report(ctx, q)
	}
}

func (r *LoggerReporter) resolveLogger(ctx context.Context) *slog.Logger {
	cfg := r.cfg()
	if cfg.loggerFromContext != nil {
		if l := cfg.loggerFromContext(ctx); l != nil {
			return l
		}
	}
	if cfg.logger != nil {
		return cfg.logger
	}
	return slog.Default()
}
