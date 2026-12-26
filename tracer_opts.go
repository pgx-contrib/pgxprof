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
}

// String returns the EXPLAIN prefix for the given options, or "" when
// Explain is false.
func (x *QueryOptions) String() string {
	if x == nil || !x.Explain {
		return ""
	}

	opts := make([]string, 0, 2)
	if x.Analyze {
		opts = append(opts, "ANALYZE")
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
	Alias             string       `json:"Alias"`
	RelationName      string       `json:"Relation Name"`
	NodeType          string       `json:"Node Type"`
	Plans             []*QueryPlan `json:"Plans"`
	ActualStartupTime float64      `json:"Actual Startup Time"`
	ActualLoops       int          `json:"Actual Loops"`
	ActualTotalTime   float64      `json:"Actual Total Time"`
	PlanRows          int          `json:"Plan Rows"`
	PlanWidth         int          `json:"Plan Width"`
	ActualRows        int          `json:"Actual Rows"`
	StartupCost       float64      `json:"Startup Cost"`
	TotalCost         float64      `json:"Total Cost"`
	AsyncCapable      bool         `json:"Async Capable"`
	ParallelAware     bool         `json:"Parallel Aware"`
}

// QueryTrace is a single EXPLAIN result for a query. PostgreSQL returns an
// array of these; most queries produce one entry.
type QueryTrace struct {
	Plan          *QueryPlan `json:"Plan"`
	PlanningTime  float64    `json:"Planning Time"`
	ExecutionTime float64    `json:"Execution Time"`
}
