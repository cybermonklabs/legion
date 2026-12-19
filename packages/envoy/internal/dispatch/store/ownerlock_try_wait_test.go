package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTryOwnerLocksTellsAnOwnerLockFromARowItCouldNotTake: beside this build alone a writer that
// tries its owners (TryOwnerLocks) takes every owner whose advisory lock is free, whatever holds its
// row; beside an earlier build it tells an owner whose advisory lock another transaction holds
// (Locked) from one whose row another transaction holds, `for no key update` as that build's
// writers take it or `for share` as its Inbox does (Rows), and takes an owner no row stands for,
// which leaves that build's writers nothing to hold.
func TestTryOwnerLocksTellsAnOwnerLockFromARowItCouldNotTake(t *testing.T) {
	t.Parallel()
	for _, state := range []fleetState{fleetStateNamed(t, "no process registered"), fleetStateNamed(t, "a live process of an earlier build")} {
		for _, clause := range []string{"for no key update", "for share"} {
			t.Run(state.name+"/"+clause, func(t *testing.T) {
				s, owners := openFleetStore(t)
				state.seed(t, s)
				ctx := context.Background()
				holdRowWith(t, s, owners.issueA, clause)
				locker, err := s.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer locker.Rollback(ctx)
				if _, err := locker.Exec(ctx, ownerLock, OwnerLockNamespace, owners.issueB.LockKey()); err != nil {
					t.Fatalf("hold the owner lock of %s: %v", owners.issueB.LockKey(), err)
				}
				missing := IssueOwner("FLT-9")
				tx, err := s.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				try, err := TryOwnerLocks(ctx, tx, missing, owners.issueA, owners.issueB, owners.document)
				if err != nil {
					t.Fatal(err)
				}
				want := OwnerTry{Taken: []Owner{missing, owners.issueA, owners.document}, Locked: []Owner{owners.issueB}}
				if state.legacy {
					want = OwnerTry{Taken: []Owner{missing, owners.document}, Locked: []Owner{owners.issueB}, Rows: []Owner{owners.issueA}}
				}
				if !slices.Equal(try.Taken, want.Taken) || !slices.Equal(try.Locked, want.Locked) || !slices.Equal(try.Rows, want.Rows) {
					t.Errorf("TryOwnerLocks beside %s with the row held %s = taken %v, locked %v, rows %v; want taken %v, locked %v, rows %v",
						state.name, clause, lockKeys(try.Taken), lockKeys(try.Locked), lockKeys(try.Rows),
						lockKeys(want.Taken), lockKeys(want.Locked), lockKeys(want.Rows))
				}
			})
		}
	}
}

// TestWaitForOwnerRowsWaitsForAHeldRowOutsideAnyTransaction holds an issue's row, `for no key
// update` and `for share`, in a transaction that takes no owner lock, for more than two of a
// wait's tries, while a writer that found the row held waits for it (WaitForOwnerRows). The writer
// waits on the row's lock statement in tries none of whose transactions is open longer than
// SessionLockTry and a margin, answers only once the row is given back, and holds no row once it
// has. A wait whose context ends answers that end and leaves no backend waiting.
func TestWaitForOwnerRowsWaitsForAHeldRowOutsideAnyTransaction(t *testing.T) {
	// Not parallel: it bounds the age of the waiter's transactions over a 4.5 s hold.
	for _, clause := range []string{"for no key update", "for share"} {
		t.Run(clause, func(t *testing.T) {
			s, owners := openFleetStore(t)
			fleetStateNamed(t, "a live process of an earlier build").seed(t, s)
			holder := holdRowWith(t, s, owners.issueA, clause)
			const name = "dispatch-owner-row-wait-test"
			waited := make(chan error, 1)
			go func() {
				waited <- WaitForOwnerRows(WithHoldApplicationName(context.Background(), name), s.Pool, owners.issueA)
			}()
			watchRowWait(t, s, name, 4500*time.Millisecond, waited)
			if err := holder.Commit(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the row wait once the row is given back", waited); err != nil {
				t.Fatalf("the row wait after the release: %v", err)
			}
			if ownerRowHeld(t, s, owners.issueA) {
				t.Fatal("the row wait left the row it waited for held")
			}
		})
	}
	t.Run("cancelled", func(t *testing.T) {
		s, owners := openFleetStore(t)
		fleetStateNamed(t, "a live process of an earlier build").seed(t, s)
		holdRowWith(t, s, owners.issueA, "for no key update")
		const name = "dispatch-owner-row-cancel-test"
		ctx, cancel := context.WithCancel(WithHoldApplicationName(context.Background(), name))
		waited := make(chan error, 1)
		go func() { waited <- WaitForOwnerRows(ctx, s.Pool, owners.issueA) }()
		testwait.Until(t, "the row wait to queue behind the held row", func() (bool, bool) {
			var blocked bool
			if err := s.Pool.QueryRow(context.Background(), `
				select coalesce(bool_or(cardinality(pg_blocking_pids(pid)) > 0), false)
				from pg_stat_activity where datname = current_database() and application_name = $1`, name).Scan(&blocked); err != nil {
				t.Fatal(err)
			}
			return blocked, blocked
		})
		cancel()
		if err := testwait.Receive(t, "the cancelled row wait", waited); err == nil {
			t.Fatal("the cancelled row wait answered nil, want its context's end")
		}
		testwait.Until(t, "no backend of the cancelled row wait to wait", func() (bool, bool) {
			var left int
			if err := s.Pool.QueryRow(context.Background(), `
				select count(*) from pg_stat_activity
				where datname = current_database() and cardinality(pg_blocking_pids(pid)) > 0`).Scan(&left); err != nil {
				t.Fatal(err)
			}
			return left == 0, left == 0
		})
	})
}

// TestARowBeingDeletedIsWaitedForAndThenTakenOrGone: beside an earlier build, an issue's row that
// a transaction taking no owner lock is deleting - as a delete of that build takes it, row first -
// still stands for a read until the delete commits, so TryOwnerLocks answers it held (Rows), not
// missing, and WaitForOwnerRows waits for the deleting transaction outside any transaction of its
// own. Once the delete commits the row is gone and the next try answers the owner taken, as
// LockOwners locks no row that is gone; once it rolls back the next try takes the row.
func TestARowBeingDeletedIsWaitedForAndThenTakenOrGone(t *testing.T) {
	// Not parallel: it bounds the age of the waiter's transactions over a 3 s delete.
	for _, commits := range []bool{true, false} {
		name := map[bool]string{true: "the delete commits", false: "the delete rolls back"}[commits]
		t.Run(name, func(t *testing.T) {
			s, owners := openFleetStore(t)
			fleetStateNamed(t, "a live process of an earlier build").seed(t, s)
			ctx := context.Background()
			deleter, err := s.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = deleter.Rollback(context.Background()) })
			if _, err := deleter.Exec(ctx, `delete from issues where key = $1`, owners.issueB.Key); err != nil {
				t.Fatalf("delete %s: %v", owners.issueB.Key, err)
			}
			try := tryOwnersOnce(t, s, owners.issueB)
			if !slices.Equal(try.Rows, []Owner{owners.issueB}) || len(try.Taken) > 0 || len(try.Locked) > 0 {
				t.Fatalf("TryOwnerLocks of a row being deleted = taken %v, locked %v, rows %v; want it held (rows)",
					lockKeys(try.Taken), lockKeys(try.Locked), lockKeys(try.Rows))
			}
			const waiter = "dispatch-owner-row-delete-test"
			waited := make(chan error, 1)
			go func() {
				waited <- WaitForOwnerRows(WithHoldApplicationName(context.Background(), waiter), s.Pool, owners.issueB)
			}()
			watchRowWait(t, s, waiter, 3*time.Second, waited)
			end := deleter.Rollback
			if commits {
				end = deleter.Commit
			}
			if err := end(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the row wait once the delete ended", waited); err != nil {
				t.Fatalf("the row wait after the delete ended: %v", err)
			}
			again := tryOwnersOnce(t, s, owners.issueB)
			if !slices.Equal(again.Taken, []Owner{owners.issueB}) || len(again.Rows) > 0 || len(again.Locked) > 0 {
				t.Fatalf("TryOwnerLocks once %s = taken %v, locked %v, rows %v; want it taken",
					name, lockKeys(again.Taken), lockKeys(again.Locked), lockKeys(again.Rows))
			}
		})
	}
}

// tryOwnersOnce runs TryOwnerLocks of owners in a transaction of its own, rolled back at once.
func tryOwnersOnce(t *testing.T, s *Store, owners ...Owner) OwnerTry {
	t.Helper()
	ctx := context.Background()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	try, err := TryOwnerLocks(ctx, tx, owners...)
	if err != nil {
		t.Fatal(err)
	}
	return try
}

// TestAnOwnerRowReadinessTryBoundsSuccessiveLockWaits queues a raw row waiter W1 behind H, then
// readiness behind W1. After readiness has spent a second waiting for the tuple lock, H commits
// and W1 keeps the row for three more seconds. The same SELECT can then wait for W1's xid:
// lock_timeout alone would restart its timer. statement_timeout bounds that entire try instead.
func TestAnOwnerRowReadinessTryBoundsSuccessiveLockWaits(t *testing.T) {
	// Not parallel: watchRowWait bounds transaction ages during successive 1 s and 3 s row waits.
	s, owners := openFleetStore(t)
	ctx := context.Background()
	h := holdRowWith(t, s, owners.issueA, "for no key update")
	w1, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer w1.Rollback(ctx)
	var pid uint32
	if err := w1.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	granted := make(chan error, 1)
	go func() {
		_, err := w1.Exec(ctx, `select key from issues where key = $1 for no key update`, owners.issueA.Key)
		granted <- err
	}()
	testwait.Until(t, "W1 to queue behind H", func() (bool, bool) {
		var queued bool
		if err := s.Pool.QueryRow(ctx, `select cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return queued, queued
	})
	const name = "dispatch-readiness-successive-locks"
	done := make(chan error, 1)
	go func() {
		done <- WaitForOwnerRows(WithHoldApplicationName(ctx, name), s.Pool, owners.issueA)
	}()
	testwait.Until(t, "readiness to queue behind W1", func() (bool, bool) {
		var queued bool
		if err := s.Pool.QueryRow(ctx, `
			select exists (select from pg_stat_activity
			where datname = current_database() and application_name = $1
			  and cardinality(pg_blocking_pids(pid)) > 0)`, name).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return queued, queued
	})
	watchRowWait(t, s, name, time.Second, done)
	if err := h.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "W1 to acquire the row", granted); err != nil {
		t.Fatal(err)
	}
	watchRowWait(t, s, name, 3*time.Second, done)
	if err := w1.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "readiness after W1 commits", done); err != nil {
		t.Fatal(err)
	}
}

// TestAnOwnerRowWaitBehindReadersInTurnEndsEachTryAtItsOwnBound: an earlier build's Inbox readers
// hold an issue's row `for share` in turn, each for about 1.5 s, each taking it half a second before
// the one before it lets go (readersInTurn), so the row stays held for 4.5 s while no reader holds
// it for SessionLockTry. An exclusive row statement waits on each reader's transaction in turn, a
// lock wait of its own each, every one shorter than SessionLockTry.
//
// The control runs that statement under its try's lock_timeout alone: lock_timeout bounds each of
// those waits apart and starts again at the next, so the statement is never ended by it and is open
// past SessionLockTry and a margin until the last reader lets go. The row wait (WaitForOwnerRows)
// bounds each try whole by its own statement_timeout: no implicit transaction of it is open past
// SessionLockTry and a margin while the readers hold the row in turn, it answers only once the last
// one has let go, and it holds no row once it has.
func TestAnOwnerRowWaitBehindReadersInTurnEndsEachTryAtItsOwnBound(t *testing.T) {
	// Not parallel: it bounds the age of the waiter's transactions over the readers' 4.5 s.
	t.Run("the row wait", func(t *testing.T) {
		s, owners := openFleetStore(t)
		first := holdRowWith(t, s, owners.issueA, "for share")
		const name = "dispatch-owner-row-readers-in-turn"
		waited := make(chan error, 1)
		go func() {
			waited <- WaitForOwnerRows(WithHoldApplicationName(context.Background(), name), s.Pool, owners.issueA)
		}()
		awaitRowWaiter(t, s, name, 0)
		readersInTurn(t, s, owners.issueA, first, func(span time.Duration) { watchRowWait(t, s, name, span, waited) })
		if err := testwait.Receive(t, "the row wait once the last reader let go", waited); err != nil {
			t.Fatalf("the row wait after the readers: %v", err)
		}
		if ownerRowHeld(t, s, owners.issueA) {
			t.Fatal("the row wait left the row it waited for held")
		}
	})
	t.Run("lock_timeout alone, the control", func(t *testing.T) {
		s, owners := openFleetStore(t)
		first := holdRowWith(t, s, owners.issueA, "for share")
		const name = "dispatch-owner-row-readers-control"
		conn, err := s.Pool.pool.Acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		type answer struct {
			err  error
			took time.Duration
		}
		answered := make(chan answer, 1)
		go func() {
			started := time.Now()
			batch := &pgx.Batch{}
			batch.Queue(sessionLockTryBound, sessionLockTryTimeout)
			batch.Queue(sessionLockTryName, name)
			batch.Queue(ownerLockExclusive.rowLocks[OwnerIssue], []string{owners.issueA.Key})
			err := conn.SendBatch(context.Background(), batch).Close()
			answered <- answer{err, time.Since(started)}
		}()
		awaitRowWaiter(t, s, name, 0)
		readersInTurn(t, s, owners.issueA, first, func(span time.Duration) {
			testwait.Span(t, span, "the readers hand the row on in turn on the clock, the stimulus the control's lock_timeout is measured against; nothing of the control's statement shows a turn has passed")
		})
		got := testwait.Receive(t, "the control's row statement once the last reader let go", answered)
		if bound := SessionLockTry + 250*time.Millisecond; got.err != nil || got.took < bound {
			t.Fatalf("the row statement under lock_timeout alone answered %v after %s; want it to take the row after %s or more, never ended by its lock_timeout, or the readers' turns do not test the try's own bound",
				got.err, got.took, bound)
		}
	})
}

// readersInTurn holds owner's row `for share`, as an earlier build's Inbox reads it, in turn with
// first, which holds it already: each next reader takes it a second after the one before it did
// and that one lets go half a second later, four readers in all, the last letting go 4.5 s from now.
// No reader holds the row for SessionLockTry, and the row is never free until the last lets go.
// between runs for each half second between two steps, observing the waiter.
func readersInTurn(t *testing.T, s *Store, owner Owner, first interface{ Commit(context.Context) error }, between func(time.Duration)) {
	t.Helper()
	const readers, half = 4, 500 * time.Millisecond
	held := first
	between(2 * half)
	for range readers - 1 {
		next := holdRowWith(t, s, owner, "for share")
		between(half)
		if err := held.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		held = next
		between(half)
	}
	between(half)
	if err := held.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// awaitRowWaiter waits for a backend named name to wait behind another transaction, behind the
// backend holder where holder is not 0.
func awaitRowWaiter(t *testing.T, s *Store, name string, holder uint32) {
	t.Helper()
	testwait.Until(t, "the row wait to queue behind the row's holder", func() (bool, bool) {
		var blocked bool
		if err := s.Pool.QueryRow(context.Background(), `
			select coalesce(bool_or(cardinality(pg_blocking_pids(pid)) > 0 and ($2 = 0 or $2 = any(pg_blocking_pids(pid)))), false)
			from pg_stat_activity where datname = current_database() and application_name = $1`, name, holder).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
}

// TestAnOwnerRowWaitTakesItsRowsInOrderOneAtATime: the rows of two issues are each held by a
// transaction of its own that takes no owner lock, as an earlier build's writers hold them. A wait
// for both, named in the reverse of their order, waits first behind the row of the issue whose key
// sorts first, the order a transaction takes them in (ownerRowWaits); once that row is given back
// it waits behind the other holding nothing, so another transaction takes the first row meanwhile
// without waiting. Once both are given back it answers, holding neither.
func TestAnOwnerRowWaitTakesItsRowsInOrderOneAtATime(t *testing.T) {
	t.Parallel()
	s, owners := openFleetStore(t)
	first := holdRowWith(t, s, owners.issueA, "for no key update")
	second := holdRowWith(t, s, owners.issueB, "for no key update")
	const name = "dispatch-owner-row-order-test"
	waited := make(chan error, 1)
	go func() {
		waited <- WaitForOwnerRows(WithHoldApplicationName(context.Background(), name), s.Pool, owners.issueB, owners.issueA)
	}()
	awaitRowWaiter(t, s, name, holderBackend(t, first))
	if err := first.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	awaitRowWaiter(t, s, name, holderBackend(t, second))
	if ownerRowHeld(t, s, owners.issueA) {
		t.Fatalf("the row wait holds %s's row while it waits behind %s's", owners.issueA.Key, owners.issueB.Key)
	}
	select {
	case err := <-waited:
		t.Fatalf("the row wait answered %v while %s's row was held", err, owners.issueB.Key)
	default:
	}
	if err := second.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the row wait once both rows are given back", waited); err != nil {
		t.Fatalf("the row wait after both holders: %v", err)
	}
	if ownerRowHeld(t, s, owners.issueA) || ownerRowHeld(t, s, owners.issueB) {
		t.Fatal("the row wait left a row it waited for held")
	}
}

// holderBackend is the backend of holder, a transaction holdRowWith answered.
func holderBackend(t *testing.T, holder interface{ Commit(context.Context) error }) uint32 {
	t.Helper()
	var pid uint32
	if err := holder.(pgx.Tx).QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid
}

// TestAnOwnerRowWaitEndsAtItsCallersDeadline: a row wait whose context's deadline is nearer than
// SessionLockTry bounds its last try by what is left of it, and answers that deadline once it has
// passed, not before and not a try later; no backend of it is left waiting.
func TestAnOwnerRowWaitEndsAtItsCallersDeadline(t *testing.T) {
	t.Parallel()
	s, owners := openFleetStore(t)
	holdRowWith(t, s, owners.issueA, "for no key update")
	const span = 700 * time.Millisecond
	// The clock starts before the context, whose deadline then falls at least span after it.
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), span)
	defer cancel()
	err := WaitForOwnerRows(ctx, s.Pool, owners.issueA)
	took := time.Since(started)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the row wait past its deadline answered %v, want its context's deadline", err)
	}
	if took < span || took >= span+SessionLockTry/2 {
		t.Fatalf("the row wait answered its deadline of %s after %s", span, took)
	}
	testwait.Until(t, "no backend of the row wait to wait", func() (bool, bool) {
		var left int
		if err := s.Pool.QueryRow(context.Background(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and cardinality(pg_blocking_pids(pid)) > 0`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left == 0, left == 0
	})
}
