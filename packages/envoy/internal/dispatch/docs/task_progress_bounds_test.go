package docs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each transaction a batch opens ends within five seconds of its start, by the worker's own begin
// and end and by pg_stat_activity, whatever holds it: no transaction waits on a lock another
// process holds longer than the lock timeout, and the statement, idle and transaction bounds end
// it on the server where the client stalls. A failed attempt writes no count and no stamp, and a
// pass after the holder lets go counts what it left.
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
		// The idle bound is off, so the lock bound alone ends the publish. At its 500 ms, a worker
		// the runner stalls between the publish's begin and its statements has its session ended
		// idle in transaction (25P03) before the statement meets the lock, as the statement-bound
		// row's run did (#10311's merge-group run 50305104428).
		bounds := taskProgressLimits
		bounds.idle = 0
		// The statement bound is at the transaction bound, where it ends no statement before the
		// transaction bound ends the transaction: a loaded runner can stretch the publish's owner
		// lock statement past the 1 s bound, which would end that attempt before it meets the lock.
		bounds.statement = bounds.transaction
		rig.test.bounds = &bounds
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
		// The idle bound is off, as in the row above, so the lock bound alone ends the publish.
		bounds := taskProgressLimits
		bounds.idle = 0
		// The statement bound is at the transaction bound, as in the row above.
		bounds.statement = bounds.transaction
		rig.test.bounds = &bounds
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
		// The statement bound is at the transaction bound, as in the first lock-timeout row, so an
		// attempt whose owner lock statement a loaded runner stretches past 1 s does not take the
		// parked publish's place.
		bounds := taskProgressLimits
		bounds.statement = bounds.transaction
		rig.test.bounds = &bounds
		publish := newParkOnce(t)
		rig.test.inPublish = func(_ context.Context, pid uint32) { publish.park(pid) }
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
		records := rig.requireEndedInTime(t, "a publish parked past the idle bound", pid)
		parked := requireEndedByTheServer(t, records, pid, pgerrcode.IdleInTransactionSessionTimeout)
		sampled := rig.sampledOf(pid)
		if sampled == nil {
			t.Fatalf("pg_stat_activity never showed the parked publish's backend %d", pid)
		}
		rig.requireServerEnded(t, sampled)
		// requireEndedByTheServer takes a failure with no SQLSTATE, as a client reads a session the
		// server closed, so the time tells the bound: the idle bound ends the session about its
		// 500 ms after the publish parks, and the transaction bound no sooner than 4 s after the
		// transaction's start (the row with no idle bound), which the five-second rule admits too.
		if lasted := sampled.end().Sub(sampled.xactStart); lasted >= taskProgressTransactionTimeout-taskProgressIdleTimeout {
			t.Errorf("the parked publish's transaction ended %s after its start, as late as the transaction bound of %s ends one, not the idle bound of %s", lasted, taskProgressTransactionTimeout, taskProgressIdleTimeout)
		}
		t.Logf("the parked publish ended with %v, %s after its transaction's start", parked.err, sampled.end().Sub(sampled.xactStart).Round(time.Millisecond))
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
		// The idle bound is off, so the statement bound alone ends each attempt. At its 500 ms, a
		// worker the runner stalls between its begin and its snapshot's statement has its session
		// ended idle in transaction (25P03) before the statement is sent, as #10311's merge-group
		// run 50305104428 did at page 25. The idle bound's own row is the one parked between two
		// statements.
		bounds.idle = 0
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
			if !store.ReadSQLState(record.err).Is(pgerrcode.QueryCanceled) {
				t.Errorf("the %s of page %d ended with %v, want the statement timeout's SQLSTATE %s", record.phase, record.page, record.err, pgerrcode.QueryCanceled)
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
		// The statement bound is at the transaction bound, as in the idle bound's row.
		bounds.statement = bounds.transaction
		rig.test.bounds = &bounds
		publish := newParkOnce(t)
		rig.test.inPublish = func(_ context.Context, pid uint32) { publish.park(pid) }
		returned := reconcileInTheBackground(t, rig.service)
		pid := testwait.Receive(t, "the publish to park between its owner locks and its write", publish.parked)
		parkedAt := time.Now()
		awaitSessionEnded(t, database, pid, "the transaction bound to end the parked publish's session")
		for _, key := range keys {
			requireUncounted(t, database, key)
		}
		publish.free()
		if testwait.Receive(t, "the pass to return", returned) {
			t.Fatal("the pass left drift once the parked attempt failed")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
		records := rig.requireEndedInTime(t, "a publish parked past the transaction bound", pid)
		// The pinned pgerrcode does not name PostgreSQL 17's transaction_timeout, SQLSTATE 25P04,
		// so the code is built from its class.
		parked := requireEndedByTheServer(t, records, pid, pgerrcode.InvalidTransactionState[:2]+"P04")
		sampled := rig.sampledOf(pid)
		if sampled == nil {
			t.Fatalf("pg_stat_activity never showed the parked publish's backend %d", pid)
		}
		rig.requireServerEnded(t, sampled)
		// With no idle bound, nothing ends the session before the transaction bound does.
		if lasted := sampled.end().Sub(sampled.xactStart); lasted < taskProgressTransactionTimeout-100*time.Millisecond {
			t.Errorf("the parked publish's transaction ended %s after its start, before the transaction bound of %s", lasted, taskProgressTransactionTimeout)
		}
		rig.facts.record(t, "the publish parked %s, and ended with %v", time.Since(parkedAt).Round(time.Millisecond), parked.err)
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
		if !store.ReadSQLState(record.err).Is(pgerrcode.LockNotAvailable) {
			t.Errorf("the first publish ended with %v, want the lock timeout's SQLSTATE %s", record.err, pgerrcode.LockNotAvailable)
		}
		return
	}
	t.Error("the pass ran no publish")
}

// requireEndedByTheServer answers the publish that parked on backend pid among records, and fails
// unless it ended with an error, which wraps want where it wraps the server's own error. That
// publish is the last one recorded on pid: the server ended its session, so no later transaction
// ran on it, and an earlier publish on that pooled backend is an attempt the round retried.
func requireEndedByTheServer(t *testing.T, records []*taskProgressTransaction, pid uint32, want string) *taskProgressTransaction {
	t.Helper()
	var parked *taskProgressTransaction
	for _, record := range records {
		if record.phase == "publish" && record.pid == pid {
			parked = record
		}
	}
	if parked == nil {
		t.Fatalf("the worker recorded no publish on backend %d", pid)
	}
	if parked.err == nil {
		t.Fatal("the parked publish succeeded, want a failure")
	}
	if state := store.ReadSQLState(parked.err); state.PgError() != nil && !state.Is(want) {
		t.Errorf("the parked publish ended with %v, want SQLSTATE %s", parked.err, want)
	}
	return parked
}

// awaitSessionEnded waits until backend pid is gone from pg_stat_activity: the server ended its
// session.
func awaitSessionEnded(t *testing.T, database *store.Store, pid uint32, what string) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, what, func() (readOrError[int], bool) {
		var sessions readOrError[int]
		sessions.Err = database.Pool.QueryRow(reading,
			`select count(*) from pg_stat_activity where pid = $1`, int64(pid)).Scan(&sessions.Read)
		return sessions, sessions.Err == nil && sessions.Read == 0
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
	server  *serverLog

	mu      sync.Mutex
	records []*taskProgressTransaction
	sampled []*workerTransaction
	stop    func() []*workerTransaction
}

// newLifetimeRig requires PostgreSQL 18 of database (requirePostgres18) and builds the row's worker.
// A row sets the rest of test - its bounds and its parks - before it starts a pass.
func newLifetimeRig(t *testing.T, database *store.Store) *lifetimeRig {
	t.Helper()
	rig := &lifetimeRig{facts: requirePostgres18(t, database), server: openServerLog(t)}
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

// requireEndedInTime stops the sampler and fails unless every transaction the worker's batches
// opened ended within taskTransactionBound of its start: by the worker's own records, from just
// before its begin to just after its end, and on the server's clock, from its xact_start to its
// end (workerTransaction.end). The publish that the row parked on backend parked is judged by the
// server's clock alone: its own record counts the park, which the test ends only once it has seen
// the server end the session, so a pause of this process lengthens it while the server's record
// stays where the server put it. It records the server's facts with what it read, and answers the
// worker's records; the sampled transactions stay for the row to read (sampledOf, the lock waits).
func (r *lifetimeRig) requireEndedInTime(t *testing.T, what string, parked ...uint32) []*taskProgressTransaction {
	t.Helper()
	sampled := r.stop()
	if r.server != nil {
		r.server.endSessions(t, sampled)
	}
	r.mu.Lock()
	records := slices.Clone(r.records)
	r.sampled = sampled
	r.mu.Unlock()
	if len(records) == 0 {
		t.Fatalf("%s: the worker recorded no transaction", what)
	}
	var ownLongest, sampledLongest time.Duration
	for _, record := range records {
		if record.phase == "publish" && slices.Contains(parked, record.pid) {
			continue
		}
		lasted := record.ended.Sub(record.began)
		ownLongest = max(ownLongest, lasted)
		if lasted >= taskTransactionBound {
			t.Errorf("%s: the worker's %s of %d issues on backend %d lasted %s by its own clock, want under %s",
				what, record.phase, record.page, record.pid, lasted, taskTransactionBound)
		}
	}
	for _, transaction := range sampled {
		if transaction.ended.IsZero() {
			t.Errorf("%s: the worker's transaction on backend %d from %s was still open when the sampler stopped", what, transaction.pid, transaction.xactStart)
			continue
		}
		lasted := transaction.end().Sub(transaction.xactStart)
		sampledLongest = max(sampledLongest, lasted)
		if lasted >= taskTransactionBound {
			t.Errorf("%s: the worker's transaction on backend %d from %s lasted %s on the server's clock, want under %s; %s",
				what, transaction.pid, transaction.xactStart, lasted, taskTransactionBound, transaction.endsRead())
		}
	}
	r.facts.record(t, "%s: %d transactions by the worker's own clock, the longest %s; %d seen in pg_stat_activity, the longest %s on the server's clock%s",
		what, len(records), ownLongest.Round(time.Millisecond), len(sampled), sampledLongest.Round(time.Millisecond), r.server.named())
	return records
}

// sampledOf is the sampled transaction of backend pid that lasted longest, nil where the sampler
// saw none; requireEndedInTime has stopped the sampler.
func (r *lifetimeRig) sampledOf(pid uint32) *workerTransaction {
	r.mu.Lock()
	defer r.mu.Unlock()
	var longest *workerTransaction
	for _, transaction := range r.sampled {
		if transaction.pid == int64(pid) && (longest == nil || transaction.end().Sub(transaction.xactStart) > longest.end().Sub(longest.xactStart)) {
			longest = transaction
		}
	}
	return longest
}

// requireServerEnded fails where the row reads the server's log and that log names no end of the
// parked publish's transaction: the bound the row tests ends that session in the server, whose
// backend writes the line as it ends it.
func (r *lifetimeRig) requireServerEnded(t *testing.T, parked *workerTransaction) {
	t.Helper()
	if r.server != nil && parked.serverEnded.IsZero() {
		t.Errorf("the server's log %s names no end of the parked publish's transaction on backend %d from %s; %s",
			r.server.path, parked.pid, parked.xactStart, parked.endsRead())
	}
}

// workerTransaction is one transaction of the worker's as the sampler saw it: its backend, its
// xact_start, the server's clock at the last look that found it open and at the first look that no
// longer did (zero while none has), each wait event a look found its backend in, as type/event,
// and, where the server's log names it, the moment the server ended its session.
type workerTransaction struct {
	pid         int64
	xactStart   time.Time
	lastSeen    time.Time
	ended       time.Time
	serverEnded time.Time
	waits       map[string]bool
}

// end is when the transaction ended on the server's clock: the moment the server's log names, which
// the backend that ended it wrote, or else the first look of the sampler that no longer found it.
// A stall of the sampler moves that look, and so lengthens the second reading by the stall.
func (w *workerTransaction) end() time.Time {
	if !w.serverEnded.IsZero() {
		return w.serverEnded
	}
	return w.ended
}

// endsRead names, for a failure message, the times the end was read from.
func (w *workerTransaction) endsRead() string {
	read := fmt.Sprintf("the sampler last saw it open %s after its start, and first missed it %s after", w.lastSeen.Sub(w.xactStart), w.ended.Sub(w.xactStart))
	if !w.serverEnded.IsZero() {
		read = fmt.Sprintf("the server's log ended it %s after its start; %s", w.serverEnded.Sub(w.xactStart), read)
	}
	return read
}

// serverLog is the log of the row's PostgreSQL server, the file DISPATCH_TEST_POSTGRES_LOG names; a
// relative name is a file of $TEST_UNDECLARED_OUTPUTS_DIR, where //bazel/postgres:server writes its
// log (bazel/go/services.bzl, bazel/postgres/pg_server.sh). Each line starts with the server's
// default prefix, `%m [%p] `: the moment its backend wrote it, in UTC, and that backend's pid. from
// is the file's length when the row began, so the row reads only the lines written since.
type serverLog struct {
	path string
	from int64
}

// openServerLog answers the server's log, nil where DISPATCH_TEST_POSTGRES_LOG names none, as on a
// developer's server: the rows then read each end from the sampler alone.
func openServerLog(t *testing.T) *serverLog {
	t.Helper()
	path := os.Getenv("DISPATCH_TEST_POSTGRES_LOG")
	if path == "" {
		return nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("read the server's log that DISPATCH_TEST_POSTGRES_LOG names: %v", err)
	}
	return &serverLog{path: path, from: info.Size()}
}

// named is the server's log, for the facts a row records; nothing where the row reads none.
func (l *serverLog) named() string {
	if l == nil {
		return ""
	}
	return ", each session the server ended read from its log"
}

// serverEndLine is the line a backend writes as its transaction or idle bound ends its session.
var serverEndLine = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\.\d{3} UTC) \[(\d+)\] FATAL:  terminating connection due to (?:transaction|idle-in-transaction) timeout$`)

// endSessions sets serverEnded on each sampled transaction whose session the server ended since
// the row began. A pooled backend runs several transactions, and a session the server ends runs
// none after its line, so the line belongs to the backend's last transaction that began at or
// before it. The backend writes the line before it leaves pg_stat_activity, so the line may come
// before the sampler's last look that found the transaction open, and comes no later than its
// first look that did not.
func (l *serverLog) endSessions(t *testing.T, sampled []*workerTransaction) {
	t.Helper()
	file, err := os.Open(l.path)
	if err != nil {
		t.Fatalf("read the server's log: %v", err)
	}
	defer file.Close()
	if _, err := file.Seek(l.from, io.SeekStart); err != nil {
		t.Fatalf("read the server's log from where the row began: %v", err)
	}
	ends := map[int64][]time.Time{}
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 64*1024), 1<<20)
	for lines.Scan() {
		match := serverEndLine.FindStringSubmatch(lines.Text())
		if match == nil {
			continue
		}
		at, err := time.Parse("2006-01-02 15:04:05.000 MST", match[1])
		if err != nil {
			t.Fatalf("read the server's log: the time of %q: %v", lines.Text(), err)
		}
		pid, err := strconv.ParseInt(match[2], 10, 64)
		if err != nil {
			t.Fatalf("read the server's log: the backend of %q: %v", lines.Text(), err)
		}
		ends[pid] = append(ends[pid], at)
	}
	if err := lines.Err(); err != nil {
		t.Fatalf("read the server's log: %v", err)
	}
	for pid, times := range ends {
		for _, at := range times {
			var ended *workerTransaction
			for _, transaction := range sampled {
				if transaction.pid == pid && !transaction.xactStart.After(at) && (ended == nil || transaction.xactStart.After(ended.xactStart)) {
					ended = transaction
				}
			}
			if ended != nil && (ended.ended.IsZero() || !at.After(ended.ended)) {
				ended.serverEnded = at
			}
		}
	}
}

// The advisory lock keys of the sampler's loop (workerSamplerFunction), in the row's own database:
// the loop holds samplerStarted while it runs, and takes samplerStop once the test lets it go.
const (
	samplerLockClass = 7445
	samplerStarted   = 1
	samplerStop      = 2
)

// workerSamplerFunction is the sampler's loop, a function of the sampler's own session (pg_temp).
// It takes the started lock, so the test knows that it runs, then every millisecond reads
// pg_stat_activity afresh and keeps, for each transaction of a backend named app, its backend, its
// xact_start, the wait events a look found it in, the server's clock as the last look that found
// it open began, and the server's clock once the first look that no longer found it had read
// pg_stat_activity. That end is taken after the read, so it is no earlier than the moment the
// backend left, which the server's log names (serverLog.endSessions): a clock taken before the
// read would put the end of a backend that left between the two before the end the log names.
// Once it takes the stop lock, which the test holds until it stops the sampler, it looks once more
// and answers what it kept, in the order first seen. It also answers at give_up, so a row that
// never stops it leaves no loop running.
const workerSamplerFunction = `
create function pg_temp.sample_worker_transactions(app text, class int, started int, stop int, give_up timestamptz)
returns table(backend int, began timestamptz, last_seen_at timestamptz, ended_at timestamptz, wait_events text[])
language plpgsql as $$
declare
	looked timestamptz;
	missed timestamptz;
	looks bigint := 0;
	stopping boolean := false;
begin
	perform pg_advisory_lock(class, started);
	create temp table worker_transactions (
		pid int, xact_start timestamptz, first_look bigint, last_seen timestamptz, ended timestamptz,
		waits text[] not null default '{}', primary key (pid, xact_start)) on commit drop;
	loop
		perform pg_stat_clear_snapshot();
		looked := clock_timestamp();
		looks := looks + 1;
		insert into worker_transactions as w (pid, xact_start, first_look, last_seen, waits)
		select a.pid, a.xact_start, looks, looked,
		       case when a.wait_event_type is null then '{}'::text[] else array[a.wait_event_type || '/' || a.wait_event] end
		from pg_stat_activity a
		where a.datname = current_database() and a.application_name = app and a.xact_start is not null
		on conflict (pid, xact_start) do update set last_seen = excluded.last_seen,
			waits = case when excluded.waits <@ w.waits then w.waits else w.waits || excluded.waits end;
		missed := clock_timestamp();
		update worker_transactions w set ended = missed
		where w.ended is null and not exists (
			select 1 from pg_stat_activity a where a.pid = w.pid and a.xact_start = w.xact_start);
		exit when stopping or looked > give_up;
		stopping := pg_try_advisory_lock(class, stop);
		perform pg_sleep(0.001);
	end loop;
	return query select w.pid, w.xact_start, w.last_seen, w.ended, w.waits from worker_transactions w order by w.first_look, w.pid;
end $$`

// sampleWorkerTransactions starts the sampler's loop (workerSamplerFunction) as one statement on a
// connection of its own, and answers stop, which lets the loop take one more whole look and
// answers each transaction it saw, in the order first seen. The loop runs inside the server, in a
// backend of its own, and takes each time it records from the server's clock: a pause of this test
// process, such as a garbage collection that stops every goroutine, stops none of its looks and
// moves none of its times, since its answer waits in the socket until the test reads it.
func sampleWorkerTransactions(t *testing.T, database *store.Store) (stop func() []*workerTransaction) {
	t.Helper()
	ctx := context.Background()
	config := database.Pool.Config().ConnConfig
	sampler, err := pgx.ConnectConfig(ctx, config.Copy())
	if err != nil {
		t.Fatalf("connect the worker's sampler: %v", err)
	}
	holder, err := pgx.ConnectConfig(ctx, config.Copy())
	if err != nil {
		_ = sampler.Close(ctx)
		t.Fatalf("connect the sampler's stop: %v", err)
	}
	closeBoth := func() {
		_ = sampler.Close(context.Background())
		_ = holder.Close(context.Background())
	}
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1, $2)`, samplerLockClass, samplerStop); err != nil {
		closeBoth()
		t.Fatalf("hold the sampler's stop: %v", err)
	}
	// The loop is one statement that lasts the whole row, so no bound of the session may end it.
	if _, err := sampler.Exec(ctx, "set statement_timeout = 0; set lock_timeout = 0; set transaction_timeout = 0; set idle_in_transaction_session_timeout = 0"); err != nil {
		closeBoth()
		t.Fatalf("lift the sampler's session bounds: %v", err)
	}
	if _, err := sampler.Exec(ctx, workerSamplerFunction); err != nil {
		closeBoth()
		t.Fatalf("create the sampler's loop: %v", err)
	}
	var giveUp *time.Time
	if at, bounded := testwait.GiveUpAt(t); bounded {
		giveUp = &at
	}
	var (
		seen    []*workerTransaction
		failure error
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		rows, err := sampler.Query(ctx, `select backend, began, last_seen_at, ended_at, wait_events from pg_temp.sample_worker_transactions($1, $2, $3, $4, $5)`,
			workerApplication, samplerLockClass, samplerStarted, samplerStop, giveUp)
		if err != nil {
			failure = err
			return
		}
		defer rows.Close()
		for rows.Next() {
			transaction := &workerTransaction{waits: map[string]bool{}}
			var ended *time.Time
			var waits []string
			if err := rows.Scan(&transaction.pid, &transaction.xactStart, &transaction.lastSeen, &ended, &waits); err != nil {
				failure = err
				return
			}
			if ended != nil {
				transaction.ended = *ended
			}
			for _, wait := range waits {
				transaction.waits[wait] = true
			}
			seen = append(seen, transaction)
		}
		failure = rows.Err()
	}()
	loop := int64(sampler.PgConn().PID())
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "the worker's sampler to start its loop in the server", func() (readOrError[bool], bool) {
		select {
		case <-done:
			closeBoth()
			t.Fatalf("the worker's sampler ended before its loop started: %v", failure)
		default:
		}
		var started readOrError[bool]
		started.Err = holder.QueryRow(reading, `select exists(select 1 from pg_locks where locktype = 'advisory' and pid = $1
			and classid = $2 and objid = $3 and objsubid = 2 and granted)`, loop, samplerLockClass, samplerStarted).Scan(&started.Read)
		return started, started.Err == nil && started.Read
	})
	var once sync.Once
	end := func() {
		if _, err := holder.Exec(context.Background(), `select pg_advisory_unlock($1, $2)`, samplerLockClass, samplerStop); err != nil {
			// The loop ends at its give-up even so; the error is the row's to report.
			<-done
			closeBoth()
			failure = errors.Join(failure, fmt.Errorf("let the sampler's loop stop: %w", err))
			return
		}
		<-done
		closeBoth()
	}
	testcleanup.Add(t, func() { once.Do(end) })
	return func() []*workerTransaction {
		t.Helper()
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
