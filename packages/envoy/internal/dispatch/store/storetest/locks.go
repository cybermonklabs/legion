package storetest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// The waits below end on the fact each waits for, and their one bound is the test binary's
// deadline less testwait's margin (testwait.Until): a call that a loaded machine starts or
// queues late still ends the wait, and one that never queues fails the test by name, with what was
// last read, before go test's alarm. Each must run on the test's own goroutine, since it can fail
// the test.

// CountLockWaits counts the sessions of database waiting on a lock whose statement matches the LIKE
// pattern like, read from pg_locks (lockwaittest.Waiting, whose package comment says why not from
// the wait event). It reads through the pool, never through a transaction: a transaction's first
// read of pg_stat_activity freezes the view for the rest of it, and a poll inside one spins until
// it times out. It returns its error rather than failing the test, so a hook running off the
// test's goroutine, such as a settlement's, can report it and let the code under test go on.
func CountLockWaits(ctx context.Context, database *store.Store, like string) (int, error) {
	var waiting int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from pg_stat_activity
		where datname = current_database() and `+lockwaittest.Waiting+` and query like $1
	`, like).Scan(&waiting); err != nil {
		return 0, fmt.Errorf("inspect database locks: %w", err)
	}
	return waiting, nil
}

// OwnerLockWaiters counts the backends of database waiting on an owner lock (the statements
// store.LockOwner and LockOwnersShared run, which name their result owner_lock), and how many of
// them hold a transaction id while they wait: every writer takes its owner's lock in its read
// phase, before its first write, so a waiter holding a transaction id is holding one open behind
// the lock. The caller's own backend is left out. It reads through the pool, as CountLockWaits
// does and for the same reason.
func OwnerLockWaiters(t testing.TB, database *store.Store) (waiting, holdingXid int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), count(*) filter (where backend_xid is not null)
		from pg_stat_activity
		where datname = current_database() and `+lockwaittest.WaitingOn("advisory")+`
		  and query like '%owner_lock%' and pid <> pg_backend_pid()
	`).Scan(&waiting, &holdingXid); err != nil {
		t.Fatalf("read pg_stat_activity and pg_locks: %v", err)
	}
	return waiting, holdingXid
}

// AwaitOwnerLockWaiter waits for a backend to wait on an owner lock (OwnerLockWaiters) and answers
// how many of the waiters hold a transaction id. It returns the call's answer and true when the
// call under test answers on answered before any backend waited, as WaitForQueuedBehind does: such
// a call never waited for the lock the test holds, and the caller fails with what it answered.
// what names that call, for the failure when the test binary's deadline comes first.
func AwaitOwnerLockWaiter[T any](t testing.TB, database *store.Store, what string, answered <-chan T) (T, bool, int) {
	t.Helper()
	type seen struct {
		answer              T
		early               bool
		waiting, holdingXid int
	}
	got := testwait.Until(t, what+" to wait on an owner lock, or to answer (the owner-lock waiters last read)", func() (seen, bool) {
		select {
		case early := <-answered:
			return seen{answer: early, early: true}, true
		default:
		}
		waiting, holdingXid := OwnerLockWaiters(t, database)
		return seen{waiting: waiting, holdingXid: holdingXid}, waiting > 0
	})
	return got.answer, got.early, got.holdingXid
}

// waitingBehindHolder is the recursive CTE naming, as waiting(pid), every backend queued behind a
// lock the current transaction owns, directly or behind an earlier waiter.
const waitingBehindHolder = `
	with recursive waiting(pid) as (
		select pid from pg_locks
		where not granted and pg_backend_pid() = any(pg_blocking_pids(pid))
		union
		select blocked.pid from pg_locks blocked, waiting
		where not blocked.granted and waiting.pid = any(pg_blocking_pids(blocked.pid))
	)
`

// WaitForLockWaiters waits for want backends to queue behind a lock holder's transaction owns,
// directly or behind an earlier waiter (a second row-lock waiter is blocked by the first, which
// holds the tuple lock), and returns how many it saw then, at least want. It polls through
// holder's own connection: the code under test can drain the shared pool while it waits on that
// lock, and a poll that needed a pool connection of its own would deadlock with it once the pool is
// exhausted. It reads pg_locks, not pg_stat_activity, whose view is frozen for the rest of a
// transaction once read. It counts every backend behind the holder, a background document
// settlement's among them; a test that must know the call under test is the one waiting watches
// that call's backend instead (QueuedBehind).
func WaitForLockWaiters(t testing.TB, holder pgx.Tx, want int) int {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d backends to queue behind the held lock (the count last read)", want), func() (int, bool) {
		count, err := LockWaiters(context.Background(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return count, count >= want
	})
}

// LockWaiters counts the backends queued behind a lock holder's transaction owns, as
// WaitForLockWaiters counts them, through holder's own connection. It fails no test, so a
// goroutine other than the test's can read it and hand the count to the test's goroutine.
func LockWaiters(ctx context.Context, holder pgx.Tx) (int, error) {
	var count int
	if err := holder.QueryRow(ctx, waitingBehindHolder+`select count(*) from waiting`).Scan(&count); err != nil {
		return 0, fmt.Errorf("inspect database locks: %w", err)
	}
	return count, nil
}

// QueuedBehind reports whether the backend pid waits on a lock holder's transaction owns,
// directly or behind an earlier waiter, as WaitForLockWaiters counts them, and reads through
// holder's own connection for the same reason. Watching one backend rather than counting them is
// what tells the call under test from any other session queued on the same lock: an issue's
// document settlement locks the issue's row too (docs/solutions/testing/a-lock-wait-test-watches-
// the-pid-of-the-call-under-test-and-its-mutant-fires-only-on-that-call-INFRA-260.md).
func QueuedBehind(ctx context.Context, holder pgx.Tx, pid uint32) (bool, error) {
	var queued bool
	if err := holder.QueryRow(ctx, waitingBehindHolder+`select exists (select 1 from waiting where pid = $1)`, pid).Scan(&queued); err != nil {
		return false, fmt.Errorf("inspect database locks: %w", err)
	}
	return queued, nil
}

// WaitForQueuedBehind waits until the backend pid, the one connection a call under test runs on,
// queues behind a lock holder's transaction owns (QueuedBehind), polling through holder's own
// connection. It returns the call's answer and true if the call answers on answered before its
// backend has queued: such a call never waited on the lock, and the caller fails with what it
// answered. It fails the test if neither ever happens, naming the locks the caller's backend
// waited for at the last try and the backends that blocked each (LockWaitsOf).
func WaitForQueuedBehind[T any](t testing.TB, holder pgx.Tx, pid uint32, answered <-chan T) (T, bool) {
	t.Helper()
	var answer T
	var early bool
	ctx := context.Background()
	testwait.Until(t, fmt.Sprintf("backend %d to queue behind the lock, or its call to answer", pid), func() (string, bool) {
		select {
		case answer = <-answered:
			early = true
			return "answered", true
		default:
		}
		queued, err := QueuedBehind(context.Background(), holder, pid)
		if err != nil {
			t.Fatal(err)
		}
		if queued {
			return "queued", true
		}
		waits, err := LockWaitsOf(ctx, holder, pid)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("not queued behind the holder and not answered; backend %d waits for: %s", pid, waits), false
	})
	return answer, early
}

// LockWaitsOf names each lock the backend pid waits for, by its type and mode, and the backends
// that block it (pg_blocking_pids), or answers "no lock". It reads pg_locks through holder's own
// connection, as WaitForLockWaiters does and for the reason it gives.
func LockWaitsOf(ctx context.Context, holder pgx.Tx, pid uint32) (string, error) {
	var waits string
	if err := holder.QueryRow(ctx, `
		select coalesce(string_agg(format('%s %s, blocked by backends %s', locktype, mode, pg_blocking_pids(pid)), '; '), 'no lock')
		from pg_locks where pid = $1 and not granted
	`, pid).Scan(&waits); err != nil {
		return "", fmt.Errorf("inspect database locks: %w", err)
	}
	return waits, nil
}

// WaitForStatementBehind waits until a session of database whose current statement is exactly
// statement queues behind a lock holder's transaction owns (QueuedBehind), and returns that
// session's backend process id. It is for a call under test that runs in another process, whose
// connection a test cannot give a pool of its own: the statement names the call's backend, and a
// session queued behind the same lock with any other statement is never taken for it. It reads
// pg_stat_activity through the pool, a fresh view on each read. It fails the test, naming the
// sessions running statement it last saw, when none ever queues.
func WaitForStatementBehind(t testing.TB, database *store.Store, holder pgx.Tx, statement string) uint32 {
	t.Helper()
	ctx := context.Background()
	type reading struct {
		Running []uint32
		Queued  uint32
	}
	return testwait.Until(t, fmt.Sprintf("a session running %q to queue behind the lock", statement), func() (reading, bool) {
		rows, err := database.Pool.Query(ctx, `
			select pid from pg_stat_activity where datname = current_database() and query = $1
		`, statement)
		if err != nil {
			t.Fatalf("read the sessions running %q: %v", statement, err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the sessions running %q: %v", statement, err)
		}
		for _, pid := range pids {
			queued, err := QueuedBehind(ctx, holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				return reading{Running: pids, Queued: pid}, true
			}
		}
		return reading{Running: pids}, false
	}).Queued
}

// SessionsBehind returns the sessions of database named application - exactly, or as an invocation
// of the test-hook writer application names, <application>:<boot>:<seq> (store.TestHookName) - with
// statement as their current statement, that queue behind holder's lock,
// directly or behind an earlier waiter (QueuedBehind). It reads pg_stat_activity through the pool
// for a fresh view, and the queue through holder's connection. The result has no promised order.
func SessionsBehind(ctx context.Context, database *store.Store, holder pgx.Tx, application, statement string) ([]uint32, error) {
	_, queued, err := sessionsBehind(ctx, database, holder, application, statement)
	return queued, err
}

func sessionsBehind(ctx context.Context, database *store.Store, holder pgx.Tx, application, statement string) (candidates, queued []uint32, err error) {
	rows, err := database.Pool.Query(ctx, `
		select pid from pg_stat_activity
		where datname = current_database() and (application_name = $1 or starts_with(application_name, $1 || ':')) and query = $2
	`, application, statement)
	if err != nil {
		return nil, nil, fmt.Errorf("read the sessions named %q running %q: %w", application, statement, err)
	}
	candidates, err = pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		return nil, nil, fmt.Errorf("read the sessions named %q running %q: %w", application, statement, err)
	}
	for _, pid := range candidates {
		behind, err := QueuedBehind(ctx, holder, pid)
		if err != nil {
			return nil, nil, err
		}
		if behind {
			queued = append(queued, pid)
		}
	}
	return candidates, queued, nil
}

// WaitForSessionBehind waits for a session named application, as SessionsBehind reads a name, with
// statement as its current statement to queue behind holder's lock, excluding every PID in except.
// It returns a matching PID without relying on row order. Its shared-wait give-up records both the
// candidate and queued PIDs, including excluded ones, so a wait that finds only those explains why.
func WaitForSessionBehind(t testing.TB, database *store.Store, holder pgx.Tx, application, statement string, except ...uint32) uint32 {
	t.Helper()
	ctx := context.Background()
	type reading struct {
		Candidates []uint32
		Queued     []uint32
		Selected   uint32
	}
	return testwait.Until(t, fmt.Sprintf("a session named %q running %q to queue behind the lock", application, statement), func() (reading, bool) {
		candidates, queued, err := sessionsBehind(ctx, database, holder, application, statement)
		if err != nil {
			t.Fatal(err)
		}
		last := reading{Candidates: candidates, Queued: queued}
		for _, pid := range queued {
			if !slices.Contains(except, pid) {
				last.Selected = pid
				break
			}
		}
		return last, last.Selected != 0
	}).Selected
}

// HeldWaitSpan keeps a waiter blocked past the 5 s long-transaction threshold and through
// more than two full SessionLockTry periods. RouteHeldWaitSpan is the shorter route-table
// check: it crosses one full try while keeping each row below about three seconds.
// HeldWaitTransactionBound is the oldest a waiter's transaction may be while it waits for a lock:
// one SessionLockTry, which ends the wait, and 250 ms for the server and the sampler to run around
// that boundary.
const (
	HeldWaitSpan             = 5500 * time.Millisecond
	RouteHeldWaitSpan        = 2600 * time.Millisecond
	HeldWaitTransactionBound = store.SessionLockTry + 250*time.Millisecond
)

// HeldWaitLock is the exact lock a held wait's transaction takes. Take runs on the holder's
// own connection; Statement is the hold's session-level spelling, checked while it waits. Writes,
// where set (Writing), is the one table whose writes the write witness holds back, for a
// transaction that writes other tables before it takes the held key; empty, it holds back every
// table's. ReadSite and Reads, where set (ReadingOnly), make the witness a read witness of that
// named call's protected SELECT of that table, for the calls readWitnessSites names alone. Refused
// (Refusing) says the call is refused under the lock and writes nothing, which the write witness
// then holds it to; such a run proves no identity. UnderKey, where set (Under), is the advisory
// key a protected write's transaction holds, for a wait on a lock no protected write holds, such
// as a row's.
type HeldWaitLock struct {
	Take      func(context.Context, pgx.Tx) error
	Statement string
	Writes    string
	ReadSite  string
	Reads     string
	Refused   bool
	UnderKey  string
}

// Under is l with the write witness binding a protected write to key, an advisory key in
// pg_locks' classid/objid/objsubid form (OwnerWitnessKey), rather than to the key the waiter waited
// on: for a wait on a row, whose holder's transactionid no write holds, under the owner lock the
// write's transaction holds.
func (l HeldWaitLock) Under(key string) HeldWaitLock {
	l.UnderKey = key
	return l
}

// Writing is l with the write witness holding back the writes of table alone: a table the
// protected transaction writes once it holds the key, where it writes or prepares a write of
// another before (a batch's prepared insert takes ROW EXCLUSIVE when it is parsed), such as a
// table a trigger of the protected statement writes.
func (l HeldWaitLock) Writing(table string) HeldWaitLock {
	l.Writes = table
	return l
}

// readWitnessSite is a call that may prove its wait by a protected read (ReadingOnly): the table
// its protected SELECT reads under the lock it waited for, and whether the call writes after its
// reading transaction has ended, in a transaction of its own that is no witness of the wait.
type readWitnessSite struct {
	table       string
	writesLater bool
}

// readWitnessSites are the only calls that may prove their wait by a protected read, by name:
// docs.historyReplacedUnderLock (Verification v10), which reads doc_updates and writes nothing, and
// the two the architect added (dispatch://LINUX-2878/comment/fdf8e945-6693-4dd0-b3f3-c8923984ab08,
// for Verification v11): api.respondWithExistingExternalIssue, which reads issues under the issue's
// owner, commits, and only then records its related check (relatedCheckNotRun), and
// api.planParentStatusFixUnderLocks, which reads issues under the issues' owners and rolls back.
var readWitnessSites = map[string]readWitnessSite{
	"docs.historyReplacedUnderLock":        {table: "doc_updates"},
	"api.respondWithExistingExternalIssue": {table: "issues", writesLater: true},
	"api.planParentStatusFixUnderLocks":    {table: "issues"},
}

// ReadingOnly is l for site, one of the calls readWitnessSites names, which proves its wait by its
// protected read: the call reads that site's table under the lock it waited for and writes nothing
// in that reading transaction. The witness holds back every read of the table as well as every
// write, records the waiting backend's own SELECT of it with its virtualtransaction and its
// statement, follows that transaction until its commit or rollback ends it, and requires no write
// of the backend's in it, and none at all unless the site writes later. Its proof is
// LockTransactions.SeparateRead (SharedRead for a build that reads in the transaction it waited
// in); Separate and Shared, the write proofs, refuse it. Any other site fails the test.
func (l HeldWaitLock) ReadingOnly(site string) HeldWaitLock {
	l.ReadSite = site
	l.Reads = readWitnessSites[site].table
	return l
}

// Refusing is l for a call that waits for the lock and then refuses, writing nothing: the write
// witness holds every write back and requires that the waiting backend made none before the call
// answered (LockTransactions.WroteNothing). It proves the wait's age and hold statement and the
// refusal's empty write, never a virtualtransaction identity: Separate refuses it. The identity of
// the same wait is a successful call's to prove.
func (l HeldWaitLock) Refusing() HeldWaitLock {
	l.Refused = true
	return l
}

// HeldOwner excludes both exclusive and shared owner holders through store.LockOwner itself.
// statement names the waiter's one-owner, shared, or ordered-hash hold statement.
func HeldOwner(owner store.Owner, statement string) HeldWaitLock {
	return HeldWaitLock{
		Take:      func(ctx context.Context, tx pgx.Tx) error { return store.LockOwner(ctx, tx, owner) },
		Statement: statement,
	}
}

// HeldKey takes the transaction-level spelling of the key the waiter must hold before BEGIN.
func HeldKey(key store.AdvisoryKey) HeldWaitLock {
	return HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, key.Xact, key.Args...)
			return err
		},
		Statement: key.Session,
	}
}

// HeldWaitSamples records every sampled transaction of one waiter, not just those with an xid.
// A transaction-level advisory lock assigns no xid, so checking backend_xid alone cannot tell
// a pre-BEGIN hold from an old transaction waiting inside BEGIN. Longest is the oldest the
// waiter's transaction was in a sample that found it waiting for a lock, and Oldest the oldest in
// any sample: a try's transaction goes on past its lock_timeout while the server ends it, out of
// the lock's queue (under the lock manager's LWLock) and aborted, which under load has taken past
// 2.25 s with the wait itself ended at 2 s. Transactions is what the held call's write witness saw
// (HoldPastTries, HoldPastTriesNamed): the virtualtransactions the waiter waited in and the one its
// first write after the release ran in, or, for the read witness, the one its protected SELECT ran
// in. SampleHeldWait alone sets none.
type HeldWaitSamples struct {
	Longest, Oldest  time.Duration
	Samples, Waiting int
	Span             time.Duration
	Transactions     *LockTransactions
	statements       map[string]bool
	err              error
}

// Check reports an old transaction, a missing wait, or a wait on the wrong statement. A waiter's
// transaction seen waiting for a lock must be younger than HeldWaitTransactionBound: a healthy hold
// ends each implicit transaction's wait at its 2 s lock try, while an in-BEGIN wait grows for the
// holder's whole lifetime. Every transaction of it must be younger than the 5 s no transaction of
// Dispatch may reach, the end of a try after its wait included. Where statement is given, the
// samples must name the statement the waiter waited in at least once, and name no other. Where the
// samples carry a write witness (Transactions), it also reports a write that ran in one of the
// virtualtransactions the waiter waited in, or a witness that saw no wait or no write
// (LockTransactions.Separate); for the read witness (HeldWaitLock.ReadingOnly) a read in one of
// them, a missing read or any write (SeparateRead); and for a refused call (HeldWaitLock.Refusing)
// any write (WroteNothing). Check returns its error so a negative control can require that the same
// check rejects such a waiter.
func (s HeldWaitSamples) Check(statement string) error {
	if s.err != nil {
		return s.err
	}
	if s.Longest >= HeldWaitTransactionBound {
		return fmt.Errorf("waiter's transaction was open %v while it waited for a lock, want under %v: it waited inside its transaction", s.Longest, HeldWaitTransactionBound)
	}
	if s.Oldest >= fiveSeconds {
		return fmt.Errorf("waiter's transaction was open %v, want under %v", s.Oldest, fiveSeconds)
	}
	if s.Waiting < 2 || s.Span < store.SessionLockTry {
		return fmt.Errorf("saw %d waiting samples (%d total) across %v, want at least two across a full %v try", s.Waiting, s.Samples, s.Span, store.SessionLockTry)
	}
	if statement != "" {
		if len(s.statements) == 0 {
			return fmt.Errorf("no sample of %d waiting named the statement the waiter waited in, want hold statement %q", s.Waiting, statement)
		}
		for query := range s.statements {
			if query != statement {
				return fmt.Errorf("waiter ran %q while queued, want hold statement %q", query, statement)
			}
		}
	}
	switch {
	case s.Transactions == nil:
	case s.Transactions.Reads != "":
		return s.Transactions.SeparateRead()
	case s.Transactions.Refused:
		return s.Transactions.WroteNothing()
	default:
		return s.Transactions.Separate()
	}
	return nil
}

// RequireOutside logs the observed maximum and requires Check to accept the waiter. A run of a call
// annotated as refused (HeldWaitLock.Refusing) logs that it proves no identity: only the age, the
// hold statement and that the waiting backend wrote nothing.
func (s HeldWaitSamples) RequireOutside(t testing.TB, statement string) {
	t.Helper()
	t.Logf("held waiter for %v; max waiter transaction age %v while waiting, %v in all; %d samples, %d waiting", s.Span, s.Longest, s.Oldest, s.Samples, s.Waiting)
	if s.Transactions != nil {
		t.Logf("%s", s.Transactions)
		if s.Transactions.Refused {
			t.Logf("NO v8 IDENTITY PROVEN for backend %d: it is annotated as refused under its lock (HeldWaitLock.Refusing); this run proves its age, its hold statement and that it wrote nothing", s.Transactions.PID)
		}
	}
	if err := s.Check(statement); err != nil {
		t.Error(err)
	}
}

func heldWaitConnection(t testing.TB, database *store.Store) *pgx.Conn {
	t.Helper()
	config := database.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = "dispatch-held-wait-test"
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the held-wait test's connection: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	return conn
}

// SampleHeldWait samples pid every 50 ms on a separate autocommit connection, so every
// pg_stat_activity reading is fresh even while the holder keeps its transaction open.
// Every transaction age is checked, not just ages while a particular statement is running, and a
// sample counts as waiting, with the statement it waited in (HeldWaitSamples.read), where pid waits
// for a lock of any kind: an advisory key, a table, or a row. A sample that finds no row of pid is
// a failed read.
func SampleHeldWait(t testing.TB, database *store.Store, pid uint32) func() HeldWaitSamples {
	t.Helper()
	return sampleHeldWaiters(t, heldWaitConnection(t, database), fmt.Sprintf("waiter %d", pid), "pid = $1", pid, lockwaittest.Waiting, true)
}

// TableHeldPastATry is how long HoldTablePastATry holds its table once the waiter queues: one
// store.SessionLockTry and 750 ms more, past HeldWaitTransactionBound, so a waiter whose wait no
// try's bound ends is seen with its transaction open past that bound.
const TableHeldPastATry = store.SessionLockTry + 750*time.Millisecond

// HoldTablePastATry holds table in access exclusive mode on a connection of its own, as a migration
// does, starts wait on another goroutine, and once the backend pid queues behind the holder keeps
// the table for TableHeldPastATry while it samples pid (SampleHeldWait), then lets it go. It
// answers the samples and wait's answer. A statement pid's connection has never prepared waits at
// its parse, which pgx sends in a round trip before the statement's batch, so a waiter whose try
// bound is not yet in force there keeps that parse's transaction open for the whole hold, and one
// whose bound is ends each try at it.
func HoldTablePastATry(t testing.TB, database *store.Store, table string, pid uint32, wait func() error) (HeldWaitSamples, error) {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder of %s: %v", table, err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "lock table "+table+" in access exclusive mode"); err != nil {
		t.Fatalf("hold %s: %v", table, err)
	}
	answered := make(chan error, 1)
	go func() { answered <- wait() }()
	if err, early := WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("the wait answered %v before it queued behind the holder of %s", err, table)
	}
	stop := SampleHeldWait(t, database, pid)
	testwait.Quiet(t, "the wait's answer while "+table+" is held", answered, TableHeldPastATry,
		"the wait answers only once the holder lets go, after this span: no state marks the tries it ends at their bound")
	samples := stop()
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let %s go: %v", table, err)
	}
	return samples, testwait.Receive(t, "the wait once "+table+" was let go", answered)
}

// sampleHeldWaiters samples, every 50 ms on conn until the stop it answers runs, the backends of
// conn's database for which match, a condition on a row of pg_stat_activity with argument as its
// $1, holds (HeldWaitSamples.read): each one's transaction age, and the statement each that waits
// on a lock (waiting, a lockwaittest condition) waited in. Where one is set, a sample that finds no
// such backend is a failed read. who names the backends in a failure. The sampler ends once, at
// stop or at the test's end, whichever comes first, so a test that fails before it stops leaves
// none running; stop fails t where a read failed, so a caller that reads the samples without
// Check is told too.
func sampleHeldWaiters(t testing.TB, conn *pgx.Conn, who, match string, argument any, waiting string, one bool) func() HeldWaitSamples {
	t.Helper()
	stop, ended := make(chan struct{}), make(chan HeldWaitSamples, 1)
	go func() {
		started := time.Now()
		samples := HeldWaitSamples{statements: make(map[string]bool)}
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			if err := samples.read(conn, match, argument, waiting, one); err != nil && samples.err == nil {
				samples.err = fmt.Errorf("sample %s: %w", who, err)
			}
			select {
			case <-stop:
				samples.Span = time.Since(started)
				ended <- samples
				return
			case <-tick.C:
			}
		}
	}()
	var once sync.Once
	var seen HeldWaitSamples
	finish := func() {
		once.Do(func() {
			close(stop)
			seen = testwait.Receive(t, "the held-wait sampler of "+who+" to finish", ended)
		})
	}
	testcleanup.Add(t, finish)
	return func() HeldWaitSamples {
		t.Helper()
		finish()
		if seen.err != nil {
			t.Error(seen.err)
		}
		return seen
	}
}

// read takes one sample into s, on conn, of the backends of conn's database for which match holds
// with argument as its $1: each one's transaction age, and whether it waits on a lock (waiting).
// The rows are pg_stat_activity's snapshot, taken before the statement reads pg_locks, so a
// backend that began its waiting statement between the two shows the statement before it, such as
// a lock try's set_config sent ahead of its hold statement in one batch, or any statement a
// transaction ran before the one that waits. So a waiting backend's statement is recorded only
// where a second read, a fresh snapshot of its own taken after that read of pg_locks, shows the
// backend still running the same statement from the same start: the statement the wait was in. A
// waiting backend that moved on between the two reads counts as waiting and names no statement.
// With one set, a read that finds no backend is a failure.
func (s *HeldWaitSamples) read(conn *pgx.Conn, match string, argument any, waiting string, one bool) error {
	type running struct {
		query string
		start *time.Time
	}
	ctx := context.Background()
	rows, err := conn.Query(ctx, `
		select pid, query, query_start, clock_timestamp() - xact_start, `+waiting+`
		from pg_stat_activity where datname = current_database() and `+match, argument)
	if err != nil {
		return err
	}
	found, waited := 0, map[uint32]running{}
	for rows.Next() {
		var pid uint32
		var at running
		var age *time.Duration
		var waits bool
		if err := rows.Scan(&pid, &at.query, &at.start, &age, &waits); err != nil {
			rows.Close()
			return err
		}
		found++
		if age != nil {
			s.Oldest = max(s.Oldest, *age)
			if waits {
				s.Longest = max(s.Longest, *age)
			}
		}
		if waits {
			s.Waiting++
			waited[pid] = at
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if one && found == 0 {
		return pgx.ErrNoRows
	}
	s.Samples++
	if len(waited) == 0 {
		return nil
	}
	rows, err = conn.Query(ctx, `
		select pid, query, query_start from pg_stat_activity where datname = current_database() and `+match, argument)
	if err != nil {
		return err
	}
	for rows.Next() {
		var pid uint32
		var now running
		if err := rows.Scan(&pid, &now.query, &now.start); err != nil {
			rows.Close()
			return err
		}
		if then, ok := waited[pid]; ok && then.query == now.query && then.start != nil && now.start != nil && then.start.Equal(*now.start) {
			s.statements[now.query] = true
		}
	}
	return rows.Err()
}

// HoldPastTries holds lock on its own connection, starts call on another goroutine, observes
// its backend queued behind that exact holder, and keeps the lock for HeldWaitSpan while
// sampling that backend. It then releases the holder and returns call's answer for the caller
// to require success and read back the write. A zero pid discovers the only queued backend;
// that form is for isolated direct-call fixtures with no background writer of the held key.
//
// A write witness (held_vxid.go) samples pg_locks from before the holder takes the lock until
// call answers. Once the span has passed, HoldPastTries waits for the waiter to queue again - the
// same backend, or the one backend queued then where the call's pool moved it - holds every write
// back and releases the lock, so that backend's first write after the release, the one the lock
// protects, is sampled with its virtualtransaction however brief it is; the samples carry what the
// witness saw (HeldWaitSamples.Transactions), which Check requires to show the wait and that write
// in different virtualtransactions.
func HoldPastTries[T any](t testing.TB, database *store.Store, pid uint32, lock HeldWaitLock, call func() T) (T, HeldWaitSamples) {
	t.Helper()
	return HoldPastTriesFor(t, database, pid, HeldWaitSpan, lock, call)
}

// HoldPastTriesFor is HoldPastTries holding the lock for span rather than HeldWaitSpan, for a call
// whose own deadline ends its wait sooner, which a hold of span stays inside.
func HoldPastTriesFor[T any](t testing.TB, database *store.Store, pid uint32, span time.Duration, lock HeldWaitLock, call func() T) (T, HeldWaitSamples) {
	t.Helper()
	ctx := context.Background()
	conn := heldWaitConnection(t, database)
	witness := startWriteWitness(t, database, conn.PgConn().PID())
	holder, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the held-wait holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := lock.Take(ctx, holder); err != nil {
		t.Fatalf("take the held-wait lock: %v", err)
	}
	answered := make(chan T, 1)
	go func() { answered <- call() }()
	if pid == 0 {
		pid = soleQueued(t, holder, answered)
	} else if answer, early := WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("the call answered %+v before backend %d queued behind the held lock", answer, pid)
	}
	t.Logf("backend %d queued behind holder %d; want hold statement %q", pid, conn.PgConn().PID(), lock.Statement)
	stop := SampleHeldWait(t, database, pid)
	timer := time.NewTimer(span)
	defer timer.Stop()
	select {
	case answer := <-answered:
		samples := stop()
		t.Fatalf("the call answered %+v while its lock was held (%+v)", answer, samples)
	case <-timer.C:
	}
	samples := stop()
	queued := testwait.Until(t, fmt.Sprintf("backend %d, or the one backend queued now, to queue behind the held lock again and a sample of pg_locks to see it wait", pid), func() (uint32, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("the call answered %+v while its lock was held (%+v)", answer, samples)
		default:
		}
		var pids []uint32
		if err := holder.QueryRow(ctx, waitingBehindHolder+`select coalesce(array_agg(pid), '{}') from waiting`).Scan(&pids); err != nil {
			t.Fatal(err)
		}
		switch {
		case slices.Contains(pids, pid) && witness.sawWaiting(pid):
			return pid, true
		case len(pids) == 1 && witness.sawWaiting(pids[0]):
			return pids[0], true
		}
		return 0, false
	})
	answer, seen := releaseWitnessed(t, witness, rollingBack(t, holder), lock, queued, answered)
	samples.Transactions = seen
	return answer, samples
}

// soleQueued waits for the one backend queued behind holder and answers it; a call that answers
// first, or a second queued backend, fails the test.
func soleQueued[T any](t testing.TB, holder pgx.Tx, answered <-chan T) uint32 {
	t.Helper()
	return testwait.Until(t, "the direct call's sole backend to queue behind the held lock", func() (uint32, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("the call answered %+v before it queued behind the held lock", answer)
		default:
		}
		var pids []uint32
		if err := holder.QueryRow(context.Background(), waitingBehindHolder+`select coalesce(array_agg(pid), '{}') from waiting`).Scan(&pids); err != nil {
			t.Fatal(err)
		}
		if len(pids) > 1 {
			t.Fatalf("the direct-call fixture has several queued backends %v; give the call its own pid", pids)
		}
		if len(pids) == 1 {
			return pids[0], true
		}
		return 0, false
	})
}
