package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestProbeStoredMergedCreditBeforeItsIdentityRefresh(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state string
		ids   bool
	}{
		{"merged, stored before the deploy without ids", "merged", false},
		{"open, stored before the deploy without ids", "open", false},
		{"control: merged, its ids read", "merged", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 77)
			const number = 771
			seedProjectRepositoryID(t, ctx, pool, deliveryProject, deliveryRepo, 31)
			at := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Second)
			head := PullRequestHead{
				Repo: deliveryRepo, Number: number, HeadSHA: "7171717171717171717171717171717171717171", HeadRef: "topic", BaseRef: "main",
				State: tc.state, IssueKey: &issue, AttributionSource: "title_body", AttributionComplete: true,
				Title: issue + ": the work", URL: "https://github.com/" + deliveryRepo + "/pull/771",
				EventAt: &at, CheckedAt: &at, MergeCommitSHA: "7272727272727272727272727272727272727272", MergedAt: &at,
			}
			if tc.ids {
				head.PullRepositoryID, head.PullRequestID = 31, 771771
			}
			if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_rule = 18 where number = $1`, number); err != nil {
				t.Fatal(err)
			}
			mergedAt := &at
			if tc.state == "open" {
				mergedAt = nil
			}
			if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
				Repo: deliveryRepo, Number: number, Title: issue + ": the work", URL: head.URL, Author: "octocat",
				CreatedAt: &at, MergedAt: mergedAt,
				Attribution: ownHead(deliveryRepo, AttributionInputs{TitleKeys: []string{issue}}),
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `update delivery_pull_requests set issue_key = $2 where number = $1`, number, issue); err != nil {
				t.Fatal(err)
			}
			changed, err := NewAttributor().AttributePullRequests(ctx, pool, events.NewBroker(), AttributionResolveBatch)
			if err != nil {
				t.Fatal(err)
			}
			due, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
			if err != nil {
				t.Fatal(err)
			}
			var moves int
			if err := pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type like '%attribut%'`, issue).Scan(&moves); err != nil {
				t.Fatal(err)
			}
			t.Logf("RESULT changed=%d head credited to %q, delivery row to %q, move events %d, refresh still due %d",
				changed, creditedTo(readHead(t, ctx, pool, deliveryRepo, number).IssueKey), storedIssueKey(t, ctx, pool, deliveryRepo, number), moves, len(due))
		})
	}
}
