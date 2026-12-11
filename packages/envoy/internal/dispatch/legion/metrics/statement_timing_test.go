package metrics

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// benchCommitEnv names the commit the measured build comes from. The Job that runs the two
// measurements below has no git, so it sets the variable, and each measurement fails without it:
// a number that does not say which commit read it cannot go into a pull request.
const benchCommitEnv = "DISPATCH_BENCH_COMMIT"

// benchCommit is the commit benchCommitEnv names, and fails t where it is unset.
func benchCommit(t *testing.T) string {
	t.Helper()
	commit := os.Getenv(benchCommitEnv)
	if commit == "" {
		t.Fatalf("%s must name the commit this build is made from: the Job has no git to ask, and every line the measurement prints carries the commit", benchCommitEnv)
	}
	return commit
}

// The two messages of the issue_sessions fill's own log (store/issue_sessions_fill.go) this test
// reads its batches from: one for each committed batch, with the rows it read, the retries it
// made for the table lock and its own duration, and one once the whole fill has ended.
const (
	fillBatchMessage    = "dispatch: issue_sessions fill committed a batch"
	fillFinishedMessage = "dispatch: issue_sessions fill finished"
)

// measuredRead is one of the four statements this change rewrites: main's frozen text
// (testdata/main-6fe28d84), the head's text as ReadIssues sends it, and the comparison of what the
// two answer.
type measuredRead struct {
	name string
	// mainFile is main's text in mainStatementsDir, and headSQL the head's, normalized as the
	// traced statement is matched (normalizedSQL).
	mainFile, headSQL string
	// mainSQL is the text of mainFile, which TestStatementTimings reads once for every place.
	mainSQL string
	// mainTakesTypes is whether main's text takes askTurnEventTypes as its $2.
	mainTakesTypes bool
	// customOnly is whether the read runs only plans made for its values: each of the two reads of
	// issue_sessions queues headCustomPlanSetting before its statement in its batch. Its comparison
	// with main's text judges its custom plan alone and records its generic plan (buffersNotBelow),
	// it is measured at the widest scope and at a narrow call besides the largest tree
	// (measuredPlace), and its custom plan is held to the keys-only text's (overKeysOnly).
	customOnly bool
	// keysOnlySQL is a custom-only read's keys-only text, the read with no lower bound of its keys,
	// which the pull request's base sends with no setting.
	keysOnlySQL string
	// answers runs main's text and the head's with their own arguments and answers the rows of
	// main's answer and a description of how the head's differs from it, empty where it does not.
	answers func(t *testing.T, ctx context.Context, q rowsQueryer, mainSQL string, mainArgs []any, headSQL string, headArgs []any) (int, string)
}

// answerDiff runs main's text and the head's with scan and compares the two lists with differs.
func answerDiff[T comparable](
	t *testing.T, ctx context.Context, q rowsQueryer,
	scan func(*testing.T, context.Context, rowsQueryer, string, ...any) []T,
	differs func(got, want []T) string,
	mainSQL string, mainArgs []any, headSQL string, headArgs []any,
) (int, string) {
	t.Helper()
	want := scan(t, ctx, q, mainSQL, mainArgs...)
	got := scan(t, ctx, q, headSQL, headArgs...)
	return len(want), differs(got, want)
}

// measuredReads are the four statements TestStatementTimings measures, in the order ReadIssues
// reads them.
func measuredReads() []measuredRead {
	return []measuredRead{
		{
			name: "readSessionIssues", mainFile: "read_session_issues.sql", headSQL: headReadSessionIssuesSQL,
			customOnly: true, keysOnlySQL: keysOnlyReadSessionIssuesSQL,
			answers: func(t *testing.T, ctx context.Context, q rowsQueryer, mainSQL string, mainArgs []any, headSQL string, headArgs []any) (int, string) {
				return answerDiff(t, ctx, q, scanSessionIssues, func(got, want []sessionIssueRow) string {
					return diffMultiset(got, want, compareSessionIssueRow)
				}, mainSQL, mainArgs, headSQL, headArgs)
			},
		},
		{
			name: "readRoleEvents", mainFile: "read_role_events.sql", headSQL: headReadRoleEventsSQL,
			customOnly: true, keysOnlySQL: keysOnlyReadRoleEventsSQL,
			answers: func(t *testing.T, ctx context.Context, q rowsQueryer, mainSQL string, mainArgs []any, headSQL string, headArgs []any) (int, string) {
				return answerDiff(t, ctx, q, scanRoleEvents, func(got, want []roleEventRow) string {
					return diffMultiset(got, want, compareRoleEventRow)
				}, mainSQL, mainArgs, headSQL, headArgs)
			},
		},
		{
			name: "readAskTurns", mainFile: "read_ask_turns.sql", headSQL: headReadAskTurnsSQL, mainTakesTypes: true,
			answers: func(t *testing.T, ctx context.Context, q rowsQueryer, mainSQL string, mainArgs []any, headSQL string, headArgs []any) (int, string) {
				return answerDiff(t, ctx, q, scanAskTurns, diffOrderedList[askTurnRow], mainSQL, mainArgs, headSQL, headArgs)
			},
		},
		{
			name: "readStatusMarks", mainFile: "read_status_marks.sql", headSQL: headReadStatusMarksSQL,
			answers: func(t *testing.T, ctx context.Context, q rowsQueryer, mainSQL string, mainArgs []any, headSQL string, headArgs []any) (int, string) {
				return answerDiff(t, ctx, q, scanStatusMarks, diffOrderedList[statusMarkRow], mainSQL, mainArgs, headSQL, headArgs)
			},
		},
	}
}

// measuredPlace is a set of keys the reads are measured at: ReadIssues' keys, and its scope there,
// since each set is closed under the tree rule.
type measuredPlace struct {
	// name is the place as each line and the summary table print it.
	name string
	keys []string
	// everyRead is whether all four reads are measured at the place; elsewhere only the two that
	// run custom plans only are (measuredRead.customOnly).
	everyRead bool
	// judgedByMain is whether the comparison with main's text judges the reads at the place.
	judgedByMain bool
	// timed is whether each read is also timed at the place, as the median of runs 2 to 12 of
	// planning plus execution (benchtime.Runner.Before and After).
	timed bool
}

// measuredPlaces are the places TestStatementTimings measures at, in the order it measures them:
// the largest tree of project, where all four reads are measured, timed and judged by main's text;
// every issue of project, the widest scope a caller gives either read of issue_sessions, judged by
// main's text too; and one issue of project alone in its tree, a narrow call, recorded.
func measuredPlaces(t *testing.T, ctx context.Context, pool *store.Pool, project string) []measuredPlace {
	t.Helper()
	root, tree := largestTree(t, ctx, pool, project)
	every := projectKeys(t, ctx, pool, project)
	alone := issueAlone(t, ctx, pool, project)
	return []measuredPlace{
		{name: fmt.Sprintf("seed %s, the tree of %s (%d issues)", project, root, len(tree)), keys: tree, everyRead: true, judgedByMain: true, timed: true},
		{name: fmt.Sprintf("seed %s, every issue (%d)", project, len(every)), keys: every, judgedByMain: true},
		{name: fmt.Sprintf("seed %s, %s alone in its tree", project, alone), keys: []string{alone}},
	}
}

// customRuns is how many times each statement is read under the plan for its values, so a custom
// row carries the spread of its runs, which the comparison with the keys-only text adds to the
// keys-only text's median (overKeysOnly).
const customRuns = 3

// The sides a reading is taken on, as each line names them.
const (
	mainSide     = "before (main's text on main's schema)"
	headSide     = "after (the new text on this head's schema)"
	keysOnlySide = "keys-only (the read with no lower bound and no setting, on this head's schema)"
)

// planReadings are one text's readings at one place: customRuns runs under the plan for its
// values, in the order they ran, one run under its generic plan, and the moment (UTC) the first
// began. A text a row does not read holds none.
type planReadings struct {
	custom  []benchtime.PlanBuffers
	generic benchtime.PlanBuffers
	at      time.Time
}

// buffers are the readings as buffersNotBelow compares them: the median run of the plan for the
// values, and the generic plan.
func (r planReadings) buffers() benchtime.Buffers {
	return benchtime.Buffers{ForValues: medianRun(r.custom), Generic: r.generic}
}

// readingLabel is what each line of a reading names besides its run: the side it is read on, the
// read, the place and the commit.
type readingLabel struct{ side, read, place, commit string }

// measurePlans reads statement customRuns times under the plan for its values and once under its
// generic plan: the first custom run beside the generic plan (benchtime.Runner.ReadBuffers) and the
// others alone (ReadForValues). It logs each run as it was measured (logReading), and the custom
// runs' median, spread and times.
func measurePlans(t *testing.T, runner *benchtime.Runner, label readingLabel, statement benchtime.Statement) planReadings {
	t.Helper()
	name := fmt.Sprintf("%s at %s, %s", label.read, label.place, label.side)
	readings := planReadings{at: time.Now().UTC()}
	both := runner.ReadBuffers(t, name, statement)
	readings.custom, readings.generic = []benchtime.PlanBuffers{both.ForValues}, both.Generic
	for len(readings.custom) < customRuns {
		readings.custom = append(readings.custom, runner.ReadForValues(t, name, statement))
	}
	for run, plan := range readings.custom {
		logReading(t, label, fmt.Sprintf("custom plan, run %d of %d", run+1, customRuns), plan)
	}
	logReading(t, label, "generic plan", readings.generic)
	t.Logf("%s: %s, custom plan over its %d runs: %d shared buffers at the median run, a spread of %d, planning %s ms, execution %s ms; place %s, commit %s",
		label.side, label.read, customRuns, medianRun(readings.custom).Shared(), bufferSpread(readings.custom),
		timeRange(readings.custom, planningOf), timeRange(readings.custom, executionOf), label.place, label.commit)
	return readings
}

// medianRun is the run of runs whose top node read the middle number of shared buffers, the earlier
// of two that read as many, with its plan.
func medianRun(runs []benchtime.PlanBuffers) benchtime.PlanBuffers {
	sorted := slices.Clone(runs)
	slices.SortStableFunc(sorted, func(a, b benchtime.PlanBuffers) int { return cmp.Compare(a.Shared(), b.Shared()) })
	return sorted[len(sorted)/2]
}

// extent is the least and the most of a value of runs (of).
func extent[T cmp.Ordered](runs []benchtime.PlanBuffers, of func(benchtime.PlanBuffers) T) (least, most T) {
	least, most = of(runs[0]), of(runs[0])
	for _, run := range runs[1:] {
		least, most = min(least, of(run)), max(most, of(run))
	}
	return least, most
}

// bufferSpread is the most shared buffers a run of runs read at its top node less the fewest.
func bufferSpread(runs []benchtime.PlanBuffers) int64 {
	least, most := extent(runs, benchtime.PlanBuffers.Shared)
	return most - least
}

// planningOf and executionOf are a run's planning time and execution time, for timeRange.
func planningOf(run benchtime.PlanBuffers) time.Duration  { return run.Planning }
func executionOf(run benchtime.PlanBuffers) time.Duration { return run.Execution }

// timeRange is the least and the most of a time of runs (of), in milliseconds: "least–most".
func timeRange(runs []benchtime.PlanBuffers, of func(benchtime.PlanBuffers) time.Duration) string {
	least, most := extent(runs, of)
	return fmt.Sprintf("%.3f–%.3f", milliseconds(least), milliseconds(most))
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

// buffersNotBelow describes each plan under which the new statement's top node does not read fewer
// shared buffers than main's text did, one line each, and none where it reads fewer under each plan
// it is judged under: the comparison with main's text of TestStatementTimings, as
// benchtime.Runner.PairBuffers holds a pair of texts to it. A read that runs custom plans only
// (customOnly) is judged under its custom plan alone, the one plan it runs, and its generic plan is
// recorded beside it and not judged; every other read is judged under both plans.
func buffersNotBelow(name string, main, head benchtime.Buffers, customOnly bool) []string {
	var failures []string
	mainPlans, judged := plansOf(main), plansOf(head)
	if customOnly {
		judged = judged[:1]
	}
	for number, plan := range judged {
		if before := mainPlans[number]; plan.Shared() >= before.Shared() {
			failures = append(failures, fmt.Sprintf("%s: under the %s plan the new statement reads %d shared buffers at its top node, not below main's %d",
				name, plan.name, plan.Shared(), before.Shared()))
		}
	}
	return failures
}

// overKeysOnly describes how the new statement's plan for its values fails the comparison with the
// keys-only text on the same keys, and is empty where it passes. Each side is its customRuns runs,
// and each is judged by its median run (medianRun). Where the keys-only plan reads more rows of
// issue_sessions than its answer holds (rowsReadByTable), rows of issues the keys do not select, as
// a sequential scan or a filter does, the new statement must read fewer shared buffers than the
// keys-only text's; otherwise it may read no more than the keys-only text's plus the spread of the
// keys-only text's runs (bufferSpread). A side of fewer than customRuns runs has no measured
// spread, so its comparison is unproven, and that is described as a failure too.
func overKeysOnly(t testing.TB, name string, keysOnly, head []benchtime.PlanBuffers) string {
	t.Helper()
	if len(keysOnly) < customRuns || len(head) < customRuns {
		return fmt.Sprintf("%s: the keys-only text was read in %d runs under the plan for its values and the new text in %d, not %d each, so the spread is not measured and the comparison with the keys-only text is unproven",
			name, len(keysOnly), len(head), customRuns)
	}
	before, after := medianRun(keysOnly), medianRun(head)
	answer, read := rowsReadByTable(t, before.Plan)
	if scanned := read["issue_sessions"]; scanned > answer {
		if after.Shared() >= before.Shared() {
			return fmt.Sprintf("%s: the keys-only plan reads %d rows of issue_sessions for its answer's %d, so the new statement must read fewer shared buffers than its %d, and reads %d",
				name, scanned, answer, before.Shared(), after.Shared())
		}
		return ""
	}
	if spread := bufferSpread(keysOnly); after.Shared() > before.Shared()+spread {
		return fmt.Sprintf("%s: the keys-only plan reads only its answer's %d rows of issue_sessions, so the new statement may read no more than its %d shared buffers plus the spread of its runs, %d, and reads %d",
			name, answer, before.Shared(), spread, after.Shared())
	}
	return ""
}

// logReading prints one run of one statement as it was measured, with the place, the moment (UTC)
// and the commit, and the whole plan under it.
func logReading(t *testing.T, label readingLabel, run string, plan benchtime.PlanBuffers) {
	t.Helper()
	t.Logf("%s: %s, %s, at %s: %d shared buffers at the top node (%d hit, %d read), %d rows, planning %.3f ms, execution %.3f ms; place %s, commit %s; its plan:\n%s",
		label.side, label.read, run, time.Now().UTC().Format(time.RFC3339), plan.Shared(), plan.Hit, plan.Read, plan.Rows,
		milliseconds(plan.Planning), milliseconds(plan.Execution), label.place, label.commit, plan.Explained)
}

// measuredRow is one read at one place, with what each text read there: main's on main's schema,
// and the new text's and, for a read that runs custom plans only, the keys-only text's on this
// head's.
type measuredRow struct {
	read                 measuredRead
	place                measuredPlace
	main, head, keysOnly planReadings
}

// measureAfter reads row's new statement as ReadIssues sent it at the row's place, as tracer
// recorded it, with the setting its batch queued before it as its Setup, after holding it to the
// place's keys, to the custom-plan setting for a read of custom plans only, and to main's answer on
// the same keys. For a read of custom plans only it then reads the keys-only text on those keys.
func (row *measuredRow) measureAfter(t *testing.T, ctx context.Context, runner *benchtime.Runner, pool *store.Pool, commit string, tracer *metricsStatementTracer) {
	t.Helper()
	read, place := row.read, row.place
	traced := tracer.find(t, "ReadIssues at "+place.name, read.headSQL)
	sentBy := read.name + " at " + place.name + ": ReadIssues sent"
	requireSameKeys(t, sentBy, keysArgument(t, sentBy, traced), place.keys,
		fmt.Sprintf("which are not the %d keys the before side read, so the two sides would read different keys", len(place.keys)))
	if read.customOnly && !slices.Equal(traced.settings, []string{headCustomPlanSetting}) {
		t.Errorf("%s at %s: ReadIssues queued %q before the statement in its batch, want %q alone", read.name, place.name, traced.settings, headCustomPlanSetting)
	}

	mainArgs := slices.Clone(traced.args)
	if read.mainTakesTypes {
		mainArgs = append(mainArgs, askTurnEventTypes)
	}
	answered, differs := read.answers(t, ctx, pool, read.mainSQL, mainArgs, traced.sql, traced.args)
	if differs != "" {
		t.Errorf("%s: the new statement answers other rows than main's text at %s: %s", read.name, place.name, differs)
	} else {
		t.Logf("%s: the new statement and main's text answer the same %d rows at %s", read.name, answered, place.name)
	}

	statement := benchtime.Statement{SQL: traced.sql, Args: traced.args, Setup: traced.settings}
	if place.timed {
		runner.After(t, read.name+" on "+place.name+", the new text", statement)
	}
	row.head = measurePlans(t, runner, readingLabel{headSide, read.name, place.name, commit}, statement)
	if read.customOnly {
		row.keysOnly = measurePlans(t, runner, readingLabel{keysOnlySide, read.name, place.name, commit},
			benchtime.Statement{SQL: read.keysOnlySQL, Args: traced.args})
	}
}

// judge fails t where row's new statement fails a comparison it is held to: main's text's where the
// place is judged by it (buffersNotBelow), and, for a read of custom plans only, the keys-only
// text's at every place (overKeysOnly). A generic plan recorded and not judged is logged as such.
func (row *measuredRow) judge(t *testing.T) {
	t.Helper()
	name := row.read.name + " at " + row.place.name
	if row.place.judgedByMain {
		for _, failure := range buffersNotBelow(name, row.main.buffers(), row.head.buffers(), row.read.customOnly) {
			t.Error(failure)
		}
		if row.read.customOnly {
			t.Logf("%s: under the generic plan, which the read never runs, the new statement reads %d shared buffers at its top node and main's text %d: recorded, not judged",
				name, row.head.generic.Shared(), row.main.generic.Shared())
		}
	}
	if row.read.customOnly {
		if failure := overKeysOnly(t, name, row.keysOnly.custom, row.head.custom); failure != "" {
			t.Error(failure)
		}
	}
}

// summaryHeader and summaryRule open the summary table TestStatementTimings prints for the pull
// request body, two lines for each row (measuredRow.summaryLines).
const (
	summaryHeader = "| statement | place | plan | main's buffers | main's rows | new buffers | new rows | keys-only buffers | keys-only rows | main's planning ms | new planning ms | keys-only planning ms | main's execution ms | new execution ms | keys-only execution ms | judged by | measured (UTC) | commit |"
	summaryRule   = "| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- | --- | --- |"
)

// planCells are one plan of one text's cells of the summary table.
type planCells struct{ buffers, rows, planning, execution string }

// notRead are the cells of a text a row does not read: the keys-only text's, for a read whose text
// the pull request's base did not change.
var notRead = planCells{"-", "-", "-", "-"}

// customCells are the cells of the plan for the values: the median run's buffers with the spread of
// the runs' buffers, its rows, and the least and the most planning time and execution time of the
// runs.
func (r planReadings) customCells() planCells {
	if len(r.custom) == 0 {
		return notRead
	}
	median := medianRun(r.custom)
	return planCells{
		buffers: fmt.Sprintf("%d (spread %d)", median.Shared(), bufferSpread(r.custom)), rows: strconv.FormatInt(median.Rows, 10),
		planning: timeRange(r.custom, planningOf), execution: timeRange(r.custom, executionOf),
	}
}

// genericCells are the cells of the generic plan, its one run's.
func (r planReadings) genericCells() planCells {
	if len(r.custom) == 0 {
		return notRead
	}
	return planCells{
		buffers: strconv.FormatInt(r.generic.Shared(), 10), rows: strconv.FormatInt(r.generic.Rows, 10),
		planning: fmt.Sprintf("%.3f", milliseconds(r.generic.Planning)), execution: fmt.Sprintf("%.3f", milliseconds(r.generic.Execution)),
	}
}

// summaryLines are row's two lines of the summary table, its custom plan's and its generic plan's
// (customCells, genericCells), each naming what judges it: main's text, the keys-only text, both, or
// nothing ("recorded"). The moment is when the new text's readings began; main's side's is in the
// line of the physical state it was read in.
func (row *measuredRow) summaryLines(commit string) []string {
	var judges []string
	if row.place.judgedByMain {
		judges = append(judges, "main")
	}
	if row.read.customOnly {
		judges = append(judges, "keys-only")
	}
	customJudged, genericJudged := "recorded", "recorded"
	if len(judges) > 0 {
		customJudged = strings.Join(judges, " and ")
	}
	if row.place.judgedByMain && !row.read.customOnly {
		genericJudged = "main"
	}
	line := func(plan, judged string, cells func(planReadings) planCells) string {
		main, head, keysOnly := cells(row.main), cells(row.head), cells(row.keysOnly)
		return fmt.Sprintf("| %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s |",
			row.read.name, row.place.name, plan, main.buffers, main.rows, head.buffers, head.rows, keysOnly.buffers, keysOnly.rows,
			main.planning, head.planning, keysOnly.planning, main.execution, head.execution, keysOnly.execution,
			judged, row.head.at.Format(time.RFC3339), commit)
	}
	return []string{
		line("custom", customJudged, planReadings.customCells),
		line("generic", genericJudged, planReadings.genericCells),
	}
}

// physicalState is the line the physical state a side is read in is recorded in, beside each
// comparison: for each of tables its relpages and relallvisible, the planner's figures in pg_class,
// and the pages of its heap on disk (pg_relation_size / 8192), which a sequential scan reads whole,
// with the commit and the moment (UTC) it was read. A table the database does not hold fails t.
func physicalState(t *testing.T, ctx context.Context, pool *store.Pool, commit string, tables ...string) string {
	t.Helper()
	at := time.Now().UTC().Format(time.RFC3339)
	parts := make([]string, 0, len(tables))
	for _, table := range tables {
		var pages, visible int32
		var onDisk int64
		if err := pool.QueryRow(ctx, `select relpages, relallvisible, pg_relation_size(oid) / 8192 from pg_class where oid = to_regclass($1)`,
			table).Scan(&pages, &visible, &onDisk); err != nil {
			t.Fatalf("read the physical state of %s: %v", table, err)
		}
		parts = append(parts, fmt.Sprintf("%s: relpages %d, relallvisible %d, %d pages on disk", table, pages, visible, onDisk))
	}
	return fmt.Sprintf("%s; commit %s, read at %s", strings.Join(parts, "; "), commit, at)
}

// TestStatementTimings measures the four statements of ReadIssues this change rewrites on the
// seeded measurement database that DISPATCH_BENCH_DATABASE_URL names, which CI never sets. The
// database is one that cmd/dispatch-seed --scale 1 of main (6fe28d84) migrated and seeded, so it
// starts at main's schema, holds about 1.25 million events and no issue_sessions; the test fails at
// once on a database that already holds any of this change's tables or indexes. The commit it
// measures is DISPATCH_BENCH_COMMIT.
//
// It measures at three places of the busiest project (measuredPlaces): its largest tree, the most
// issues by the parent chain over issues.parent_key, ties broken by the root's key, where all four
// reads are measured; and, for the two reads of issue_sessions, which run only plans made for their
// values (measuredRead.customOnly), every issue of the project, the widest scope a caller gives
// them, and a narrow call, for the issue of the project with the lowest number that stands alone in
// its tree and that a session wrote on (issueAlone). Each statement is read under EXPLAIN (ANALYZE,
// BUFFERS) customRuns times under the plan for its values and once under its generic plan
// (measurePlans): each run's top-node shared buffers, rows, planning and execution times and whole
// plan. It runs once, in this order, and logs each line as it is measured:
//
//  1. The before side, on main's schema: the physical state of events (physicalState), then main's
//     texts with every key of each place as `$1`, and `askTurnEventTypes` as the ask read's `$2`,
//     each read at each of its places and timed at the tree (benchtime.Runner.Before).
//  2. This head's migrations, each applied by itself (Store.MigrateThrough in version order) and
//     timed, and then store.FillIssueSessions at N = 5,000 with its own log lines captured: the
//     whole fill's wall time, its batches, its rows written and its longest batch. Then `analyze
//     events, issue_sessions`, and the physical state of issue_sessions and events.
//  3. The after side, place by place: the new statements as ReadIssues sends them, taken from a
//     traced pool while a real ReadIssues runs with every key of the place as both the keys and the
//     scope (the seed holds no filing), each with the setting its batch queues before it as its
//     Setup, read as in step 1 and timed at the tree (benchtime.Runner.After); and, for the two reads
//     of issue_sessions, the keys-only text on the same keys with no setting. The test fails where
//     a new statement answers other rows than main's text on the same keys; where, at the tree and at
//     the widest scope, its buffers are not below main's (buffersNotBelow); and where a read of
//     issue_sessions reads more than the keys-only text allows (overKeysOnly). The physical
//     state is read again after the last reading.
//  4. One summary table, in the markdown the pull request body takes, printed without the
//     indentation the log gives a line, and under it the physical states of the two sides.
func TestStatementTimings(t *testing.T) {
	// Not parallel: its assertions compare two readings, and one beside another test's work is
	// that test's reading too.
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	runner := benchtime.Open(t, databaseURL)
	commit := benchCommit(t)
	database := benchtime.OpenStore(t, databaseURL)
	ctx := t.Context()
	project := runner.Subjects().Project

	requireMainSchema(t, ctx, database.Pool)
	places := measuredPlaces(t, ctx, database.Pool, project)
	reads := measuredReads()
	for index := range reads {
		reads[index].mainSQL = readMainStatement(t, reads[index].mainFile)
	}
	// rows are every read at every place, place by place, and rowsAt[i] those at places[i].
	var rows []*measuredRow
	rowsAt := make([][]*measuredRow, len(places))
	for index, place := range places {
		for _, read := range reads {
			if place.everyRead || read.customOnly {
				row := &measuredRow{read: read, place: place}
				rows = append(rows, row)
				rowsAt[index] = append(rowsAt[index], row)
			}
		}
	}

	// 1. The before side, on main's schema.
	mainState := physicalState(t, ctx, database.Pool, commit, "events")
	t.Logf("the physical state main's texts are read in: %s", mainState)
	for _, row := range rows {
		args := []any{row.place.keys}
		if row.read.mainTakesTypes {
			args = append(args, askTurnEventTypes)
		}
		statement := benchtime.Statement{SQL: row.read.mainSQL, Args: args}
		if row.place.timed {
			runner.Before(t, row.read.name+" on "+row.place.name+", main's text", statement)
		}
		row.main = measurePlans(t, runner, readingLabel{mainSide, row.read.name, row.place.name, commit}, statement)
	}

	// 2. This head's migrations, one by one, and the fill.
	applyHeadMigrations(t, ctx, database)
	fillIssueSessionsTimed(t, ctx, database)
	started := time.Now()
	if _, err := database.Pool.Exec(ctx, `analyze events, issue_sessions`); err != nil {
		t.Fatalf("analyze events, issue_sessions: %v", err)
	}
	t.Logf("analyze events, issue_sessions: %v wall", time.Since(started).Round(time.Millisecond))
	headState := physicalState(t, ctx, database.Pool, commit, "issue_sessions", "events")
	t.Logf("the physical state the new texts and the keys-only texts are read in: %s", headState)

	// 3. The after side, place by place.
	for index, place := range places {
		tracer := &metricsStatementTracer{}
		if _, err := ReadIssues(ctx, storetest.Traced(t, database.Pool, tracer, nil), project, place.keys, nil, time.Now().UTC()); err != nil {
			t.Fatalf("ReadIssues at %s, every key of it as the keys and as the scope: %v", place.name, err)
		}
		for _, row := range rowsAt[index] {
			row.measureAfter(t, ctx, runner, database.Pool, commit, tracer)
			row.judge(t)
		}
	}
	endState := physicalState(t, ctx, database.Pool, commit, "issue_sessions", "events")
	t.Logf("the physical state after the last reading: %s", endState)

	// 4. The summary.
	t.Logf("the summary table follows, unindented, as the pull request body takes it")
	fmt.Println()
	fmt.Println(summaryHeader)
	fmt.Println(summaryRule)
	for _, row := range rows {
		for _, line := range row.summaryLines(commit) {
			fmt.Println(line)
		}
	}
	fmt.Println()
	fmt.Printf("Main's texts were read in this physical state: %s.\n", mainState)
	fmt.Println()
	fmt.Printf("The new texts and the keys-only texts were read in this physical state: %s; and after the last reading in this one: %s.\n", headState, endState)
	fmt.Println()
}

// requireMainSchema fails t unless the database is at main's schema as far as this change goes:
// none of its two tables and two indexes is there. The before side reads main's four texts on the
// schema main has, and on a database that already holds an index of this change the planner may
// answer a text of main's by it.
func requireMainSchema(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select name from unnest($1::text[]) as name where to_regclass(name) is not null order by name`,
		[]string{"issue_sessions", "issue_sessions_fill", "events_issue_ask_turns", "events_issue_status_marks"})
	if err != nil {
		t.Fatalf("look for this change's tables and indexes: %v", err)
	}
	defer rows.Close()
	var found []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("read a name: %v", err)
		}
		found = append(found, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("look for this change's tables and indexes: %v", err)
	}
	if len(found) > 0 {
		t.Fatalf("%s already holds %s: TestStatementTimings starts from main's schema (a database cmd/dispatch-seed of 6fe28d84 migrated and seeded) and applies this head's migrations itself, so seed a database again",
			benchtime.DatabaseURLEnv, strings.Join(found, ", "))
	}
}

// largestTree is the tree of project with the most issues by the parent chain over
// issues.parent_key, a root being an issue of the project with no parent, and the keys of every
// issue of it, root included, sorted. Ties go to the lower root key. The root and the count are
// logged.
func largestTree(t *testing.T, ctx context.Context, pool *store.Pool, project string) (string, []string) {
	t.Helper()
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
		t.Fatalf("find the largest tree of %s: %v", project, err)
	}
	t.Logf("the largest tree of %s by issues over issues.parent_key (ties broken by the root's key): root %s, %d issues", project, root, len(keys))
	return root, keys
}

// projectKeys is every issue of project, sorted: the widest scope a caller gives either read of
// issue_sessions, as ReadProject gives FirstSessionEvents every issue of the project. The count is
// logged.
func projectKeys(t *testing.T, ctx context.Context, pool *store.Pool, project string) []string {
	t.Helper()
	var keys []string
	if err := pool.QueryRow(ctx, `select array_agg(key order by key) from issues where project_key = $1`, project).Scan(&keys); err != nil {
		t.Fatalf("read every issue of %s: %v", project, err)
	}
	t.Logf("the widest scope: every issue of %s, %d issues", project, len(keys))
	return keys
}

// issueAlone is the issue of a narrow call: the issue of project with the lowest number that
// stands alone in its tree, with no parent and no child over issues.parent_key, and that a session
// wrote on, so the call reads a pair of issue_sessions at least. It is logged with the sessions
// that wrote on it; a project that holds no such issue fails t.
func issueAlone(t *testing.T, ctx context.Context, pool *store.Pool, project string) string {
	t.Helper()
	var key string
	var sessions int64
	err := pool.QueryRow(ctx, `
		select i.key, (select count(distinct e.actor->>'id') from events e where e.issue_key = i.key and `+sessionWroteSQL+`)
		from issues i
		where i.project_key = $1 and i.parent_key is null
			and not exists (select from issues c where c.parent_key = i.key)
			and exists (select from events e where e.issue_key = i.key and `+sessionWroteSQL+`)
		order by i.number, i.key
		limit 1`, project).Scan(&key, &sessions)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		t.Fatalf("%s holds no issue alone in its tree, with no parent and no child, that a session wrote on, so there is no narrow call to measure", project)
	case err != nil:
		t.Fatalf("find the issue of %s alone in its tree: %v", project, err)
	}
	t.Logf("the narrow call: %s, the issue of %s with the lowest number that has no parent and no child over issues.parent_key and that a session wrote on; %d sessions wrote on it", key, project, sessions)
	return key
}

// sessionWroteSQL is the condition an event e a session wrote meets, as main's two reads of the
// sessions' events test it (testdata/main-6fe28d84).
const sessionWroteSQL = `e.actor->>'kind' = 'session' and e.actor->>'id' is not null`

// keysArgument is the one argument statement was sent with, its keys, and fails t where it was
// sent with other arguments or with keys of another type. sentBy says who sent which statement, as
// each failure begins.
func keysArgument(t *testing.T, sentBy string, statement tracedStatement) []string {
	t.Helper()
	if len(statement.args) != 1 {
		t.Fatalf("%s %d arguments, want 1", sentBy, len(statement.args))
	}
	keys, ok := statement.args[0].([]string)
	if !ok {
		t.Fatalf("%s $1 of type %T, want []string", sentBy, statement.args[0])
	}
	return keys
}

// requireSameKeys fails t unless sent holds the keys of want, in any order. sentBy says who sent
// which statement, as the failure begins, and wanted what want is, as the failure ends.
func requireSameKeys(t *testing.T, sentBy string, sent, want []string, wanted string) {
	t.Helper()
	if !slices.Equal(slices.Sorted(slices.Values(sent)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("%s %d keys, %s", sentBy, len(sent), wanted)
	}
}

// headMigration is one migration file of this head's schema at or after this change's first.
type headMigration struct {
	version int
	name    string
}

// headMigrations are the embedded migrations from firstIssueSessionsMigration on, in version
// order, read from the migrations directory as versionBeforeIssueSessions reads it: the five this
// change adds, and each later migration of this head.
func headMigrations(t *testing.T) []headMigration {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join("..", "..", "store", "migrations"))
	if err != nil {
		t.Fatalf("read the migrations directory: %v", err)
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
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if version >= firstIssueSessionsMigration {
			found = append(found, headMigration{version: version, name: rest})
		}
	}
	slices.SortFunc(found, func(a, b headMigration) int { return a.version - b.version })
	if len(found) == 0 {
		t.Fatalf("no migration at or after %d", firstIssueSessionsMigration)
	}
	return found
}

// applyHeadMigrations applies this head's migrations on database and logs the wall time of each.
// The runner logs nothing for a single migration, so each is applied by itself, in version order,
// with Store.MigrateThrough, which applies what is not recorded up to the version and no more; the
// time of a call includes the runner's own preparation of its version table, a few milliseconds.
// A migration before the first of this change's that the database has not recorded is applied
// first and is not timed: on a seed of main 6fe28d84, these are the migrations main added after
// that commit with a version below the first of this change's.
func applyHeadMigrations(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	if err := database.MigrateThrough(ctx, versionBeforeIssueSessions(t)); err != nil {
		t.Fatalf("migrate through the version before this change's: %v", err)
	}
	migrations := headMigrations(t)
	var total time.Duration
	for _, migration := range migrations {
		started := time.Now()
		if err := database.MigrateThrough(ctx, migration.version); err != nil {
			t.Fatalf("migrate through %d (%s): %v", migration.version, migration.name, err)
		}
		took := time.Since(started)
		total += took
		t.Logf("migration %d_%s: %v wall", migration.version, migration.name, took.Round(time.Millisecond))
	}
	t.Logf("this head's %d migrations: %v wall in all", len(migrations), total.Round(time.Millisecond))
}

// fillLog is the slog handler the fill's log goes to while it runs: it keeps each record, which
// fillBatches reads back, and logs the line as it arrives, so an interrupted run leaves the
// batches it reached in the log. The fill logs through the default logger without With or
// WithGroup, so the derived handlers are the handler itself.
type fillLog struct {
	t        *testing.T
	recorder logtest.Recorder
}

func (h *fillLog) Enabled(context.Context, slog.Level) bool { return true }

func (h *fillLog) Handle(ctx context.Context, record slog.Record) error {
	if err := h.recorder.Handle(ctx, record); err != nil {
		return err
	}
	var line strings.Builder
	line.WriteString(record.Message)
	record.Attrs(func(attr slog.Attr) bool {
		fmt.Fprintf(&line, " %s=%v", attr.Key, attr.Value)
		return true
	})
	h.t.Logf("fill log %s %s", record.Time.UTC().Format(time.RFC3339Nano), line.String())
	return nil
}

func (h *fillLog) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *fillLog) WithGroup(string) slog.Handler { return h }

// fillBatch is one committed batch of the fill as its log line gives it: the retries it made for
// the table lock and its own duration.
type fillBatch struct {
	retries  int64
	duration time.Duration
}

// fillBatches are the committed batches the records hold, in order.
func fillBatches(records []slog.Record) []fillBatch {
	var batches []fillBatch
	for _, record := range records {
		if record.Message != fillBatchMessage {
			continue
		}
		var batch fillBatch
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "retries":
				batch.retries = attr.Value.Int64()
			case "duration":
				batch.duration = attr.Value.Duration()
			}
			return true
		})
		batches = append(batches, batch)
	}
	return batches
}

// fillIssueSessionsTimed runs store.FillIssueSessions at N = 5,000 and logs the whole fill's wall
// time, its rows written, its batches and its longest batch. The fill's own log line for each
// committed batch gives that batch's duration and its retries for the table lock (the lines are
// printed as they arrive, fillLog); the last batch, which reads no row and deletes the progress
// row, is not one of them, so the batches counted are the ones that read rows of events. A run
// whose fill wrote no row fails: the fill-row migration writes its progress row only where events
// held a row, and the seed holds about 1.25 million.
func fillIssueSessionsTimed(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	database.IssueSessionsFillRows = store.IssueSessionsFillBatch
	log := &fillLog{t: t}
	restore := logtest.Swap(t, log)
	started := time.Now()
	written, err := database.FillIssueSessions(ctx)
	took := time.Since(started)
	restore()
	if err != nil {
		t.Fatalf("fill issue_sessions: %v", err)
	}
	batches := fillBatches(log.recorder.Records())
	if written == 0 || len(batches) == 0 {
		t.Fatalf("the fill wrote %d rows in %d batches: its progress row was not there, so the events the seed wrote were not read", written, len(batches))
	}
	var longest time.Duration
	var retries int64
	for _, batch := range batches {
		longest = max(longest, batch.duration)
		retries += batch.retries
	}
	var finished bool
	for _, record := range log.recorder.Records() {
		finished = finished || record.Message == fillFinishedMessage
	}
	if !finished {
		t.Errorf("the fill's log holds no %q line", fillFinishedMessage)
	}
	var pairs int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from issue_sessions`).Scan(&pairs); err != nil {
		t.Fatalf("count issue_sessions: %v", err)
	}
	t.Logf("the issue_sessions fill at N = %d: %v wall, %d rows written, %d rows in the table, %d batches that read rows (the last one that reads none and ends the fill not counted), the longest %v, %d retries for the table lock",
		store.IssueSessionsFillBatch, took.Round(time.Millisecond), written, pairs, len(batches), longest.Round(time.Millisecond), retries)
}

// insertCostSessionPrefix starts the id of every session TestEventInsertCost writes as, so that its
// cleanup finds the events of every run, an interrupted one's too.
const insertCostSessionPrefix = "bench-insert-cost-"

// insertTrigger is the trigger this change adds to events for a session's event, whose cost
// TestEventInsertCost measures.
const insertTrigger = "events_issue_sessions_inserted"

// insertCostRounds is how many events each case of TestEventInsertCost writes and measures, and
// insertCostWarmup how many it writes first and leaves out, so the first call of a statement on the
// connection (its parse and the trigger function's first plan) is not counted.
const (
	insertCostRounds = 200
	insertCostWarmup = 5
)

// insertCostNeeds is the one sentence TestEventInsertCost fails with where the server does not
// record the statements a trigger runs.
const insertCostNeeds = "TestEventInsertCost needs the server to run pg_stat_statements with pg_stat_statements.track = all: " +
	"shared_preload_libraries must hold pg_stat_statements and pg_stat_statements.track must be all, so that every statement a trigger runs is recorded"

// insertCostCase is one of the four measurements of TestEventInsertCost: the first event of a
// session on an issue, or a later one, with the trigger enabled or disabled.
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

// TestEventInsertCost (ca-insert-cost) measures what this change's trigger adds to the write of an
// event, on the database TestStatementTimings leaves (or any database at this head's schema), which
// DISPATCH_BENCH_DATABASE_URL names; CI never sets it. It needs pg_stat_statements with
// pg_stat_statements.track = all, and fails with insertCostNeeds without it.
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
// last_event_at and updated_at): a rerun reads the same database. The test compares the issue's
// events and its pairs in issue_sessions with what it found, and fails where they differ.
func TestEventInsertCost(t *testing.T) {
	// Not parallel, for the reason TestStatementTimings gives.
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	if databaseURL == "" {
		t.Skip(benchtime.DatabaseURLEnv + " must name the seeded measurement database (cmd/dispatch-seed) at this build's schema, which TestStatementTimings leaves; CI leaves it unset")
	}
	commit := benchCommit(t)
	database := benchtime.OpenStore(t, databaseURL)
	ctx := t.Context()
	pool := database.Pool

	requireStatementStatistics(t, ctx, pool)
	requireInsertTrigger(t, ctx, pool)
	issue := chooseInsertCostIssue(t, ctx, pool)
	restoreInsertCostIssue(t, pool, issue)
	t.Logf("TestEventInsertCost: events are written on %s, which held %d events and %d pairs in issue_sessions; commit %s", issue.key, issue.events, issue.pairs, commit)

	broker := events.NewBroker()
	run := strconv.FormatInt(time.Now().UTC().Unix(), 36)
	var results []insertCostResult
	for _, c := range []insertCostCase{
		{name: "first event of a session on the issue", later: false, triggers: true},
		{name: "later event of a session on the issue", later: true, triggers: true},
		{name: "first event of a session on the issue", later: false, triggers: false},
		{name: "later event of a session on the issue", later: true, triggers: false},
	} {
		result := measureInsertCost(t, ctx, pool, broker, issue.key, run, c)
		logInsertCost(t, result, commit)
		results = append(results, result)
	}

	t.Logf("the summary table follows, unindented, as the pull request body takes it")
	fmt.Println()
	fmt.Println("| event | triggers | rounds | insert median ms | insert p95 ms | insert buffers a call | commit median ms | commit p95 ms | trigger's statement calls | rows a call | buffers a call | measured (UTC) | commit |")
	fmt.Println("| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- | --- |")
	at := time.Now().UTC().Format(time.RFC3339)
	for _, result := range results {
		state, calls, rows, buffers := triggerState(result.triggers), "-", "-", "-"
		if result.upsert != nil {
			calls = strconv.FormatInt(result.upsert.calls, 10)
			rows = fmt.Sprintf("%.3f", result.upsert.rowsPerCall())
			buffers = fmt.Sprintf("%.2f", result.upsert.buffersPerCall())
		}
		fmt.Printf("| %s | %s | %d | %.3f | %.3f | %.2f | %.3f | %.3f | %s | %s | %s | %s | %s |\n",
			result.name, state, len(result.appendTimes),
			milliseconds(medianTime(result.appendTimes)), milliseconds(percentileTime(result.appendTimes, 95)), result.insert.buffersPerCall(),
			milliseconds(medianTime(result.commitTimes)), milliseconds(percentileTime(result.commitTimes, 95)),
			calls, rows, buffers, at, commit)
	}
	fmt.Println()
}

// requireStatementStatistics fails t with insertCostNeeds unless the server tracks nested
// statements (pg_stat_statements.track = all, which is set only where the library is loaded) and
// pg_stat_statements can be created in the database and reset. The setting is read first, so a
// server that does not load the library is refused for that, not for the extension it cannot
// create. It leaves the counters of the database cleared.
func requireStatementStatistics(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	var track *string
	if err := pool.QueryRow(ctx, `select current_setting('pg_stat_statements.track', true)`).Scan(&track); err != nil {
		t.Fatalf("%s: read pg_stat_statements.track: %v", insertCostNeeds, err)
	}
	if track == nil || *track != "all" {
		got := "not set"
		if track != nil {
			got = strconv.Quote(*track)
		}
		t.Fatalf("%s; pg_stat_statements.track is %s", insertCostNeeds, got)
	}
	if _, err := pool.Exec(ctx, `create extension if not exists pg_stat_statements`); err != nil {
		t.Fatalf("%s: create extension pg_stat_statements: %v", insertCostNeeds, err)
	}
	if err := resetStatementStatistics(ctx, pool); err != nil {
		t.Fatalf("%s: %v", insertCostNeeds, err)
	}
}

// resetStatementStatistics clears pg_stat_statements' counters of this database alone.
func resetStatementStatistics(ctx context.Context, pool *store.Pool) error {
	if _, err := pool.Exec(ctx, `select pg_stat_statements_reset(0, (select oid from pg_database where datname = current_database()), 0)`); err != nil {
		return fmt.Errorf("reset pg_stat_statements: %w", err)
	}
	return nil
}

// requireInsertTrigger fails t unless events holds insertTrigger, enabled. A database at main's
// schema holds none; one a run of this test left disabled is told how to repair it, since the test
// cannot tell a trigger it disabled from one a person did.
func requireInsertTrigger(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	var enabled string
	err := pool.QueryRow(ctx, `select tgenabled::text from pg_trigger where tgrelid = 'events'::regclass and tgname = $1`, insertTrigger).Scan(&enabled)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		t.Fatalf("%s has no trigger %s on events: TestEventInsertCost measures this head's trigger, so it needs a database at this head's schema; run TestStatementTimings first, which migrates it",
			benchtime.DatabaseURLEnv, insertTrigger)
	case err != nil:
		t.Fatalf("read the trigger %s: %v", insertTrigger, err)
	}
	if enabled != "O" {
		t.Fatalf("the trigger %s on events is not enabled (tgenabled %q): an earlier run was interrupted while it was disabled. Run `alter table events enable trigger %s` and run again",
			insertTrigger, enabled, insertTrigger)
	}
}

// insertCostIssue is the issue TestEventInsertCost writes on, with what its row and its tables held
// before the first event.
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
func chooseInsertCostIssue(t *testing.T, ctx context.Context, pool *store.Pool) insertCostIssue {
	t.Helper()
	var issue insertCostIssue
	if err := pool.QueryRow(ctx, `
		select i.key, i.last_seq, i.last_event_at, i.last_event_at_seq, i.updated_at
		from issues i
		where i.project_key = (select project_key from issues group by project_key order by count(*) desc, project_key limit 1)
		order by (select count(*) from events e where e.issue_key = i.key), i.key
		limit 1`).Scan(&issue.key, &issue.lastSeq, &issue.lastEventAt, &issue.lastEventAtSeq, &issue.updatedAt); err != nil {
		t.Fatalf("choose the issue the events are written on: %v", err)
	}
	if err := pool.QueryRow(ctx, `select count(*) from events where issue_key = $1`, issue.key).Scan(&issue.events); err != nil {
		t.Fatalf("count the events of %s: %v", issue.key, err)
	}
	if err := pool.QueryRow(ctx, `select count(*) from issue_sessions where issue_key = $1`, issue.key).Scan(&issue.pairs); err != nil {
		t.Fatalf("count the pairs of %s: %v", issue.key, err)
	}
	return issue
}

// restoreInsertCostIssue registers the cleanup that leaves the database as TestEventInsertCost found
// it, which runs however the test ends: the trigger enabled, every event of the sessions it wrote as
// gone (with the trigger enabled, so issue_sessions follows through events_issue_sessions_deleted),
// and the issue's row as it was. It runs on a context of its own, since the test's is cancelled
// before a cleanup runs.
func restoreInsertCostIssue(t *testing.T, pool *store.Pool, issue insertCostIssue) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if _, err := pool.Exec(ctx, `alter table events enable trigger `+insertTrigger); err != nil {
			t.Errorf("enable the trigger %s again: %v", insertTrigger, err)
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Errorf("begin the cleanup: %v", err)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		tag, err := tx.Exec(ctx, `delete from events where issue_key = $1 and actor->>'id' like $2`, issue.key, insertCostSessionPrefix+"%")
		if err != nil {
			t.Errorf("delete the events the test wrote on %s: %v", issue.key, err)
			return
		}
		if _, err := tx.Exec(ctx, `
			update issues set last_seq = $2, last_event_at = $3, last_event_at_seq = $4, updated_at = $5 where key = $1`,
			issue.key, issue.lastSeq, issue.lastEventAt, issue.lastEventAtSeq, issue.updatedAt); err != nil {
			t.Errorf("put the row of %s back: %v", issue.key, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			t.Errorf("commit the cleanup: %v", err)
			return
		}
		var events, pairs int64
		if err := pool.QueryRow(ctx, `select (select count(*) from events where issue_key = $1), (select count(*) from issue_sessions where issue_key = $1)`, issue.key).Scan(&events, &pairs); err != nil {
			t.Errorf("count what is left on %s: %v", issue.key, err)
			return
		}
		t.Logf("cleanup: deleted %d events of the sessions this test writes as, and put the row of %s back; it holds %d events and %d pairs, and held %d and %d", tag.RowsAffected(), issue.key, events, pairs, issue.events, issue.pairs)
		if events != issue.events || pairs != issue.pairs {
			t.Errorf("%s holds %d events and %d pairs after the cleanup, and held %d and %d before the test", issue.key, events, pairs, issue.events, issue.pairs)
		}
	})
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
		_ = tx.Rollback(ctx)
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
func measureInsertCost(t *testing.T, ctx context.Context, pool *store.Pool, broker *events.Broker, issue, run string, c insertCostCase) insertCostResult {
	t.Helper()
	if !c.triggers {
		if _, err := pool.Exec(ctx, `alter table events disable trigger `+insertTrigger); err != nil {
			t.Fatalf("disable the trigger %s: %v", insertTrigger, err)
		}
		defer func() {
			if _, err := pool.Exec(context.Background(), `alter table events enable trigger `+insertTrigger); err != nil {
				t.Errorf("enable the trigger %s again: %v", insertTrigger, err)
			}
		}()
	}
	state := triggerState(c.triggers)
	t.Logf("TestEventInsertCost: %s, trigger %s: %d warm-up rounds, then %d counted", c.name, state, insertCostWarmup, insertCostRounds)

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
				t.Fatalf("write the first event of %s: %v", session, err)
			}
		}
	}
	for _, session := range sessions[:insertCostWarmup] {
		if _, _, err := appendRound(ctx, pool, broker, issue, session); err != nil {
			t.Fatalf("a warm-up round on %s: %v", session, err)
		}
	}
	if err := resetStatementStatistics(ctx, pool); err != nil {
		t.Fatalf("%v", err)
	}
	result := insertCostResult{insertCostCase: c}
	for _, session := range sessions[insertCostWarmup:] {
		appendTook, commitTook, err := appendRound(ctx, pool, broker, issue, session)
		if err != nil {
			t.Fatalf("a counted round on %s: %v", session, err)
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
		t.Fatalf("read pg_stat_statements: %v", err)
	}
	defer rows.Close()
	var all []statementStats
	for rows.Next() {
		var s statementStats
		if err := rows.Scan(&s.query, &s.toplevel, &s.calls, &s.rows, &s.hit, &s.read, &s.dirtied, &s.meanExecutionMillisecond); err != nil {
			t.Fatalf("read a row of pg_stat_statements: %v", err)
		}
		all = append(all, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read pg_stat_statements: %v", err)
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
	checkInsertCost(t, result)
	return result
}

// checkInsertCost fails t where the case's rows of pg_stat_statements say it did not measure what it
// names: no row of the insert, a trigger's statement with no row, one that ran other than once for
// each event, one that wrote more than a row a call or any row for a later event, or one that ran
// with the trigger disabled.
func checkInsertCost(t *testing.T, r insertCostResult) {
	t.Helper()
	what := fmt.Sprintf("%s, trigger %s", r.name, triggerState(r.triggers))
	if r.insert.calls == 0 {
		t.Fatalf("%s: pg_stat_statements has no row of Append's insert, so there is nothing to read the trigger's cost beside", what)
	}
	if r.insert.calls != insertCostRounds {
		t.Errorf("%s: pg_stat_statements counts %d calls of Append's insert, want %d", what, r.insert.calls, insertCostRounds)
	}
	if !r.triggers {
		if len(r.trigger) > 0 {
			t.Errorf("%s: pg_stat_statements holds %d statements that name issue_sessions (%q first) although the trigger was disabled", what, len(r.trigger), r.trigger[0].query)
		}
		return
	}
	if r.upsert == nil {
		t.Errorf("%s: pg_stat_statements has no row of the trigger's statement (an insert into public.issue_sessions) after %d events, which it records for a trigger's statement under track = all", what, insertCostRounds)
		return
	}
	if r.upsert.calls != insertCostRounds {
		t.Errorf("%s: the trigger's statement ran %d times for %d events, want once for each", what, r.upsert.calls, insertCostRounds)
	}
	if rows := r.upsert.rowsPerCall(); rows > 1 {
		t.Errorf("%s: the trigger's statement wrote %.3f rows a call, want at most 1", what, rows)
	}
	switch {
	case r.later && r.upsert.rows > 0:
		t.Errorf("%s: the trigger wrote %d rows for %d later events, want none: a later event's guard leaves the pair's row as it is", what, r.upsert.rows, insertCostRounds)
	case !r.later && r.upsert.rows != r.upsert.calls:
		t.Errorf("%s: the trigger wrote %d rows for %d first events, want one for each", what, r.upsert.rows, r.upsert.calls)
	}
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

// medianTime is the median of times, the mean of the two in the middle where their number is even.
func medianTime(times []time.Duration) time.Duration {
	sorted := slices.Clone(times)
	slices.Sort(sorted)
	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}
	return (sorted[middle-1] + sorted[middle]) / 2
}

// percentileTime is the nearest-rank percentile of times: the smallest time at or above percent of
// them.
func percentileTime(times []time.Duration, percent int) time.Duration {
	sorted := slices.Clone(times)
	slices.Sort(sorted)
	rank := (percent*len(sorted) + 99) / 100
	return sorted[max(rank, 1)-1]
}

// logInsertCost prints one case's readings: the Append and the Commit on the client, and the rows
// of pg_stat_statements for the insert, the commit and each statement a trigger ran.
func logInsertCost(t *testing.T, r insertCostResult, commit string) {
	t.Helper()
	state := triggerState(r.triggers)
	t.Logf("TestEventInsertCost: %s, trigger %s, %d rounds, at %s, commit %s:\n"+
		"  Append on the client (the owner lock, the insert and the issue's update in one round trip): median %.3f ms, p95 %.3f ms\n"+
		"  Commit on the client (the deferred triggers and the flush of the log): median %.3f ms, p95 %.3f ms\n"+
		"  Append's insert, pg_stat_statements: %d calls, %.3f ms mean, %.2f shared buffers a call (%d hit, %d read), %d dirtied, %.3f rows a call",
		r.name, state, len(r.appendTimes), time.Now().UTC().Format(time.RFC3339), commit,
		milliseconds(medianTime(r.appendTimes)), milliseconds(percentileTime(r.appendTimes, 95)),
		milliseconds(medianTime(r.commitTimes)), milliseconds(percentileTime(r.commitTimes, 95)),
		r.insert.calls, r.insert.meanExecutionMillisecond, r.insert.buffersPerCall(), r.insert.hit, r.insert.read, r.insert.dirtied, r.insert.rowsPerCall())
	if r.commit != nil {
		t.Logf("  COMMIT, pg_stat_statements: %d calls, %.3f ms mean, %.2f shared buffers a call", r.commit.calls, r.commit.meanExecutionMillisecond, r.commit.buffersPerCall())
	} else {
		t.Logf("  COMMIT, pg_stat_statements: no row (pg_stat_statements.track_utility is off?)")
	}
	for _, s := range r.trigger {
		t.Logf("  a statement naming issue_sessions, pg_stat_statements (toplevel %t): %d calls, %.3f rows a call, %.2f shared buffers a call (%d hit, %d read), %d dirtied, %.4f ms mean:\n    %s",
			s.toplevel, s.calls, s.rowsPerCall(), s.buffersPerCall(), s.hit, s.read, s.dirtied, s.meanExecutionMillisecond, normalizedSQL(s.query))
	}
}

// The median and the 95th percentile the insert-cost table prints are the nearest-rank and the
// middle ones: a list of 200 readings has its 95th percentile at the 190th, and its median is the
// mean of the 100th and 101st.
func TestInsertCostQuantiles(t *testing.T) {
	t.Parallel()
	times := make([]time.Duration, 0, 200)
	for i := 200; i >= 1; i-- {
		times = append(times, time.Duration(i)*time.Millisecond)
	}
	if got, want := medianTime(times), 100500*time.Microsecond; got != want {
		t.Errorf("the median of 1..200 ms is %v, want %v", got, want)
	}
	if got, want := percentileTime(times, 95), 190*time.Millisecond; got != want {
		t.Errorf("the 95th percentile of 1..200 ms is %v, want %v", got, want)
	}
	if got, want := medianTime(times[:3]), 199*time.Millisecond; got != want {
		t.Errorf("the median of 200, 199, 198 ms is %v, want %v", got, want)
	}
	if got, want := percentileTime(times[:1], 95), 200*time.Millisecond; got != want {
		t.Errorf("the 95th percentile of one reading is %v, want that reading, %v", got, want)
	}
	if times[0] != 200*time.Millisecond {
		t.Errorf("the quantiles sorted their caller's list: it starts with %v", times[0])
	}
}

// TestTheBufferGateFailsWhereTheNewTextReadsNoFewerThanMains holds TestStatementTimings' gate to
// its words: the new statement must read fewer shared buffers at its top node than main's text
// under each plan it is judged under, so a plan where it reads as many, or more, is a failure of
// its own, and one plan below main's does not cover the other. A read that runs custom plans only
// is judged under its custom plan alone, and its generic plan is recorded and not judged. The
// controls are those readings: equal, above, and one plan below with the other not, each of which
// must be reported; and, for a read of custom plans only, as many under the custom plan, which must
// be reported, and more under the generic plan alone, which must not.
func TestTheBufferGateFailsWhereTheNewTextReadsNoFewerThanMains(t *testing.T) {
	t.Parallel()
	reading := func(shared int64) benchtime.PlanBuffers { return benchtime.PlanBuffers{Hit: shared - 1, Read: 1} }
	buffers := func(custom, generic int64) benchtime.Buffers {
		return benchtime.Buffers{ForValues: reading(custom), Generic: reading(generic)}
	}
	main := buffers(289, 289)
	if failures := buffersNotBelow("readStatusMarks", main, buffers(140, 145), false); len(failures) != 0 {
		t.Errorf("a statement reading 140 and 145 buffers against main's 289 is reported: %v", failures)
	}
	for _, control := range []struct {
		name          string
		head          benchtime.Buffers
		customOnly    bool
		failingPlans  []string
		readingsBelow string
	}{
		{"as many buffers under both plans", buffers(289, 289), false, []string{"custom", "generic"}, "none"},
		{"more buffers under both plans", buffers(300, 400), false, []string{"custom", "generic"}, "none"},
		{"fewer under the custom plan alone", buffers(100, 289), false, []string{"generic"}, "the custom plan"},
		{"fewer under the generic plan alone", buffers(289, 100), false, []string{"custom"}, "the generic plan"},
		{"a read of custom plans only, as many under the custom plan", buffers(289, 100), true, []string{"custom"}, "the generic plan, which is not judged"},
		{"a read of custom plans only, more under the generic plan alone", buffers(100, 400), true, nil, "the custom plan"},
	} {
		read := "readAskTurns"
		if control.customOnly {
			read = "readSessionIssues"
		}
		failures := buffersNotBelow(read, main, control.head, control.customOnly)
		if len(failures) != len(control.failingPlans) {
			t.Errorf("%s (below main's under %s): %d plans are reported, want %d: %v", control.name, control.readingsBelow, len(failures), len(control.failingPlans), failures)
			continue
		}
		for number, plan := range control.failingPlans {
			if !strings.Contains(failures[number], "under the "+plan+" plan") {
				t.Errorf("%s: failure %d is %q, want one for the %s plan", control.name, number+1, failures[number], plan)
			}
		}
	}
}

// TestTheKeysOnlyComparisonFailsWhereTheNewTextReadsMore holds overKeysOnly to its words. Where
// the keys-only plan reads more rows of issue_sessions than its answer, as a sequential scan that
// filters by the keys does, the new statement must read fewer shared buffers: fewer passes and as
// many fails. Where the keys-only plan reads its answer's rows alone, through an index, the new
// statement may read the keys-only text's median run's buffers plus the spread of its runs: with a
// spread of 0, as many passes and one more fails; with a spread of 2, two more pass and three more
// fail. A keys-only side of fewer than three runs has no measured spread, so it is unproven and
// fails.
func TestTheKeysOnlyComparisonFailsWhereTheNewTextReadsMore(t *testing.T) {
	t.Parallel()
	// runs are one run for each of shared of a plan whose one node, node, reads issue_sessions,
	// answers 120 rows and removes removed rows by its Filter.
	runs := func(node string, removed int, shared ...int64) []benchtime.PlanBuffers {
		var all []benchtime.PlanBuffers
		for _, buffers := range shared {
			all = append(all, benchtime.PlanBuffers{Hit: buffers, Rows: 120, Plan: []byte(fmt.Sprintf(
				`{"Node Type": %q, "Relation Name": "issue_sessions", "Actual Rows": 120, "Actual Loops": 1, "Rows Removed by Filter": %d, "Shared Hit Blocks": %d}`,
				node, removed, buffers))})
		}
		return all
	}
	sequentialScan := runs("Seq Scan", 180, 100, 100, 100)
	indexPlan := runs("Index Only Scan", 0, 20, 20, 20)
	spreadIndexPlan := runs("Index Only Scan", 0, 19, 21, 20)
	head := func(shared int64) []benchtime.PlanBuffers { return runs("Bitmap Heap Scan", 0, shared, shared, shared) }
	for _, control := range []struct {
		name           string
		keysOnly, head []benchtime.PlanBuffers
		fails          bool
	}{
		{"fewer buffers than the keys-only sequential scan", sequentialScan, head(99), false},
		{"as many buffers as the keys-only sequential scan", sequentialScan, head(100), true},
		{"one more buffer than the keys-only index plan, whose spread is 0", indexPlan, head(21), true},
		{"as many buffers as the keys-only index plan, whose spread is 0", indexPlan, head(20), false},
		{"the keys-only index plan's median plus its spread of 2", spreadIndexPlan, head(22), false},
		{"one more than the keys-only index plan's median plus its spread of 2", spreadIndexPlan, head(23), true},
		{"the keys-only text read in two runs, so its spread is not measured", indexPlan[:2], head(20), true},
	} {
		failure := overKeysOnly(t, "readSessionIssues", control.keysOnly, control.head)
		if fails := failure != ""; fails != control.fails {
			t.Errorf("%s: the comparison fails %t, want %t (%q)", control.name, fails, control.fails, failure)
		}
	}
}
