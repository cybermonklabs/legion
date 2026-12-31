//go:build testhooks

package docs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/sqlstate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
		bounds.statement = bounds.transaction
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
		bounds := taskProgressLimits
		bounds.statement = bounds.transaction
		rig.test.bounds = &bounds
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
	t.Run("the begin query of each publish sets the four bounds the product names", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		got := readBeginQueryBounds(t, database, taskProgressLimits)
		want := taskProgressBounds{
			transaction: taskProgressTransactionTimeout,
			statement:   taskProgressStatementTimeout,
			lock:        taskProgressLockTimeout,
			idle:        taskProgressIdleTimeout,
		}
		if got != want || got.transaction >= taskTransactionBound {
			t.Errorf("the begin query %q sets transaction %s, statement %s, lock %s and idle %s; want transaction %s under %s, statement %s, lock %s and idle %s",
				taskProgressLimits.beginQuery(), got.transaction, got.statement, got.lock, got.idle,
				want.transaction, taskTransactionBound, want.statement, want.lock, want.idle)
		}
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
		bounds.statement = bounds.transaction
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
		rig.requireEndedByTheServer(t, records, 0, sqlstate.TransactionTimeout)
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
	if !parked.boundsUnread && (parked.transaction != taskProgressTransactionTimeout || parked.transaction >= taskTransactionBound || parked.idle != idle) {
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
	reading := testwait.ReadingContext(t)
	testwait.Until(t, what, func() (readOrError[int], bool) {
		var sessions readOrError[int]
		sessions.Err = database.Pool.QueryRow(reading,
			`select count(*) from pg_stat_activity where pid = $1`, int64(pid)).Scan(&sessions.Read)
		return sessions, sessions.Err == nil && sessions.Read == 0
	})
}

func readBeginQueryBounds(t *testing.T, database *store.Store, bounds taskProgressBounds) taskProgressBounds {
	t.Helper()
	conn, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("take a connection to read the bounds the begin query sets: %v", err)
	}
	defer conn.Release()
	results, err := conn.Conn().PgConn().Exec(t.Context(), bounds.beginQuery()+`;
		select name, setting from pg_settings
		where name in ('transaction_timeout', 'statement_timeout', 'lock_timeout', 'idle_in_transaction_session_timeout');
		rollback`).ReadAll()
	if err != nil {
		t.Fatalf("read the bounds the begin query sets: %v", err)
	}
	if len(results) < 2 {
		t.Fatalf("the begin query and the read of its bounds answered %d results, want the read's before the rollback's", len(results))
	}
	settings := map[string]time.Duration{}
	for _, row := range results[len(results)-2].Rows {
		millis, err := strconv.ParseInt(string(row[1]), 10, 64)
		if err != nil {
			t.Fatalf("read %s of the bounds the begin query sets: %v", row[0], err)
		}
		settings[string(row[0])] = time.Duration(millis) * time.Millisecond
	}
	if len(settings) != 4 {
		t.Fatalf("the read of the bounds the begin query sets answered %v, want the four", settings)
	}
	return taskProgressBounds{
		transaction: settings["transaction_timeout"],
		statement:   settings["statement_timeout"],
		lock:        settings["lock_timeout"],
		idle:        settings["idle_in_transaction_session_timeout"],
	}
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
	facts    postgresFacts
	database *store.Store
	service  *Service
	test     *taskProgressTest
	logs     *storetest.LockedLog
	server   *serverLog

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
	boundsUnread      bool
	setupErr, ended   error
}

func (r *lifetimeRig) parkUntilIdleEnds(t *testing.T, publish *parkOnce) func(*pgconn.PgConn) {
	return func(conn *pgconn.PgConn) {
		if publish.taken.Load() {
			return
		}
		parked := &parkedTaskProgressPublish{pid: conn.PID()}
		parked.started, parked.setupErr = transactionStart(t.Context(), r.database, parked.pid)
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

func transactionStart(ctx context.Context, database *store.Store, pid uint32) (time.Time, error) {
	var start *time.Time
	err := database.Pool.QueryRow(ctx, `select xact_start from pg_stat_activity where pid = $1`, int64(pid)).Scan(&start)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && start == nil) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return *start, nil
}

func (r *lifetimeRig) parkUntilSessionEnds(t *testing.T, publish *parkOnce) func(context.Context, pgx.Tx) {
	return func(ctx context.Context, tx pgx.Tx) {
		if publish.taken.Load() {
			return
		}
		conn := tx.Conn().PgConn()
		parked := &parkedTaskProgressPublish{pid: conn.PID()}
		var transaction, idle int64
		err := tx.QueryRow(ctx, `
			select now(),
			       (select setting::bigint from pg_settings where name = 'transaction_timeout'),
			       (select setting::bigint from pg_settings where name = 'idle_in_transaction_session_timeout')`).
			Scan(&parked.started, &transaction, &idle)
		if err != nil {
			parked.ended, parked.boundsUnread = err, true
		}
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
	ended := parked.ended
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
	rig := &lifetimeRig{facts: requirePostgres18(t, database), database: database, server: openServerLog(t)}
	rig.service, rig.logs = hookedTaskProgressService(t, database, Deps{Clock: serviceClock, NoCompactionQueue: true})
	rig.test = &taskProgressTest{taskProgressSeams: taskProgressSeams{afterTransaction: func(record taskProgressTransaction) {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		rig.records = append(rig.records, &record)
	}}}
	rig.service.taskProgressTest = rig.test
	rig.stop = sampleWorkerTransactions(t, database)
	return rig
}

func (r *lifetimeRig) requireEndedInTime(t *testing.T, what string) []*taskProgressTransaction {
	t.Helper()
	sampled := r.stop()
	if r.server != nil {
		r.server.endSessions(t, sampled)
	}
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
		lasted := transaction.end().Sub(transaction.xactStart)
		sampledLongest = max(sampledLongest, lasted)
		if lasted >= taskTransactionBound {
			t.Errorf("%s: the worker's transaction on backend %d from %s lasted %s on the server's clock, want under %s; %s",
				what, transaction.pid, transaction.xactStart, lasted, taskTransactionBound, transaction.endsRead())
		}
	}
	r.facts.record(t, "%s: %d transactions by the worker's own clock, the longest %s; %d seen in pg_stat_activity, the longest %s on the server's clock%s",
		what, ownCount, ownLongest.Round(time.Millisecond), sampledCount, sampledLongest.Round(time.Millisecond), r.server.named())
	return records
}

type workerTransaction struct {
	pid         int64
	xactStart   time.Time
	lastSeen    time.Time
	ended       time.Time
	serverEnded time.Time
	waits       map[string]bool
}

func (w *workerTransaction) end() time.Time {
	if !w.serverEnded.IsZero() {
		return w.serverEnded
	}
	return w.ended
}

func (w *workerTransaction) endsRead() string {
	read := fmt.Sprintf("the sampler last saw it open %s after its start, and first missed it %s after", w.lastSeen.Sub(w.xactStart), w.ended.Sub(w.xactStart))
	if !w.serverEnded.IsZero() {
		read = fmt.Sprintf("the server's log ended it %s after its start; %s", w.serverEnded.Sub(w.xactStart), read)
	}
	return read
}

type serverLog struct {
	path string
	from int64
}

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

func (l *serverLog) named() string {
	if l == nil {
		return ""
	}
	return ", each session the server ended read from its log"
}

var serverEndLine = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\.\d{3} UTC) \[(\d+)\] FATAL:  (?:25P0[34]: )?terminating connection due to (?:transaction|idle-in-transaction) timeout$`)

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

const (
	samplerLockClass = 7445
	samplerStarted   = 1
	samplerStop      = 2
)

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
