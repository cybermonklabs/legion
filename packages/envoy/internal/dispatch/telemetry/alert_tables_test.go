package telemetry_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// The alert tables the event store's alert runner reads and records in, which its migration
// creates where they are absent and adds the runner's columns to where they exist.
var alertTables = []string{"alert_rules", "alert_state"}

// olderShape is theorem-labs/agent-infra's events_0001_bus.sql's two tables, as a deployment that
// ran that file holds them.
const olderShape = "testdata/alert-tables/agent-infra-0001.sql"

// A Legion deployment with an empty events database and a deployment that ran agent-infra's
// events_0001_bus.sql come out with the same alert tables: the same columns in their own order
// with the same types and defaults, the same engine and the same sorting key. The first path
// creates the tables and adds the runner's columns; the second finds them and adds the same
// columns to them.
//
// Control: the same comparison over a store whose older tables are deliberately of another shape
// (answer as a LowCardinality(String), and one column more in each table) reports the difference,
// so a comparison that passes here is one that could have failed.
func TestTheAlertTablesComeOutTheSameFromAnEmptyStoreAndFromTheOlderShape(t *testing.T) {
	fromEmpty := alertTableShapes(t, migratedStore(t))
	if !strings.Contains(fromEmpty["alert_state"], "firing") || !strings.Contains(fromEmpty["alert_rules"], "sources") {
		t.Fatalf("the migration added no column of the runner's:\n%s\n%s", fromEmpty["alert_rules"], fromEmpty["alert_state"])
	}

	older := read(t, olderShape)
	fromOlder := alertTableShapes(t, migratedOver(t, older))
	for _, table := range alertTables {
		if fromEmpty[table] != fromOlder[table] {
			t.Errorf("events.%s differs between an empty store and agent-infra's older shape:\nempty store:\n%s\nolder shape:\n%s",
				table, fromEmpty[table], fromOlder[table])
		}
	}

	changed := strings.NewReplacer(
		"    answer String\n", "    answer LowCardinality(String),\n    note String\n",
		"    route String DEFAULT 'tree-architect'\n", "    route String DEFAULT 'tree-architect',\n    note String\n",
	).Replace(older)
	if changed == older {
		t.Fatal("control: the deliberately different shape is the file itself, so the control would compare the same text")
	}
	fromControl := alertTableShapes(t, migratedOver(t, changed))
	for _, table := range alertTables {
		if fromEmpty[table] == fromControl[table] {
			t.Errorf("control: events.%s reads the same from the deliberately different shape, so the comparison cannot fail:\n%s", table, fromControl[table])
		}
	}
}

// migratedOver is a store where text made the alert tables before the migrations ran, as
// agent-infra's file made them in a deployment that ran it.
func migratedOver(t *testing.T, text string) *telemetrytest.Store {
	t.Helper()
	store := telemetrytest.Start(t, storeOptions())
	statements, err := telemetry.Statements(text)
	if err != nil {
		t.Fatal(err)
	}
	if len(statements) == 0 {
		t.Fatalf("the text holds no statement:\n%s", text)
	}
	client := store.Client(telemetrytest.Schema)
	for _, statement := range statements {
		if err := client.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	store.Migrate(t)
	store.GrantReaders(t)
	return store
}

// alertTableShapes is each alert table as the store holds it: its columns in their own order with
// their types and defaults, and its engine and sorting key.
func alertTableShapes(t *testing.T, store *telemetrytest.Store) map[string]string {
	t.Helper()
	shapes := map[string]string{}
	for _, table := range alertTables {
		columns := store.Query(t, telemetrytest.Admin,
			"SELECT name, type, default_kind, default_expression FROM system.columns WHERE database = 'events' AND table = '"+table+"' ORDER BY position")
		engine := store.Query(t, telemetrytest.Admin,
			"SELECT engine, sorting_key FROM system.tables WHERE database = 'events' AND name = '"+table+"'")
		if strings.TrimSpace(engine) == "" {
			t.Fatalf("the store holds no events.%s", table)
		}
		shapes[table] = columns + "\n" + engine
	}
	return shapes
}

func read(t *testing.T, path string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.FromSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// Version 1 of the rule set of owner infra979 is in the store as the runner reads a rule, and its
// query runs: a row the runner would refuse at load, or a query ClickHouse refuses, is one no
// deployment could run. Over the three seeded announcements it returns the one build that served
// without the records, with the window the history load must read again.
//
// Controls: over a store holding no announcement the rule returns nothing, so the item below is
// the announcements' and not the query's; and the same query with the window opened at the
// build's own announcement, which misses a step written by that build before its fleet announced
// it, gives another window, so the window check can fail.
func TestTheInfra979RuleSetIsLoadableAndItsQueryRuns(t *testing.T) {
	store := migratedStore(t)
	rule := strings.SplitN(answer(t, store, telemetrytest.Admin,
		"SELECT name, owner, version, schedule, route, arrayStringConcat(sources, ','), query FROM events.alert_rules FINAL WHERE owner = 'infra979' FORMAT TSVRaw"), "\t", 7)
	if len(rule) != 7 {
		t.Fatalf("the store holds %q for owner infra979, want its one rule", rule)
	}
	if rule[0] != "infra979.dispatch-rollback" || rule[1] != "infra979" || rule[2] != "1" || rule[3] != "1h" ||
		rule[4] != "legion-infra-controller" || rule[5] != "store:self" {
		t.Fatalf("the rule reads as %q", rule[:6])
	}
	query := strings.TrimSuffix(rule[6], "\n")
	columns := describe(t, store, query)
	if want := []string{"detail", "issue_key", "item"}; !slices.Equal(columns, want) {
		t.Fatalf("the rule's query returns %v, want %v", columns, want)
	}
	if items := store.Query(t, telemetrytest.Admin, "SELECT count() FROM (\n"+query+"\n)"); items != "0" {
		t.Fatalf("control: the rule returned %s items over a store holding no announcement, want none", items)
	}
	seedAnnouncements(t, store, announcement{strings.Repeat("a", 40), 1, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), bothRecords},
		announcement{strings.Repeat("b", 40), 2, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), nil},
		announcement{strings.Repeat("c", 40), 3, time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), bothRecords})
	items := strings.Split(strings.TrimSuffix(answer(t, store, telemetrytest.Admin, "SELECT item, detail FROM (\n"+query+"\n) FORMAT TSVRaw"), "\n"), "\n")
	if len(items) != 1 || !strings.HasPrefix(items[0], announcementID(strings.Repeat("b", 40), 2)+"\t") {
		t.Fatalf("the rule returned %v, want the one announcement of a build that served without the records", items)
	}
	want := "from 2026-12-01T08:50:00Z to 2026-12-01T12:10:00Z"
	if !strings.Contains(items[0], want) {
		t.Fatalf("the rule's detail is %q, want it to name the window %q: 10 minutes before the announcement before that build, to 10 minutes after the next build that holds both records", items[0], want)
	}
	ownAnnouncement := strings.Replace(query, "if(before_at = toDateTime64(0, 3, 'UTC'), announced_at, before_at) AS window_from", "announced_at AS window_from", 1)
	if ownAnnouncement == query {
		t.Fatal("control: the query holds no window start to open at the build's own announcement")
	}
	if control := answer(t, store, telemetrytest.Admin, "SELECT detail FROM (\n"+ownAnnouncement+"\n) FORMAT TSVRaw"); strings.Contains(control, want) {
		t.Fatalf("control: the window opened at the build's own announcement still reads %q, so the window check cannot fail: %s", want, control)
	}

	// The fleet rolled back to build b a second time: its new announcement is an item of its own,
	// with its own window, so the history load reads that window too. Control: the same query
	// keyed by the build's commit gives both windows one item, which the runner sends once.
	seedAnnouncements(t, store, announcement{strings.Repeat("b", 40), 4, time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC), nil},
		announcement{strings.Repeat("e", 40), 5, time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC), bothRecords})
	again := strings.Split(strings.TrimSuffix(answer(t, store, telemetrytest.Admin, "SELECT item, detail FROM (\n"+query+"\n) FORMAT TSVRaw"), "\n"), "\n")
	if len(again) != 2 || !strings.HasPrefix(again[1], announcementID(strings.Repeat("b", 40), 4)+"\t") ||
		!strings.Contains(again[1], "from 2026-12-01T11:50:00Z to 2026-12-02T09:10:00Z") {
		t.Fatalf("after the second rollback to build b the rule returned %v, want its second announcement as an item of its own, from 10 minutes before build c to 10 minutes after build e", again)
	}
	byCommit := strings.Replace(query, "event_id AS item,", "commit AS item,", 1)
	if byCommit == query {
		t.Fatal("control: the query keys its items by no event_id")
	}
	if keys := answer(t, store, telemetrytest.Admin, "SELECT uniqExact(item) FROM (\n"+byCommit+"\n)"); keys != "1\n" {
		t.Fatalf("control: keyed by the commit the two rollbacks give %q items, not one, so the item check cannot fail", keys)
	}

	// A rolled-back build that still serves, with no later build holding both records, has an
	// open window, which ends at the run's own time and 10 minutes more. Control: the same query
	// ending every window at the next build's time, which an empty frame answers with the epoch.
	seedAnnouncements(t, store, announcement{strings.Repeat("d", 40), 6, time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC), nil})
	ran := time.Now().UTC()
	open := strings.Split(strings.TrimSuffix(answer(t, store, telemetrytest.Admin, "SELECT item, detail FROM (\n"+query+"\n) FORMAT TSVRaw"), "\n"), "\n")
	if len(open) != 3 || !strings.HasPrefix(open[2], announcementID(strings.Repeat("d", 40), 6)+"\t") {
		t.Fatalf("the rule returned %v, want build b's two announcements and the build d that still serves", open)
	}
	if until := windowEnd(t, open[2]); until.Before(ran.Add(9*time.Minute)) || until.After(time.Now().UTC().Add(11*time.Minute)) {
		t.Fatalf("the open window of build d ends at %s, want the run's time %s and 10 minutes more: %s", until, ran, open[2])
	}
	closedAtNext := strings.Replace(query, "if(later_both = 0, now64(3, 'UTC'), next_both_end) AS window_until", "next_both_end AS window_until", 1)
	if closedAtNext == query {
		t.Fatal("control: the query holds no open window to close at the next build")
	}
	control := strings.Split(strings.TrimSuffix(answer(t, store, telemetrytest.Admin, "SELECT item, detail FROM (\n"+closedAtNext+"\n) FORMAT TSVRaw"), "\n"), "\n")
	if len(control) != 3 || !windowEnd(t, control[2]).Before(ran) {
		t.Fatalf("control: a window closed at the next build still ends after the run for build d, so the open-window check cannot fail: %v", control)
	}
}

// windowEnd is the end of the window a rule's detail names, "… to <time>.".
func windowEnd(t *testing.T, detail string) time.Time {
	t.Helper()
	at := strings.LastIndex(detail, " to ")
	if at < 0 {
		t.Fatalf("the detail names no window end: %s", detail)
	}
	until, err := time.Parse(time.RFC3339, strings.TrimSuffix(detail[at+len(" to "):], "."))
	if err != nil {
		t.Fatalf("the detail's window end does not parse: %v: %s", err, detail)
	}
	return until
}

// answer is a statement's whole answer as login, which the caller formats itself.
func answer(t *testing.T, store *telemetrytest.Store, login telemetry.Login, statement string) string {
	t.Helper()
	text, err := store.Client(login).Query(t.Context(), statement)
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return text
}

// describe is the names of the columns a query returns, in order of name.
func describe(t *testing.T, store *telemetrytest.Store, query string) []string {
	t.Helper()
	var columns []string
	for line := range strings.Lines(answer(t, store, telemetrytest.Admin, "DESCRIBE TABLE (\n"+query+"\n) FORMAT TabSeparated")) {
		if name, _, found := strings.Cut(strings.TrimSuffix(line, "\n"), "\t"); found && name != "" {
			columns = append(columns, name)
		}
	}
	slices.Sort(columns)
	return columns
}

// busRow is one row of events.bus as JSONEachRow inserts it.
type busRow struct {
	Stream    string `json:"stream"`
	Subject   string `json:"subject"`
	WrittenAt string `json:"written_at"`
	Body      string `json:"body"`
}

// announcement is one of Dispatch's build announcements: the commit the fleet serves, the
// announcement's own seq, when it announced it, and the Legion records the build publishes.
type announcement struct {
	commit string
	seq    int
	at     time.Time
	emits  []string
}

// announcementID is the event id the announcer gives announcement seq of commit
// (startup.Envelope): dispatch-server-started-<commit>-<seq>.
func announcementID(commit string, seq int) string {
	return "dispatch-server-started-" + commit + "-" + strconv.Itoa(seq)
}

// bothRecords is the emits list of a build that publishes both Legion records.
var bothRecords = []string{"step.recorded", "plan.recorded"}

// seedAnnouncements writes announcements into events.bus as ClickHouse's reader writes them, each
// at its own time. The envelope is the one the announcer publishes (internal/dispatch/startup),
// whose payload is a JSON document in a string.
func seedAnnouncements(t *testing.T, store *telemetrytest.Store, announcements ...announcement) {
	t.Helper()
	var body strings.Builder
	body.WriteString("INSERT INTO events.bus (stream, subject, written_at, body) FORMAT JSONEachRow\n")
	for _, announced := range announcements {
		payload, err := json.Marshal(map[string]any{
			"commit":     announced.commit,
			"started_at": announced.at.Format(time.RFC3339),
			"emits":      append([]string{}, announced.emits...),
		})
		if err != nil {
			t.Fatal(err)
		}
		envelope, err := json.Marshal(map[string]any{
			"event_id": announcementID(announced.commit, announced.seq),
			"source":   "dispatch",
			"payload":  string(payload),
		})
		if err != nil {
			t.Fatal(err)
		}
		row, err := json.Marshal(busRow{Stream: "ENVOY_NOTIFICATIONS", Subject: "notifications.dispatch.server.started",
			WrittenAt: announced.at.Format("2006-01-02 15:04:05.000"), Body: string(envelope)})
		if err != nil {
			t.Fatal(err)
		}
		body.Write(row)
		body.WriteByte('\n')
	}
	if err := store.Client(telemetrytest.Schema).Exec(t.Context(), body.String()); err != nil {
		t.Fatalf("seed the announcements: %v", err)
	}
}
