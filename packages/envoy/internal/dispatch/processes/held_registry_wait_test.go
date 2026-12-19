package processes

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldRegistryStatement is the session-level statement a registration and a heartbeat wait on for
// the registry's lock before their transactions begin (registryKey). The tests write it out rather
// than reading the key, so each runs as it stands against a build that waits for the lock inside
// its transaction, which their samples then refuse.
const heldRegistryStatement = `select pg_advisory_lock($1) as registry_hold`

// heldRegistry is the registry's lock as another session's transaction holds it: the statement an
// earlier build's registration and heartbeat take it with inside their transactions.
var heldRegistry = storetest.HeldWaitLock{
	Take: func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, registryLock)
		return err
	},
	Statement: heldRegistryStatement,
}

// registryPID is the backend of registration's one registry connection now.
func registryPID(t *testing.T, registration *Registration) uint32 {
	t.Helper()
	conn, err := registration.pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take the registry's connection: %v", err)
	}
	defer conn.Release()
	return conn.Conn().PgConn().PID()
}

// stoppedHeartbeat registers a process holding K0 through on's pool, whose configuration the
// registry's own pool copies (Register), and stops its heartbeat's goroutine, so the test drives
// renew and beat itself on the registry's one connection. Deregister stops it again, which costs
// nothing.
func stoppedHeartbeat(t *testing.T, on *store.Store) *Registration {
	t.Helper()
	registration := mustRegister(t, on, "c1", "K0")
	registration.stop()
	<-registration.stopped
	return registration
}

// heartbeatAge is how long ago, by the database's clock, id's row was stamped.
func heartbeatAge(t *testing.T, database *store.Store, id string) time.Duration {
	t.Helper()
	var age time.Duration
	if err := database.Pool.QueryRow(context.Background(),
		`select clock_timestamp() - heartbeat_at from server_processes where instance = $1`, id).Scan(&age); err != nil {
		t.Fatalf("read process %s's heartbeat: %v", id, err)
	}
	return age
}

// noAdvisoryLockBut waits until no session of database but holder holds or waits for an advisory
// lock.
func noAdvisoryLockBut(t *testing.T, database *store.Store, holder uint32) {
	t.Helper()
	testwait.Until(t, "no session but the holder to hold or wait for an advisory lock (the sessions last read)", func() (int, bool) {
		var others int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from pg_locks
			where locktype = 'advisory' and pid <> $1
			  and database = (select oid from pg_database where datname = current_database())
		`, holder).Scan(&others); err != nil {
			t.Fatal(err)
		}
		return others, others == 0
	})
}

// TestARegistrationWaitsForTheRegistryLockOutsideItsTransaction runs Register while another
// session holds the registry's lock for storetest.HeldWaitSpan, as another process's registration
// or heartbeat holds it. Register's context has no deadline, so it waits the whole hold: every
// sample of its backend shows no transaction older than storetest.HeldWaitTransactionBound and a
// wait on the session-level registry lock alone. Once the holder ends it admits the process, which
// is live.
func TestARegistrationWaitsForTheRegistryLockOutsideItsTransaction(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a wall-clock
	// bound the parallel tests' load could make a correct registration miss.
	database := storetest.Open(t)
	instance := instanceHolding(t, "c1", "K0", nil)
	got, samples := storetest.HoldPastTries(t, database, 0, heldRegistry, func() registered {
		registration, err := registerInstance(t, database, instance)
		return registered{registration, err}
	})
	samples.RequireOutside(t, heldRegistryStatement)
	if got.err != nil {
		t.Fatalf("Register after the hold: %v", got.err)
	}
	if live := liveIDs(t, database); len(live) != 1 || live[0] != got.registration.ID {
		t.Errorf("live = %v, want the registered process %s alone", live, got.registration.ID)
	}
}

// TestAHeartbeatsRenewWaitsForTheRegistryLockOutsideItsTransaction runs renew, the heartbeat's
// transaction, under a context with no deadline while another session holds the registry's lock
// for storetest.HeldWaitSpan. This is the wait itself, apart from beat's heartbeatTimeout, which
// no 5.5 s hold can be outlasted under and which
// TestABeatBehindTheRegistryLockGivesUpAtItsTimeoutAndLeavesNothing holds: every sample of the
// registry connection's backend shows no transaction older than
// storetest.HeldWaitTransactionBound and a wait on the session-level registry lock alone, and once
// the holder ends renew stamps the row.
func TestAHeartbeatsRenewWaitsForTheRegistryLockOutsideItsTransaction(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a wall-clock
	// bound the parallel tests' load could make a correct heartbeat miss.
	database := storetest.Open(t)
	registration := stoppedHeartbeat(t, database)
	ageHeartbeat(t, database, registration.ID, 3*time.Second)
	got, samples := storetest.HoldPastTries(t, database, registryPID(t, registration), heldRegistry, func() error {
		refusal, err := registration.renew(context.Background())
		return errors.Join(refusal, err)
	})
	samples.RequireOutside(t, heldRegistryStatement)
	if got != nil {
		t.Fatalf("renew after the hold: %v", got)
	}
	if age := heartbeatAge(t, database, registration.ID); age >= time.Second {
		t.Errorf("the row was stamped %v ago after renew, want it stamped once the holder ended", age)
	}
}

// TestHeartbeatsBehindAHeldRegistryLockWaitOutsideTheirTransactions runs the real heartbeat
// (beat, with its two-second heartbeatTimeout) one beat after another, as the heartbeat's ticks
// run it, while another session holds the registry's lock for storetest.HeldWaitSpan. Each beat
// gives up at its timeout, which closes its registry connection, and the next beat waits on a new
// one, so every backend the registry's pool opens is sampled by its name
// (storetest.HoldPastTriesNamed): none shows a transaction older than
// storetest.HeldWaitTransactionBound or waits on anything but the session-level registry lock. Once
// the holder ends, a beat stamps the row.
func TestHeartbeatsBehindAHeldRegistryLockWaitOutsideTheirTransactions(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a wall-clock
	// bound the parallel tests' load could make a correct heartbeat miss.
	const application = "dispatch-held-registry"
	database := storetest.Open(t)
	registration := stoppedHeartbeat(t, storetest.NamedHoldConnections(t, database, application))
	ageHeartbeat(t, database, registration.ID, 3*time.Second)
	type beats struct {
		beats int
		err   error
	}
	got, samples := storetest.HoldPastTriesNamed(t, database, application, heldRegistry, func() beats {
		for beat := 1; ; beat++ {
			if refusal := registration.beat(context.Background()); refusal != nil {
				return beats{beat, refusal}
			}
			var age time.Duration
			if err := database.Pool.QueryRow(context.Background(),
				`select clock_timestamp() - heartbeat_at from server_processes where instance = $1`, registration.ID).Scan(&age); err != nil || age < time.Second {
				return beats{beat, err}
			}
		}
	})
	samples.RequireOutside(t, heldRegistryStatement)
	if got.err != nil || got.beats < 3 {
		t.Fatalf("the beats after the hold = %+v, want at least two that gave up behind the holder and one that stamped the row", got)
	}
}

// TestABeatThatWaitedForTheRegistryLockStampsInAnotherTransaction runs one real heartbeat (beat)
// while another session holds the registry's lock, and releases it the moment a sample of pg_locks
// sees the beat wait, well inside its two-second heartbeatTimeout (storetest.ContendedWrite): the
// same beat stamps the row, and its wait and its update of server_processes ran in different
// virtualtransactions. A build whose heartbeat waits inside its transaction shows one for both.
func TestABeatThatWaitedForTheRegistryLockStampsInAnotherTransaction(t *testing.T) {
	// Not parallel: the beat's two-second heartbeatTimeout bounds its wait and its held-back write,
	// a wall-clock bound the parallel tests' load could make a correct beat miss.
	database := storetest.Open(t)
	registration := stoppedHeartbeat(t, database)
	ageHeartbeat(t, database, registration.ID, 3*time.Second)
	refusal, witnessed := storetest.ContendedWrite(t, database, heldRegistry.Writing("server_processes"), func() error {
		return registration.beat(context.Background())
	})
	witnessed.RequireSeparate(t)
	if refusal != nil {
		t.Fatalf("the contended beat answered the refusal %v", refusal)
	}
	if age := heartbeatAge(t, database, registration.ID); age >= time.Second {
		t.Errorf("the contended beat left the row stamped %v ago, want it stamped", age)
	}
}

// TestARegistrationThatWaitedForTheRegistryLockWritesInAnotherTransaction runs Register while
// another session holds the registry's lock, and releases it the moment a sample of pg_locks sees
// Register wait (storetest.ContendedWrite): the same Register admits the process, and its wait and
// its insert into server_processes ran in different virtualtransactions.
func TestARegistrationThatWaitedForTheRegistryLockWritesInAnotherTransaction(t *testing.T) {
	// Not parallel: it reads pg_locks every 20 ms through a wait and a write it holds back, timing
	// the parallel tests' load could stretch past a sample.
	database := storetest.Open(t)
	instance := instanceHolding(t, "c1", "K0", nil)
	got, witnessed := storetest.ContendedWrite(t, database, heldRegistry.Writing("server_processes"), func() registered {
		registration, err := registerInstance(t, database, instance)
		return registered{registration, err}
	})
	witnessed.RequireSeparate(t)
	if got.err != nil {
		t.Fatalf("the contended registration: %v", got.err)
	}
	if live := liveIDs(t, database); len(live) != 1 || live[0] != got.registration.ID {
		t.Errorf("live = %v, want the registered process %s alone", live, got.registration.ID)
	}
}

// TestABeatBehindTheRegistryLockGivesUpAtItsTimeoutAndLeavesNothing runs one heartbeat (beat)
// while another session holds the registry's lock. The beat waits on the session-level registry
// lock, gives up at its heartbeatTimeout, two seconds, stamps nothing and answers no refusal; its
// pool then holds no acquired connection and no session but the holder's holds or waits for an
// advisory lock. Once the holder ends, the next beat on the same registry stamps the row.
func TestABeatBehindTheRegistryLockGivesUpAtItsTimeoutAndLeavesNothing(t *testing.T) {
	// Not parallel: it holds the beat to its two-second heartbeatTimeout, a wall-clock bound.
	ctx := context.Background()
	database := storetest.Open(t)
	registration := stoppedHeartbeat(t, database)
	ageHeartbeat(t, database, registration.ID, 3*time.Second)
	pid := registryPID(t, registration)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := heldRegistry.Take(ctx, holder); err != nil {
		t.Fatalf("take the registry's lock: %v", err)
	}
	var holderPID uint32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	ended := make(chan error, 1)
	go func() { ended <- registration.beat(context.Background()) }()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, ended); early {
		t.Fatalf("the beat answered %v before it queued behind the registry's lock", answer)
	}
	var statement string
	if err := database.Pool.QueryRow(ctx, `select query from pg_stat_activity where pid = $1`, pid).Scan(&statement); err != nil {
		t.Fatalf("read the waiting beat's backend: %v", err)
	}
	if statement != heldRegistryStatement {
		t.Errorf("the beat waits running %q, want the session-level hold %q", statement, heldRegistryStatement)
	}
	refusal := testwait.Receive(t, "the beat behind the held registry lock to give up", ended)
	waited := time.Since(started)
	if refusal != nil {
		t.Fatalf("the beat answered the refusal %v, want none", refusal)
	}
	if waited < heartbeatTimeout-100*time.Millisecond || waited >= heartbeatTimeout+750*time.Millisecond {
		t.Errorf("the beat gave up after %v, want at its heartbeatTimeout, %v", waited, heartbeatTimeout)
	}
	if age := heartbeatAge(t, database, registration.ID); age < 3*time.Second {
		t.Errorf("the beat that gave up stamped the row %v ago, want it unstamped", age)
	}
	// A try its deadline cut off has had its connection closed by pgx, and the pool destroys a
	// closed connection it is handed back on a goroutine of its own.
	testwait.Until(t, "the registry's pool to hold no acquired connection after the beat gave up (the count last read)", func() (int32, bool) {
		acquired := registration.pool.Stat().AcquiredConns()
		return acquired, acquired == 0
	})
	noAdvisoryLockBut(t, database, holderPID)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("end the holder: %v", err)
	}
	if refusal := registration.beat(context.Background()); refusal != nil {
		t.Fatalf("the next beat answered the refusal %v", refusal)
	}
	if age := heartbeatAge(t, database, registration.ID); age >= time.Second {
		t.Errorf("the next beat left the row stamped %v ago, want it stamped", age)
	}
}

// TestARegistrationCancelledWhileItWaitsForTheRegistryLockLeavesNothing cancels Register while it
// waits behind another session's registry lock, before its transaction begins: Register answers
// the cancellation, no row is written, and no session but the holder's holds or waits for an
// advisory lock.
func TestARegistrationCancelledWhileItWaitsForTheRegistryLockLeavesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := heldRegistry.Take(ctx, holder); err != nil {
		t.Fatalf("take the registry's lock: %v", err)
	}
	var holderPID uint32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	instance := instanceHolding(t, "c1", "K0", nil)
	waiting, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan registered, 1)
	go func() {
		registration, err := Register(waiting, database.Pool, instance)
		ended <- registered{registration, err}
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	cancel()
	got := testwait.Receive(t, "the cancelled registration to answer", ended)
	if got.err == nil {
		_ = got.registration.Deregister(ctx)
		t.Fatal("the cancelled registration was admitted")
	}
	if !errors.Is(got.err, context.Canceled) && !pgconn.Timeout(got.err) {
		t.Fatalf("the cancelled registration answered %v, want its cancellation", got.err)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from server_processes`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("the registry holds %d rows after the cancelled registration (%v), want none", rows, err)
	}
	noAdvisoryLockBut(t, database, holderPID)
}

// TestAPruneWaitsForTheRegistryLockOutsideItsTransaction runs the prune loop while another session
// holds the registry's lock for storetest.HeldWaitSpan, as an admission holds it while it writes
// its instance's rows, which a prune of a stale registration or an orphaned barrier of the same
// instance deletes. The prune waits on the session-level registry lock alone, with no transaction
// open, and deletes the stale row once the holder ends.
func TestAPruneWaitsForTheRegistryLockOutsideItsTransaction(t *testing.T) {
	// Not parallel: it writes HeartbeatInterval and PruneInterval (setInterval) and checks a
	// wall-clock bound over a 5.5 s hold.
	setInterval(t, &HeartbeatInterval, time.Hour)
	setInterval(t, &PruneInterval, 200*time.Millisecond)
	database := storetest.Open(t)
	leases := storetest.Leases(t, database.Pool)
	stale := mustRegister(t, database, "c1", "K0")
	ageHeartbeat(t, database, stale.ID, 10*time.Minute+time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunPrune(ctx, database.Pool, leases)
	}()
	defer func() {
		cancel()
		<-done
	}()
	pruned, samples := storetest.HoldPastTries(t, database, 0, heldRegistry, func() bool {
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if !rowExists(t, database, stale.ID) {
				return true
			}
		}
		return false
	})
	samples.RequireOutside(t, heldRegistryStatement)
	if !pruned {
		t.Fatal("the prune loop did not delete the stale row within 30 s of the holder's end")
	}
}
