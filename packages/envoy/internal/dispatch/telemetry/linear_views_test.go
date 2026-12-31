package telemetry_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var quadraticMigrations = map[string]string{
	"issue_state_spans": "20261222150106_design_gate_stepless.up.sql",
	"issue_intervals":   "20261222150341_check_attempts.up.sql",
}

func TestTheLinearViewsGiveTheQuadraticViewsRows(t *testing.T) {
	setupStart := time.Now()
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	seedStart := time.Now()
	timelineIssues(t).send(store)
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range mixFill {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("fill MIX: %v", err)
		}
	}
	comparisonStart := time.Now()
	t.Logf("store setup: %s; seed TL and MIX: %s", seedStart.Sub(setupStart), comparisonStart.Sub(seedStart))
	// The columns that run to now read NULL, as each side reads now at its own moment.
	columns := map[string]string{
		"issue_state_spans": "*",
		"issue_intervals":   "project, issue_key, issue_type, position, from_at, if(open, NULL, to_at), if(open, NULL, minutes), kind, segment, state, person, detail, ref, open",
	}
	readRows := func(view, projection, where string, counts map[string]int) int {
		t.Helper()
		answer := store.Query(t, telemetrytest.Admin, "SELECT "+projection+" FROM "+view+" WHERE "+where)
		if answer == "" {
			return 0
		}
		rows := 0
		for row := range strings.SplitSeq(answer, "\n") {
			counts[row]++
			rows++
		}
		return rows
	}
	differ := func(view, project string, want map[string]int) (rows, missing, extra int) {
		t.Helper()
		got := make(map[string]int, len(want))
		rows = readRows("events."+view, columns[view], "project = '"+project+"'", got)
		for row, n := range want {
			missing += max(0, n-got[row])
		}
		for row, n := range got {
			extra += max(0, n-want[row])
		}
		return rows, missing, extra
	}
	changedIssues := func(project string) []string {
		t.Helper()
		found := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT DISTINCT issue_key FROM events.timeline_changes WHERE project = '"+project+"' ORDER BY issue_key"))
		if len(found) == 0 {
			t.Fatalf("project %s has no issue with a timeline change", project)
		}
		return found
	}
	changedIssues("TL")
	mixIssues := changedIssues("MIX")
	columnTypes := func(table string) string {
		t.Helper()
		return store.Query(t, telemetrytest.Admin,
			"SELECT name, type FROM system.columns WHERE database = 'events' AND table = '"+strings.TrimPrefix(table, "events.")+"' ORDER BY position")
	}
	mixQuadratic := make(map[string]map[string]int, len(columns))
	for _, view := range []string{"issue_state_spans", "issue_intervals"} {
		quadratic := viewBeside(t, store, view, quadraticMigrations[view], "_quadratic")
		wantTypes := columnTypes(quadratic)
		if got := columnTypes("events." + view); wantTypes == "" || got != wantTypes {
			t.Fatalf("events.%s columns and types: got %q, quadratic view has %q", view, got, wantTypes)
		}
		for _, project := range []string{"TL", "MIX"} {
			want := make(map[string]int)
			where := "project = '" + project + "'"
			if project == "MIX" {
				for _, issue := range mixIssues {
					readRows(quadratic, columns[view], where+" AND issue_key = '"+issue+"'", want)
				}
				mixQuadratic[view] = want
			} else {
				readRows(quadratic, columns[view], where, want)
			}
			rows, missing, extra := differ(view, project, want)
			t.Logf("events.%s of %s: %d rows; %d of the quadratic view's rows missing, %d rows it lacks", view, project, rows, missing, extra)
			if rows == 0 {
				t.Errorf("events.%s of %s gives no row to compare", view, project)
			}
			if missing != 0 || extra != 0 {
				t.Errorf("events.%s of %s: %d of the quadratic view's rows missing and %d rows it lacks, want none", view, project, missing, extra)
			}
		}
	}
	for _, control := range []struct {
		view, what   string
		replacements []string
	}{
		{"issue_state_spans", "ends a claim at the next claim of any role", []string{"n.1 = x.1 AND n.6 = x.6 AND n.3 = x.3", "n.1 = x.1 AND n.3 = x.3"}},
		{"issue_state_spans", "carries no step role forward", []string{"arrayFill((v, c) -> c.5 = 'stepRole',", "arrayFill((v, c) -> true,"}},
		{"issue_state_spans", "ends a design gate at its own step's next change alone", []string{"if(x.1 = 'designGate' AND gate IS NOT NULL", "if(0 AND gate IS NOT NULL"}},
		{"issue_intervals", "takes a moment's state from the last claim state of any role", []string{"held.3 = 0 AND held.1 = e.1 AND", "held.3 = 0 AND"}},
		{"issue_intervals", "keeps a claim state past its end", []string{"held.1 = e.1 AND held.5 > e.2", "held.1 = e.1"}},
	} {
		restore := changedView(t, store, control.view, control.replacements...)
		_, missing, extra := differ(control.view, "MIX", mixQuadratic[control.view])
		t.Logf("control: events.%s that %s: %d of the quadratic view's rows missing, %d rows it lacks", control.view, control.what, missing, extra)
		if missing == 0 && extra == 0 {
			t.Errorf("control: events.%s that %s still gives the quadratic view's rows", control.view, control.what)
		}
		restore()
	}
	t.Logf("parity queries and controls: %s", time.Since(comparisonStart))
}

// TestTheRefreshStoresIssuesOfTenThousandClaimChanges: one issue of LINUX-3996's shape, the issue
// production's refresh failed on (7,825 claim changes over 4 roles, 11 phase changes, 1 slot
// change, on 2026-12-22), and the refresh over 20 of them (claimsFill: 10,001 claim changes over 4
// roles, 10 phase changes and 1 slot change each), on a server of its own sized 4 GiB, so a query's
// own limit is what stops it:
//   - one issue's events.issue_state_spans and events.issue_intervals each read under
//     max_memory_usage = 1,000,000,000, and so does its stored timeline (events.issue_timeline);
//   - the refresh's own SELECT over the 20 issues reads under 2,000,000,000, its definer's limit in
//     production (legion_schema's profile), and the refresh itself, its definer held to that limit,
//     stores a row of each;
//   - the controls, each logged with its memory: the quadratic issue_state_spans and the quadratic
//     issue_intervals of one issue each fail under 1,000,000,000, and the refresh's SELECT with
//     either quadratic view in place fails under 2,000,000,000 with ClickHouse's memory limit
//     (code 241), as production's refresh did.
//
// The case runs in parts (claimChangesParts), in their order, on one store: each part goes on from
// the store the part before it left (runCasePart), so each of the case's writes, reads and checks
// runs once, as in one case.
func TestTheRefreshStoresIssuesOfTenThousandClaimChangesReadsOneIssue(t *testing.T) {
	runClaimChanges(t)
}

func TestTheRefreshStoresIssuesOfTenThousandClaimChangesQuadraticSpansControl(t *testing.T) {
	runClaimChanges(t)
}

func TestTheRefreshStoresIssuesOfTenThousandClaimChangesQuadraticIntervalsControl(t *testing.T) {
	runClaimChanges(t)
}

func TestTheRefreshStoresIssuesOfTenThousandClaimChangesSelects(t *testing.T) { runClaimChanges(t) }

func TestTheRefreshStoresIssuesOfTenThousandClaimChangesRefreshes(t *testing.T) {
	runClaimChanges(t)
}

const (
	claimChangesIssue        = " WHERE project = 'CLM' AND issue_key = 'CLM-1'"
	claimChangesReadLimit    = 1_000_000_000
	claimChangesRefreshLimit = 2_000_000_000
)

// claimChanges is a part of TestTheRefreshStoresIssuesOfTenThousandClaimChanges and its store.
type claimChanges struct {
	t     *testing.T
	store *telemetrytest.Store
}

// claimChangesParts are the case's parts, in their order, by test name.
var claimChangesParts = []casePart[*claimChanges]{
	{"TestTheRefreshStoresIssuesOfTenThousandClaimChangesReadsOneIssue", func(v *claimChanges) {
		v.fills()
		v.readsOneIssue()
		v.t.Errorf("plant (point 3): a soft failure at the end of the first part; the parts after it go on from its store")
	}},
	{"TestTheRefreshStoresIssuesOfTenThousandClaimChangesQuadraticSpansControl", func(v *claimChanges) { v.selectsWithQuadratic("issue_state_spans") }},
	{"TestTheRefreshStoresIssuesOfTenThousandClaimChangesQuadraticIntervalsControl", func(v *claimChanges) { v.selectsWithQuadratic("issue_intervals") }},
	{"TestTheRefreshStoresIssuesOfTenThousandClaimChangesSelects", (*claimChanges).selects},
	{"TestTheRefreshStoresIssuesOfTenThousandClaimChangesRefreshes", (*claimChanges).refreshes},
}

var claimChangesLeft partsLeft[*claimChanges]

// runClaimChanges runs the part of claimChangesParts the test names (runCasePart). The case reads
// and writes ClickHouse alone, over HTTP, so a part that goes on from the store the part before it
// left needs no connection or reader of that part.
func runClaimChanges(t *testing.T) {
	t.Helper()
	runCasePart(t, &claimChangesLeft, claimChangesParts, func(t *testing.T) *claimChanges { return &claimChanges{t: t} },
		func(t *testing.T, v *claimChanges) {
			v.t = t
			t.Log("went on from the store the part before it left")
		})
}

// fills makes the store, holds its timeline refreshes, and fills project CLM (claimsFill).
func (v *claimChanges) fills() {
	t := v.t
	v.store = telemetrytest.Start(t, telemetrytest.EnvOptions())
	v.store.MigrateSchema(t)
	holdTimelineRefreshes(t, v.store)
	admin := v.store.Client(telemetrytest.Admin)
	for _, statement := range claimsFill {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("fill CLM: %v", err)
		}
	}
	if got := count(t, v.store, "SELECT count() FROM events.legion_state_events WHERE project = 'CLM' AND issue_key = 'CLM-1'"); got != 10_012 {
		t.Fatalf("CLM-1 holds %d state events, want 10,012", got)
	}
}

// readsOneIssue reads each linear view of CLM-1 under the read limit, and its quadratic control.
func (v *claimChanges) readsOneIssue() {
	t, store := v.t, v.store
	for _, view := range []string{"issue_state_spans", "issue_intervals"} {
		memory, err := readUnder(t, store, telemetrytest.Admin, "SELECT * FROM events."+view+claimChangesIssue, claimChangesReadLimit)
		if err != nil {
			t.Errorf("events.%s of CLM-1 under max_memory_usage %d: %v", view, claimChangesReadLimit, err)
		}
		t.Logf("events.%s of CLM-1: %d bytes at its peak", view, memory)
		quadratic := viewBeside(t, store, view, quadraticMigrations[view], "_quadratic")
		memory, err = readUnder(t, store, telemetrytest.Admin, "SELECT * FROM "+quadratic+claimChangesIssue, claimChangesReadLimit)
		t.Logf("control: the quadratic events.%s of CLM-1: %d bytes at its peak, %v", view, memory, err)
		if !telemetry.IsCode(err, 241) {
			t.Errorf("control: the quadratic events.%s of CLM-1 under max_memory_usage %d answered %v, want its memory limit (code 241)", view, claimChangesReadLimit, err)
		}
	}
}

// selectsWithQuadratic reads the refresh's SELECT of the 20 issues with the quadratic view in
// place, a control, under the refresh's limit, and puts the linear view back.
func (v *claimChanges) selectsWithQuadratic(view string) {
	t, store := v.t, v.store
	restore := viewInPlace(t, store, view, quadraticMigrations[view])
	memory, err := readUnder(t, store, telemetrytest.Schema, refreshSelect(t), claimChangesRefreshLimit)
	t.Logf("control: the refresh's SELECT of the 20 issues with the quadratic events.%s: %d bytes at its peak, %v", view, memory, err)
	if !telemetry.IsCode(err, 241) {
		t.Errorf("control: the refresh's SELECT with the quadratic events.%s under max_memory_usage %d answered %v, want its memory limit (code 241)", view, claimChangesRefreshLimit, err)
	}
	restore()
}

// selects reads the refresh's SELECT of the 20 issues with the linear views, after both controls,
// under the refresh's limit.
func (v *claimChanges) selects() {
	t, store := v.t, v.store
	memory, err := readUnder(t, store, telemetrytest.Schema, refreshSelect(t), claimChangesRefreshLimit)
	if err != nil {
		t.Fatalf("the refresh's SELECT of the 20 issues under max_memory_usage %d: %v", claimChangesRefreshLimit, err)
	}
	t.Logf("the refresh's SELECT of the 20 issues: %d bytes at its peak", memory)
	if memory > claimChangesRefreshLimit/2 {
		t.Errorf("the refresh's SELECT of the 20 issues used %d bytes at its peak, want at most %d (half its definer's limit)", memory, claimChangesRefreshLimit/2)
	}
}

// refreshes runs the refresh itself, its definer held to production's limit, and reads CLM-1's
// stored timeline under the read limit.
func (v *claimChanges) refreshes() {
	t, store := v.t, v.store
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "ALTER USER "+telemetrytest.Schema.User+" SETTINGS max_memory_usage = "+strconv.Itoa(claimChangesRefreshLimit)); err != nil {
		t.Fatal(err)
	}
	markRefreshReads(t, store)
	refreshTimeline(t, store)
	t.Logf("the refresh of the 20 issues: %d bytes at its peak", refreshPeak(t, store))
	// PLANT (point 3): the last part's own fault: one CLM issue's stored row loses its segments, in a
	// row computed 1 ms after the refresh's, so FINAL keeps it. The issue is chosen first: a WHERE
	// beside REPLACE (... AS segments) reads the replaced, empty segments and selects no row.
	key := store.Query(t, telemetrytest.Admin, "SELECT max(issue_key) FROM events.issue_timeline_rows FINAL WHERE project = 'CLM' AND notEmpty(segments)")
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.issue_timeline_rows "+
		"SELECT * REPLACE (arrayFilter(x -> 0, segments) AS segments, computed_at + INTERVAL 1 MILLISECOND AS computed_at) "+
		"FROM events.issue_timeline_rows FINAL WHERE project = 'CLM' AND issue_key = '"+key+"'"); err != nil {
		t.Fatalf("plant: empty the segments of %s: %v", key, err)
	}
	t.Logf("plant: emptied the segments of %s; CLM holds %s stored rows in all parts and %s with empty segments by FINAL", key, store.Query(t, telemetrytest.Admin, "SELECT count() FROM events.issue_timeline_rows WHERE project = 'CLM'"), store.Query(t, telemetrytest.Admin, "SELECT count() FROM events.issue_timeline_rows FINAL WHERE project = 'CLM' AND empty(segments)"))
	if got := count(t, store, "SELECT count() FROM events.issue_timeline_rows FINAL WHERE project = 'CLM' AND notEmpty(segments)"); got != 20 {
		t.Errorf("the refresh stored segments of %d issues of CLM, want 20", got)
	}
	memory, err := readUnder(t, store, telemetrytest.Admin, "SELECT * FROM events.issue_timeline"+claimChangesIssue, claimChangesReadLimit)
	if err != nil {
		t.Errorf("events.issue_timeline of CLM-1 under max_memory_usage %d: %v", claimChangesReadLimit, err)
	}
	t.Logf("events.issue_timeline of CLM-1: %d bytes at its peak", memory)
}

func viewBeside(t *testing.T, store *telemetrytest.Store, view, file, suffix string) string {
	t.Helper()
	start := "CREATE OR REPLACE VIEW events." + view + "\n"
	name := "events." + view + suffix
	statement := strings.Replace(migrationStatement(t, file, start), start, "CREATE OR REPLACE VIEW "+name+"\n", 1)
	schema := store.Client(telemetrytest.Schema)
	if err := schema.Exec(t.Context(), statement); err != nil {
		t.Fatalf("make %s: %v", name, err)
	}
	// t.Context() is canceled before the test's cleanups run, so the drop takes its own context.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := store.Client(telemetrytest.Admin).Exec(ctx, "DROP VIEW IF EXISTS "+name+" SYNC"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	return name
}

func viewInPlace(t *testing.T, store *telemetrytest.Store, view, file string) (restore func()) {
	t.Helper()
	start := "CREATE OR REPLACE VIEW events." + view + "\n"
	schema := store.Client(telemetrytest.Schema)
	if err := schema.Exec(t.Context(), migrationStatement(t, file, start)); err != nil {
		t.Fatalf("make events.%s as %s writes it: %v", view, file, err)
	}
	return func() {
		t.Helper()
		if err := schema.Exec(t.Context(), timelineStatement(t, start)); err != nil {
			t.Fatalf("restore events.%s: %v", view, err)
		}
	}
}

func refreshSelect(t *testing.T) string {
	t.Helper()
	create := "CREATE MATERIALIZED VIEW IF NOT EXISTS events." + timelineRefresh + "\n"
	modify := "ALTER TABLE events." + timelineRefresh + " MODIFY QUERY\n"
	start, as := create, "SQL SECURITY DEFINER AS\n"
	if newestMigrationHolding(t, modify) > newestMigrationHolding(t, create) {
		start, as = modify, modify
	}
	statement := timelineStatement(t, start)
	at := strings.Index(statement, as)
	if at < 0 {
		t.Fatalf("events.%s's statement holds no %q", timelineRefresh, as)
	}
	return statement[at+len(as):]
}

// readUnder runs query as login under max_memory_usage limit, its answer discarded, and answers
// the memory system.query_log gives it at its end, finished or failed, with the query's error.
func readUnder(t *testing.T, store *telemetrytest.Store, login telemetry.Login, query string, limit int) (int, error) {
	t.Helper()
	comment := "linear-" + uuid.NewString()
	_, err := store.Client(login).Query(t.Context(), query+" FORMAT Null SETTINGS max_memory_usage = "+strconv.Itoa(limit)+
		", query_plan_join_swap_table = 0, log_comment = '"+comment+"'")
	var refused *telemetry.Error
	if err != nil && !errors.As(err, &refused) {
		t.Fatalf("%s as %s: %v", query, login.User, err)
	}
	if err != nil {
		// A refusal is what its caller checks (its code, such as the memory limit's 241); its peak
		// is only logged, and the server can log a refused query with no peak (ExceptionBeforeStart,
		// or a hard limit that refuses the allocation before it counts).
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
			t.Fatal(err)
		}
		return count(t, store, "SELECT max(memory_usage) FROM system.query_log WHERE log_comment = '"+comment+"' AND type != 'QueryStart'"), err
	}
	// The server can answer a query before it logs the query's end, and the peak of no logged row
	// reads 0: a bound or a control on the peak of an answered read would pass on nothing. So read
	// the log until it holds the query's end, and take a peak of 0 as no measurement either.
	logged := ""
	testwait.Eventually(t, "the end of the query "+comment+" in system.query_log", func() bool {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
			t.Fatal(err)
		}
		logged = store.Query(t, telemetrytest.Admin, "SELECT count(), max(memory_usage) FROM system.query_log WHERE log_comment = '"+comment+"' AND type != 'QueryStart'")
		return !strings.HasPrefix(logged, "0\t")
	})
	_, peak, _ := strings.Cut(logged, "\t")
	memory, convErr := strconv.Atoi(peak)
	if convErr != nil || memory <= 0 {
		t.Fatalf("UNKNOWN: system.query_log gave %q (rows, peak) for %s as %s (%s): no peak was measured", logged, query, login.User, comment)
	}
	return memory, nil
}

// mixFill fills project MIX beside the timeline fixture: MIX-1 to MIX-5, 600 state events each,
// one change each and two in each fourth, every change of a field, role, step and value drawn from
// its event's sequence and place (the six fields evenly, the phase JSON null in one of 11, a slot
// null in a third of its changes, a claim of no state in a fifth, a design gate naming no step in a
// third); three events share each commit time, so their store and sequence order them. MIX-9 gives
// each rule an edge: its first move a stepRole change before any phase; a claim set twice at one
// instant, so its first value is a span of no length; a step phase whose stepRole changes, then is
// set to what it was; a phase set to what it was; a stepRole change outside the step phase; a phase
// made null; a gate, a wait and a slot set and cleared in events of two and three changes; a step's
// gate that a gate naming no step ends, that gate ended by the next one naming no step, and a step's
// gate and a stepless gate that the move to done ends. Each issue has its issue.created, so the
// timeline's views read it.
var mixFill = []string{
	`INSERT INTO events.legion_state_events (deployment, project, state_id, run, seq, first_seq, last_seq, at, more, kind, issue_key, event, project_key, written_at)
SELECT 'mix', 'MIX', if(i % 5 = 4, 'store-b', 'store-a'), 'mix-run', i, i, i,
    toDateTime64('2026-12-01 00:00:00', 3, 'UTC') + toIntervalSecond(intDiv(i, 3) * 7), 0, 'change', concat('MIX-', toString(intDiv(i, 600) + 1)),
    concat('{"seq":', toString(i), ',"kind":"change","changes":[', arrayStringConcat(arrayMap(k -> multiIf(
        cityHash64(i, k) % 6 = 0, concat('{"field":"phase","old":null,"new":', ['"admitted"', '"planning"', '"step"', '"implementing"', '"step"', '"testing"', '"reviewing"', '"merging"', '"awaiting_person"', '"done"', 'null'][intDiv(cityHash64(i, k), 7) % 11 + 1], '}'),
        cityHash64(i, k) % 6 = 1, concat('{"field":"stepRole","old":null,"new":"', ['implementer', 'tester', 'reviewer', 'planner'][intDiv(cityHash64(i, k), 7) % 4 + 1], '"}'),
        cityHash64(i, k) % 6 = 2, concat('{"field":"slot","old":null,"new":', if(intDiv(cityHash64(i, k), 7) % 3 = 0, 'null', toString(intDiv(cityHash64(i, k), 7) % 4)), '}'),
        cityHash64(i, k) % 6 = 3, concat('{"field":"claim","role":"', ['architect', 'planner', 'implementer', 'tester', 'reviewer'][intDiv(cityHash64(i, k), 7) % 5 + 1], '","old":null,"new":', ['"queued"', '"working"', '"idle"', '"registered"', 'null'][intDiv(cityHash64(i, k), 35) % 5 + 1], '}'),
        cityHash64(i, k) % 6 = 4, concat('{"field":"designGate",', ['"step":"spec",', '"step":"criteria",', ''][intDiv(cityHash64(i, k), 7) % 3 + 1], '"old":null,"new":', ['"open"', '"closed"', 'null'][intDiv(cityHash64(i, k), 21) % 3 + 1], '}'),
        concat('{"field":"waitingOn","old":null,"new":', ['null', '{"kind":"ask","ask":"a1"}', '{"kind":"gate","step":"spec"}'][intDiv(cityHash64(i, k), 7) % 3 + 1], '}')),
        range(1, if(i % 4 = 0, 3, 2))), ','), ']}'), 'MIX', now64(3)
FROM (SELECT number AS i FROM numbers(5 * 600))`,
	`INSERT INTO events.legion_state_events (deployment, project, state_id, run, seq, first_seq, last_seq, at, more, kind, issue_key, event, project_key, written_at)
SELECT 'edge', 'MIX', 'edge-store', 'edge-run', n, n, n, toDateTime64('2026-12-02 00:00:00', 3, 'UTC') + toIntervalMinute(e.1), 0, 'change', 'MIX-9',
    concat('{"seq":', toString(n), ',"kind":"change","changes":', e.2, '}'), 'MIX', now64(3)
FROM (SELECT arrayJoin(arrayZip(range(1, length(edges) + 1), edges)) AS z, z.1 AS n, z.2 AS e FROM (SELECT [
    (0, '[{"field":"stepRole","old":null,"new":"tester"}]'),
    (0, '[{"field":"claim","role":"implementer","old":null,"new":"queued"}]'),
    (0, '[{"field":"claim","role":"implementer","old":"queued","new":"working"}]'),
    (10, '[{"field":"phase","old":null,"new":"step"}]'),
    (20, '[{"field":"stepRole","old":"tester","new":"reviewer"}]'),
    (30, '[{"field":"stepRole","old":"reviewer","new":"reviewer"}]'),
    (40, '[{"field":"phase","old":"step","new":"step"}]'),
    (50, '[{"field":"phase","old":"step","new":"implementing"}]'),
    (60, '[{"field":"stepRole","old":"reviewer","new":"tester"}]'),
    (70, '[{"field":"phase","old":"implementing","new":null}]'),
    (80, '[{"field":"phase","old":null,"new":"step"},{"field":"claim","role":"implementer","old":"working","new":"idle"}]'),
    (90, '[{"field":"designGate","step":"spec","old":null,"new":"closed"},{"field":"designGate","step":"criteria","old":null,"new":"open"}]'),
    (90, '[{"field":"waitingOn","old":null,"new":{"kind":"gate","step":"spec"}},{"field":"slot","old":null,"new":1}]'),
    (100, '[{"field":"designGate","step":"spec","old":"closed","new":null},{"field":"slot","old":1,"new":null},{"field":"waitingOn","old":{"kind":"gate"},"new":null}]'),
    (110, '[{"field":"designGate","step":"spec","old":null,"new":"closed"}]'),
    (120, '[{"field":"designGate","old":null,"new":"closed"}]'),
    (130, '[{"field":"designGate","old":"closed","new":"open"}]'),
    (140, '[{"field":"designGate","step":"criteria","old":"open","new":"closed"}]'),
    (150, '[{"field":"phase","old":"step","new":"done"}]')] AS edges))`,
	issuesCreated("MIX", 8200000, []string{"MIX-1", "MIX-2", "MIX-3", "MIX-4", "MIX-5", "MIX-9"}),
}

// claimsFill fills project CLM with 20 issues of LINUX-3996's shape, CLM-1 to CLM-20: 10,012 state
// events each, one change each, 20 seconds apart: a slot taken first, a phase change at each
// 1,001st event (admitted to retro, 10 phase changes), and between them 10,001 claim changes of
// four roles in turn, each role's state working and idle in turn and none at each 97th.
var claimsFill = []string{
	`INSERT INTO events.legion_state_events (deployment, project, state_id, run, seq, first_seq, last_seq, at, more, kind, issue_key, event, project_key, written_at)
SELECT 'clm', 'CLM', 'clm-store', 'clm-run', seq, seq, seq,
    toDateTime64('2026-12-01 00:00:00', 3, 'UTC') + toIntervalSecond(i * 20), 0, 'change', concat('CLM-', toString(issue)),
    concat('{"seq":', toString(seq), ',"kind":"change","changes":[', multiIf(i = 0, '{"field":"slot","old":null,"new":0}',
        i % 1001 = 1, concat('{"field":"phase","old":null,"new":"', ['admitted', 'planning', 'implementing', 'testing', 'reviewing', 'implementing', 'testing', 'reviewing', 'merging', 'retro'][intDiv(i, 1001) + 1], '"}'),
        concat('{"field":"claim","role":"', ['architect', 'planner', 'implementer', 'tester'][i % 4 + 1], '","old":null,"new":', if(i % 97 = 0, 'null', concat('"', ['working', 'idle'][intDiv(i, 4) % 2 + 1], '"')), '}')), ']}'),
    'CLM', now64(3)
FROM (SELECT intDiv(number, 10012) + 1 AS issue, number % 10012 AS i, number AS seq FROM numbers(20 * 10012))
SETTINGS max_block_size = 16384, max_insert_block_size = 16384, min_insert_block_size_rows = 16384, max_threads = 1`,
	issuesCreated("CLM", 8300000, func() []string {
		keys := make([]string, 20)
		for i := range keys {
			keys[i] = "CLM-" + strconv.Itoa(i+1)
		}
		return keys
	}()),
}

// issuesCreated is the statement that gives each issue of project its issue.created at
// 2026-12-01 00:00, in progress, a proof, event ids from first on.
func issuesCreated(project string, first int, keys []string) string {
	return `INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT ` + strconv.Itoa(first) + ` + n, 'issue.created', '` + project + `', key, '', 'user', 'ann@example.com', toDateTime64('2026-12-01 00:00:00', 3, 'UTC'),
    concat('{"key":"', key, '","status":"in_progress","labels":["type:proof"],"blocked_by":[],"assignee":"","title":"t","created_at":"2026-12-01T00:00:00Z"}'),
    '', '` + project + `', '', [], now64(3)
FROM (SELECT arrayJoin(arrayZip(range(length(keys)), keys)) AS z, z.1 AS n, z.2 AS key FROM (SELECT ['` + strings.Join(keys, "', '") + `'] AS keys))`
}
