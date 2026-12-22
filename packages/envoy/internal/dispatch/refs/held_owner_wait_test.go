package refs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

// heldPass is one drain or pass whose transactions take an owner lock first: the owner it takes,
// and, once prepare has seeded its database, the pass run once (an error where it wrote other
// than what it must) and whether what it writes is in the database (nil where no read tells).
type heldPass struct {
	name    string
	owner   store.Owner
	prepare func(t *testing.T, database *store.Store) (run func(context.Context) error, wrote func(*testing.T) bool)
}

// The drains of the serving process that re-index one comment, ask or issue message under its
// owner's lock - the forms queue's and the whole grammar's (ReindexOwed), a document scope's
// (ReindexScopeSource) and the block index's (IndexOwedItemBlocks) - wait for that lock before
// their transaction begins (BeginUnderSourceOwner). Each holds the comment's owner, the issue
// CORE-1.
var heldDrains = []heldPass{
	{name: "forms-queue/ReindexOwed", owner: store.IssueOwner("CORE-1"), prepare: func(t *testing.T, database *store.Store) (func(context.Context) error, func(*testing.T) bool) {
		comment := heldWaitComment(t, database, "The plan: dispatch://CORE-1/plan.")
		listed, err := ListOwed(context.Background(), database.Pool, RefsFormsOwed, 10)
		if err != nil || len(listed) != 1 || listed[0].ID != comment {
			t.Fatalf("list what the forms queue owes = %#v (%v), want the comment alone", listed, err)
		}
		run := func(ctx context.Context) error {
			indexed, err := ReindexOwed(ctx, database.Pool, listed[0], testOrigins)
			if err == nil && !indexed {
				err = errors.New("the forms queue's drain indexed nothing, want the comment")
			}
			return err
		}
		return run, func(t *testing.T) bool {
			return slices.Equal(edgesFrom(t, database.Pool, "comment", comment), []string{"issue CORE-1"}) && len(formsOwed(t, database.Pool)) == 0
		}
	}},
	{name: "scope/ReindexScopeSource", owner: store.IssueOwner("CORE-1"), prepare: func(t *testing.T, database *store.Store) (func(context.Context) error, func(*testing.T) bool) {
		comment := heldWaitComment(t, database, "See #q1.")
		run := func(ctx context.Context) error {
			indexed, err := ReindexScopeSource(ctx, database.Pool, "comment", comment, testOrigins)
			if err == nil && !indexed {
				err = errors.New("the scope drain re-indexed nothing, want the comment")
			}
			return err
		}
		return run, nil
	}},
	{name: "block-index/IndexOwedItemBlocks", owner: store.IssueOwner("CORE-1"), prepare: func(t *testing.T, database *store.Store) (func(context.Context) error, func(*testing.T) bool) {
		comment := heldWaitComment(t, database, "First paragraph cites dispatch://CORE-1.")
		run := func(ctx context.Context) error {
			indexed, err := IndexOwedItemBlocks(ctx, database.Pool, OwedItemBlock{Kind: ItemComment, ID: comment}, testOrigins)
			if err == nil && !indexed {
				err = errors.New("the block index's drain indexed nothing, want the comment")
			}
			return err
		}
		return run, func(t *testing.T) bool {
			t.Helper()
			var revision int
			var owedAt *time.Time
			err := database.Pool.QueryRow(context.Background(), `
				select revision, owed_at from comment_block_state where comment_id = $1::uuid
			`, comment).Scan(&revision, &owedAt)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("read the comment's block state: %v", err)
			}
			return err == nil && revision == 1 && owedAt == nil
		}
	}},
}

// The passes that take an owner lock first in each of their transactions - rebuild-refs' re-index
// of one source (replaceInTx) and one batch of the excerpt reconciliation's marking
// (markStaleExcerptsBatch) - wait for those owners before the transaction begins.
var heldPasses = []heldPass{
	{name: "rebuild-refs/replaceInTx", owner: store.IssueOwner("CORE-1"), prepare: func(t *testing.T, database *store.Store) (func(context.Context) error, func(*testing.T) bool) {
		comment := heldWaitComment(t, database, "The plan: dispatch://CORE-1/plan.")
		run := func(ctx context.Context) error {
			indexed, err := replaceInTx(ctx, database.Pool, "comment", comment, testOrigins)
			if err == nil && !indexed {
				err = errors.New("the rebuild's re-index indexed nothing, want the comment")
			}
			return err
		}
		return run, func(t *testing.T) bool {
			return slices.Equal(edgesFrom(t, database.Pool, "comment", comment), []string{"issue CORE-1"})
		}
	}},
	{name: "excerpt-marking/markStaleExcerptsBatch", owner: markedHeldDocument.owner(), prepare: func(t *testing.T, database *store.Store) (func(context.Context) error, func(*testing.T) bool) {
		createMarkingProject(t, database)
		writeMarkedDocuments(t, database, markedHeldDocument)
		run := func(ctx context.Context) error {
			owed, err := MarkStaleExcerpts(ctx, database.Pool)
			if err == nil && owed != 1 {
				err = fmt.Errorf("the marking owed %d mentions, want the document's one stale mention", owed)
			}
			return err
		}
		return run, func(t *testing.T) bool { return len(owedMentions(t, database.Pool)) == 1 }
	}},
}

// markedHeldDocument is the excerpt marking's document of the held-wait rows: an issue's document
// one of whose mentions is cut at a version before its latest.
var markedHeldDocument = markedDocument{id: markedID(1), issue: "CORE-50", state: excerptState{latest: 2, rows: []excerptRow{cutRow(1, "CORE-9")}}}

// TestTheOwedDrainsWaitForTheSourceOwnerOutsideTheirTransactions drives each drain (heldDrains)
// behind a hold of its owner's lock (requireHeldPassOutside).
func TestTheOwedDrainsWaitForTheSourceOwnerOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a
	// wall-clock bound the parallel tests' load could make a correct drain miss.
	for _, pass := range heldDrains {
		t.Run(pass.name, func(t *testing.T) { requireHeldPassOutside(t, pass) })
	}
}

// TestTheRebuildAndTheExcerptMarkingWaitForTheirOwnersOutsideTheirTransactions drives each pass
// (heldPasses) behind a hold of its owner's lock (requireHeldPassOutside).
func TestTheRebuildAndTheExcerptMarkingWaitForTheirOwnersOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	for _, pass := range heldPasses {
		t.Run(pass.name, func(t *testing.T) { requireHeldPassOutside(t, pass) })
	}
}

// requireHeldPassOutside holds pass's owner's lock in another session for storetest.HeldWaitSpan
// once the pass's backend queues behind it. It requires the wait to be on the hold's statement
// with no transaction older than storetest.HeldWaitTransactionBound, the wait and the pass's write
// after the release in different virtualtransactions, and the pass, let in by the release, to
// write. The pass runs under a tracked context, as its entry point's does.
func requireHeldPassOutside(t *testing.T, pass heldPass) {
	t.Helper()
	database := storetest.Open(t)
	run, wrote := pass.prepare(t, database)
	lock := storetest.HeldOwner(pass.owner, store.OwnerHoldStatement)
	got, samples := storetest.HoldPastTries(t, database, 0, lock, func() error {
		return run(poolguard.WithTransactionTracking(context.Background()))
	})
	samples.RequireOutside(t, lock.Statement)
	if got != nil {
		t.Fatalf("the pass after the hold: %v", got)
	}
	if wrote != nil && !wrote(t) {
		t.Fatal("the pass answered nil but what it writes is not in the database")
	}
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

// commentOwnerRead is the statement sourceOwner reads a comment's owner with: on the pool before a
// drain's transaction begins (BeginUnderSourceOwner), and again in that transaction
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
