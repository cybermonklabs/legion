package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestASuccessfulDefaultBranchObservationClearsTheRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		write func(context.Context, *store.Pool, string, string, time.Time) error
	}{
		{name: "repository read", write: func(ctx context.Context, pool *store.Pool, repo, branch string, at time.Time) error {
			return recordRepositoryBranch(ctx, pool, nil, repo, branch, at)
		}},
		{name: "push event", write: func(ctx context.Context, pool *store.Pool, repo, branch string, at time.Time) error {
			return RecordDefaultBranch(ctx, pool, repo, branch, at, "push")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const repo, cause = "acme/branch-outcomes", "GitHub refused the repository read"
			refuse := func() {
				t.Helper()
				if err := RecordRepositoryRefused(ctx, pool, repo, cause, "repository_read"); err != nil {
					t.Fatal(err)
				}
			}
			refuse()
			fact, held, err := StoredDefaultBranch(ctx, pool, repo)
			if err != nil || !held || fact.Branch != "" || fact.RefusedCause != cause {
				t.Fatalf("read after refusal = %+v, %v, %v; want the refusal without a branch", fact, held, err)
			}
			at := time.Now().UTC().Truncate(time.Microsecond)
			if err := tc.write(ctx, pool, repo, "trunk", at); err != nil {
				t.Fatal(err)
			}
			assertBranch := func() {
				t.Helper()
				var branch string
				var readAt time.Time
				var hasOutcome bool
				if err := pool.QueryRow(ctx, `select default_branch, read_at,
					exists (select from repository_default_branch_outcomes where repo = $1)
					from repository_default_branches where repo = $1`, repo).Scan(&branch, &readAt, &hasOutcome); err != nil {
					t.Fatal(err)
				}
				if branch != "trunk" || !readAt.Equal(at) || hasOutcome {
					t.Fatalf("stored branch = %q at %v, outcome present = %v; want trunk at %v without an outcome", branch, readAt, hasOutcome, at)
				}
				fact, held, err := StoredDefaultBranch(ctx, pool, repo)
				if err != nil || !held || fact.Branch != "trunk" || fact.RefusedCause != "" || fact.Unread.Reason != "" {
					t.Fatalf("results branch = %+v, %v, %v; want trunk", fact, held, err)
				}
			}
			assertBranch()
			refuse()
			if err := StoreUnread(ctx, pool, MissingFact{Kind: FactDefaultBranch, Repo: repo}, UnreadReadBound, "old-reader", nil); err != nil {
				t.Fatal(err)
			}
			assertBranch()
		})
	}
}
