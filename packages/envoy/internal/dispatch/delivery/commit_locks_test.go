package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A batch takes the locks of its commits before its first row, and a push those of both its commits before its head.
func TestABatchAndAPushOfTheSameTwoCommitsDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const (
		repo   = "octo-org/octo-repo"
		number = 5
	)
	// The push replaces a commit that no write has stored yet.
	const replaced, pushed = formerCommit, pushedCommit
	for _, batchFirst := range []bool{true, false} {
		for _, commits := range [][]string{{replaced, pushed}, {pushed, replaced}} {
			t.Run(fmt.Sprintf("the batch first %t, its rows of %.4s then %.4s", batchFirst, commits[0], commits[1]), func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				issue := seedHeadIssue(t, ctx, pool, 41)
				if err := UpsertPullRequestHead(ctx, pool, nil, crossingHead(repo, number, issue, formerH0, formerHeadsAt(0))); err != nil {
					t.Fatalf("seed the head: %v", err)
				}
				push := crossingWriter{"the push", func(ctx context.Context, pool *store.Pool) error {
					head := crossingHead(repo, number, issue, pushed, formerHeadsAt(20))
					head.Before, head.FromEvent = replaced, true
					return UpsertPullRequestHead(ctx, pool, events.NewBroker(), head)
				}}
				batch := crossingWriter{"the batch", func(ctx context.Context, pool *store.Pool) error {
					return commitChecks(ctx, pool, 1, "completed", "success", commits...)
				}}
				// Each is held after it wrote about one commit and before it writes about the other.
				if batchFirst {
					runCrossing(t, pool, batch, func(sql string, args []any) bool {
						return strings.Contains(sql, "insert into ci_check_runs (") && slices.Contains(args, any(commits[1]))
					}, push)
				} else {
					runCrossing(t, pool, push, statementWith("insert into pull_request_former_heads"), batch)
				}
				for _, commit := range commits {
					var targets []string
					if err := pool.QueryRow(ctx, `select target_project_keys from ci_check_runs where head_sha = $1`, commit).Scan(&targets); err != nil ||
						!slices.Equal(targets, []string{deliveryProject}) {
						t.Errorf("the check of %.4s is for the projects %v, %v; want %s", commit, targets, err, deliveryProject)
					}
				}
				var checks, applied int
				if err := pool.QueryRow(ctx, `select (select count(*) from ci_check_runs),
					(select count(*) from applied_deliveries where delivery_id like 'check-of-%')`).Scan(&checks, &applied); err != nil || checks != 2 || applied != 2 {
					t.Errorf("after both: %d checks and %d applied deliveries, %v; want 2 of each", checks, applied, err)
				}
			})
		}
	}
}

// Two writes that settled nothing left a mark for each commit of the head. The settlement stores the later commit with the
// item and changes its rows, and then stores the earlier one. The batch takes both commits by the keys of their locks, so
// one of the two orders meets it.
func TestABatchAndTheSettlementOfTheSameTwoCommitsDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const repo = "octo-org/octo-repo"
	for _, commits := range [][2]string{{formerCommit, pushedCommit}, {pushedCommit, formerCommit}} {
		t.Run(fmt.Sprintf("%.4s then %.4s", commits[0], commits[1]), func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 41)
			if err := commitChecks(ctx, pool, 1, "in_progress", "", commits[:]...); err != nil {
				t.Fatal(err)
			}
			claimMarkExec(t, pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, issue_key, attribution_source, event_at)
				values ($1, 6, $2, 'work', 'main', 'open', 'Work', $3, 'external_link', now())`, repo, commits[0], issue)
			claimMarkExec(t, pool, `update pull_request_heads set head_sha = $2 where repo = $1`, repo, commits[1])
			settles := crossingWriter{"the settlement", func(ctx context.Context, pool *store.Pool) error {
				return (&store.Store{Pool: pool}).SettleItemClaimMarks(ctx, "")
			}}
			batch := crossingWriter{"the batch", func(ctx context.Context, pool *store.Pool) error {
				return commitChecks(ctx, pool, 11, "completed", "success", commits[:]...)
			}}
			if !crossBehindALock(t, pool, fmt.Sprintf(`select 1 from ci_check_runs where head_sha = '%s' for update`, commits[1]), settles, batch) {
				t.Fatal("the batch ended before the settlement, so the two did not cross")
			}
			// Nobody has read the words of this head, so a row about it is for a reader of every project.
			want := []string{store.EveryProjectTarget, deliveryProject}
			for _, commit := range commits {
				var conclusion string
				var targets []string
				if err := pool.QueryRow(ctx, `select conclusion, target_project_keys from ci_check_runs where head_sha = $1`, commit).Scan(&conclusion, &targets); err != nil ||
					conclusion != "success" || !slices.Equal(targets, want) {
					t.Errorf("the check of %.4s concluded %q for the projects %v, %v; want success for %v", commit, conclusion, targets, err, want)
				}
			}
		})
	}
}
