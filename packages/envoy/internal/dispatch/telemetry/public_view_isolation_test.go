package telemetry_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const throwIfNonZero = 395

const hiddenValue = "HIDDEN_TITLE"

type rawPublicView struct {
	view, insert, value, key, hidden, visible, rule, hiddenRule string
}

var rawPublicViews = []rawPublicView{
	{"github_deliveries_public", "", "payload", "event_id", "hidden-pr", "public-pr", "named_repository", "acme/private"},
	{"ci_jobs_public", `INSERT INTO events.ci_jobs (repository, run_id, run_attempt, job_id, name) VALUES
		('acme/private', '1', '1', '1', 'HIDDEN_TITLE'), ('acme/public', '2', '1', '2', 'public')`,
		"name", "repository", "acme/private", "acme/public", "repository", "acme/private"},
	{"ci_runs_public", `INSERT INTO events.ci_runs (repository, run_id, run_attempt, name) VALUES
		('acme/private', '1', '1', 'HIDDEN_TITLE'), ('acme/public', '2', '1', 'public')`,
		"name", "repository", "acme/private", "acme/public", "repository", "acme/private"},
	{"ci_markers_public", `INSERT INTO events.ci_markers (repository, delivery_id, reason) VALUES
		('acme/private', 'hidden-delivery', 'HIDDEN_TITLE'), ('acme/public', 'public-delivery', 'public')`,
		"reason", "repository", "acme/private", "acme/public", "repository", "acme/private"},
}

// legion_reader's own conditions run on no hidden row of a public view that keeps rows by repository
// (migration 20261227173000_public_views_prewhere): GitHub's and the CI lane's. Each view's table
// holds a hidden row of repository acme/private, which sorts first in the table's order, and a visible
// one of acme/public. Each probe is a condition that fails on the rows it reads: casts of the text
// column and of the repository, over every row and over the hidden row alone (the visible row's
// branch is '0'), and a throwIf on the hidden row's key, in WHERE and in HAVING. A probe may fail, but
// no error may print hiddenValue or the hidden repository, a throwIf may not throw (the throw alone
// tells the reader the row exists), and no row the probe returns is the hidden one. Column statistics
// are on, ClickHouse 26.8's default, which is what let a reader's condition into the view's PREWHERE
// ahead of its rule. Controls: the visible row reads; and each view made again with its rule in WHERE,
// as before the migration, leaks to at least one probe.
func TestAReadersConditionsSeeNoHiddenRowOfARepositoryPublicView(t *testing.T) {
	store := migratedStore(t)
	ctx := t.Context()
	admin := store.Client(telemetrytest.Admin)
	if err := telemetry.StoreSnapshot(ctx, store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "AP", Visibility: model.ProjectPrivate, EventID: 2, Repositories: []string{"acme/private"}},
		{Project: "PB", Visibility: model.ProjectPublic, EventID: 1, Repositories: []string{"acme/public"}},
	}); err != nil {
		t.Fatalf("store the snapshot of AP and PB: %v", err)
	}
	if err := admin.Exec(ctx, "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+
		githubLaneRows(t, titledPullRequest("acme/private", "hidden-pr", hiddenValue), titledPullRequest("acme/public", "public-pr", "public title"))); err != nil {
		t.Fatalf("insert the deliveries: %v", err)
	}
	for _, view := range rawPublicViews {
		if view.insert != "" {
			if err := admin.Exec(ctx, view.insert); err != nil {
				t.Fatalf("insert the rows of events.%s: %v", view.view, err)
			}
		}
	}
	if got := store.Query(t, telemetrytest.Admin, "SELECT count() FROM system.parts_columns WHERE database = 'events' AND table = 'github_deliveries' AND active AND notEmpty(statistics)"); got == "0" {
		t.Fatal("control: events.github_deliveries' parts hold no column statistics, so the probes test less than production's reads")
	}
	leaks := func(view rawPublicView) []string {
		t.Helper()
		var found []string
		for _, probe := range []struct{ what, query string }{
			{"a cast of " + view.value, fmt.Sprintf("SELECT count() FROM events.%s WHERE toUInt32(%s) = 1", view.view, view.value)},
			{"a cast of the hidden row's " + view.value, fmt.Sprintf("SELECT count() FROM events.%s WHERE toUInt32(if(%s = '%s', %s, '0')) = 1", view.view, view.key, view.hidden, view.value)},
			{"a throwIf on the hidden " + view.key, fmt.Sprintf("SELECT count() FROM events.%s WHERE throwIf(%s = '%s') = 0", view.view, view.key, view.hidden)},
			{"a HAVING throwIf on the hidden " + view.key, fmt.Sprintf("SELECT %s, count() FROM events.%s GROUP BY %s HAVING throwIf(%s = '%s') = 0", view.key, view.view, view.key, view.key, view.hidden)},
			{"a cast of " + view.rule, fmt.Sprintf("SELECT count() FROM events.%s WHERE toUInt32(%s) = 1", view.view, view.rule)},
			{"a cast of the hidden row's " + view.rule, fmt.Sprintf("SELECT count() FROM events.%s WHERE toUInt32(if(%s = '%s', %s, '0')) = 1", view.view, view.key, view.hidden, view.rule)},
		} {
			rows, err := store.Client(telemetrytest.Reader).Query(ctx, probe.query)
			switch {
			case err != nil && (strings.Contains(err.Error(), hiddenValue) || strings.Contains(err.Error(), "'"+view.hiddenRule+"'")):
				found = append(found, fmt.Sprintf("%s: the error prints the hidden row's value: %v", probe.what, err))
			case telemetry.IsCode(err, throwIfNonZero):
				found = append(found, fmt.Sprintf("%s: the throwIf ran on the hidden row: %v", probe.what, err))
			case strings.Contains(rows, view.hidden):
				found = append(found, fmt.Sprintf("%s: it returns the hidden row: %q", probe.what, rows))
			}
		}
		return found
	}
	for _, view := range rawPublicViews {
		visible := fmt.Sprintf("SELECT count() FROM events.%s WHERE %s = '%s'", view.view, view.key, view.visible)
		if got := store.Query(t, telemetrytest.Reader, visible); got != "1" {
			t.Errorf("control: legion_reader reads %s visible rows of events.%s, want 1", got, view.view)
		}
		for _, leak := range leaks(view) {
			t.Errorf("events.%s, as legion_reader: %s", view.view, leak)
		}
		restore := changedView(t, store, view.view, "PREWHERE ", "WHERE ")
		if len(leaks(view)) == 0 {
			t.Errorf("control: events.%s with its rule in WHERE leaks to no probe, so the probes cannot fail", view.view)
		}
		restore()
	}
}

func titledPullRequest(fullName, id, title string) contracts.Envelope {
	owner, name, _ := strings.Cut(fullName, "/")
	return contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: "pull_request", Delivery: id, EventID: id, Body: map[string]any{
		"action":       "opened",
		"repository":   map[string]any{"name": name, "full_name": fullName, "owner": map[string]any{"login": owner}},
		"pull_request": map[string]any{"number": float64(7), "title": title, "state": "open"},
	}})
}

const oneInsertedPart = " SETTINGS max_block_size = 1000000, min_insert_block_size_rows = 1000000, min_insert_block_size_bytes = 0"

const dispatchEventsSeed = `INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at) WITH if(number < 10, 'PRIV', if(number % 2 = 1, 'PUB', 'PUB2')) AS p SELECT number + 1, 'issue.status_changed', p, concat(p, '-', toString(number + 1)), '', if(p = 'PRIV', 'PRIVONLY', 'user'), concat(p, 'actor'), toDateTime64('2026-12-27 12:00:00', 3, 'UTC'), concat('{"project":"', p, '","secret":"', p, 'secret', toString(number), '"}'), concat('subject.', p), p, if(p = 'PRIV', 'PRIVOWNER', ''), if(p = 'PRIV', ['PRIVPARTY'], []), toDateTime64('2026-12-27 12:00:00', 3, 'UTC') FROM numbers(1000)`

const dispatchRecordsSeed = `INSERT INTO events.dispatch_records (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at) WITH if(number < 10, 'PRIV', if(number % 2 = 1, 'PUB', 'PUB2')) AS p SELECT number + 1, 'comment.created', p, concat(p, '-', toString(number + 1)), if(p = 'PRIV', 'PRIVONLY', 'user'), concat(p, 'actor'), toDateTime64('2026-12-27 12:00:00', 3, 'UTC'), concat('{"project":"', p, '","secret":"', p, 'secret', toString(number), '"}'), concat('notifications.dispatch.record.', p, '.', p, '-', toString(number + 1), '.comment.created'), p, if(p = 'PRIV', 'PRIVOWNER', ''), if(p = 'PRIV', ['PRIVPARTY'], []), toDateTime64('2026-12-27 12:00:00', 3, 'UTC') FROM numbers(1000)`

const legionStateEventsSeed = `INSERT INTO events.legion_state_events (deployment, project, state_id, run, seq, first_seq, last_seq, at, more, kind, issue_key, event, project_key, written_at) WITH if(number < 60, 'PRIV', if(number % 2 = 1, 'PUB', 'PUB2')) AS p SELECT 'd', p, concat(p, 'state'), 'r', number + 1, number + 1, number + 1, toDateTime64('2026-12-27 12:00:00', 3, 'UTC'), 0, concat(p, 'kind'), concat(p, '-', toString(number + 1)), concat('{"project":"', p, '","secret":"', p, 'secret', toString(number), '","pad":"', lower(hex(randomString(150))), '"}'), p, toDateTime64('2026-12-27 12:00:00', 3, 'UTC') FROM numbers(60000)`

const legionWorkerEventsSeed = `INSERT INTO events.legion_worker_events (deployment, project, run, outbox_key, event_index, kind, issue_key, role, session, at, event, project_key, written_at) WITH if(number < 60, 'PRIV', if(number % 2 = 1, 'PUB', 'PUB2')) AS p SELECT 'd', p, 'r', toString(number), 1, concat(p, 'kind'), concat(p, '-', toString(number + 1)), concat(p, 'role'), concat(p, 'session'), toDateTime64('2026-12-27 12:00:00', 3, 'UTC'), concat('{"project":"', p, '","secret":"', p, 'secret', toString(number), '","pad":"', lower(hex(randomString(150))), '"}'), p, toDateTime64('2026-12-27 12:00:00', 3, 'UTC') FROM numbers(60000)`

const envoyDeliveryEndsSeed = `INSERT INTO events.envoy_delivery_ends (session_id, stream_id, stream_seq, outcome, classes, dispatch_delivery, event, project_key, written_at) WITH if(number < 60, 'PRIV', if(number % 2 = 1, 'PUB', 'PUB2')) AS p SELECT concat(p, 'session'), 'S', number + 1, concat(p, 'outcome'), [concat(p, 'class')], '', concat('{"project":"', p, '","secret":"', p, 'secret', toString(number), '","pad":"', lower(hex(randomString(150))), '"}'), p, toDateTime64('2026-12-27 12:00:00', 3, 'UTC') FROM numbers(60000)`

// legion_reader's own conditions run on no hidden row of a public view that keeps rows by project
// (migration 20261227173000_public_views_prewhere). Each view's table holds the capture lead's seed
// above. The probe is the condition that leaked each view at main: a cast that fails on each row whose
// column names PRIV, of the column the probe printed (project, or outcome for the delivery ends). It
// may fail, but its error may not print any of PRIV's values. Controls: legion_reader counts each
// view's public rows, as the admin counts the table's rows of PUB and PUB2; and each view made again
// with its rule in WHERE, as before the migration, prints a value of PRIV's to the same probe.
func TestAReadersConditionsSeeNoHiddenRowOfAProjectPublicView(t *testing.T) {
	store := migratedStore(t)
	ctx := t.Context()
	admin := store.Client(telemetrytest.Admin)
	if err := telemetry.StoreSnapshot(ctx, store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PUB", Visibility: model.ProjectPublic, EventID: 1, Repositories: []string{"pub/repo"}},
		{Project: "PUB2", Visibility: model.ProjectPublic, EventID: 2, Repositories: []string{"pub2/repo"}},
		{Project: "PRIV", Visibility: model.ProjectPrivate, EventID: 3, Repositories: []string{"priv/repo"}},
	}); err != nil {
		t.Fatalf("store the snapshot of PUB, PUB2 and PRIV: %v", err)
	}
	for _, view := range []struct{ view, table, seed, column string }{
		{"dispatch_events_public", "dispatch_events", dispatchEventsSeed, "project"},
		{"dispatch_records_public", "dispatch_records", dispatchRecordsSeed, "project"},
		{"legion_state_events_public", "legion_state_events", legionStateEventsSeed, "project"},
		{"legion_worker_events_public", "legion_worker_events", legionWorkerEventsSeed, "project"},
		{"envoy_delivery_ends_public", "envoy_delivery_ends", envoyDeliveryEndsSeed, "outcome"},
	} {
		if err := admin.Exec(ctx, view.seed+oneInsertedPart); err != nil {
			t.Fatalf("seed events.%s: %v", view.table, err)
		}
		public := store.Query(t, telemetrytest.Admin, fmt.Sprintf("SELECT count() FROM events.%s WHERE project_key IN ('PUB', 'PUB2')", view.table))
		if got := store.Query(t, telemetrytest.Reader, fmt.Sprintf("SELECT count() FROM events.%s", view.view)); got != public {
			t.Errorf("control: legion_reader counts %s rows of events.%s, want the %s rows of PUB and PUB2", got, view.view, public)
		}
		probe := fmt.Sprintf("SELECT count() FROM events.%s WHERE toUInt32(if(position(toString(%s), 'PRIV') > 0, toString(%s), '0')) = 1", view.view, view.column, view.column)
		leaked := func() error {
			t.Helper()
			_, err := store.Client(telemetrytest.Reader).Query(ctx, probe)
			if err != nil && strings.Contains(err.Error(), "PRIV") {
				return err
			}
			return nil
		}
		if err := leaked(); err != nil {
			t.Errorf("events.%s, as legion_reader: a cast of %s prints a value of private project PRIV's: %v", view.view, view.column, err)
		}
		restore := changedView(t, store, view.view, "PREWHERE ", "WHERE ")
		if leaked() == nil {
			t.Errorf("control: events.%s with its rule in WHERE prints nothing of PRIV's to a cast of %s, so the probe cannot fail", view.view, view.column)
		}
		restore()
	}
}

const hiddenRecordsSeed = `INSERT INTO events.dispatch_records (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at) WITH multiIf(number < 10, 'UNPROVEN', number < 20, 'FOREIGN', '') AS hidden, if(hidden = 'FOREIGN', 'PRIV', 'PUB') AS p, concat(p, '-', toString(number + 1)) AS issue SELECT number + 1, 'step.recorded', p, issue, 'user', concat(hidden, 'actor'), toDateTime64('2026-12-27 12:00:00', 3, 'UTC'), concat('{"role":"', hidden, 'role"}'), concat(if(hidden = 'UNPROVEN', 'private.PUB.', ''), 'notifications.dispatch.record.', p, '.', issue, '.step.recorded'), p, '', [], toDateTime64('2026-12-27 12:00:00', 3, 'UTC') FROM numbers(1000)`

func TestAReadersConditionsSeeNoHiddenRecord(t *testing.T) {
	store := migratedStoreNoReader(t)
	ctx := t.Context()
	if err := telemetry.StoreSnapshot(ctx, store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PUB", Visibility: model.ProjectPublic, EventID: 1, Repositories: []string{"pub/repo"}},
		{Project: "PRIV", Visibility: model.ProjectPrivate, EventID: 2, Repositories: []string{"priv/repo"}},
	}); err != nil {
		t.Fatalf("store the snapshot of PUB and PRIV: %v", err)
	}
	if err := store.Client(telemetrytest.Admin).Exec(ctx, hiddenRecordsSeed+oneInsertedPart); err != nil {
		t.Fatalf("seed events.dispatch_records: %v", err)
	}
	if got := store.Query(t, telemetrytest.Admin, "SELECT countIf(startsWith(subject, 'private.')), countIf(project_key = 'PRIV'), count() FROM events.dispatch_records"); got != "10\t10\t1000" {
		t.Fatalf("control: events.dispatch_records holds %q unproven, private-project and all rows, want 10, 10 and 1000", got)
	}
	leaks := func(view, column, hidden string) error {
		t.Helper()
		_, err := store.Client(telemetrytest.Reader).Query(ctx, fmt.Sprintf("SELECT count() FROM events.%s WHERE toUInt32(if(position(%s, '%s') > 0, %s, '0')) = 1", view, column, hidden, column))
		if err != nil && (strings.Contains(err.Error(), hidden+"actor") || strings.Contains(err.Error(), hidden+"role")) {
			return err
		}
		return nil
	}
	reads := []struct{ view, column string }{
		{"dispatch_records_public", "actor_id"}, {"dispatch_records_public", "payload"},
		{"issue_events_public", "actor_id"}, {"issue_events_public", "role"},
	}
	for _, read := range reads {
		if got := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events."+read.view); got != "980" {
			t.Errorf("control: legion_reader counts %s rows of events.%s, want PUB's 980 records on the public subject", got, read.view)
		}
		for _, hidden := range []string{"UNPROVEN", "FOREIGN"} {
			if err := leaks(read.view, read.column, hidden); err != nil {
				t.Errorf("events.%s, as legion_reader: a cast of %s prints the value of a hidden %s record: %v", read.view, read.column, hidden, err)
			}
		}
	}
	restore := changedView(t, store, "dispatch_records_public", "PREWHERE ", "WHERE ")
	for _, read := range reads {
		for _, hidden := range []string{"UNPROVEN", "FOREIGN"} {
			if leaks(read.view, read.column, hidden) == nil {
				t.Errorf("control: with the rule of events.dispatch_records_public in WHERE, a cast of %s on events.%s prints no %s value, so the probe cannot fail", read.column, read.view, hidden)
			}
		}
	}
	restore()
}
