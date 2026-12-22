package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Explain is what explain writes: each EXPLAIN ANALYZE of the repair step's query over the record
// (its execution time and, of the last, the whole plan), the query's own executions by Dispatch as
// pg_stat_statements counted them, and the plan's pass rule (plan line 791: under 100 ms).
type Explain struct {
	At         time.Time       `json:"at"`
	Runs       []float64       `json:"execution_ms"`
	MaxMillis  float64         `json:"max_ms"`
	Pass       bool            `json:"pass_under_100ms"`
	Plan       json.RawMessage `json:"plan,omitempty"`
	Statements *StatementStats `json:"dispatch_executions,omitempty"`
	Unknown    string          `json:"dispatch_executions_unknown,omitempty"`
	// GaveUp times the gave-up gap's query of one seeded head (record.go readGaveUp), which every
	// read of a head runs, nil where no head could be read.
	GaveUp        *QueryTiming `json:"gave_up_gap_query,omitempty"`
	GaveUpUnknown string       `json:"gave_up_gap_query_unknown,omitempty"`
}

// QueryTiming is one query's EXPLAIN ANALYZE times over the record, and the head it ran for.
type QueryTiming struct {
	Head      string          `json:"head"`
	Runs      []float64       `json:"execution_ms"`
	MaxMillis float64         `json:"max_ms"`
	Pass      bool            `json:"pass_under_100ms"`
	Plan      json.RawMessage `json:"plan,omitempty"`
}

// StatementStats are pg_stat_statements' counts of the step query's executions by Dispatch.
type StatementStats struct {
	Calls      int64   `json:"calls"`
	MeanMillis float64 `json:"mean_ms"`
	MaxMillis  float64 `json:"max_ms"`
}

// stepQueryPrefix is how the step's query begins (repair.go dueNeeds), by which pg_stat_statements'
// text is matched.
const stepQueryPrefix = "select kind, object_id, object_name, repo, head_sha, suite_id, attempt, need,"

// explainCmd runs EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) of the step's query -runs times with the
// database's now as the cutoff and the clock, and reads pg_stat_statements for Dispatch's own
// executions of it, and writes the result to -out.
func explainCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("explain", flag.ContinueOnError)
	database := fs.String("database", "", "Dispatch's database URL")
	source := fs.String("repair-source", "", "internal/dispatch/cievents/repair.go")
	recordSource := fs.String("record-source", "", "internal/dispatch/cievents/record.go, whose readGaveUp query every read of a head runs")
	out := fs.String("out", "", "the JSON file to write")
	runs := fs.Int("runs", 5, "how many times to run EXPLAIN ANALYZE")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *database == "" || *source == "" || *out == "" || *runs < 1 {
		return errors.New("explain needs -database, -repair-source, -out and -runs of 1 or more")
	}
	query, err := stepQuery(*source)
	if err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, *database)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	var now time.Time
	if err := conn.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		return err
	}
	result := Explain{At: now.UTC()}
	for range *runs {
		var plan []byte
		if err := conn.QueryRow(ctx, "explain (analyze, buffers, format json) "+query, stepArgs(query, now, now)...).Scan(&plan); err != nil {
			return fmt.Errorf("explain the step's query: %w", err)
		}
		var parsed []struct {
			ExecutionTime float64 `json:"Execution Time"`
		}
		if err := json.Unmarshal(plan, &parsed); err != nil || len(parsed) != 1 {
			return fmt.Errorf("read the plan: %v (%d plans)", err, len(parsed))
		}
		result.Runs = append(result.Runs, parsed[0].ExecutionTime)
		result.Plan = plan
	}
	result.MaxMillis = slices.Max(result.Runs)
	result.Pass = result.MaxMillis < 100
	var stats StatementStats
	err = conn.QueryRow(ctx, `select coalesce(sum(calls), 0)::bigint, coalesce(avg(mean_exec_time), 0), coalesce(max(max_exec_time), 0)
		from pg_stat_statements where query like $1 || '%'`, stepQueryPrefix).Scan(&stats.Calls, &stats.MeanMillis, &stats.MaxMillis)
	switch {
	case err != nil:
		result.Unknown = "pg_stat_statements: " + err.Error()
	case stats.Calls == 0:
		result.Unknown = "pg_stat_statements holds no execution of the step's query"
	default:
		result.Statements = &stats
	}
	if *recordSource == "" {
		result.GaveUpUnknown = "no -record-source: the gave-up gap's query was not timed"
	} else if timing, err := explainGaveUp(ctx, conn, *recordSource, *runs); err != nil {
		result.GaveUpUnknown = err.Error()
	} else {
		result.GaveUp = timing
	}
	fmt.Printf("explain: %d runs, max %.1f ms, pass %t; gave-up gap query %s\n",
		len(result.Runs), result.MaxMillis, result.Pass, gaveUpLine(result))
	return writeJSON(*out, result)
}

// gaveUpLine says what the gave-up gap's query read, for the command's own line.
func gaveUpLine(e Explain) string {
	if e.GaveUp == nil {
		return e.GaveUpUnknown
	}
	return fmt.Sprintf("max %.1f ms, pass %t", e.GaveUp.MaxMillis, e.GaveUp.Pass)
}

// explainGaveUp times the gave-up gap's query of one seeded askable head, runs times.
func explainGaveUp(ctx context.Context, conn *pgx.Conn, recordSource string, runs int) (*QueryTiming, error) {
	query, err := gaveUpQuery(recordSource)
	if err != nil {
		return nil, err
	}
	var repo, sha string
	if err := conn.QueryRow(ctx, `select repo, head_sha from pull_request_heads limit 1`).Scan(&repo, &sha); err != nil {
		return nil, fmt.Errorf("read a head to time the gave-up gap's query for: %w", err)
	}
	timing := &QueryTiming{Head: repo + " at " + sha}
	for range runs {
		var plan []byte
		if err := conn.QueryRow(ctx, "explain (analyze, buffers, format json) "+query, repo, sha).Scan(&plan); err != nil {
			return nil, fmt.Errorf("explain the gave-up gap's query: %w", err)
		}
		var parsed []struct {
			ExecutionTime float64 `json:"Execution Time"`
		}
		if err := json.Unmarshal(plan, &parsed); err != nil || len(parsed) != 1 {
			return nil, fmt.Errorf("read the gave-up gap's plan: %v (%d plans)", err, len(parsed))
		}
		timing.Runs = append(timing.Runs, parsed[0].ExecutionTime)
		timing.Plan = plan
	}
	timing.MaxMillis = slices.Max(timing.Runs)
	timing.Pass = timing.MaxMillis < 100
	return timing, nil
}
