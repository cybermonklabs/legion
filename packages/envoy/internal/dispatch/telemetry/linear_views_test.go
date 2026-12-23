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

var quadraticMigrations = map[string]string{
	"issue_state_spans": "20261222150106_design_gate_stepless.up.sql",
	"issue_intervals":   "20261222150341_check_attempts.up.sql",
}

func TestTheLinearViewsGiveTheQuadraticViewsRows(t *testing.T) {
	store := fixtureStore(t)
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range mixFill {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("fill MIX: %v", err)
		}
	}
	columns := map[string]string{
		"issue_state_spans": "*",
		"issue_intervals":   "project, issue_key, issue_type, position, from_at, if(open, NULL, to_at), if(open, NULL, minutes), kind, segment, state, person, detail, ref, open",
	}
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

func TestTheRefreshStoresIssuesOfTenThousandClaimChanges(t *testing.T) {
	options := telemetrytest.EnvOptions()
	options.ClickHouseMemory = linearViewsClickHouseMemory
	store := telemetrytest.Start(t, options)
	store.MigrateSchema(t)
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

const linearViewsClickHouseMemory = 4 << 30

func quadraticView(t *testing.T, store *telemetrytest.Store, view string) string {
	t.Helper()
	start := "CREATE OR REPLACE VIEW events." + view + "\n"
	name := "events." + view + "_quadratic"
	statement := strings.Replace(migrationStatement(t, quadraticMigrations[view], start), start, "CREATE OR REPLACE VIEW "+name+"\n", 1)
	schema := store.Client(telemetrytest.Schema)
	if err := schema.Exec(t.Context(), statement); err != nil {
		t.Fatalf("make %s: %v", name, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := store.Client(telemetrytest.Admin).Exec(ctx, "DROP VIEW IF EXISTS "+name+" SYNC"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	return name
}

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

func issuesCreated(project string, first int, keys []string) string {
	return `INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT ` + strconv.Itoa(first) + ` + n, 'issue.created', '` + project + `', key, '', 'user', 'ann@example.com', toDateTime64('2026-12-01 00:00:00', 3, 'UTC'),
    concat('{"key":"', key, '","status":"in_progress","labels":["type:proof"],"blocked_by":[],"assignee":"","title":"t","created_at":"2026-12-01T00:00:00Z"}'),
    '', '` + project + `', '', [], now64(3)
FROM (SELECT arrayJoin(arrayZip(range(length(keys)), keys)) AS z, z.1 AS n, z.2 AS key FROM (SELECT ['` + strings.Join(keys, "', '") + `'] AS keys))`
}
