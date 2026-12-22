// Package benchtime times one Dispatch statement against another on the seeded measurement
// database that DISPATCH_BENCH_DATABASE_URL names, and binds the rows those statements read.
//
// It is INFRA-325's protocol 1, the committed harness: a named pair of statement texts - a
// before text and an after text - whose difference is SQL text alone, run alternately on one
// connection, each run's time read as planning plus execution from the EXPLAIN output's own two
// lines, the median of runs 2 to 12 reported, both plans printed, and the pair failed when the
// after text's median is not below the before text's (Pair). The details are the measurement: one
// connection for the whole pair, so the cold cache is paid once and by both sides; alternating
// runs, so a drift in the machine moves both sides together; the first run discarded, so a cache
// fill is not counted and eleven readings decide the median; and the plan printed beside the
// number, because a time alone does not say why a statement costs what it costs.
//
// A side of a pair can be a series: the several statements a read sends in turn, each run of
// them explaining each statement in turn in the run's one transaction, the run's time the sum of
// their planning and execution times and its plan every statement's plan, in order. PairSeries
// is Pair with a series for its after side, for a read that sends several statements where the
// before text was one, and it keeps every rule of Pair. PairWithin is a pair of two series that
// fails when the after median is above the before median times 1.10 plus 0.505 ms rather than
// when it is not below it: it is the pair of a statement whose change keys its reads rather than
// making it faster, where a slower after text is a regression and a faster one is not required.
//
// A before text is the text the caller measures against, which each package holds as its
// equality oracle and reads from there rather than copying it again. For every pair of api and
// docs and for refs' two backlink counts, it is the text the release before migration
// 20261101182419 ran, except that api's readings named "over main's document arm" take this
// release's statement with that release's document arm in its place, and that the newest event
// under each priority (api) and the agents' answers read (sessionanswers) take the text main sent
// at the commit each oracle names.
//
// Report is that same two-sided reading with no bound, for a statement whose gain is real but
// smaller than the run-to-run spread of the parts it shares a statement with: the gate then
// belongs on the piece whose text differs, and the pair over that piece is what fails.
//
// PairBuffers is a pair's other gate, for a statement whose claim is fewer buffer reads: it reads
// each side's shared buffers at its top plan node, under the plan made for its values and under
// the generic plan a prepared statement settles on (topBuffers), logs every count with its plan,
// and fails where the after text does not read fewer under each plan. ReportBuffers is the same
// reading with no bound, for a candidate text beside a before side already read, and
// AfterBuffers reads and logs one statement's alone. ReportCachedPlans runs each side as a
// prepared statement seven times under the session's own plan_cache_mode and logs which plan each
// execution ran, with its buffers, and its whole plan from the sixth on, when Postgres may run
// its cached generic plan; it bounds nothing.
//
// A statement whose gain needs a table a migration of this release adds has no such pair: no
// one schema holds both sides of it. Before and After measure one side of such a statement
// alone, each line naming the side it read, the after side on this release's schema and the
// before side on a database migrated from the release before it, which holds none of this
// release's migrations, 20261101182419 to 20261101182522; that is protocol 2. A statement whose
// gain needs an index of this release has a pair all the same: its before side's Setup drops that
// index, or puts back the release before's index it replaced, in the measuring transaction, which
// explain rolls back, so one database holds both sides and the two differ by that setup rather
// than by their text alone.
// AfterSeries measures a series alone and bounds nothing, as After does, for a read's new work
// that no before text did and so has nothing to be measured against. AfterOnce measures one
// statement as After does in one run rather than a median, for an update so large that twelve
// runs would not measure one.
//
// The timing lane is the package's other gate: a service level the product promises about time
// that no database statement carries, read on the machine's clock. Timing skips a row unless
// DISPATCH_BENCH_TIMING (TimingEnv) is set, which CI never sets, and TimedRow runs a suite row's
// twin in that lane, where the row's readings of the clock are held to their figures; the row
// every run makes holds them to none (Lane).
//
// It is an ordinary package rather than a _test.go file because all four statement-owning
// packages (api, refs, docs and sessionanswers) run it and Go cannot share test-only code across
// packages, which is why store/storetest is one too. CI never runs a measurement: every entry
// point skips while DISPATCH_BENCH_DATABASE_URL is unset, the gate api/search_bench_test.go and
// api/related_recall_test.go already use.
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

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// DatabaseURLEnv names the seeded measurement database (cmd/dispatch-seed). It is deliberately
// not DISPATCH_TEST_DATABASE_URL: a measurement must never run against the cluster the Go suites
// template their databases from, whose durability is off and whose cache is 128 MB.
const DatabaseURLEnv = "DISPATCH_BENCH_DATABASE_URL"

// TimingEnv opens the lane to a service level the product promises about time that no database
// statement carries: a body read within a second of processor time, a standby taking over within
// its bound. A suite row that once held such a bound keeps its correctness assertion and holds no
// clock; the bound itself is a row of its own, gated by Timing, which a person runs on a quiet
// machine and CI never does, since a reading of a shared runner's clock is the runner's load as
// much as the product's work.
const TimingEnv = "DISPATCH_BENCH_TIMING"

// Timing skips t unless value, what TimingEnv names, is set. As with Open, the caller reads the
// variable and passes it in (os.Getenv(benchtime.TimingEnv)), since a non-test file of
// internal/dispatch may not read the process environment, and the gate's sentence stays here.
func Timing(t testing.TB, value string) {
	t.Helper()
	if value == "" {
		t.Skip(TimingEnv + " is unset: a service level's time is read on a quiet machine, never in CI")
	}
}

// Lane says whether a suite row holds its readings of the machine's clock to the figures the
// product promises. Such a reading is the runner's load as much as the product's work, so only the
// row's twin in the timing lane holds them (OnTheClock, through TimedRow), which CI never runs; the
// row every run makes runs the same scene and holds what it proves without a clock (EveryRun). A
// row that holds such a figure takes the lane as a parameter of the scene its two rows share.
type Lane bool

const (
	// EveryRun is the row every run of the suite makes: it holds no reading of the clock to a
	// figure.
	EveryRun Lane = false
	// OnTheClock is the row's twin in the timing lane: it holds its readings of the clock to
	// their figures.
	OnTheClock Lane = true
)

// TimedRow runs row as its twin in the timing lane: skipped unless value, what TimingEnv names,
// is set (Timing), and then holding the row's readings of the clock to their figures
// (OnTheClock). As with Timing, the caller reads the variable and passes it in
// (os.Getenv(benchtime.TimingEnv)).
func TimedRow(t *testing.T, value string, row func(*testing.T, Lane)) {
	t.Helper()
	Timing(t, value)
	row(t, OnTheClock)
}

const (
	// runs is how many times each side of a pair is explained, and discarded how many of those
	// the median leaves out: runs 2 to 12, eleven readings, the first paying whatever of the
	// statement's pages the cache did not hold.
	runs      = 12
	discarded = 1

	// withinSpread is PairWithin's absolute term (withinBound): the spread of one loader
	// statement against itself at the list sizes its pairs bind, the largest below 25 ms read at
	// --scale 1 with jit off, the block loader at 256 ids reading 3.871 against 3.366 ms. The
	// tenth withinBound adds besides covers the larger statements, whose spread grows with them.
	withinSpread = 505 * time.Microsecond
)

// Statement is one statement text with the arguments one call binds to it. The two sides of a
// pair take their own arguments, since a before text and an after text need not have the same
// parameter list: the listing's paged text takes a limit and an offset the text it replaced did
// not.
type Statement struct {
	SQL  string
	Args []any
	// Setup are the statements the caller runs in the measuring transaction before the EXPLAIN,
	// which explain rolls back at the end of the run, so nothing a setup changes outlasts it:
	// `set local` settings, or a change of an index for the one read. The related-item check's
	// meaning query raises hnsw.ef_search to 400 for its own transaction, and a measurement under
	// pgvector's default 40 would be of a statement production never runs; the before side of a
	// read whose gain needs an index of this release drops that index, or puts back the one the
	// release before read through.
	Setup []string
}

// Runner holds the one connection every measurement of a run shares and the subjects it bound.
// One connection is what makes a pair a comparison rather than two numbers: both sides see the
// same session settings, the same backend and the same local buffers, and whichever side runs
// first pays for the pages the other then finds cached.
type Runner struct {
	conn     *pgx.Conn
	subjects Subjects
}

func (r *Runner) forTest(t *testing.T) *Measurement {
	return &Measurement{runner: r, ctx: context.Background(), logf: t.Logf}
}

// Open connects to the measurement database, records the server settings every number is read
// beside, and binds the subjects. databaseURL is what DatabaseURLEnv names, read by the caller:
// a non-test file of internal/dispatch may not read the process environment, which
// internal/textcheck's TestNoReaderBypassesTheSettingsTable holds, so each _test.go caller passes
// os.Getenv(benchtime.DatabaseURLEnv) in. The gate itself stays here: an empty URL skips t,
// which is how CI never runs a measurement, and the four callers share that one sentence rather
// than each keeping a copy of it.
func Open(t *testing.T, databaseURL string) *Runner {
	t.Helper()
	if databaseURL == "" {
		t.Skip(DatabaseURLEnv + " must name the seeded measurement database (cmd/dispatch-seed); CI leaves it unset")
	}
	m, err := openMeasurement(context.Background(), databaseURL, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m.runner
}

// OpenStore opens a pool on the measurement database, for the work the one connection a Runner
// shares does not serve: a reader that reads through a store, and work that runs transactions of
// its own. databaseURL is what DatabaseURLEnv names, read by the caller as for Open, and a caller
// opens the pool after Open, which skips t where the URL is empty. The pool is closed when t ends.
func OpenStore(t *testing.T, databaseURL string) *store.Store {
	t.Helper()
	database, err := store.Open(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("open the measurement database: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	return database
}

// Subjects are the rows the statements read.
func (r *Runner) Subjects() Subjects { return r.subjects }

// Conn is the measurement connection, for a subject a single package reads and no other does:
// the mark ids of a document, the ask ids of an issue. A caller writes no row with it, and may
// change an index on it only inside a transaction it rolls back: an index change that committed
// would outlast the run and change the plan of every statement measured after it.
func (r *Runner) Conn() *pgx.Conn { return r.conn }

// beforeSide and afterSide name the two sides of a pair in every line this package logs and in
// the error a pair fails with, which points a reader back at those lines by name. They are
// written once here so the two always read the same.
const (
	beforeSide = "the before text"
	afterSide  = "the after text"
)

// Pair measures a statement's before text against its after text under protocol 1 and fails when
// the after text's median is not below the before text's. Each pair is a subtest of its own, so a
// pair that does not improve names itself and leaves the rest of the run to report their own
// numbers.
func (r *Runner) Pair(t *testing.T, name string, before, after Statement) {
	t.Helper()
	r.pair(t, name, []Statement{before}, []Statement{after}, requireBelow)
}

// PairSeries is Pair with a series for its after side, for a read that sends several statements
// where the before text was one: each run of the after side explains each of them in turn in one
// transaction, and its time is the sum of theirs. It keeps every rule of Pair, and the after
// side's line holds every plan of its median run.
func (r *Runner) PairSeries(t *testing.T, name string, before Statement, after []Statement) {
	t.Helper()
	r.pair(t, name, []Statement{before}, after, requireBelow)
}

// PairWithin measures two series as PairSeries measures its after side, and fails when the after
// median is above the before median times 1.10 plus 0.505 ms (withinBound) rather than when it is
// not below it. It is the pair of a statement whose change keys its reads rather than making it
// faster, where a slower after text is a regression and a faster one is not required.
func (r *Runner) PairWithin(t *testing.T, name string, before, after []Statement) {
	t.Helper()
	r.pair(t, name, before, after, requireWithin)
}

// rule is what a pair holds its after median to, against its before median, failing t naming
// the pair when the after median breaks it.
type rule func(t *testing.T, name string, before, after time.Duration)

// pair measures the two sides as one subtest named name and holds their medians to holds.
func (r *Runner) pair(t *testing.T, name string, before, after []Statement, holds rule) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		beforeMedian, afterMedian, err := r.forTest(t).bothSides(name, before, after)
		if err != nil {
			t.Fatal(err)
		}
		holds(t, name, beforeMedian.took, afterMedian.took)
	})
}

// requireBelow is the rule of Pair and PairSeries: the after median below the before median.
func requireBelow(t *testing.T, name string, before, after time.Duration) {
	t.Helper()
	if err := below(name, before, after); err != nil {
		t.Error(err)
	}
}

// requireWithin is the rule of PairWithin: the after median at most withinBound of the before
// median.
func requireWithin(t *testing.T, name string, before, after time.Duration) {
	t.Helper()
	if err := within(name, before, after); err != nil {
		t.Error(err)
	}
}

// withinBound is the most PairWithin lets an after median read against before, the before
// median: before times 1.10, plus withinSpread.
func withinBound(before time.Duration) time.Duration {
	return before + before/10 + withinSpread
}

// plansLogged points the reader of a failed pair at the two lines its plans were logged in, by
// the name each carries.
func plansLogged(name string) string {
	return fmt.Sprintf("both plans are logged above this line, under %q and %q",
		name+": "+beforeSide, name+": "+afterSide)
}

// Report measures the same two sides as Pair and bounds neither, for a statement whose gain is
// real but smaller than the run-to-run spread of the parts it shares a statement with: the gate
// belongs on the piece that differs, and the two end-to-end numbers are still what a reader of
// that gate asks for next.
func (r *Runner) Report(t *testing.T, name string, before, after Statement) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		if err := r.forTest(t).Report(name, before, after); err != nil {
			t.Fatal(err)
		}
	})
}

// Before and After measure one side of a statement whose two sides no one schema holds, because
// its gain needs a table a migration of this release adds: the after text runs only on this
// release's schema and the before text only on a database migrated from the release before it.
// A gain that needs an index alone is a pair, whose before side's Setup drops that index, or puts
// back the one the release before read through (Statement.Setup). Neither sets a bound, since the
// two readings come from two runs and putting them together is the caller's; each names the side
// it measured, so neither can be read as the other's.
func (r *Runner) Before(t *testing.T, name string, before Statement) {
	t.Helper()
	r.oneSide(t, name, beforeSide, []Statement{before})
}

func (r *Runner) After(t *testing.T, name string, after Statement) {
	t.Helper()
	r.oneSide(t, name, afterSide, []Statement{after})
}

// AfterSeries measures a series alone as After measures one statement, and bounds nothing: it is
// for a read's new work that no before text did, so nothing is there to measure it against. Its
// line holds every plan of its median run.
func (r *Runner) AfterSeries(t *testing.T, name string, after []Statement) {
	t.Helper()
	r.oneSide(t, name, afterSide, after)
}

// AfterOnce measures after as After does, in one run rather than the median of runs 2 to 12, for
// a statement so large that twelve runs would not measure one: each rolled-back run of an update
// leaves a dead row version of every row it set, so a later run reads a larger table.
func (r *Runner) AfterOnce(t *testing.T, name string, after Statement) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		if err := r.forTest(t).AfterOnce(name, after); err != nil {
			t.Fatal(err)
		}
	})
}

func (r *Runner) oneSide(t *testing.T, name, side string, series []Statement) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		if err := r.forTest(t).oneSide(name, side, series, runs); err != nil {
			t.Fatal(err)
		}
	})
}

// logSide is the one line every measurement is reported in, so that a reading can never reach a
// log without the side it was read from, nor without the runs it was read over. made is how many
// runs the measurement made: a reading of one run is that run's, and its line says one run and its
// plan; a reading of more is their median with the first discarded of them left out (median), and
// its line names the runs that median was taken over and its median run's plan.
func logSide(logf func(string, ...any), name, side string, taken reading, made int) {
	runsRead, plan := fmt.Sprintf("median of runs %d to %d", discarded+1, made), "its median run's plan"
	if made == 1 {
		runsRead, plan = "one run", "its plan"
	}
	logf("%s: %s, planning plus execution %v (%s), %s:\n%s", name, side, taken.took, runsRead, plan, taken.plan)
}

// reading is one run of a side under EXPLAIN (ANALYZE, BUFFERS): planning plus execution as that
// run's own output reports them, summed over its statements, and the plan text it reported them
// in.
type reading struct {
	took time.Duration
	plan string
}

// explain runs one run of a side: each statement of series in turn under EXPLAIN (ANALYZE,
// BUFFERS), after its own Setup, inside one transaction it rolls back, as a read that sends
// several statements sends them in one transaction. The rollback is what lets the anchor reads
// be measured at all: two of them end in `for share`, and the row locks an analysed run takes
// are held until the transaction ends.
func (r *Runner) explain(ctx context.Context, side string, series []Statement) (reading, error) {
	tx, err := r.conn.Begin(ctx)
	if err != nil {
		return reading{}, fmt.Errorf("begin a measurement of %s: %w", side, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	plans := make([]string, 0, len(series))
	for index, statement := range series {
		measured := side
		if len(series) > 1 {
			measured += ", " + statementPlace(index, len(series))
		}
		for _, setting := range statement.Setup {
			if _, err := tx.Exec(ctx, setting); err != nil {
				return reading{}, fmt.Errorf("%s before a measurement of %s: %w", setting, measured, err)
			}
		}
		rows, err := tx.Query(ctx, "explain (analyze, buffers) "+statement.SQL, statement.Args...)
		if err != nil {
			return reading{}, fmt.Errorf("explain %s: %w", measured, err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return reading{}, fmt.Errorf("read the plan of %s: %w", measured, err)
		}
		plans = append(plans, strings.Join(lines, "\n"))
	}
	if err := tx.Rollback(ctx); err != nil {
		return reading{}, fmt.Errorf("roll back a measurement of %s: %w", side, err)
	}
	taken, err := runReading(plans)
	if err != nil {
		return reading{}, fmt.Errorf("%s: %w", side, err)
	}
	return taken, nil
}

// runReading is the reading of one run from the plans of its statements, in the order it sent
// them: its time the sum of each plan's planning plus execution, and its plan text every plan
// in turn. A run of several statements writes each plan under a line naming the statement's
// place in the run and its own time, so the median run's line says which statement cost what; a
// run of one writes its plan alone.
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

// statementPlace names the statement at index of a run of count statements.
func statementPlace(index, count int) string {
	return fmt.Sprintf("statement %d of %d", index+1, count)
}

// planningLine and executionLine read the two times EXPLAIN (ANALYZE) reports in its own output.
// The time of record is their sum: a statement whose plan costs more than it saves is no faster,
// and the issue list's paged text is planned on every call.
var (
	planningLine  = regexp.MustCompile(`(?m)^\s*Planning Time: ([0-9.]+) ms\s*$`)
	executionLine = regexp.MustCompile(`(?m)^\s*Execution Time: ([0-9.]+) ms\s*$`)
)

// planTime is a plan's planning plus execution time. A plan missing either line is an error
// rather than a zero: a missing time would read as the fastest run there is and would win every
// median it is in.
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

// median is the middle reading of an odd number of them, the whole reading and not its time
// alone, so the plan printed beside a number is the run that gave that number.
func median(readings []reading) reading {
	sorted := slices.Clone(readings)
	slices.SortFunc(sorted, func(a, b reading) int { return cmp.Compare(a.took, b.took) })
	return sorted[len(sorted)/2]
}

// settingsRecorded are the server settings every measurement is recorded beside: the plan asks
// for the measurement cluster's durability and memory with each number, and a plan read under
// another shared_buffers or another effective_cache_size is a different measurement.
var settingsRecorded = []string{
	"server_version", "shared_buffers", "work_mem", "maintenance_work_mem", "effective_cache_size",
	"fsync", "synchronous_commit", "full_page_writes", "random_page_cost", "jit",
	"max_parallel_workers_per_gather",
}

func (r *Runner) logSettings(ctx context.Context, logf func(string, ...any)) error {
	rows, err := r.conn.Query(ctx,
		`select name, setting, coalesce(unit, '') from pg_settings where name = any($1) order by name`,
		settingsRecorded)
	if err != nil {
		return fmt.Errorf("read the server settings: %w", err)
	}
	settings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var name, setting, unit string
		if err := row.Scan(&name, &setting, &unit); err != nil {
			return "", err
		}
		return name + "=" + setting + unit, nil
	})
	if err != nil {
		return fmt.Errorf("read the server settings: %w", err)
	}
	logf("measurement cluster: %s", strings.Join(settings, " "))
	return nil
}
