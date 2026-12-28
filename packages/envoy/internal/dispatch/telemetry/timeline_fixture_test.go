package telemetry_test

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest/timelinefixture"
)

// The timeline's fixture is timelinefixture's Fixture, under the names the cases of this package use;
// its six issues are timelinefixture.TimelineIssuesOf.
type timelineFixture struct{ *timelinefixture.Fixture }

const timelineProject = timelinefixture.Project

var (
	farm   = timelinefixture.Farm
	person = timelinefixture.Person
	daemon = timelinefixture.Daemon
)

func newTimelineFixture(t *testing.T) *timelineFixture {
	return &timelineFixture{timelinefixture.NewFixture(t)}
}

func timelineIssues(t *testing.T) *timelineFixture { return timelineIssuesOf(newTimelineFixture(t)) }

func timelineIssuesOf(f *timelineFixture) *timelineFixture {
	timelinefixture.TimelineIssuesOf(f.Fixture)
	return f
}

func session(id string) model.Actor { return timelinefixture.Session(id) }

func change(field string, old, new any, role ...string) map[string]any {
	return timelinefixture.Change(field, old, new, role...)
}

func (f *timelineFixture) at(when string) time.Time { f.T.Helper(); return f.At(when) }

func (f *timelineFixture) dispatch(issue, kind, when string, actor model.Actor, payload map[string]any) int64 {
	f.T.Helper()
	return f.Dispatch(issue, kind, when, actor, payload)
}

func (f *timelineFixture) issue(key, kind, when, filed, status string, labels, blockedBy []string, assignee string) {
	f.T.Helper()
	f.Issue(key, kind, when, filed, status, labels, blockedBy, assignee)
}

func (f *timelineFixture) comment(issue, when string, actor model.Actor, body string) string {
	f.T.Helper()
	return f.Comment(issue, when, actor, body)
}

func (f *timelineFixture) handoff(issue, when, worker, phase string) string {
	f.T.Helper()
	return f.Handoff(issue, when, worker, phase)
}

func (f *timelineFixture) ask(issue, kind, when string, actor model.Actor, id, state, askedOf string) {
	f.T.Helper()
	f.Ask(issue, kind, when, actor, id, state, askedOf)
}

func (f *timelineFixture) record(issue, when string, payload map[string]any) {
	f.T.Helper()
	f.Record(issue, when, payload)
}

func (f *timelineFixture) state(issue, when string, changes ...map[string]any) {
	f.T.Helper()
	f.State(issue, when, changes...)
}

func (f *timelineFixture) worker(when string, events ...map[string]any) {
	f.T.Helper()
	f.Worker(when, events...)
}

func (f *timelineFixture) github(event, when string, body map[string]any) {
	f.T.Helper()
	f.Github(event, when, body)
}

func (f *timelineFixture) githubAs(event, delivery, when string, body map[string]any) {
	f.T.Helper()
	f.GithubAs(event, delivery, when, body)
}

func (f *timelineFixture) pullRequest(number int, action, when, edited string, extra map[string]any, merged bool) {
	f.T.Helper()
	f.PullRequest(number, action, when, edited, extra, merged)
}

func (f *timelineFixture) send(store *telemetrytest.Store) { f.T.Helper(); f.Send(store) }

// timelineRows answers query as legion_dispatch_reader, Dispatch's login, under its limits.
func timelineRows(t *testing.T, store *telemetrytest.Store, query string) string {
	t.Helper()
	return store.Query(t, telemetrytest.DispatchReader, query)
}

// changedView makes a timeline view again, as its newest migration writes it (timelineStatement),
// with each old text replaced by its new one, as the schema login; each replacement must change the
// text, so a control cannot pass because its rule moved. restore makes the view as that migration
// writes it.
func changedView(t *testing.T, store *telemetrytest.Store, view string, replacements ...string) (restore func()) {
	t.Helper()
	return changedViewOf(t, store, newestMigrationHolding(t, "CREATE OR REPLACE VIEW events."+view+"\n"), view, replacements...)
}

// changedViewOf is changedView for a view of the migration file names (under schema/).
func changedViewOf(t *testing.T, store *telemetrytest.Store, file, view string, replacements ...string) (restore func()) {
	t.Helper()
	original := migrationStatement(t, file, "CREATE OR REPLACE VIEW events."+view+"\n")
	changed := original
	for i := 0; i+1 < len(replacements); i += 2 {
		if !strings.Contains(changed, replacements[i]) {
			t.Fatalf("control: events.%s's statement holds no %q", view, replacements[i])
		}
		changed = strings.ReplaceAll(changed, replacements[i], replacements[i+1])
	}
	schema := store.Client(telemetrytest.Schema)
	if err := schema.Exec(t.Context(), changed); err != nil {
		t.Fatalf("control: make events.%s with %q: %v", view, replacements, err)
	}
	return func() {
		t.Helper()
		if err := schema.Exec(t.Context(), original); err != nil {
			t.Fatalf("restore events.%s: %v", view, err)
		}
	}
}

// pullRequestFill is the statement an agent runs once to fill events.pull_request_deliveries from
// the deliveries the store held before the timeline migration (REFERENCE.md, "Each issue's
// timeline").
const pullRequestFill = "INSERT INTO events.pull_request_facts (fact_key, repository, number, kind, action, received_at, payload) " +
	"SELECT fact_key, repository, number, kind, action, received_at, payload FROM events.github_deliveries WHERE number != 0"

// refilledPullRequestFacts gives events.pull_request_facts' column at the DEFAULT at, empties
// events.pull_request_deliveries and fills it again with the agent's statement (pullRequestFill),
// as the admin login. restore gives at its DEFAULT as the store held it and fills again.
func refilledPullRequestFacts(t *testing.T, store *telemetrytest.Store, at string) (restore func()) {
	t.Helper()
	original := store.Query(t, telemetrytest.Admin, "SELECT default_expression FROM system.columns WHERE database = 'events' AND table = 'pull_request_facts' AND name = 'at'")
	original = strings.NewReplacer(`\\`, `\`, `\'`, `'`).Replace(original)
	admin := store.Client(telemetrytest.Admin)
	refill := func(expression string) {
		t.Helper()
		for _, statement := range []string{
			"ALTER TABLE events.pull_request_facts MODIFY COLUMN at DateTime64(3, 'UTC') DEFAULT " + expression,
			"TRUNCATE TABLE events.pull_request_deliveries",
			pullRequestFill,
		} {
			if err := admin.Exec(t.Context(), statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	refill(at)
	return func() { refill(original) }
}

// fixtureStore is a migrated store holding the timeline fixture, its stored rows refreshed, on the
// servers the environment names (telemetrytest.EnvOptions).
func fixtureStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	return fixtureStoreWith(t, telemetrytest.EnvOptions())
}

// fixtureStoreWith is fixtureStore on options' servers.
func fixtureStoreWith(t *testing.T, options telemetrytest.Options) *telemetrytest.Store {
	t.Helper()
	store := migratedStoreWith(t, options)
	holdTimelineRefreshes(t, store)
	timelineIssues(t).send(store)
	refreshTimeline(t, store)
	return store
}

const (
	livesQuery = "SELECT issue_type, type_reason, formatDateTime(filed_at, '%m-%d %H:%i'), status, " +
		"arrayMap(x -> formatDateTime(x, '%H:%i'), status_at), status_to, arrayMap(x -> formatDateTime(x, '%H:%i'), blocked_at), blocked_by, " +
		"assignee_to, formatDateTime(done_at, '%m-%d %H:%i'), done_count FROM events.issue_lives WHERE project = 'TL' AND issue_key = '%s'"
	visitsQuery = "SELECT stage, visit, formatDateTime(started_at, '%H:%i'), start_record, formatDateTime(ended_at, '%H:%i'), end_record, minutes, " +
		"session, return_row, returned_to_stage, working_source, working_minutes, idle_minutes, starting_minutes, attempt " +
		"FROM events.stage_visits WHERE project = 'TL' AND issue_key = '%s' ORDER BY started_at, vid"
	intervalsQuery = "SELECT position, formatDateTime(from_at, '%H:%i'), formatDateTime(to_at, '%H:%i'), minutes, kind, segment, state, person, detail " +
		"FROM events.issue_intervals WHERE project = 'TL' AND issue_key = '%s' ORDER BY position"
)

// on fills an issue key into one of the queries above, which hold formatDateTime's % signs.
func on(query, issue string) string { return strings.Replace(query, "'%s'", "'"+issue+"'", 1) }

// timelineStatement is the statement that holds start in the newest migration that holds one: the
// timeline migration's, or a later migration's that makes the view again, as the store holds it.
func timelineStatement(t *testing.T, start string) string {
	t.Helper()
	return migrationStatement(t, newestMigrationHolding(t, start), start)
}

// newestMigrationHolding is the newest migration file (under schema/) that holds a statement
// holding start.
func newestMigrationHolding(t *testing.T, start string) string {
	t.Helper()
	files, err := telemetry.SchemaFiles.ReadDir("schema")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range slices.Backward(files) {
		text, err := telemetry.SchemaFiles.ReadFile("schema/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		statements, err := telemetry.Statements(string(text))
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(statements, func(s string) bool { return strings.Contains(s, start) }) {
			return file.Name()
		}
	}
	t.Fatalf("no migration holds a statement %q", start)
	return ""
}

// migrationStatement is the statement of the migration file (under schema/) that holds start.
func migrationStatement(t *testing.T, file, start string) string {
	t.Helper()
	text, err := telemetry.SchemaFiles.ReadFile("schema/" + file)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := telemetry.Statements(string(text))
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(statements, func(s string) bool { return strings.Contains(s, start) })
	if index < 0 {
		t.Fatalf("migration %s holds no statement %q", file, start)
	}
	return statements[index]
}

func changedFeed(t *testing.T, store *telemetrytest.Store, view string, replacements ...string) (restore func()) {
	t.Helper()
	original := timelineStatement(t, "CREATE MATERIALIZED VIEW IF NOT EXISTS events."+view+" ")
	modify := "ALTER TABLE events." + view + " MODIFY QUERY\n"
	var modified string
	if files, err := telemetry.SchemaFiles.ReadDir("schema"); err != nil {
		t.Fatal(err)
	} else if slices.ContainsFunc(files, func(file fs.DirEntry) bool {
		text, err := telemetry.SchemaFiles.ReadFile("schema/" + file.Name())
		return err == nil && strings.Contains(string(text), modify)
	}) {
		modified = timelineStatement(t, modify)
	}
	schema := store.Client(telemetrytest.Schema)
	exec := func(statement string) {
		t.Helper()
		if err := schema.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec("DROP VIEW events." + view + " SYNC")
	if len(replacements) > 0 {
		changed := original
		for i := 0; i+1 < len(replacements); i += 2 {
			if !strings.Contains(changed, replacements[i]) {
				t.Fatalf("control: events.%s's statement holds no %q", view, replacements[i])
			}
			changed = strings.ReplaceAll(changed, replacements[i], replacements[i+1])
		}
		exec(changed)
	}
	return func() {
		t.Helper()
		exec("DROP VIEW IF EXISTS events." + view + " SYNC")
		exec(original)
		if modified != "" {
			exec(modified)
		}
	}
}
