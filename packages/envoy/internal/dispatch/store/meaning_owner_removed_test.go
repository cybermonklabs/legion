package store

import (
	"context"
	"testing"
	"time"
)

// A removal whose document has a window another transaction holds gives up at the removal's own
// lock_timeout, with lock_not_available (55P03), as a lock wait past it would, and removes nothing:
// meaning_owner_removed's tries for the windows are no lock wait Postgres can see, so the trigger
// bounds them itself. Where lock_timeout is 0 it gives up at its 5 s ceiling. Once the holder lets
// go, the removal sent again removes the document's windows and codes. The holder here is a
// transaction that updated a window and has not committed, as the review of c49b480eedf7 held one
// (its run waited until an outside statement_timeout ended it, 57014, after 6.0 s).
//
// Negative control: with the trigger dropped, the same removal beside the same held window returns
// at once, so the wait measured is the trigger's.
func TestARemovalGivesUpAtItsLockTimeoutWhileAWindowIsHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	held := seedMeaningWindows(t, database, "RMLT", 1, 2)
	other := seedMeaningWindows(t, database, "RMLU", 1, 2)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	execMeaning(t, holder, `update embeddings set next_attempt_at = now() where kind = 'document_block' and id = any($1)`,
		[]string{held.documentWindows[0], other.documentWindows[0]})

	remove := func(lockTimeout, statementTimeout, document string) (time.Duration, error) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		execMeaning(t, tx, `select set_config('lock_timeout', $1, true), set_config('statement_timeout', $2, true)`, lockTimeout, statementTimeout)
		started := time.Now()
		_, err = tx.Exec(ctx, `delete from artifacts where id = $1::uuid`, document)
		elapsed := time.Since(started)
		if err == nil {
			err = tx.Commit(ctx)
		}
		return elapsed, err
	}
	for _, bound := range []struct {
		lockTimeout string
		least       time.Duration
	}{{"300ms", 300 * time.Millisecond}, {"0", 5 * time.Second}} {
		elapsed, err := remove(bound.lockTimeout, "9s", held.document)
		if !isSQLState(err, "55P03") || elapsed < bound.least || elapsed >= 9*time.Second {
			t.Errorf("lock_timeout %s: the removal beside a held window answered %v after %s; want 55P03 at %s or a little after", bound.lockTimeout, err, elapsed, bound.least)
		} else {
			t.Logf("lock_timeout %s: the removal beside a held window answered %v after %s", bound.lockTimeout, err, elapsed)
		}
	}
	if left := countMeaningRows(t, database, `select count(*) from embeddings where split_part(id, '#', 1) = $1`, held.document); left != 2 {
		t.Errorf("the removals that gave up left %d of the document's 2 windows; want both, nothing removed", left)
	}

	// The control, on the other document, whose window the holder holds too.
	execMeaning(t, database.Pool, `drop trigger meaning_owner_removed on artifacts`)
	elapsed, err := remove("300ms", "9s", other.document)
	if err != nil || elapsed >= 300*time.Millisecond {
		t.Errorf("control: with the trigger dropped the removal answered %v after %s; want it at once", err, elapsed)
	} else {
		t.Logf("control: with the trigger dropped the removal beside the held window returned after %s", elapsed)
	}
	execMeaning(t, database.Pool, `create trigger meaning_owner_removed after delete on public.artifacts for each row
		when (old.kind = 'doc') execute function public.meaning_owner_removed()`)

	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := remove("300ms", "9s", held.document); err != nil {
		t.Fatalf("the removal once the holder let go: %v", err)
	}
	if left := countMeaningRows(t, database, `select (select count(*) from embeddings where split_part(id, '#', 1) = $1)
		+ (select count(*) from meaning_codes_document where owner_id = $1::uuid)
		+ (select count(*) from meaning_halfvecs where split_part(id, '#', 1) = $1)`, held.document); left != 0 {
		t.Errorf("the removal once the holder let go left %d windows, codes and half-precision rows; want none", left)
	}
}
