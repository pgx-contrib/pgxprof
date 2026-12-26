package pgxprof

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// QueryOptions controls the EXPLAIN command applied to a profiled query.
type QueryOptions struct {
	// Explain wraps the query in EXPLAIN. When false, the query is not profiled.
	Explain bool
	// Analyze adds the ANALYZE clause, which executes the query to collect
	// runtime statistics. ANALYZE is ignored when Explain is false.
	Analyze bool
	// Verbose adds the VERBOSE clause.
	Verbose bool
	// Costs adds the COSTS clause.
	Costs bool
	// Settings adds the SETTINGS clause.
	Settings bool
	// Buffers adds the BUFFERS clause.
	Buffers bool
	// WAL adds the WAL clause.
	WAL bool
	// Timing adds the TIMING clause.
	Timing bool
}

// String returns the EXPLAIN prefix for the given options, or "" when
// Explain is false.
func (x *QueryOptions) String() string {
	if x == nil || !x.Explain {
		return ""
	}

	opts := make([]string, 0, 8)
	if x.Analyze {
		opts = append(opts, "ANALYZE")
	}
	if x.Verbose {
		opts = append(opts, "VERBOSE")
	}
	if x.Costs {
		opts = append(opts, "COSTS")
	}
	if x.Settings {
		opts = append(opts, "SETTINGS")
	}
	if x.Buffers {
		opts = append(opts, "BUFFERS")
	}
	if x.WAL {
		opts = append(opts, "WAL")
	}
	if x.Timing {
		opts = append(opts, "TIMING")
	}
	opts = append(opts, "FORMAT JSON")

	return "EXPLAIN (" + strings.Join(opts, ", ") + ")"
}

var (
	explainPattern = regexp.MustCompile(`(?i)@explain\s+(\S+)`)
	analyzePattern = regexp.MustCompile(`(?i)@analyze\s+(\S+)`)
)

func parseQueryDirectives(query string) (explain *bool, analyze *bool, err error) {
	comments := extractComments(query)
	if comments == "" {
		return nil, nil, nil
	}

	if m := explainPattern.FindStringSubmatch(comments); m != nil {
		v, err := strconv.ParseBool(m[1])
		if err != nil {
			return nil, nil, fmt.Errorf("invalid @explain value %q: %w", m[1], err)
		}
		explain = &v
	}

	if m := analyzePattern.FindStringSubmatch(comments); m != nil {
		v, err := strconv.ParseBool(m[1])
		if err != nil {
			return nil, nil, fmt.Errorf("invalid @analyze value %q: %w", m[1], err)
		}
		analyze = &v
	}

	return explain, analyze, nil
}

// ParseQueryOptions extracts `@explain`/`@analyze` directives from SQL comments
// in the query text (case-insensitive). It returns (nil, nil) when no
// directives are present, and an error only when a directive has a malformed
// value.
func ParseQueryOptions(query string) (*QueryOptions, error) {
	explain, analyze, err := parseQueryDirectives(query)
	if err != nil || (explain == nil && analyze == nil) {
		return nil, err
	}

	opts := &QueryOptions{}
	if explain != nil {
		opts.Explain = *explain
	}
	if analyze != nil {
		opts.Analyze = *analyze
	}
	return opts, nil
}

// QueryPlan is a node in the PostgreSQL EXPLAIN output tree.
type QueryPlan struct {
	Alias               string       `json:"Alias,omitempty"`
	RelationName        string       `json:"Relation Name,omitempty"`
	NodeType            string       `json:"Node Type,omitempty"`
	JoinType            string       `json:"Join Type,omitempty"`
	IndexName           string       `json:"Index Name,omitempty"`
	IndexCond           string       `json:"Index Cond,omitempty"`
	Filter              string       `json:"Filter,omitempty"`
	HashCond            string       `json:"Hash Cond,omitempty"`
	Plans               []*QueryPlan `json:"Plans,omitempty"`
	ActualStartupTime   float64      `json:"Actual Startup Time,omitempty"`
	ActualLoops         int64        `json:"Actual Loops,omitempty"`
	ActualTotalTime     float64      `json:"Actual Total Time,omitempty"`
	PlanRows            int64        `json:"Plan Rows,omitempty"`
	PlanWidth           int          `json:"Plan Width,omitempty"`
	ActualRows          int64        `json:"Actual Rows,omitempty"`
	StartupCost         float64      `json:"Startup Cost,omitempty"`
	TotalCost           float64      `json:"Total Cost,omitempty"`
	AsyncCapable        bool         `json:"Async Capable,omitempty"`
	ParallelAware       bool         `json:"Parallel Aware,omitempty"`
	SharedHitBlocks     int64        `json:"Shared Hit Blocks,omitempty"`
	SharedReadBlocks    int64        `json:"Shared Read Blocks,omitempty"`
	SharedDirtiedBlocks int64        `json:"Shared Dirtied Blocks,omitempty"`
	SharedWrittenBlocks int64        `json:"Shared Written Blocks,omitempty"`
	LocalHitBlocks      int64        `json:"Local Hit Blocks,omitempty"`
	LocalReadBlocks     int64        `json:"Local Read Blocks,omitempty"`
	LocalDirtiedBlocks  int64        `json:"Local Dirtied Blocks,omitempty"`
	LocalWrittenBlocks  int64        `json:"Local Written Blocks,omitempty"`
	TempReadBlocks      int64        `json:"Temp Read Blocks,omitempty"`
	TempWrittenBlocks   int64        `json:"Temp Written Blocks,omitempty"`
}

// QueryTrace is a single EXPLAIN result for a query. PostgreSQL returns an
// array of these; most queries produce one entry.
type QueryTrace struct {
	Plan          *QueryPlan `json:"Plan"`
	PlanningTime  float64    `json:"Planning Time"`
	ExecutionTime float64    `json:"Execution Time"`
}
