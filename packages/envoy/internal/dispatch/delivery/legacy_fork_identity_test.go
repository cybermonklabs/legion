package delivery

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestAForkHeldPullRequestIsIdentifiedByItsForkAndItsHeadCommit(t *testing.T) {
	t.Parallel()
	const number = 2434
	head, another, fork := fmt.Sprintf("%040x", number), fmt.Sprintf("%040x", number+1), testRepositoryID(forkRepo)
	for _, row := range []struct{ name, repo, readVia string }{
		{"stored under the fork", forkRepo, ""},
		{"stored under the parent", parentRepo, forkRepo},
	} {
		for _, tc := range []struct {
			name       string
			answeredID int64
			storedHead string
			want       bool
			delivery   bool
		}{
			{name: "the recorded fork and the stored head commit", answeredID: fork, storedHead: head, want: true},
			{name: "the recorded fork and another head commit", answeredID: fork, storedHead: another},
			{name: "another fork and the stored head commit", answeredID: fork + 1, storedHead: head},
			{name: "the fork has its own delivery with the same number", answeredID: fork, storedHead: head, want: true, delivery: true},
		} {
			t.Run(row.name+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				seedHeadIssue(t, ctx, pool, 8)
				opened := time.Now().Add(-time.Hour)
				if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
					Repo: row.repo, Number: number, HeadSHA: tc.storedHead, HeadRef: "topic", BaseRef: "main", State: "open",
					AttributionSource: string(sourceNone), URL: parentURL(number), ReadVia: row.readVia, EventAt: &opened,
				}); err != nil {
					t.Fatalf("store (%s, %d) with no ids: %v", row.repo, number, err)
				}
				if tc.delivery {
					if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
						Repo: forkRepo, Number: number, Title: "the fork's own work", URL: fmt.Sprintf("https://github.com/%s/pull/%d", forkRepo, number),
						Author: "octocat", CreatedAt: &opened, MergedAt: &opened, MergeCommitSHA: &another,
					}); err != nil {
						t.Fatalf("store the fork's own delivery #%d: %v", number, err)
					}
				}
				pull := parentPullJSON(number, "the work", "topic", head, "closed")
				pull["base"].(map[string]any)["repo"] = repositoryJSON("upstream/renamed", testRepositoryID(parentRepo))
				pull["head"].(map[string]any)["repo"] = repositoryJSON(forkRepo, tc.answeredID)
				encoded, err := json.Marshal(pull)
				if err != nil {
					t.Fatal(err)
				}
				var payload pullRequestPayload
				if err := json.Unmarshal(encoded, &payload); err != nil {
					t.Fatal(err)
				}
				if got, err := identifiesPullRequest(ctx, pool, forkRepo, row.repo, number, payload); err != nil || got != tc.want {
					t.Errorf("identified = %t, %v; want %t", got, err, tc.want)
				}
			})
		}
	}
}
