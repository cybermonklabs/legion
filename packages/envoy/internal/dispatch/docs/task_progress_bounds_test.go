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
		records := rig.requireEndedInTime(t, "a publish parked past the idle bound")
		parked := requireEndedByTheServer(t, records, pid, "25P03")
		sampled := rig.sampledOf(pid)
		if sampled == nil {
			t.Fatalf("pg_stat_activity never showed the parked publish's backend %d", pid)
		}
		// requireEndedByTheServer takes a failure with no SQLSTATE, as a client reads a session the
		// server closed, so the time tells the bound: the idle bound ends the session about its
		// 500 ms after the publish parks, and the transaction bound no sooner than 4 s after the
		// transaction's start (the row with no idle bound), which the five-second rule admits too.
		if lasted := sampled.ended.Sub(sampled.xactStart); lasted >= taskProgressTransactionTimeout-taskProgressIdleTimeout {
			t.Errorf("the parked publish's transaction ended %s after its start, as late as the transaction bound of %s ends one, not the idle bound of %s", lasted, taskProgressTransactionTimeout, taskProgressIdleTimeout)
		}
		t.Logf("the parked publish ended with %v, %s after its transaction's start", parked.err, sampled.ended.Sub(sampled.xactStart).Round(time.Millisecond))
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
		// The lock bound is 1 ms too, so it is set past the statement bound here: the row is the
		// statement bound's.
		bounds.lock = time.Second
		// The idle bound is off, so the statement bound alone ends each attempt. At its 500 ms, a
		// worker the runner stalls between its begin and its snapshot's statement has its session
		// ended idle in transaction (25P03) before the statement is sent, as #10311's merge-group
		// run 50305104428 did at page 25. The idle bound's own row is the one parked between two
		// statements.
		bounds.idle = 0
		rig.test.bounds = &bounds
		// A statement the server finishes within the millisecond would pass the bound, so each
		// snapshot waits behind a lock past it: the statement bound, at 1 ms, ends the wait
		// before the lock bound could.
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
	t.Run("the transaction bound ends a publish held in its write past four seconds, under a session default of five seconds", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree)
		// Every session of the row's database opened from here on, the worker's among them, starts
		// with transaction_timeout at 5 s, which a transaction inherits at its begin. The begin
		// query sets 0 before 4 s, so the batch's own 4 s bound ends the held publish, not the
		// session default's 5 s; its control, the begin query without the 0 (control cZ), ends it
		// at the client's deadline instead.
		var name string
		if err := database.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(ctx, "alter database "+pgx.Identifier{name}.Sanitize()+" set transaction_timeout = '5s'"); err != nil {
			t.Fatalf("set the database's default transaction_timeout: %v", err)
		}
		// The first publish's write of an issue's row sleeps 10 s on the server, with the client
		// waiting for its answer, and the statement bound is lifted past it: the transaction bound
		// ends the write, and the client, whose deadline is taskProgressClientMargin later, reads
		// the server's FATAL 25P04. Its control, a client deadline before the bound (control
		// cD), reads its own deadline and no code.
		if _, err := database.Pool.Exec(ctx, `create sequence test_held_publish_tries;
			create function test_held_publish() returns trigger language plpgsql as $$
			  begin perform pg_sleep(case when nextval('test_held_publish_tries') = 1 then 10 else 0 end); return new; end $$;
			create trigger test_held_publish before update on issues for each row execute function test_held_publish()`); err != nil {
			t.Fatalf("hold the first publish's write: %v", err)
		}
		rig := newLifetimeRig(t, database)
		bounds := taskProgressLimits
		bounds.statement = 10 * time.Second
		rig.test.bounds = &bounds
		if reconcilePass(t, rig.service) {
			t.Fatal("the pass left drift once the held attempt failed")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
		requireCounted(t, database, keys[1], 2, 3, 1)
		records := rig.requireEndedInTime(t, "a publish held past the transaction bound")
		index := slices.IndexFunc(records, func(record *taskProgressTransaction) bool { return record.phase == "publish" && record.err != nil })
		if index < 0 {
			t.Fatal("no publish of the pass failed, want the held one ended at the transaction bound")
		}
		held := records[index]
		code := pgErrorCode(held.err)
		if code != "25P04" {
			t.Errorf("the held publish ended with %v (code %q), want the server's transaction timeout, 25P04", held.err, code)
		}
		sampled := rig.sampledOf(held.pid)
		if sampled == nil {
			t.Fatalf("pg_stat_activity never showed the held publish's backend %d", held.pid)
		}
		lasted := sampled.ended.Sub(sampled.xactStart)
		if lasted < taskProgressTransactionTimeout-100*time.Millisecond || lasted >= taskProgressTransactionTimeout+500*time.Millisecond {
			t.Errorf("the held publish's transaction ended %s after its start, want at its own bound of %s", lasted, taskProgressTransactionTimeout)
		}
		if retried := rig.logs.Lines("the batch wrote nothing and is retried smaller"); !strings.Contains(retried, "code=25P04 ") {
			t.Errorf("the pass logged the failed batch as %q, want it with code 25P04", retried)
		}
		// The retry after the cut commits and says so: its line names both issues and the pass's
		// one retry before it; the held publish, which committed nothing, wrote no such line.
		var retry string
		for line := range strings.Lines(rig.logs.Lines(taskProgressBatchCommitted)) {
			if strings.Contains(line, "written=2 ") && strings.Contains(line, keys[0]) && strings.Contains(line, keys[1]) && strings.Contains(line, "retry=1 ") {
				retry = line
			}
		}
		if retry == "" {
			t.Errorf("the pass logged its committed batches as %q, want one writing %s and %s at retry 1", rig.logs.Lines(taskProgressBatchCommitted), keys[0], keys[1])
		}
		rig.facts.record(t, "the held publish ended %s after its start with %v (code %q)", lasted.Round(time.Millisecond), held.err, code)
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
// timeout's SQLSTATE within publishTryEnds of its begin: the publish's 1 ms try, not a later bound,
// ended its wait.
func requireLockTimeoutEndedThePublish(t *testing.T, records []*taskProgressTransaction) {
	t.Helper()
	for _, record := range records {
		if record.phase != "publish" {
			continue
		}
		if code := pgErrorCode(record.err); code != "55P03" {
			t.Errorf("the first publish ended with %v (SQLSTATE %q), want the lock timeout's 55P03", record.err, code)
		}
		if lasted := record.ended.Sub(record.began); lasted >= publishTryEnds {
			t.Errorf("the first publish lasted %s from its begin to its end, want under %s: it waited for the lock rather than tried it", lasted, publishTryEnds)
		} else {
			t.Logf("the first publish lasted %s from its begin to its end", lasted)
		}
		return
	}
	t.Error("the pass ran no publish")
}

// publishTryEnds is how soon a publish refused a lock ends: its begin, its owner locks' try, the
// write's 1 ms try and its rollback, with room for a loaded machine, and short of a wait bounded
// by a lock_timeout of 200 ms or more.
const publishTryEnds = 100 * time.Millisecond

// requireEndedByTheServer answers the publish of backend pid among records, and fails unless it
// ended with an error, which wraps want where it wraps the server's own error.
func requireEndedByTheServer(t *testing.T, records []*taskProgressTransaction, pid uint32, want string) *taskProgressTransaction {
	t.Helper()
	index := slices.IndexFunc(records, func(record *taskProgressTransaction) bool {
		return record.phase == "publish" && record.pid == pid
	})
	if index < 0 {
		t.Fatalf("the worker recorded no publish on backend %d", pid)
	}
	parked := records[index]
	if parked.err == nil {
		t.Fatal("the parked publish succeeded, want a failure")
	}
	if code := pgErrorCode(parked.err); code != "" && code != want {
		t.Errorf("the parked publish ended with %v (SQLSTATE %q), want %s", parked.err, code, want)
	}
	return parked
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
	sampled []*workerTransaction
	stop    func() []*workerTransaction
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

// requireEndedInTime stops the sampler and fails unless every transaction the worker's batches
// opened ended within taskTransactionBound of its start: by the worker's own records, from just
// before its begin to just after its end, and by pg_stat_activity, from its xact_start to the
// first sample that no longer found it, on the database's clock. It records the server's facts
// with what it read, and answers the worker's records; the sampled transactions stay for the row
// to read (sampledOf, the lock waits).
func (r *lifetimeRig) requireEndedInTime(t *testing.T, what string) []*taskProgressTransaction {
	t.Helper()
	sampled := r.stop()
	r.mu.Lock()
	records := slices.Clone(r.records)
	r.sampled = sampled
	r.mu.Unlock()
	if len(records) == 0 {
		t.Fatalf("%s: the worker recorded no transaction", what)
	}
	var ownLongest, sampledLongest time.Duration
	for _, record := range records {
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
		lasted := transaction.ended.Sub(transaction.xactStart)
		sampledLongest = max(sampledLongest, lasted)
		if lasted >= taskTransactionBound {
			t.Errorf("%s: pg_stat_activity showed the worker's transaction on backend %d from %s for %s, want under %s",
				what, transaction.pid, transaction.xactStart, lasted, taskTransactionBound)
		}
	}
	r.facts.record(t, "%s: %d transactions by the worker's own clock, the longest %s; %d seen in pg_stat_activity, the longest %s",
		what, len(records), ownLongest.Round(time.Millisecond), len(sampled), sampledLongest.Round(time.Millisecond))
	return records
}

// sampledOf is the sampled transaction of backend pid that lasted longest, nil where the sampler
// saw none; requireEndedInTime has stopped the sampler.
func (r *lifetimeRig) sampledOf(pid uint32) *workerTransaction {
	r.mu.Lock()
	defer r.mu.Unlock()
	var longest *workerTransaction
	for _, transaction := range r.sampled {
		if transaction.pid == int64(pid) && (longest == nil || transaction.ended.Sub(transaction.xactStart) > longest.ended.Sub(longest.xactStart)) {
			longest = transaction
		}
	}
	return longest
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
