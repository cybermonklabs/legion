package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// pgTextArrayLiteral formats values as a PostgreSQL text[] literal for EXECUTE in GenericPlan.
func pgTextArrayLiteral(values []string) string {
	escaped := make([]string, len(values))
	for i, v := range values {
		escaped[i] = `"` + strings.ReplaceAll(strings.ReplaceAll(v, `\`, `\\`), `"`, `\"`) + `"`
	}
	return "'{" + strings.Join(escaped, ",") + "}'::text[]"
}

// rowsReadByTable returns, for each relation scanned in plan, the total rows read across every scan
// node naming that relation: Rows*Loops + RowsRemovedByFilter*Loops + RowsRemovedByIndexRecheck*Loops.
func rowsReadByTable(t testing.TB, plan json.RawMessage) (answerRows int64, byTable map[string]int64) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	if len(nodes) == 0 {
		t.Fatalf("empty plan: %s", plan)
	}
	answerRows = int64(math.Round(nodes[0].Rows * nodes[0].Loops))
	byTable = map[string]int64{}
	for _, node := range nodes {
		if node.Relation == "" {
			continue
		}
		read := int64(math.Round(
			node.Rows*node.Loops +
				node.RowsRemovedByFilter*node.Loops +
				node.RowsRemovedByIndexRecheck*node.Loops,
		))
		byTable[node.Relation] += read
	}
	return answerRows, byTable
}

// checkBoundedRead holds one analyzed plan to R1's three bounds: no scan without an index
// condition, rows read per scanned table equal to the answer's rows, and no scan of events for
// statements moved to issue_sessions. Failures are reported through Errorf so RequireControlFails
// can test the same check against main's statements.
func checkBoundedRead(t testing.TB, name, mode string, plan json.RawMessage, forbidEvents bool) map[string]int64 {
	t.Helper()
	if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
		t.Errorf("%s (%s): scans without an index condition: %v\n%s", name, mode, unkeyed, explaintest.Outline(t, plan))
	}
	answerRows, byTable := rowsReadByTable(t, plan)
	if len(byTable) == 0 {
		t.Errorf("%s (%s): plan scanned no relation\n%s", name, mode, explaintest.Outline(t, plan))
	}
	if forbidEvents && byTable["events"] > 0 {
		t.Errorf("%s (%s): read %d rows of events, want 0 (moved to issue_sessions)\n%s",
			name, mode, byTable["events"], explaintest.Outline(t, plan))
	}
	for _, table := range slices.Sorted(maps.Keys(byTable)) {
		if byTable[table] != answerRows {
			t.Errorf("%s (%s): read %d rows of %s, want %d (the answer's rows)\n%s",
				name, mode, byTable[table], table, answerRows, explaintest.Outline(t, plan))
		}
	}
	return byTable
}

// readBoundsNow is the moment TestEachFactsReadReadsItsTablesThroughAnIndex reads the measured
// fixture at.
var readBoundsNow = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

// readBoundsBaseAt is the measured fixture's first moment, 48 hours before its read.
var readBoundsBaseAt = readBoundsNow.Add(-48 * time.Hour)

// readBoundsBaselineTemplate writes and analyzes the baseline once before the tests. Its clones
// keep all 500 OTHER issues, 10,000 OTHER events and the measured tree's initial events and stats.
var readBoundsBaselineTemplate = storetest.Filled{
	Key:  "the bounded facts reads baseline",
	Fill: writeReadBoundsBaseline,
}

func writeReadBoundsBaseline(ctx context.Context, database *store.Store) error {
	var fillErr error
	exec := func(what, sql string, args ...any) {
		if fillErr != nil {
			return
		}
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			fillErr = fmt.Errorf("%s: %w", what, err)
		}
	}
	// Baseline unrelated data: 500 issues × 10 sessions (5,000 issue_sessions rows) and 10,000
	// events (including 1,000 ask-turn and 1,000 status-mark events).
	exec("seed OTHER project", `insert into projects (key, name, default_assignee) values ('OTHER', 'OTHER', 'alice')`)
	exec("seed 500 OTHER issues", `
		insert into issues (key, project_key, number, title, status, rank, last_seq, created_by, created_at)
		select 'OTHER-' || g, 'OTHER', g, 'Baseline ' || g, 'in_progress', lpad(g::text, 5, '0'), 20,
			'{"kind":"user","id":"alice"}'::jsonb, $1::timestamptz + (g * interval '1 minute')
		from generate_series(1, 500) as g`, readBoundsBaseAt)
	exec("seed 10,000 OTHER events", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select
			'OTHER-' || i,
			s,
			case
				when s = 1 then 'issue.created'
				when s = 2 then 'issue.updated'
				when s = 3 then 'ask.opened'
				when s = 4 then 'ask.answered'
				else 'comment.created'
			end,
			case
				when s <= 10 then jsonb_build_object('kind', 'session', 'id', 's-other-' || i || '-' || s)
				else '{"kind":"user","id":"alice"}'::jsonb
			end,
			case
				when s = 1 then '{"status":"triage"}'::jsonb
				when s = 2 then '{"status":"in_progress"}'::jsonb
				when s in (3, 4) then jsonb_build_object('id', 'other-ask-' || i)
				else '{}'::jsonb
			end,
			false,
			$1::timestamptz + ((i * 20 + s) * interval '1 second')
		from generate_series(1, 500) as i, generate_series(1, 20) as s`, readBoundsBaseAt)

	// Measured tree in project MEAS: root MEAS-1, target child MEAS-2, sibling child MEAS-3 (which
	// starts with 10 events and grows to 10,010).
	exec("seed MEAS project", `insert into projects (key, name, default_assignee) values ('MEAS', 'MEAS', 'alice')`)
	exec("seed MEAS issues", `
		insert into issues (key, project_key, number, title, status, rank, parent_key, last_seq, created_by, created_at) values
			('MEAS-1', 'MEAS', 1, 'Root', 'in_progress', 'a', null, 4, '{"kind":"user","id":"alice"}'::jsonb, $1),
			('MEAS-2', 'MEAS', 2, 'Target', 'in_progress', 'b', 'MEAS-1', 6, '{"kind":"user","id":"alice"}'::jsonb, $1 + interval '1 minute'),
			('MEAS-3', 'MEAS', 3, 'Sibling', 'in_progress', 'c', 'MEAS-1', 10, '{"kind":"user","id":"alice"}'::jsonb, $1 + interval '2 minutes')`,
		readBoundsBaseAt)

	exec("seed MEAS-1 and MEAS-2 events", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('MEAS-1', 1, 'issue.created', '{"kind":"user","id":"alice"}'::jsonb, '{"status":"triage"}'::jsonb, false, $1),
			('MEAS-1', 2, 'comment.created', '{"kind":"session","id":"s-meas-1-arch","origin":{"session_title":"Legion architect · MEAS-1"}}'::jsonb, '{}'::jsonb, false, $1 + interval '1 minute'),
			('MEAS-1', 3, 'issue.updated', '{"kind":"session","id":"s-meas-1-arch"}'::jsonb, '{"status":"in_progress"}'::jsonb, false, $1 + interval '2 minutes'),
			('MEAS-1', 4, 'comment.created', '{"kind":"session","id":"s-meas-1-plan","origin":{"session_title":"Legion planner · MEAS-1"}}'::jsonb, '{}'::jsonb, false, $1 + interval '3 minutes'),
			('MEAS-2', 1, 'issue.created', '{"kind":"session","id":"s-meas-1-arch"}'::jsonb, '{"status":"triage","parent":"MEAS-1"}'::jsonb, false, $1 + interval '4 minutes'),
			('MEAS-2', 2, 'comment.created', '{"kind":"session","id":"s-meas-2-impl","origin":{"session_title":"Legion implementer · MEAS-2"}}'::jsonb, '{}'::jsonb, false, $1 + interval '5 minutes'),
			('MEAS-2', 3, 'issue.updated', '{"kind":"session","id":"s-meas-2-impl"}'::jsonb, '{"status":"in_progress"}'::jsonb, false, $1 + interval '6 minutes'),
			('MEAS-2', 4, 'ask.opened', '{"kind":"session","id":"s-meas-2-impl"}'::jsonb, '{"id":"meas-ask-1"}'::jsonb, false, $1 + interval '7 minutes'),
			('MEAS-2', 5, 'ask.answered', '{"kind":"user","id":"alice"}'::jsonb, '{"id":"meas-ask-1"}'::jsonb, false, $1 + interval '8 minutes'),
			('MEAS-2', 6, 'comment.created', '{"kind":"session","id":"s-meas-2-rev","origin":{"session_title":"Legion reviewer · MEAS-2"}}'::jsonb, '{}'::jsonb, false, $1 + interval '9 minutes')`,
		readBoundsBaseAt)

	// Sibling MEAS-3 starts with 10 events: 1 status mark, 1 session event by s-meas-3-impl, and 8
	// person comments.
	exec("seed MEAS-3 initial 10 events", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select
			'MEAS-3',
			s,
			case when s = 1 then 'issue.created' else 'comment.created' end,
			case
				when s = 2 then '{"kind":"session","id":"s-meas-3-impl","origin":{"session_title":"Legion implementer · MEAS-3"}}'::jsonb
				else '{"kind":"user","id":"alice"}'::jsonb
			end,
			case when s = 1 then '{"status":"triage"}'::jsonb else '{}'::jsonb end,
			false,
			$1::timestamptz + ((20 + s) * interval '1 minute')
		from generate_series(1, 10) as s`, readBoundsBaseAt)
	exec("analyze baseline", `analyze events, issue_sessions`)
	return fillErr
}

// TestEachFactsReadReadsItsTablesThroughAnIndex (R1, ca-plan): over a baseline of 500 unrelated
// issues × 10 sessions (5,000 issue_sessions rows) and 10,000 events (including 1,000 ask-turn and
// 1,000 status-mark events) beside a measured tree, each of the four rewritten statements traced
// from a narrow metrics.ReadIssues:
//
//   - runs under both the planner's default choice with values (AnalyzedPlanUnder, settings = nil)
//     and its generic plan (AnalyzedGenericPlan, no extra settings) with no ScansWithoutIndexCond;
//   - reads rows equal to its answer's rows table by table (the sum of Rows*Loops,
//     RowsRemovedByFilter*Loops and RowsRemovedByIndexRecheck*Loops of each scan), with
//     readSessionIssues and readRoleEvents reading no row of events;
//   - reads the exact same rows of each table when a sibling issue of the tree grows from 10 events
//     to 10,010 (5,000 person comments and 5,000 repeated comments of a session already on it).
//
// Control: main's four frozen statements (testdata/main-6fe28d84/) on the same fixture, in a
// rolled-back transaction that first drops the two new partial indexes, read 10,000 more rows of
// events and fail this test's check.
func TestEachFactsReadReadsItsTablesThroughAnIndex(t *testing.T) {
	ctx := t.Context()
	database := storetest.OpenFilled(t, readBoundsBaselineTemplate)

	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}

	// Verify baseline counts.
	var eventCount, pairCount, askCount, statusCount int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from events`).Scan(&eventCount); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from issue_sessions`).Scan(&pairCount); err != nil {
		t.Fatalf("count issue_sessions: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from events where type = any($1)`, askTurnEventTypes).Scan(&askCount); err != nil {
		t.Fatalf("count ask turns: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from events where type like 'issue.%' and payload->>'status' is not null`).Scan(&statusCount); err != nil {
		t.Fatalf("count status marks: %v", err)
	}
	if pairCount < 5000 || eventCount < 10000 || askCount < 1000 || statusCount < 1000 {
		t.Fatalf("baseline too small: events=%d issue_sessions=%d ask_turns=%d status_marks=%d",
			eventCount, pairCount, askCount, statusCount)
	}

	// Trace one narrow ReadIssues and locate all four new statements by their normalized SQL.
	tracer := &metricsStatementTracer{}
	tracedPool := storetest.Traced(t, database.Pool, tracer, nil)
	if _, err := ReadIssues(ctx, tracedPool, "MEAS", []string{"MEAS-2"}, nil, readBoundsNow); err != nil {
		t.Fatalf("ReadIssues: %v", err)
	}

	type readSpec struct {
		name         string
		headSQL      string
		mainFile     string
		mainSQL      string
		forbidEvents bool
		hasTypesArg  bool
		traced       tracedStatement
		keys         []string
	}
	specs := []readSpec{
		{name: "readSessionIssues", headSQL: headReadSessionIssuesSQL, mainFile: "read_session_issues.sql", forbidEvents: true},
		{name: "readRoleEvents", headSQL: headReadRoleEventsSQL, mainFile: "read_role_events.sql", forbidEvents: true},
		{name: "readAskTurns", headSQL: headReadAskTurnsSQL, mainFile: "read_ask_turns.sql", hasTypesArg: true},
		{name: "readStatusMarks", headSQL: headReadStatusMarksSQL, mainFile: "read_status_marks.sql"},
	}
	for i := range specs {
		specs[i].traced = tracer.find(t, "ReadIssues", specs[i].headSQL)
		if len(specs[i].traced.args) != 1 {
			t.Fatalf("%s: expected 1 argument, got %d", specs[i].name, len(specs[i].traced.args))
		}
		keys, ok := specs[i].traced.args[0].([]string)
		if !ok {
			t.Fatalf("%s: argument $1 is %T, want []string", specs[i].name, specs[i].traced.args[0])
		}
		if !slices.Contains(keys, "MEAS-3") {
			t.Fatalf("%s: traced keys %v do not include sibling MEAS-3", specs[i].name, keys)
		}
		specs[i].keys = keys
		specs[i].mainSQL = readMainStatement(t, specs[i].mainFile)
	}

	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire connection for generic plans: %v", err)
	}
	defer conn.Release()

	explainHead := func(spec readSpec, runTag string) (custom, generic json.RawMessage) {
		t.Helper()
		custom = explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, spec.traced.sql, nil, spec.traced.args...)
		generic = explaintest.AnalyzedGenericPlan(
			t, ctx, conn,
			"head_"+spec.name+"_"+runTag,
			spec.traced.sql,
			[]string{"text[]"},
			[]string{pgTextArrayLiteral(spec.keys)},
		)
		return custom, generic
	}

	type readPlans struct{ custom, generic json.RawMessage }
	explainMain := func(runTag string) map[string]readPlans {
		t.Helper()
		plans := make(map[string]readPlans, len(specs))
		runOnMainSchema(t, ctx, database.Pool, func(tx pgx.Tx) {
			for _, spec := range specs {
				args := slices.Clone(spec.traced.args)
				params := []string{"text[]"}
				literals := []string{pgTextArrayLiteral(spec.keys)}
				if spec.hasTypesArg {
					args = append(args, askTurnEventTypes)
					params = append(params, "text[]")
					literals = append(literals, pgTextArrayLiteral(askTurnEventTypes))
				}
				plans[spec.name] = readPlans{
					custom:  explaintest.AnalyzedPlanUnder(t, ctx, tx, spec.mainSQL, nil, args...),
					generic: explaintest.AnalyzedGenericPlan(t, ctx, tx, "main_"+spec.name+"_"+runTag, spec.mainSQL, params, literals),
				}
			}
		})
		return plans
	}

	// Run 1: sibling MEAS-3 holds 10 events.
	type modeTables struct {
		custom  map[string]int64
		generic map[string]int64
	}
	headRun1 := map[string]modeTables{}
	mainRun1Events := map[string][2]int64{}
	mainRun1 := explainMain("run1")

	for _, spec := range specs {
		customPlan, genericPlan := explainHead(spec, "run1")
		headRun1[spec.name] = modeTables{
			custom:  checkBoundedRead(t, spec.name+" (run 1)", "custom", customPlan, spec.forbidEvents),
			generic: checkBoundedRead(t, spec.name+" (run 1)", "generic", genericPlan, spec.forbidEvents),
		}

		mainCustom, mainGeneric := mainRun1[spec.name].custom, mainRun1[spec.name].generic
		_, mcTables := rowsReadByTable(t, mainCustom)
		_, mgTables := rowsReadByTable(t, mainGeneric)
		mainRun1Events[spec.name] = [2]int64{mcTables["events"], mgTables["events"]}
	}

	// Grow sibling MEAS-3 from 10 events to 10,010: 5,000 person comments and 5,000 repeated
	// comments by s-meas-3-impl (later than its first event, so no new pair and no answer row).
	exec("add 10,000 non-answer events on sibling MEAS-3", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select
			'MEAS-3',
			10 + g,
			'comment.created',
			case
				when g <= 5000 then '{"kind":"user","id":"alice"}'::jsonb
				else '{"kind":"session","id":"s-meas-3-impl"}'::jsonb
			end,
			'{}'::jsonb,
			false,
			$1::timestamptz + interval '30 minutes' + (g * interval '1 second')
		from generate_series(1, 10000) as g`, readBoundsBaseAt)
	exec("advance MEAS-3 last_seq", `update issues set last_seq = 10010 where key = 'MEAS-3'`)
	exec("analyze after sibling growth", `analyze events, issue_sessions`)

	// Run 2: sibling MEAS-3 holds 10,010 events. Every new statement must still pass its single-run
	// bounds and read the exact same rows of every table as in run 1.
	mainRun2 := explainMain("run2")
	for _, spec := range specs {
		customPlan, genericPlan := explainHead(spec, "run2")
		gotCustom := checkBoundedRead(t, spec.name+" (run 2)", "custom", customPlan, spec.forbidEvents)
		gotGeneric := checkBoundedRead(t, spec.name+" (run 2)", "generic", genericPlan, spec.forbidEvents)

		if !maps.Equal(gotCustom, headRun1[spec.name].custom) {
			t.Errorf("%s (custom): rows read grew from %v to %v after adding 10,000 sibling events",
				spec.name, headRun1[spec.name].custom, gotCustom)
		}
		if !maps.Equal(gotGeneric, headRun1[spec.name].generic) {
			t.Errorf("%s (generic): rows read grew from %v to %v after adding 10,000 sibling events",
				spec.name, headRun1[spec.name].generic, gotGeneric)
		}
		t.Logf("%s: rows read stayed %v (custom) and %v (generic) across +10,000 sibling events",
			spec.name, gotCustom, gotGeneric)

		// Control: main's frozen text on main's schema reads 10,000 more rows of events and fails
		// our bounded-read check.
		mainCustom, mainGeneric := mainRun2[spec.name].custom, mainRun2[spec.name].generic
		for idx, planMode := range []struct {
			label string
			plan  json.RawMessage
		}{
			{"custom", mainCustom},
			{"generic", mainGeneric},
		} {
			_, run2Tables := rowsReadByTable(t, planMode.plan)
			delta := run2Tables["events"] - mainRun1Events[spec.name][idx]
			// With 10,010 sibling events added to a 10,020-row baseline, main's generic plan reads
			// 10,000 more rows via events' issue index, and its custom plan may even switch to a
			// Seq Scan over all 20,020 rows; either grows by at least 10,000 rows of events.
			if delta < 10000 {
				t.Errorf("control main %s (%s): events rows read grew by %d (from %d to %d), want at least 10000",
					spec.name, planMode.label, delta, mainRun1Events[spec.name][idx], run2Tables["events"])
			}
			explaintest.RequireControlFails(
				t,
				"main "+spec.name+" ("+planMode.label+")",
				"main's frozen statement on main's schema",
				"a bounded read from one that scans all 10,000 non-answer sibling events",
				planMode.plan,
				func(tb testing.TB) {
					got := checkBoundedRead(tb, "main "+spec.name, planMode.label, planMode.plan, spec.forbidEvents)
					if got["events"] != mainRun1Events[spec.name][idx] {
						tb.Errorf("main %s (%s): events rows read grew from %d to %d",
							spec.name, planMode.label, mainRun1Events[spec.name][idx], got["events"])
					}
				},
			)
		}
	}
}

// The keys-only statements of the two reads of issue_sessions, the text the pull request's base
// sends: each reads the pairs of its keys with no lower bound of them and is sent with no
// custom-plan setting before it. They are the control of the widest scope.
const (
	keysOnlyReadSessionIssuesSQL = `select issue_key, session_id from issue_sessions where issue_key = any($1::text[])`
	keysOnlyReadRoleEventsSQL    = `select issue_key, session_id, first_at from issue_sessions where issue_key = any($1::text[])`
)

// headCustomPlanSetting is the setting the batch of each of the two reads of issue_sessions queues
// before its statement, as legion/phase_work.go queues it.
const headCustomPlanSetting = `set local plan_cache_mode = force_custom_plan`

// The widest scope's fixture (widestScopeTemplate): project widestProject holds widestKeys issues
// and 41% of issue_sessions' rows, as INFRA holds about 41% of production's, and each of
// widestOtherProjects holds widestOtherKeys issues' pairs. Issue g of a project has 1 + (7g mod 15)
// pairs, eight a key on average. widestProject's issues 1 to widestTreeSize are its largest tree,
// a binary tree under issue 1 (the parent of g is g/2); the issues after it are trees of five under
// the first of each five; and its last issue stands alone in its tree (widestAlone).
//
// The size is the one the plans need with a margin. At every key of widestProject, under the
// planner's default settings after ANALYZE on PostgreSQL 18.7, the keys-only statements plan a
// Seq Scan of issue_sessions at every size, and the head's a Bitmap Heap Scan from 1,512 pairs on;
// below that its plan is a Seq Scan at most sizes (1,010, 1,330 and 1,435 pairs; 1,232 not). The
// planner's estimate of the head's best plan without an index is over its bitmap scan's by 2.6% at
// 1,512 pairs, 7.5% at 2,027, 12.1% at 2,976, 14.5% at 5,880, 16.0% at 11,772, 17.1% at 22,511
// and 16.9% at 182,032. The fixture's 11,772 pairs take that full margin and stay under the 30,000
// rows ANALYZE samples, so it reads every row and its statistics are the same on every run.
const (
	widestProject   = "LARGE"
	widestKeys      = 600
	widestOtherKeys = 216
	widestTreeSize  = 40
)

var (
	widestOtherProjects = []string{"ALPHA", "BRAVO", "ROMEO", "ZULU"}
	// widestAlone is the issue of widestProject that stands alone in its tree.
	widestAlone = fmt.Sprintf("%s-%d", widestProject, widestKeys)
	// widestAt is the fixture's first moment; the callers read it a day later.
	widestAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
)

// widestScopeTemplate writes the widest scope's fixture once, before the tests that clone it
// (TestMain), and analyzes issue_sessions there, so each clone plans with the same statistics.
var widestScopeTemplate = storetest.Filled{
	Key:  "the widest scope of the issue_sessions reads",
	Fill: writeWidestScope,
}

// widestScopeAtProductionsIndexDensity is widestScopeTemplate with issue_sessions_pkey as sparse as
// production's. On 2026-12-12 at 06:23Z production's issue_sessions held 188,592 rows
// (pg_class.reltuples) and its primary key 2,477 pages, 76 rows a page: the trigger inserts the
// pairs of later events into the key's pages out of key order, and a page it splits stays part
// empty. writeWidestScope inserts its pairs in key order, so its primary key holds about 119 rows a
// page. This template rebuilds the key at fillfactor 58, about 78 rows a page, and analyzes
// issue_sessions again; the heap, its rows and its visibility are writeWidestScope's.
var widestScopeAtProductionsIndexDensity = storetest.Filled{
	Key:  "the widest scope of the issue_sessions reads, its primary key as sparse as production's",
	Fill: writeWidestScopeAtProductionsIndexDensity,
}

// writeWidestScopeAtProductionsIndexDensity writes widestScopeAtProductionsIndexDensity: the widest
// scope's fixture, then its primary key rebuilt as sparse as production's, then a new ANALYZE.
func writeWidestScopeAtProductionsIndexDensity(ctx context.Context, database *store.Store) error {
	if err := writeWidestScope(ctx, database); err != nil {
		return err
	}
	for _, statement := range []string{
		`alter index issue_sessions_pkey set (fillfactor = 58)`,
		`reindex index issue_sessions_pkey`,
		`analyze issue_sessions`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return nil
}

// writeWidestScope writes the projects, widestProject's issues with their trees, and every
// project's pairs straight into issue_sessions, which no foreign key ties to issues, since the
// reads under test read the pairs of widestProject's issues alone. The pairs go in in key order,
// as the boot fill writes them, but for a twentieth of them that go in after the rest in no order,
// as the trigger writes the pairs of later events. Autovacuum stays off issue_sessions, so no
// vacuum sets its visibility map between the fill and a clone: the table is analyzed and holds no
// all-visible page, the state the keys-only statements plan their sequential scan in. With every
// page all-visible the keys-only readSessionIssues plans an index-only scan of its keys instead,
// and the fixture would hold no sequential scan for the control to fail on.
func writeWidestScope(ctx context.Context, database *store.Store) error {
	statements := []struct {
		what, sql string
		args      []any
	}{
		{"write the projects", `insert into projects (key, name, default_assignee) select p, p, 'alice' from unnest($1::text[]) as p`,
			[]any{append([]string{widestProject}, widestOtherProjects...)}},
		{"write the issues of " + widestProject, `
			insert into issues (key, project_key, number, title, status, rank, parent_key, last_seq, created_by, created_at)
			select $1 || '-' || g, $1, g, 'Issue ' || g, 'in_progress', lpad(g::text, 5, '0'),
				case
					when g between 2 and $3 then $1 || '-' || (g / 2)
					when g > $3 and g < $2 and (g - $3 - 1) % 5 <> 0 then $1 || '-' || (g - (g - $3 - 1) % 5)
				end,
				0, '{"kind":"user","id":"alice"}'::jsonb, $4::timestamptz + g * interval '1 minute'
			from generate_series(1, $2::int) as g`,
			[]any{widestProject, widestKeys, widestTreeSize, widestAt}},
		{"keep autovacuum off issue_sessions", `alter table issue_sessions set (autovacuum_enabled = false)`, nil},
		{"write every project's pairs", `
			insert into issue_sessions (issue_key, session_id, first_at)
			select key, session, first_at from (
				select p.project || '-' || g as key, md5(p.project || '-' || g || '/' || s)::uuid::text as session,
					$3::timestamptz + (g * 16 + s) * interval '1 second' as first_at,
					abs(hashtext(p.project || '-' || g || '/' || s)) as h
				from (select $1::text as project, $2::int as issues
					union all select other, $4::int from unnest($5::text[]) as other) as p,
					generate_series(1, p.issues) as g, generate_series(1, 1 + (g * 7) % 15) as s
			) as pairs
			order by case when h % 20 = 0 then h else 0 end, key`,
			[]any{widestProject, widestKeys, widestAt, widestOtherKeys, widestOtherProjects}},
		{"analyze issue_sessions", `analyze issue_sessions`, nil},
	}
	for _, statement := range statements {
		if _, err := database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			return fmt.Errorf("%s: %w", statement.what, err)
		}
	}
	return nil
}

// widestScope is the widest scope's fixture as a test reads it: every key of widestProject, the
// keys of its largest tree and the issue alone in its tree.
type widestScope struct {
	keys, tree []string
}

// openWidestScope clones template, widestScopeTemplate or a variant of it, and fails t unless the
// clone holds what writeWidestScope's doc says: several projects, widestProject's 40% or more of
// issue_sessions' rows, the table analyzed with no all-visible page, and the issues of the largest
// tree.
func openWidestScope(t *testing.T, template storetest.Filled) (*store.Store, widestScope) {
	t.Helper()
	ctx := t.Context()
	database := storetest.OpenFilled(t, template)
	var pairs, largePairs, projects int64
	if err := database.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (where issue_key like $1 || '-%'), count(distinct split_part(issue_key, '-', 1))
		from issue_sessions`, widestProject).Scan(&pairs, &largePairs, &projects); err != nil {
		t.Fatalf("count the fixture's pairs: %v", err)
	}
	if projects < 3 || largePairs*100 < pairs*40 {
		t.Fatalf("the fixture holds %d projects and %s holds %d of %d pairs, want several projects and at least 40%%",
			projects, widestProject, largePairs, pairs)
	}
	var analyzed bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from pg_stats where tablename = 'issue_sessions' and attname = 'issue_key')`).Scan(&analyzed); err != nil || !analyzed {
		t.Fatalf("issue_sessions holds no statistics of issue_key (%v): the fixture is not analyzed", err)
	}
	var pages, allVisible int32
	if err := database.Pool.QueryRow(ctx, `select relpages, relallvisible from pg_class where oid = 'issue_sessions'::regclass`).Scan(&pages, &allVisible); err != nil {
		t.Fatalf("read issue_sessions' pages and all-visible pages: %v", err)
	}
	if pages == 0 || allVisible != 0 {
		t.Fatalf("issue_sessions holds %d pages, %d of them all-visible, want pages and none all-visible: a vacuum set its visibility map, and the fixture is not the state the keys-only statements plan their sequential scan in",
			pages, allVisible)
	}
	var scope widestScope
	rows, err := database.Pool.Query(ctx, `select key, number <= $2 from issues where project_key = $1 order by key`, widestProject, widestTreeSize)
	if err != nil {
		t.Fatalf("read the issues of %s: %v", widestProject, err)
	}
	for rows.Next() {
		var key string
		var inTree bool
		if err := rows.Scan(&key, &inTree); err != nil {
			t.Fatalf("read an issue of %s: %v", widestProject, err)
		}
		scope.keys = append(scope.keys, key)
		if inTree {
			scope.tree = append(scope.tree, key)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the issues of %s: %v", widestProject, err)
	}
	if len(scope.keys) != widestKeys || len(scope.tree) != widestTreeSize {
		t.Fatalf("%s holds %d issues and %d in its largest tree, want %d and %d", widestProject, len(scope.keys), len(scope.tree), widestKeys, widestTreeSize)
	}
	t.Logf("the widest scope's fixture: %d pairs of %d projects, %d of them (%.1f%%) of %s's %d issues",
		pairs, projects, largePairs, 100*float64(largePairs)/float64(pairs), widestProject, len(scope.keys))
	return database, scope
}

// boardKeys is the issues of keys the daemon reports nothing of, which the Legion board's walk
// asks legion.PhaseWorkOf about (api/legion_board.go): the fixture's daemon reports no issue, so
// every one of keys.
func boardKeys(t *testing.T, ctx context.Context, pool *store.Pool, keys []string) []string {
	t.Helper()
	current, err := legion.ReadCurrent(ctx, pool, widestProject)
	if err != nil {
		t.Fatalf("read what the daemon reports of %s: %v", widestProject, err)
	}
	unreported := unreportedKeys(current, keys)
	if len(unreported) == 0 {
		t.Fatalf("the daemon reports every issue of %v, so the board asks PhaseWorkOf about none", keys)
	}
	return unreported
}

// unreportedKeys is the keys of keys that current, what the daemon reports of a project, reports
// nothing of, in their order.
func unreportedKeys(current legion.Current, keys []string) []string {
	var unreported []string
	for _, key := range keys {
		if _, reported := current.Reported[key]; !reported {
			unreported = append(unreported, key)
		}
	}
	return unreported
}

// TestTheTwoIssueSessionsReadsReadThroughTheIndexAtTheWidestScope (R1, ca-plan): over a fixture of
// several projects, one of which holds 41% of issue_sessions' rows, as INFRA does on production
// (widestScopeTemplate), analyzed and under the planner's default settings, each of the two reads
// of issue_sessions, traced from the real path of each caller that sends it - metrics.ReadIssues,
// metrics.ReadProject, and legion.PhaseWorkOf as the Legion board calls it - at every key of that
// project, at its largest tree and at one issue alone in its tree:
//
//   - is the head's statement, sent after the custom-plan setting in its batch;
//   - runs under the plan for its values (AnalyzedPlanUnder, no settings) and under its generic plan
//     (AnalyzedGenericPlan) with no scan that no index condition keys, reading of issue_sessions the
//     answer's rows alone and no row of events (checkBoundedRead).
//
// ReadProject reads every key of the project, and only FirstSessionEvents' statement; it reads
// phase work over the whole log (legion.PhaseWorkKeys). Each caller and scope is a subtest of its
// own, and all of them read one clone of the template, which TestMain made.
//
// Control: the two keys-only statements at every key of the project, under the plan for their
// values, plan a Seq Scan of issue_sessions and fail the same check.
func TestTheTwoIssueSessionsReadsReadThroughTheIndexAtTheWidestScope(t *testing.T) {
	ctx := t.Context()
	database, scope := openWidestScope(t, widestScopeTemplate)
	now := widestAt.Add(24 * time.Hour)
	scopes := []struct {
		name        string
		seeds, keys []string
	}{
		{"every key of " + widestProject, scope.keys, scope.keys},
		{"its largest tree", scope.tree[:1], scope.tree},
		{"one issue alone in its tree", []string{widestAlone}, []string{widestAlone}},
	}

	t.Run("the keys-only reads at every key of "+widestProject, func(t *testing.T) {
		for _, read := range []struct{ name, sql string }{
			{"readSessionIssues", keysOnlyReadSessionIssuesSQL},
			{"readRoleEvents", keysOnlyReadRoleEventsSQL},
		} {
			plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, read.sql, nil, scope.keys)
			explaintest.LogPlan(t, "the keys-only "+read.name+" at every key of "+widestProject, plan)
			if !explaintest.SeqScansRelation(t, plan, "issue_sessions") {
				t.Errorf("the keys-only %s plans no Seq Scan of issue_sessions at every key of %s, so the fixture does not hold the widest scope's fault:\n%s",
					read.name, widestProject, explaintest.Outline(t, plan))
			}
			explaintest.RequireControlFails(t, "the keys-only "+read.name+" at every key of "+widestProject, "the control",
				"a read through the index from the keys-only sequential scan of the whole table", plan,
				func(tb testing.TB) { checkBoundedRead(tb, "the keys-only "+read.name, "custom", plan, true) })
		}
	})

	// requireBounded holds the statement read sent, as tracer recorded it, to the head's text, to
	// the keys of want and to the custom-plan setting, and both of its plans to checkBoundedRead.
	requireBounded := func(t *testing.T, caller string, tracer *metricsStatementTracer, read, headSQL string, want []string) {
		t.Helper()
		traced := tracer.find(t, caller, headSQL)
		if !slices.Equal(traced.settings, []string{headCustomPlanSetting}) {
			t.Errorf("%s sent %s after the settings %q, want %q alone", caller, read, traced.settings, headCustomPlanSetting)
		}
		sentBy := caller + " sent " + read + " with"
		keys := keysArgument(t, sentBy, traced)
		requireSameKeys(t, sentBy, keys, want, fmt.Sprintf("want the scope's %d", len(want)))
		conn, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a connection for the generic plan: %v", err)
		}
		defer conn.Release()
		custom := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, traced.sql, nil, traced.args...)
		generic := explaintest.AnalyzedGenericPlan(t, ctx, conn, "widest_"+read, traced.sql, []string{"text[]"}, []string{pgTextArrayLiteral(keys)})
		explaintest.LogPlan(t, read+" under the plan for its values", custom)
		explaintest.LogPlan(t, read+" under its generic plan", generic)
		checkBoundedRead(t, caller+" "+read, "custom", custom, true)
		checkBoundedRead(t, caller+" "+read, "generic", generic, true)
	}

	for _, at := range scopes {
		t.Run("ReadIssues at "+at.name, func(t *testing.T) {
			tracer := &metricsStatementTracer{}
			if _, err := ReadIssues(ctx, storetest.Traced(t, database.Pool, tracer, nil), widestProject, at.seeds, nil, now); err != nil {
				t.Fatalf("ReadIssues: %v", err)
			}
			requireBounded(t, "ReadIssues", tracer, "readSessionIssues", headReadSessionIssuesSQL, at.keys)
			requireBounded(t, "ReadIssues", tracer, "readRoleEvents", headReadRoleEventsSQL, at.keys)
		})
	}
	t.Run("ReadProject at every key of "+widestProject, func(t *testing.T) {
		tracer := &metricsStatementTracer{}
		if _, err := ReadProject(ctx, storetest.Traced(t, database.Pool, tracer, nil), widestProject, now); err != nil {
			t.Fatalf("ReadProject: %v", err)
		}
		requireBounded(t, "ReadProject", tracer, "readRoleEvents", headReadRoleEventsSQL, scope.keys)
	})
	for _, at := range scopes {
		t.Run("PhaseWorkOf as the board calls it at "+at.name, func(t *testing.T) {
			keys := boardKeys(t, ctx, database.Pool, at.keys)
			tracer := &metricsStatementTracer{}
			if _, err := legion.PhaseWorkOf(ctx, storetest.Traced(t, database.Pool, tracer, nil), keys); err != nil {
				t.Fatalf("PhaseWorkOf: %v", err)
			}
			requireBounded(t, "PhaseWorkOf", tracer, "readSessionIssues", headReadSessionIssuesSQL, keys)
		})
	}
}

// TestTheTwoIssueSessionsReadsReadThroughTheIndexAtProductionsIndexDensity (R1, ca-plan): over the
// widest scope's fixture with its primary key as sparse as production's
// (widestScopeAtProductionsIndexDensity), each of the two reads of issue_sessions, traced from the
// real path of each caller that sends it at every key of widestProject - metrics.ReadIssues,
// metrics.ReadProject, and legion.PhaseWorkOf as the Legion board calls it - plans for its values
// with no scan that no index condition keys, and reads of issue_sessions the answer's rows alone
// (checkBoundedRead).
//
// Production's primary key held 76 rows a page on 2026-12-12 at 06:23Z, and there, through the read
// login with every INFRA key as literals, each head statement planned a Nested Loop over a Seq
// Scan of issue_sessions with the keys as its filter, read all 3,061 pages and removed 113,601 rows
// of other issues. The index's size is part of the cost of the bitmap scan the lower bound is to
// win, so a statement that keeps a wide list on the index only while the index is dense does not
// hold R1 on production.
func TestTheTwoIssueSessionsReadsReadThroughTheIndexAtProductionsIndexDensity(t *testing.T) {
	ctx := t.Context()
	database, scope := openWidestScope(t, widestScopeAtProductionsIndexDensity)
	var rows float64
	var indexPages int64
	if err := database.Pool.QueryRow(ctx, `
		select reltuples, pg_relation_size('issue_sessions_pkey') / current_setting('block_size')::int
		from pg_class where oid = 'issue_sessions'::regclass`).Scan(&rows, &indexPages); err != nil {
		t.Fatalf("read issue_sessions' rows and its primary key's pages: %v", err)
	}
	if perPage := rows / float64(indexPages); perPage < 70 || perPage > 85 {
		t.Fatalf("issue_sessions_pkey holds %.0f rows a page (%d pages), want about production's 76: the fixture is not production's index density", perPage, indexPages)
	}
	t.Logf("issue_sessions_pkey: %d pages, %.0f rows a page", indexPages, rows/float64(indexPages))
	now := widestAt.Add(24 * time.Hour)

	// requireBounded holds the plan for its values of the statement read sent, as tracer recorded
	// it, to checkBoundedRead.
	requireBounded := func(t *testing.T, caller string, tracer *metricsStatementTracer, read, headSQL string) {
		t.Helper()
		traced := tracer.find(t, caller, headSQL)
		plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, traced.sql, nil, traced.args...)
		explaintest.LogPlan(t, caller+" "+read+" under the plan for its values", plan)
		checkBoundedRead(t, caller+" "+read, "custom", plan, true)
	}
	t.Run("ReadIssues at every key of "+widestProject, func(t *testing.T) {
		tracer := &metricsStatementTracer{}
		if _, err := ReadIssues(ctx, storetest.Traced(t, database.Pool, tracer, nil), widestProject, scope.keys, nil, now); err != nil {
			t.Fatalf("ReadIssues: %v", err)
		}
		requireBounded(t, "ReadIssues", tracer, "readSessionIssues", headReadSessionIssuesSQL)
		requireBounded(t, "ReadIssues", tracer, "readRoleEvents", headReadRoleEventsSQL)
	})
	t.Run("ReadProject at every key of "+widestProject, func(t *testing.T) {
		tracer := &metricsStatementTracer{}
		if _, err := ReadProject(ctx, storetest.Traced(t, database.Pool, tracer, nil), widestProject, now); err != nil {
			t.Fatalf("ReadProject: %v", err)
		}
		requireBounded(t, "ReadProject", tracer, "readRoleEvents", headReadRoleEventsSQL)
	})
	t.Run("PhaseWorkOf as the board calls it at every key of "+widestProject, func(t *testing.T) {
		keys := boardKeys(t, ctx, database.Pool, scope.keys)
		tracer := &metricsStatementTracer{}
		if _, err := legion.PhaseWorkOf(ctx, storetest.Traced(t, database.Pool, tracer, nil), keys); err != nil {
			t.Fatalf("PhaseWorkOf: %v", err)
		}
		requireBounded(t, "PhaseWorkOf", tracer, "readSessionIssues", headReadSessionIssuesSQL)
	})
}

// TestTheAskTurnIndexNamesTheTypesTheReadReads (R1, ca-plan): the partial index
// events_issue_ask_turns' `where type in (...)` predicate names the exact same event types, in the
// same order, as askTurnEventTypes.
func TestTheAskTurnIndexNamesTheTypesTheReadReads(t *testing.T) {
	path, text := indexMigration(t, "events_issue_ask_turns")
	types := typesIn(text)
	if types == nil {
		t.Fatalf("%s holds no `where type in (...)`:\n%s", path, text)
	}
	if !slices.Equal(types, askTurnEventTypes) {
		t.Errorf("events_issue_ask_turns indexes %v, want askTurnEventTypes %v", types, askTurnEventTypes)
	}
	// Negative control: the migration's text with one type renamed must parse to a list that
	// differs from askTurnEventTypes.
	renamed := strings.ReplaceAll(text, "'ask.opened'", "'ask.other'")
	if renamed == text {
		t.Fatalf("%s names no 'ask.opened' for the control to rename", path)
	}
	if perturbed := typesIn(renamed); slices.Equal(perturbed, askTurnEventTypes) {
		t.Errorf("control: %s with 'ask.opened' renamed 'ask.other' parses to %v, the same as askTurnEventTypes", path, perturbed)
	}
}

// indexMigration is the path and text of the one migration that creates index.
func indexMigration(t *testing.T, index string) (path, text string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "store", "migrations", "*_"+index+".up.sql"))
	if err != nil || len(files) != 1 {
		t.Fatalf("the migrations of %s: %v, %v; want one file", index, files, err)
	}
	content, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return files[0], string(content)
}

// typesIn are the types named in the `where type in (...)` predicate of a migration's text, outside
// its comments and in its order, and none where it holds no such predicate (same parser as
// asof/indexes_test.go).
func typesIn(text string) []string {
	var statement []string
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			statement = append(statement, line)
		}
	}
	predicate := regexp.MustCompile(`(?s)\bwhere\s+type\s+in\s+\(([^)]*)\)`).FindStringSubmatch(strings.Join(statement, "\n"))
	if predicate == nil {
		return nil
	}
	var types []string
	for _, literal := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(predicate[1], -1) {
		types = append(types, literal[1])
	}
	return types
}
