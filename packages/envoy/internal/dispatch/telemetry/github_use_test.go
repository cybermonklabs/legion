package telemetry_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

var githubUseDir = filepath.Join("testdata", "github-use")

var githubUseReads = []struct{ name, query string }{
	{"calls", "SELECT hour, scope_kind, scope_id, program, caller, resource, status_class, calls, state FROM events.github_use_hourly " +
		"WHERE hour >= '2026-12-18 10:00:00' AND hour <= '2026-12-18 12:00:00' ORDER BY hour, scope_kind, scope_id, program, caller, resource, status_class"},
	{"refused", "SELECT hour, scope_kind, scope_id, program, caller, resource, refused, state FROM events.github_refused_hourly " +
		"WHERE hour >= '2026-12-18 10:00:00' AND hour <= '2026-12-18 12:00:00' ORDER BY hour, scope_kind, scope_id, program, caller, resource"},
	{"quota", "SELECT read_at, scope_kind, scope_id, program, resource, `limit`, remaining, used, reset FROM events.github_quota " +
		"WHERE read_at >= '2026-12-18 10:00:00' AND read_at < '2026-12-18 13:00:00' ORDER BY read_at, scope_kind, program, resource"},
	{"holds", "SELECT program, hold_id, scope_kind, scope_id, stops, stops_name, started_at, until, cause, detail FROM events.github_holds ORDER BY program, hold_id"},
}

func githubUseFigures(t *testing.T, store *telemetrytest.Store) map[string]string {
	t.Helper()
	figures := map[string]string{}
	for _, read := range githubUseReads {
		figures[read.name] = store.Query(t, telemetrytest.Reader, read.query)
	}
	return figures
}

func githubUseFigure(t *testing.T, store *telemetrytest.Store, name string) string {
	t.Helper()
	for _, read := range githubUseReads {
		if read.name == name {
			return store.Query(t, telemetrytest.Reader, read.query)
		}
	}
	t.Fatalf("no read of the GitHub use views is named %q", name)
	return ""
}

func githubUseHandCount(t *testing.T) map[string]string {
	t.Helper()
	hand := map[string]string{}
	for _, read := range githubUseReads {
		data, err := os.ReadFile(filepath.Join(githubUseDir, "hand-count", read.name+".tsv"))
		if err != nil {
			t.Fatal(err)
		}
		hand[read.name] = strings.TrimSuffix(string(data), "\n")
	}
	return hand
}

func githubUseDifference(figures, hand map[string]string) string {
	var difference strings.Builder
	for _, read := range githubUseReads {
		counts := map[string]int{}
		for _, line := range strings.Split(figures[read.name], "\n") {
			counts[line]++
		}
		for _, line := range strings.Split(hand[read.name], "\n") {
			counts[line]--
		}
		for _, line := range slices.Sorted(maps.Keys(counts)) {
			switch n := counts[line]; {
			case n > 0:
				fmt.Fprintf(&difference, "%s: the views give %d more than the hand count: %s\n", read.name, n, line)
			case n < 0:
				fmt.Fprintf(&difference, "%s: the hand count gives %d more than the views: %s\n", read.name, -n, line)
			}
		}
	}
	return difference.String()
}

var githubUseWrongCopies = []struct {
	name, view string
	changes    [][2]string
	read       string
	has        []string
	lacks      string
}{
	{"a missing hour filled with zero", githubUseEngine, [][2]string{
		{"expected, 'not collected', '') AS state", "expected, 'zero', '') AS state"},
		{"CAST(NULL AS Nullable(UInt64)) AS calls, state\nFROM slots", "CAST(if(state = 'zero', 0, NULL) AS Nullable(UInt64)) AS calls, if(state = 'zero', 'collected', 'not collected') AS shown_state\nFROM slots"},
		{"WHERE state = 'not collected'", "WHERE state IN ('not collected', 'zero')"},
	}, "calls", []string{
		"2026-12-18 11:00:00\tinstallation\t171974194\tlegion-daemon\tworkflow_reads\t\t\t0\tcollected",
		"2026-12-18 12:00:00\tinstallation\t171974194\tlegion-daemon\tworkflow_reads\t\t\t0\tcollected",
	}, ""},
	{"a caller with no call dropped", githubUseEngine, [][2]string{
		{"AND (resource != '' OR with_calls = 0)", "AND resource != ''"},
	}, "calls", nil, "\tidle_caller\t"},
	{"two holds of one scope merged", "github_holds", [][2]string{
		{"hold_id AS hold_key", "concat(hold_scope_kind, ':', hold_scope_id) AS hold_key"},
	}, "holds", []string{
		"legion-daemon\tinstallation:171974194\tinstallation\t171974194\tall\t\t2026-12-18 10:10:05.000000000\t2026-12-18 10:15:00.000000000\t",
	}, ""},
	{"a hold seen in one minute missed", "github_holds", [][2]string{
		{"GROUP BY program, hold_key", "GROUP BY program, hold_key\nHAVING dateDiff('second', started_at, until) >= 60"},
	}, "holds", nil, "\tapp\t"},
	{"a quiet hour read as no data", githubUseEngine, [][2]string{
		{"AS heard_from\n            PREWHERE (", "AS heard_from\n            PREWHERE (hour, scope_kind, scope_id, program) IN (SELECT hour, scope_kind, scope_id, program FROM events.github_rate_hour_cells WHERE caller != '') AND ("},
	}, "calls", []string{
		"2026-12-18 12:00:00\tinstallation\t171974194\tdispatch\tidle_caller\t\t\t\\N\tnot collected",
		"2026-12-18 12:00:00\tapp\t5341305\tdispatch\tplanted_caller\t\t\t\\N\tnot collected",
	}, ""},
	{"sequence gaps ignored", githubUseEngine, [][2]string{
		{"(program, scope_kind, scope_id, slot) IN (SELECT program, scope_kind, scope_id, gap_hour FROM gaps) AS in_gap", "0 AS in_gap"},
	}, "calls", []string{
		"2026-12-18 11:00:00\tinstallation\t171974194\tbroker\tairlock:default\tcore\t2xx\t118\tcollected",
		"2026-12-18 11:00:00\tinstallation\t171974194\tbroker\tbroker_mint\tcore\t2xx\t2\tcollected",
	}, ""},
	{"a refused call counted as an error", githubUseEngine, [][2]string{
		{"CAST(status_class AS String) AS status_class, calls\n                FROM cells\n                WHERE status_class != 'refused'",
			"if(status_class = 'refused', 'error', CAST(status_class AS String)) AS status_class, calls\n                FROM cells"},
	}, "calls", []string{
		"2026-12-18 10:00:00\tapp\t5341305\tlegion-daemon\ttoken_mint\tcore\terror\t1\tincomplete",
		"2026-12-18 10:00:00\tinstallation\t171974194\tlegion-daemon\tworkflow_reads\tcore\terror\t6\tincomplete",
	}, ""},
	{"a hold's first detail kept", "github_holds", [][2]string{
		{"argMax(hold_detail, ended) AS detail", "argMin(hold_detail, ended) AS detail"},
	}, "holds", []string{
		"legion-daemon\tinstallation:171974194@1797588605000\tinstallation\t171974194\tall\t\t2026-12-18 10:10:05.000000000\t2026-12-18 10:12:30.000000000\tsecondary_limit\tRetry-After: 115",
	}, ""},
	{"a refused-call row for each row of a caller's calls", "github_refused_hourly", [][2]string{
		{"SELECT DISTINCT hour, scope_kind, scope_id, program, caller, state", "SELECT hour, scope_kind, scope_id, program, caller, state"},
	}, "refused", nil, ""},
}

var githubUseViewNames = []string{"github_use_hourly", "github_refused_hourly", "github_quota", "github_holds"}

const githubUseEngine = "github_use_hourly_at"

func githubUseViews(t *testing.T) map[string]string {
	t.Helper()
	const create, replace = "CREATE VIEW IF NOT EXISTS events.", "CREATE OR REPLACE VIEW events."
	views := githubUseStatements(t, []string{create, replace}, append([]string{githubUseEngine}, githubUseViewNames...)...)
	for view, statement := range views {
		if body, ok := strings.CutPrefix(statement, create); ok {
			views[view] = replace + body
		}
	}
	return views
}

func githubUseMaterializedViews(t *testing.T) map[string]string {
	t.Helper()
	return githubUseStatements(t, []string{"CREATE MATERIALIZED VIEW IF NOT EXISTS events."}, "github_rate_hour_cells_mv", "github_rate_stream_hours_mv",
		"github_rate_stream_days_mv", "github_rate_hour_callers_mv", "github_rate_listed_callers_mv", "github_rate_holds_mv", "github_rate_readings_mv")
}

func githubUseStatements(t *testing.T, heads []string, names ...string) map[string]string {
	t.Helper()
	found := map[string]string{}
	files, err := fs.Glob(os.DirFS("schema"), "*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		text, err := os.ReadFile(filepath.Join("schema", file))
		if err != nil {
			t.Fatal(err)
		}
		statements, err := telemetry.Statements(string(text))
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range statements {
			for _, head := range heads {
				for _, name := range names {
					for _, end := range []string{"\n", " "} {
						if at := strings.Index(statement, head+name+end); at >= 0 {
							found[name] = statement[at:]
						}
					}
				}
			}
		}
	}
	if len(found) != len(names) {
		t.Fatalf("the migrations hold the statements of %d of %v", len(found), names)
	}
	return found
}

func TestGithubUseViewsGiveTheHandCount(t *testing.T) {
	store := migratedStore(t)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{{Project: "PUBLIC", Visibility: model.ProjectPublic, EventID: 1}}); err != nil {
		t.Fatalf("mark PUBLIC public: %v", err)
	}
	publishes, err := telemetrytest.LoadGithubUseFixture(filepath.Join(githubUseDir, "fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	var retired []telemetrytest.Publish
	for _, publish := range publishes {
		telemetrytest.Direct(t, store, publish)
		if publish.Subject != "" {
			retired = append(retired, publish)
		}
	}
	store.Settle(t)
	if len(retired) != 1 {
		t.Fatalf("the fixture publishes %d messages on the retired subject, want C's seq 90 alone", len(retired))
	}
	if stored := count(t, store, "SELECT count() FROM events.github_rate FINAL WHERE empty(malformed)"); stored != len(publishes)-len(retired) {
		t.Fatalf("events.github_rate holds %d messages in the form, want the fixture's %d on the lane", stored, len(publishes)-len(retired))
	}
	if on := count(t, store, "SELECT count() FROM events.bus WHERE stream = 'ENVOY_CI_EVENTS' AND subject = '"+retired[0].Subject+"'"); on != 1 {
		t.Fatalf("events.bus holds %d messages on the retired subject %s, want C's seq 90", on, retired[0].Subject)
	}
	hand := githubUseHandCount(t)
	if difference := githubUseDifference(githubUseFigures(t, store), hand); difference != "" {
		t.Fatalf("the views differ from the hand count:\n%s", difference)
	}
	t.Logf("c-github-use: %d messages published, %d of them on the retired CI subject; the views give the hand count: %d rows of calls, %d rows of refused calls, %d quota readings, %d holds",
		len(publishes), len(retired), strings.Count(hand["calls"], "\n")+1, strings.Count(hand["refused"], "\n")+1, strings.Count(hand["quota"], "\n")+1, strings.Count(hand["holds"], "\n")+1)

	views := githubUseViews(t)
	admin := store.Client(telemetrytest.Admin)
	for _, wrong := range githubUseWrongCopies {
		statement := views[wrong.view]
		for _, change := range wrong.changes {
			if n := strings.Count(statement, change[0]); n != 1 {
				t.Fatalf("wrong copy %q: events.%s's statement holds %q %d times, want once", wrong.name, wrong.view, change[0], n)
			}
			statement = strings.Replace(statement, change[0], change[1], 1)
		}
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("wrong copy %q: %v", wrong.name, err)
		}
		got := githubUseFigures(t, store)
		difference := githubUseDifference(got, hand)
		if difference == "" {
			t.Errorf("control: the wrong copy %q gives the hand count, so the comparison cannot fail", wrong.name)
		}
		lines := strings.Split(got[wrong.read], "\n")
		for _, line := range wrong.has {
			if !slices.ContainsFunc(lines, func(each string) bool { return strings.HasPrefix(each, line) }) {
				t.Errorf("control: the wrong copy %q gives no line %q in %s:\n%s", wrong.name, line, wrong.read, got[wrong.read])
			}
		}
		if wrong.lacks != "" && strings.Contains(got[wrong.read], wrong.lacks) {
			t.Errorf("control: the wrong copy %q still gives %q in %s:\n%s", wrong.name, wrong.lacks, wrong.read, got[wrong.read])
		}
		t.Logf("control: the wrong copy %q fails the comparison:\n%s", wrong.name, difference)
		if err := admin.Exec(t.Context(), views[wrong.view]); err != nil {
			t.Fatalf("put events.%s back: %v", wrong.view, err)
		}
	}
	if difference := githubUseDifference(githubUseFigures(t, store), hand); difference != "" {
		t.Errorf("with each wrong copy replaced by its view again, the views differ from the hand count:\n%s", difference)
	}

	onLane := retired[0]
	onLane.Subject = ""
	telemetrytest.Direct(t, store, onLane)
	store.Settle(t)
	got := githubUseFigures(t, store)
	const counted = "2026-12-18 11:00:00\tinstallation\t171974194\tbroker\tairlock:default\tcore\t2xx\t120\tcollected"
	if !slices.Contains(strings.Split(got["calls"], "\n"), counted) {
		t.Errorf("control: C's seq 90 published on its lane gives no line %q, so the retired reading's absence is not the views' doing:\n%s", counted, got["calls"])
	} else {
		t.Logf("control: C's seq 90 published on its lane makes C's second hour %q", counted)
	}
}

func TestLegionReaderReadsNoGithubUseRowOfAProjectNotMarkedPublic(t *testing.T) {
	store := migratedStore(t)
	ctx := t.Context()
	if err := telemetry.StoreSnapshot(ctx, store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PB", Visibility: model.ProjectPublic, EventID: 1}, {Project: "PV", Visibility: model.ProjectPrivate, EventID: 1},
	}); err != nil {
		t.Fatalf("mark PB public and PV private: %v", err)
	}
	publishes, err := telemetrytest.LoadGithubUseFixture(filepath.Join(githubUseDir, "fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	for _, publish := range publishes {
		if !strings.Contains(string(publish.Payload), `"project":"PUBLIC"`) || !strings.Contains(string(publish.Payload), `"read_at":"2026-12-18T10:`) {
			continue
		}
		for _, project := range []string{"PB", "PV", "PU"} {
			payload := strings.Replace(string(publish.Payload), `"project":"PUBLIC"`, `"project":"`+project+`"`, 1)
			payload = strings.Replace(payload, `"deployment":"box-b"`, `"deployment":"box-`+strings.ToLower(project)+`"`, 1)
			payload = strings.ReplaceAll(payload, `"hold_id":"`, `"hold_id":"`+project+`/`)
			telemetrytest.Direct(t, store, telemetrytest.Publish{Route: "github-rate", Payload: []byte(payload)})
			sent++
		}
	}
	store.Settle(t)
	if stored := store.Query(t, telemetrytest.Admin, "SELECT arraySort(groupUniqArray(project)) FROM events.github_rate"); stored != "['PB','PU','PV']" {
		t.Fatalf("events.github_rate holds messages of %s after %d publishes, want of PB, PU and PV", stored, sent)
	}
	reads := [][3]string{
		{"github_use_hourly", "SELECT toString(sum(calls)) FROM events.github_use_hourly WHERE hour = '2026-12-18 10:00:00'", "62"},
		{"github_refused_hourly", "SELECT toString(sum(refused)) FROM events.github_refused_hourly WHERE hour = '2026-12-18 10:00:00'", "7"},
		{"github_quota", "SELECT arrayStringConcat(arraySort(groupUniqArray(deployment)), ',') FROM events.github_quota", "box-pb"},
		{"github_holds", "SELECT arrayStringConcat(arraySort(groupUniqArray(splitByChar('/', hold_id)[1])), ',') FROM events.github_holds", "PB"},
	}
	for _, read := range reads {
		if got := store.Query(t, telemetrytest.Reader, read[1]); got != read[2] {
			t.Errorf("legion_reader reads %s in events.%s, want %s: PB's rows alone (B's 56 workflow reads and 6 token mints of the first hour, its 7 refused calls, its readings, its holds)", got, read[0], read[2])
		}
	}
	views := githubUseViews(t)
	admin := store.Client(telemetrytest.Admin)
	const rule = "project = '' OR project IN (SELECT project_key FROM events.public_projects)"
	for view, statement := range views {
		if n := strings.Count(statement, rule); n == 0 {
			t.Fatalf("control: events.%s's statement holds no project rule", view)
		}
		if err := admin.Exec(ctx, strings.ReplaceAll(statement, rule, "1")); err != nil {
			t.Fatalf("control: events.%s without its project rules: %v", view, err)
		}
	}
	for _, read := range reads {
		if got := store.Query(t, telemetrytest.Reader, read[1]); got == read[2] {
			t.Errorf("control: events.%s without its project rule shows legion_reader %s, PB's rows alone, so the check cannot fail", read[0], got)
		} else {
			t.Logf("control: events.%s without its project rule shows legion_reader %s", read[0], got)
		}
	}
}

func TestGithubUseViewsAnchorWindowOnVisibleHours(t *testing.T) {
	store := migratedStore(t)
	ctx := t.Context()
	if err := telemetry.StoreSnapshot(ctx, store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PUBLIC", Visibility: model.ProjectPublic, EventID: 1},
		{Project: "PRIVATE", Visibility: model.ProjectPrivate, EventID: 1},
	}); err != nil {
		t.Fatal(err)
	}

	now := store.Query(t, telemetrytest.Admin, "SELECT toString(toStartOfHour(now('UTC')))")
	admin := store.Client(telemetrytest.Admin)
	insertCaller := func(daysAgo int, scope, project string) {
		t.Helper()
		if err := admin.Exec(ctx, fmt.Sprintf(`INSERT INTO events.github_rate_hour_callers
			(hour, scope_kind, scope_id, program, project, listed_callers, last_leaving)
			WITH toDateTime('%s', 'UTC') - INTERVAL %d DAY AS report_hour
			SELECT report_hour, 'installation', '%s', 'fixture', '%s', ['caller'],
				argMaxState(toUInt8(1), toDateTime64(report_hour, 9, 'UTC'))`, now, daysAgo, scope, project)); err != nil {
			t.Fatalf("insert caller for %s: %v", scope, err)
		}
	}
	assertViews := func(stage, wantUse, wantRefused string) {
		t.Helper()
		if got := store.Query(t, telemetrytest.Reader, "SELECT scope_id FROM events.github_use_hourly ORDER BY scope_id"); got != wantUse {
			t.Errorf("%s: github_use_hourly scopes = %q, want %q", stage, got, wantUse)
		}
		if got := store.Query(t, telemetrytest.Reader, "SELECT scope_id, refused FROM events.github_refused_hourly ORDER BY scope_id"); got != wantRefused {
			t.Errorf("%s: github_refused_hourly scopes and refused counts = %q, want %q", stage, got, wantRefused)
		}
	}

	insertCaller(40, "unscoped", "")
	if err := admin.Exec(ctx, fmt.Sprintf(`INSERT INTO events.github_rate_hour_cells
		(hour, row_kind, caller, resource, status_class, scope_kind, scope_id, program, calls_by_seq)
		SELECT toDateTime('%s', 'UTC') - INTERVAL 40 DAY, 1, 'caller', 'core', 'refused',
			'installation', 'unscoped', 'fixture', ([toUInt32(1)], [toUInt32(7)])`, now)); err != nil {
		t.Fatal(err)
	}
	assertViews("only unscoped activity", "unscoped", "unscoped\t7")

	insertCaller(40, "private-inside", "PRIVATE")
	assertViews("private activity inside the visible window stays hidden", "unscoped", "unscoped\t7")

	insertCaller(0, "private-current", "PRIVATE")
	assertViews("newer private activity does not move the window", "unscoped", "unscoped\t7")

	insertCaller(4, "public", "PUBLIC")
	assertViews("newer public activity moves the window", "public", "public\t0")
}

func githubUsePayload(t *testing.T, process, started string, seq int, readAt string, previous any, calls int, holds []any, absent bool) json.RawMessage {
	t.Helper()
	payload := map[string]any{
		"scope_kind": "installation", "scope_id": "171974194", "app_id": 5341305, "installation_id": 171974194, "account": "example-org",
		"deployment": "dispatch", "project": "", "program": "dispatch", "process": process, "process_started_at": started,
		"seq": seq, "read_at": readAt, "previous_read_at": previous, "leaving": false,
		"windows":   []any{},
		"callers":   []any{map[string]any{"caller": "planted_caller", "calls": []any{map[string]any{"resource": "core", "status_class": "2xx", "count": calls}}}},
		"holds_set": holds,
	}
	if absent {
		delete(payload, "leaving")
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestGithubUseViewsMarkAnUnclosedProcessLastHourIncomplete(t *testing.T) {
	store := migratedStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	hour := now.Truncate(time.Hour).Add(-2 * time.Hour)
	started := hour.Add(-time.Hour)
	stamp := func(at time.Time) string { return at.Format(time.RFC3339Nano) }
	publish := func(process string, seq int, at time.Time, previous any, calls int, leaving bool) {
		t.Helper()
		data := githubUsePayload(t, process, stamp(started), seq, stamp(at), previous, calls, []any{}, false)
		if leaving {
			var payload map[string]any
			if err := json.Unmarshal(data, &payload); err != nil {
				t.Fatal(err)
			}
			payload["leaving"] = true
			var err error
			data, err = json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
		}
		telemetrytest.Direct(t, store, telemetrytest.Publish{Route: "github-rate", Payload: data})
	}
	stateAt := func(at time.Time) string {
		t.Helper()
		query := fmt.Sprintf("SELECT state, sum(calls) FROM events.github_use_hourly WHERE scope_kind = 'installation' AND scope_id = '171974194' AND program = 'dispatch' AND caller = 'planted_caller' AND hour = toDateTime('%s', 'UTC') GROUP BY state", at.UTC().Format("2006-01-02 15:04:05"))
		return store.Query(t, telemetrytest.Reader, query)
	}
	old := hour.Add(10 * time.Minute)
	other := hour.Add(12 * time.Minute)
	publish("stopped/1", 1, old, nil, 3, false)
	publish("running/1", 1, other, nil, 4, false)
	publish("running/1", 2, now, stamp(other), 0, false)
	store.Settle(t)
	if got := stateAt(hour); got != "incomplete\t7" {
		t.Errorf("the last hour of the unclosed process, with another process reporting, is %q; want incomplete and 7 observed calls", got)
	}
	if got := stateAt(now.Truncate(time.Hour)); got != "collected\t0" {
		t.Errorf("the live process's current hour is %q; want collected and 0 calls", got)
	}

	publish("stopped/1", 2, hour.Add(20*time.Minute), stamp(old), 0, true)
	store.Settle(t)
	if got := stateAt(hour); got != "collected\t7" {
		t.Errorf("control: the same process's final leaving message makes its hour %q; want collected and 7 calls", got)
	}

	delayed := hour.Add(30 * time.Minute)
	publish("delayed/1", 1, delayed, nil, 5, false)
	store.Settle(t)
	if got := stateAt(hour); got != "incomplete\t12" {
		t.Errorf("the delayed process's last hour is %q; want incomplete and 12 observed calls", got)
	}
	publish("delayed/1", 2, now, stamp(delayed), 0, false)
	store.Settle(t)
	if got := stateAt(hour); got != "collected\t12" {
		t.Errorf("the delayed process's later message makes its earlier hour %q; want collected and 12 calls", got)
	}
}

func TestGithubUseViewsKeepPrivateStopsOutOfIncomplete(t *testing.T) {
	store := migratedStore(t)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PB", Visibility: model.ProjectPublic, EventID: 1},
		{Project: "PV", Visibility: model.ProjectPrivate, EventID: 1},
	}); err != nil {
		t.Fatalf("mark PB public and PV private: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	hour := now.Truncate(time.Hour).Add(-2 * time.Hour)
	started := hour.Add(-time.Hour).Format(time.RFC3339Nano)
	publicFirst := hour.Add(10 * time.Minute).Format(time.RFC3339Nano)
	privateFirst := hour.Add(20 * time.Minute).Format(time.RFC3339Nano)
	publish := func(project, process string, seq int, readAt string, previous any) {
		t.Helper()
		data := githubUsePayload(t, process, started, seq, readAt, previous, 1, []any{}, false)
		var payload map[string]any
		if err := json.Unmarshal(data, &payload); err != nil {
			t.Fatal(err)
		}
		payload["program"], payload["project"], payload["deployment"] = "legion-daemon", project, process
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		telemetrytest.Direct(t, store, telemetrytest.Publish{Route: "github-rate", Payload: data})
	}
	publish("PB", "public/1", 1, publicFirst, nil)
	publish("PB", "public/1", 2, now.Format(time.RFC3339Nano), publicFirst)
	publish("PV", "private/1", 1, privateFirst, nil)
	store.Settle(t)
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT countIf(project = 'PB'), countIf(project = 'PV') FROM events.github_rate FINAL"); got != "2\t1" {
		t.Fatalf("the store has (public, private) messages %q, want 2 and 1", got)
	}
	query := fmt.Sprintf("SELECT state, sum(calls) FROM events.github_use_hourly WHERE program = 'legion-daemon' AND scope_id = '171974194' AND hour = toDateTime('%s', 'UTC') GROUP BY state", hour.Format("2006-01-02 15:04:05"))
	if got := store.Query(t, telemetrytest.Reader, query); got != "collected\t1" {
		t.Errorf("legion_reader sees %q for the public hour, want collected and 1 call", got)
	}
	view := githubUseViews(t)[githubUseEngine]
	const rule = "FROM events.github_rate_stream_days\n            PREWHERE (project = '' OR project IN (SELECT project_key FROM events.public_projects))\n            GROUP BY program, scope_kind, scope_id, project, deployment, process, process_started"
	const without = "FROM events.github_rate_stream_days\n            PREWHERE 1\n            GROUP BY program, scope_kind, scope_id, project, deployment, process, process_started"
	if n := strings.Count(view, rule); n != 1 {
		t.Fatalf("control: the timeout step's project rule occurs %d times, want 1", n)
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), strings.Replace(view, rule, without, 1)); err != nil {
		t.Fatalf("control: remove the timeout step's project rule: %v", err)
	}
	if got := store.Query(t, telemetrytest.Reader, query); got != "incomplete\t1" {
		t.Errorf("control: without the timeout step's filter legion_reader sees %q, want incomplete and 1 call", got)
	} else {
		t.Log("control: removing only the timeout filter exposes the private stop as an incomplete public hour")
	}
}

func TestGithubUseViewsTimeoutBoundary(t *testing.T) {
	store := migratedStore(t)
	anchorText := store.Query(t, telemetrytest.Admin, "SELECT toString(now64(9, 'UTC'))")
	anchor, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", anchorText, time.UTC)
	if err != nil {
		t.Fatalf("parse ClickHouse time %q: %v", anchorText, err)
	}
	started := anchor.Add(-time.Hour).Format(time.RFC3339Nano)
	under := anchor.Add(-10*time.Minute + time.Second)
	over := anchor.Add(-10*time.Minute - time.Second)
	publish := func(scope string, at time.Time) {
		t.Helper()
		data := githubUsePayload(t, "boundary/1", started, 1, at.Format(time.RFC3339Nano), nil, 1, []any{}, false)
		var payload map[string]any
		if err := json.Unmarshal(data, &payload); err != nil {
			t.Fatal(err)
		}
		id, err := strconv.ParseUint(scope, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		payload["scope_id"], payload["installation_id"] = scope, id
		data, err = json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		telemetrytest.Direct(t, store, telemetrytest.Publish{Route: "github-rate", Payload: data})
	}
	publish("171974195", under)
	publish("171974196", over)
	store.Settle(t)
	views := githubUseViews(t)
	const clock = "now64(9, 'UTC')"
	if n := strings.Count(views["github_use_hourly"], clock); n != 1 {
		t.Fatalf("events.github_use_hourly reads the clock %d times, want 1", n)
	}
	engine := views[githubUseEngine]
	const threshold = "INTERVAL 10 MINUTE"
	if n := strings.Count(engine, threshold); n != 1 {
		t.Fatalf("the ten-minute timeout occurs %d times, want 1", n)
	}
	admin := store.Client(telemetrytest.Admin)
	setView := func(statement string) {
		t.Helper()
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("install the timeout view: %v", err)
		}
	}
	stateAt := func(scope string, at time.Time) string {
		t.Helper()
		query := fmt.Sprintf("SELECT state FROM events.github_use_hourly WHERE scope_id = '%s' AND hour = toDateTime('%s', 'UTC')", scope, at.Truncate(time.Hour).Format("2006-01-02 15:04:05"))
		return store.Query(t, telemetrytest.Reader, query)
	}
	setView(strings.Replace(views["github_use_hourly"], clock, "toDateTime64('"+anchorText+"', 9, 'UTC')", 1))
	if got := stateAt("171974195", under); got != "collected" {
		t.Errorf("a report 9m59s old reads %q, want collected", got)
	}
	if got := stateAt("171974196", over); got != "incomplete" {
		t.Errorf("a report 10m01s old reads %q, want incomplete", got)
	}
	setView(strings.Replace(engine, threshold, "INTERVAL 9 MINUTE", 1))
	if got := stateAt("171974195", under); got != "incomplete" {
		t.Errorf("control: a nine-minute timeout reads %q for 9m59s, want incomplete", got)
	}
	setView(strings.Replace(engine, threshold, "INTERVAL 11 MINUTE", 1))
	if got := stateAt("171974196", over); got != "collected" {
		t.Errorf("control: an eleven-minute timeout reads %q for 10m01s, want collected", got)
	}
	setView(engine)
	setView(views["github_use_hourly"])
}

func TestGithubUseViewsReadOneHoldOfTwoProcessesAndNoMalformedMessage(t *testing.T) {
	store := migratedStore(t)
	hold := []any{map[string]any{"hold_id": "installation:171974194@1797588005000", "scope_kind": "installation", "scope_id": "171974194",
		"stops": "all", "stops_name": "", "started_at": "2026-12-18T10:00:05Z", "until": "2026-12-18T10:02:00Z", "cause": "primary_limit", "detail": ""}}
	for _, payload := range []json.RawMessage{
		githubUsePayload(t, "dispatch-x/1", "2026-12-18T09:00:00Z", 1, "2026-12-18T10:00:10Z", nil, 3, hold, false),
		githubUsePayload(t, "dispatch-y/1", "2026-12-18T09:00:30Z", 1, "2026-12-18T10:00:20Z", nil, 4, hold, false),
		githubUsePayload(t, "dispatch-x/1", "2026-12-18T09:00:00Z", 2, "2026-12-18T10:01:10Z", "2026-12-18T10:00:10Z", 1000, []any{}, true),
	} {
		telemetrytest.Direct(t, store, telemetrytest.Publish{Route: "github-rate", Payload: payload})
	}
	store.Settle(t)
	if got := store.Query(t, telemetrytest.Admin, "SELECT count(), countIf(notEmpty(malformed)) FROM events.github_rate FINAL"); got != "3\t1" {
		t.Fatalf("events.github_rate holds (messages, malformed) %q, want 3 messages, 1 malformed", got)
	}
	const holds = "SELECT hold_id, processes, cause FROM events.github_holds"
	const calls = "SELECT toString(sum(calls)) FROM events.github_use_hourly WHERE hour = '2026-12-18 10:00:00' AND caller = 'planted_caller'"
	if got, want := store.Query(t, telemetrytest.Reader, holds), "installation:171974194@1797588005000\t2\tprimary_limit"; got != want {
		t.Errorf("events.github_holds gives %q, want one row of the hold, reported by 2 processes: %q", got, want)
	}
	if got := store.Query(t, telemetrytest.Reader, calls); got != "7" {
		t.Errorf("events.github_use_hourly gives %s calls of planted_caller in the hour, want the well-formed messages' 7", got)
	}

	views := githubUseViews(t)
	admin := store.Client(telemetrytest.Admin)
	byProcess := strings.Replace(views["github_holds"], "GROUP BY program, hold_key", "GROUP BY program, hold_key, reporter", 1)
	if byProcess == views["github_holds"] {
		t.Fatal("control: events.github_holds's statement holds no GROUP BY program, hold_key")
	}
	if err := admin.Exec(t.Context(), byProcess); err != nil {
		t.Fatalf("control: events.github_holds grouped by process: %v", err)
	}
	if got := count(t, store, "SELECT count() FROM events.github_holds"); got != 2 {
		t.Errorf("control: events.github_holds grouped by process too gives %d rows, want the hold twice, so the check can fail", got)
	}
	for name, statement := range githubUseMaterializedViews(t) {
		if name == "github_rate_holds_mv" || name == "github_rate_readings_mv" {
			continue
		}
		if n := strings.Count(statement, "WHERE empty(malformed)"); n != 1 {
			t.Fatalf("control: events.%s's statement holds its rule on malformed messages %d times, want once", name, n)
		}
		for _, step := range []string{"DROP VIEW events." + name + " SYNC", strings.Replace(statement, "WHERE empty(malformed)", "WHERE 1", 1)} {
			if err := admin.Exec(t.Context(), step); err != nil {
				t.Fatalf("control: events.%s taking malformed messages: %v", name, err)
			}
		}
	}
	for _, step := range []string{"TRUNCATE TABLE events.github_rate_hour_cells SYNC", "TRUNCATE TABLE events.github_rate_stream_hours SYNC",
		"TRUNCATE TABLE events.github_rate_stream_days SYNC", "TRUNCATE TABLE events.github_rate_hour_callers SYNC",
		"TRUNCATE TABLE events.github_rate_listed_callers SYNC", "INSERT INTO events.github_rate SELECT * FROM events.github_rate FINAL"} {
		if err := admin.Exec(t.Context(), step); err != nil {
			t.Fatalf("control: %s: %v", step, err)
		}
	}
	if got := store.Query(t, telemetrytest.Reader, calls); got != "1007" {
		t.Errorf("control: with the views' tables filled from malformed messages too, events.github_use_hourly gives %s calls, want 1007, the malformed message's 1,000 among them, so the check can fail", got)
	} else {
		t.Logf("control: with the views' tables filled from malformed messages too, events.github_use_hourly counts %s calls", got)
	}
}

func TestGithubUseViewsCountACopiedMessageOnce(t *testing.T) {
	store := migratedStore(t)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{{Project: "PUBLIC", Visibility: model.ProjectPublic, EventID: 1}}); err != nil {
		t.Fatalf("mark PUBLIC public: %v", err)
	}
	publishes, err := telemetrytest.LoadGithubUseFixture(filepath.Join(githubUseDir, "fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	copied := 0
	for _, publish := range publishes {
		telemetrytest.Direct(t, store, publish)
		onLane := publish.Subject == ""
		if onLane && (strings.Contains(string(publish.Payload), `"program":"broker"`) || strings.Contains(string(publish.Payload), `"program":"legion-daemon"`)) {
			telemetrytest.Direct(t, store, publish)
			copied++
		}
	}
	store.Settle(t)
	const sums = "SELECT sum(messages) FROM events.github_rate_hour_cells WHERE program IN ('broker', 'legion-daemon') AND row_kind = 0"
	if got := count(t, store, sums); copied == 0 || got < 2*copied {
		t.Fatalf("the sums count %d of B's and C's messages written, want each of their %d messages at least twice", got, copied)
	}
	hand := githubUseHandCount(t)
	if difference := githubUseDifference(githubUseFigures(t, store), hand); difference != "" {
		t.Fatalf("with B's and C's %d messages written twice, the views differ from the hand count:\n%s", copied, difference)
	}
	t.Logf("B's and C's %d messages written twice: the views give the hand count", copied)

	views := githubUseViews(t)
	for _, control := range []struct{ view, read, rule, wrong, twice, what string }{
		{githubUseEngine, "calls", "copies = distinct_seqs AS summed", "1 AS summed",
			"2026-12-18 10:00:00\tinstallation\t171974194\tbroker\tairlock:default\tcore\t2xx\t240\tcollected", "C's 120 calls counted twice"},
		{"github_refused_hourly", "refused", "arraySum(tupleElement(maxMap(calls_by_seq), 2)) AS by_process", "sum(calls) AS by_process",
			"2026-12-18 10:00:00\tinstallation\t171974194\tlegion-daemon\tworkflow_reads\tcore\t12\tincomplete", "B's 6 refused calls counted twice"},
	} {
		statement := views[control.view]
		if n := strings.Count(statement, control.rule); n != 1 {
			t.Fatalf("control: events.%s's statement holds %q %d times, want once", control.view, control.rule, n)
		}
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), strings.Replace(statement, control.rule, control.wrong, 1)); err != nil {
			t.Fatalf("control: events.%s read from the sums: %v", control.view, err)
		}
		got := githubUseFigure(t, store, control.read)
		if !slices.Contains(strings.Split(got, "\n"), control.twice) {
			t.Errorf("control: events.%s read from the sums gives no line %q, %s:\n%s", control.view, control.twice, control.what, got)
		} else {
			t.Logf("control: read from the sums, events.%s gives %q, %s", control.view, control.twice, control.what)
		}
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("put events.%s back: %v", control.view, err)
		}
	}
}

func githubUseFixtureInstant(t *testing.T, store *telemetrytest.Store) (string, bool) {
	t.Helper()
	const fixtureClock = "SELECT count() FROM system.tables WHERE database = 'events' AND name = 'github_use_fixture_clock'"
	seeded := count(t, store, fixtureClock) != 0
	if !seeded {
		if os.Getenv("TELEMETRY_GITHUB_USE_REQUIRE_SEED") == "1" {
			t.Fatal("the ClickHouse service did not start with the GitHub-use fixture")
		}
		admin := store.Client(telemetrytest.Admin)
		for _, file := range []string{"history.sql", "history-edges.sql"} {
			text, err := os.ReadFile(filepath.Join(githubUseDir, file))
			if err != nil {
				t.Fatal(err)
			}
			statements, err := telemetry.Statements(string(text))
			if err != nil {
				t.Fatal(err)
			}
			for _, statement := range statements {
				if err := admin.Exec(t.Context(), statement); err != nil {
					t.Fatalf("load the GitHub-use fixture from %s: %v", file, err)
				}
			}
		}
	}
	return store.Query(t, telemetrytest.Admin, "SELECT toString(instant) FROM events.github_use_fixture_clock"), seeded
}

func checkGithubUseCompaction(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	const changed = `SELECT table_name, sumIf(rows, stage = 'before') AS before_rows, sumIf(rows, stage = 'after') AS after_rows
		FROM events.github_use_compaction_parts GROUP BY table_name
		HAVING countIf(stage = 'before') != 1 OR countIf(stage = 'after') != 1 OR before_rows != after_rows
		ORDER BY table_name`
	if got := store.Query(t, telemetrytest.Admin, changed); got != "" {
		t.Fatalf("compacting GitHub history changed physical rows (table, before, after):\n%s", got)
	}
	const compacted = `SELECT before_parts, after_parts FROM (
		SELECT maxIf(parts, stage = 'before') AS before_parts, maxIf(parts, stage = 'after') AS after_parts
		FROM events.github_use_compaction_parts WHERE table_name = 'github_rate'
	) WHERE before_parts > after_parts AND after_parts > 0`
	parts := store.Query(t, telemetrytest.Admin, compacted)
	if parts == "" {
		t.Fatal("the fixture's compaction did not leave fewer active parts in events.github_rate")
	}
	t.Logf("active parts in events.github_rate before and after compaction: %s", parts)
}

func checkGithubUseRawHistory(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	const parity = `WITH fixture AS (
		SELECT * FROM events.github_use_history_rows(first_day = 0, days = 45)
		UNION ALL SELECT * FROM events.github_use_edge_quiet
		UNION ALL SELECT * FROM events.github_use_edge_lost
		UNION ALL SELECT * FROM events.github_use_edge_future
	)
	SELECT sum(stored), sum(expected), countIf(stored != expected) FROM (
		SELECT * EXCEPT (side), countIf(side = 1) AS stored, countIf(side = 2) AS expected FROM (
			SELECT *, 1 AS side FROM events.github_rate FINAL UNION ALL SELECT *, 2 AS side FROM fixture
		) GROUP BY ALL
	)`
	got := strings.Split(store.Query(t, telemetrytest.Admin, parity), "\t")
	if len(got) != 3 || got[0] != got[1] || got[0] == "0" || got[2] != "0" {
		t.Fatalf("the raw GitHub history after FINAL differs from the fixture (stored, expected, mismatched): %v", got)
	}
	t.Logf("events.github_rate FINAL matches all %s raw fixture rows", got[0])
}

const githubUseWindow = "least(toStartOfHour(now('UTC')), (SELECT max(hour) FROM events.github_rate_hour_callers " +
	"WHERE project = '' OR project IN (SELECT project_key FROM events.public_projects))) - INTERVAL 35 DAY"

const (
	githubUseOldHourly       = "control.old_github_use_hourly"
	githubUseOldViewHead     = "\nDEFINER = CURRENT_USER SQL SECURITY DEFINER AS\n"
	githubUseInstallation    = "scope_kind = 'installation' AND scope_id = '171974193' AND hour >= toStartOfHour(now('UTC')) - INTERVAL 30 DAY"
	githubUseHistoricalPanel = "SELECT * FROM " + githubUseOldHourly + " WHERE " + githubUseInstallation
)

var githubUseClockReads = []string{"now('UTC')", "now64(9, 'UTC')"}

func githubUseAt(t *testing.T, at, statement string) string {
	t.Helper()
	instant, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", at, time.UTC)
	if err != nil {
		t.Fatalf("parse ClickHouse time %q: %v", at, err)
	}
	fixed := strings.NewReplacer(githubUseClockReads[0], "toDateTime('"+instant.Format(time.DateTime)+"', 'UTC')",
		githubUseClockReads[1], "toDateTime64('"+at+"', 9, 'UTC')").Replace(statement)
	lower := strings.ToLower(fixed)
	if strings.Contains(lower, "now(") || strings.Contains(lower, "now64(") || strings.Contains(lower, "current_timestamp") {
		t.Fatalf("a statement reads the clock in a form other than %q:\n%s", githubUseClockReads, fixed)
	}
	return fixed
}

func githubUseCompare(t *testing.T, store *telemetrytest.Store, view, where string) []string {
	t.Helper()
	query := strings.NewReplacer("@NEW@", "events."+view, "@OLD@", "control.old_"+view, "@WHERE@", where).Replace(
		"SELECT sum(rows_now), sum(rows_before), countIf(rows_now != rows_before) FROM (" +
			"SELECT * EXCEPT (side), countIf(side = 1) AS rows_now, countIf(side = 2) AS rows_before FROM (" +
			"SELECT *, 1 AS side FROM (SELECT * FROM @NEW@ @WHERE@) UNION ALL SELECT *, 2 AS side FROM (SELECT * FROM @OLD@ @WHERE@)) GROUP BY ALL)")
	return strings.Split(store.Query(t, telemetrytest.Admin, query), "\t")
}

func TestGithubUseViewsReadThirtyDaysUnderTheReaderLimits(t *testing.T) {
	began := time.Now()
	store := migratedStore(t)
	instant, seeded := githubUseFixtureInstant(t, store)
	t.Logf("the migrated store is ready in %s", time.Since(began).Round(time.Millisecond))
	if seeded {
		checkGithubUseCompaction(t, store)
	}
	checkGithubUseRawHistory(t, store)
	ctx := t.Context()
	admin := store.Client(telemetrytest.Admin)
	const snapshots = `SELECT project_key, visibility, event_id, is_snapshot, repositories
		FROM events.project_visibility FINAL WHERE project_key IN ('PUBLIC', 'PRIV') ORDER BY project_key`
	const wantSnapshots = "PRIV\tprivate\t1\t1\t[]\nPUBLIC\tpublic\t1\t1\t[]"
	if got := store.Query(t, telemetrytest.Admin, snapshots); got != wantSnapshots {
		t.Fatalf("the seeded visibility snapshots read %q, want %q", got, wantSnapshots)
	}
	const publicProjects = "SELECT project_key FROM events.public_projects WHERE project_key IN ('PUBLIC', 'PRIV') ORDER BY project_key"
	if got := store.Query(t, telemetrytest.Admin, publicProjects); got != "PUBLIC" {
		t.Fatalf("the fixture's public projects are %q, want PUBLIC alone", got)
	}
	const historyCounts = `SELECT count(), countIf(notEmpty(malformed)), countIf(project = 'PRIV'),
		uniqExactIf(process_started_at, process = 'proc3/1') FROM events.github_rate FINAL`
	written := strings.Split(store.Query(t, telemetrytest.Admin, historyCounts), "\t")
	if len(written) != 4 {
		t.Fatalf("the fixture's counts (messages, malformed, private, proc3/1 starts) are %q", written)
	}
	const historicalMessages = 482_146
	messages, err := strconv.Atoi(written[0])
	if err != nil || messages < historicalMessages {
		t.Fatalf("the fixture has %q final raw messages, want at least the historical %d", written[0], historicalMessages)
	}
	malformed, err := strconv.Atoi(written[1])
	if err != nil || malformed <= 0 {
		t.Fatalf("the fixture has %q malformed messages, want more than zero", written[1])
	}
	if written[2] == "0" || written[3] != "2" {
		t.Fatalf("the fixture holds (messages of PRIV, starts of proc3/1) %v, want a private project's messages and the restart's two starts", written[2:])
	}
	const gapRows = `WITH (SELECT starts FROM events.github_use_fixture_clock) AS fixture_start,
		dateDiff('minute', fixture_start, read_at) AS fixture_minute
		SELECT fixture_minute, seq, dateDiff('minute', fixture_start, previous_read_at)
		FROM events.github_rate FINAL
		WHERE project = '%s' AND process = '%s' AND empty(malformed) AND fixture_minute BETWEEN %d AND %d
		ORDER BY fixture_minute`
	checkGap := func(project, process string, first, last int, want string) {
		t.Helper()
		if got := store.Query(t, telemetrytest.Admin, fmt.Sprintf(gapRows, project, process, first, last)); got != want {
			t.Fatalf("the seeded %s gap has (minute, seq, previous minute):\n%s\nwant:\n%s", process, got, want)
		}
	}
	const wantShortGap = "7992\t7993\t7991\n7993\t7994\t7992\n7994\t7995\t7993\n7995\t7996\t7994\n" +
		"7996\t7997\t7995\n7997\t7998\t7996\n7998\t7999\t7997\n7999\t8000\t7998\n" +
		"8003\t8004\t8002\n8004\t8005\t8003\n8005\t8006\t8004\n8006\t8007\t8005\n8007\t8008\t8006\n" +
		"8008\t8009\t8007\n8009\t8010\t8008\n8010\t8011\t8009\n8011\t8012\t8010\n8012\t8013\t8011"
	checkGap("PUBLIC", "proc3/1", 7992, 8012, wantShortGap)
	checkGap("", "proc1/1", 12000, 12091, "12000\t12001\t11999\n12091\t12092\t12090")
	const publicCells = `SELECT sum(messages) FROM events.github_rate_hour_cells
		WHERE row_kind = 0 AND project = 'PUBLIC' AND process = 'proc3/1'
			AND hour = (SELECT starts + INTERVAL 133 HOUR FROM events.github_use_fixture_clock)`
	if count(t, store, publicCells) == 0 {
		t.Fatal("the public proc3/1 gap hour has no messages in the seeded hourly cells")
	}
	text, err := os.ReadFile(filepath.Join(githubUseDir, "views-before-the-aggregate.sql"))
	if err != nil {
		t.Fatal(err)
	}
	statements, err := telemetry.Statements(string(text))
	if err != nil {
		t.Fatal(err)
	}
	before := map[string]string{}
	for _, statement := range statements {
		for _, view := range githubUseViewNames {
			head := "CREATE VIEW IF NOT EXISTS events." + view + "\n"
			if _, definition, ok := strings.Cut(statement, head); ok {
				const as = "SQL SECURITY DEFINER AS\n"
				if _, query, ok := strings.Cut(definition, as); ok {
					before[view] = query
				}
			}
		}
	}
	if len(before) != len(githubUseViewNames) {
		t.Fatalf("%s holds the statements of %d of the %d views", "views-before-the-aggregate.sql", len(before), len(githubUseViewNames))
	}
	copies := count(t, store, "SELECT sum(messages) FROM events.github_rate_hour_cells WHERE row_kind = 0") - (messages - malformed)
	if copies <= 0 {
		t.Fatalf("the sums count %d messages more than events.github_rate holds, want copies from the replayed day", copies)
	}
	t.Logf("the fixture at %s: %d, %d messages (in all, malformed), %d of them written twice", instant, messages, malformed, copies)

	began = time.Now()
	store.CreateControlDatabase(t)
	views := githubUseViews(t)
	for _, view := range githubUseViewNames {
		query := githubUseAt(t, instant, before[view])
		old := "CREATE VIEW control.old_" + view + githubUseOldViewHead + query
		if view == "github_use_hourly" {
			const messages = "WITH\n    messages AS ("
			body, ok := strings.CutPrefix(query, messages)
			if !ok {
				t.Fatalf("the historical hourly reference does not begin with %q", messages)
			}
			old = "CREATE TABLE " + githubUseOldHourly + " ENGINE = Memory AS\n" +
				"WITH\n    messages AS MATERIALIZED (" + body + "\nSETTINGS enable_materialized_cte = 1"
		}
		if err := admin.Exec(ctx, old); err != nil {
			t.Fatalf("make the reference for events.%s: %v", view, err)
		}
		if err := admin.Exec(ctx, githubUseAt(t, instant, views[view])); err != nil {
			t.Fatalf("make events.%s read the test's instant: %v", view, err)
		}
	}

	window := "WHERE hour >= " + githubUseAt(t, instant, githubUseWindow)
	hourly := githubUseAt(t, instant, views[githubUseEngine])
	const gapRule = "(program, scope_kind, scope_id, slot) IN (SELECT program, scope_kind, scope_id, gap_hour FROM gaps) AS in_gap"
	if !strings.Contains(hourly, gapRule) {
		t.Fatal("control: the hourly view has no gap rule to remove")
	}
	if err := admin.Exec(ctx, strings.Replace(hourly, gapRule, "0 AS in_gap", 1)); err != nil {
		t.Fatalf("control: events.%s with its gaps taken out: %v", githubUseEngine, err)
	}
	if got := githubUseCompare(t, store, "github_use_hourly", window); len(got) != 3 || got[2] == "0" {
		t.Errorf("control: events.github_use_hourly with its gaps taken out and its view of before give %v, want rows not given as often by both, so the comparison can fail", got)
	} else {
		t.Logf("control: with its gaps taken out, events.github_use_hourly and its view of before differ in %s rows", got[2])
	}
	if err := admin.Exec(ctx, hourly); err != nil {
		t.Fatalf("put events.%s back: %v", githubUseEngine, err)
	}
	for _, view := range githubUseViewNames {
		where := ""
		if strings.HasSuffix(view, "_hourly") {
			where = window
		}
		got := githubUseCompare(t, store, view, where)
		if len(got) != 3 || got[0] != got[1] || got[0] == "0" || got[2] != "0" {
			t.Errorf("events.%s and its view of before give (rows, rows of before, rows not given as often by both) %v, want the same rows, more than none", view, got)
			continue
		}
		t.Logf("events.%s gives the %s rows of its view of before, each as often", view, got[0])
	}
	hourlyFacts := "SELECT countIf(state = 'collected' AND calls > 0), countIf(state = 'collected' AND calls = 0), " +
		"countIf(state = 'not collected'), countIf(state = 'incomplete'), countIf(caller = 'old_caller' AND state = 'not collected'), " +
		"uniqExactIf(hour, " + githubUseAt(t, instant, githubUseInstallation) + ") FROM events.github_use_hourly"
	got := strings.Split(store.Query(t, telemetrytest.Admin, hourlyFacts), "\t")
	if len(got) != 6 || slices.Contains(got[:5], "0") || got[5] != "721" {
		t.Errorf("events.github_use_hourly gives (collected, zero, not collected, incomplete, old_caller not collected, hours of installation 171974193) %v, want all five kinds of row and 721 hours", got)
	}
	t.Logf("events.github_use_hourly: (collected, zero, not collected, incomplete, old_caller not collected, hours of installation 171974193) %v", got)
	refused := map[string]int{}
	for _, line := range strings.Split(store.Query(t, telemetrytest.Admin, "SELECT multiIf(state = 'collected' AND refused > 0, 'refused', state = 'collected', 'none refused', state) AS kind, count() "+
		"FROM events.github_refused_hourly GROUP BY kind ORDER BY kind"), "\n") {
		kind, rows, _ := strings.Cut(line, "\t")
		refused[kind], _ = strconv.Atoi(rows)
	}
	if refused["refused"] == 0 || refused["none refused"] == 0 || refused["not collected"] == 0 {
		t.Errorf("events.github_refused_hourly's rows by state are %v, want rows with refused calls, collected rows with none and not collected rows among them", refused)
	}
	t.Logf("events.github_refused_hourly's rows by state: %v", refused)
	t.Logf("the four views, their reference rows and gap control read in %s", time.Since(began).Round(time.Millisecond))
	if err := admin.Exec(ctx, "DROP TABLE "+githubUseOldHourly+" SYNC"); err != nil {
		t.Fatalf("drop the cached historical hourly rows: %v", err)
	}
	fixedHourly := githubUseAt(t, instant, before["github_use_hourly"])
	if err := admin.Exec(ctx, "CREATE VIEW "+githubUseOldHourly+githubUseOldViewHead+fixedHourly); err != nil {
		t.Fatalf("make the historical hourly view for Grafana: %v", err)
	}

	panel := " WHERE " + githubUseAt(t, instant, githubUseInstallation) + " FORMAT Null"
	raw := "SELECT * FROM (" + fixedHourly + ")" + panel
	reads := []struct {
		label, statement string
		login            telemetry.Login
		settings         string
		code             int
	}{
		{"before, legion_dispatch_reader", raw, telemetrytest.DispatchReader, "", tooManyBytes},
		{"the tables, legion_dispatch_reader", "SELECT * FROM events.github_use_hourly" + panel, telemetrytest.DispatchReader, "", 0},
		{"the refused calls, legion_dispatch_reader", "SELECT * FROM events.github_refused_hourly" + panel, telemetrytest.DispatchReader, "", 0},
		{"before, as Grafana reads", githubUseAt(t, instant, githubUseHistoricalPanel) + " FORMAT Null", telemetrytest.Admin, ", max_threads = 4, max_execution_time = 30", 0},
		{"the tables, as Grafana reads", "SELECT * FROM events.github_use_hourly" + panel, telemetrytest.Reader, ", max_threads = 4, max_execution_time = 30", 0},
		{"the refused calls, as Grafana reads", "SELECT * FROM events.github_refused_hourly" + panel, telemetrytest.Reader, ", max_threads = 4, max_execution_time = 30", 0},
	}
	since := store.Query(t, telemetrytest.Admin, "SELECT now64(6, 'UTC')")
	for i, read := range reads {
		comment := "github-use-thirty-days-" + strconv.Itoa(i)
		_, err := store.Client(read.login).Query(ctx, read.statement+" SETTINGS log_comment = '"+comment+"'"+read.settings)
		switch {
		case read.code != 0 && !telemetry.IsCode(err, read.code):
			t.Errorf("the panel's read, %s: %v, want exception %d", read.label, err, read.code)
		case read.code == 0 && err != nil:
			t.Errorf("the panel's read, %s: %v, want an answer", read.label, err)
		}
	}
	store.FlushLogs(t)
	for i, read := range reads {
		comment := "github-use-thirty-days-" + strconv.Itoa(i)
		got := strings.Split(store.Query(t, telemetrytest.Admin, "SELECT read_bytes, query_duration_ms, exception_code, read_rows FROM system.query_log "+
			"WHERE log_comment = '"+comment+"' AND type != 'QueryStart' AND query_start_time_microseconds >= toDateTime64('"+since+"', 6, 'UTC') ORDER BY event_time_microseconds DESC LIMIT 1"), "\t")
		if len(got) != 4 {
			t.Errorf("UNKNOWN: system.query_log holds no end of the panel's read, %s", read.label)
			continue
		}
		bytes, _ := strconv.Atoi(got[0])
		took, _ := strconv.Atoi(got[1])
		if bytes <= 0 || got[2] != strconv.Itoa(read.code) {
			t.Errorf("the panel's read, %s, logged %d bytes and exception %s, want positive read bytes and exception %d", read.label, bytes, got[2], read.code)
		}
		if read.code == 0 && read.login == telemetrytest.DispatchReader && (bytes >= 200_000_000 || took >= 5000) {
			t.Errorf("the panel's read, %s, read %d bytes in %d ms, want under 200 MB and 5 s", read.label, bytes, took)
		}
		if read.code == 0 && took >= 30_000 {
			t.Errorf("the panel's read, %s, took %d ms, want under Grafana's 30 s", read.label, took)
		}
		t.Logf("the panel's read, %s: %.1f MB read in %d ms, exception %s (%s rows, %d bytes)", read.label, float64(bytes)/1e6, took, got[2], got[3], bytes)
	}
	githubUseLivePanel(t, store, before["github_use_hourly"])
}

func githubUseLivePanel(t *testing.T, store *telemetrytest.Store, hourly string) {
	t.Helper()
	ctx := t.Context()
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(ctx, "TRUNCATE TABLE events.github_rate SYNC"); err != nil {
		t.Fatalf("clear the test's raw history after the volume reads: %v", err)
	}
	if err := admin.Exec(ctx, "CREATE OR REPLACE VIEW "+githubUseOldHourly+githubUseOldViewHead+hourly); err != nil {
		t.Fatalf("restore the historical hourly view's clock: %v", err)
	}
	const layout = "2006-01-02 15:04:05.999999999"
	observed := store.Query(t, telemetrytest.Admin, "SELECT toString(now64(9, 'UTC'))")
	anchor, err := time.ParseInLocation(layout, observed, time.UTC)
	if err != nil {
		t.Fatalf("parse ClickHouse time %q: %v", observed, err)
	}
	boundary := anchor.Truncate(time.Hour).Add(-30 * 24 * time.Hour)
	outside := boundary.Add(-time.Hour).Format(layout)
	inside := boundary.Add(time.Hour).Format(layout)
	fresh := anchor.Add(-2 * time.Minute).Format(layout)
	const insert = `INSERT INTO events.github_rate
		(message_id, scope_kind, scope_id, app_id, installation_id, account, deployment, project, program, process,
		process_started_at, seq, read_at, leaving, callers, source, project_key, written_at)
		WITH toDateTime64(stamp, 9, 'UTC') AS reported
		SELECT concat('clock-witness.', caller), 'installation', '171974193', 5341305, 171974193, 'acct171974193',
			'clock-witness', 'PUBLIC', 'legion-daemon', concat(caller, '/1'), reported - INTERVAL 1 MINUTE, 1,
			reported, closed, [(caller, [('core', '2xx', calls)])], 'legion-daemon', 'PUBLIC', now64(3, 'UTC')
		FROM values('caller String, stamp String, closed UInt8, calls UInt64',
			('clock-outside', '%s', 1, 1), ('clock-inside', '%s', 1, 2), ('clock-fresh', '%s', 0, 3))`
	if err := admin.Exec(ctx, fmt.Sprintf(insert, outside, inside, fresh)); err != nil {
		t.Fatalf("write three clock witnesses: %v", err)
	}
	t.Logf("historical panel witnesses at ClickHouse time %s UTC: outside %s, inside %s, fresh %s", observed, outside, inside, fresh)

	const livePanel = "SELECT caller, calls, state FROM (" + githubUseHistoricalPanel + ") WHERE resource = 'core' ORDER BY caller"
	const want = "clock-fresh\t3\tcollected\nclock-inside\t2\tcollected"
	const wantWider = want + "\nclock-outside\t1\tcollected"
	wider := strings.Replace(livePanel, "INTERVAL 30 DAY", "INTERVAL 31 DAY", 1)
	if got := store.Query(t, telemetrytest.Admin, wider); got != wantWider {
		t.Fatalf("control: widening the live historical panel to 31 days gives %q, want %q", got, wantWider)
	}
	if got := store.Query(t, telemetrytest.Admin, livePanel); got != want {
		t.Fatalf("the live historical 30-day panel gives %q, want %q", got, want)
	}
	t.Log("the live historical panel includes clock-inside and clock-fresh; only the wider control includes clock-outside")
}
