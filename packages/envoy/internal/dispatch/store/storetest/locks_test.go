package storetest

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// queuedLock is the advisory lock each row below holds in a transaction of the test's (the holder)
// and has other backends ask for. Each row runs on a database of its own (Open), so only the row's
// own backends queue for it. Each row also queues a decoy behind the holder: a backend the helper
// under test is not given, queued behind the same lock all the while the helper reads, which a
// helper that counted every backend behind the lock would take for the one it was given.
const queuedLock = 6336

// namedBackend is a store of one connection on database's database, whose connection names itself
// application (application_name), and that connection's backend pid: every call on the store runs
// on that backend. A row opens each before it takes the lock (holdQueuedLock), so the holder's
// rollback, registered later, runs before the pool's close waits for a call queued behind it.
func namedBackend(t *testing.T, database *store.Store, application string) (*store.Store, uint32) {
	t.Helper()
	one := Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.RuntimeParams["application_name"] = application
	})
	var pid uint32
	if err := one.Pool.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend named %q: %v", application, err)
	}
	return one, pid
}

// holdQueuedLock takes queuedLock in a transaction of database's, rolled back when t ends, and
// answers that transaction.
func holdQueuedLock(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock($1)", queuedLock); err != nil {
		t.Fatalf("take the lock: %v", err)
	}
	return holder
}

// queueFor asks for queuedLock on one's backend, on a goroutine of its own, once start is closed
// (at once where start is nil), and answers the channel the statement's error comes on once it
// has the lock.
func queueFor(t *testing.T, one *store.Store, start <-chan struct{}) <-chan error {
	answered := make(chan error, 1)
	ended := t.Context()
	go func() {
		if start != nil {
			select {
			case <-start:
			case <-ended.Done():
				answered <- ended.Err()
				return
			}
		}
		_, err := one.Pool.Exec(context.Background(), "select pg_advisory_xact_lock($1)", queuedLock)
		answered <- err
	}()
	return answered
}

// queuedBehind waits until the backend pid queues behind holder's lock (WaitForQueuedBehind), and
// fails t if its statement answered first.
func queuedBehind(t *testing.T, holder pgx.Tx, pid uint32, answered <-chan error) {
	t.Helper()
	if err, early := WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("backend %d's statement answered (%v) before it queued behind the holder's lock", pid, err)
	}
}

// releaseEach rolls the holder back and has each statement queued behind it answer without an
// error, in the order given.
func releaseEach(t *testing.T, holder pgx.Tx, answered ...<-chan error) {
	t.Helper()
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("roll the holder back: %v", err)
	}
	for _, each := range answered {
		if err := testwait.Receive(t, "a statement queued behind the holder to answer once it rolled back", each); err != nil {
			t.Fatalf("a statement queued behind the holder: %v", err)
		}
	}
}

// lockWaitsReads is a tracer that, once armed, closes read at the first statement it sees start
// that reads a backend's lock waits (lockWaitsOf). A wait makes that read only once it has read
// the backend it was given as not queued, so a closed read shows the wait went on past a reading
// in which that backend had not queued.
type lockWaitsReads struct {
	armed atomic.Bool
	once  sync.Once
	read  chan struct{}
}

func newLockWaitsReads() *lockWaitsReads {
	return &lockWaitsReads{read: make(chan struct{})}
}

func (r *lockWaitsReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if r.armed.Load() && data.SQL == lockWaitsOf {
		r.once.Do(func() { close(r.read) })
	}
	return ctx
}

func (*lockWaitsReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// tracedBy is a store on database's database whose every statement reads sees.
func tracedBy(t *testing.T, database *store.Store, reads *lockWaitsReads) *store.Store {
	t.Helper()
	return Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = reads })
}

// WaitForEachQueuedBehind ends its wait only once each backend it is given has queued: with the
// decoy and the first backend queued behind the lock, the second asks for the lock only once the
// wait has read it as not queued (lockWaitsReads), so a wait that ended on the decoy or on the
// first alone ends before that read and fails the row.
func TestWaitForEachQueuedBehindWaitsForEachBackendItIsGiven(t *testing.T) {
	t.Parallel()
	database := Open(t)
	decoy, decoyPID := namedBackend(t, database, "storetest decoy")
	first, firstPID := namedBackend(t, database, "storetest first")
	second, secondPID := namedBackend(t, database, "storetest second")
	reads := newLockWaitsReads()
	holder := holdQueuedLock(t, tracedBy(t, database, reads))
	decoyAnswered := queueFor(t, decoy, nil)
	queuedBehind(t, holder, decoyPID, decoyAnswered)
	firstAnswered := queueFor(t, first, nil)
	queuedBehind(t, holder, firstPID, firstAnswered)

	reads.armed.Store(true)
	secondAnswered := queueFor(t, second, reads.read)
	WaitForEachQueuedBehind(t, holder, firstPID, secondPID)
	select {
	case <-reads.read:
	default:
		t.Fatalf("WaitForEachQueuedBehind(%d, %d) ended before it read backend %d as not queued, and %d asks for the lock only after that read: the wait ended on the decoy %d or on %d alone", firstPID, secondPID, secondPID, secondPID, decoyPID, firstPID)
	}
	if queued, err := QueuedBehind(context.Background(), holder, secondPID); err != nil || !queued {
		t.Fatalf("backend %d queued behind the holder once WaitForEachQueuedBehind returned: %t (%v), want true", secondPID, queued, err)
	}
	releaseEach(t, holder, decoyAnswered, firstAnswered, secondAnswered)
}

// QueuedBehindBackend reads the one backend it is given behind the one backend that holds the
// lock: with the decoy queued behind the holder, the named backend, not yet asking for the lock,
// reads as not queued, the decoy as queued, and the named backend as queued once it asks.
func TestQueuedBehindBackendReadsTheNamedBackendAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := Open(t)
	decoy, decoyPID := namedBackend(t, database, "storetest decoy")
	named, namedPID := namedBackend(t, database, "storetest named")
	holder := holdQueuedLock(t, database)
	holderPID := holder.Conn().PgConn().PID()
	decoyAnswered := queueFor(t, decoy, nil)
	queuedBehind(t, holder, decoyPID, decoyAnswered)

	read := func(pid uint32) bool {
		t.Helper()
		queued, err := QueuedBehindBackend(ctx, database, holderPID, pid)
		if err != nil {
			t.Fatal(err)
		}
		return queued
	}
	if read(namedPID) {
		t.Fatalf("QueuedBehindBackend read backend %d as queued behind backend %d before it asked for the lock: it took the decoy %d, queued behind the same lock, for it", namedPID, holderPID, decoyPID)
	}
	if !read(decoyPID) {
		t.Fatalf("QueuedBehindBackend read the decoy %d, queued behind backend %d, as not queued", decoyPID, holderPID)
	}
	namedAnswered := queueFor(t, named, nil)
	queuedBehind(t, holder, namedPID, namedAnswered)
	if !read(namedPID) {
		t.Fatalf("QueuedBehindBackend read backend %d, queued behind backend %d, as not queued", namedPID, holderPID)
	}
	releaseEach(t, holder, decoyAnswered, namedAnswered)
}

// WaitForQueuedBehindBackend ends its wait only once the backend it is given has queued behind the
// holding backend: with the decoy queued behind the holder, the named backend asks for the lock
// only once the wait has read it as not queued (lockWaitsReads), so a wait that ended on the decoy
// ends before that read and fails the row.
func TestWaitForQueuedBehindBackendWaitsForTheNamedBackend(t *testing.T) {
	t.Parallel()
	database := Open(t)
	decoy, decoyPID := namedBackend(t, database, "storetest decoy")
	named, namedPID := namedBackend(t, database, "storetest named")
	reads := newLockWaitsReads()
	watched := tracedBy(t, database, reads)
	holder := holdQueuedLock(t, database)
	holderPID := holder.Conn().PgConn().PID()
	decoyAnswered := queueFor(t, decoy, nil)
	queuedBehind(t, holder, decoyPID, decoyAnswered)

	reads.armed.Store(true)
	namedAnswered := queueFor(t, named, reads.read)
	if err, early := WaitForQueuedBehindBackend(t, watched, holderPID, namedPID, namedAnswered); early {
		t.Fatalf("backend %d's statement answered (%v) before it queued behind backend %d", namedPID, err, holderPID)
	}
	select {
	case <-reads.read:
	default:
		t.Fatalf("WaitForQueuedBehindBackend(%d, %d) ended before it read backend %d as not queued, and %d asks for the lock only after that read: the wait ended on the decoy %d", holderPID, namedPID, namedPID, namedPID, decoyPID)
	}
	releaseEach(t, holder, decoyAnswered, namedAnswered)
}

// LockWaitersFrom counts the backends behind the lock whose application_name it is given and no
// other: none while only the decoy, named otherwise, is queued; one once the named backend queues;
// both once it is given the decoy's name too.
func TestLockWaitersFromCountsTheNamedApplicationsAlone(t *testing.T) {
	t.Parallel()
	const decoyApplication, namedApplication = "storetest decoy", "storetest named"
	database := Open(t)
	decoy, decoyPID := namedBackend(t, database, decoyApplication)
	named, namedPID := namedBackend(t, database, namedApplication)
	holder := holdQueuedLock(t, database)
	decoyAnswered := queueFor(t, decoy, nil)
	queuedBehind(t, holder, decoyPID, decoyAnswered)

	count := func(application string, more ...string) int {
		t.Helper()
		waiters, err := LockWaitersFrom(context.Background(), holder, application, more...)
		if err != nil {
			t.Fatal(err)
		}
		return waiters
	}
	if got := count(namedApplication); got != 0 {
		t.Fatalf("LockWaitersFrom(%q) = %d while only the decoy, named %q, was queued behind the lock; want 0", namedApplication, got, decoyApplication)
	}
	namedAnswered := queueFor(t, named, nil)
	queuedBehind(t, holder, namedPID, namedAnswered)
	if got := count(namedApplication); got != 1 {
		t.Fatalf("LockWaitersFrom(%q) = %d with backend %d of that name and the decoy %d queued behind the lock; want 1", namedApplication, got, namedPID, decoyPID)
	}
	if got := count(namedApplication, decoyApplication); got != 2 {
		t.Fatalf("LockWaitersFrom(%q, %q) = %d with one backend of each name queued behind the lock; want 2", namedApplication, decoyApplication, got)
	}
	releaseEach(t, holder, decoyAnswered, namedAnswered)
}

// HoldsTransactionID reads the transaction id of the one backend it is given: with the decoy
// queued behind the lock holding a transaction id, the named backend, queued behind the same lock
// holding none, reads as holding none, the decoy as holding one, and the named backend as holding
// one once it takes one. Both ask for the lock shared, so neither queues behind the other once the
// holder rolls back.
func TestHoldsTransactionIDReadsTheNamedBackendAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := Open(t)
	decoy, decoyPID := namedBackend(t, database, "storetest decoy")
	named, namedPID := namedBackend(t, database, "storetest named")
	// Each transaction begins before the holder takes the lock, so the holder's rollback,
	// registered later, runs first, and each transaction's cleanup rolls it back once the statement
	// ask sent on it, if any, has answered. ask sends the statement on a goroutine of its own and
	// answers the channel its error comes on.
	begin := func(one *store.Store) (tx pgx.Tx, ask func() <-chan error) {
		t.Helper()
		tx, err := one.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var done chan struct{}
		testcleanup.Add(t, func() {
			if done != nil {
				testwait.Receive(t, "a statement queued behind the holder to answer once it rolled back", done)
			}
			_ = tx.Rollback(context.Background())
		})
		return tx, func() <-chan error {
			done = make(chan struct{})
			answered := make(chan error, 1)
			go func() {
				defer close(done)
				_, err := tx.Exec(context.Background(), "select pg_advisory_xact_lock_shared($1)", queuedLock)
				answered <- err
			}()
			return answered
		}
	}
	decoyTx, decoyAsk := begin(decoy)
	if _, err := decoyTx.Exec(ctx, "select txid_current()"); err != nil {
		t.Fatal(err)
	}
	namedTx, namedAsk := begin(named)
	holder := holdQueuedLock(t, database)
	decoyAnswered := decoyAsk()
	queuedBehind(t, holder, decoyPID, decoyAnswered)
	namedAnswered := namedAsk()
	queuedBehind(t, holder, namedPID, namedAnswered)

	holds := func(pid uint32) bool {
		t.Helper()
		held, err := HoldsTransactionID(ctx, database, pid)
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	if holds(namedPID) {
		t.Fatalf("HoldsTransactionID read backend %d, which wrote nothing, as holding a transaction id: it took the decoy %d's, queued behind the same lock, for its own", namedPID, decoyPID)
	}
	if !holds(decoyPID) {
		t.Fatalf("HoldsTransactionID read the decoy %d, which took a transaction id, as holding none", decoyPID)
	}
	releaseEach(t, holder, decoyAnswered, namedAnswered)
	if _, err := namedTx.Exec(ctx, "select txid_current()"); err != nil {
		t.Fatal(err)
	}
	if !holds(namedPID) {
		t.Fatalf("HoldsTransactionID read backend %d, which took a transaction id, as holding none", namedPID)
	}
}

// Planned's pool names each of its connections PlannedApplication(plan) and scans with plan alone,
// and the two plans' names differ, so a test that counts one plan's backends by name
// (LockWaitersFrom) counts no backend of the other's pool.
func TestPlannedNamesItsConnectionsByThePlan(t *testing.T) {
	t.Parallel()
	database := Open(t)
	off := map[Plan]string{SequentialScan: "enable_indexscan", IndexScan: "enable_seqscan"}
	for _, plan := range Plans {
		var application, setting string
		if err := Planned(t, database.Pool, plan).QueryRow(context.Background(),
			"select current_setting('application_name'), current_setting($1)", off[plan]).Scan(&application, &setting); err != nil {
			t.Fatalf("read the settings of a %s's connection: %v", plan, err)
		}
		if application != PlannedApplication(plan) || setting != "off" {
			t.Errorf("a connection of Planned's %s pool names itself %q with %s %s, want %q with it off", plan, application, off[plan], setting, PlannedApplication(plan))
		}
	}
	if PlannedApplication(SequentialScan) == PlannedApplication(IndexScan) {
		t.Errorf("PlannedApplication names both plans %q", PlannedApplication(IndexScan))
	}
}
