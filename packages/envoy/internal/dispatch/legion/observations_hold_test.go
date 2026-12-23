package legion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The intake's two writers of legion_observations, a whole read's record (recordWhole, through
// ReadWhole) and a batch of state events (applyBatch), try the observations' lock where they insert
// and, where another session holds it, roll back and wait for it before their transaction begins
// again (writeObservations). The rows below hold that lock in another session.

// observationWriter is one of the intake's writers, readied on a configured INFRA whose daemon
// serves its state, with what it must have written once it answered.
type observationWriter struct {
	name  string
	ready func(t *testing.T) (database *store.Store, write func(ctx context.Context, pool *store.Pool) error, wrote func(t *testing.T))
}

func observationWriters() []observationWriter {
	return []observationWriter{
		{"whole-read/recordWhole", readyHeldWholeRead},
		{"state-events/applyBatch", readyHeldBatch},
	}
}

// readyHeldWholeRead readies a whole read of INFRA's daemon for ReadReasonStart, which records a
// good read and its observations.
func readyHeldWholeRead(t *testing.T) (*store.Store, func(context.Context, *store.Pool) error, func(*testing.T)) {
	t.Helper()
	daemon := newFakeDaemon(t, stateOf("planning", "planner"))
	database, setting := configured(t, daemon.URL)
	write := func(ctx context.Context, pool *store.Pool) error {
		return ReadWhole(ctx, pool, setting, ReadReasonStart)
	}
	wrote := func(t *testing.T) {
		t.Helper()
		reads := readRecords(t, database, "INFRA")
		if len(reads) != 1 {
			t.Fatalf("legion_reads = %v, want the one read", reads)
		}
		requireWholeRead(t, reads[0], ReadReasonStart, true)
		if !slices.Contains(observations(t, database, "INFRA"), `INFRA-1/phase="planning"`) {
			t.Fatalf("the read wrote %v, want INFRA-1's phase among them", observations(t, database, "INFRA"))
		}
	}
	return database, write, wrote
}

// readyHeldBatch reads INFRA's daemon whole, which leaves the cursor at sequence 1 of the rig's
// store, and readies the batch of the state message at 2 that moves INFRA-1 to reviewing.
func readyHeldBatch(t *testing.T) (*store.Store, func(context.Context, *store.Pool) error, func(*testing.T)) {
	t.Helper()
	daemon := newFakeDaemon(t, stateOf("planning", "planner"))
	database, setting := configured(t, daemon.URL)
	readDaemon(t, database, setting)
	message, size := heldStateMessage(t, 2, "reviewing")
	write := func(ctx context.Context, pool *store.Pool) error {
		result, read, err := newIntake(pool, nil, StateReaders{}).applyBatch(ctx, &messageAttempt{message: message, bytes: size})
		if err == nil && (result != outcomeDone || read != nil) {
			err = fmt.Errorf("the batch came to outcome %v with read %v, want it applied", result, read)
		}
		return err
	}
	wrote := func(t *testing.T) {
		t.Helper()
		if !slices.Contains(observations(t, database, "INFRA"), `INFRA-1/phase="reviewing"`) {
			t.Fatalf("the batch wrote %v, want INFRA-1's phase reviewing", observations(t, database, "INFRA"))
		}
		requireLastSeq(t, database, "INFRA", 2)
	}
	return database, write, wrote
}

// heldStateMessage is INFRA's state message of the rig's store at seq alone, a change of INFRA-1's
// phase, and its size.
func heldStateMessage(t *testing.T, seq int, phase string) (stateMessage, int) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"project": "INFRA", "stateId": rigStateID, "firstSeq": seq, "seq": seq,
		"at":     time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"),
		"events": []map[string]any{change(seq, "INFRA-1", moved("phase", phase))},
	})
	if err != nil {
		t.Fatal(err)
	}
	message, err := decodeStateMessage(&contracts.Envelope{Payload: string(payload)}, nil)
	if err != nil {
		t.Fatalf("decode the state message: %v", err)
	}
	return message, len(payload)
}

// heldBootRun is the run of a held boot message, which is not the run the cursor follows.
const heldBootRun = "a7d1c0e2-6b8f-4c3a-9e51-0f2b8d4c6a19"

// readyHeldBoot reads INFRA's daemon whole, which leaves the cursor at sequence 1 of the rig's
// store with INFRA-1's generation current, and readies the batch of the boot of another run at 2,
// which clears that generation (clearBootGenerations).
func readyHeldBoot(t *testing.T) (*store.Store, func(context.Context, *store.Pool) error, func(*testing.T)) {
	t.Helper()
	daemon := newFakeDaemon(t, daemonState("INFRA", 1, `"INFRA-1":{"phase":"planning","generation":1}`))
	database, setting := configured(t, daemon.URL)
	readDaemon(t, database, setting)
	payload, err := json.Marshal(map[string]any{
		"project": "INFRA", "stateId": rigStateID, "run": heldBootRun, "firstSeq": 2, "seq": 2,
		"at":     time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"),
		"events": []map[string]any{booted(2, stateSchema, 2)},
	})
	if err != nil {
		t.Fatal(err)
	}
	message, err := decodeStateMessage(&contracts.Envelope{Payload: string(payload)}, nil)
	if err != nil {
		t.Fatalf("decode the boot message: %v", err)
	}
	write := func(ctx context.Context, pool *store.Pool) error {
		_, _, err := newIntake(pool, nil, StateReaders{}).applyBatch(ctx, &messageAttempt{message: message, bytes: len(payload)})
		return err
	}
	wrote := func(t *testing.T) {
		t.Helper()
		if got := currentValues(t, database, "INFRA")["INFRA-1/generation"]; got != "null" {
			t.Fatalf("INFRA-1's current generation is %q after the boot of another run, want null", got)
		}
	}
	return database, write, wrote
}

// TestABootsClearOfTheOldGenerationsWaitsForTheLockOutsideItsTransaction holds the observations'
// lock (ObservationsKey) in another session for storetest.HeldWaitSpan once the boot's backend
// queues behind it: every sample of that backend shows no transaction older than
// storetest.HeldWaitTransactionBound and its wait on the hold's statement, the wait and the clear's
// write of legion_observations run in different virtualtransactions, and once the lock is let go
// the old run's generation is cleared.
func TestABootsClearOfTheOldGenerationsWaitsForTheLockOutsideItsTransaction(t *testing.T) {
	// Not parallel: it checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over a hold
	// of 5.5 s.
	key := ObservationsKey()
	database, write, wrote := readyHeldBoot(t)
	err, samples := storetest.HoldPastTries(t, database, 0, storetest.HeldKey(key).Writing("legion_observations"), func() error {
		return write(context.Background(), database.Pool)
	})
	samples.RequireOutside(t, key.Session)
	if err != nil {
		t.Fatalf("the boot after the hold: %v", err)
	}
	wrote(t)
}

// TestTheIntakesObservationWritesWaitForTheLockOutsideTheirTransactions holds the observations'
// lock (ObservationsKey) in another session for storetest.HeldWaitSpan once the writer's backend
// queues behind it, requires every sample of that backend to show no transaction older than
// storetest.HeldWaitTransactionBound and its wait to be on the hold's statement, and the writer,
// let in by the release, to have written as it does with no holder: the whole read recorded as a
// good read (ok), never as a failed record.
func TestTheIntakesObservationWritesWaitForTheLockOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over
	// a hold of 5.5 s.
	key := ObservationsKey()
	for _, writer := range observationWriters() {
		t.Run(writer.name, func(t *testing.T) {
			database, write, wrote := writer.ready(t)
			err, samples := storetest.HoldPastTries(t, database, 0, storetest.HeldKey(key).Writing("legion_observations"), func() error {
				return write(context.Background(), database.Pool)
			})
			samples.RequireOutside(t, key.Session)
			if err != nil {
				t.Fatalf("the writer after the hold: %v", err)
			}
			wrote(t)
		})
	}
}

// TestTheIntakesObservationWritesUnderContentionWaitOutsideTheirWritingTransaction drives each
// writer once under contention (storetest.ContendedWrite): the observations' lock is held until a
// sample of pg_locks sees the writer's backend wait for it, and a SHARE lock on legion_reads holds
// back the writer's legion_reads row, which both writers insert after their observations under the
// lock (recordRead, applyBatchAttempt), until a sample sees it. The witness watches legion_reads
// rather than legion_observations because at the pull request's base the insert's statement,
// queued in one batch with the lock, holds legion_observations through the wait, so no write of it
// could be held back there. The wait and the write run in different virtualtransactions, and the
// writer writes as it does with no holder.
func TestTheIntakesObservationWritesUnderContentionWaitOutsideTheirWritingTransaction(t *testing.T) {
	t.Parallel()
	for _, writer := range observationWriters() {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			database, write, wrote := writer.ready(t)
			err, seen := storetest.ContendedWrite(t, database, storetest.HeldKey(ObservationsKey()).Writing("legion_reads"), func() error {
				return write(context.Background(), database.Pool)
			})
			seen.RequireSeparate(t)
			if err != nil {
				t.Fatalf("the writer under contention: %v", err)
			}
			wrote(t)
		})
	}
}

// TestAnObservationWriteCancelledWhileItWaitsHoldsNothing cancels each writer while its backend,
// the one connection of its pool, waits for the held observations' lock outside its transaction:
// it answers the cancellation, writes no observation, holds no advisory lock, gives its connection
// back, and once the holder lets go no session holds the lock.
func TestAnObservationWriteCancelledWhileItWaitsHoldsNothing(t *testing.T) {
	t.Parallel()
	key := ObservationsKey()
	for _, writer := range observationWriters() {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, write, _ := writer.ready(t)
			before := observations(t, database, "INFRA")
			pool, pid := oneConnectionPool(t, database)
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if _, err := holder.Exec(ctx, key.Xact, key.Args...); err != nil {
				t.Fatalf("hold the observations' lock: %v", err)
			}
			waiting, cancel := context.WithCancel(ctx)
			defer cancel()
			answered := make(chan error, 1)
			go func() { answered <- write(waiting, pool) }()
			if err, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				t.Fatalf("the writer answered %v before it queued behind the held lock", err)
			}
			cancel()
			if err := testwait.Receive(t, "the cancelled writer to answer", answered); !errors.Is(err, context.Canceled) {
				t.Fatalf("the cancelled writer answered %v, want context.Canceled", err)
			}
			testwait.Until(t, fmt.Sprintf("backend %d to hold no advisory lock and its pool's connection to be back", pid), func() (string, bool) {
				var locks int
				if err := database.Pool.QueryRow(ctx, `
					select count(*) from pg_locks
					where locktype = 'advisory' and pid = $1
						and database = (select oid from pg_database where datname = current_database())
				`, pid).Scan(&locks); err != nil {
					t.Fatal(err)
				}
				acquired := pool.Stat().AcquiredConns()
				return fmt.Sprintf("%d advisory locks, %d connections out", locks, acquired), locks == 0 && acquired == 0
			})
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			var free bool
			if err := database.Pool.QueryRow(ctx, `select pg_try_advisory_lock($1, 0) and pg_advisory_unlock($1, 0)`, key.Args...).Scan(&free); err != nil || !free {
				t.Fatalf("the observations' lock is held once the holder let go (taken %t, %v): the cancelled writer kept it", free, err)
			}
			if after := observations(t, database, "INFRA"); !slices.Equal(after, before) {
				t.Fatalf("the cancelled writer wrote observations %v, want %v", after, before)
			}
		})
	}
}

// TestAWholeReadHoldingTheObservationsLockGivesWayToAnEarlierWriterOfItsProject: a whole read's
// record whose try of the observations' lock met a holder waits for the lock before it begins
// again, and so holds it before its project's setting and cursor rows, the reverse of its own order.
// A writer of a build before this one takes those rows first and then waits for the lock inside its
// transaction (40a5aa63's lockPosition, then insertObservations' pg_advisory_xact_lock(6901, 0)).
// Here one such writer of INFRA holds INFRA's position when the record gets the lock, and another,
// of BRAVO, waits for the lock inside its transaction holding BRAVO's. The record takes INFRA's rows
// without waiting, finds them held, rolls back, which frees the lock, and waits for the rows outside
// any transaction (awaitPosition): while the earlier writer of INFRA holds them past
// storetest.HeldWaitSpan, every sample of the record's backend shows no transaction older than
// storetest.HeldWaitTransactionBound. The earlier writer then takes the lock and commits. Nothing
// deadlocks, every writer commits, and the read is recorded as the good read it was (ok), not as a
// failed record.
func TestAWholeReadHoldingTheObservationsLockGivesWayToAnEarlierWriterOfItsProject(t *testing.T) {
	// Not parallel: it checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over a hold
	// of 5.5 s.
	ctx := context.Background()
	daemon := newFakeDaemon(t, stateOf("planning", "planner"))
	database, setting := configured(t, daemon.URL)
	readDaemon(t, database, setting)
	const bravoURL = "http://bravo.internal.example"
	seedLegionProject(t, database, "BRAVO", bravoURL)
	if _, err := database.Pool.Exec(ctx, `insert into legion_event_cursors (project, state_url) values ('BRAVO', $1)`, bravoURL); err != nil {
		t.Fatalf("give BRAVO a cursor: %v", err)
	}
	key := ObservationsKey()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, key.Xact, key.Args...); err != nil {
		t.Fatalf("hold the observations' lock: %v", err)
	}
	pool, pid := oneConnectionPool(t, database)
	read := make(chan error, 1)
	go func() { read <- ReadWhole(ctx, pool, setting, ReadReasonStart) }()
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, read); early {
		t.Fatalf("the read answered %v before it waited for the observations' lock", err)
	}

	// earlierWriter begins a writer of project as 40a5aa63 writes one: the setting for share and
	// the cursor for update (lockPosition), its pid with it.
	earlierWriter := func(project string) (pgx.Tx, uint32) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
		var pid uint32
		if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `select state_url from legion_settings where project = $1 for share`, project); err != nil {
			t.Fatalf("the earlier writer of %s locks its setting: %v", project, err)
		}
		if _, err := tx.Exec(ctx, lockedCursorQuery, project); err != nil {
			t.Fatalf("the earlier writer of %s locks its cursor: %v", project, err)
		}
		return tx, pid
	}
	infra, infraPID := earlierWriter("INFRA")
	bravo, _ := earlierWriter("BRAVO")
	bravoDone := make(chan error, 1)
	go func() {
		if _, err := bravo.Exec(ctx, key.Xact, key.Args...); err != nil {
			bravoDone <- err
			return
		}
		bravoDone <- bravo.Commit(ctx)
	}()
	testwait.Until(t, "the earlier writer of BRAVO to wait for the observations' lock inside its transaction", func() (int, bool) {
		waiters, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiters, waiters >= 2
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the earlier writer of BRAVO to commit", bravoDone); err != nil {
		t.Fatalf("the earlier writer of BRAVO: %v", err)
	}
	// The record took the lock, found INFRA's rows held, gave the lock back, and now waits for
	// INFRA's rows outside any transaction.
	testwait.Until(t, "the read's record to wait for the cursor row the earlier writer of INFRA holds", func() (string, bool) {
		select {
		case err := <-read:
			t.Fatalf("the read answered %v while the earlier writer of INFRA held its position", err)
		default:
		}
		var blockers []uint32
		if err := database.Pool.QueryRow(ctx, `select pg_blocking_pids($1)`, pid).Scan(&blockers); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("blocked by %v", blockers), slices.Contains(blockers, infraPID)
	})
	stop := storetest.SampleHeldWait(t, database, pid)
	testwait.Span(t, storetest.HeldWaitSpan, "the cursor row is held this long, past a transaction's bound, while the sampler reads the record's transactions; nothing of the record shows the hold has lasted it")
	samples := stop()
	t.Logf("the record waited %v; its oldest transaction %v over %d samples", samples.Span, samples.Longest, samples.Samples)
	if samples.Samples == 0 || samples.Longest >= storetest.HeldWaitTransactionBound {
		t.Fatalf("the record's oldest transaction was %v over %d samples, want under %v: it waited for its position inside its transaction",
			samples.Longest, samples.Samples, storetest.HeldWaitTransactionBound)
	}
	if _, err := infra.Exec(ctx, key.Xact, key.Args...); err != nil {
		t.Fatalf("the earlier writer of INFRA takes the observations' lock: %v", err)
	}
	if err := infra.Commit(ctx); err != nil {
		t.Fatalf("commit the earlier writer of INFRA: %v", err)
	}
	if err := testwait.Receive(t, "the read to be recorded", read); err != nil {
		t.Fatalf("the read: %v", err)
	}
	reads := readRecords(t, database, "INFRA")
	if len(reads) != 2 {
		t.Fatalf("legion_reads = %v, want the two reads", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonStart, true)
}

// oneConnectionPool is a pool of database of one connection, and the backend that connection
// holds, so a row watches the writer's backend alone.
func oneConnectionPool(t *testing.T, database *store.Store) (*store.Pool, uint32) {
	t.Helper()
	config := database.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the writer's one-connection pool: %v", err)
	}
	testcleanup.Add(t, opened.Close)
	pool := store.NewPool(opened)
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take the writer's connection: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	conn.Release()
	return pool, pid
}
