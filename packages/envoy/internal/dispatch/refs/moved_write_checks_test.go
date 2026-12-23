package refs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

// TestMovedWritesKeepTheirChecks changes the state each held write of the references checks while
// the write waits outside its transaction, and requires the answer the changed state calls for
// (storetest.RunCheckCase).
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	for _, check := range []struct {
		row  string
		make func(t *testing.T, database *store.Store) storetest.CheckCase
	}{
		{"store/R1", rebuildCheck},
		{"store/R2", owedDrainCheck},
		{"store/R3", scopeDrainCheck},
		{"store/R4", itemBlocksCheck},
		{"store/R5", excerptMarkingCheck},
		{"store/R6", removalCitationCheck},
	} {
		t.Run(check.row, func(t *testing.T) {
			database := storetest.Open(t)
			storetest.RunCheckCase(t, database, check.make(t, database))
		})
	}
}

// heldCore is CORE-1's owner lock, which every write of these rows but the removal's holds before
// its transaction begins (BeginUnderSourceOwner).
var heldCore = storetest.HeldOwner(store.IssueOwner("CORE-1"), store.OwnerHoldStatement)

// changing is a CheckCase.Change that runs statement in the holder's transaction.
func changing(statement string, args ...any) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}
}

// edgesOf answers the references from fromKind fromID, joined, as a case's answer names them.
func edgesOf(ctx context.Context, q store.Queryer, fromKind, fromID string) string {
	rows, err := q.Query(ctx, `select to_kind || ' ' || to_id from refs where from_kind = $1 and from_id = $2 order by 1`, fromKind, fromID)
	if err != nil {
		return storetest.CheckErr(err)
	}
	edges, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return storetest.CheckErr(err)
	}
	return "[" + strings.Join(edges, ",") + "]"
}

// rebuildCheck: rebuild-refs' re-index of a comment waits for CORE-1's owner lock, whose holder
// rewrites the comment so it names nothing meanwhile. The re-index reads the comment under the
// lock and writes no reference.
func rebuildCheck(t *testing.T, database *store.Store) storetest.CheckCase {
	comment := heldWaitComment(t, database, "The plan: dispatch://CORE-1/plan.")
	return storetest.CheckCase{
		Row:  "store/R1",
		Form: "BeginHolding",
		Lock: heldCore,
		Write: func(ctx context.Context) string {
			_, err := replaceInTx(poolguard.WithTransactionTracking(ctx), database.Pool, "comment", comment, testOrigins)
			return fmt.Sprintf("err=%s edges=%s", storetest.CheckErr(err), edgesOf(ctx, database.Pool, "comment", comment))
		},
		Change: changing(`update comments set body = 'Nothing is named here.' where id = $1::uuid`, comment),
		Want:   "err=nil edges=[]",
	}
}

// owedDrainCheck: the forms queue's drain of a comment it listed waits for CORE-1's owner lock,
// whose holder, another process's drain, settles the comment's owed row meanwhile. The drain reads
// that the comment is still owed under the lock and indexes nothing.
func owedDrainCheck(t *testing.T, database *store.Store) storetest.CheckCase {
	comment := heldWaitComment(t, database, "The plan: dispatch://CORE-1/plan.")
	listed, err := ListOwed(context.Background(), database.Pool, RefsFormsOwed, 10)
	if err != nil || len(listed) != 1 || listed[0].ID != comment {
		t.Fatalf("list what the forms queue owes = %#v (%v), want the comment alone", listed, err)
	}
	return storetest.CheckCase{
		Row:  "store/R2",
		Form: "BeginHolding",
		Lock: heldCore,
		Write: func(ctx context.Context) string {
			indexed, err := ReindexOwed(poolguard.WithTransactionTracking(ctx), database.Pool, listed[0], testOrigins)
			return fmt.Sprintf("err=%s indexed=%t edges=%s", storetest.CheckErr(err), indexed, edgesOf(ctx, database.Pool, "comment", comment))
		},
		Change: changing(`delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`, comment),
		Want:   "err=nil indexed=false edges=[]",
	}
}

// scopeDrainCheck: a document scope's drain of a comment that holds a question candidate waits for
// CORE-1's owner lock, whose holder rewrites the comment with none meanwhile. The drain reads the
// body under the lock, finds no candidate and re-indexes nothing.
func scopeDrainCheck(t *testing.T, database *store.Store) storetest.CheckCase {
	comment := heldWaitComment(t, database, "See #q1.")
	return storetest.CheckCase{
		Row:  "store/R3",
		Form: "BeginHolding",
		Lock: heldCore,
		Write: func(ctx context.Context) string {
			indexed, err := ReindexScopeSource(poolguard.WithTransactionTracking(ctx), database.Pool, "comment", comment, testOrigins)
			return fmt.Sprintf("err=%s indexed=%t", storetest.CheckErr(err), indexed)
		},
		Change: changing(`update comments set body = 'See nothing.' where id = $1::uuid`, comment),
		Want:   "err=nil indexed=false",
	}
}

// itemBlocksCheck: the block index's drain of a comment waits for CORE-1's owner lock, whose
// holder deletes the comment meanwhile. The drain reads the item under the lock, finds it gone and
// indexes nothing.
func itemBlocksCheck(t *testing.T, database *store.Store) storetest.CheckCase {
	comment := heldWaitComment(t, database, "First paragraph cites dispatch://CORE-1.")
	return storetest.CheckCase{
		Row:  "store/R4",
		Form: "BeginHolding",
		Lock: heldCore,
		Write: func(ctx context.Context) string {
			indexed, err := IndexOwedItemBlocks(poolguard.WithTransactionTracking(ctx), database.Pool, OwedItemBlock{Kind: ItemComment, ID: comment}, testOrigins)
			return fmt.Sprintf("err=%s indexed=%t", storetest.CheckErr(err), indexed)
		},
		Change: changing(`delete from comments where id = $1::uuid`, comment),
		Want:   "err=nil indexed=false",
	}
}

// excerptMarkingCheck: a batch of the excerpt reconciliation's marking, read on the pool, waits for
// the owner of its document, CORE-50, whose holder, a reconciliation, brings the document's one cut
// mention to its latest version meanwhile. The batch's statement reads under the lock whether the
// document is still stale and marks none of its mentions owed.
func excerptMarkingCheck(t *testing.T, database *store.Store) storetest.CheckCase {
	createMarkingProject(t, database)
	writeMarkedDocuments(t, database, markedHeldDocument)
	return storetest.CheckCase{
		Row:  "store/R5",
		Form: "BeginHolding",
		Lock: storetest.HeldOwner(markedHeldDocument.owner(), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			owed, err := MarkStaleExcerpts(poolguard.WithTransactionTracking(ctx), database.Pool)
			return fmt.Sprintf("err=%s owed=%d", storetest.CheckErr(err), owed)
		},
		Change: changing(`update refs set excerpt_version = 2 where from_kind = 'artifact' and from_id = $1`, markedHeldDocument.id),
		Want:   "err=nil owed=0",
	}
}

// removalCitationCheck: a removal of a document, as api's removal makes it (its untouched test,
// then the references it forgets, each a try, waited for outside its transaction), finds the
// document's own reference row held, and while it waits another text cites the document. The
// removal reads what cites the document again in the transaction it begins after the wait and
// refuses the cited document.
func removalCitationCheck(t *testing.T, database *store.Store) storetest.CheckCase {
	ctx := context.Background()
	seedRefsGrammarIssue(t, database)
	var document, refKey string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('CORE-1', 'CORE', 'removed-md', 'removed.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text, ref_key`).Scan(&document, &refKey); err != nil {
		t.Fatalf("write the document: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'CORE-1')`, document); err != nil {
		t.Fatalf("write the document's own mention: %v", err)
	}
	pool := database.Pool
	remove := func(ctx context.Context) (bool, error) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return false, err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		cited, err := DocumentIsCited(ctx, tx, document, refKey)
		if err != nil || cited {
			return cited, err
		}
		batch := store.NewWriteBatch(ctx)
		ForgetDocument(&batch, document)
		if err := batch.Send(ctx, tx); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `delete from artifacts where id = $1::uuid`, document); err != nil {
			return false, err
		}
		return false, tx.Commit(ctx)
	}
	return storetest.CheckCase{
		Row:  "store/R6",
		Form: "WaitForRefusedTry",
		Lock: storetest.HeldWaitLock{Take: changing(`select 1 from refs where from_kind = 'artifact' and from_id = $1 for update`, document)},
		Write: func(ctx context.Context) string {
			var cited bool
			var err error
			for {
				cited, err = remove(ctx)
				refused, waitErr := pool.WaitForRefusedTry(ctx, err)
				if !refused {
					break
				}
				if waitErr != nil {
					err = waitErr
					break
				}
			}
			var documents int
			if readErr := pool.QueryRow(ctx, `select count(*) from artifacts where id = $1::uuid`, document).Scan(&documents); readErr != nil {
				return fmt.Sprintf("err=%s cited=%t documents=%s", storetest.CheckErr(err), cited, storetest.CheckErr(readErr))
			}
			return fmt.Sprintf("err=%s cited=%t documents=%d", storetest.CheckErr(err), cited, documents)
		},
		Change: changing(`insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', gen_random_uuid()::text, 'artifact', $1)`, refKey),
		Want:   "err=nil cited=true documents=1",
	}
}
