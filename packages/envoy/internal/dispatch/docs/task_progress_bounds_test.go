package docs

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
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
		rig.test.inPublish = rig.parkUntilSessionEnds(t, publish)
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
		rig.requireEndedByTheServer(t, records, taskProgressIdleTimeout, pgerrcode.IdleInTransactionSessionTimeout)
	})
	t.Run("the statement bound fails every attempt, which halves its page and writes nothing", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree, noneOfOne)
		rig := newLifetimeRig(t, database)
		bounds := taskProgressLimits
		bounds.statement = time.Millisecond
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
	t.Run("the transaction bound ends a publish parked past four seconds with no idle bound", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree)
		rig := newLifetimeRig(t, database)
		bounds := taskProgressLimits
		bounds.idle = 0
		rig.test.bounds = &bounds
		publish := newParkOnce(t)
		rig.test.inPublish = rig.parkUntilSessionEnds(t, publish)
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
		rig.requireEndedByTheServer(t, records, 0, "25P04")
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
		return
	}
	t.Error("the pass ran no publish")
}

func (r *lifetimeRig) requireEndedByTheServer(t *testing.T, records []*taskProgressTransaction, idle time.Duration, want string) {
	t.Helper()
	r.mu.Lock()
	parked := r.parked
	r.mu.Unlock()
	if parked == nil {
		t.Fatal("the row parked no publish")
	}
	if parked.setupErr != nil {
		t.Fatalf("read bounds inside the parked publish: %v", parked.setupErr)
	}
	if parked.transaction != taskProgressTransactionTimeout || parked.transaction >= taskTransactionBound || parked.idle != idle {
		t.Errorf("parked publish bounds = transaction %s, idle %s; want transaction %s under %s and idle %s", parked.transaction, parked.idle, taskProgressTransactionTimeout, taskTransactionBound, idle)
	}
	requireParkedEndedBy(t, records, *parked, want)
}

func requireParkedEndedBy(t *testing.T, records []*taskProgressTransaction, parked parkedTaskProgressPublish, want string) {
	t.Helper()
	if state := store.ReadSQLState(parked.ended); !state.Is(want) {
		t.Errorf("PostgreSQL ended the publish parked on backend %d with %v, want SQLSTATE %s", parked.pid, parked.ended, want)
	}
	if parked.index >= len(records) || records[parked.index].pid != parked.pid || records[parked.index].phase != "publish" || records[parked.index].err == nil {
		t.Errorf("the worker recorded no failed publish for backend %d at record %d", parked.pid, parked.index)
	}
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

	mu        sync.Mutex
	records   []*taskProgressTransaction
	parked    *parkedTaskProgressPublish
	idleEnded []*parkedTaskProgressPublish
	sampled   []*workerTransaction
	stop      func() []*workerTransaction
}

type parkedTaskProgressPublish struct {
	pid               uint32
	started           time.Time
	index             int
	transaction, idle time.Duration
	setupErr, ended   error
}

func (r *lifetimeRig) parkUntilIdleEnds(t *testing.T, publish *parkOnce) func(*pgconn.PgConn) {
	return func(conn *pgconn.PgConn) {
		if publish.taken.Load() {
			return
		}
		parked := &parkedTaskProgressPublish{pid: conn.PID()}
		parked.started, parked.setupErr = transactionStart(t.Context(), conn)
		r.parkUntilServerEnds(t, publish, conn, parked, func(parked *parkedTaskProgressPublish) {
			r.idleEnded = append(r.idleEnded, parked)
		})
	}
}

func (r *lifetimeRig) requireEndedByTheIdleBound(t *testing.T, records []*taskProgressTransaction, parks int) {
	t.Helper()
	r.mu.Lock()
	parked := make([]parkedTaskProgressPublish, 0, len(r.idleEnded))
	for _, publish := range r.idleEnded {
		parked = append(parked, *publish)
	}
	r.mu.Unlock()
	if len(parked) != parks {
		t.Fatalf("the row parked %d publishes until the server ended them, want %d", len(parked), parks)
	}
	for _, publish := range parked {
		if publish.setupErr != nil {
			t.Errorf("read the start of the transaction parked on backend %d: %v", publish.pid, publish.setupErr)
		}
		requireParkedEndedBy(t, records, publish, pgerrcode.IdleInTransactionSessionTimeout)
	}
}

func transactionStart(ctx context.Context, conn *pgconn.PgConn) (time.Time, error) {
	results, err := conn.Exec(ctx, `select (extract(epoch from now()) * 1000000)::bigint`).ReadAll()
	if err != nil {
		return time.Time{}, err
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		return time.Time{}, fmt.Errorf("now() answered %d results", len(results))
	}
	micros, err := strconv.ParseInt(string(results[0].Rows[0][0]), 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.UnixMicro(micros), nil
}

func (r *lifetimeRig) parkUntilSessionEnds(t *testing.T, publish *parkOnce) func(context.Context, pgx.Tx) {
	return func(ctx context.Context, tx pgx.Tx) {
		if publish.taken.Load() {
			return
		}
		conn := tx.Conn().PgConn()
		parked := &parkedTaskProgressPublish{pid: conn.PID()}
		var transaction, idle int64
		parked.setupErr = tx.QueryRow(ctx, `
			select now(),
			       (select setting::bigint from pg_settings where name = 'transaction_timeout'),
			       (select setting::bigint from pg_settings where name = 'idle_in_transaction_session_timeout')`).
			Scan(&parked.started, &transaction, &idle)
		parked.transaction = time.Duration(transaction) * time.Millisecond
		parked.idle = time.Duration(idle) * time.Millisecond
		r.parkUntilServerEnds(t, publish, conn, parked, func(parked *parkedTaskProgressPublish) {
			r.parked = parked
		})
	}
}

func (r *lifetimeRig) parkUntilServerEnds(t *testing.T, publish *parkOnce, conn *pgconn.PgConn, parked *parkedTaskProgressPublish, keep func(*parkedTaskProgressPublish)) {
	r.mu.Lock()
	parked.index = len(r.records)
	keep(parked)
	r.mu.Unlock()
	publish.park(parked.pid)
	readCtx, cancel := context.WithTimeout(t.Context(), testwait.UntilGiveUp(t))
	defer cancel()
	var ended error
	for ended == nil {
		message, err := conn.ReceiveMessage(readCtx)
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
	parked := r.parked
	type parkedAt struct {
		index int
		pid   uint32
	}
	type startedAt struct {
		pid    int64
		micros int64
	}
	idleEnded, idleEndedStarts := map[parkedAt]bool{}, map[startedAt]bool{}
	for _, publish := range r.idleEnded {
		idleEnded[parkedAt{publish.index, publish.pid}] = true
		idleEndedStarts[startedAt{int64(publish.pid), publish.started.UnixMicro()}] = true
	}
	r.sampled = sampled
	r.mu.Unlock()
	if len(records) == 0 {
		t.Fatalf("%s: the worker recorded no transaction", what)
	}
	var ownLongest, sampledLongest time.Duration
	var ownCount, sampledCount int
	for i, record := range records {
		if parked != nil && i == parked.index && record.pid == parked.pid && record.phase == "publish" {
			continue
		}
		if idleEnded[parkedAt{i, record.pid}] && record.phase == "publish" {
			continue
		}
		ownCount++
		lasted := record.ended.Sub(record.began)
		ownLongest = max(ownLongest, lasted)
		if lasted >= taskTransactionBound {
			t.Errorf("%s: the worker's %s of %d issues on backend %d lasted %s by its own clock, want under %s",
				what, record.phase, record.page, record.pid, lasted, taskTransactionBound)
		}
	}
	for _, transaction := range sampled {
		if parked != nil && transaction.pid == int64(parked.pid) && transaction.xactStart.Equal(parked.started) && !transaction.ended.IsZero() {
			continue
		}
		if idleEndedStarts[startedAt{transaction.pid, transaction.xactStart.UnixMicro()}] && !transaction.ended.IsZero() {
			continue
		}
		sampledCount++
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
		what, ownCount, ownLongest.Round(time.Millisecond), sampledCount, sampledLongest.Round(time.Millisecond))
	return records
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
