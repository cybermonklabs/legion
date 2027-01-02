//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

type issuePullReviewWait struct {
	Reviewer *string   `json:"reviewer"`
	Since    time.Time `json:"since"`
}

type issuePullUnknown struct {
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

type issuePullState struct {
	Repo              string               `json:"repo"`
	Number            int                  `json:"number"`
	State             string               `json:"state"`
	Title             *string              `json:"title"`
	URL               string               `json:"url"`
	MergedAt          *time.Time           `json:"merged_at"`
	ClosedAt          *time.Time           `json:"closed_at"`
	Approved          *bool                `json:"approved"`
	ReviewWait        *issuePullReviewWait `json:"review_wait"`
	ReviewWaitUnknown *issuePullUnknown    `json:"review_wait_unknown"`
}

var issuePullStateFields = []string{"title", "url", "merged_at", "closed_at", "approved", "review_wait", "review_wait_unknown"}

func readIssuePullStates(t *testing.T, handler http.Handler, issue, login string) []issuePullState {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/pull-requests", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("%s reads the pull requests of %s: %d %s", login, issue, response.Code, response.Body.String())
	}
	raw := apitest.DecodeBody[struct {
		Items []map[string]any `json:"items"`
	}](t, response)
	for _, item := range raw.Items {
		for _, field := range issuePullStateFields {
			if _, held := item[field]; !held {
				t.Fatalf("the item %v has no field %s, want it present, null where it is not known", item, field)
			}
		}
		if wait, held := item["review_wait"].(map[string]any); held {
			if reviewer, named := wait["reviewer"]; !named || reviewer != nil {
				t.Fatalf("the review wait %v names reviewer %v, want reviewer null, since no record names a requested reviewer", wait, reviewer)
			}
		}
	}
	return apitest.DecodeBody[struct {
		Items []issuePullState `json:"items"`
	}](t, response).Items
}

// TestIssuePullRequestsV2GiveTitleLinkEndsApprovalAndReviewWait reads, for each pull request credited to an
// issue, its title, its link, when it merged and closed, whether it is approved at its head, and its wait on
// review, as the Activity page decides that wait: from when its head commit was pushed while nothing else
// holds it, null while a draft, an approval or a change request holds it, and not known where no push dates
// its head, where the merge window does not read its repository, or where a review was replaced. A title that
// names an issue of a project the reader does not see is null to that reader alone.
func TestIssuePullRequestsV2GiveTitleLinkEndsApprovalAndReviewWait(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, database, "alice", "bob")
	hidden := testserver.CreateTestIssue(t, handler, "PRIV", "An issue of a private project")
	apitest.SeedExec(t, database, "the private project", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	issue := testserver.CreateTestIssue(t, handler, "PULL", "Work with pull requests in every state")

	const repo, unread = "acme/widgets", "acme/elsewhere"
	head := func(number int) string { return fmt.Sprintf("%040d", number) }
	pushed := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	reviewed := pushed.Add(time.Hour)
	merged := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	closed := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)
	later := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	apitest.SeedExec(t, database, "the merge window's read of "+repo, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, repo, head(0))
	for _, pull := range []struct {
		repo, state, title, url string
		number                  int
		before                  bool
		merged, closed          *time.Time
	}{
		{repo: repo, number: 1, state: "open", title: "Widen the reader", url: "https://github.com/Acme/Widgets/pull/1", before: true},
		{repo: repo, number: 2, state: "open", title: "An approved change", before: true},
		{repo: repo, number: 3, state: "open", title: "A draft", before: true},
		{repo: repo, number: 4, state: "open", title: "Changes requested", before: true},
		{repo: repo, number: 5, state: "merged", title: "A merged change", before: true, merged: &merged},
		{repo: repo, number: 6, state: "closed", title: "A closed change", before: true, closed: &closed},
		{repo: repo, number: 7, state: "open"},
		{repo: unread, number: 8, state: "open", title: "A repository the window does not read", before: true},
		{repo: repo, number: 9, state: "open", title: "Share the parser with " + hidden, before: true},
		{repo: repo, number: 10, state: "open", title: "A review after the read", before: true},
	} {
		var before *string
		if pull.before {
			former := head(100 + pull.number)
			before = &former
		}
		apitest.SeedExec(t, database, "the pull request #"+fmt.Sprint(pull.number), `
			insert into pull_request_heads (repo, number, head_sha, head_before_sha, head_ref, base_ref, state, issue_key,
				title, url, event_at, checked_at, merged_at, closed_at)
			values ($1, $2, $3, $4, 'legion/work', 'main', $5, $6, $7, $8, $9, $9, $10, $11)`,
			pull.repo, pull.number, head(pull.number), before, pull.state, issue, pull.title, pull.url, pushed,
			pull.merged, pull.closed)
		if before != nil {
			apitest.SeedExec(t, database, "the push that brought the head of #"+fmt.Sprint(pull.number), `
				insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, $4)`,
				pull.repo, pull.number, *before, pushed)
		}
	}
	review := func(number int, reviewer, state string, at time.Time) {
		t.Helper()
		apitest.SeedExec(t, database, reviewer+"'s review of #"+fmt.Sprint(number), `
			insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
			values ($1, $2, $3, $4, $5, $6, $7)`, repo, number, reviewer, 1000*number+len(reviewer), state, head(number), at)
	}
	review(2, "alice", "APPROVED", reviewed)
	review(4, "alice", "APPROVED", reviewed)
	review(4, "bob", "CHANGES_REQUESTED", reviewed.Add(time.Minute))
	review(10, "alice", "APPROVED", later)
	apitest.SeedExec(t, database, "#3 turned into a draft", `
		insert into merge_window_events (repo, number, head, kind, source, source_id, event_at)
		values ($1, 3, $2, 'convert_to_draft', 'github', 'draft-3', $3)`, repo, head(3), pushed)

	yes, no := true, false
	title := func(words string) *string { return &words }
	link := func(repo string, number int) string {
		return fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	}
	waits := &issuePullReviewWait{Since: pushed}
	notConfigured := &issuePullUnknown{Reason: "not_configured"}
	notRecorded := &issuePullUnknown{Reason: "not_recorded"}
	want := []issuePullState{
		{Repo: unread, Number: 8, State: "open", Title: title("A repository the window does not read"), URL: link(unread, 8),
			ReviewWaitUnknown: notConfigured},
		{Repo: repo, Number: 1, State: "open", Title: title("Widen the reader"), URL: "https://github.com/Acme/Widgets/pull/1",
			Approved: &no, ReviewWait: waits},
		{Repo: repo, Number: 2, State: "open", Title: title("An approved change"), URL: link(repo, 2), Approved: &yes},
		{Repo: repo, Number: 3, State: "open", Title: title("A draft"), URL: link(repo, 3), Approved: &no},
		{Repo: repo, Number: 4, State: "open", Title: title("Changes requested"), URL: link(repo, 4), Approved: &no},
		{Repo: repo, Number: 5, State: "merged", Title: title("A merged change"), URL: link(repo, 5), MergedAt: &merged,
			ClosedAt: &merged, Approved: &no},
		{Repo: repo, Number: 6, State: "closed", Title: title("A closed change"), URL: link(repo, 6), ClosedAt: &closed,
			Approved: &no},
		{Repo: repo, Number: 7, State: "open", URL: link(repo, 7), Approved: &no, ReviewWaitUnknown: notRecorded},
		{Repo: repo, Number: 9, State: "open", Title: title("Share the parser with " + hidden), URL: link(repo, 9),
			Approved: &no, ReviewWait: waits},
		{Repo: repo, Number: 10, State: "open", Title: title("A review after the read"), URL: link(repo, 10),
			ReviewWaitUnknown: notRecorded},
	}
	requireIssuePullStates(t, "alice", readIssuePullStates(t, handler, issue, "alice"), want)

	outside := slices.Clone(want)
	outside[8].Title = nil
	requireIssuePullStates(t, "bob, who does not see "+hidden, readIssuePullStates(t, handler, issue, "bob"), outside)
}

func requireIssuePullStates(t *testing.T, reader string, got, want []issuePullState) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s reads %d pull requests, want %d: %+v", reader, len(got), len(want), got)
	}
	for i := range want {
		held := got[i]
		if held.ReviewWaitUnknown != nil {
			if held.ReviewWaitUnknown.Detail == "" {
				t.Errorf("%s reads #%d with review_wait_unknown %+v, want a detail", reader, held.Number, held.ReviewWaitUnknown)
			}
			held.ReviewWaitUnknown = &issuePullUnknown{Reason: held.ReviewWaitUnknown.Reason}
		}
		if !reflect.DeepEqual(held, want[i]) {
			t.Errorf("%s reads\n%s\nwant\n%s", reader, describeIssuePull(held), describeIssuePull(want[i]))
		}
	}
}

func describeIssuePull(pull issuePullState) string {
	text := func(value *string) string {
		if value == nil {
			return "null"
		}
		return fmt.Sprintf("%q", *value)
	}
	moment := func(value *time.Time) string {
		if value == nil {
			return "null"
		}
		return value.UTC().Format(time.RFC3339)
	}
	approved := "null"
	if pull.Approved != nil {
		approved = fmt.Sprint(*pull.Approved)
	}
	wait, unknown := "null", "null"
	if pull.ReviewWait != nil {
		wait = fmt.Sprintf("{reviewer %s, since %s}", text(pull.ReviewWait.Reviewer), pull.ReviewWait.Since.UTC().Format(time.RFC3339))
	}
	if pull.ReviewWaitUnknown != nil {
		unknown = pull.ReviewWaitUnknown.Reason
	}
	return fmt.Sprintf("%s#%d %s title=%s url=%s merged_at=%s closed_at=%s approved=%s review_wait=%s review_wait_unknown=%s",
		pull.Repo, pull.Number, pull.State, text(pull.Title), pull.URL, moment(pull.MergedAt), moment(pull.ClosedAt),
		approved, wait, unknown)
}
