package telemetry_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// Each pull request Dispatch credits to an issue is one of the issue's pull requests, whether or not
// the store holds a GitHub delivery of it (INFRA-979 R62). TL-7 has three credits: acme/widgets#7,
// opened and merged, and acme/widgets#9 and acme/secret#3, of which the store holds no delivery.
// events.issue_pull_requests gives all three, #9 and #3 with GitHub's fields empty: no time, no
// wait, no queue removal and no queue stay. legion_reader, once TL is public and a snapshot names
// acme/secret as private PV's, reads #7 and #9 and not #3 from TL-7's stored row. The control is
// the view made again with the INNER JOIN it had, which drops #9 and #3.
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
