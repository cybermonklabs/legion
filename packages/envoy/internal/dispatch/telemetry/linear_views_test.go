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
)

// The views 20261222201500_issue_state_spans_linear makes again, events.issue_state_spans and
// events.issue_intervals, in memory that grows with an issue's state changes rather than with their
// square. The reference for each is its quadratic text as the newest migration before it writes it
// (quadraticMigrations): an applied migration's file does not change
// (//packages/envoy:edited_migrations), so the test reads that text from the file and makes it
// beside the store's view (quadraticView).
var quadraticMigrations = map[string]string{
	"issue_state_spans": "20261222150106_design_gate_stepless.up.sql",
	"issue_intervals":   "20261222150341_check_attempts.up.sql",
}

// The linear views' rows equal the quadratic views' rows, compared as the whole multiset of each
// issue's rows (EXCEPT ALL both ways), on the timeline fixture (TL-1 to TL-6: TL-2's phases, slot,
// claims and wait, TL-3's claims after done) and on project MIX: five issues of 600 state events
// each in an even mix of the six fields, whose changes share commit times in threes (ordered by
// store, then sequence) and two in each fourth event (ordered by place), and MIX-9, whose changes
// give each rule an edge (mixFill). Each issue is read alone, as the quadratic views take memory
// that grows with the square of an issue's changes, beyond the test server's 819 MiB for a
// project read whole. Each view's controls: the linear view made again with one rule broken gives
// rows the quadratic view does not.
func TestTheLinearViewsGiveTheQuadraticViewsRows(t *testing.T) {
	store := fixtureStore(t)
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range mixFill {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("fill MIX: %v", err)
		}
	}
	// The columns that run to now read NULL, as each side reads now at its own moment.
	columns := map[string]string{
		"issue_state_spans": "*",
		"issue_intervals":   "project, issue_key, issue_type, position, from_at, if(open, NULL, to_at), if(open, NULL, minutes), kind, segment, state, person, detail, ref, open",
	}
	// differ answers the linear view's rows of each issue of project, the quadratic view's rows it
	// lacks and the rows it gives that the quadratic view does not, summed over the issues.
	differ := func(t *testing.T, view, project string) (rows, missing, extra int) {
		t.Helper()
		issues := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT DISTINCT issue_key FROM events.timeline_changes WHERE project = '"+project+"' ORDER BY issue_key"))
		if len(issues) == 0 {
			t.Fatalf("project %s has no issue", project)
		}
		for _, issue := range issues {
			read := func(name string) string {
				return "SELECT " + columns[view] + " FROM events." + name + " WHERE project = '" + project + "' AND issue_key = '" + issue + "'"
			}
			linear, quadratic := read(view), read(view+"_quadratic")
			rows += count(t, store, "SELECT count() FROM ("+linear+")")
			missing += count(t, store, "SELECT count() FROM ("+quadratic+" EXCEPT ALL "+linear+")")
			extra += count(t, store, "SELECT count() FROM ("+linear+" EXCEPT ALL "+quadratic+")")
		}
		return rows, missing, extra
	}
	for _, view := range []string{"issue_state_spans", "issue_intervals"} {
		quadraticView(t, store, view)
		for _, project := range []string{"TL", "MIX"} {
			rows, missing, extra := differ(t, view, project)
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
		_, missing, extra := differ(t, control.view, "MIX")
		t.Logf("control: events.%s that %s: %d of the quadratic view's rows missing, %d rows it lacks", control.view, control.what, missing, extra)
		if missing == 0 && extra == 0 {
			t.Errorf("control: events.%s that %s still gives the quadratic view's rows", control.view, control.what)
		}
		restore()
	}
}

// One issue of LINUX-3996's shape, the issue production's refresh failed on (7,825 claim changes
// over 4 roles, 11 phase changes, 1 slot change, on 2026-12-22), and the refresh over 20 of them
// (claimsFill: 10,001 claim changes over 4 roles, 10 phase changes and 1 slot change each), on a
// server of its own sized 4 GiB, so a query's own limit is what stops it:
//   - one issue's events.issue_state_spans and events.issue_intervals each read under
//     max_memory_usage = 1,000,000,000, and so does its stored timeline (events.issue_timeline);
//   - the refresh's own SELECT over the 20 issues reads under 2,000,000,000, its definer's limit in
//     production (legion_schema's profile), and the refresh itself, its definer held to that limit,
//     stores a row of each;
//   - the controls, each logged with its memory: the quadratic issue_state_spans and the quadratic
//     issue_intervals of one issue each fail under 1,000,000,000, and the refresh's SELECT with
//     either quadratic view in place fails under 2,000,000,000 with ClickHouse's memory limit
//     (code 241), as production's refresh did.
func TestTheRefreshStoresIssuesOfTenThousandClaimChanges(t *testing.T) {
	options := telemetrytest.EnvOptions()
	options.ClickHouseMemory = linearViewsClickHouseMemory
	store := migratedStoreWith(t, options)
	holdTimelineRefreshes(t, store)
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range claimsFill {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("fill CLM: %v", err)
		}
	}
	if got := count(t, store, "SELECT count() FROM events.legion_state_events WHERE project = 'CLM' AND issue_key = 'CLM-1'"); got != 10_012 {
		t.Fatalf("CLM-1 holds %d state events, want 10,012", got)
	}

	const oneIssue = " WHERE project = 'CLM' AND issue_key = 'CLM-1'"
	const readLimit, refreshLimit = 1_000_000_000, 2_000_000_000
	for _, view := range []string{"issue_state_spans", "issue_intervals"} {
		memory, err := readUnder(t, store, telemetrytest.Admin, "SELECT * FROM events."+view+oneIssue, readLimit)
		if err != nil {
			t.Errorf("events.%s of CLM-1 under max_memory_usage %d: %v", view, readLimit, err)
		}
		t.Logf("events.%s of CLM-1: %d bytes at its peak", view, memory)
		quadratic := quadraticView(t, store, view)
		memory, err = readUnder(t, store, telemetrytest.Admin, "SELECT * FROM "+quadratic+oneIssue, readLimit)
		t.Logf("control: the quadratic events.%s of CLM-1: %d bytes at its peak, %v", view, memory, err)
		if !telemetry.IsCode(err, 241) {
			t.Errorf("control: the quadratic events.%s of CLM-1 under max_memory_usage %d answered %v, want its memory limit (code 241)", view, readLimit, err)
		}
	}

	refresh := refreshSelect(t)
	for _, view := range []string{"issue_state_spans", "issue_intervals"} {
		restore := quadraticInPlace(t, store, view)
		memory, err := readUnder(t, store, telemetrytest.Schema, refresh, refreshLimit)
		t.Logf("control: the refresh's SELECT of the 20 issues with the quadratic events.%s: %d bytes at its peak, %v", view, memory, err)
		if !telemetry.IsCode(err, 241) {
			t.Errorf("control: the refresh's SELECT with the quadratic events.%s under max_memory_usage %d answered %v, want its memory limit (code 241)", view, refreshLimit, err)
		}
		restore()
	}
	memory, err := readUnder(t, store, telemetrytest.Schema, refresh, refreshLimit)
	if err != nil {
		t.Fatalf("the refresh's SELECT of the 20 issues under max_memory_usage %d: %v", refreshLimit, err)
	}
	t.Logf("the refresh's SELECT of the 20 issues: %d bytes at its peak", memory)
	if memory > refreshLimit/2 {
		t.Errorf("the refresh's SELECT of the 20 issues used %d bytes at its peak, want at most %d (half its definer's limit)", memory, refreshLimit/2)
	}

	// The refresh itself, its definer held to production's limit.
	if err := admin.Exec(t.Context(), "ALTER USER "+telemetrytest.Schema.User+" SETTINGS max_memory_usage = "+strconv.Itoa(refreshLimit)); err != nil {
		t.Fatal(err)
	}
	refreshReads(t, store)
	refreshTimeline(t, store)
	t.Logf("the refresh of the 20 issues: %d bytes at its peak", refreshPeak(t, store))
	if got := count(t, store, "SELECT count() FROM events.issue_timeline_rows FINAL WHERE project = 'CLM' AND notEmpty(segments)"); got != 20 {
		t.Errorf("the refresh stored segments of %d issues of CLM, want 20", got)
	}
	memory, err = readUnder(t, store, telemetrytest.Admin, "SELECT * FROM events.issue_timeline"+oneIssue, readLimit)
	if err != nil {
		t.Errorf("events.issue_timeline of CLM-1 under max_memory_usage %d: %v", readLimit, err)
	}
	t.Logf("events.issue_timeline of CLM-1: %d bytes at its peak", memory)
}

// linearViewsClickHouseMemory is the claims case's ClickHouse container, 4 GiB, its server capped at
// 80% of it (3.2 GiB): above the refresh's 2,000,000,000-byte limit and the server's own 540 to
// 760 MiB beside it (volumeClickHouseMemory), so the controls stop at their query's limit.
const linearViewsClickHouseMemory = 4 << 30

// quadraticView makes the view as quadraticMigrations names it, as events.<view>_quadratic, as the
// schema login, and answers its name; the test's end drops it.
func quadraticView(t *testing.T, store *telemetrytest.Store, view string) string {
	t.Helper()
	start := "CREATE OR REPLACE VIEW events." + view + "\n"
	name := "events." + view + "_quadratic"
	statement := strings.Replace(migrationStatement(t, quadraticMigrations[view], start), start, "CREATE OR REPLACE VIEW "+name+"\n", 1)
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

// quadraticInPlace makes the store's view as quadraticMigrations names it, as the schema login, so
// the views that read it read the quadratic one; restore makes it as its newest migration writes it.
func quadraticInPlace(t *testing.T, store *telemetrytest.Store, view string) (restore func()) {
	t.Helper()
	start := "CREATE OR REPLACE VIEW events." + view + "\n"
	schema := store.Client(telemetrytest.Schema)
	if err := schema.Exec(t.Context(), migrationStatement(t, quadraticMigrations[view], start)); err != nil {
		t.Fatalf("make events.%s quadratic: %v", view, err)
	}
	return func() {
		t.Helper()
		if err := schema.Exec(t.Context(), timelineStatement(t, start)); err != nil {
			t.Fatalf("restore events.%s: %v", view, err)
		}
	}
}

// refreshSelect is the SELECT of the refresh of events.issue_timeline_rows as its newest migration
// writes it: the stale issues from the refresh's mark on, the first 2,000, each with its visits,
// segments, life, state spans and pull requests from the live views. A later migration gives the
// refresh a new query with ALTER TABLE ... MODIFY QUERY, so the newer of that statement and the
// timeline migration's CREATE holds it.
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
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	return count(t, store, "SELECT max(memory_usage) FROM system.query_log WHERE log_comment = '"+comment+"' AND type != 'QueryStart'"), err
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
