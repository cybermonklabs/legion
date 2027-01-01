//go:build testhooks

package delivery

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAHeadLocksEveryMissingSourceBeforeItsFirstWrite(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"new_words", "stored_claim", "stored_delivery_other_spelling"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			r := newLockedRig(t, lockedState{headStored: true})
			const key = "GDGT-777"
			head := unattributedHead(gadgetsRepo, lockedPullRequest)
			at := formerHeadsAt(100)
			head.EventAt, head.CheckedAt = &at, &at
			switch source {
			case "new_words":
				head.itemEvidence = &itemHeadEvidence{
					check:       headAttributionCheck{facts: attributionFacts{Repo: gadgetsRepo}},
					inputs:      AttributionInputs{BodyTrailerKeys: []string{key}, HeadRepo: new(gadgetsRepo)},
					commitsRead: true, whole: true,
				}
			case "stored_claim":
				claimMarkExec(t, r.pool, `insert into merge_bot_pull_request_claims (repo, number, head_sha, body_issue_key, head_in_repo)
					select repo, number, head_sha, $1, true from pull_request_heads where number = $2`, key, lockedPullRequest)
			case "stored_delivery_other_spelling":
				claimMarkExec(t, r.pool, `insert into delivery_pull_requests (repo, number, title, url, author, merged_at,
					attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
					attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
					values ('Acme/Gadgets.git', $1, 'the work', $2, 'octocat', now(), '{}', '{}', '{}', '{}', array[$3::text], '{}', '{}', $4)`,
					lockedPullRequest, firstSourceURL(lockedPullRequest), key, gadgetsRepo)
			}
			var remembered bool
			if err := r.pool.QueryRow(r.ctx, `select exists (select from pull_request_items where number = $1 and $2 = any(unfound_issue_keys))`,
				lockedPullRequest, key).Scan(&remembered); err != nil || remembered {
				t.Fatalf("item already remembers the source: %t, %v", remembered, err)
			}
			holder, err := r.pool.Begin(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(r.ctx, fmt.Sprintf(`select pg_advisory_xact_lock(%d, %s)`, store.ValueLockNamespace,
				store.ValueLockKey("issues", "$1::text")), key); err != nil {
				t.Fatal(err)
			}
			hold := &statementHold{}
			writer, writerPID := crossingPool(t, r.pool, hold, leavesTheCycle)
			reached, release := hold.arm(statementWith("with written as (insert into pull_request_heads"))
			defer release()
			done := make(chan error, 1)
			go func() { done <- UpsertPullRequestHead(r.ctx, writer, nil, head) }()
			blocked := testwait.UntilBeforeAnswer(t, "the head to lock its source or reach its first write", "the head", done, func() (bool, bool) {
				select {
				case <-reached:
					return false, true
				default:
				}
				var waiting bool
				err := r.pool.QueryRow(r.ctx, `select $1::integer = any(pg_blocking_pids($2::integer))`,
					int(storetest.ConnOf(holder).PgConn().PID()), writerPID).Scan(&waiting)
				if err != nil {
					t.Fatal(err)
				}
				return waiting, waiting
			})
			if !blocked {
				t.Error("the head reached its first write before locking the missing source")
			}
			if err := holder.Rollback(r.ctx); err != nil {
				t.Fatal(err)
			}
			release()
			if err := testwait.Receive(t, "the head after its source is released", done); err != nil {
				t.Fatal(err)
			}
		})
	}
}
