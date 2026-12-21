package benchtime

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const seventhPlan = "seventh prepared execution (auto)"

// SeventhExecution measures execution seven of each fresh prepared series. A run
// counts as generic only if every statement used its generic plan on execution seven.
func (r *Runner) SeventhExecution(t *testing.T, name string, series []Statement) (time.Duration, int) {
	t.Helper()
	return r.preparedMedian(t, name, seventhPlan, "auto", cachedPlanExecutions, series)
}

// GenericMedian measures the series with PostgreSQL forced to use generic plans.
func (r *Runner) GenericMedian(t *testing.T, name string, series []Statement) time.Duration {
	t.Helper()
	took, _ := r.preparedMedian(t, name, genericPlan, "force_generic_plan", 1, series)
	return took
}

func (r *Runner) preparedMedian(t *testing.T, name, plan, mode string, executions int, series []Statement) (time.Duration, int) {
	t.Helper()
	requireStatements(t, name, plan, series)
	names, prepare := make([]string, len(series)), make([]string, len(series))
	execute := make([]Statement, len(series))
	for i, statement := range series {
		names[i] = fmt.Sprintf("benchtime_series_%d", i)
		place := name + ": " + statementPlace(i, len(series))
		_, literals := PreparedArguments(t, place, statement.Args...)
		// Infer parameter types from SQL, as the extended protocol does on the request pool.
		for j, argument := range statement.Args {
			var oid uint32
			switch argument.(type) {
			case []string:
				oid = pgtype.TextArrayOID
			case []int16:
				oid = pgtype.Int2ArrayOID
			default:
				continue
			}
			// Let an inferred uuid[] (for example in the issue artifacts read)
			// accept the array without an implicit cast from text[].
			text, err := r.conn.TypeMap().Encode(oid, pgtype.TextFormatCode, argument, nil)
			if err != nil {
				t.Fatalf("%s: encode the argument $%d: %v", place, j+1, err)
			}
			if text != nil {
				literals[j] = store.QuoteLiteral(string(text))
			}
		}
		prepare[i] = "prepare " + names[i] + " as " + statement.SQL
		execute[i] = Statement{SQL: "execute " + names[i], Setup: statement.Setup}
		if len(literals) != 0 {
			execute[i].SQL += "(" + strings.Join(literals, ", ") + ")"
		}
	}
	execute[0].Setup = append([]string{"set local plan_cache_mode = " + mode}, execute[0].Setup...)

	var readings [runs]reading
	generic := 0
	for i := range readings {
		taken, allGeneric := r.preparedCycle(t, name+": "+plan, names, prepare, execute, executions)
		if executions == 1 && !allGeneric {
			t.Fatalf("%s: a statement did not use its forced generic plan", name)
		}
		readings[i] = taken
		if i >= discarded && allGeneric {
			generic++
		}
	}
	taken := median(readings[discarded:])
	logSide(t, name, plan, taken, runs)
	if executions > 1 {
		t.Logf("%s: %s used generic plans for the whole series in %d of %d counted runs", name, plan, generic, runs-discarded)
	}
	return taken.took, generic
}

func (r *Runner) preparedCycle(t *testing.T, name string, names, prepare []string, series []Statement, executions int) (reading, bool) {
	t.Helper()
	ctx := t.Context()
	n := 0
	defer func() {
		// Prepared statements outlive the transaction that ran them, even on rollback.
		for _, statement := range names[:n] {
			if _, err := r.conn.Exec(context.Background(), "deallocate "+statement); err != nil {
				t.Errorf("%s: deallocate %s: %v", name, statement, err)
			}
		}
	}()
	var before int64
	plans := make([]string, 0, len(series))
	for execution := 1; execution <= executions; execution++ {
		if execution == executions && executions > 1 {
			before = r.genericUses(t, name, names, executions-1)
		}
		func() {
			tx, err := r.conn.Begin(ctx)
			if err != nil {
				t.Fatalf("%s: begin execution %d: %v", name, execution, err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			for i, statement := range series {
				place := name + ": " + statementPlace(i, len(series))
				for _, setup := range statement.Setup {
					if _, err := tx.Exec(ctx, setup); err != nil {
						t.Fatalf("%s: apply statement settings: %v", place, err)
					}
				}
				if execution == 1 {
					if _, err := tx.Exec(ctx, prepare[i]); err != nil {
						t.Fatalf("%s: prepare: %v", place, err)
					}
					n++
				}
				if execution == executions {
					plans = append(plans, explainText(t, tx, place, statement))
				} else if _, err := tx.Exec(ctx, "explain (analyze, buffers) "+statement.SQL); err != nil {
					t.Fatalf("%s: explain execution %d: %v", place, execution, err)
				}
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("%s: roll back execution %d: %v", name, execution, err)
			}
		}()
	}
	after := r.genericUses(t, name, names, executions)
	taken, err := runReading(plans)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return taken, after-before == int64(len(names))
}

func (r *Runner) genericUses(t *testing.T, name string, names []string, executions int) int64 {
	t.Helper()
	var generic, custom int64
	var count int
	err := r.conn.QueryRow(t.Context(), `select count(*), coalesce(sum(generic_plans), 0)::bigint,
		coalesce(sum(custom_plans), 0)::bigint from pg_prepared_statements where name::text = any($1)`,
		names).Scan(&count, &generic, &custom)
	if err != nil {
		t.Fatalf("%s: read prepared plan counts: %v", name, err)
	}
	if count != len(names) || generic+custom != int64(len(names)*executions) {
		t.Fatalf("%s: after execution %d, PostgreSQL reported %d prepared statements (%d want), %d generic and %d custom executions", name, executions, count, len(names), generic, custom)
	}
	return generic
}
