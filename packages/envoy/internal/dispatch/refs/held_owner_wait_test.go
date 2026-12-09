package refs

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The drains of the serving process that re-index one comment, ask or issue message under its
// owner's lock - the forms queue's and the whole grammar's (ReindexOwed), a document scope's
// (ReindexScopeSource) and the block index's (IndexOwedItemBlocks) - wait for that lock before
// their transaction begins (beginUnderSourceOwner). Each row holds the comment's owner, the issue
// CORE-1, in a transaction of another session for storetest.HeldWaitSpan once the drain's backend
// queues behind it, and requires every sample of that backend to show no transaction older than
// storetest.HeldWaitTransactionBound, its wait to be on the hold's statement
// (store.OwnerHoldStatement), and the drain, let in by the release, to index the comment.
func TestTheOwedDrainsWaitForTheSourceOwnerOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a
	// wall-clock bound the parallel tests' load could make a correct drain miss.
	t.Run("forms-queue/ReindexOwed", func(t *testing.T) {
		database := storetest.Open(t)
		comment := heldWaitComment(t, database, "The plan: dispatch://CORE-1/plan.")
		listed, err := ListOwed(context.Background(), database.Pool, RefsFormsOwed, 10)
		if err != nil || len(listed) != 1 || listed[0].ID != comment {
			t.Fatalf("list what the forms queue owes = %#v (%v), want the comment alone", listed, err)
		}
		got := holdDrainBehindTheComment(t, database, func() drainAnswer {
			indexed, err := ReindexOwed(context.Background(), database.Pool, listed[0], testOrigins)
			return drainAnswer{indexed: indexed, err: err}
		})
		if got.err != nil || !got.indexed {
			t.Fatalf("the forms queue's drain after the hold = %+v, want the comment indexed", got)
		}
		if edges := edgesFrom(t, database.Pool, "comment", comment); !slices.Equal(edges, []string{"issue CORE-1"}) {
			t.Fatalf("the comment's edges are %v, want the tab address's issue", edges)
		}
		if owed := formsOwed(t, database.Pool); len(owed) != 0 {
			t.Fatalf("the forms queue holds %v after the drain, want it empty", owed)
		}
	})
	t.Run("scope/ReindexScopeSource", func(t *testing.T) {
		database := storetest.Open(t)
		comment := heldWaitComment(t, database, "See #q1.")
		got := holdDrainBehindTheComment(t, database, func() drainAnswer {
			indexed, err := ReindexScopeSource(context.Background(), database.Pool, "comment", comment, testOrigins)
			return drainAnswer{indexed: indexed, err: err}
		})
		if got.err != nil || !got.indexed {
			t.Fatalf("the scope drain after the hold = %+v, want the comment re-indexed", got)
		}
	})
	t.Run("block-index/IndexOwedItemBlocks", func(t *testing.T) {
		database := storetest.Open(t)
		comment := heldWaitComment(t, database, "First paragraph cites dispatch://CORE-1.")
		got := holdDrainBehindTheComment(t, database, func() drainAnswer {
			indexed, err := IndexOwedItemBlocks(context.Background(), database.Pool, OwedItemBlock{Kind: ItemComment, ID: comment}, testOrigins)
			return drainAnswer{indexed: indexed, err: err}
		})
		if got.err != nil || !got.indexed {
			t.Fatalf("the block index's drain after the hold = %+v, want the comment indexed", got)
		}
		var revision int
		var owedAt *time.Time
		if err := database.Pool.QueryRow(context.Background(), `
			select revision, owed_at from comment_block_state where comment_id = $1::uuid
		`, comment).Scan(&revision, &owedAt); err != nil || revision != 1 || owedAt != nil {
			t.Fatalf("the comment's block state = revision %d, owed at %v (%v); want revision 1 and not owed", revision, owedAt, err)
		}
	})
}

// heldWaitComment seeds project CORE and its issue CORE-1 and writes a comment of CORE-1 with
// body as an older build writes one, its row alone, which owes it every index this build reads,
// and answers its id.
func heldWaitComment(t *testing.T, database *store.Store, body string) string {
	t.Helper()
	seedRefsGrammarIssue(t, database)
	var comment string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1)
		returning id::text
	`, body).Scan(&comment); err != nil {
		t.Fatalf("write the comment %q: %v", body, err)
	}
	return comment
}

// holdDrainBehindTheComment runs drain while another session holds the owner of the comment,
// CORE-1, past storetest.HeldWaitSpan (storetest.HoldPastTries), requires the drain to have waited
// outside any transaction of its own on the hold's statement, and answers what it answered once
// the lock was given back. The drain's backend is the only one this fixture queues behind the
// holder.
func holdDrainBehindTheComment(t *testing.T, database *store.Store, drain func() drainAnswer) drainAnswer {
	t.Helper()
	got, samples := storetest.HoldPastTries(t, database, 0, storetest.HeldOwner(store.IssueOwner("CORE-1"), store.OwnerHoldStatement), drain)
	samples.RequireOutside(t, store.OwnerHoldStatement)
	return got
}

// commentOwnerRead is the statement sourceOwner reads a comment's owner with: on the pool before a
// drain's transaction begins (beginUnderSourceOwner), and again in that transaction
// (readSourceUnderOwner).
const commentOwnerRead = `select issue_key, artifact_id::text from comments where id = $1::uuid`

// A drain whose read of its source's owner fails before its transaction begins answers that
// failure and changes nothing: it never begins without the hold of the owner its transaction then
// locks. The comment is seeded as an older build writes it, owed by the forms queue and by the
// block index. Each drain runs on a store of its own whose first read of the comment's owner
// outside a transaction fails (storetest.StatementFailure) and whose every other read works: it
// answers that failure, and the comment stays owed, with no edge and no block index; the same
// drain on a working store then indexes it. A drain that began without the hold would read the
// owner only in its transaction, which the failure never touches, and index and settle the comment.
func TestADrainWhoseOwnerReadFailsLeavesItsSourceOwed(t *testing.T) {
	t.Parallel()
	for _, drain := range []struct {
		name string
		run  func(pool Pool, comment string, listed Owed) (bool, error)
	}{
		{"forms-queue/ReindexOwed", func(pool Pool, _ string, listed Owed) (bool, error) {
			return ReindexOwed(context.Background(), pool, listed, testOrigins)
		}},
		{"block-index/IndexOwedItemBlocks", func(pool Pool, comment string, _ Owed) (bool, error) {
			return IndexOwedItemBlocks(context.Background(), pool, OwedItemBlock{Kind: ItemComment, ID: comment}, testOrigins)
		}},
	} {
		t.Run(drain.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			comment := heldWaitComment(t, database, "The plan: dispatch://CORE-1/plan.")
			listed, err := ListOwed(ctx, database.Pool, RefsFormsOwed, 10)
			if err != nil || len(listed) != 1 || listed[0].ID != comment {
				t.Fatalf("list what the forms queue owes = %#v (%v), want the comment alone", listed, err)
			}
			failure := storetest.NewStatementFailure(commentOwnerRead)
			failure.Arm()
			indexed, err := drain.run(storetest.TracedStore(t, database, failure).Pool, comment, listed[0])
			if !failure.Fired() {
				t.Fatalf("the drain answered (%v, %v) with no read of the comment's owner before its transaction", indexed, err)
			}
			if indexed || !errors.Is(err, context.Canceled) {
				t.Fatalf("the drain whose owner read failed answered (%v, %v), want that read's failure", indexed, err)
			}
			if owed := formsOwed(t, database.Pool); !slices.Equal(owed, []string{"comment " + comment}) {
				t.Fatalf("the forms queue holds %v after the failed drain, want the comment still owed", owed)
			}
			if edges := edgesFrom(t, database.Pool, "comment", comment); len(edges) != 0 {
				t.Fatalf("the failed drain wrote the comment's edges %v, want none", edges)
			}
			var revision int
			var owedAt *time.Time
			if err := database.Pool.QueryRow(ctx, `
				select revision, owed_at from comment_block_state where comment_id = $1::uuid
			`, comment).Scan(&revision, &owedAt); err != nil || revision != 0 || owedAt == nil {
				t.Fatalf("the comment's block state after the failed drain = revision %d, owed at %v (%v); want revision 0 and still owed", revision, owedAt, err)
			}
			if indexed, err := drain.run(database.Pool, comment, listed[0]); err != nil || !indexed {
				t.Fatalf("the drain on a working store = (%v, %v), want the comment indexed", indexed, err)
			}
		})
	}
}
