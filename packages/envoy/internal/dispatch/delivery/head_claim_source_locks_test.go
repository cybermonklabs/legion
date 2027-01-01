//go:build testhooks

package delivery

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAHeadAndTheIssueItsStoredClaimNamesDoNotDeadlock(t *testing.T) {
	t.Parallel()
	for _, missingItem := range []bool{false, true} {
		t.Run(map[bool]string{false: "item_without_key", true: "no_item"}[missingItem], func(t *testing.T) {
			t.Parallel()
			r := newLockedRig(t, lockedState{headStored: true})
			const key = "GDGT-777"
			claimMarkExec(t, r.pool, `insert into merge_bot_pull_request_claims (repo, number, head_sha, body_issue_key, head_in_repo)
				select repo, number, head_sha, $1, true from pull_request_heads where number = $2`, key, lockedPullRequest)
			if missingItem {
				claimMarkExec(t, r.pool, `delete from pull_request_items where repo = $1 and number = $2`, gadgetsRepo, lockedPullRequest)
			}
			var already bool
			if err := r.pool.QueryRow(r.ctx, `select exists (select from pull_request_items where number = $1 and $2 = any(unfound_issue_keys))`, lockedPullRequest, key).Scan(&already); err != nil || already {
				t.Fatalf("item already stores the missing key: %t, %v", already, err)
			}
			head := unattributedHead(gadgetsRepo, lockedPullRequest)
			at := formerHeadsAt(100)
			head.EventAt, head.CheckedAt = &at, &at
			head.windowClaimKey, head.windowClaimRead, head.windowClaimInRepo = key, true, true
			head.itemEvidence = &itemHeadEvidence{
				check:  headAttributionCheck{facts: attributionFacts{Repo: gadgetsRepo}},
				inputs: AttributionInputs{BodyTrailerKeys: []string{key}, HeadRepo: new(gadgetsRepo)}, commitsRead: true, whole: true,
			}
			writesHead := crossingWriter{"the head and its read words", func(ctx context.Context, pool *store.Pool) error {
				return UpsertPullRequestHead(ctx, pool, nil, head)
			}}
			createsIssue := crossingWriter{"the issue its claim already names", func(ctx context.Context, pool *store.Pool) error {
				_, err := pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
					values ($1, 'GDGT', 777, 'The work', 'todo', '{"kind":"system","id":"test"}', '777')`, key)
				return err
			}}
			runCrossing(t, r.pool, writesHead, statementWith("set own_inputs = $4::jsonb"), createsIssue)
		})
	}
}
