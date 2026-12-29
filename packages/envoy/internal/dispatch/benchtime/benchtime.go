package benchtime

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const DatabaseURLEnv = "DISPATCH_BENCH_DATABASE_URL"

const TimingEnv = "DISPATCH_BENCH_TIMING"

func Timing(t testing.TB, value string) {
	t.Helper()
	if value == "" {
		t.Skip(TimingEnv + " is unset: a service level's time is read on a quiet machine, never in CI")
	}
}

type Lane bool

const (
	EveryRun   Lane = false
	OnTheClock Lane = true
)

func TimedRow(t *testing.T, value string, row func(*testing.T, Lane)) {
	t.Helper()
	Timing(t, value)
	row(t, OnTheClock)
}

const (
	runs      = 12
	discarded = 1

	withinSpread = 505 * time.Microsecond
)

type Statement struct {
	SQL   string
	Args  []any
	Setup []string
}

type Runner struct {
	conn     *pgx.Conn
	subjects Subjects
}

func Open(t *testing.T, databaseURL string) *Runner {
	t.Helper()
	if databaseURL == "" {
		t.Skip(DatabaseURLEnv + " must name the seeded measurement database (cmd/dispatch-seed); CI leaves it unset")
	}
	config, err := store.ConnConfig(databaseURL)
	if err != nil {
		t.Fatalf("read %s: %v", DatabaseURLEnv, err)
	}
	config.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	config.RuntimeParams["jit"] = "off"
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect to the measurement database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	runner := &Runner{conn: conn}
	runner.logSettings(t)
	runner.subjects = bindSubjects(t, conn)
	t.Logf("measurement subjects: %s", runner.subjects)
	return runner
}

func OpenStore(t *testing.T, databaseURL string) *store.Store {
	t.Helper()
	database, err := store.Open(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("open the measurement database: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	database.SetLockingDeadlineForTest(pgmigrate.DeadlineForTest(testwait.GiveUpAt(t)))
	return database
}

func (r *Runner) Subjects() Subjects { return r.subjects }

func (r *Runner) Conn() *pgx.Conn { return r.conn }

const (
	beforeSide = "the before text"
	afterSide  = "the after text"
)

func (r *Runner) Pair(t *testing.T, name string, before, after Statement) {
	t.Helper()
	r.pair(t, name, []Statement{before}, []Statement{after}, requireBelow)
}

func (r *Runner) PairSeries(t *testing.T, name string, before Statement, after []Statement) {
	t.Helper()
	r.pair(t, name, []Statement{before}, after, requireBelow)
}

func (r *Runner) PairWithin(t *testing.T, name string, before, after []Statement) {
	t.Helper()
	r.pair(t, name, before, after, requireWithin)
}

type rule func(t *testing.T, name string, before, after time.Duration)

func (r *Runner) pair(t *testing.T, name string, before, after []Statement, holds rule) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		beforeMedian, afterMedian := r.bothSides(t, name, before, after)
		holds(t, name, beforeMedian.took, afterMedian.took)
	})
}

func requireBelow(t *testing.T, name string, before, after time.Duration) {
	t.Helper()
	if after >= before {
		t.Errorf("%s: the after text's median is %v, not below the before text's %v; %s",
			name, after, before, plansLogged(name))
	}
}

func requireWithin(t *testing.T, name string, before, after time.Duration) {
	t.Helper()
	if bound := withinBound(before); after > bound {
		t.Errorf("%s: the after text's median is %v, above %v, the before text's %v times 1.10 plus %v; %s",
			name, after, bound, before, withinSpread, plansLogged(name))
	}
}

func withinBound(before time.Duration) time.Duration {
	return before + before/10 + withinSpread
}

func plansLogged(name string) string {
	return fmt.Sprintf("both plans are logged above this line, under %q and %q",
		name+": "+beforeSide, name+": "+afterSide)
}

func (r *Runner) Report(t *testing.T, name string, before, after Statement) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		r.bothSides(t, name, []Statement{before}, []Statement{after})
	})
}

func (r *Runner) bothSides(t *testing.T, name string, before, after []Statement) (reading, reading) {
	t.Helper()
	requireStatements(t, name, beforeSide, before)
	requireStatements(t, name, afterSide, after)
	beforeRuns := make([]reading, 0, runs)
	afterRuns := make([]reading, 0, runs)
	for range runs {
		beforeRuns = append(beforeRuns, r.explain(t, beforeSide, before))
		afterRuns = append(afterRuns, r.explain(t, afterSide, after))
	}
	beforeMedian := median(beforeRuns[discarded:])
	afterMedian := median(afterRuns[discarded:])
	logSide(t, name, beforeSide, beforeMedian, runs)
	logSide(t, name, afterSide, afterMedian, runs)
	return beforeMedian, afterMedian
}

func (r *Runner) Before(t *testing.T, name string, before Statement) {
	t.Helper()
	r.oneSide(t, name, beforeSide, []Statement{before})
}

func (r *Runner) After(t *testing.T, name string, after Statement) {
	t.Helper()
	r.oneSide(t, name, afterSide, []Statement{after})
}

func (r *Runner) AfterSeries(t *testing.T, name string, after []Statement) {
	t.Helper()
	r.oneSide(t, name, afterSide, after)
}

func (r *Runner) AfterOnce(t *testing.T, name string, after Statement) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		logSide(t, name, afterSide, r.explain(t, afterSide, []Statement{after}), 1)
	})
}

func (r *Runner) oneSide(t *testing.T, name, side string, series []Statement) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		requireStatements(t, name, side, series)
		readings := make([]reading, 0, runs)
		for range runs {
			readings = append(readings, r.explain(t, side, series))
		}
		logSide(t, name, side, median(readings[discarded:]), runs)
	})
}

func requireStatements(t *testing.T, name, side string, series []Statement) {
	t.Helper()
	if len(series) == 0 {
		t.Fatalf("%s: %s is a series of no statement, so there is nothing to measure", name, side)
	}
}

func logSide(t *testing.T, name, side string, taken reading, made int) {
	t.Helper()
	runsRead, plan := fmt.Sprintf("median of runs %d to %d", discarded+1, made), "its median run's plan"
	if made == 1 {
		runsRead, plan = "one run", "its plan"
	}
	t.Logf("%s: %s, planning plus execution %v (%s), %s:\n%s", name, side, taken.took, runsRead, plan, taken.plan)
}

type reading struct {
	took time.Duration
	plan string
}

func (r *Runner) explain(t *testing.T, side string, series []Statement) reading {
	t.Helper()
	ctx := context.Background()
	tx, err := r.conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a measurement of %s: %v", side, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	plans := make([]string, 0, len(series))
	for index, statement := range series {
		measured := side
		if len(series) > 1 {
			measured += ", " + statementPlace(index, len(series))
		}
		for _, setting := range statement.Setup {
			if _, err := tx.Exec(ctx, setting); err != nil {
				t.Fatalf("%s before a measurement of %s: %v", setting, measured, err)
			}
		}
		rows, err := tx.Query(ctx, "explain (analyze, buffers) "+statement.SQL, statement.Args...)
		if err != nil {
			t.Fatalf("explain %s: %v", measured, err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the plan of %s: %v", measured, err)
		}
		plans = append(plans, strings.Join(lines, "\n"))
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back a measurement of %s: %v", side, err)
	}
	taken, err := runReading(plans)
	if err != nil {
		t.Fatalf("%s: %v", side, err)
	}
	return taken
}

func runReading(plans []string) (reading, error) {
	var taken reading
	texts := make([]string, len(plans))
	for index, plan := range plans {
		took, err := planTime(plan)
		if err != nil {
			if len(plans) > 1 {
				err = fmt.Errorf("%s: %w", statementPlace(index, len(plans)), err)
			}
			return reading{}, fmt.Errorf("%w\n%s", err, plan)
		}
		taken.took += took
		texts[index] = plan
		if len(plans) > 1 {
			texts[index] = fmt.Sprintf("%s, planning plus execution %v:\n%s", statementPlace(index, len(plans)), took, plan)
		}
	}
	taken.plan = strings.Join(texts, "\n")
	return taken, nil
}

func statementPlace(index, count int) string {
	return fmt.Sprintf("statement %d of %d", index+1, count)
}

var (
	planningLine  = regexp.MustCompile(`(?m)^\s*Planning Time: ([0-9.]+) ms\s*$`)
	executionLine = regexp.MustCompile(`(?m)^\s*Execution Time: ([0-9.]+) ms\s*$`)
)

func planTime(plan string) (time.Duration, error) {
	var total time.Duration
	for _, line := range []struct {
		what    string
		pattern *regexp.Regexp
	}{{"Planning Time", planningLine}, {"Execution Time", executionLine}} {
		match := line.pattern.FindStringSubmatch(plan)
		if match == nil {
			return 0, fmt.Errorf("the plan carries no %s line", line.what)
		}
		milliseconds, err := strconv.ParseFloat(match[1], 64)
		if err != nil {
			return 0, fmt.Errorf("read the %s line %q: %w", line.what, match[0], err)
		}
		total += time.Duration(milliseconds * float64(time.Millisecond))
	}
	return total, nil
}

func median(readings []reading) reading {
	sorted := slices.Clone(readings)
	slices.SortFunc(sorted, func(a, b reading) int { return cmp.Compare(a.took, b.took) })
	return sorted[len(sorted)/2]
}

var settingsRecorded = []string{
	"server_version", "shared_buffers", "work_mem", "maintenance_work_mem", "effective_cache_size",
	"fsync", "synchronous_commit", "full_page_writes", "random_page_cost", "jit",
	"max_parallel_workers_per_gather",
}

func (r *Runner) logSettings(t *testing.T) {
	t.Helper()
	rows, err := r.conn.Query(context.Background(),
		`select name, setting, coalesce(unit, '') from pg_settings where name = any($1) order by name`,
		settingsRecorded)
	if err != nil {
		t.Fatalf("read the server settings: %v", err)
	}
	settings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var name, setting, unit string
		if err := row.Scan(&name, &setting, &unit); err != nil {
			return "", err
		}
		return name + "=" + setting + unit, nil
	})
	if err != nil {
		t.Fatalf("read the server settings: %v", err)
	}
	t.Logf("measurement cluster: %s", strings.Join(settings, " "))
}
