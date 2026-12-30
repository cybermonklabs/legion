package delivery

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestProbeRefreshAndProjectIDOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state          string
		timeline, idRecorded bool
	}{
		{"A merged, on the timeline, id recorded first", "merged", true, true},
		{"B merged, on the timeline, refreshed before the id", "merged", true, false},
		{"C merged, not on the timeline, refreshed before the id", "merged", false, false},
		{"D open, not on the timeline, refreshed before the id", "open", false, false},
		{"E control: merged, not on the timeline, id recorded first", "merged", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 78)
			const number = 772
			seedProjectRepositoryID(t, ctx, pool, deliveryProject, deliveryRepo, map[bool]int64{true: 31}[tc.idRecorded])
			at := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Second)
			head := PullRequestHead{
				Repo: deliveryRepo, Number: number, HeadSHA: "7171717171717171717171717171717171717171", HeadRef: "topic", BaseRef: "main",
				State: tc.state, IssueKey: &issue, AttributionSource: "title_body", AttributionComplete: true,
				Title: issue + ": the work", URL: "https://github.com/" + deliveryRepo + "/pull/772",
				EventAt: &at, CheckedAt: &at,
			}
			var mergedAt *time.Time
			pull := map[string]any{
				"id": 772772, "number": number, "title": issue + ": the work", "html_url": head.URL, "state": "open", "merged": false,
				"user": map[string]any{"login": "octocat"}, "created_at": at.Format(time.RFC3339), "updated_at": at.Format(time.RFC3339),
				"head": map[string]any{"ref": "topic", "sha": head.HeadSHA, "repo": map[string]any{"id": 31, "full_name": deliveryRepo}},
				"base": map[string]any{"ref": "main", "sha": "7373737373737373737373737373737373737373", "repo": map[string]any{"id": 31, "full_name": deliveryRepo}},
			}
			if tc.state == "merged" {
				mergedAt = &at
				head.MergeCommitSHA, head.MergedAt = "7272727272727272727272727272727272727272", &at
				pull["state"], pull["merged"], pull["merged_at"], pull["merge_commit_sha"] = "closed", true, at.Format(time.RFC3339), head.MergeCommitSHA
			}
			if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_rule = 18 where number = $1`, number); err != nil {
				t.Fatal(err)
			}
			if tc.timeline {
				if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
					Repo: deliveryRepo, Number: number, Title: issue + ": the work", URL: head.URL, Author: "octocat",
					CreatedAt: &at, MergedAt: mergedAt, Attribution: ownHead(deliveryRepo, AttributionInputs{TitleKeys: []string{issue}}),
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `update delivery_pull_requests set issue_key = $2 where number = $1`, number, issue); err != nil {
					t.Fatal(err)
				}
			}
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/pulls/772", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, pull) })
			fake.handle("GET /repos/acme/widgets/pulls/772/commits", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{map[string]any{"sha": head.HeadSHA, "commit": map[string]any{"message": "the work"}}})
			})
			attributor := NewAttributor()
			look := func(when string) {
				due, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("RESULT %-52s %-34s credited to %q, refresh due %d", tc.name, when, creditedTo(readHead(t, ctx, pool, deliveryRepo, number).IssueKey), len(due))
			}
			look("0 before the deploy")
			storedPass(t, ctx, pool, attributor)
			look("1 after one stored pass")
			if err := attributor.RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, nil, deliveryRepo, number, time.Now()); err != nil {
				t.Fatal(err)
			}
			look("2 after its GitHub refresh")
			seedProjectRepositoryID(t, ctx, pool, deliveryProject, deliveryRepo, 31)
			storedPass(t, ctx, pool, attributor)
			look("3 id recorded, one stored pass more")
		})
	}
}

func storedPass(t *testing.T, ctx context.Context, pool *store.Pool, attributor *Attributor) {
	t.Helper()
	if _, err := attributor.AttributePullRequests(ctx, pool, events.NewBroker(), AttributionResolveBatch); err != nil {
		t.Fatal(err)
	}
}
