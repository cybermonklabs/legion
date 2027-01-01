//go:build testhooks

package delivery

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAMoveToTheParentAndItsMissingIssueDoNotDeadlock moves a fork's row to its parent's repository while the missing
// issue that it names is created. The name stands in the words of the row that stays, whose claims no write has settled
// yet, or in the merge bot's claim alone, which goes along where the parent's repository has no row.
func TestAMoveToTheParentAndItsMissingIssueDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const key, dropped = "GDGT-777", "acme/fork"
	for _, test := range []struct {
		name string
		stay func(t *testing.T, r *lockedRig)
		held string
	}{
		{"the parent's row stays", func(t *testing.T, r *lockedRig) {
			claimMarkExec(t, r.pool, `update pull_request_items set own_inputs = jsonb_build_object(
				'version', $4::integer, 'head_sha', 'old', 'base_ref', 'main', 'head_ref', 'work', 'title', 'the work',
				'inputs', jsonb_build_object('TitleKeys', array[$1::text], 'CommitKeys', '[]'::jsonb, 'CommitTrailerKeys', '[]'::jsonb))
				where repo = $2 and number = $3`, key, gadgetsRepo, lockedPullRequest, attributiontext.Version)
			claimMarkExec(t, r.pool, `insert into pull_request_item_claim_marks (repo, number) values ($1, $2)`, gadgetsRepo, lockedPullRequest)
		}, `select 1 from pull_request_items where repo = 'acme/gadgets' and number = 153 for update`},
		{"the parent has no row", func(t *testing.T, r *lockedRig) {
			claimMarkExec(t, r.pool, `delete from pull_request_heads where repo = $1 and number = $2`, gadgetsRepo, lockedPullRequest)
		}, `select 1 from merge_bot_pull_request_claims where repo = 'acme/fork' and number = 153 for update`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r := newLockedRig(t, lockedState{headStored: true})
			claimMarkExec(t, r.pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, event_at, checked_at)
				select $1, number, head_sha, head_ref, base_ref, state, title, $2, event_at, checked_at
				from pull_request_heads where repo = $3 and number = $4`,
				dropped, firstSourceURL(lockedPullRequest), gadgetsRepo, lockedPullRequest)
			claimMarkExec(t, r.pool, `insert into merge_bot_pull_request_claims (repo, number, head_sha, body_issue_key, head_in_repo)
				select repo, number, head_sha, $1, true from pull_request_heads where repo = $2 and number = $3`, key, dropped, lockedPullRequest)
			test.stay(t, r)
			writes := crossingWriter{"the move to the parent", func(ctx context.Context, pool *store.Pool) error {
				var revision int64
				if err := pool.QueryRow(ctx, `select revision from pull_request_moves_owed where repo = $1 and number = $2`, dropped, lockedPullRequest).Scan(&revision); err != nil {
					return err
				}
				reconcile := &Reconcile{pool: pool, events: events.NewBroker()}
				_, err := reconcile.moveParentRow(ctx, parentRowCandidate{repo: dropped, number: lockedPullRequest, urlRepo: gadgetsRepo, revision: revision})
				return err
			}}
			creates := crossingWriter{"the missing issue", func(ctx context.Context, pool *store.Pool) error {
				_, err := pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
					values ($1, 'GDGT', 777, 'The work', 'todo', '{"kind":"system","id":"test"}', '777')`, key)
				return err
			}}
			if !crossBehindALock(t, r.pool, test.held, writes, creates) {
				t.Fatal("the issue did not wait for the move to the parent")
			}
			var heads []string
			if err := r.pool.QueryRow(r.ctx, `select array_agg(repo) from pull_request_heads where number = $1`, lockedPullRequest).Scan(&heads); err != nil ||
				!slices.Equal(heads, []string{gadgetsRepo}) {
				t.Errorf("the head stands in %q, %v; want %s alone", heads, err, gadgetsRepo)
			}
		})
	}
}
