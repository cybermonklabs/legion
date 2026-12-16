package docs

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pgErrorCode is the SQLSTATE of the PostgreSQL error err wraps, or "" where it wraps none.
func pgErrorCode(err error) string {
	var failure *pgconn.PgError
	if errors.As(err, &failure) {
		return failure.Code
	}
	return ""
}

// Each transaction a batch opens ends within five seconds of its start, by the worker's own begin
// and end and by pg_stat_activity, whatever holds it: no transaction waits on a lock another
// process holds longer than the lock timeout, and the statement, idle and transaction bounds end
// it on the server where the client stalls. A publish a row parks until the server ends its
// session is judged by what the server reports, the bounds in force in its transaction and the
// error it ended the session with, since the row's clocks stop where the row lets them
// (lifetimeRig.park). A failed attempt writes no count and no stamp, and a pass after the holder
// lets go counts what it left.
func TestTaskProgressTransactionEndsBeforeFiveSeconds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("an issue whose owner lock another transaction holds is skipped, with no wait", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree, noneOfOne)
		held := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: keys[1] + "'s owner lock"}, store.IssueOwner(keys[1]))
		rig := newLifetimeRig(t, database)
		if !reconcilePass(t, rig.service) {
			t.Fatal("the pass found no drift left, with an issue held")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
		requireCounted(t, database, keys[2], 0, 1, 1)
		requireUncounted(t, database, keys[1])
		held.Release()
		if reconcilePass(t, rig.service) {
			t.Fatal("the pass after the release left drift")
		}
		requireCounted(t, database, keys[1], 2, 3, 1)
		rig.requireEndedInTime(t, "an owner lock held")
		rig.requireNoLockWait(t)
	})
	t.Run("the lock timeout ends the publish's wait for a table a migration holds", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree, noneOfOne)
		rig := newLifetimeRig(t, database)
		count := newParkOnce(t)
		rig.test.inCount = func(context.Context, []string) { count.park(0) }
		returned := reconcileInTheBackground(t, rig.service)
		testwait.Receive(t, "the batch to park in its count phase", count.parked)
		// Taken while the batch counts, so its snapshot has read and its publish meets the lock.
		hold := &lockstep.Hold{Name: "issue_task_progress_rules in access exclusive mode"}
		lockstep.Begin(t, database, hold)
		if _, err := hold.Tx.Exec(ctx, `lock table issue_task_progress_rules in access exclusive mode`); err != nil {
			t.Fatalf("hold the stamps: %v", err)
		}
		count.free()
		if !testwait.Receive(t, "the pass to return", returned) {
			t.Fatal("the pass found no drift left, with the stamps held")
		}
		// The stamps are still held, so only the counts are read.
		for _, key := range keys {
			if done, total, version := taskCount(t, database, key); version != -1 {
				t.Fatalf("%s counted %d/%d at version %d while the stamps were held", key, done, total, version)
			}
		}
		hold.Release()
		for _, key := range keys {
			requireUncounted(t, database, key)
		}
		if reconcilePass(t, rig.service) {
			t.Fatal("the pass after the release left drift")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
		records := rig.requireEndedInTime(t, "the stamps held in access exclusive mode")
		requireLockTimeoutEndedThePublish(t, records)
	})
	t.Run("the lock timeout ends the publish's wait for a row held without its owner lock", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree, noneOfOne)
		// The first issue in key order, so every page the pass tries holds it.
		held := lockstep.HoldRow(t, database, &lockstep.Hold{Name: keys[0] + "'s row"},
			`select 1 from issues where key = $1 for update`, keys[0])
		rig := newLifetimeRig(t, database)
		if !reconcilePass(t, rig.service) {
			t.Fatal("the pass found no drift left, with a row held")
		}
		for _, key := range keys {
			requireUncounted(t, database, key)
		}
		held.Release()
		if reconcilePass(t, rig.service) {
			t.Fatal("the pass after the release left drift")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
		requireCounted(t, database, keys[1], 2, 3, 1)
		records := rig.requireEndedInTime(t, "a row held without its owner lock")
		requireLockTimeoutEndedThePublish(t, records)
	})
	t.Run("the idle bound ends the session of a publish parked between two statements", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree)
		rig := newLifetimeRig(t, database)
		publish := newParkOnce(t)
		rig.test.inPublish = rig.park(t, publish)
		returned := reconcileInTheBackground(t, rig.service)
		pid := testwait.Receive(t, "the publish to park between its owner locks and its write", publish.parked)
		awaitSessionEnded(t, database, pid, "the idle-in-transaction bound to end the parked publish's session")
		for _, key := range keys {
			requireUncounted(t, database, key)
		}
		publish.free()
		if testwait.Receive(t, "the pass to return", returned) {
			t.Fatal("the pass left drift once the parked attempt failed")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
		requireCounted(t, database, keys[1], 2, 3, 1)
		records := rig.requireEndedInTime(t, "a publish parked past the idle bound")
		// 25P03 is the idle bound's: it ends a parked transaction its 500 ms after the
		// transaction's last statement, sooner than the transaction bound's 4 s after its start.
		rig.requireEndedByTheServer(t, records, taskProgressIdleTimeout, "25P03")
	})
	t.Run("an earlier build's row lock is skipped beside an earlier build in the fleet, with no wait", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree, noneOfOne)
		// Registered first: its insert waits for this build's holders of the owner lock gate.
		registerEarlierBuildProcess(t, database)
		held := lockstep.HoldRow(t, database, &lockstep.Hold{Name: keys[1] + "'s row, as the earlier build's writer holds it"},
			`select 1 from issues where key = $1 for update`, keys[1])
		rig := newLifetimeRig(t, database)
		if !reconcilePass(t, rig.service) {
			t.Fatal("the pass found no drift left, with a row held")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
		requireCounted(t, database, keys[2], 0, 1, 1)
		requireUncounted(t, database, keys[1])
		held.Release()
		if reconcilePass(t, rig.service) {
			t.Fatal("the pass after the release left drift")
		}
		requireCounted(t, database, keys[1], 2, 3, 1)
		rig.requireEndedInTime(t, "an earlier build's row lock beside it")
		rig.requireNoLockWait(t)
	})
	t.Run("the statement bound fails every attempt, which halves its page and writes nothing", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree, noneOfOne)
		rig := newLifetimeRig(t, database)
		bounds := taskProgressLimits
		bounds.statement = time.Millisecond
		rig.test.bounds = &bounds
		// A statement the server finishes within the millisecond would pass the bound, so each
		// snapshot waits behind a lock past it: the statement bound, at 1 ms, ends the wait
		// before the lock bound's 200 ms could.
		hold := &lockstep.Hold{Name: "issue_task_progress_rules in access exclusive mode"}
		lockstep.Begin(t, database, hold)
		if _, err := hold.Tx.Exec(ctx, `lock table issue_task_progress_rules in access exclusive mode`); err != nil {
			t.Fatalf("hold the stamps: %v", err)
		}
		if !reconcilePass(t, rig.service) {
			t.Fatal("the pass found no drift left, under a statement bound of 1 ms")
		}
		hold.Release()
		for _, key := range keys {
			requireUncounted(t, database, key)
		}
		records := rig.requireEndedInTime(t, "a statement bound of 1 ms")
		var pages []int
		for _, record := range records {
			if code := pgErrorCode(record.err); code != "57014" {
				t.Errorf("the %s of page %d ended with %v (SQLSTATE %q), want the statement timeout's 57014", record.phase, record.page, record.err, code)
			}
			pages = append(pages, record.page)
		}
		if want := []int{50, 25, 12, 6, 3, 1}; !slices.Equal(pages, want) {
			t.Errorf("the attempts read pages %v, want %v: each failure halves the page, down to one issue", pages, want)
		}
		*rig.test.bounds = taskProgressLimits
		if reconcilePass(t, rig.service) {
			t.Fatal("the pass under the server's bounds left drift")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
	})
	t.Run("the transaction bound ends a publish parked past four seconds with no idle bound", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree)
		rig := newLifetimeRig(t, database)
		bounds := taskProgressLimits
		bounds.idle = 0
		rig.test.bounds = &bounds
		publish := newParkOnce(t)
		rig.test.inPublish = rig.park(t, publish)
		returned := reconcileInTheBackground(t, rig.service)
		pid := testwait.Receive(t, "the publish to park between its owner locks and its write", publish.parked)
		awaitSessionEnded(t, database, pid, "the transaction bound to end the parked publish's session")
		for _, key := range keys {
			requireUncounted(t, database, key)
		}
		publish.free()
		if testwait.Receive(t, "the pass to return", returned) {
			t.Fatal("the pass left drift once the parked attempt failed")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
		records := rig.requireEndedInTime(t, "a publish parked past the transaction bound")
		// With no idle bound, only the transaction bound can end the parked transaction's session.
		rig.requireEndedByTheServer(t, records, 0, "25P04")
	})
}

// requireNoLockWait fails if any transaction of the worker's that the sampler saw waited for a
// lock; requireEndedInTime has stopped the sampler.
func (r *lifetimeRig) requireNoLockWait(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, transaction := range r.sampled {
		for wait := range transaction.waits {
			if strings.HasPrefix(wait, "Lock/") {
				t.Errorf("the worker's backend %d waited for a lock (%s) in its transaction of %s", transaction.pid, wait, transaction.xactStart)
			}
		}
	}
}

// requireLockTimeoutEndedThePublish fails unless the first publish of records ended with the lock
// timeout's SQLSTATE: the 200 ms lock bound, not a later one, ended its wait.
func requireLockTimeoutEndedThePublish(t *testing.T, records []*taskProgressTransaction) {
	t.Helper()
	for _, record := range records {
		if record.phase != "publish" {
			continue
		}
		if code := pgErrorCode(record.err); code != "55P03" {
			t.Errorf("the first publish ended with %v (SQLSTATE %q), want the lock timeout's 55P03", record.err, code)
		}
		return
	}
	t.Error("the pass ran no publish")
}

// requireEndedByTheServer fails unless the server ended the session of the publish the row parked
// (park) by the bound its transaction ran under, and answers that publish's record. The hook read
// the bounds in force inside that transaction: transaction_timeout must be the product's
// taskProgressTransactionTimeout, which is under the five-second rule, and
// idle_in_transaction_session_timeout must be idle. The error the server ended the session with,
// which the hook read from the parked publish's own connection, must carry want: 25P04 is the
// transaction bound's, 25P03 the idle bound's. The worker's own error must be a failure. No clock
// of this process enters it, so no stall of this process moves it; that the bound ends the
// transaction when it says is the server's to keep.
func (r *lifetimeRig) requireEndedByTheServer(t *testing.T, records []*taskProgressTransaction, idle time.Duration, want string) *taskProgressTransaction {
	t.Helper()
	r.mu.Lock()
	parked := slices.Clone(r.parked)
	r.mu.Unlock()
	if len(parked) != 1 {
		t.Fatalf("the row parked %d publishes, want 1", len(parked))
	}
	park := parked[0]
	if park.err != nil {
		t.Fatalf("read the bounds inside the parked publish's transaction on backend %d: %v", park.pid, park.err)
	}
	if park.transactionBound != taskProgressTransactionTimeout || taskProgressTransactionTimeout >= taskTransactionBound {
		t.Errorf("the parked publish's transaction ran under a transaction_timeout of %s, want the product's %s, under %s",
			park.transactionBound, taskProgressTransactionTimeout, taskTransactionBound)
	}
	if park.idleBound != idle {
		t.Errorf("the parked publish's transaction ran under an idle_in_transaction_session_timeout of %s, want %s", park.idleBound, idle)
	}
	if code := pgErrorCode(park.ended); code != want {
		t.Errorf("the server ended the parked publish's session on backend %d with %v (SQLSTATE %q), want %s", park.pid, park.ended, code, want)
	}
	record := park.recordIn(records)
	if record == nil {
		t.Fatalf("the worker's record %d of %d is not the publish the row parked on backend %d", park.record, len(records), park.pid)
	}
	if record.err == nil {
		t.Fatal("the parked publish succeeded, want a failure")
	}
	r.facts.record(t, "the server ended the parked publish's session on backend %d with %v, under a transaction_timeout of %s and an idle_in_transaction_session_timeout of %s; the publish then failed with %v",
		park.pid, park.ended, park.transactionBound, park.idleBound, record.err)
	return record
}

// awaitSessionEnded waits until backend pid is gone from pg_stat_activity: the server ended its
// session.
func awaitSessionEnded(t *testing.T, database *store.Store, pid uint32, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		var sessions int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from pg_stat_activity where pid = $1`, int64(pid)).Scan(&sessions); err != nil {
			t.Fatalf("read whether backend %d is there: %v", pid, err)
		}
		return sessions, sessions == 0
	})
}

// The large-version row: a full batch of issues whose specs are each at the 1-MiB document cap.
// Every transaction the pass opens ends within five seconds - the snapshot reading the batch's
// specs among them, whose page the statement bound halves where one statement cannot read them
// all within it - and every count and stamp converges.
func TestTaskProgressLargeVersionsUseBoundedTransactions(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := make([]string, taskProgressBatch)
	for index := range keys {
		keys[index] = seedUncountedIssue(t, database, index+1, largeSpec(uint64(index), pmdoc.MaxDocumentBytes-1024))
	}
	rig := newLifetimeRig(t, database)
	if reconcilePass(t, rig.service) {
		t.Fatal("the pass left drift with nothing held")
	}
	for _, key := range keys {
		requireCounted(t, database, key, 2, 3, 1)
	}
	records := rig.requireEndedInTime(t, fmt.Sprintf("%d specs of %d bytes", len(keys), pmdoc.MaxDocumentBytes-1024))
	for _, record := range records {
		t.Logf("%s of %d issues: %s, %v", record.phase, record.page, record.ended.Sub(record.began).Round(time.Millisecond), record.err)
	}
}

// largeSpec is a spec of about size bytes: three task items, two of them checked, then a fenced
// block of pseudorandom punctuation. The task reader reads the block as code, so the count phase
// parses it quickly, and the text search parser reads it as blanks, so the triggers that index a
// version write no lexeme of it, while pglz still keeps most of its bytes: the snapshot reads
// about size bytes of each such spec.
func largeSpec(seed uint64, size int) string {
	r := rand.New(rand.NewPCG(seed, 3300))
	const marks = "!$()*,;[]^{|}"
	var b strings.Builder
	b.Grow(size)
	b.WriteString("- [x] first\n- [ ] second\n- [x] third\n\n```text\n")
	for b.Len() < size-128 {
		for range 80 {
			b.WriteByte(marks[r.IntN(len(marks))])
		}
		b.WriteByte('\n')
	}
	b.WriteString("```\n")
	return b.String()
}

// workerApplication names every connection of a lifetime row's worker (newLifetimeRig), so the
// sampler and the row's reads of pg_stat_activity and pg_locks tell its backends from the test's.
const workerApplication = "task progress worker"

// taskTransactionBound is the bound every transaction of the reconciliation keeps: five seconds
// from its start to its end.
const taskTransactionBound = 5 * time.Second

// postgresFacts is the server a lifetime row ran on: its version, and the fsync and
// synchronous_commit it ran with, which the row records with its result.
type postgresFacts struct {
	version, fsync, synchronousCommit string
}

// requirePostgres18 reads the server's facts and fails a row run on a server whose major version
// is not 18: production runs PostgreSQL 18.7, and the bounds use transaction_timeout, which no
// major before 17 has.
func requirePostgres18(t *testing.T, database *store.Store) postgresFacts {
	t.Helper()
	var number int
	var facts postgresFacts
	if err := database.Pool.QueryRow(context.Background(), `
		select current_setting('server_version_num')::int, current_setting('server_version'),
		       current_setting('fsync'), current_setting('synchronous_commit')
	`).Scan(&number, &facts.version, &facts.fsync, &facts.synchronousCommit); err != nil {
		t.Fatalf("read the server's version and settings: %v", err)
	}
	if number/10000 != 18 {
		t.Fatalf("the server is PostgreSQL %s (server_version_num %d), want major 18, the major production runs", facts.version, number)
	}
	return facts
}

// record logs what a lifetime row read, with the server's facts beside it.
func (f postgresFacts) record(t *testing.T, format string, args ...any) {
	t.Helper()
	t.Logf("PostgreSQL %s, fsync %s, synchronous_commit %s: "+format,
		append([]any{f.version, f.fsync, f.synchronousCommit}, args...)...)
}

// lifetimeRig is a lifetime row's worker: a document service on a second pool of the row's
// database, each connection of which names itself workerApplication, whose batches the row drives
// through test (taskProgressTest), every transaction of which it watches by the worker's own
// records and by a sampler of pg_stat_activity.
type lifetimeRig struct {
	facts   postgresFacts
	service *Service
	test    *taskProgressTest
	logs    *storetest.LockedLog

	mu      sync.Mutex
	records []*taskProgressTransaction
	parked  []*parkedPublish
	sampled []*workerTransaction
	stop    func() []*workerTransaction
}

// parkedPublish is a publish a row parked until the server ended its session (lifetimeRig.park),
// as the hook read it inside its transaction just before it parked: its backend, the transaction's
// start (now(), which pg_stat_activity shows as its xact_start), the index its record takes among
// the worker's records, the transaction_timeout and idle_in_transaction_session_timeout in force
// in it, and the read's error; and, once the row freed it, the error the server ended the session
// with, as the hook read it from the connection.
type parkedPublish struct {
	pid                         uint32
	xactStart                   time.Time
	record                      int
	transactionBound, idleBound time.Duration
	err, ended                  error
}

// recordIn is the parked publish's record among records, nil where the record at its index is not
// a publish on its backend.
func (p *parkedPublish) recordIn(records []*taskProgressTransaction) *taskProgressTransaction {
	if p.record >= len(records) || records[p.record].phase != "publish" || records[p.record].pid != p.pid {
		return nil
	}
	return records[p.record]
}

// newLifetimeRig requires PostgreSQL 18 of database (requirePostgres18) and builds the row's worker.
// A row sets the rest of test - its bounds and its parks - before it starts a pass.
func newLifetimeRig(t *testing.T, database *store.Store) *lifetimeRig {
	t.Helper()
	rig := &lifetimeRig{facts: requirePostgres18(t, database)}
	rig.service, rig.logs = hookedTaskProgressService(t, database, Deps{})
	rig.test = &taskProgressTest{afterTransaction: func(record taskProgressTransaction) {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		rig.records = append(rig.records, &record)
	}}
	rig.service.taskProgressTest = rig.test
	rig.stop = sampleWorkerTransactions(t, database)
	return rig
}

// park answers a publish hook that parks the first publish on publish until the test frees it,
// having read, inside that transaction, its start, the transaction_timeout and
// idle_in_transaction_session_timeout in force in it, and the index its record takes among the
// worker's records: a pass runs one transaction at a time, so the parked publish's record is the
// next one. A later publish passes. The row frees the worker only once it has seen the server end
// the session, so the worker's own clock for that publish and this process's sampler stop where
// the row lets them, later than the server's end by however long this process was held up
// meanwhile; requireEndedInTime leaves that transaction out of their checks, and the row judges it
// by what the server reports (requireEndedByTheServer). The server sends the error that ends a
// session before it closes it, so once freed the hook reads that error from the connection, under
// a deadline of the test's own since the transaction's has passed; the worker then finds the
// connection closed.
func (r *lifetimeRig) park(t *testing.T, publish *parkOnce) func(context.Context, pgx.Tx) {
	return func(ctx context.Context, tx pgx.Tx) {
		pid := tx.Conn().PgConn().PID()
		if publish.taken.Load() {
			publish.park(pid)
			return
		}
		parked := &parkedPublish{pid: pid}
		var transactionBound, idleBound int64
		parked.err = tx.QueryRow(ctx, `
			select now(),
			       (select setting::bigint from pg_settings where name = 'transaction_timeout'),
			       (select setting::bigint from pg_settings where name = 'idle_in_transaction_session_timeout')`).
			Scan(&parked.xactStart, &transactionBound, &idleBound)
		parked.transactionBound = time.Duration(transactionBound) * time.Millisecond
		parked.idleBound = time.Duration(idleBound) * time.Millisecond
		r.mu.Lock()
		parked.record = len(r.records)
		r.parked = append(r.parked, parked)
		r.mu.Unlock()
		publish.park(pid)
		// t.Context ends as the test does, so a row that fails before the server ends the
		// session does not hold its cleanup on this read.
		reading, cancel := context.WithTimeout(t.Context(), testwait.UntilGiveUp(t))
		defer cancel()
		var ended error
		for ended == nil {
			message, err := tx.Conn().PgConn().ReceiveMessage(reading)
			if response, ok := message.(*pgproto3.ErrorResponse); ok {
				ended = pgconn.ErrorResponseToPgError(response)
			} else if err != nil {
				ended = err
			}
		}
		r.mu.Lock()
		parked.ended = ended
		r.mu.Unlock()
	}
}

// requireEndedInTime stops the sampler and fails unless every transaction the worker's batches
// opened ended within taskTransactionBound of its start: by the worker's own records, from just
// before its begin to just after its end, and by pg_stat_activity, from its xact_start to the
// first sample that no longer found it, on the database's clock. A publish the row parked (park)
// is left out of both, whose readings of it stop where the row frees it; the record shows them.
// It records the server's facts with what it read, and answers the worker's records; the sampled
// transactions stay for the row to read (the lock waits).
func (r *lifetimeRig) requireEndedInTime(t *testing.T, what string) []*taskProgressTransaction {
	t.Helper()
	sampled := r.stop()
	r.mu.Lock()
	records := slices.Clone(r.records)
	parked := slices.Clone(r.parked)
	r.sampled = sampled
	r.mu.Unlock()
	if len(records) == 0 {
		t.Fatalf("%s: the worker recorded no transaction", what)
	}
	ownParked := map[*taskProgressTransaction]bool{}
	sampledParked := map[*workerTransaction]bool{}
	var notes []string
	for _, park := range parked {
		record := park.recordIn(records)
		if record == nil {
			t.Errorf("%s: the worker's record %d of %d is not the publish the row parked on backend %d", what, park.record, len(records), park.pid)
			continue
		}
		ownParked[record] = true
		note := fmt.Sprintf("; the parked publish on backend %d, judged by what the server reports: %s by the worker's own clock", park.pid, record.ended.Sub(record.began).Round(time.Millisecond))
		if i := slices.IndexFunc(sampled, func(transaction *workerTransaction) bool {
			return transaction.pid == int64(park.pid) && transaction.xactStart.Equal(park.xactStart)
		}); i >= 0 && !sampled[i].ended.IsZero() {
			sampledParked[sampled[i]] = true
			note += fmt.Sprintf(" and %s in pg_stat_activity", sampled[i].ended.Sub(sampled[i].xactStart).Round(time.Millisecond))
		}
		notes = append(notes, note)
	}
	var ownLongest, sampledLongest time.Duration
	var owns, seen int
	for _, record := range records {
		if ownParked[record] {
			continue
		}
		owns++
		lasted := record.ended.Sub(record.began)
		ownLongest = max(ownLongest, lasted)
		if lasted >= taskTransactionBound {
			t.Errorf("%s: the worker's %s of %d issues on backend %d lasted %s by its own clock, want under %s",
				what, record.phase, record.page, record.pid, lasted, taskTransactionBound)
		}
	}
	for _, transaction := range sampled {
		if sampledParked[transaction] {
			continue
		}
		seen++
		if transaction.ended.IsZero() {
			t.Errorf("%s: the worker's transaction on backend %d from %s was still open when the sampler stopped", what, transaction.pid, transaction.xactStart)
			continue
		}
		lasted := transaction.ended.Sub(transaction.xactStart)
		sampledLongest = max(sampledLongest, lasted)
		if lasted >= taskTransactionBound {
			t.Errorf("%s: pg_stat_activity showed the worker's transaction on backend %d from %s for %s, want under %s",
				what, transaction.pid, transaction.xactStart, lasted, taskTransactionBound)
		}
	}
	r.facts.record(t, "%s: %d transactions by the worker's own clock, the longest %s; %d seen in pg_stat_activity, the longest %s%s",
		what, owns, ownLongest.Round(time.Millisecond), seen, sampledLongest.Round(time.Millisecond), strings.Join(notes, ""))
	return records
}

// workerTransaction is one transaction of the worker's as the sampler saw it: its backend, its
// xact_start, the database's clock at the first sample that no longer found it open (zero while
// none has), and each wait event a sample found its backend in, as type/event.
type workerTransaction struct {
	pid       int64
	xactStart time.Time
	ended     time.Time
	waits     map[string]bool
}

// sampleWorkerTransactions starts reading, every millisecond on a connection of its own, the
// transactions of database's backends named workerApplication, and answers stop, which takes one
// more whole sample, ends the reading and answers each transaction seen, in the order first seen.
// Each read is a statement of its own, so each reads pg_stat_activity afresh.
func sampleWorkerTransactions(t *testing.T, database *store.Store) (stop func() []*workerTransaction) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		cancel()
		t.Fatalf("connect the worker's sampler: %v", err)
	}
	// The left join answers the clock when no backend of the worker is in a transaction.
	const query = `
		select clock_timestamp(), a.pid, a.xact_start, coalesce(a.wait_event_type, ''), coalesce(a.wait_event, '')
		from (select 1) as one
		left join pg_stat_activity a
		  on a.datname = current_database() and a.application_name = $1 and a.xact_start is not null`
	type key struct {
		pid   int64
		start time.Time
	}
	var (
		seen    []*workerTransaction
		failure error
		samples atomic.Int64
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		open := map[key]*workerTransaction{}
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			rows, err := conn.Query(ctx, query, workerApplication)
			if err != nil {
				if ctx.Err() == nil {
					failure = err
				}
				return
			}
			var at time.Time
			now := map[key]bool{}
			for rows.Next() {
				var pid *int64
				var start *time.Time
				var waitType, waitEvent string
				if err := rows.Scan(&at, &pid, &start, &waitType, &waitEvent); err != nil {
					rows.Close()
					if ctx.Err() == nil {
						failure = err
					}
					return
				}
				if pid == nil || start == nil {
					continue
				}
				k := key{pid: *pid, start: *start}
				now[k] = true
				transaction := open[k]
				if transaction == nil {
					transaction = &workerTransaction{pid: *pid, xactStart: *start, waits: map[string]bool{}}
					open[k] = transaction
					seen = append(seen, transaction)
				}
				if waitType != "" {
					transaction.waits[waitType+"/"+waitEvent] = true
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				if ctx.Err() == nil {
					failure = err
				}
				return
			}
			for k, transaction := range open {
				if !now[k] {
					transaction.ended = at
					delete(open, k)
				}
			}
			samples.Add(1)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	var once sync.Once
	end := func() {
		cancel()
		<-done
		_ = conn.Close(context.Background())
	}
	testcleanup.Add(t, func() { once.Do(end) })
	return func() []*workerTransaction {
		t.Helper()
		// Two more samples, so one began after this call: a transaction that ended before it is
		// found ended.
		from := samples.Load()
		select {
		case <-done:
		default:
			testwait.Until(t, "the worker's sampler to take one more whole sample", func() (int64, bool) {
				select {
				case <-done:
					return 0, true
				default:
				}
				taken := samples.Load()
				return taken, taken >= from+2
			})
		}
		once.Do(end)
		if failure != nil {
			t.Fatalf("sample the worker's transactions: %v", failure)
		}
		return seen
	}
}

// parkOnce parks the first call of a batch's hook until the test frees it: it sends the backend
// it was given (0 for the count phase) on parked, and waits. A later call passes. The test's
// cleanup frees it, so a row that fails leaves no batch parked.
type parkOnce struct {
	parked chan uint32
	freed  chan struct{}
	taken  atomic.Bool
	free   func()
}

func newParkOnce(t *testing.T) *parkOnce {
	t.Helper()
	p := &parkOnce{parked: make(chan uint32, 1), freed: make(chan struct{})}
	var freeOnce sync.Once
	p.free = func() { freeOnce.Do(func() { close(p.freed) }) }
	testcleanup.Add(t, p.free)
	return p
}

func (p *parkOnce) park(pid uint32) {
	if !p.taken.CompareAndSwap(false, true) {
		return
	}
	p.parked <- pid
	<-p.freed
}
