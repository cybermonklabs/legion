package delivery

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// TestAPullRequestGoneFromGitHubKeepsTheInputsItHas: the backfill reads again a delivery row whose
// inputs are stored but stale — its trailer keys were never read (#503), or an edit after the
// merge asked for a fresh read (#504). When GitHub answers that the pull request is gone, that
// row is not marked unfetchable: it is complete, the timeline's metrics read it, and nothing clears
// the mark. Nor does it lose the inputs it has, which are all the batch can credit it by. The read
// ends, the row keeps its inputs and its issue, and the backfill does not list it again.
func TestAPullRequestGoneFromGitHubKeepsTheInputsItHas(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	fake := newFakeGitHub(t)
	merged := time.Date(2026, 11, 28, 12, 57, 0, 0, time.UTC)
	for _, number := range []int{503, 504} {
		fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		})
		body := "Dispatch: " + issues.own
		inputs := unrenamed().attributionInputsFrom(attributionFacts{
			Repo: "acme/gadgets", URL: firstSourceURL(number), Title: "feat: the work", Body: body, HeadRef: "topic",
			CommitMessages: []string{"Do the work"},
		})
		if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: "acme/gadgets", Number: number, Title: "feat: the work", URL: firstSourceURL(number), Author: "octocat",
			CreatedAt: &merged, MergedAt: &merged, IssueKey: &issues.own, Attribution: &inputs,
		}); err != nil {
			t.Fatalf("store #%d: %v", number, err)
		}
	}
	if _, err := pool.Exec(ctx, `
		update delivery_pull_requests set attribution_body_trailer_keys = null, attribution_commit_trailer_keys = null
		where repo = 'acme/gadgets' and number = 503`); err != nil {
		t.Fatalf("store #503 as a row with no trailer keys: %v", err)
	}
	if err := ForgetAttributionInputs(ctx, pool, "acme/gadgets", 504); err != nil {
		t.Fatalf("forget #504's inputs, as an edit after the merge does: %v", err)
	}

	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), unrenamed())
	if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
		t.Fatalf("read the unread attribution inputs: %v", err)
	}
	for _, number := range []int{503, 504} {
		var unfetchable, hasInputs bool
		var issue *string
		if err := pool.QueryRow(ctx, `
			select unfetchable_at is not null, attribution_title_keys is not null and attribution_body_trailer_keys is not null, issue_key
			from delivery_pull_requests where repo = 'acme/gadgets' and number = $1`, number).Scan(&unfetchable, &hasInputs, &issue); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		if unfetchable || !hasInputs || creditedTo(issue) != issues.own {
			t.Errorf("after GitHub answered #%d gone: unfetchable %v, inputs stored %v, credited to %q; want not unfetchable, its inputs kept, and %s kept",
				number, unfetchable, hasInputs, creditedTo(issue), issues.own)
		}
	}
	listed, err := ListUnreadAttributionPullRequests(ctx, pool, attributionBackfillRows)
	if err != nil {
		t.Fatalf("list the unread rows: %v", err)
	}
	if len(listed) != 0 {
		t.Errorf("the backfill still lists %d rows after GitHub answered both gone, want none: a gone pull request is read once", len(listed))
	}
}
