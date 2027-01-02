package mergewindow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestThePassLocksThePullRequestsOfItsLendingBeforeItsRows: a pass that stores the stack lending holds the lending and
// then stores an event about its pull requests. It waits for their items before it holds a row.
func TestThePassLocksThePullRequestsOfItsLendingBeforeItsRows(t *testing.T) {
	t.Parallel()
	const repo = "o/r"
	at := time.Unix(1_700_000_000, 0).UTC()
	lending := []deliveryrank.StackLending{{
		Issue: "HUB-1", PullRequest: deliveryrank.PullRequestRef{Repository: repo, Number: 1},
		Lender: "HUB-2", LenderPullRequest: deliveryrank.PullRequestRef{Repository: repo, Number: 2},
		Stack: deliveryrank.StackRef{Number: 9, Trunk: "main"},
	}}
	for _, item := range []string{"stored", "not stored"} {
		t.Run("item "+item, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			if _, err := pool.Exec(t.Context(), `insert into merge_window_stack_lending
				(repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
				values ($1, 1, 'HUB-1', 2, 'HUB-2', 9, 'main', $2)`, repo, at); err != nil {
				t.Fatalf("store the lending of the pass before: %v", err)
			}
			if item == "stored" {
				if _, err := pool.Exec(t.Context(), `insert into pull_request_items (repo, number) values ($1, 1) on conflict do nothing`, repo); err != nil {
					t.Fatalf("store the item: %v", err)
				}
			}
			storetest.RequireItemLockedFirst(t, pool, repo, 1, `select 1 from merge_window_stack_lending where repo = 'o/r' for update`, func(ctx context.Context) error {
				return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					_, err := storeStackLending(ctx, tx, events.NewBroker(), repo, lending, at, true)
					return err
				})
			})
		})
	}
}
