package mergewindow

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheWindowLocksItsPullRequestsBeforeItsRows: a decision that journals the end of a peer read holds the
// undecided events of its pull request, and a pass that stores the stack lending holds the lending before it. Both
// then store a new row about the pull request, and both wait for its item before they hold a row.
func TestTheWindowLocksItsPullRequestsBeforeItsRows(t *testing.T) {
	t.Parallel()
	const repo = "o/r"
	at := time.Unix(1_700_000_000, 0).UTC()
	for name, tc := range map[string]struct {
		wants   string
		prepare func(t *testing.T, pool *store.Pool) func(ctx context.Context) error
	}{
		"a decision": {wants: `select 1 from merge_window_events where repo = 'o/r' for update`, prepare: func(t *testing.T, pool *store.Pool) func(ctx context.Context) error {
			decide := func(ctx context.Context, input string, d decision, ids []int64, judgement int64) error {
				lease, err := pool.Acquire(ctx)
				if err != nil {
					return err
				}
				defer lease.Release()
				return (&Evaluator{}).decide(ctx, lease, repo, input, []decision{d}, ids, at, judgement)
			}
			if err := decide(t.Context(), "prior", decision{number: 1, head: "A", verdict: journalFree, holders: []HeadRef{}}, nil, 1); err != nil {
				t.Fatalf("store the first decision: %v", err)
			}
			var id int64
			if err := pool.QueryRow(t.Context(), `insert into merge_window_events (repo, number, head, kind, source, event_at)
				values ($1, 1, 'A', 'push', 'github', $2) returning id`, repo, at).Scan(&id); err != nil {
				t.Fatalf("store an undecided event: %v", err)
			}
			unread := decision{number: 1, head: "B", verdict: journalUnread, mergeable: MergeableYes, holders: []HeadRef{}, peerReadUntil: at.Add(GitHubReadBound)}
			return func(ctx context.Context) error { return decide(ctx, "next", unread, []int64{id}, 2) }
		}},
		"a stack lending": {wants: `select 1 from merge_window_stack_lending where repo = 'o/r' for update`, prepare: func(t *testing.T, pool *store.Pool) func(ctx context.Context) error {
			lending := []deliveryrank.StackLending{{
				Issue: "HUB-1", PullRequest: deliveryrank.PullRequestRef{Repository: repo, Number: 1},
				Lender: "HUB-2", LenderPullRequest: deliveryrank.PullRequestRef{Repository: repo, Number: 2},
				Stack: deliveryrank.StackRef{Number: 9, Trunk: "main"},
			}}
			pass := func(ctx context.Context) error {
				tx, err := pool.Begin(ctx)
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
				if _, err := storeStackLending(ctx, tx, events.NewBroker(), repo, lending, at, true); err != nil {
					return err
				}
				return tx.Commit(ctx)
			}
			if _, err := pool.Exec(t.Context(), `insert into merge_window_stack_lending
				(repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
				values ($1, 1, 'HUB-1', 2, 'HUB-2', 9, 'main', $2)`, repo, at); err != nil {
				t.Fatalf("store the lending of the pass before: %v", err)
			}
			return pass
		}},
	} {
		for _, item := range []string{"stored", "not stored"} {
			t.Run(name+", item "+item, func(t *testing.T) {
				t.Parallel()
				pool := storetest.Open(t).Pool
				write := tc.prepare(t, pool)
				if item == "stored" {
					if _, err := pool.Exec(t.Context(), `insert into pull_request_items (repo, number) values ($1, 1) on conflict do nothing`, repo); err != nil {
						t.Fatalf("store the item: %v", err)
					}
				}
				storetest.RequireItemLockedFirst(t, pool, repo, 1, tc.wants, write)
			})
		}
	}
}
