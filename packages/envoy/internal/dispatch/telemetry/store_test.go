package telemetry_test

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// The settings the store's tests read: a running store (a builds Job's sidecars), or the images
// a Bazel target loads; with none, each test runs its own servers from telemetrytest.Image and
// testnats.HubImage. TELEMETRY_RIG_EVENTS, which packages/envoy/scripts/telemetry-rig.sh sets,
// names one case directory TestOneRecord runs in place of testdata/one-record.
func storeOptions() telemetrytest.Options {
	return telemetrytest.Options{
		ClickHouseURL:   os.Getenv("TELEMETRY_CLICKHOUSE_URL"),
		NATSURL:         os.Getenv("TELEMETRY_NATS_URL"),
		ClickHouseImage: os.Getenv("TELEMETRY_CLICKHOUSE_IMAGE"),
		NATSImage:       os.Getenv("TELEMETRY_NATS_IMAGE"),
	}
}

// migratedStore is a store with every migration applied and a user of each reader role.
func migratedStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := telemetrytest.Start(t, storeOptions())
	store.Migrate(t)
	store.GrantReaders(t)
	return store
}

// typedTable is a table of the migrations that keeps one row for each event under its owner's id:
// the id's columns, and the lane its events arrive on, a NATS filter of the durable that reads it.
type typedTable struct {
	owner, lane string
}

// typedTables are the store's typed tables, by name.
var typedTables = map[string]typedTable{
	"dispatch_events":      {"event_id", testnatsstream.NotificationsFilters[0]},
	"dispatch_records":     {"event_id", testnatsstream.NotificationsFilters[0]},
	"legion_state_events":  {"deployment, project, state_id, run, seq", "notifications.legion.*.state"},
	"legion_worker_events": {"deployment, project, run, outbox_key, event_index", "notifications.legion.*.worker"},
	"github_deliveries":    {"fact_key", "notifications.github.>"},
	"ci_jobs":              {"repository, run_id, run_attempt, job_id", testnatsstream.CIFilter},
	"ci_runs":              {"repository, run_id, run_attempt", testnatsstream.CIFilter},
	"ci_markers":           {"repository, delivery_id", testnatsstream.CIFilter},
	"envoy_delivery_ends":  {"session_id, stream_id, stream_seq", "notifications.envoy.refused_message_end.>"},
}

// reaches reports whether a publish on lane is stored: the CI stream's lane always, and a
// notification lane where the listener's stream, as testnatsstream.Provision makes it, captures it.
func reaches(store *telemetrytest.Store, lane string) bool {
	return lane == testnatsstream.CIFilter || slices.Contains(store.Carried, lane)
}

// c-one-record: each recorded owner event, stored three times (twice through its producer's route,
// so a daemon's message gets a new envelope at its second publish, and the first publish's bytes
// once more as a message of its own), is one row of its typed table under its owner's id; each of
// the three events of one daemon message is a row; a GitHub delivery published under two subjects
// is one row; and two events of one content and two owner ids are two rows. Each case's checks
// (testdata/one-record/<case>/<check>.sql and .want) say so as the reader role reads it. Then a
// message the stream delivers again, which ClickHouse took and had not acknowledged, is one row
// for each of its events (redelivered).
//
// The controls, the check's negative control: each typed table rebuilt from the same raw rows by
// the same SELECT as its view, with no key, holds more rows than the view, so a table keyed on
// nothing fails every case; the redelivered message's events in that copy count at least twice;
// the daemon's events keyed on the envelope's event_id count twice, since its second publish
// carries a new one; and the daemon's and Dispatch's events keyed on their content count the two
// events of one content once. A table whose lane the listener's stream does not capture yet holds
// no row, and is named in the log rather than failed: its case comes with the change that adds the
// lane.
//
// With TELEMETRY_RIG_EVENTS (telemetry-rig.sh) it runs the one case that names, and the controls
// of the tables that case reaches (rigControls).
func TestOneRecord(t *testing.T) {
	store := migratedStore(t)
	var routes []string
	for _, dir := range caseDirs(t) {
		loaded, err := telemetrytest.LoadCase(dir)
		if err != nil {
			t.Fatal(err)
		}
		loaded.Run(t, store)
		routes = append(routes, loaded.Routes()...)
	}
	if os.Getenv("TELEMETRY_RIG_EVENTS") != "" {
		rigControls(t, controlCounts(t, store), routes)
		return
	}
	held := redelivered(t, store)
	counts := controlCounts(t, store)
	for _, table := range slices.Sorted(maps.Keys(typedTables)) {
		c := counts[table]
		if lane := typedTables[table].lane; !reaches(store, lane) {
			t.Logf("events.%s: the listener's stream does not capture %s at this head, so no case reaches it", table, lane)
			continue
		}
		if c.keyed == 0 {
			t.Errorf("events.%s holds no row: the cases reach none of its events, so its check reads nothing", table)
		}
		if c.byOwner != c.keyed {
			t.Errorf("events.%s holds %d rows, and its view's rows hold %d owner ids: a row is not one owner id", table, c.keyed, c.byOwner)
		}
		if c.unkeyed <= c.keyed {
			t.Errorf("control: events.%s's view with no key holds %d rows, no more than the %d of the keyed table: the cases deliver nothing twice, so the check cannot fail", table, c.unkeyed, c.keyed)
		}
	}
	if unkeyed := count(t, store, "SELECT count() FROM control.legion_state_events WHERE project = '"+held.project+"'"); unkeyed < 2*held.rows {
		t.Errorf("control: the redelivered message's events with no key are %d rows, fewer than twice its %d events: the stream delivered nothing again, so its check cannot fail", unkeyed, held.rows)
	}
	stateByEnvelope := count(t, store, "SELECT uniqExact(envelope_event_id, seq) FROM control.legion_state_events WHERE project = 'LG'")
	stateByOwner := count(t, store, "SELECT count() FROM events.legion_state_events FINAL WHERE project = 'LG'")
	if stateByEnvelope != 2*stateByOwner {
		t.Errorf("control: the daemon's events keyed on the envelope's event_id count %d, want twice the %d owner rows: its second publish carries a new event_id", stateByEnvelope, stateByOwner)
	}
	stateByContent := count(t, store, "SELECT uniqExact(kind, issue_key, JSONExtractRaw(event, 'changes'), JSONExtractRaw(event, 'admission')) FROM control.legion_state_events WHERE project = 'LG'")
	if stateByContent >= stateByOwner {
		t.Errorf("control: the daemon's events keyed on their content count %d, not fewer than the %d owner rows: the case holds no two events of one content", stateByContent, stateByOwner)
	}
	dispatchByContent := count(t, store, "SELECT uniqExact(type, issue_key, payload) FROM control.dispatch_events WHERE project = 'TT'")
	dispatchByOwner := count(t, store, "SELECT count() FROM events.dispatch_events FINAL WHERE project = 'TT'")
	if dispatchByContent >= dispatchByOwner {
		t.Errorf("control: Dispatch's events keyed on their content count %d, not fewer than the %d owner rows: the case holds no two events of one content", dispatchByContent, dispatchByOwner)
	}
	for _, name := range []string{"dispatch_history", "dispatch_history_by_issue", "observation_matches", "gaps", "writer_checkpoint"} {
		if found := store.Query(t, telemetrytest.Admin, "SELECT count() FROM system.tables WHERE database = 'events' AND name = '"+name+"'"); found != "0" {
			t.Errorf("the migrations make events.%s, which the store must not hold", name)
		}
	}
}

// heldMessage is the redelivered message: the project its events name and how many there are.
type heldMessage struct {
	project string
	rows    int
}

// redelivered is c-one-record's first way of a second delivery: the stream delivers a message
// again that ClickHouse took and had not acknowledged. It publishes testdata/redelivered's daemon
// message once through its route, while ClickHouse holds its acknowledgement past a 1 s wait
// (Store.HoldAcks), and waits until ClickHouse has inserted it at least twice, with the stream
// holding that one message. With events.legion_state_events' merges stopped, it requires the
// copies to have reached that table, at least two rows for each event, so the check that follows
// reads rows the second delivery wrote; then it runs the case's checks, one row for each event
// read with FINAL.
func redelivered(t *testing.T, store *telemetrytest.Store) heldMessage {
	t.Helper()
	loaded, err := telemetrytest.LoadCase(filepath.Join("testdata", "redelivered"))
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Publishes) != 1 {
		t.Fatalf("testdata/redelivered holds %d publishes, want the one message the stream delivers again", len(loaded.Publishes))
	}
	messages, err := loaded.Publishes[0].Messages()
	if err != nil || len(messages) != 1 {
		t.Fatalf("testdata/redelivered's publish makes %d messages, %v; want one", len(messages), err)
	}
	var payload struct {
		Project string            `json:"project"`
		Events  []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(loaded.Publishes[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	held := heldMessage{project: payload.Project, rows: len(payload.Events)}
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(t.Context(), "SYSTEM STOP MERGES events.legion_state_events"); err != nil {
		t.Fatal(err)
	}
	subject := messages[0].Subject
	release := store.HoldAcks(t, subject, time.Second, 2500*time.Millisecond)
	store.Publish(t, messages...)
	inserts := testwait.Until(t, "the stream to deliver the held message again and ClickHouse to insert it twice", func() (int, bool) {
		n := count(t, store, "SELECT count() FROM events.bus WHERE subject = '"+subject+"'")
		return n, n >= 2
	})
	release()
	store.Settle(t)
	info, err := store.JS.StreamInfo(testnatsstream.NotificationsStream, &nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatal(err)
	}
	if stored := info.State.Subjects[subject]; stored != 1 {
		t.Fatalf("the stream holds %d messages on %s, want the one published: %d inserts are not one message delivered again", stored, subject, inserts)
	}
	written := count(t, store, "SELECT count() FROM events.legion_state_events WHERE project = '"+held.project+"'")
	if err := admin.Exec(t.Context(), "SYSTEM START MERGES events.legion_state_events"); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: one stored message, inserted %d times into events.bus and %d rows into events.legion_state_events by the time the stream had delivered it again", subject, count(t, store, "SELECT count() FROM events.bus WHERE subject = '"+subject+"'"), written)
	if written < 2*held.rows {
		t.Fatalf("events.legion_state_events got %d rows of the message's %d events: the copies the stream delivered again did not reach it, so its check reads only the first delivery", written, held.rows)
	}
	loaded.Check(t, store)
	return held
}

// tableCounts is what the controls read of one typed table: its rows (keyed, read with FINAL),
// and, over the rows its view gives with no key (a copy in the database control), the owner ids
// they hold, how many there are, and how many a table keyed on the owner's id and the
// envelope's event_id together would keep.
type tableCounts struct {
	keyed, byOwner, unkeyed, byEnvelope int
}

// controlCounts copies each typed table's view, with no key and with the envelope's event_id
// (withEnvelopeID), into the database control, made anew, and answers each table's counts.
func controlCounts(t *testing.T, store *telemetrytest.Store) map[string]tableCounts {
	t.Helper()
	views := viewSelects(t)
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range []string{"DROP DATABASE IF EXISTS control SYNC", "CREATE DATABASE control ENGINE = Atomic"} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	counts := map[string]tableCounts{}
	for table, typed := range typedTables {
		copied := "control." + table
		statement := "CREATE TABLE " + copied + " ENGINE = MergeTree ORDER BY tuple() AS " + withEnvelopeID(t, views[table])
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("copy events.%s with no key: %v", table, err)
		}
		counts[table] = tableCounts{
			keyed:      count(t, store, "SELECT count() FROM events."+table+" FINAL"),
			byOwner:    count(t, store, "SELECT uniqExact("+typed.owner+") FROM "+copied),
			unkeyed:    count(t, store, "SELECT count() FROM "+copied),
			byEnvelope: count(t, store, "SELECT uniqExact("+typed.owner+", envelope_event_id) FROM "+copied),
		}
	}
	return counts
}

// envelopePerPublish are the routes that build a new envelope, with a new event_id, at each
// publish (telemetrytest.Publish.Messages): a table keyed on the envelope's event_id keeps an
// owner's event once for each publish through them.
var envelopePerPublish = []string{"listener-publish", "github-webhook"}

// rigControls are the controls of one case (telemetry-rig.sh): of each table the case reaches, it
// logs the rows, the rows with no key and the rows a table keyed on the envelope's event_id would
// keep, and fails where its rows are not one owner id each, where no key would have kept as many
// (the case delivers nothing twice), or, for a case published through a route that builds a new
// envelope at each publish, where no table it reaches would keep more rows keyed on the
// envelope's event_id (the case cannot tell the owner's id from the envelope's). A case that
// reaches no table fails: its checks read nothing.
func rigControls(t *testing.T, counts map[string]tableCounts, routes []string) {
	t.Helper()
	reached, envelopeShows := 0, false
	for _, table := range slices.Sorted(maps.Keys(counts)) {
		c := counts[table]
		t.Logf("events.%s: %d rows; %d with no key; %d keyed on the envelope's event_id", table, c.keyed, c.unkeyed, c.byEnvelope)
		if c.keyed == 0 {
			continue
		}
		reached++
		if c.byOwner != c.keyed {
			t.Errorf("events.%s holds %d rows, and its view's rows hold %d owner ids: a row is not one owner id", table, c.keyed, c.byOwner)
		}
		if c.unkeyed <= c.keyed {
			t.Errorf("control: events.%s's view with no key holds %d rows, no more than the %d of the keyed table: the case delivers nothing twice, so its check cannot fail", table, c.unkeyed, c.keyed)
		}
		if c.byEnvelope > c.keyed {
			envelopeShows = true
		}
	}
	if reached == 0 {
		t.Errorf("the case reaches no typed table, so its checks read nothing")
	}
	if slices.ContainsFunc(routes, func(route string) bool { return slices.Contains(envelopePerPublish, route) }) && !envelopeShows {
		t.Errorf("control: the case publishes through %v, and no table it reaches keeps more rows keyed on the envelope's event_id than on the owner's id, so its check cannot tell the two apart", envelopePerPublish)
	}
}

// caseDirs is the one case TELEMETRY_RIG_EVENTS names, or every case under testdata/one-record.
func caseDirs(t *testing.T) []string {
	t.Helper()
	if dir := os.Getenv("TELEMETRY_RIG_EVENTS"); dir != "" {
		return []string{dir}
	}
	entries, err := os.ReadDir(filepath.Join("testdata", "one-record"))
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, entry := range entries {
		if entry.IsDir() {
			dirs = append(dirs, filepath.Join("testdata", "one-record", entry.Name()))
		}
	}
	if len(dirs) == 0 {
		t.Fatal("testdata/one-record holds no case; the test would pass on nothing")
	}
	return dirs
}

// viewStatement matches a materialized view of the schema into a table of events, the table and
// the view's SELECT, whatever the space between their words.
var viewStatement = regexp.MustCompile(`(?is)\bCREATE\s+MATERIALIZED\s+VIEW\s+IF\s+NOT\s+EXISTS\s+events\.\w+\s+TO\s+events\.(\w+)\s+AS\s+(.*)`)

// viewSelects reads, from the schema's files, the SELECT of each typed table's view.
func viewSelects(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("schema", "*.up.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("read the schema's files: %v, %d files", err, len(files))
	}
	selects := map[string]string{}
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		statements, err := telemetry.Statements(string(text))
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range statements {
			if match := viewStatement.FindStringSubmatch(statement); match != nil && match[1] != "bus" {
				selects[match[1]] = match[2]
			}
		}
	}
	for table := range typedTables {
		if selects[table] == "" {
			t.Fatalf("the schema holds no view into events.%s", table)
		}
	}
	return selects
}

// withEnvelopeID is a view's SELECT with the envelope's event_id as its first column, which no
// typed table keeps. The column goes after the query's own SELECT keyword: the first SELECT outside
// a parenthesis, a string, a quoted name and a comment, so a WITH clause before it or a subquery
// inside it moves nothing.
func withEnvelopeID(t *testing.T, view string) string {
	t.Helper()
	at := topLevelSelect(view)
	if at < 0 {
		t.Fatalf("the view has no SELECT outside parentheses, strings and comments:\n%s", view)
	}
	end := at + len("SELECT")
	return view[:end] + " JSONExtractString(body, 'event_id') AS envelope_event_id," + view[end:]
}

// topLevelSelect is the index of the first SELECT keyword of query at parenthesis depth 0,
// outside quotes and comments, or -1.
func topLevelSelect(query string) int {
	word := func(c byte) bool {
		return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	depth := 0
	for i := 0; i < len(query); i++ {
		switch c := query[i]; {
		case strings.HasPrefix(query[i:], "--"):
			if end := strings.IndexByte(query[i:], '\n'); end >= 0 {
				i += end
			} else {
				return -1
			}
		case strings.HasPrefix(query[i:], "/*"):
			end := strings.Index(query[i+2:], "*/")
			if end < 0 {
				return -1
			}
			i += end + 3
		case c == '\'' || c == '"' || c == '`':
			for i++; i < len(query) && query[i] != c; i++ {
				if query[i] == '\\' {
					i++
				}
			}
		case c == '(':
			depth++
		case c == ')':
			depth--
		case depth == 0 && len(query) >= i+6 && strings.EqualFold(query[i:i+6], "SELECT") &&
			(i == 0 || !word(query[i-1])) && (i+6 == len(query) || !word(query[i+6])):
			return i
		}
	}
	return -1
}

func count(t *testing.T, store *telemetrytest.Store, query string) int {
	t.Helper()
	answer := store.Query(t, telemetrytest.Admin, query)
	n, err := strconv.Atoi(answer)
	if err != nil {
		t.Fatalf("%s answered %q, not a count", query, answer)
	}
	return n
}

// The runner records when it applied each version: every row of events.legion_schema_versions
// holds an applied_at from the run, never the epoch a column with no default reads (1970-01-01),
// which is what a version table made with no default held.
func TestTheRunnerRecordsWhenItAppliedEachVersion(t *testing.T) {
	store := telemetrytest.Start(t, storeOptions())
	began := store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC')")
	applied := store.Migrate(t)
	if len(applied) == 0 {
		t.Fatal("the run applied no version, so there is no applied_at to read")
	}
	if recorded := count(t, store, "SELECT count() FROM events.legion_schema_versions FINAL"); recorded != len(applied) {
		t.Fatalf("events.legion_schema_versions holds %d versions, want the %d the run applied", recorded, len(applied))
	}
	before := store.Query(t, telemetrytest.Admin, "SELECT min(applied_at) FROM events.legion_schema_versions FINAL")
	if early := count(t, store, "SELECT count() FROM events.legion_schema_versions FINAL WHERE applied_at < toDateTime64('"+began+"', 3, 'UTC')"); early != 0 {
		t.Errorf("%d of %d versions record an applied_at before the run began at %s (the earliest is %s): applied_at takes no time from the insert", early, len(applied), began, before)
	}
}

// ciReadDeadline bounds the wait for events.nats_ci to read a stream that appeared after it was
// made. ClickHouse's NATS tables try their subscriptions again every few seconds (nats_reconnect_wait,
// 5 s by default), so three minutes is a table that does not try again.
const ciReadDeadline = 3 * time.Minute

// Until a deployment switches its CI lane on, its NATS has no ENVOY_CI_EVENTS stream and no
// clickhouse-ci durable, and Dispatch applies the migrations at boot all the same. On such a NATS
// every migration applies, the notification lane's rows are stored, events.nats_ci exists, and the
// server answers; once the stream and the durable appear, events.nats_ci reads the CI lane with no
// restart of the table or the server. Control: the CI case's rows are none before the stream
// exists, so the last check reads rows the new stream brought.
func TestTheMigrationsApplyBeforeTheCIStreamExists(t *testing.T) {
	options := storeOptions()
	options.WithoutCI = true
	store := telemetrytest.Start(t, options)
	if applied := store.Migrate(t); len(applied) == 0 {
		t.Fatal("the run applied no version on a store with no CI stream")
	}
	store.GrantReaders(t)
	if made := store.Query(t, telemetrytest.Admin, "SELECT count() FROM system.tables WHERE database = 'events' AND name = 'nats_ci'"); made != "1" {
		t.Fatalf("events.nats_ci exists %s times after the migrations, want once", made)
	}
	notifications, err := telemetrytest.LoadCase(filepath.Join("testdata", "one-record", "daemon-state"))
	if err != nil {
		t.Fatal(err)
	}
	notifications.Run(t, store)
	jobs, err := telemetrytest.LoadCase(filepath.Join("testdata", "one-record", "ci-job"))
	if err != nil {
		t.Fatal(err)
	}
	const ciRows = "SELECT count() FROM events.ci_jobs FINAL WHERE repository = 'acme/gadgets'"
	if before := count(t, store, ciRows); before != 0 {
		t.Fatalf("control: events.ci_jobs holds %d of the CI case's rows before its stream exists", before)
	}
	store.ProvisionCI(t)
	appeared := time.Now()
	jobs.Publish(t, store)
	for count(t, store, ciRows) == 0 {
		if time.Since(appeared) > ciReadDeadline {
			t.Fatalf("events.nats_ci read no message within %s of its stream and durable appearing: it needs a restart to read them", ciReadDeadline)
		}
		time.Sleep(time.Second)
	}
	t.Logf("events.nats_ci read the CI stream %s after it appeared, with no restart", time.Since(appeared).Round(time.Second))
	store.Settle(t)
	jobs.Check(t, store)
}

// topLevelSelect finds the query's own SELECT, past a WITH clause, and not one in a subquery, a
// string, a quoted name or a comment.
func TestTopLevelSelectFindsTheQuerysOwnSelect(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		query string
		want  int
	}{
		{"SELECT 1", 0},
		{"WITH (SELECT 1) AS x\nselect x", 21},
		{"WITH 'SELECT' AS x SELECT x", 19},
		{"WITH `SELECT` AS x SELECT x", 19},
		{"-- SELECT\nSELECT 1", 10},
		{"/* SELECT */ SELECT 1", 13},
		{"WITH selection AS x SELECT x", 20},
		{"WITH 'it\\'s' AS x SELECT x", 18},
		{"INSERT INTO t VALUES (1)", -1},
	} {
		if got := topLevelSelect(row.query); got != row.want {
			t.Errorf("topLevelSelect(%q) = %d, want %d", row.query, got, row.want)
		}
	}
}

// Two runners that start at once each apply a version once between them while they hold the key:
// the server finished one insert into events.legion_schema_versions for each version
// (system.query_log). The count is of inserts, not of rows, since a Replicated table keeps one of
// two inserts identical byte for byte and a merge keeps one row of two for a version. Control: two
// runners that read the recorded versions before either applies one, as runners that held no key
// would, each apply every version, and the server finished two inserts for each.
func TestTwoRunnersApplyEachVersionOnceUnderTheKey(t *testing.T) {
	store := telemetrytest.Start(t, storeOptions())
	var key sync.Mutex
	held := func(ctx context.Context, fn func(context.Context) error) error {
		key.Lock()
		defer key.Unlock()
		return fn(ctx)
	}
	since := store.Query(t, telemetrytest.Admin, "SELECT now64(6)")
	versions := runTwo(t, store.Client(telemetrytest.Schema), held)
	if inserts := versionInserts(t, store, since); inserts != versions {
		t.Errorf("two runners under the key made %d inserts of a version for %d versions, want one each", inserts, versions)
	}

	control := telemetrytest.Start(t, storeOptions())
	barrier := newReadBarrier(t, control.URL, 2)
	unheld := func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }
	since = control.Query(t, telemetrytest.Admin, "SELECT now64(6)")
	runTwo(t, telemetry.NewClient(barrier, telemetrytest.Schema), unheld)
	if inserts := versionInserts(t, control, since); inserts != 2*versions {
		t.Errorf("control: two runners that both read before either applied made %d inserts of a version for %d versions, want two each", inserts, versions)
	}
}

// versionInserts is how many inserts into events.legion_schema_versions the store's server
// finished from since on, after it writes its query log out.
func versionInserts(t *testing.T, store *telemetrytest.Store, since string) int {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	return count(t, store, "SELECT count() FROM system.query_log WHERE type = 'QueryFinish' AND query_kind = 'Insert' AND has(tables, 'events.legion_schema_versions') AND event_time_microseconds >= toDateTime64('"+since+"', 6)")
}

// runTwo runs two runners at once with lock and answers how many versions the set holds, failing
// t on either runner's error.
func runTwo(t *testing.T, client *telemetry.Client, lock telemetry.Lock) int {
	t.Helper()
	var wait sync.WaitGroup
	results := make([][]int, 2)
	errs := make([]error, 2)
	for runner := range 2 {
		wait.Go(func() {
			results[runner], errs[runner] = telemetry.Migrate(t.Context(), client, lock, telemetrytest.Collection)
		})
	}
	wait.Wait()
	for runner, err := range errs {
		if err != nil {
			t.Fatalf("runner %d: %v", runner, err)
		}
	}
	return max(len(results[0]), len(results[1]))
}

// newReadBarrier is a proxy in front of the ClickHouse at target that holds every statement after
// a read of the recorded versions until runners runners have each made that read, so each runner
// reads the versions before any runner applies one. It answers the proxy's URL.
func newReadBarrier(t *testing.T, target string, runners int) string {
	t.Helper()
	upstream, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	var (
		mu    sync.Mutex
		reads int
		ready = make(chan struct{})
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		statement := string(body)
		r.Body = io.NopCloser(strings.NewReader(statement))
		r.ContentLength = int64(len(statement))
		switch statement {
		case telemetry.ReadRecordedStatement:
			mu.Lock()
			reads++
			if reads == runners {
				close(ready)
			}
			mu.Unlock()
		case telemetry.VersionTableDDL:
		default:
			<-ready
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// legion_reader reads every table of the migrations but the NATS tables, a read of which would
// take messages from the durable; legion_dispatch_reader reads the same under Dispatch's read
// limits, which a query can lower, cannot raise, and cannot take away by setting one to 0, which
// ClickHouse reads as no limit; a read past a limit fails. Each limit's control is the same query
// as legion_reader, which runs under no such limit and answers it.
func TestTheReaderRolesReadTheStoreUnderTheirLimits(t *testing.T) {
	store := migratedStore(t)
	tables := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT name FROM system.tables WHERE database = 'events' AND engine NOT IN ('MaterializedView', 'NATS') ORDER BY name"))
	if len(tables) < len(typedTables)+2 {
		t.Fatalf("the migrations made %d tables, %v; want the typed tables, events.bus and the version table", len(tables), tables)
	}
	for _, login := range []telemetry.Login{telemetrytest.Reader, telemetrytest.DispatchReader} {
		for _, table := range tables {
			store.Query(t, login, "SELECT count() FROM events."+table)
		}
		for _, table := range []string{"nats_notifications", "nats_ci"} {
			if _, err := store.Client(login).Query(t.Context(), "SELECT count() FROM events."+table); !telemetry.IsCode(err, accessDenied) {
				t.Errorf("%s reading events.%s = %v, want ACCESS_DENIED", login.User, table, err)
			}
		}
	}
	settings := "SELECT getSetting('max_execution_time'), getSetting('max_threads'), getSetting('max_memory_usage'), getSetting('max_bytes_to_read'), getSetting('max_result_rows'), getSetting('read_overflow_mode'), getSetting('result_overflow_mode'), getSetting('timeout_overflow_mode')"
	if got, want := store.Query(t, telemetrytest.DispatchReader, settings), "5\t2\t2000000000\t200000000\t100000\tthrow\tthrow\tthrow"; got != want {
		t.Errorf("legion_dispatch_reader's limits are %q, want %q", got, want)
	}
	for _, row := range []struct {
		what, query string
		code        int
	}{
		{"an answer past 100,000 rows", "SELECT number FROM numbers(100001) FORMAT Null", tooManyRows},
		{"a read past 200 MB", "SELECT sum(number) FROM numbers(40000000)", tooManyBytes},
		{"a raised row limit", "SELECT 1 SETTINGS max_result_rows = 200000", constraintViolation},
		// ClickHouse reads 0 as no limit, and 0 is under every maximum, so a limit written MAX
		// alone is one a query takes away with 0. Each of the four is written MIN 1 MAX <n>.
		{"a query that turns off its time limit", "SELECT 1 SETTINGS max_execution_time = 0", constraintViolation},
		{"a query that turns off its memory limit", "SELECT 1 SETTINGS max_memory_usage = 0", constraintViolation},
		{"a query that turns off its read limit", "SELECT sum(number) FROM numbers(40000000) SETTINGS max_bytes_to_read = 0", constraintViolation},
		{"a query that turns off its row limit", "SELECT number FROM numbers(100001) SETTINGS max_result_rows = 0 FORMAT Null", constraintViolation},
	} {
		if _, err := store.Client(telemetrytest.DispatchReader).Query(t.Context(), row.query); !telemetry.IsCode(err, row.code) {
			t.Errorf("legion_dispatch_reader: %s = %v, want exception %d", row.what, err, row.code)
		}
		if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), row.query); err != nil {
			t.Errorf("control: legion_reader: %s = %v, want an answer", row.what, err)
		}
	}
	if _, err := store.Client(telemetrytest.DispatchReader).Query(t.Context(), "SELECT 1 SETTINGS max_result_rows = 10"); err != nil {
		t.Errorf("legion_dispatch_reader lowering its row limit = %v, want an answer", err)
	}
}

// ClickHouse's exception codes the limits answer with.
const (
	accessDenied        = 497
	tooManyRows         = 396
	tooManyBytes        = 307
	constraintViolation = 452
)

// TestTheReferencePageListsEveryColumn holds REFERENCE.md to the store the migrations make: each
// table of events, but the materialized views, has a section, and each of its columns a row with
// the column's type as ClickHouse reports it; and the page names no table or column the store
// lacks. TestTheReferencePageCheckFindsAColumnThePageLacks is its control.
func TestTheReferencePageListsEveryColumn(t *testing.T) {
	store := migratedStore(t)
	columns := store.Query(t, telemetrytest.Admin, "SELECT table, name, type FROM system.columns WHERE database = 'events' AND table IN (SELECT name FROM system.tables WHERE database = 'events' AND engine != 'MaterializedView') ORDER BY table, position")
	page, err := os.ReadFile("REFERENCE.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range referenceProblems(columnsOf(columns), string(page)) {
		t.Error(problem)
	}
}

// The reference check finds a column a table has and the page lacks, a column the page lists and
// the table lacks, and a type the page gives wrong.
func TestTheReferencePageCheckFindsAColumnThePageLacks(t *testing.T) {
	t.Parallel()
	page := "### events.bus\n\n| Column | Type | Meaning |\n| --- | --- | --- |\n| `stream` | `LowCardinality(String)` | The stream. |\n| `gone` | `String` | Nothing. |\n| `body` | `UInt8` | The body. |\n"
	problems := referenceProblems(columnsOf("bus\tstream\tLowCardinality(String)\nbus\tsubject\tString\nbus\tbody\tString"), page)
	for _, want := range []string{"events.bus.subject", "events.bus.gone", "events.bus.body"} {
		if !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, want) }) {
			t.Errorf("the check over a page that misdescribes %s found only %q", want, problems)
		}
	}
	if problems := referenceProblems(columnsOf("bus\tstream\tLowCardinality(String)"), "### events.bus\n\n| `stream` | `LowCardinality(String)` | The stream. |\n"); len(problems) > 0 {
		t.Errorf("the check over a page that matches found %q", problems)
	}
}

// columnsOf reads system.columns' answer, table, column and type a line in TabSeparated, which
// writes a type's quote as \', into each table's column types.
func columnsOf(answer string) map[string]map[string]string {
	unescape := strings.NewReplacer(`\\`, `\`, `\'`, `'`, `\t`, "\t", `\n`, "\n")
	tables := map[string]map[string]string{}
	for line := range strings.Lines(answer) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(fields) != 3 {
			continue
		}
		if tables[fields[0]] == nil {
			tables[fields[0]] = map[string]string{}
		}
		tables[fields[0]][fields[1]] = unescape.Replace(fields[2])
	}
	return tables
}

var (
	referenceSection = regexp.MustCompile(`^### events\.(\w+)$`)
	referenceRow     = regexp.MustCompile("^\\| `(\\w+)` \\| `([^`]+)` \\| .+ \\|$")
)

// referenceProblems compares the page's sections and rows with tables, both ways.
func referenceProblems(tables map[string]map[string]string, page string) []string {
	described := map[string]map[string]string{}
	section := ""
	for line := range strings.Lines(page) {
		line = strings.TrimSuffix(line, "\n")
		if match := referenceSection.FindStringSubmatch(line); match != nil {
			section = match[1]
			described[section] = map[string]string{}
			continue
		}
		if match := referenceRow.FindStringSubmatch(line); match != nil && section != "" {
			described[section][match[1]] = match[2]
		}
	}
	var problems []string
	for table, columns := range tables {
		for column, kind := range columns {
			switch got, ok := described[table][column]; {
			case !ok:
				problems = append(problems, "REFERENCE.md does not describe events."+table+"."+column+" ("+kind+")")
			case got != kind:
				problems = append(problems, "REFERENCE.md gives events."+table+"."+column+" the type "+got+"; ClickHouse reports "+kind)
			}
		}
	}
	for table, columns := range described {
		for column := range columns {
			if _, ok := tables[table][column]; !ok {
				problems = append(problems, "REFERENCE.md describes events."+table+"."+column+", which the store does not hold")
			}
		}
	}
	slices.Sort(problems)
	return problems
}
