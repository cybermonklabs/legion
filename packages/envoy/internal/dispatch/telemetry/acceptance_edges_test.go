package telemetry_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// payloadOf is v, one of Dispatch's own payload types, as the map the fixture's dispatch takes, so
// the fixture publishes the fields Dispatch writes under the names it writes them.
func payloadOf(t *testing.T, v any) map[string]any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

// The acceptance and edges fixture, in project TL, published through Dispatch's outbox, every time
// set by hand on 2026-12-15 so each answer below is a hand count:
//
//   - TL-30's checks: r1 passes c-a (before_merge, version 2) at 10:00; r2 fails it at 10:10 and is
//     retracted at 10:20; r3, recorded on TL-31, passes c-b (after_merge) at 11:00. Dispatch appends
//     each on the check's issue, TL-30.
//   - TL-30's deploys: worker at 1111… deployed 12:00 (announced 12:01), api at 3333… deployed
//     12:30 (12:31), worker at 2222… deployed 13:00 by the delivery timeline's run (13:02); and its
//     pull request 7, shipped by production run 555, whose job completed at 14:00 (14:05).
//   - TL-21, stacked on TL-20's work: blocked by TL-20 from its creation at 09:00, written by its
//     architect's session, until the architect took TL-20 out at 11:30, after TL-20 was done at
//     11:00; then blocked by TL-22 and by PV-5, an issue of a project not marked public, from 12:00.
func acceptanceEdgesIssues(t *testing.T) *timelineFixture {
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-15T" + hm + ":00Z" }
	whole := func(key, kind, when, filed, status string, blockedBy []string, actor model.Actor) {
		f.dispatch(key, kind, when, actor, map[string]any{"key": key, "title": key + " title", "status": status, "labels": []string{"type:proof"},
			"blocked_by": blockedBy, "assignee": "ann@example.com", "created_at": filed})
	}
	tester, architect, deployer := session("ses_t30"), session("ses_arch21"), session("envoy-deploys")
	result := func(when string, actor model.Actor, payload model.CheckResultEventPayload) {
		f.dispatch("TL-30", "result.recorded", when, actor, payloadOf(t, payload))
	}
	deploy := func(when, program, commit, deployedAt, source string) {
		f.dispatch("TL-30", "deploy.recorded", when, deployer, map[string]any{"repo": "acme/widgets", "program": program,
			"commit": strings.Repeat(commit, 40), "deployed_at": deployedAt, "source": source})
	}

	whole("TL-30", "issue.created", d("08:00"), d("08:00"), "todo", []string{}, person)
	result(d("10:00"), tester, model.CheckResultEventPayload{ResultID: "r1", Issue: "TL-30", CheckIssue: "TL-30", CheckArtifactID: "verif-30",
		CheckBlockID: "c-a", CheckVersion: 2, When: "before_merge", Verdict: "pass", Role: "tester", CommitSHA: strings.Repeat("a", 40)})
	result(d("10:10"), tester, model.CheckResultEventPayload{ResultID: "r2", Issue: "TL-30", CheckIssue: "TL-30", CheckArtifactID: "verif-30",
		CheckBlockID: "c-a", CheckVersion: 2, When: "before_merge", Verdict: "fail", Role: "tester", CommitSHA: strings.Repeat("b", 40)})
	f.dispatch("TL-30", "result.retracted", d("10:20"), tester, payloadOf(t, model.CheckResultRetractedEventPayload{ResultID: "r2", Issue: "TL-30",
		CheckIssue: "TL-30", CheckBlockID: "c-a", CommitSHA: strings.Repeat("b", 40), Reason: "ran at the wrong head"}))
	result(d("11:00"), session("ses_t31"), model.CheckResultEventPayload{ResultID: "r3", Issue: "TL-31", CheckIssue: "TL-30",
		CheckArtifactID: "verif-30", CheckBlockID: "c-b", CheckVersion: 1, When: "after_merge", Verdict: "pass", CommitSHA: strings.Repeat("c", 40)})
	deploy(d("12:01"), "worker", "1", d("12:00"), "route")
	deploy(d("12:31"), "api", "3", d("12:30"), "route")
	deploy(d("13:02"), "worker", "2", d("13:00"), "delivery_run")
	f.dispatch("TL-30", "issue.deployed", d("14:05"), model.Actor{Kind: "system", ID: "delivery-timeline"},
		map[string]any{"repo": "acme/widgets", "number": 7, "run_id": 555, "completed_at": d("14:00")})

	whole("TL-20", "issue.created", d("08:00"), d("08:00"), "todo", []string{}, person)
	whole("TL-20", "issue.closed", d("11:00"), d("08:00"), "done", []string{}, person)
	whole("TL-21", "issue.created", d("09:00"), d("09:00"), "todo", []string{"TL-20"}, architect)
	whole("TL-21", "issue.updated", d("10:00"), d("09:00"), "in_progress", []string{"TL-20"}, person)
	whole("TL-21", "issue.updated", d("11:30"), d("09:00"), "in_progress", []string{}, architect)
	whole("TL-21", "issue.updated", d("12:00"), d("09:00"), "in_progress", []string{"PV-5", "TL-22"}, architect)
	return f
}

// acceptanceEdgesMigration is the migration of the views these tests read.
const acceptanceEdgesMigration = "20261222070702_acceptance_edges.up.sql"

// acceptanceEdgesStore is a migrated store holding the fixture above, its edges stored by a refresh
// after it (refreshBlockers), the refreshes' schedules held.
func acceptanceEdgesStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := migratedStore(t)
	holdBlockerRefreshes(t, store)
	acceptanceEdgesIssues(t).send(store)
	refreshBlockers(t, store)
	return store
}

// acceptanceRefill is what an agent runs once on a store whose events.issue_facts held rows before
// the migration (REFERENCE.md, "Acceptance results, deploys and blocked-by edges").
var acceptanceRefill = []string{
	"INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at)\n" +
		"SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at\n" +
		"FROM events.dispatch_events WHERE issue_key != '' AND type IN ('result.recorded', 'result.retracted', 'deploy.recorded', 'issue.deployed')",
	"INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, source_rank)\n" +
		"SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, 0\n" +
		"FROM events.dispatch_events_history\n" +
		"WHERE issue_key != '' AND type IN ('result.recorded', 'result.retracted', 'deploy.recorded', 'issue.deployed')\n" +
		"    AND event_id NOT IN (SELECT event_id FROM events.dispatch_events)",
}

// acceptanceColumns are the columns of events.issue_facts the migration adds.
var acceptanceColumns = []string{"result_id", "result_issue", "result_check", "result_check_version", "result_when", "result_verdict",
	"result_role", "result_commit", "result_retract_reason", "deploy_repo", "deploy_program", "deploy_commit", "deploy_at",
	"deploy_source", "deploy_pull_request", "deploy_run_id"}

// TL-30's check results against a hand count, as `dispatch results` lists them: three results of
// two checks, one recorded on TL-31, and r2 retracted with its reason. Control: the view made again
// with no retraction gives r2 standing. Then the rows stored before the migration's columns: with
// the columns made again over stored rows, the view reads no result, and the agent's refill
// (REFERENCE.md) gives them back.
func TestTheCheckResultsOfAnIssue(t *testing.T) {
	store := acceptanceEdgesStore(t)

	const resultsQuery = "SELECT check_id, check_version, check_when, result_id, recorded_on, verdict, role, substring(commit_sha, 1, 4), " +
		"formatDateTime(recorded_at, '%H:%i'), recorded_by, retracted, formatDateTime(retracted_at, '%H:%i'), retracted_by, retract_reason " +
		"FROM events.issue_check_results WHERE project = 'TL' AND issue_key = 'TL-30' ORDER BY recorded_at"
	wantResults := strings.Join([]string{
		"c-a\t2\tbefore_merge\tr1\tTL-30\tpass\ttester\taaaa\t10:00\tsession:ses_t30\t0\t\\N\t\t",
		"c-a\t2\tbefore_merge\tr2\tTL-30\tfail\ttester\tbbbb\t10:10\tsession:ses_t30\t1\t10:20\tsession:ses_t30\tran at the wrong head",
		"c-b\t1\tafter_merge\tr3\tTL-31\tpass\t\tcccc\t11:00\tsession:ses_t31\t0\t\\N\t\t",
	}, "\n")
	if got := timelineRows(t, store, resultsQuery); got != wantResults {
		t.Errorf("events.issue_check_results of TL-30:\n got %s\nwant %s", got, wantResults)
	}
	restore := changedViewOf(t, store, acceptanceEdgesMigration, "issue_check_results", "arrayFirst(z -> z.1 = y.1, retractions)", "arrayFirst(z -> 0, retractions)")
	if got := timelineRows(t, store, resultsQuery); got == wantResults {
		t.Errorf("control: events.issue_check_results that reads no retraction still gives TL-30's results")
	}
	restore()

	drop := make([]string, len(acceptanceColumns))
	for i, column := range acceptanceColumns {
		drop[i] = "DROP COLUMN " + column
	}
	admin, schema := store.Client(telemetrytest.Admin), store.Client(telemetrytest.Schema)
	// The check attempts' migration reads result_id through events.check_results_mv, which
	// ClickHouse does not let a column drop leave behind: the view goes first and is made again,
	// as that migration makes it, once the columns are back.
	if err := admin.Exec(t.Context(), "DROP VIEW events.check_results_mv SYNC"); err != nil {
		t.Fatalf("drop the check attempts' view of the migration's columns: %v", err)
	}
	if err := admin.Exec(t.Context(), "ALTER TABLE events.issue_facts "+strings.Join(drop, ", ")+" SETTINGS alter_sync = 2"); err != nil {
		t.Fatalf("drop the migration's columns: %v", err)
	}
	if err := schema.Exec(t.Context(), migrationStatement(t, acceptanceEdgesMigration, "ALTER TABLE events.issue_facts\n")); err != nil {
		t.Fatalf("make the migration's columns again over stored rows: %v", err)
	}
	if err := schema.Exec(t.Context(), migrationStatement(t, "20261222150341_check_attempts.up.sql", "CREATE MATERIALIZED VIEW IF NOT EXISTS events.check_results_mv")); err != nil {
		t.Fatalf("make the check attempts' view again: %v", err)
	}
	if got := timelineRows(t, store, resultsQuery); got != "" {
		t.Errorf("control: events.issue_check_results over rows stored before the columns gives %q, want none", got)
	}
	for _, statement := range acceptanceRefill {
		if err := schema.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if got := timelineRows(t, store, resultsQuery); got != wantResults {
		t.Errorf("events.issue_check_results of TL-30 after the agent's refill:\n got %s\nwant %s", got, wantResults)
	}
}

// TL-30's deploys against a hand count: three builds announced on it, two of worker and one of api,
// the newest of each program current, as `dispatch deploys --repo acme/widgets` prints worker at
// 2222… and api at 3333…; and its pull request 7, shipped by run 555. The controls: the view made
// again with no issue.deployed loses the shipped pull request, and one that takes the newest deploy
// of the repository whatever its program gives api no current build.
func TestTheDeploysAnnouncedOnAnIssue(t *testing.T) {
	store := acceptanceEdgesStore(t)

	const deploysQuery = "SELECT type, repo, program, substring(commit_sha, 1, 4), formatDateTime(deployed_at, '%H:%i'), source, pull_request, run_id, " +
		"formatDateTime(announced_at, '%H:%i'), recorded_by, current FROM events.issue_deploys WHERE project = 'TL' AND issue_key = 'TL-30' ORDER BY announced_at"
	wantDeploys := strings.Join([]string{
		"deploy.recorded\tacme/widgets\tworker\t1111\t12:00\troute\t0\t0\t12:01\tsession:envoy-deploys\t0",
		"deploy.recorded\tacme/widgets\tapi\t3333\t12:30\troute\t0\t0\t12:31\tsession:envoy-deploys\t1",
		"deploy.recorded\tacme/widgets\tworker\t2222\t13:00\tdelivery_run\t0\t0\t13:02\tsession:envoy-deploys\t1",
		"issue.deployed\tacme/widgets\t\t\t14:00\t\t7\t555\t14:05\tsystem:delivery-timeline\t0",
	}, "\n")
	if got := timelineRows(t, store, deploysQuery); got != wantDeploys {
		t.Errorf("events.issue_deploys of TL-30:\n got %s\nwant %s", got, wantDeploys)
	}
	for _, control := range []struct {
		what, from, to string
	}{
		{"reads no issue.deployed", "type IN ('deploy.recorded', 'issue.deployed')", "type IN ('deploy.recorded')"},
		{"takes the newest deploy of the repository whatever its program", " AND y.3 = d.3\n", "\n"},
	} {
		restore := changedViewOf(t, store, acceptanceEdgesMigration, "issue_deploys", control.from, control.to)
		if got := timelineRows(t, store, deploysQuery); got == wantDeploys {
			t.Errorf("control: events.issue_deploys that %s still gives TL-30's deploys", control.what)
		}
		restore()
	}
}

// TL-21's blocked-by edges against a hand count: the stacked prerequisite TL-20, added by the
// architect's session at TL-21's creation and taken out by it at 11:30 (an update at 10:00 that keeps
// it changes nothing), and TL-22 and PV-5 from 12:00, still standing. Control: a reading of the
// blocked_by set the issue holds now, as the old extraction read it, finds no edge to TL-20.
func TestAStackedPrerequisiteIsABlockedByEdge(t *testing.T) {
	store := acceptanceEdgesStore(t)

	const edgesQuery = "SELECT blocker_key, blocker_project, formatDateTime(from_at, '%H:%i'), formatDateTime(to_at, '%H:%i'), open, added_by, removed_by, " +
		"added_event_id > 0, removed_event_id > 0 FROM events.issue_blocked_by_edges WHERE project = 'TL' AND issue_key = 'TL-21' ORDER BY from_at, blocker_key"
	wantEdges := strings.Join([]string{
		"TL-20\tTL\t09:00\t11:30\t0\tsession:ses_arch21\tsession:ses_arch21\t1\t1",
		"PV-5\tPV\t12:00\t\\N\t1\tsession:ses_arch21\t\t1\t0",
		"TL-22\tTL\t12:00\t\\N\t1\tsession:ses_arch21\t\t1\t0",
	}, "\n")
	if got := timelineRows(t, store, edgesQuery); got != wantEdges {
		t.Errorf("events.issue_blocked_by_edges of TL-21:\n got %s\nwant %s", got, wantEdges)
	}
	if got := timelineRows(t, store, "SELECT count() FROM events.issue_blocked_by_edges WHERE project = 'TL' AND issue_key = 'TL-20'"); got != "0" {
		t.Errorf("events.issue_blocked_by_edges gives TL-20, blocked by nothing, %s edges", got)
	}
	restore := changedBlockerRules(t, store, "issue_blocked_by_edges_rules",
		"arrayFilter(i -> has(sets[i].3, b) AND (i = 1 OR NOT has(sets[i - 1].3, b)), arrayEnumerate(sets))",
		"arrayFilter(i -> i = length(sets) AND has(sets[i].3, b), arrayEnumerate(sets))")
	if got := timelineRows(t, store, edgesQuery); strings.Contains(got, "TL-20") {
		t.Errorf("control: events.issue_blocked_by_edges that reads the blocked_by set TL-21 holds now still finds its edge to TL-20: %q", got)
	}
	restore()
}

// legion_reader reads none of TL's results, deploys or edges until TL is marked public, and then
// each _public view gives what its view gives, but for TL-21's edge to PV-5, an issue of a project
// not marked public. Control: legion_dispatch_reader reads each view before.
func TestLegionReaderReadsTheResultsDeploysAndEdgesOfAPublicProjectAlone(t *testing.T) {
	store := acceptanceEdgesStore(t)

	// Each view's count of TL's rows, {suffix} standing for the view's suffix.
	const counts = "SELECT (SELECT count() FROM events.issue_check_results{suffix} WHERE project = 'TL'), " +
		"(SELECT count() FROM events.issue_deploys{suffix} WHERE project = 'TL'), " +
		"(SELECT count() FROM events.issue_blocked_by_edges{suffix} WHERE project = 'TL')"
	public, own := strings.ReplaceAll(counts, "{suffix}", "_public"), strings.ReplaceAll(counts, "{suffix}", "")
	if got, want := store.Query(t, telemetrytest.DispatchReader, own), "3\t4\t3"; got != want {
		t.Errorf("control: legion_dispatch_reader reads %q of TL's views, want %q", got, want)
	}
	if got := store.Query(t, telemetrytest.Reader, public); got != "0\t0\t0" {
		t.Errorf("legion_reader reads %q of TL's public views before TL is marked public, want none", got)
	}
	for _, view := range acceptanceEdgesViews {
		if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events."+view); !telemetry.IsCode(err, accessDenied) {
			t.Errorf("legion_reader reading events.%s = %v, want ACCESS_DENIED", view, err)
		}
	}
	f := newTimelineFixture(t)
	f.event = 90000
	f.dispatch("", "project.access_changed", "2026-12-16T00:00:00Z", person, map[string]any{"visibility": "public"})
	f.send(store)
	if got, want := store.Query(t, telemetrytest.Reader, public), "3\t4\t2"; got != want {
		t.Errorf("legion_reader reads %q of TL's public views once TL is marked public, want %q: all but TL-21's edge to PV-5", got, want)
	}
}
