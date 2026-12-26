package graphstore

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A node's revision moves only with a change of the node (NodeRevision): a retarget that moves
// nothing leaves every revision as it was, though it holds the near node and both far ends; a real
// retarget moves the near node's alone, since it appends tuples only from it; and an authored write
// that finds its author's node made already leaves the author's revision, and moves the thing's.
// S3.2's NODE_CHANGED refuses a write on a revision that moved, so a revision that moved with no
// change would refuse a person's write after another's no-op.
func TestARevisionMovesOnlyWithAChangeOfItsNode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPointerFixture(t)
	revision := func(kind, id string) string {
		t.Helper()
		revision, err := NodeRevision(ctx, f.database.Pool, kind, id)
		if err != nil {
			t.Fatal(err)
		}
		return revision
	}
	committed := func(write func(tx pgx.Tx) error) string {
		t.Helper()
		tx, err := f.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := write(tx); err != nil {
			t.Fatal(err)
		}
		var identity string
		if err := tx.QueryRow(ctx, `select id::text from graph_transactions where xid = pg_current_xact_id()`).Scan(&identity); err != nil {
			t.Fatalf("read the write's graph transaction: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return identity
	}
	ends := [][2]string{{KindLens, lensInversion}, {KindLensKind, kindInversion}, {KindLensKind, kindTradeOff}}
	read := func() []string {
		t.Helper()
		revisions := make([]string, len(ends))
		for index, end := range ends {
			revisions[index] = revision(end[0], end[1])
		}
		return revisions
	}
	held := pointerTuple(KindLens, lensInversion, TupleHasKind, KindLensKind, kindInversion)

	before := read()
	committed(func(tx pgx.Tx) error { return Retarget(ctx, tx, held, KindLensKind, kindInversion) })
	if after := read(); after[0] != before[0] || after[1] != before[1] || after[2] != before[2] {
		t.Fatalf("a retarget to the far end the lens holds moved revisions %q to %q; want none moved", before, after)
	}

	moved := committed(func(tx pgx.Tx) error { return Retarget(ctx, tx, held, KindLensKind, kindTradeOff) })
	if after := read(); after[0] != moved || after[1] != before[1] || after[2] != before[2] {
		t.Fatalf("a real retarget left revisions %q; want the lens at %s and both kinds at %q", after, moved, before[1:])
	}

	author := model.Actor{Kind: "user", ID: "revision-author"}
	authorKind, authorID, ok := AuthorOf(author)
	if !ok {
		t.Fatalf("%v names no author node", author)
	}
	authored := func(kind, id string) string {
		return committed(func(tx pgx.Tx) error {
			if err := store.EnableGraphTransaction(tx, WriterOf(author)); err != nil {
				return err
			}
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				return QueueAuthored(b, kind, id, author, pointerAt, NoEvent)
			})
		})
	}
	made := authored(KindRisk, riskPlaced)
	if got, thing := revision(authorKind, authorID), revision(KindRisk, riskPlaced); got != made || thing != made {
		t.Fatalf("the write that made the author: author at %q, thing at %q; want both at %s", got, thing, made)
	}
	again := authored(KindRisk, riskAstray)
	if got, thing := revision(authorKind, authorID), revision(KindRisk, riskAstray); got != made || thing != again {
		t.Fatalf("a later write by the same author: author at %q, thing at %q; want the author at %s and the thing at %s", got, thing, made, again)
	}
}
