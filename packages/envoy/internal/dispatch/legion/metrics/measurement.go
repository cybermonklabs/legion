//go:build testhooks

package metrics

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func measurementCommit(commit string) error {
	if strings.TrimSpace(commit) == "" {
		return errors.New("--commit is required: give the commit this build was made from")
	}
	return nil
}

func measurementLog(out io.Writer) func(string, ...any) {
	return func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) }
}

// The fill logs one message per committed batch and one when the whole fill ends.
const (
	fillBatchMessage    = "dispatch: issue_sessions fill committed a batch"
	fillFinishedMessage = "dispatch: issue_sessions fill finished"
)

// measuredRead is one of the four statements this change rewrites: main's frozen text
// (testdata/main-6fe28d84), the head's text as ReadIssues sends it, and the comparison of what the
// two answer.
type measuredRead struct {
	name string
	// mainFile is the frozen statement, and headSQL is the normalized new statement.
	mainFile, headSQL string
	// mainTakesTypes is whether main's text takes askTurnEventTypes as its $2.
	mainTakesTypes bool
	// answers runs main's text and the head's with their own arguments and answers the rows of
	// main's answer and a description of how the head's differs from it, empty where it does not.
	answers func(ctx context.Context, q rowsQueryer, mainSQL string, mainArgs []any, headSQL string, headArgs []any) (int, string, error)
}

// answerDiff runs main's text and the head's with scan and compares the two lists with differs.
func answerDiff[T comparable](
	ctx context.Context, q rowsQueryer,
	scan func(context.Context, rowsQueryer, string, ...any) ([]T, error),
	differs func(got, want []T) string,
	mainSQL string, mainArgs []any, headSQL string, headArgs []any,
) (int, string, error) {
	want, err := scan(ctx, q, mainSQL, mainArgs...)
	if err != nil {
		return 0, "", err
	}
	got, err := scan(ctx, q, headSQL, headArgs...)
	if err != nil {
		return 0, "", err
	}
	return len(want), differs(got, want), nil
}

// measuredReads are the four measured statements, in the order ReadIssues reads them.
func measuredReads() []measuredRead {
	return []measuredRead{
		{
			name: "readSessionIssues", mainFile: "read_session_issues.sql", headSQL: headReadSessionIssuesSQL,
			answers: func(ctx context.Context, q rowsQueryer, mainSQL string, mainArgs []any, headSQL string, headArgs []any) (int, string, error) {
				return answerDiff(ctx, q, readSessionIssueRows, func(got, want []sessionIssueRow) string {
					return diffMultiset(got, want, compareSessionIssueRow)
				}, mainSQL, mainArgs, headSQL, headArgs)
			},
		},
		{
			name: "readRoleEvents", mainFile: "read_role_events.sql", headSQL: headReadRoleEventsSQL,
			answers: func(ctx context.Context, q rowsQueryer, mainSQL string, mainArgs []any, headSQL string, headArgs []any) (int, string, error) {
				return answerDiff(ctx, q, readRoleEventRows, func(got, want []roleEventRow) string {
					return diffMultiset(got, want, compareRoleEventRow)
				}, mainSQL, mainArgs, headSQL, headArgs)
			},
		},
		{
			name: "readAskTurns", mainFile: "read_ask_turns.sql", headSQL: headReadAskTurnsSQL, mainTakesTypes: true,
			answers: func(ctx context.Context, q rowsQueryer, mainSQL string, mainArgs []any, headSQL string, headArgs []any) (int, string, error) {
				return answerDiff(ctx, q, readAskTurnRows, diffOrderedList[askTurnRow], mainSQL, mainArgs, headSQL, headArgs)
			},
		},
		{
			name: "readStatusMarks", mainFile: "read_status_marks.sql", headSQL: headReadStatusMarksSQL,
			answers: func(ctx context.Context, q rowsQueryer, mainSQL string, mainArgs []any, headSQL string, headArgs []any) (int, string, error) {
				return answerDiff(ctx, q, readStatusMarkRows, diffOrderedList[statusMarkRow], mainSQL, mainArgs, headSQL, headArgs)
			},
		},
	}
}

// measuredPlan is one plan of a reading: its name as the summary table prints it and benchtime's
// reading of it.
type measuredPlan struct {
	name string
	benchtime.PlanBuffers
}

// plansOf names the two plans of a reading in the order benchtime holds them.
func plansOf(buffers benchtime.Buffers) []measuredPlan {
	return []measuredPlan{{"custom", buffers.ForValues}, {"generic", buffers.Generic}}
}

func sharedBufferCounts(buffers benchtime.Buffers) [2]int64 {
	return [2]int64{buffers.ForValues.Shared(), buffers.Generic.Shared()}
}

// logReading prints one plan of one statement as it was measured, with the place, the moment (UTC)
// and the commit, and the whole plan under it.
func logReading(logf func(string, ...any), side, statement, place, commit string, plan measuredPlan) {
	logf("%s: %s, %s plan, at %s: %d shared buffers at the top node (%d hit, %d read), %d rows, execution %.3f ms; place %s, commit %s; its plan:\n%s",
		side, statement, plan.name, time.Now().UTC().Format(time.RFC3339), plan.Shared(), plan.Hit, plan.Read, plan.Rows,
		float64(plan.Execution)/float64(time.Millisecond), place, commit, plan.Explained)
}

// MeasureStatements measures the four rewritten ReadIssues statements on a database seeded by
// cmd/dispatch-seed --scale 1 from commit 6fe28d84. It refuses a database that already holds any
// of the later issue_sessions tables and indexes. It prints the commit of the measured build
// alongside the readings, and runs in this order:
//
//  1. The before side, on main's schema: the largest tree of the busiest project (the most issues
//     by the parent chain over issues.parent_key, ties broken by the root's key), and main's four
//     texts with every key of the tree as `$1`, which makes it both P and Q, and `askTurnEventTypes`
//     as the ask read's `$2`. Each is timed (benchtime.Runner.Before) and read under EXPLAIN
//     (ANALYZE, BUFFERS) under its custom plan and its generic plan: the top node's shared
//     buffers, its rows, the execution time and the whole plan.
//  2. This head's migrations, each applied by itself (Store.MigrateThrough in version order) and
//     timed, and then store.FillIssueSessions at N = 5,000 with its own log lines captured: the
//     whole fill's wall time, its batches, its rows written and its longest batch. Then `analyze
//     events, issue_sessions`.
//  3. The after side: the four new statements as ReadIssues sends them, taken from a traced pool
//     while a real ReadIssues runs with every key of the tree as both the keys and the scope (the
//     seed holds no filing), each timed (benchtime.Runner.After) and read as in step 1. The test
//     fails where a new statement answers other rows than main's text does on the same keys, and
//     where a new statement's buffers are not below main's under either plan.
//  4. The before and after readings in one Markdown table.
func MeasureStatements(ctx context.Context, databaseURL, commit string, out io.Writer) error {
	if err := measurementCommit(commit); err != nil {
		return err
	}
	runner, err := benchtime.Connect(ctx, databaseURL, out)
	if err != nil {
		return err
	}
	defer runner.Close()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open the measurement database: %w", err)
	}
	defer database.Pool.Close()
	logf := measurementLog(out)
	var failures error
	report := func(err error) { failures = errors.Join(failures, err) }
	project := runner.Subjects().Project

	if err := requireMainSchema(ctx, database.Pool); err != nil {
		return err
	}
	root, keys, err := largestTree(ctx, database.Pool, project)
	if err != nil {
		return err
	}
	logf("the largest tree of %s by issues over issues.parent_key (ties broken by the root's key): root %s, %d issues", project, root, len(keys))
	place := fmt.Sprintf("seed %s %s", project, root)
	reads := measuredReads()

	// 1. The before side, on main's schema.
	mains := make([]benchtime.Buffers, len(reads))
	mainTexts := make([]string, len(reads))
	for i, read := range reads {
		args := []any{keys}
		if read.mainTakesTypes {
			args = append(args, askTurnEventTypes)
		}
		mainTexts[i], err = readMainSQL(read.mainFile)
		if err != nil {
			return errors.Join(failures, err)
		}
		statement := benchtime.Statement{SQL: mainTexts[i], Args: args}
		report(runner.Before(read.name+" on "+place+", main's text", statement))
		mains[i], err = runner.ReadBuffers(read.name+", main's text", statement)
		if err != nil {
			return errors.Join(failures, err)
		}
		for _, plan := range plansOf(mains[i]) {
			logReading(logf, "before (main's text on main's schema)", read.name, place, commit, plan)
		}
	}

	// 2. This head's migrations, one by one, and the fill.
	if err := applyHeadMigrations(ctx, database, logf); err != nil {
		return errors.Join(failures, err)
	}
	if err := fillIssueSessionsTimed(ctx, database, logf, report); err != nil {
		return errors.Join(failures, err)
	}
	started := time.Now()
	if _, err := database.Pool.Exec(ctx, `analyze events, issue_sessions`); err != nil {
		return errors.Join(failures, fmt.Errorf("analyze events, issue_sessions: %w", err))
	}
	logf("analyze events, issue_sessions: %v wall", time.Since(started).Round(time.Millisecond))

	// 3. The after side.
	tracer := &metricsStatementTracer{}
	config := database.Pool.Config()
	config.ConnConfig.Tracer = tracer
	tracedPool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return errors.Join(failures, fmt.Errorf("open the measurement trace pool: %w", err))
	}
	defer tracedPool.Close()
	if _, err := ReadIssues(ctx, store.NewPool(tracedPool), project, keys, nil, time.Now().UTC(), nil); err != nil {
		return errors.Join(failures, fmt.Errorf("ReadIssues over the tree of %s, every key of it as the keys and as the scope: %w", root, err))
	}
	news := make([]benchtime.Buffers, len(reads))
	for i, read := range reads {
		traced, err := tracer.statement("ReadIssues", read.headSQL)
		if err != nil {
			return errors.Join(failures, err)
		}
		if len(traced.args) != 1 {
			return errors.Join(failures, fmt.Errorf("%s: ReadIssues sent %d arguments, want 1", read.name, len(traced.args)))
		}
		sent, ok := traced.args[0].([]string)
		if !ok {
			return errors.Join(failures, fmt.Errorf("%s: ReadIssues sent $1 as a %T, want []string", read.name, traced.args[0]))
		}
		if err := requireSameKeys(read.name, sent, keys); err != nil {
			return errors.Join(failures, err)
		}

		mainArgs := slices.Clone(traced.args)
		if read.mainTakesTypes {
			mainArgs = append(mainArgs, askTurnEventTypes)
		}
		rows, differs, err := read.answers(ctx, database.Pool, mainTexts[i], mainArgs, traced.sql, traced.args)
		if err != nil {
			return errors.Join(failures, err)
		}
		if differs != "" {
			report(fmt.Errorf("%s: the new statement answers other rows than main's text on the tree of %s: %s", read.name, root, differs))
		} else {
			logf("%s: the new statement and main's text answer the same %d rows on the tree of %s", read.name, rows, root)
		}

		statement := benchtime.Statement{SQL: traced.sql, Args: traced.args}
		report(runner.After(read.name+" on "+place+", the new text", statement))
		news[i], err = runner.ReadBuffers(read.name+", the new text", statement)
		if err != nil {
			return errors.Join(failures, err)
		}
		for _, plan := range plansOf(news[i]) {
			logReading(logf, "after (the new text on this head's schema)", read.name, place, commit, plan)
		}
		for _, failure := range buffersNotBelow(read.name, sharedBufferCounts(mains[i]), sharedBufferCounts(news[i])) {
			report(errors.New(failure))
		}
	}

	// 4. The summary.
	logf("the summary table follows:")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "| statement | place | plan | main's buffers | main's rows | new buffers | new rows | main's execution ms | new execution ms | measured (UTC) | commit |")
	fmt.Fprintln(out, "| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | --- | --- |")
	at := time.Now().UTC().Format(time.RFC3339)
	for i, read := range reads {
		for number, plan := range plansOf(news[i]) {
			before := plansOf(mains[i])[number]
			fmt.Fprintf(out, "| %s | %s | %s | %d | %d | %d | %d | %.3f | %.3f | %s | %s |\n",
				read.name, place, plan.name, before.Shared(), before.Rows, plan.Shared(), plan.Rows,
				float64(before.Execution)/float64(time.Millisecond), float64(plan.Execution)/float64(time.Millisecond), at, commit)
		}
	}
	fmt.Fprintln(out)
	return failures
}

// requireMainSchema fails t unless the database is at main's schema as far as this change goes:
// none of its two tables and two indexes is there. The before side reads main's four texts on the
// schema main has, and on a database that already holds an index of this change the planner may
// answer a text of main's by it.
func requireMainSchema(ctx context.Context, pool *store.Pool) error {
	rows, err := pool.Query(ctx, `
		select name from unnest($1::text[]) as name where to_regclass(name) is not null order by name`,
		[]string{"issue_sessions", "issue_sessions_fill", "events_issue_ask_turns", "events_issue_status_marks"})
	if err != nil {
		return fmt.Errorf("look for this change's tables and indexes: %w", err)
	}
	defer rows.Close()
	var found []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("read a name: %w", err)
		}
		found = append(found, name)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("look for this change's tables and indexes: %w", err)
	}
	if len(found) > 0 {
		return fmt.Errorf("the database already holds %s: metrics-measure statement timings need a database seeded by cmd/dispatch-seed from 6fe28d84; seed a fresh database before measuring", strings.Join(found, ", "))
	}
	return nil
}

// largestTree is the tree of project with the most issues by the parent chain over
// issues.parent_key, a root being an issue of the project with no parent, and the keys of every
// issue of it, root included, sorted. Ties go to the lower root key.
func largestTree(ctx context.Context, pool *store.Pool, project string) (string, []string, error) {
	var root string
	var keys []string
	if err := pool.QueryRow(ctx, `
		with recursive tree as (
			select i.key as root, i.key from issues i where i.project_key = $1 and i.parent_key is null
			union all
			select t.root, c.key from tree t join issues c on c.parent_key = t.key
		)
		select root, array_agg(key order by key) from tree group by root order by count(*) desc, root limit 1`,
		project).Scan(&root, &keys); err != nil {
		return "", nil, fmt.Errorf("find the largest tree of %s: %w", project, err)
	}
	return root, keys, nil
}

// requireSameKeys fails t unless sent holds the keys of want, in any order: the after side reads
// the keys ReadIssues sent, and the before side read the tree's, so the two compare only where they
// are the same keys.
func requireSameKeys(what string, sent, want []string) error {
	got, wanted := slices.Clone(sent), slices.Clone(want)
	slices.Sort(got)
	slices.Sort(wanted)
	if !slices.Equal(got, wanted) {
		return fmt.Errorf("%s: ReadIssues sent %d keys, which are not the %d keys of the tree the before side read, so the two sides would read different keys", what, len(got), len(wanted))
	}
	return nil
}

// headMigration is one migration file of this head's schema at or after this change's first.
type headMigration struct {
	version int
	name    string
}

// headMigrations are the embedded migrations from firstIssueSessionsMigration on, in version
// order: the five issue_sessions migrations and each later migration of this build.
func headMigrations() ([]headMigration, error) {
	entries, err := fs.ReadDir(store.Migrations(), "migrations")
	if err != nil {
		return nil, fmt.Errorf("read the migrations directory: %w", err)
	}
	var found []headMigration
	for _, entry := range entries {
		name, isUp := strings.CutSuffix(entry.Name(), ".up.sql")
		if !isUp {
			continue
		}
		digits, rest, _ := strings.Cut(name, "_")
		version, err := strconv.Atoi(digits)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name(), err)
		}
		if version >= firstIssueSessionsMigration {
			found = append(found, headMigration{version: version, name: rest})
		}
	}
	slices.SortFunc(found, func(a, b headMigration) int { return a.version - b.version })
	if len(found) == 0 {
		return nil, fmt.Errorf("no migration at or after %d", firstIssueSessionsMigration)
	}
	return found, nil
}

// applyHeadMigrations applies this head's migrations on database and logs the wall time of each.
// The runner logs nothing for a single migration, so each is applied by itself, in version order,
// with Store.MigrateThrough, which applies what is not recorded up to the version and no more; the
// time of a call includes the runner's own preparation of its version table, a few milliseconds.
// A migration before the first of this change's that the database has not recorded is applied
// first and is not timed: on a seed of main 6fe28d84, these are the migrations main added after
// that commit with a version below the first of this change's.
func applyHeadMigrations(ctx context.Context, database *store.Store, logf func(string, ...any)) error {
	before, err := migrationBeforeIssueSessions()
	if err != nil {
		return err
	}
	migrations, err := headMigrations()
	if err != nil {
		return err
	}
	if err := database.MigrateThrough(ctx, before); err != nil {
		return fmt.Errorf("migrate through the version before this change's: %w", err)
	}
	var total time.Duration
	for _, migration := range migrations {
		started := time.Now()
		if err := database.MigrateThrough(ctx, migration.version); err != nil {
			return fmt.Errorf("migrate through %d (%s): %w", migration.version, migration.name, err)
		}
		took := time.Since(started)
		total += took
		logf("migration %d_%s: %v wall", migration.version, migration.name, took.Round(time.Millisecond))
	}
	logf("this head's %d migrations: %v wall in all", len(migrations), total.Round(time.Millisecond))
	return nil
}

// fillLog prints each record as it arrives and keeps the batch totals for the summary.
type fillLog struct {
	mu       sync.Mutex
	logf     func(string, ...any)
	batches  int
	retries  int64
	longest  time.Duration
	finished bool
}

func (h *fillLog) Enabled(context.Context, slog.Level) bool { return true }

func (h *fillLog) Handle(_ context.Context, record slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	var line strings.Builder
	line.WriteString(record.Message)
	record.Attrs(func(attr slog.Attr) bool {
		fmt.Fprintf(&line, " %s=%v", attr.Key, attr.Value)
		if record.Message == fillBatchMessage {
			switch attr.Key {
			case "retries":
				h.retries += attr.Value.Int64()
			case "duration":
				h.longest = max(h.longest, attr.Value.Duration())
			}
		}
		return true
	})
	if record.Message == fillBatchMessage {
		h.batches++
	}
	h.finished = h.finished || record.Message == fillFinishedMessage
	h.logf("fill log %s %s", record.Time.UTC().Format(time.RFC3339Nano), line.String())
	return nil
}

func (h *fillLog) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *fillLog) WithGroup(string) slog.Handler { return h }

// fillIssueSessionsTimed runs store.FillIssueSessions at N = 5,000 and logs the whole fill's wall
// time, its rows written, its batches and its longest batch. The fill's own log line for each
// committed batch gives that batch's duration and its retries for the table lock (the lines are
// printed as they arrive, fillLog); the last batch, which reads no row and deletes the progress
// row, is not one of them, so the batches counted are the ones that read rows of events. A run
// whose fill wrote no row fails: the fill-row migration writes its progress row only where events
// held a row, and the seed holds about 1.25 million.
func fillIssueSessionsTimed(ctx context.Context, database *store.Store, logf func(string, ...any), report func(error)) error {
	database.IssueSessionsFillRows = store.IssueSessionsFillBatch
	capture := &fillLog{logf: logf}
	previous, output, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(capture))
	written, took, err := func() (int64, time.Duration, error) {
		defer func() {
			slog.SetDefault(previous)
			log.SetOutput(output)
			log.SetFlags(flags)
		}()
		started := time.Now()
		written, err := database.FillIssueSessions(ctx)
		return written, time.Since(started), err
	}()
	if err != nil {
		return fmt.Errorf("fill issue_sessions: %w", err)
	}
	capture.mu.Lock()
	batches, longest, retries, finished := capture.batches, capture.longest, capture.retries, capture.finished
	capture.mu.Unlock()
	if written == 0 || batches == 0 {
		return fmt.Errorf("the fill wrote %d rows in %d batches: its progress row was not there, so the events the seed wrote were not read", written, batches)
	}
	if !finished {
		report(fmt.Errorf("the fill's log holds no %q line", fillFinishedMessage))
	}
	var pairs int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from issue_sessions`).Scan(&pairs); err != nil {
		return fmt.Errorf("count issue_sessions: %w", err)
	}
	logf("the issue_sessions fill at N = %d: %v wall, %d rows written, %d rows in the table, %d batches that read rows (the last one that reads none and ends the fill not counted), the longest %v, %d retries for the table lock",
		store.IssueSessionsFillBatch, took.Round(time.Millisecond), written, pairs, batches, longest.Round(time.Millisecond), retries)
	return nil
}

// insertCostSessionPrefix identifies the events to clean up, including interrupted runs.
const insertCostSessionPrefix = "bench-insert-cost-"

// insertCostRounds is how many events each case writes and measures, and
// insertCostWarmup how many it writes first and leaves out, so the first call of a statement on the
// connection (its parse and the trigger function's first plan) is not counted.
const (
	insertCostRounds = 200
	insertCostWarmup = 5
)

// insertCostNeeds tells the operator how to enable tracking of statements run by a trigger.
const insertCostNeeds = "metrics-measure --insert-cost needs the server to run pg_stat_statements with pg_stat_statements.track = all: " +
	"shared_preload_libraries must hold pg_stat_statements and pg_stat_statements.track must be all, so that every statement a trigger runs is recorded"

// insertCostCase is a first or later event of a session on an issue, with the trigger enabled
// or disabled.
type insertCostCase struct {
	name     string
	later    bool
	triggers bool
}

// statementStats is one row of pg_stat_statements for the database measured.
type statementStats struct {
	query                    string
	toplevel                 bool
	calls, rows              int64
	hit, read, dirtied       int64
	meanExecutionMillisecond float64
}

// buffersPerCall is the shared buffers one call hit and read, on average.
func (s statementStats) buffersPerCall() float64 {
	return float64(s.hit+s.read) / float64(s.calls)
}

// rowsPerCall is the rows one call answered or wrote, on average.
func (s statementStats) rowsPerCall() float64 {
	return float64(s.rows) / float64(s.calls)
}

var (
	appendStatementPattern = regexp.MustCompile(`(?is)^\s*with appended as\s*\(\s*insert into events\b`)
	triggerUpsertPattern   = regexp.MustCompile(`(?is)^\s*insert into public\.issue_sessions\b`)
)

// insertCostResult is what one case measured.
type insertCostResult struct {
	insertCostCase
	appendTimes, commitTimes []time.Duration
	insert                   statementStats
	commit                   *statementStats
	trigger                  []statementStats
	upsert                   *statementStats
}

// MeasureEventInsertCost measures the trigger's cost on the database MeasureStatements leaves
// (or any seeded database at this build's schema). It needs pg_stat_statements configured to
// track nested statements.
//
// It writes events through events.Broker.Append itself, each in a transaction of its own that it
// commits, on one issue of the busiest project (the one with the fewest events), in four cases of
// insertCostRounds rounds each: the first event of a session on the issue and a later event of a
// session that already wrote on it, each with events_issue_sessions_inserted enabled and with it
// disabled (alter table events disable trigger, committed, and enabled again when the case ends,
// however it ends). It reads pg_stat_statements, reset before the rounds that count, for the
// buffers, the rows and the calls of the insert, the commit and every statement a trigger ran,
// and it times the Append and the Commit of each round on the client for their median and 95th
// percentile: the deferred trigger runs after the COMMIT statement returns inside the server, so the
// commit's cost is the client's, which also holds the flush of the log.
//
// It fails where the table holds no row of the trigger's statement, where that statement ran
// other than once for each event, where it wrote more than one row a call, where it wrote any row
// for a later event (a later event's guard leaves the row as it is), and where a case with the
// trigger disabled ran it at all.
//
// Everything it wrote is deleted at the end, the events of every session whose id starts with
// insertCostSessionPrefix, and the issue's row is put back as it was (Append moves its last_seq,
// last_event_at and updated_at). The command compares the issue's events and its pairs in
// issue_sessions with what it found, and fails where they differ.
func MeasureEventInsertCost(ctx context.Context, databaseURL, commit string, out io.Writer) (result error) {
	if err := measurementCommit(commit); err != nil {
		return err
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open the measurement database: %w", err)
	}
	defer database.Pool.Close()
	pool := database.Pool
	logf := measurementLog(out)

	if err := requireStatementStatistics(ctx, pool); err != nil {
		return err
	}
	if err := requireInsertTrigger(ctx, pool); err != nil {
		return err
	}
	issue, err := chooseInsertCostIssue(ctx, pool)
	if err != nil {
		return err
	}
	defer func() {
		result = errors.Join(result, restoreInsertCostIssue(pool, issue, logf))
	}()
	logf("event insert cost: events are written on %s, which held %d events and %d pairs in issue_sessions; commit %s", issue.key, issue.events, issue.pairs, commit)

	broker := events.NewBroker()
	run := strconv.FormatInt(time.Now().UTC().Unix(), 36)
	results := make([]insertCostResult, 0, 4)
	for _, c := range []insertCostCase{
		{name: "first event of a session on the issue", later: false, triggers: true},
		{name: "later event of a session on the issue", later: true, triggers: true},
		{name: "first event of a session on the issue", later: false, triggers: false},
		{name: "later event of a session on the issue", later: true, triggers: false},
	} {
		measured, err := measureInsertCost(ctx, pool, broker, issue.key, run, c, logf)
		if err != nil {
			return errors.Join(result, err)
		}
		result = errors.Join(result, checkInsertCost(measured))
		logInsertCost(logf, measured, commit)
		results = append(results, measured)
	}

	logf("the summary table follows:")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "| event | triggers | rounds | insert median ms | insert p95 ms | insert buffers a call | commit median ms | commit p95 ms | trigger's statement calls | rows a call | buffers a call | measured (UTC) | commit |")
	fmt.Fprintln(out, "| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | --- | ---: | ---: | --- |")
	at := time.Now().UTC().Format(time.RFC3339)
	for _, result := range results {
		state, calls, rows, buffers := triggerState(result.triggers), "-", "-", "-"
		if result.upsert != nil {
			calls = strconv.FormatInt(result.upsert.calls, 10)
			rows = fmt.Sprintf("%.3f", result.upsert.rowsPerCall())
			buffers = fmt.Sprintf("%.2f", result.upsert.buffersPerCall())
		}
		fmt.Fprintf(out, "| %s | %s | %d | %.3f | %.3f | %.2f | %.3f | %.3f | %s | %s | %s | %s | %s |\n",
			result.name, state, len(result.appendTimes),
			milliseconds(medianTime(result.appendTimes)), milliseconds(percentileTime(result.appendTimes, 95)), result.insert.buffersPerCall(),
			milliseconds(medianTime(result.commitTimes)), milliseconds(percentileTime(result.commitTimes, 95)),
			calls, rows, buffers, at, commit)
	}
	fmt.Fprintln(out)
	return result
}

// requireStatementStatistics refuses the run unless the server tracks nested
// statements (pg_stat_statements.track = all, which is set only where the library is loaded) and
// pg_stat_statements can be created in the database and reset. The setting is read first, so a
// server that does not load the library is refused for that, not for the extension it cannot
// create. It leaves the counters of the database cleared.
func requireStatementStatistics(ctx context.Context, pool *store.Pool) error {
	var track *string
	if err := pool.QueryRow(ctx, `select current_setting('pg_stat_statements.track', true)`).Scan(&track); err != nil {
		return fmt.Errorf("%s: read pg_stat_statements.track: %w", insertCostNeeds, err)
	}
	if track == nil || *track != "all" {
		got := "not set"
		if track != nil {
			got = strconv.Quote(*track)
		}
		return fmt.Errorf("%s; pg_stat_statements.track is %s", insertCostNeeds, got)
	}
	if _, err := pool.Exec(ctx, `create extension if not exists pg_stat_statements`); err != nil {
		return fmt.Errorf("%s: create extension pg_stat_statements: %w", insertCostNeeds, err)
	}
	if err := resetStatementStatistics(ctx, pool); err != nil {
		return fmt.Errorf("%s: %w", insertCostNeeds, err)
	}
	return nil
}

// resetStatementStatistics clears pg_stat_statements' counters of this database alone.
func resetStatementStatistics(ctx context.Context, pool *store.Pool) error {
	if _, err := pool.Exec(ctx, `select pg_stat_statements_reset(0, (select oid from pg_database where datname = current_database()), 0)`); err != nil {
		return fmt.Errorf("reset pg_stat_statements: %w", err)
	}
	return nil
}

// requireInsertTrigger checks that the measured trigger exists on events and is enabled.
func requireInsertTrigger(ctx context.Context, pool *store.Pool) error {
	var enabled string
	err := pool.QueryRow(ctx, `select tgenabled::text from pg_trigger where tgrelid = 'events'::regclass and tgname = $1`, insertTrigger).Scan(&enabled)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("the database has no trigger %s on events: --insert-cost needs this build's schema; run metrics-measure without --insert-cost first to migrate it",
			insertTrigger)
	case err != nil:
		return fmt.Errorf("read the trigger %s: %w", insertTrigger, err)
	}
	if enabled != "O" {
		return fmt.Errorf("the trigger %s on events is not enabled (tgenabled %q): an earlier run may have been interrupted while it was disabled. Run `alter table events enable trigger %s` and run again",
			insertTrigger, enabled, insertTrigger)
	}
	return nil
}

// insertCostIssue holds what the issue and its tables contained before the first event.
type insertCostIssue struct {
	key            string
	lastSeq        int32
	lastEventAt    *time.Time
	lastEventAtSeq *int64
	updatedAt      time.Time
	events, pairs  int64
}

// chooseInsertCostIssue is the issue of the project with the most issues (benchtime's rule for the
// project) that holds the fewest events, ties to the lower key.
func chooseInsertCostIssue(ctx context.Context, pool *store.Pool) (insertCostIssue, error) {
	var issue insertCostIssue
	if err := pool.QueryRow(ctx, `
		select i.key, i.last_seq, i.last_event_at, i.last_event_at_seq, i.updated_at
		from issues i
		where i.project_key = (select project_key from issues group by project_key order by count(*) desc, project_key limit 1)
		order by (select count(*) from events e where e.issue_key = i.key), i.key
		limit 1`).Scan(&issue.key, &issue.lastSeq, &issue.lastEventAt, &issue.lastEventAtSeq, &issue.updatedAt); err != nil {
		return insertCostIssue{}, fmt.Errorf("choose the issue the events are written on: %w", err)
	}
	if err := pool.QueryRow(ctx, `select count(*) from events where issue_key = $1`, issue.key).Scan(&issue.events); err != nil {
		return insertCostIssue{}, fmt.Errorf("count the events of %s: %w", issue.key, err)
	}
	if err := pool.QueryRow(ctx, `select count(*) from issue_sessions where issue_key = $1`, issue.key).Scan(&issue.pairs); err != nil {
		return insertCostIssue{}, fmt.Errorf("count the pairs of %s: %w", issue.key, err)
	}
	return issue, nil
}

// restoreInsertCostIssue enables the trigger and restores the issue on a fresh context, even if
// the operator cancels the measurement. The delete trigger also removes the inserted pairs.
func restoreInsertCostIssue(pool *store.Pool, issue insertCostIssue, logf func(string, ...any)) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	var result error
	if _, err := pool.Exec(ctx, `alter table events enable trigger `+insertTrigger); err != nil {
		result = fmt.Errorf("enable the trigger %s again: %w", insertTrigger, err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return errors.Join(result, fmt.Errorf("begin the cleanup: %w", err))
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `delete from events where issue_key = $1 and actor->>'id' like $2`, issue.key, insertCostSessionPrefix+"%")
	if err != nil {
		return errors.Join(result, fmt.Errorf("delete the measurement events on %s: %w", issue.key, err))
	}
	if _, err := tx.Exec(ctx, `
		update issues set last_seq = $2, last_event_at = $3, last_event_at_seq = $4, updated_at = $5 where key = $1`,
		issue.key, issue.lastSeq, issue.lastEventAt, issue.lastEventAtSeq, issue.updatedAt); err != nil {
		return errors.Join(result, fmt.Errorf("put the row of %s back: %w", issue.key, err))
	}
	if err := tx.Commit(ctx); err != nil {
		return errors.Join(result, fmt.Errorf("commit the cleanup: %w", err))
	}
	var events, pairs int64
	if err := pool.QueryRow(ctx, `select (select count(*) from events where issue_key = $1), (select count(*) from issue_sessions where issue_key = $1)`, issue.key).Scan(&events, &pairs); err != nil {
		return errors.Join(result, fmt.Errorf("count what is left on %s: %w", issue.key, err))
	}
	logf("cleanup: deleted %d measurement events and put the row of %s back; it holds %d events and %d pairs, and held %d and %d", tag.RowsAffected(), issue.key, events, pairs, issue.events, issue.pairs)
	if events != issue.events || pairs != issue.pairs {
		return errors.Join(result, fmt.Errorf("%s holds %d events and %d pairs after the cleanup, and held %d and %d before the measurement", issue.key, events, pairs, issue.events, issue.pairs))
	}
	return result
}

// appendRound writes one event of a session on issue in a transaction of its own, as
// events.Broker.Append does, commits it, and answers the time of the Append and of the Commit on
// the client. The transaction's begin is outside both.
func appendRound(ctx context.Context, pool *store.Pool, broker *events.Broker, issue, session string) (appendTook, commitTook time.Duration, err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("begin: %w", err)
	}
	started := time.Now()
	_, err = broker.Append(ctx, tx, model.Event{
		IssueKey: &issue, Type: "comment.created", Payload: map[string]any{},
		Actor: model.Actor{Kind: "session", ID: session},
	})
	appendTook = time.Since(started)
	if err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return 0, 0, fmt.Errorf("append: %w", err)
	}
	started = time.Now()
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("commit: %w", err)
	}
	return appendTook, time.Since(started), nil
}

// measureInsertCost runs one case: the events it writes on issue are those of insertCostWarmup +
// insertCostRounds sessions of its own. For a later event each session first writes an event that
// the measurement leaves out, so the pair is there; the rounds that count then write the later one.
// pg_stat_statements is reset between the warm-up and the counted rounds, and read after them.
func measureInsertCost(ctx context.Context, pool *store.Pool, broker *events.Broker, issue, run string, c insertCostCase, logf func(string, ...any)) (result insertCostResult, failure error) {
	if !c.triggers {
		if _, err := pool.Exec(ctx, `alter table events disable trigger `+insertTrigger); err != nil {
			return result, fmt.Errorf("disable the trigger %s: %w", insertTrigger, err)
		}
		defer func() {
			if _, err := pool.Exec(context.Background(), `alter table events enable trigger `+insertTrigger); err != nil {
				failure = errors.Join(failure, fmt.Errorf("enable the trigger %s again: %w", insertTrigger, err))
			}
		}()
	}
	state := triggerState(c.triggers)
	logf("event insert cost: %s, trigger %s: %d warm-up rounds, then %d counted", c.name, state, insertCostWarmup, insertCostRounds)

	sessions := make([]string, insertCostWarmup+insertCostRounds)
	for i := range sessions {
		first := "first"
		if c.later {
			first = "later"
		}
		sessions[i] = fmt.Sprintf("%s%s-%s-%s-%03d", insertCostSessionPrefix, run, first, state, i)
	}
	if c.later {
		for _, session := range sessions {
			if _, _, err := appendRound(ctx, pool, broker, issue, session); err != nil {
				return result, fmt.Errorf("write the first event of %s: %w", session, err)
			}
		}
	}
	for _, session := range sessions[:insertCostWarmup] {
		if _, _, err := appendRound(ctx, pool, broker, issue, session); err != nil {
			return result, fmt.Errorf("a warm-up round on %s: %w", session, err)
		}
	}
	if err := resetStatementStatistics(ctx, pool); err != nil {
		return result, err
	}
	result = insertCostResult{
		insertCostCase: c,
		appendTimes:    make([]time.Duration, 0, insertCostRounds),
		commitTimes:    make([]time.Duration, 0, insertCostRounds),
	}
	for _, session := range sessions[insertCostWarmup:] {
		appendTook, commitTook, err := appendRound(ctx, pool, broker, issue, session)
		if err != nil {
			return result, fmt.Errorf("a counted round on %s: %w", session, err)
		}
		result.appendTimes = append(result.appendTimes, appendTook)
		result.commitTimes = append(result.commitTimes, commitTook)
	}

	rows, err := pool.Query(ctx, `
		select query, toplevel, calls, rows, shared_blks_hit, shared_blks_read, shared_blks_dirtied, mean_exec_time
		from pg_stat_statements
		where dbid = (select oid from pg_database where datname = current_database())
		order by query`)
	if err != nil {
		return result, fmt.Errorf("read pg_stat_statements: %w", err)
	}
	defer rows.Close()
	var all []statementStats
	for rows.Next() {
		var s statementStats
		if err := rows.Scan(&s.query, &s.toplevel, &s.calls, &s.rows, &s.hit, &s.read, &s.dirtied, &s.meanExecutionMillisecond); err != nil {
			return result, fmt.Errorf("read a row of pg_stat_statements: %w", err)
		}
		all = append(all, s)
	}
	if err := rows.Err(); err != nil {
		return result, fmt.Errorf("read pg_stat_statements: %w", err)
	}
	for i := range all {
		s := &all[i]
		switch {
		case strings.Contains(s.query, "pg_stat_statements"):
		case appendStatementPattern.MatchString(s.query):
			if result.insert.calls < s.calls {
				result.insert = *s
			}
		case strings.EqualFold(strings.TrimSpace(s.query), "commit"):
			result.commit = s
		case strings.Contains(s.query, "issue_sessions"):
			result.trigger = append(result.trigger, *s)
		}
	}
	for i := range result.trigger {
		if triggerUpsertPattern.MatchString(result.trigger[i].query) {
			result.upsert = &result.trigger[i]
			break
		}
	}
	if result.insert.calls == 0 {
		return result, fmt.Errorf("%s, trigger %s: pg_stat_statements has no row of Append's insert, so there is nothing to read the trigger's cost beside", c.name, state)
	}
	return result, nil
}

// checkInsertCost checks the counts of the insert and the trigger's statements.
func checkInsertCost(r insertCostResult) error {
	what := fmt.Sprintf("%s, trigger %s", r.name, triggerState(r.triggers))
	var result error
	report := func(format string, args ...any) {
		result = errors.Join(result, fmt.Errorf(format, args...))
	}
	if r.insert.calls != insertCostRounds {
		report("%s: pg_stat_statements counts %d calls of Append's insert, want %d", what, r.insert.calls, insertCostRounds)
	}
	if !r.triggers {
		if len(r.trigger) > 0 {
			report("%s: pg_stat_statements holds %d statements that name issue_sessions (%q first) although the trigger was disabled", what, len(r.trigger), r.trigger[0].query)
		}
		return result
	}
	if r.upsert == nil {
		report("%s: pg_stat_statements has no row of the trigger's statement (an insert into public.issue_sessions) after %d events, which it records for a trigger's statement under track = all", what, insertCostRounds)
		return result
	}
	if r.upsert.calls != insertCostRounds {
		report("%s: the trigger's statement ran %d times for %d events, want once for each", what, r.upsert.calls, insertCostRounds)
	}
	if rows := r.upsert.rowsPerCall(); rows > 1 {
		report("%s: the trigger's statement wrote %.3f rows a call, want at most 1", what, rows)
	}
	switch {
	case r.later && r.upsert.rows > 0:
		report("%s: the trigger wrote %d rows for %d later events, want none: a later event's guard leaves the pair's row as it is", what, r.upsert.rows, insertCostRounds)
	case !r.later && r.upsert.rows != r.upsert.calls:
		report("%s: the trigger wrote %d rows for %d first events, want one for each", what, r.upsert.rows, r.upsert.calls)
	}
	return result
}

// milliseconds is d in milliseconds.
func milliseconds(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// triggerState names whether a case runs with the trigger enabled or disabled.
func triggerState(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "disabled"
}

// logInsertCost prints one case's readings: the Append and the Commit on the client, and the rows
// of pg_stat_statements for the insert, the commit and each statement a trigger ran.
func logInsertCost(logf func(string, ...any), r insertCostResult, commit string) {
	state := triggerState(r.triggers)
	logf("event insert cost: %s, trigger %s, %d rounds, at %s, commit %s:\n"+
		"  Append on the client (the owner lock, the insert and the issue's update in one round trip): median %.3f ms, p95 %.3f ms\n"+
		"  Commit on the client (the deferred triggers and the flush of the log): median %.3f ms, p95 %.3f ms\n"+
		"  Append's insert, pg_stat_statements: %d calls, %.3f ms mean, %.2f shared buffers a call (%d hit, %d read), %d dirtied, %.3f rows a call",
		r.name, state, len(r.appendTimes), time.Now().UTC().Format(time.RFC3339), commit,
		milliseconds(medianTime(r.appendTimes)), milliseconds(percentileTime(r.appendTimes, 95)),
		milliseconds(medianTime(r.commitTimes)), milliseconds(percentileTime(r.commitTimes, 95)),
		r.insert.calls, r.insert.meanExecutionMillisecond, r.insert.buffersPerCall(), r.insert.hit, r.insert.read, r.insert.dirtied, r.insert.rowsPerCall())
	if r.commit != nil {
		logf("  COMMIT, pg_stat_statements: %d calls, %.3f ms mean, %.2f shared buffers a call", r.commit.calls, r.commit.meanExecutionMillisecond, r.commit.buffersPerCall())
	} else {
		logf("  COMMIT, pg_stat_statements: no row (pg_stat_statements.track_utility is off?)")
	}
	for _, s := range r.trigger {
		logf("  a statement naming issue_sessions, pg_stat_statements (toplevel %t): %d calls, %.3f rows a call, %.2f shared buffers a call (%d hit, %d read), %d dirtied, %.4f ms mean:\n    %s",
			s.toplevel, s.calls, s.rowsPerCall(), s.buffersPerCall(), s.hit, s.read, s.dirtied, s.meanExecutionMillisecond, normalizedSQL(s.query))
	}
}

