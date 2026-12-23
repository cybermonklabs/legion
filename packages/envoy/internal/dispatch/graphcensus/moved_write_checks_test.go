package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

// TestMovedWritesKeepTheirChecks changes the state each held pass of the graph census checks while
// the pass waits for its issue's owner lock outside its transaction, and requires the answer the
// changed state calls for (storetest.RunCheckCase).
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	for _, check := range []struct {
		row  string
		make func(t *testing.T, database *store.Store) storetest.CheckCase
	}{
		{"store/GC1", commentBatchCheck},
		{"store/GC2", orphanCheck},
		{"store/GC3", staleLensCheck},
	} {
		t.Run(check.row, func(t *testing.T) {
			database := storetest.Open(t)
			storetest.RunCheckCase(t, database, check.make(t, database))
		})
	}
}

// changing is a CheckCase.Change that runs statement in the holder's transaction.
func changing(statement string, args ...any) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}
}

// commentBatchCheck: the backfill's comment batch, read on the pool, waits for IDEN-1's owner
// lock, whose holder deletes the batch's comment meanwhile. The batch reads its standing rows under
// the lock and writes none.
func commentBatchCheck(t *testing.T, database *store.Store) storetest.CheckCase {
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	seedIdentityIssue(t, database, at, model.Actor{Kind: "user", ID: "alice"})
	const comment = "11111111-1111-4111-8111-111111111112"
	if _, err := database.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, author, body, created_at) values ($1, 'IDEN-1', '{}', 'A held remark.', $2)`,
		comment, at); err != nil {
		t.Fatal(err)
	}
	return storetest.CheckCase{
		Row:  "store/GC1",
		Form: "BeginHolding",
		Lock: storetest.HeldOwner(store.IssueOwner("IDEN-1"), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			ctx = poolguard.WithTransactionTracking(ctx)
			ids, causes, _, err := readCommentRows(ctx, database, zeroUUID)
			if err != nil || len(ids) != 1 {
				return fmt.Sprintf("read=%d err=%s", len(ids), storetest.CheckErr(err))
			}
			written, _, _, err := writeCommentBatch(ctx, database, ids, causes)
			return fmt.Sprintf("err=%s written=%d", storetest.CheckErr(err), written)
		},
		Change: changing(`delete from comments where id = $1`, comment),
		Want:   "err=nil written=0",
	}
}

// orphanCheck: the orphan sweep of ORPH-1/notes-md, whose document was removed, waits for ORPH-1's
// owner lock, whose holder writes a document at that address again meanwhile. The sweep reads the
// address under the lock, refuses the node as no orphan's (ErrNotOrphaned) and leaves it standing.
func orphanCheck(t *testing.T, database *store.Store) storetest.CheckCase {
	seedOrphan(t, database, "notes-md")
	return storetest.CheckCase{
		Row:  "store/GC2",
		Form: "BeginHolding",
		Lock: storetest.HeldOwner(store.IssueOwner(orphanIssue), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			err := StateOrphanedGone(poolguard.WithTransactionTracking(ctx), database, orphanIssue+"/notes-md")
			answer := storetest.CheckErr(err)
			if errors.Is(err, ErrNotOrphaned) {
				answer = "not-orphaned"
			}
			node, _, readErr := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, orphanIssue+"/notes-md")
			if readErr != nil {
				return fmt.Sprintf("err=%s node=%s", answer, storetest.CheckErr(readErr))
			}
			return fmt.Sprintf("err=%s gone=%t", answer, node.State == graphstore.StateGone)
		},
		Change: changing(`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, 'ORPH', 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')`, orphanIssue),
		Want: "err=not-orphaned gone=false",
	}
}

// staleLensCheck: the stale lens sweep, whose one stale lens stands on a removed document of
// ORPH-1, waits for ORPH-1's owner lock, whose holder writes the removed row back at its address
// meanwhile. The sweep reads the stale lenses again under the lock and states none gone.
func staleLensCheck(t *testing.T, database *store.Store) storetest.CheckCase {
	seedOrphan(t, database, "lensed-md", "00000000-0000-4000-8000-0000000005a1")
	var removed string
	if err := database.Pool.QueryRow(context.Background(), `
		select payload->'artifact'->>'id' from events where type = 'artifact.removed' order by id desc limit 1`).Scan(&removed); err != nil {
		t.Fatalf("read the removed document's row: %v", err)
	}
	return storetest.CheckCase{
		Row:  "store/GC3",
		Form: "BeginHolding",
		Lock: storetest.HeldOwner(store.IssueOwner(orphanIssue), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			stated, err := StateStaleLensesGone(poolguard.WithTransactionTracking(ctx), database)
			return fmt.Sprintf("err=%s stated=%d", storetest.CheckErr(err), stated)
		},
		Change: changing(`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ($1::uuid, $2, 'ORPH', 'lensed-md', 'lensed.md', 'doc', '{"kind":"user","id":"alice"}')`, removed, orphanIssue),
		Want: "err=nil stated=0",
	}
}
