package telemetry_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// githubUseDir holds c-github-use's fixture (fixture.json, expanded by
// telemetrytest.LoadGithubUseFixture) and its hand count (hand-count/), written before the views.
var githubUseDir = filepath.Join("testdata", "github-use")

// githubUseReads are the figures c-github-use compares with its hand count: R37's views as
// legion_reader reads them, the role R37's panel reads as, over the fixture's three hours. Each is
// a file of the hand count, hand-count/<name>.tsv.
var githubUseReads = []struct{ name, query string }{
	{"calls", "SELECT hour, scope_kind, scope_id, program, caller, resource, status_class, calls, state FROM events.github_use_hourly " +
		"WHERE hour >= '2026-12-18 10:00:00' AND hour <= '2026-12-18 12:00:00' ORDER BY hour, scope_kind, scope_id, program, caller, resource, status_class"},
	{"quota", "SELECT read_at, scope_kind, scope_id, program, resource, `limit`, remaining, used, reset FROM events.github_quota " +
		"WHERE read_at >= '2026-12-18 10:00:00' AND read_at < '2026-12-18 13:00:00' ORDER BY read_at, scope_kind, program, resource"},
	{"holds", "SELECT program, hold_id, scope_kind, scope_id, stops, stops_name, started_at, until, cause FROM events.github_holds ORDER BY program, hold_id"},
}

// githubUseFigures reads each of githubUseReads as legion_reader.
func githubUseFigures(t *testing.T, store *telemetrytest.Store) map[string]string {
	t.Helper()
	figures := map[string]string{}
	for _, read := range githubUseReads {
		figures[read.name] = store.Query(t, telemetrytest.Reader, read.query)
	}
	return figures
}

// githubUseHandCount reads the hand count, one file for each of githubUseReads.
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

// githubUseDifference says how figures differ from hand, read by read: each line the views give
// that the hand count does not, and each the hand count gives that the views do not; empty where
// they are equal.
func githubUseDifference(figures, hand map[string]string) string {
	var difference strings.Builder
	for _, read := range githubUseReads {
		got, want := strings.Split(figures[read.name], "\n"), strings.Split(hand[read.name], "\n")
		for _, line := range got {
			if !slices.Contains(want, line) {
				difference.WriteString(read.name + ": the views give, the hand count does not: " + line + "\n")
			}
		}
		for _, line := range want {
			if !slices.Contains(got, line) {
				difference.WriteString(read.name + ": the hand count gives, the views do not: " + line + "\n")
			}
		}
	}
	return difference.String()
}

// githubUseWrongCopies are c-github-use's six wrong copies of R37's views (verification v205's
// negative control), each a change of one view's statement as the migration holds it (each old
// text must be there once), and what its figures must show: has, lines one read must give, each
// matched by a line it begins; lacks, a text no line of that read may hold.
var githubUseWrongCopies = []struct {
	name, view string
	changes    [][2]string
	read       string
	has        []string
	lacks      string
}{
	{"a missing hour filled with zero", "github_use_hourly", [][2]string{
		{"expected, 'not collected', '') AS state", "expected, 'zero', '') AS state"},
		{"CAST(NULL AS Nullable(UInt64)) AS calls, state\nFROM slots", "CAST(if(state = 'zero', 0, NULL) AS Nullable(UInt64)) AS calls, if(state = 'zero', 'collected', 'not collected') AS shown_state\nFROM slots"},
		{"WHERE state = 'not collected'", "WHERE state IN ('not collected', 'zero')"},
	}, "calls", []string{
		"2026-12-18 11:00:00\tinstallation\t171974194\tlegion-daemon\tworkflow_reads\t\t\t0\tcollected",
		"2026-12-18 12:00:00\tinstallation\t171974194\tlegion-daemon\tworkflow_reads\t\t\t0\tcollected",
	}, ""},
	{"a caller with no call dropped", "github_use_hourly", [][2]string{
		{"AND (resource != '' OR with_calls = 0)", "AND resource != ''"},
	}, "calls", nil, "\tidle_caller\t"},
	{"two holds of one scope merged", "github_holds", [][2]string{
		{"tupleElement(h, 'hold_id') AS hold_key", "concat(tupleElement(h, 'scope_kind'), ':', tupleElement(h, 'scope_id')) AS hold_key"},
	}, "holds", []string{
		"legion-daemon\tinstallation:171974194\tinstallation\t171974194\tall\t\t2026-12-18 10:10:05.000000000\t2026-12-18 10:15:00.000000000\t",
	}, ""},
	{"a hold seen in one minute missed", "github_holds", [][2]string{
		{"GROUP BY program, hold_key", "GROUP BY program, hold_key\nHAVING dateDiff('second', started_at, until) >= 60"},
	}, "holds", nil, "\tapp\t"},
	{"a quiet hour read as no data", "github_use_hourly", [][2]string{
		{"FROM messages AS heard_from", "FROM messages AS heard_from WHERE arrayExists(c -> notEmpty(tupleElement(c, 'calls')), callers)"},
	}, "calls", []string{
		"2026-12-18 12:00:00\tinstallation\t171974194\tdispatch\tidle_caller\t\t\t\\N\tnot collected",
		"2026-12-18 12:00:00\tapp\t5341305\tdispatch\tplanted_caller\t\t\t\\N\tnot collected",
	}, ""},
	{"sequence gaps ignored", "github_use_hourly", [][2]string{
		{"(program, scope_kind, scope_id, slot) IN (SELECT program, scope_kind, scope_id, gap_hour FROM gaps) AS in_gap", "0 AS in_gap"},
	}, "calls", []string{
		"2026-12-18 11:00:00\tinstallation\t171974194\tbroker\tairlock:default\tcore\t2xx\t118\tcollected",
		"2026-12-18 11:00:00\tinstallation\t171974194\tbroker\tbroker_mint\tcore\t2xx\t2\tcollected",
	}, ""},
}

// githubUseViews are R37's views' statements as the migrations hold them, by view, each made a
// CREATE OR REPLACE VIEW.
func githubUseViews(t *testing.T) map[string]string {
	t.Helper()
	views := map[string]string{}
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
			for _, view := range []string{"github_use_hourly", "github_quota", "github_holds"} {
				head := "CREATE VIEW IF NOT EXISTS events." + view + "\n"
				if at := strings.Index(statement, head); at >= 0 {
					views[view] = "CREATE OR REPLACE VIEW events." + view + "\n" + statement[at+len(head):]
				}
			}
		}
	}
	if len(views) != 3 {
		t.Fatalf("the migrations hold the statements of %d of R37's 3 views", len(views))
	}
	return views
}

// c-github-use, its views half (LINUX-2194 verification v205; plan v246, gh-use-views): the
// fixture of testdata/github-use, three programs over 3 whole UTC hours with one message of each on
// the day before, published through the store's NATS, its CI stream and its reader, gives figures
// in R37's views, read as legion_reader, that equal the hand count written before the views: each
// caller's calls by rate resource and status class under the installation and under the App's
// key, each quota reading, and each hold with its scope, what it stopped, its start, end and cause.
// Program A is dispatch, B the legion-daemon of project PUBLIC (marked public), and C the broker;
// testdata/github-use/README.md says what each publishes. idle_caller reads 0 in each hour and A's
// callers 0 in the third; B reads "not collected" in the second and third hours, and C in its
// second, where seq 90 is missing between 89 and 91; and B's three holds are three rows.
// Controls: each of the six wrong copies of the views fails the comparison, each with the figure
// the verification names, and once each is replaced by the view again, the comparison passes.
func TestGithubUseViewsGiveTheHandCount(t *testing.T) {
	store := migratedStore(t)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{{Project: "PUBLIC", Visibility: model.ProjectPublic, EventID: 1}}); err != nil {
		t.Fatalf("mark PUBLIC public: %v", err)
	}
	publishes, err := telemetrytest.LoadGithubUseFixture(filepath.Join(githubUseDir, "fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, publish := range publishes {
		telemetrytest.Direct(t, store, publish)
	}
	store.Settle(t)
	if stored := count(t, store, "SELECT count() FROM events.github_rate FINAL WHERE empty(malformed)"); stored != len(publishes) {
		t.Fatalf("events.github_rate holds %d messages in the form, want the fixture's %d", stored, len(publishes))
	}
	hand := githubUseHandCount(t)
	if difference := githubUseDifference(githubUseFigures(t, store), hand); difference != "" {
		t.Fatalf("R37's views differ from the hand count:\n%s", difference)
	}
	t.Logf("c-github-use: %d messages published; R37's views give the hand count: %d rows of calls, %d quota readings, %d holds",
		len(publishes), strings.Count(hand["calls"], "\n")+1, strings.Count(hand["quota"], "\n")+1, strings.Count(hand["holds"], "\n")+1)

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
		t.Errorf("with each wrong copy replaced by its view again, R37's views differ from the hand count:\n%s", difference)
	}
}

// legion_reader reads R37's views and no row of a project not marked public: B's messages of the
// first hour, sent under a daemon of each of PB (marked public), PV (marked private) and PU (of no
// known visibility), reach events.github_rate, and PB's alone reach the three views. Control: the
// views with their project rule taken out show legion_reader PV's rows.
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
	// B's messages of the first hour, under each project: B's are the fixture's one program with a
	// project, so they carry its holds, its quota readings and its calls. Each project's daemon has
	// a deployment and hold ids of its own, so a row of PV or PU is never one of PB's.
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
		{"github_use_hourly", "SELECT toString(sum(calls)) FROM events.github_use_hourly WHERE hour = '2026-12-18 10:00:00'", "66"},
		{"github_quota", "SELECT arrayStringConcat(arraySort(groupUniqArray(deployment)), ',') FROM events.github_quota", "box-pb"},
		{"github_holds", "SELECT arrayStringConcat(arraySort(groupUniqArray(splitByChar('/', hold_id)[1])), ',') FROM events.github_holds", "PB"},
	}
	for _, read := range reads {
		if got := store.Query(t, telemetrytest.Reader, read[1]); got != read[2] {
			t.Errorf("legion_reader reads %s in events.%s, want %s: PB's rows alone (B's 60 workflow reads and 6 token mints of the first hour, its readings, its holds)", got, read[0], read[2])
		}
	}
	views := githubUseViews(t)
	admin := store.Client(telemetrytest.Admin)
	const rule = "AND (project = '' OR project IN (SELECT project_key FROM events.public_projects))"
	for view, statement := range views {
		if n := strings.Count(statement, rule); n != 1 {
			t.Fatalf("control: events.%s's statement holds its project rule %d times, want once", view, n)
		}
		if err := admin.Exec(ctx, strings.Replace(statement, rule, "", 1)); err != nil {
			t.Fatalf("control: events.%s without its project rule: %v", view, err)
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

// githubUsePayload is a github_rate message of Dispatch for installation 171974194 from process,
// started at started, numbered seq and read at readAt, previous the read_at of its previous message
// (null for seq 1), with calls core/2xx calls of planted_caller and holds; leaving is false, or
// absent where leaving is false and absent is true, which makes the message malformed.
func githubUsePayload(t *testing.T, process, started string, seq int, readAt string, previous any, calls int, holds []any, absent bool) json.RawMessage {
	t.Helper()
	payload := map[string]any{
		"scope_kind": "installation", "scope_id": "171974194", "app_id": 5341305, "installation_id": 171974194, "account": "theorem-labs",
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

// R37's views read each message in the form once, and no malformed message. Two processes of
// Dispatch that set the same hold report one hold_id, and events.github_holds gives one row of it,
// reported by 2 processes; a malformed message of 1,000 calls (its leaving absent) adds none to
// events.github_use_hourly, whose hour holds the 3 and 4 calls of the two well-formed messages.
// Controls: events.github_holds grouped by process too gives the hold twice, and the views with
// their rule on malformed messages taken out count the malformed message's calls.
func TestGithubUseViewsReadOneHoldOfTwoProcessesAndNoMalformedMessage(t *testing.T) {
	store := migratedStore(t)
	hold := []any{map[string]any{"hold_id": "installation:171974194@1797588120000", "scope_kind": "installation", "scope_id": "171974194",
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
	if got, want := store.Query(t, telemetrytest.Reader, holds), "installation:171974194@1797588120000\t2\tprimary_limit"; got != want {
		t.Errorf("events.github_holds gives %q, want one row of the hold, reported by 2 processes: %q", got, want)
	}
	if got := store.Query(t, telemetrytest.Reader, calls); got != "7" {
		t.Errorf("events.github_use_hourly gives %s calls of planted_caller in the hour, want the well-formed messages' 7", got)
	}

	views := githubUseViews(t)
	admin := store.Client(telemetrytest.Admin)
	byProcess := strings.Replace(views["github_holds"], "GROUP BY program, hold_key", "GROUP BY program, hold_key, process", 1)
	if byProcess == views["github_holds"] {
		t.Fatal("control: events.github_holds's statement holds no GROUP BY program, hold_key")
	}
	if err := admin.Exec(t.Context(), byProcess); err != nil {
		t.Fatalf("control: events.github_holds grouped by process: %v", err)
	}
	if got := count(t, store, "SELECT count() FROM events.github_holds"); got != 2 {
		t.Errorf("control: events.github_holds grouped by process too gives %d rows, want the hold twice, so the check can fail", got)
	}
	for _, view := range []string{"github_use_hourly", "github_holds"} {
		statement := views[view]
		if n := strings.Count(statement, "WHERE empty(malformed)"); n != 1 {
			t.Fatalf("control: events.%s's statement holds its rule on malformed messages %d times, want once", view, n)
		}
		if err := admin.Exec(t.Context(), strings.Replace(statement, "WHERE empty(malformed)", "WHERE 1", 1)); err != nil {
			t.Fatalf("control: events.%s without its rule on malformed messages: %v", view, err)
		}
	}
	if got := store.Query(t, telemetrytest.Reader, calls); got != "1007" {
		t.Errorf("control: events.github_use_hourly without its rule on malformed messages gives %s calls, want 1007, the malformed message's 1,000 among them, so the check can fail", got)
	} else {
		t.Logf("control: without its rule on malformed messages, events.github_use_hourly counts %s calls", got)
	}
}
