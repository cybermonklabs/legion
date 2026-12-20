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
		if err := conn.QueryRow(ctx, "explain (analyze, buffers, format json) "+query, stepArgs(now, now)...).Scan(&plan); err != nil {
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
	fmt.Printf("explain: %d runs, max %.1f ms, pass %t\n", len(result.Runs), result.MaxMillis, result.Pass)
	return writeJSON(*out, result)
}
