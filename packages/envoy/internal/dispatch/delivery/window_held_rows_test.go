package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// relationWitnessKey is table's relation lock as the write witness spells it: the key a protected
// write's transaction holds where its wait was on a row.
func relationWitnessKey(t *testing.T, database *store.Store, table string) string {
	t.Helper()
	var key string
	if err := database.Pool.QueryRow(t.Context(), `select 'relation/' || $1::regclass::oid`, table).Scan(&key); err != nil {
		t.Fatal(err)
	}
	return key
}

// approvalCheckAskedAt is the ask each row's facts hold, so an answer to it matches the held row
// as it does in production.
var approvalCheckAskedAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// Each writer of a pull request's window rows waits for a row another transaction holds outside
// the transaction that then writes: the waiting request and the protected write stand in different
// virtualtransactions. Before the window keys each waited inside the transaction that writes, or
// inside the one statement that writes, which the witness reports as such.
func TestWindowRowWritesWaitForAHeldRowOutsideTheirTransactions(t *testing.T) {
	t.Parallel()
	repo := windowRepo{full: "acme/widgets", owner: "acme", name: "widgets"}
	for _, site := range []struct {
		name, hold, under, writes, seed string
		call                            func(ctx context.Context, r *WindowReconcile) error
	}{
		{"event", heldFactsRow, "pull_request_window_facts", "pull_request_reviews", "", func(ctx context.Context, r *WindowReconcile) error {
			_, err := writeWindowFacts(ctx, r.pool, "acme/widgets", 7, "head-7", false, func(tx pgx.Tx) (bool, error) {
				return true, writeWindowReview(ctx, tx, PullRequestReview{Repo: "acme/widgets", Number: 7, Reviewer: "alice",
					ReviewID: 1, State: "APPROVED", CommitSHA: "head-7", SubmittedAt: time.Now()}, false)
			})
			return err
		}},
		{"observation", heldChecksRow, "pull_request_window_checks", "pull_request_window_facts", "", func(ctx context.Context, r *WindowReconcile) error {
			_, err := recordWindowObservation(ctx, r.pool, "acme/widgets", 7, "head-7", cistore.Summary{}, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update pull_request_window_facts set updated_at = updated_at where repo = 'acme/widgets' and number = 7`)
				return err
			})
			return err
		}},
		// The read's first write of the facts is a try (store.TryWrite), which the witness's hold of
		// the facts' writes refuses at its 1 ms bound; the first write sampled would then be the
		// probe of that refusal, outside the transaction. The witness holds back the reviews the read
		// deletes next, under the facts row it holds.
		{"pull read", heldFactsRow, "pull_request_window_facts", "pull_request_reviews", "", func(ctx context.Context, r *WindowReconcile) error {
			_, err := r.writePull(ctx, repo, windowGitHubPull{Number: 7, Head: "head-7", BaseRef: "main"}, true, time.Now(), nil, false)
			return err
		}},
		{"mark", heldFactsRow, "pull_request_window_facts", "pull_request_window_facts", "", func(ctx context.Context, r *WindowReconcile) error {
			_, err := r.markUnread(ctx, repo, 7, time.Now(), "GitHub answered no pull request", mergewindow.UnreadState)
			return err
		}},
		{"reviews unread", heldFactsRow, "pull_request_window_facts", "pull_request_window_facts", "", func(ctx context.Context, r *WindowReconcile) error {
			return r.markReviewsUnread(ctx, repo, &windowPassCost{}, "the read of its reviews failed", 7)
		}},
		{"approval check asks", heldFactsRow, "pull_request_window_facts", "pull_request_window_facts", "", func(ctx context.Context, r *WindowReconcile) error {
			return r.answerApprovalCheckAsks(ctx, "acme/widgets", windowApprovalCheckAsks{numbers: []int{7}, at: []time.Time{approvalCheckAskedAt}}, &windowPassCost{})
		}},
		{"approvals unread", heldFactsRow, "pull_request_window_facts", "pull_request_window_facts", "", func(ctx context.Context, r *WindowReconcile) error {
			if _, err := r.pool.Exec(ctx, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
				values ('acme/widgets', 7, 'bob', 2, 'APPROVED', 'head-7', now(), false) on conflict do nothing`); err != nil {
				return err
			}
			return r.markApprovalsUnread(ctx, &windowPassCost{}, "the refresh stopped before it read them", "acme/widgets")
		}},
		{"head apart", heldFactsRow, "pull_request_window_facts", "pull_request_window_facts", "", func(ctx context.Context, r *WindowReconcile) error {
			_, err := r.markHeadApart(ctx, repo, windowGitHubPull{Number: 7, Head: "head-7"}, time.Now(), "the read of its head row failed: refused")
			return err
		}},
		{"state answered", heldFactsRow, "pull_request_window_facts", "pull_request_window_facts",
			`update pull_request_window_facts set unread = array['` + mergewindow.UnreadState + `'] where repo = 'acme/widgets' and number = 7`,
			func(ctx context.Context, r *WindowReconcile) error {
				return r.answerState(ctx, repo, 7)
			}},
	} {
		t.Run(site.name, func(t *testing.T) {
			t.Parallel()
			r, database := windowRowsReconcile(t, &windowTestCI{present: true})
			if _, err := r.pool.Exec(t.Context(), `update pull_request_window_facts set approval_check_asked_at = $1
				where repo = 'acme/widgets' and number = 7`, approvalCheckAskedAt); err != nil {
				t.Fatal(err)
			}
			if site.seed != "" {
				if _, err := r.pool.Exec(t.Context(), site.seed); err != nil {
					t.Fatal(err)
				}
			}
			lock := storetest.HeldWaitLock{
				Take: func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, site.hold)
					return err
				},
				Statement: site.hold,
			}.Under(relationWitnessKey(t, database, site.under)).Writing(site.writes)
			err, seen := storetest.ContendedWrite(t, database, lock, func() error { return site.call(context.Background(), r) })
			if err != nil {
				t.Fatalf("the write behind the held row: %v", err)
			}
			seen.RequireSeparate(t)
		})
	}
}
