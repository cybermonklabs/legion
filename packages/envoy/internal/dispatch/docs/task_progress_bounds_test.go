package docs

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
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
// If this test fails because it is brittle, delete it.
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
		bounds := taskProgressLimits
		bounds.idle = 0
		rig.test.bounds = &bounds
		count := newParkOnce(t)
		rig.test.inCount = func(context.Context, []string) { count.park(0) }
		returned := reconcileInTheBackground(t, rig.service)
		testwait.Receive(t, "the batch to park in its count phase", count.parked)
		hold := &lockstep.Hold{Name: "issue_task_progress_rules in access exclusive mode"}
		lockstep.Begin(t, database, hold)
		if _, err := hold.Tx.Exec(ctx, `lock table issue_task_progress_rules in access exclusive mode`); err != nil {
			t.Fatalf("hold the stamps: %v", err)
		}
		count.free()
		if !testwait.Receive(t, "the pass to return", returned) {
			t.Fatal("the pass found no drift left, with the stamps held")
		}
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
		held := lockstep.HoldRow(t, database, &lockstep.Hold{Name: keys[0] + "'s row"},
			`select 1 from issues where key = $1 for update`, keys[0])
		rig := newLifetimeRig(t, database)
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
		parked := requireEndedByTheServer(t, records, pid, pgerrcode.IdleInTransactionSessionTimeout)
		sampled := rig.sampledOf(pid)
		if sampled == nil {
			t.Fatalf("pg_stat_activity never showed the parked publish's backend %d", pid)
		}
		if lasted := sampled.ended.Sub(sampled.xactStart); lasted >= taskProgressTransactionTimeout-taskProgressIdleTimeout {
			t.Errorf("the parked publish's transaction ended %s after its start, as late as the transaction bound of %s ends one, not the idle bound of %s", lasted, taskProgressTransactionTimeout, taskProgressIdleTimeout)
		}
		t.Logf("the parked publish ended with %v, %s after its transaction's start", parked.err, sampled.ended.Sub(sampled.xactStart).Round(time.Millisecond))
	})
	t.Run("the statement bound fails every attempt, which halves its page and writes nothing", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree, noneOfOne)
		rig := newLifetimeRig(t, database)
		bounds := taskProgressLimits
		bounds.statement = time.Millisecond
		bounds.lock = time.Second
		bounds.idle = 0
		rig.test.bounds = &bounds
		hold := &lockstep.Hold{Name: "task_progress_owed in access exclusive mode"}
		lockstep.Begin(t, database, hold)
		if _, err := hold.Tx.Exec(ctx, `lock table task_progress_owed in access exclusive mode`); err != nil {
			t.Fatalf("hold the owed issues: %v", err)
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
		code := store.ReadSQLState(held.err).Code()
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

func requireLockTimeoutEndedThePublish(t *testing.T, records []*taskProgressTransaction) {
	t.Helper()
	for _, record := range records {
		if record.phase != "publish" {
			continue
		}
		if !store.ReadSQLState(record.err).Is(pgerrcode.LockNotAvailable) {
			t.Errorf("the first publish ended with %v, want the lock timeout's SQLSTATE %s", record.err, pgerrcode.LockNotAvailable)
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

const publishTryEnds = 100 * time.Millisecond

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
	if state := store.ReadSQLState(parked.err); state.PgError() != nil && !state.Is(want) {
		t.Errorf("the parked publish ended with %v, want SQLSTATE %s", parked.err, want)
	}
	return parked
}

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

const workerApplication = "task progress worker"

const taskTransactionBound = 5 * time.Second

type postgresFacts struct {
	version, fsync, synchronousCommit string
}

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

func (f postgresFacts) record(t *testing.T, format string, args ...any) {
	t.Helper()
	t.Logf("PostgreSQL %s, fsync %s, synchronous_commit %s: "+format,
		append([]any{f.version, f.fsync, f.synchronousCommit}, args...)...)
}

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

func newLifetimeRig(t *testing.T, database *store.Store) *lifetimeRig {
	t.Helper()
	fake := clocktest.Held()
	rig := newLifetimeRigOn(t, database, fake)
	fake.MoveAtEachArm(t)
	return rig
}

func newLifetimeRigOn(t *testing.T, database *store.Store, serviceClock clock.Clock) *lifetimeRig {
	t.Helper()
	rig := &lifetimeRig{facts: requirePostgres18(t, database)}
	rig.service, rig.logs = hookedTaskProgressService(t, database, Deps{Clock: serviceClock, NoCompactionQueue: true})
	rig.test = &taskProgressTest{afterTransaction: func(record taskProgressTransaction) {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		rig.records = append(rig.records, &record)
	}}
	rig.service.taskProgressTest = rig.test
	rig.stop = sampleWorkerTransactions(t, database)
	return rig
}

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

type workerTransaction struct {
	pid       int64
	xactStart time.Time
	ended     time.Time
	waits     map[string]bool
}

func sampleWorkerTransactions(t *testing.T, database *store.Store) (stop func() []*workerTransaction) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		cancel()
		t.Fatalf("connect the worker's sampler: %v", err)
	}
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
