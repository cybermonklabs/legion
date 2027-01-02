package store

import (
	"context"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// ownerLockOfTheReleaseBefore is the statement at which a session of the release before this one
// waits for owners, which a roll runs beside this build.
const ownerLockOfTheReleaseBefore = `select locked_key from public.owner_lock('exclusive'::pg_catalog.text, $1::pg_catalog.int4, $2::pg_catalog.text[], 0::pg_catalog.float8, 0::pg_catalog.float8) as owner_lock`

// public.owner_lock, at which the release before this one waits, takes the keys of its owners in
// the order of their hashes, each once; this build's wait over owner keys (LockOwners) takes them in
// that order too, whatever the order in which each names them. With the first of two owners' keys
// held, the old wait queued behind it, and then this build's wait over the same two owners named
// the other way round, both end once the holder lets go, and neither in 40P01.
func TestAnOwnerKeyWaitTakesTwoOwnersInTheOrderOfTheReleaseBefore(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := testwait.Context(t)
	first, last := IssueOwner("ORDER-1"), IssueOwner("ORDER-2")
	var ordered bool
	if err := database.Pool.QueryRow(ctx, `select hashtext($1) < hashtext($2)`, first.LockKey(), last.LockKey()).Scan(&ordered); err != nil {
		t.Fatalf("compare the owners' hashes: %v", err)
	}
	if !ordered {
		first, last = last, first
	}
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	holder, old, current := begin(), begin(), begin()
	if err := LockOwners(ctx, holder, first); err != nil {
		t.Fatalf("hold %s: %v", first.Key, err)
	}
	queued := func(what string, tx pgx.Tx, answered chan error) {
		t.Helper()
		pid := BackendPID(tx)
		testwait.Until(t, what, func() (bool, bool) {
			select {
			case err := <-answered:
				t.Fatalf("%s answered %v before it waited", what, err)
			default:
			}
			waits := lockWaitQueued(t, holder, pid)
			return waits, waits
		})
	}
	oldWaited, currentWaited := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := old.Exec(ctx, ownerLockOfTheReleaseBefore, OwnerLockNamespace, []string{first.LockKey(), last.LockKey()})
		oldWaited <- err
	}()
	queued("the release before's wait for both owners", old, oldWaited)
	go func() { currentWaited <- LockOwners(ctx, current, last, first) }()
	queued("this build's wait for both owners, named the other way round", current, currentWaited)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let %s go: %v", first.Key, err)
	}
	for _, step := range []struct {
		what     string
		answered chan error
		tx       pgx.Tx
	}{{"the release before's wait", oldWaited, old}, {"this build's wait", currentWaited, current}} {
		err := testwait.Receive(t, step.what+" to answer", step.answered)
		if ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
			t.Fatalf("%s ended in a deadlock with the other: %v", step.what, err)
		}
		if err != nil {
			t.Fatalf("%s answered %v, want nil", step.what, err)
		}
		if err := step.tx.Commit(ctx); err != nil {
			t.Fatalf("commit after %s: %v", step.what, err)
		}
	}
}
