package telemetry_test

import (
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const repositoryIDsMigration = "20261228114538_pull_request_repository_ids.up.sql"

const repositoryCollisions = "SELECT repository, number, arraySort(groupUniqArray(repository_id)) AS repository_ids\n" +
	"FROM events.pull_request_deliveries\n" +
	"WHERE repository_id != 0\n" +
	"GROUP BY repository, number\n" +
	"HAVING length(repository_ids) >= 2\n" +
	"ORDER BY repository, number"

func TestAnIssuesPullRequestsKeepEveryCreditedPullRequest(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-14T" + hm + ":00Z" }
	credit := func(when, repo string, number int) {
		t.Helper()
		f.dispatch("TL-7", "issue.pull_request_attribution_changed", when, daemon, map[string]any{"repo": repo, "number": number, "from": "", "to": "TL-7"})
	}
	f.issue("TL-7", "issue.created", d("10:00"), d("10:00"), "todo", []string{"type:spec-change"}, []string{}, "ann@example.com")
	f.pullRequest(7, "opened", d("10:05"), d("10:05"), nil, false)
	credit(d("10:06"), "acme/widgets", 7)
	credit(d("10:07"), "acme/widgets", 9)
	credit(d("10:08"), "Acme/Secret", 3)
	f.pullRequest(7, "closed", d("10:30"), d("10:30"), nil, true)
	f.send(store)
	refreshTimeline(t, store)

	const pulls = "SELECT repo, number, formatDateTime(opened_at, '%H:%i'), reviewed_at, approved_at, queued_at, formatDateTime(merged_at, '%H:%i'), " +
		"closed_at, code_owner_wait_s, queue_wait_s, awaiting_approval_since, in_queue_since, queue_removals, queue_stays " +
		"FROM events.issue_pull_requests WHERE project = 'TL' AND issue_key = 'TL-7' ORDER BY repo, number"
	none := strings.Repeat("\\N\t", 10)
	want := strings.Join([]string{
		"acme/secret\t3\t" + none + "0\t[]",
		"acme/widgets\t7\t10:05\t\\N\t\\N\t\\N\t10:30\t\\N\t\\N\t\\N\t\\N\t\\N\t0\t[]",
		"acme/widgets\t9\t" + none + "0\t[]",
	}, "\n")
	if got := timelineRows(t, store, pulls); got != want {
		t.Errorf("events.issue_pull_requests of TL-7:\n got %q\nwant %q", got, want)
	}

	f.event = 90000
	f.dispatch("", "project.access_changed", d("11:00"), person, map[string]any{"visibility": "public"})
	f.send(store)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "TL", EventID: 90001, Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}},
		{Project: "PV", EventID: 90001, Visibility: "private", Repositories: []string{"acme/secret"}},
	}); err != nil {
		t.Fatal(err)
	}
	const public = "SELECT repo, number FROM events.issue_pull_requests_public WHERE project = 'TL' AND issue_key = 'TL-7' ORDER BY repo, number"
	if got, want := store.Query(t, telemetrytest.Reader, public), "acme/widgets\t7\nacme/widgets\t9"; got != want {
		t.Errorf("legion_reader reads TL-7's pull requests %q, want #7 and #9 and not private acme/secret's #3", got)
	}

	restore := changedView(t, store, "issue_pull_requests", "RIGHT JOIN events.pull_request_credits", "INNER JOIN events.pull_request_credits")
	if got := timelineRows(t, store, pulls); got == want || strings.Contains(got, "acme/widgets\t9\t") {
		t.Errorf("control: events.issue_pull_requests with the INNER JOIN still gives TL-7's #9: %q", got)
	}
	restore()
	if got := timelineRows(t, store, pulls); got != want {
		t.Errorf("events.issue_pull_requests of TL-7 once restored:\n got %q\nwant %q", got, want)
	}
}

func TestTwoRepositoriesOfOneNameAreTwoPullRequests(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-14T" + hm + ":00Z" }
	repository := func(id int, node string) map[string]any {
		return map[string]any{"repository": map[string]any{"full_name": "acme/widgets", "id": id, "node_id": node}}
	}
	credit := func(issue, when string, number int, repositoryID int) {
		t.Helper()
		payload := map[string]any{"repo": "acme/widgets", "number": number, "from": nil, "to": issue}
		if repositoryID != 0 {
			payload["repository_id"] = repositoryID
		}
		f.dispatch(issue, "issue.pull_request_attribution_changed", when, daemon, payload)
	}
	f.issue("TL-7", "issue.created", d("09:00"), d("09:00"), "todo", []string{"type:spec-change"}, []string{}, "ann@example.com")
	f.issue("TL-8", "issue.created", d("09:00"), d("09:00"), "todo", []string{"type:spec-change"}, []string{}, "ann@example.com")
	f.pullRequest(5, "opened", d("10:05"), d("10:05"), repository(101, "R_first"), false)
	credit("TL-7", d("10:06"), 5, 101)
	f.pullRequest(9, "opened", d("10:15"), d("10:15"), nil, false)
	credit("TL-7", d("10:16"), 9, 0)
	f.send(store)
	reference, err := os.ReadFile("REFERENCE.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(reference), "```sql\n"+repositoryCollisions+"\n```") {
		t.Fatalf("REFERENCE.md gives no query of the pull requests one name and number hold under two repository ids as this test reads it:\n%s", repositoryCollisions)
	}
	if got := store.Query(t, telemetrytest.DispatchReader, repositoryCollisions); got != "" {
		t.Errorf("control: before a second repository's delivery of acme/widgets#5 the collisions are %q, want none", got)
	}
	f.publish = nil
	f.pullRequest(5, "opened", d("11:05"), d("11:05"), repository(202, "R_second"), false)
	credit("TL-8", d("11:06"), 5, 202)
	f.send(store)
	if got, want := store.Query(t, telemetrytest.DispatchReader, repositoryCollisions), "acme/widgets\t5\t[101,202]"; got != want {
		t.Errorf("the pull requests one name and number hold under two repository ids:\n got %q\nwant %q", got, want)
	}

	const credits = "SELECT issue_key, repo, number, repository_id FROM events.pull_request_credits WHERE project = 'TL' ORDER BY number, repository_id"
	if got, want := timelineRows(t, store, credits), "TL-7\tacme/widgets\t5\t101\nTL-8\tacme/widgets\t5\t202\nTL-7\tacme/widgets\t9\t0"; got != want {
		t.Errorf("events.pull_request_credits:\n got %q\nwant %q", got, want)
	}
	const pulls = "SELECT issue_key, repo, number, formatDateTime(opened_at, '%H:%i') FROM events.issue_pull_requests " +
		"WHERE project = 'TL' AND issue_key IN ('TL-7', 'TL-8') ORDER BY issue_key, number"
	want := "TL-7\tacme/widgets\t5\t10:05\nTL-7\tacme/widgets\t9\t10:15\nTL-8\tacme/widgets\t5\t11:05"
	if got := timelineRows(t, store, pulls); got != want {
		t.Errorf("events.issue_pull_requests of TL-7 and TL-8:\n got %q\nwant %q", got, want)
	}
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "TL", EventID: 90001, Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}},
	}); err != nil {
		t.Fatal(err)
	}
	audiences := []struct {
		login telemetry.Login
		view  string
	}{{telemetrytest.DispatchReader, "issue_events"}, {telemetrytest.Reader, "issue_events_public"}}
	const github = "SELECT issue_key, formatDateTime(at, '%H:%i'), detail FROM events."
	const ofBoth = " WHERE project = 'TL' AND issue_key IN ('TL-7', 'TL-8') AND source = 'github' ORDER BY issue_key, at"
	wantEvents := "TL-7\t10:05\tacme/widgets#5 open\nTL-7\t10:15\tacme/widgets#9 open\nTL-8\t11:05\tacme/widgets#5 open"
	requireEventsApart := func(when string) {
		t.Helper()
		for _, audience := range audiences {
			if got := store.Query(t, audience.login, github+audience.view+ofBoth); got != wantEvents {
				t.Errorf("%s, %s reads the GitHub events of TL-7 and TL-8 in events.%s:\n got %q\nwant %q", when, audience.login.User, audience.view, got, wantEvents)
			}
		}
	}
	requireEventsApart("with both repositories' deliveries stored")
	const ids = "SELECT repository, number, repository_id FROM events.pull_request_deliveries GROUP BY repository, number, repository_id " +
		"ORDER BY number, repository_id"
	if got, want := store.Query(t, telemetrytest.Schema, ids), "acme/widgets\t5\t101\nacme/widgets\t5\t202\nacme/widgets\t9\t0"; got != want {
		t.Errorf("events.pull_request_deliveries' keys:\n got %q\nwant %q", got, want)
	}
	plan := store.Query(t, telemetrytest.Admin, "EXPLAIN projections = 1 SELECT repo, number, issue_key FROM events.pull_request_credits "+
		"WHERE (repo, number) IN (('acme/widgets', 5))")
	if !strings.Contains(plan, "ReadFromMergeTree (events.pull_request_credit_events)") ||
		!strings.Contains(plan, "Prewhere filter column:  tuple(repo, number) IN") || !strings.Contains(plan, "Projection by_pull_request is usable") {
		t.Errorf("a read of events.pull_request_credits by pull request reads events.pull_request_credit_events without its filter, "+
			"or without the projection by_pull_request usable:\n%s", plan)
	}

	text, err := telemetry.SchemaFiles.ReadFile("schema/" + repositoryIDsMigration)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := telemetry.Statements(string(text))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range statements {
		if err := store.Client(telemetrytest.Schema).Exec(t.Context(), statement); err != nil {
			t.Fatalf("the migration's statement again over what it made: %v\n%s", err, statement)
		}
	}
	if got := timelineRows(t, store, pulls); got != want {
		t.Errorf("events.issue_pull_requests after the migration ran again:\n got %q\nwant %q", got, want)
	}
	requireEventsApart("after the migration ran again")
	if got, want := store.Query(t, telemetrytest.Schema, ids), "acme/widgets\t5\t101\nacme/widgets\t5\t202\nacme/widgets\t9\t0"; got != want {
		t.Errorf("events.pull_request_deliveries' keys after the migration ran again:\n got %q\nwant %q", got, want)
	}

	restore := changedView(t, store, "issue_pull_requests", "groupUniqArrayMergeIf(d.deliveries,\n            c.repository_id = 0 OR d.repository_id = 0 OR d.repository_id = c.repository_id)",
		"groupUniqArrayMerge(d.deliveries)")
	if got := timelineRows(t, store, pulls); got == want || !strings.Contains(got, "TL-8\tacme/widgets\t5\t10:05") {
		t.Errorf("control: events.issue_pull_requests that takes every delivery of the name still reads TL-8's #5 apart: %q", got)
	}
	restore()
	if got := timelineRows(t, store, pulls); got != want {
		t.Errorf("events.issue_pull_requests once restored:\n got %q\nwant %q", got, want)
	}

	restore = changedView(t, store, "issue_events", "groupUniqArrayMergeIf(d.deliveries, c.repository_id = 0 OR d.repository_id = 0 OR d.repository_id = c.repository_id)",
		"groupUniqArrayMerge(d.deliveries)")
	for _, audience := range audiences {
		if got := store.Query(t, audience.login, github+audience.view+ofBoth); !strings.Contains(got, "TL-8\t10:05\tacme/widgets#5 open") {
			t.Errorf("control: events.%s over a helper that takes every delivery of the name still reads TL-8's #5 apart: %q", audience.view, got)
		}
	}
	restore()
	requireEventsApart("once events.issue_events_by_audience is restored")
}
