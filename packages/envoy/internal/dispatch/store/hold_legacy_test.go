package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// TestAHeldTransactionWaitsOutsideForAnOwnerRowAnEarlierBuildHolds: beside an earlier build, a
// transaction that takes no owner lock - as that build's writers and its Inbox take an owner - holds
// the row of an owner a held transaction holds, for more than two of a wait's tries. The held
// transaction's original owner call tries the row, finds it held, rolls back and waits for
// it outside any transaction, one row at a time and in the row lock its owner's level takes, so no
// transaction of the waiter is open past SessionLockTry and a margin and no wait-for cycle forms;
// once the row is given back the hold is taken again, its own owner lock inside the transaction
// returns at once, and its write commits. An exclusive hold waits for a `for share` holder too; a
// shared one waits for a `for no key update` holder.
func TestAHeldTransactionWaitsOutsideForAnOwnerRowAnEarlierBuildHolds(t *testing.T) {
	// Not parallel: it bounds the age of the waiter's transactions over a 5.5 s hold.
	for _, row := range []struct {
		name, clause string
		shared       bool
	}{
		{"exclusive behind for no key update", "for no key update", false},
		{"exclusive behind for share", "for share", false},
		{"shared behind for no key update", "for no key update", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, owners := openFleetStore(t)
			fleetStateNamed(t, "a live process of an earlier build").seed(t, s)
			holder := holdRowWith(t, s, owners.issueA, row.clause)
			const name = "dispatch-held-legacy-row-test"
			ctx := WithHoldApplicationName(poolguard.WithTransactionTracking(context.Background()), name)
			done := make(chan error, 1)
			go func() { done <- heldOwnerWrite(ctx, s, owners.issueA, row.shared) }()
			watchRowWait(t, s, name, 5500*time.Millisecond, done)
			requireNoHeldWaitCycle(t, s, "while the row is held")
			if err := holder.Commit(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the held write once the row is given back", done); err != nil {
				t.Fatalf("the held write after the release: %v", err)
			}
		})
	}
}

// heldOwnerWrite holds owner before its transaction begins, takes its lock again inside it as the
// held writer does, writes the owner's row and commits.
func heldOwnerWrite(ctx context.Context, s *Store, owner Owner, shared bool) error {
	_, err := RetryHeld(ctx, s.Pool, func() (struct{}, error) {
		return struct{}{}, heldOwnerWriteOnce(ctx, s, owner, shared)
	})
	return err
}

// heldOwnerWriteOnce releases its transaction before a legacy-row wait retries it.
func heldOwnerWriteOnce(ctx context.Context, s *Store, owner Owner, shared bool) error {
	step := HoldOwners(owner)
	if shared {
		step = HoldOwnersShared(owner)
	}
	tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, step)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if shared {
		err = LockOwnersShared(ctx, tx, owner)
	} else {
		err = LockOwner(ctx, tx, owner)
	}
	if err != nil {
		return err
	}
	if !shared {
		if _, err := tx.Exec(ctx, `update issues set title = title where key = $1`, owner.Key); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// TestAHeldTransactionWhoseRowWaitIsCancelledLeavesNothingBehind: a hold waiting outside its
// transaction for an owner row an earlier build's writer holds answers its context's end, and
// leaves no backend waiting, no advisory lock held and every connection of the pool given back.
func TestAHeldTransactionWhoseRowWaitIsCancelledLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	s, owners := openFleetStore(t)
	fleetStateNamed(t, "a live process of an earlier build").seed(t, s)
	holdRowWith(t, s, owners.issueA, "for no key update")
	acquired := s.Pool.pool.Stat().AcquiredConns()
	const name = "dispatch-held-legacy-cancel-test"
	ctx, cancel := context.WithCancel(WithHoldApplicationName(poolguard.WithTransactionTracking(context.Background()), name))
	done := make(chan error, 1)
	go func() { done <- heldOwnerWrite(ctx, s, owners.issueA, false) }()
	testwait.Until(t, "the held write to wait for the row", func() (bool, bool) {
		var blocked bool
		if err := s.Pool.QueryRow(context.Background(), `
			select coalesce(bool_or(cardinality(pg_blocking_pids(pid)) > 0), false)
			from pg_stat_activity where datname = current_database() and application_name = $1`, name).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	cancel()
	if err := testwait.Receive(t, "the cancelled held write", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("the cancelled held write answered %v, want its context's end", err)
	}
	testwait.Until(t, "nothing of the cancelled hold to remain", func() (string, bool) {
		var waiting, advisory int
		if err := s.Pool.QueryRow(context.Background(), `
			select (select count(*) from pg_stat_activity where datname = current_database() and cardinality(pg_blocking_pids(pid)) > 0),
			       (select count(*) from pg_locks where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database()))`).Scan(&waiting, &advisory); err != nil {
			t.Fatal(err)
		}
		left := s.Pool.pool.Stat().AcquiredConns()
		return fmt.Sprintf("waiting %d advisory %d acquired %d", waiting, advisory, left),
			waiting == 0 && advisory == 0 && left <= acquired
	})
}

// TestAHeldTransactionBesideThisBuildAloneTriesNoRow: with no earlier build in the fleet a held
// transaction's takeover reads the fleet in its one round trip and sends no row statement, so a
// hold costs what it cost before any earlier build was ever accounted for.
func TestAHeldTransactionBesideThisBuildAloneTriesNoRow(t *testing.T) {
	t.Parallel()
	s, owners := openFleetStore(t)
	var rowStatements, batches atomic.Int64
	traced := tracedFleetPool(t, s, func(sql string) {
		if strings.Contains(sql, " skip locked") || strings.HasSuffix(strings.TrimSpace(sql), `collate "C" for no key update`) {
			rowStatements.Add(1)
		}
	}, &batches)
	ctx := poolguard.WithTransactionTracking(context.Background())
	tx, err := traced.BeginHolding(ctx, pgx.TxOptions{}, HoldOwners(owners.issueA, owners.issueB))
	if err != nil {
		t.Fatal(err)
	}
	// The owners' order, one try for each of their two keys, and the takeover.
	if got := batches.Load(); got != 4 {
		t.Fatalf("the hold of two owners sent %d batches, want 4: the order, a try per key and one takeover", got)
	}
	defer tx.Rollback(context.Background())
	if err := LockOwners(ctx, tx, owners.issueA, owners.issueB); err != nil {
		t.Fatal(err)
	}
	if got := rowStatements.Load(); got != 0 {
		t.Fatalf("the held transaction sent %d row statements beside this build alone, want none", got)
	}
}

// requireNoHeldWaitCycle fails t if the wait-for graph of s's database holds a cycle.
func requireNoHeldWaitCycle(t *testing.T, s *Store, when string) {
	t.Helper()
	rows, err := s.Pool.Query(context.Background(), `select pid, pg_blocking_pids(pid) from pg_stat_activity where datname = current_database()`)
	if err != nil {
		t.Fatal(err)
	}
	waitsOn := map[int32][]int32{}
	for rows.Next() {
		var pid int32
		var blockers []int32
		if err := rows.Scan(&pid, &blockers); err != nil {
			t.Fatal(err)
		}
		waitsOn[pid] = blockers
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	state := map[int32]int{}
	var walk func(pid int32)
	walk = func(pid int32) {
		state[pid] = 1
		for _, next := range waitsOn[pid] {
			switch state[next] {
			case 1:
				t.Fatalf("%s, backend %d waits on %d, which waits back on it: a deadlock", when, pid, next)
			case 0:
				walk(next)
			}
		}
		state[pid] = 2
	}
	for pid := range waitsOn {
		if state[pid] == 0 {
			walk(pid)
		}
	}
}

// tracedFleetPool is a pool of its own onto s's database whose every statement, alone or in a
// batch, saw sees, and whose every batch batches counts.
func tracedFleetPool(t *testing.T, s *Store, saw func(sql string), batches *atomic.Int64) *Pool {
	t.Helper()
	config := s.Pool.pool.Config().Copy()
	config.ConnConfig.Tracer = statementTracer{saw: saw, batches: batches}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return NewPool(pool)
}

type statementTracer struct {
	saw     func(sql string)
	batches *atomic.Int64
}

func (s statementTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.saw(data.SQL)
	return ctx
}

func (statementTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s statementTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	s.batches.Add(1)
	return ctx
}

func (s statementTracer) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	s.saw(data.SQL)
}

func (statementTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// watchRowWait samples, every 50 ms for span, the backends named name: it fails t unless one of
// them waits behind another transaction, if any transaction of theirs is open for
// SessionLockTry and a margin or longer, or if the wait answers (waited) before span ends.
func watchRowWait(t *testing.T, s *Store, name string, span time.Duration, waited <-chan error) {
	t.Helper()
	end := time.Now().Add(span)
	longest, waiting := time.Duration(0), false
	for time.Now().Before(end) {
		var age *time.Duration
		var blocked bool
		if err := s.Pool.QueryRow(context.Background(), `
			select max(clock_timestamp() - xact_start), coalesce(bool_or(cardinality(pg_blocking_pids(pid)) > 0), false)
			from pg_stat_activity where datname = current_database() and application_name = $1`, name).Scan(&age, &blocked); err != nil {
			t.Fatal(err)
		}
		if age != nil {
			longest = max(longest, *age)
		}
		waiting = waiting || blocked
		testwait.Quiet(t, "the row wait's answer while the row is held", waited, 50*time.Millisecond,
			"the row wait's backends are sampled at this pace while the row is held; an answer is the one sign the wait stopped, and nothing reports a wait that goes on")
	}
	if !waiting {
		t.Fatal("the row wait never queued behind the held row")
	}
	if bound := SessionLockTry + 250*time.Millisecond; longest >= bound {
		t.Fatalf("a try of the row wait was open %s, want under %s", longest, bound)
	}
}

// holdRowWith holds owner's row with clause in a transaction of its own that takes no owner lock,
// as a writer or the Inbox of an earlier build holds it, rolled back when t ends.
func holdRowWith(t *testing.T, s *Store, owner Owner, clause string) interface {
	Commit(context.Context) error
} {
	t.Helper()
	ctx := context.Background()
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	table, column := ownerRowTable(owner)
	if _, err := holder.Exec(ctx, `select 1 from `+table+` where `+column+`::text = $1 `+clause, owner.Key); err != nil {
		t.Fatalf("hold the row of %s %s: %v", owner.LockKey(), clause, err)
	}
	return holder
}

// TestAKeyOnlyHoldMarksItsSavepointsAndRequiresFullRollback covers a held transaction whose
// owner lock is in a nested transaction under a hold of room keys only. The owner call reports
// a busy legacy row without waiting. Rolling back only that savepoint is not enough to permit
// readiness: Wait refuses until the outer transaction has given back the held connection.
func TestAKeyOnlyHoldMarksItsSavepointsAndRequiresFullRollback(t *testing.T) {
	t.Parallel()
	s, owners := openFleetStore(t)
	fleetStateNamed(t, "a live process of an earlier build").seed(t, s)
	holder := holdRowWith(t, s, owners.issueA, "for no key update")
	ctx := poolguard.WithTransactionTracking(context.Background())
	tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldKeys(RoomKey(owners.document.Key)))
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	nested, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = fmt.Errorf("nested owner read: %w", LockOwner(ctx, nested, owners.issueA))
	var busy *HoldRowsBusy
	if !errors.As(err, &busy) {
		t.Fatalf("a key-only hold's nested owner call answered %v, want HoldRowsBusy", err)
	}
	if err := nested.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := busy.Wait(ctx, s.Pool); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("readiness inside the outer transaction answered %v, want ErrNestedAcquire", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := busy.Wait(ctx, s.Pool); err != nil {
		t.Fatalf("readiness after full rollback and holder release: %v", err)
	}
}

// TestABusyAnotherContextRecordedIsNoBusyOfThisOne: beside an earlier build whose writer holds an
// issue's row, a held transaction of one context (A) finds the row busy and answers a HoldRowsBusy,
// which an error of A's carries on - as a document room that failed keeps its cause for every later
// caller of the room to read. A retry under another context (B) whose attempt answers that error
// takes it as an ordinary error: it runs the attempt once and answers the error at once, waiting
// for no row, though the row is still held. Only A reads its own busy back (BusyOf), and only once;
// a context the pool does not track reads none.
func TestABusyAnotherContextRecordedIsNoBusyOfThisOne(t *testing.T) {
	t.Parallel()
	s, owners := openFleetStore(t)
	fleetStateNamed(t, "a live process of an earlier build").seed(t, s)
	holdRowWith(t, s, owners.issueA, "for no key update")
	a := poolguard.WithTransactionTracking(context.Background())
	tx, err := s.Pool.BeginHolding(a, pgx.TxOptions{}, HoldOwners(owners.issueA))
	if err != nil {
		t.Fatal(err)
	}
	failed := fmt.Errorf("the document room failed: %w", LockOwner(a, tx, owners.issueA))
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	var recorded *HoldRowsBusy
	if !errors.As(failed, &recorded) {
		t.Fatalf("the held owner call beside a held row answered %v, want a HoldRowsBusy", failed)
	}
	b, cancel := context.WithTimeout(poolguard.WithTransactionTracking(context.Background()), 2*SessionLockTry)
	defer cancel()
	attempts := 0
	_, err = RetryHeld(b, s.Pool, func() (struct{}, error) {
		attempts++
		return struct{}{}, failed
	})
	if attempts != 1 || err != failed {
		t.Fatalf("a retry under another context ran %d attempts and answered %v; want one attempt answering the carried error %v as it is",
			attempts, err, failed)
	}
	if _, ok := BusyOf(b, failed); ok {
		t.Fatal("BusyOf took context A's busy for context B's")
	}
	if _, ok := BusyOf(context.Background(), failed); ok {
		t.Fatal("BusyOf took a busy for a context the pool does not track")
	}
	if busy, ok := BusyOf(a, failed); !ok || busy != recorded {
		t.Fatalf("BusyOf of context A's own busy = %v, %t; want %v", busy, ok, recorded)
	}
	if _, ok := BusyOf(a, failed); ok {
		t.Fatal("BusyOf answered context A's busy a second time")
	}
}

// TestAHeldTransactionOfAnUntrackedContextTakesTheRowAsBefore: beside an earlier build whose writer
// holds an issue's row, a held transaction of a context the pool does not track, whose caller
// could not tell its own busy from another's (BusyOf), takes the row at its owner call as every
// transaction did before: it waits for the holder and takes the row once it is given back.
func TestAHeldTransactionOfAnUntrackedContextTakesTheRowAsBefore(t *testing.T) {
	t.Parallel()
	s, owners := openFleetStore(t)
	fleetStateNamed(t, "a live process of an earlier build").seed(t, s)
	holder := holdRowWith(t, s, owners.issueA, "for no key update")
	ctx := context.Background()
	tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldOwners(owners.issueA))
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var pid uint32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	locked := make(chan error, 1)
	go func() { locked <- LockOwner(ctx, tx, owners.issueA) }()
	testwait.Until(t, "the untracked held transaction's owner call to wait for the row", func() (bool, bool) {
		var blocked bool
		if err := s.Pool.QueryRow(context.Background(), `select cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the owner call once the row is given back", locked); err != nil {
		t.Fatalf("the untracked held transaction's owner call answered %v, want the row taken", err)
	}
}

// TestCommittedSinceCountsTheCommitsOfTheContextsOwnTransactions: CommittedSince answers whether a
// transaction the pool opened under a context committed after a mark of that context (MarkCommits):
// not for a rollback, a statement run alone on the pool, a savepoint's release, a commit that
// failed, or a commit under another context; yes once a plain or a held transaction of the context
// commits, and no again from a new mark. A context the pool does not track, and a mark of another
// context, answer yes, since nothing says no commit happened.
func TestCommittedSinceCountsTheCommitsOfTheContextsOwnTransactions(t *testing.T) {
	t.Parallel()
	s, owners := openFleetStore(t)
	ctx := poolguard.WithTransactionTracking(context.Background())
	other := poolguard.WithTransactionTracking(context.Background())
	run := func(ctx context.Context, end func(pgx.Tx) error) {
		t.Helper()
		tx, err := s.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		_ = end(tx)
	}
	mark := MarkCommits(ctx)
	run(ctx, func(tx pgx.Tx) error { return tx.Rollback(ctx) })
	if _, err := s.Pool.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	run(other, func(tx pgx.Tx) error { return tx.Commit(other) })
	run(ctx, func(tx pgx.Tx) error {
		nested, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := nested.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return tx.Rollback(ctx)
	})
	run(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select 1 / 0`); err == nil {
			t.Fatal("a division by zero answered no error")
		}
		if err := tx.Commit(ctx); err == nil {
			t.Fatal("the commit of a failed transaction answered no error")
		}
		return nil
	})
	if CommittedSince(ctx, mark) {
		t.Fatal("CommittedSince answered true with no transaction of the context committed")
	}
	run(ctx, func(tx pgx.Tx) error { return tx.Commit(ctx) })
	if !CommittedSince(ctx, mark) {
		t.Fatal("CommittedSince answered false after the context's transaction committed")
	}
	mark = MarkCommits(ctx)
	if CommittedSince(ctx, mark) {
		t.Fatal("CommittedSince answered true for a new mark")
	}
	held, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldKeys(RoomKey(owners.document.Key)))
	if err != nil {
		t.Fatal(err)
	}
	if err := held.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !CommittedSince(ctx, mark) {
		t.Fatal("CommittedSince answered false after the context's held transaction committed")
	}
	if !CommittedSince(context.Background(), MarkCommits(context.Background())) {
		t.Fatal("CommittedSince answered false for a context the pool does not track")
	}
	if !CommittedSince(ctx, MarkCommits(other)) {
		t.Fatal("CommittedSince answered false for a mark of another context")
	}
}
