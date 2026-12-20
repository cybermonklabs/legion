package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The head write's statements of the build before this one (delivery/pull_request_heads.go and
// applied_deliveries.go at 40a5aa63), as that build sends them: the text is copied, not built from
// this build's constants, so a writer of that build is emulated whatever this build changes.
const (
	beforeClaimEffect = `insert into applied_deliveries (delivery_id, effect) values ($1, $2)
		on conflict (delivery_id, effect) do nothing`
	beforeLockHeadLinkRead = `select pg_advisory_xact_lock(hashtextextended('pull-request-link-read:' || lower($1) || '#' || number::text, 0)) from (values ($2::bigint)) pr(number)`
	beforeHeadIssueBefore  = `
		select issue_key from pull_request_heads where repo = $1 and number = $2 for no key update
	`
)

// headWriteTrace traces the pool of a head write under test: it counts the owner tries the write
// makes (store.TryOwnerLocks), its waiting owner locks (store.LockOwners), and its locks of an
// owner's row `for no key update` (store.WaitForOwnerRows outside its transaction, or LockOwners
// beside an earlier build), and where pause names a statement it holds the write after the first
// statement holding that text, until release closes.
type headWriteTrace struct {
	tries, locks, rowWaits atomic.Int64
	pause                  string
	once                   sync.Once
	paused, release        chan struct{}
}

type headWritePauseKey struct{}

func newHeadWriteTrace(pause string) *headWriteTrace {
	return &headWriteTrace{pause: pause, paused: make(chan struct{}), release: make(chan struct{})}
}

func (h *headWriteTrace) count(sql string) {
	switch {
	case strings.Contains(sql, "owner_lock('try'"):
		h.tries.Add(1)
	case strings.Contains(sql, "owner_lock('exclusive'"):
		h.locks.Add(1)
	case strings.HasSuffix(strings.TrimSpace(sql), `collate "C" for no key update`):
		h.rowWaits.Add(1)
	}
}

func (h *headWriteTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h.count(data.SQL)
	if h.pause != "" && strings.Contains(data.SQL, h.pause) {
		return context.WithValue(ctx, headWritePauseKey{}, true)
	}
	return ctx
}

// The row waits run in batches (store.WaitForOwnerRows), which pgx traces statement by statement,
// and so does the locked read of the head row's issue, sent as a try (headIssueTry): a batch that
// holds the pause text pauses at its end, once its results are read and its locks held.
func (h *headWriteTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if h.pause == "" {
		return ctx
	}
	for _, queued := range data.Batch.QueuedQueries {
		if strings.Contains(queued.SQL, h.pause) {
			return context.WithValue(ctx, headWritePauseKey{}, true)
		}
	}
	return ctx
}

func (h *headWriteTrace) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	h.count(data.SQL)
}

func (h *headWriteTrace) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	h.pauseAt(ctx)
}

func (h *headWriteTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	h.pauseAt(ctx)
}

// pauseAt holds the write, the first time only, where ctx is a statement's or a batch's that holds
// the pause text, until release closes.
func (h *headWriteTrace) pauseAt(ctx context.Context) {
	if ctx.Value(headWritePauseKey{}) == nil {
		return
	}
	h.once.Do(func() {
		close(h.paused)
		<-h.release
	})
}

// headWriterPool is pool traced by trace, every connection of which is named name, so the
// samples tell the head write's backends from every other.
func headWriterPool(t *testing.T, pool *store.Pool, trace *headWriteTrace, name string) *store.Pool {
	t.Helper()
	return storetest.Traced(t, pool, trace, map[string]string{"application_name": name})
}

// registerEarlierBuild writes a server_processes row as a live process of a build before the owner
// lock protocol writes it, so every owner lock reads an earlier build in the fleet and locks the
// owners' rows too.
func registerEarlierBuild(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		insert into server_processes (instance, signing_keys, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', now())`); err != nil {
		t.Fatalf("register a process of an earlier build: %v", err)
	}
}

// namedSamples is what sampleNamed saw of the backends named one name: the longest any of their
// transactions was open, whether any of them waited behind another backend, and the first read
// that failed.
type namedSamples struct {
	longest          time.Duration
	waited           bool
	waiting, writing []string
	err              error
}

// sampleNamed samples the backends named name every 50 ms until stop runs; a read that fails fails
// the test at stop, since a gap in the samples could hide the transaction they bound. The sampler
// ends once, at stop or at the test's end, whichever comes first, so a test that fails before it
// stops leaves none running.
func sampleNamed(t *testing.T, pool *store.Pool, name string) (stop func() namedSamples) {
	t.Helper()
	quit, ended, ready := make(chan struct{}), make(chan namedSamples, 1), make(chan struct{})
	go func() {
		var seen namedSamples
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		read := func() {
			var age *time.Duration
			var waiting bool
			var waits, writes []string
			if err := pool.QueryRow(context.Background(), `
				select max(clock_timestamp() - a.xact_start),
				       coalesce(bool_or(cardinality(pg_blocking_pids(a.pid)) > 0), false),
				       coalesce(array_agg(distinct concat_ws('/', a.pid, a.backend_start, l.virtualtransaction)) filter (where not l.granted), '{}'),
				       coalesce(array_agg(distinct concat_ws('/', a.pid, a.backend_start, l.virtualtransaction)) filter
				         (where l.granted and l.locktype = 'relation' and l.mode = 'RowExclusiveLock'
				          and l.relation = 'pull_request_heads'::regclass), '{}')
				from pg_stat_activity a left join pg_locks l on l.pid = a.pid
				where a.datname = current_database() and a.application_name = $1`, name).Scan(&age, &waiting, &waits, &writes); err != nil {
				if seen.err == nil {
					seen.err = fmt.Errorf("sample the backends named %s: %w", name, err)
				}
				return
			}
			if age != nil {
				seen.longest = max(seen.longest, *age)
			}
			seen.waited = seen.waited || waiting
			for _, id := range waits {
				if !slices.Contains(seen.waiting, id) {
					seen.waiting = append(seen.waiting, id)
				}
			}
			for _, id := range writes {
				if !slices.Contains(seen.writing, id) {
					seen.writing = append(seen.writing, id)
				}
			}
		}
		read()
		close(ready)
		for {
			read()
			select {
			case <-quit:
				read()
				ended <- seen
				return
			case <-ticker.C:
			}
		}
	}()
	<-ready
	var once sync.Once
	var samples namedSamples
	finish := func() {
		once.Do(func() {
			close(quit)
			samples = testwait.Receive(t, "the named sampler to stop", ended)
		})
	}
	t.Cleanup(finish)
	return func() namedSamples {
		t.Helper()
		finish()
		if samples.err != nil {
			t.Fatal(samples.err)
		}
		return samples
	}
}

// requireShortWaiter fails t unless the head write waited behind another backend and none of its
// transactions was open for storetest.HeldWaitTransactionBound or longer.
func requireShortWaiter(t *testing.T, seen namedSamples) {
	t.Helper()
	if !seen.waited {
		t.Fatal("the head write never waited behind another backend, so this test proves nothing")
	}
	if seen.longest >= storetest.HeldWaitTransactionBound {
		t.Fatalf("a transaction of the head write was open %s, want under %s", seen.longest, storetest.HeldWaitTransactionBound)
	}
}

// requireNoWaitCycle fails t if the wait-for graph of the test's database (pg_blocking_pids)
// holds a cycle, which Postgres would break as a deadlock.
func requireNoWaitCycle(t *testing.T, pool *store.Pool, when string) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		select pid, pg_blocking_pids(pid) from pg_stat_activity where datname = current_database()`)
	if err != nil {
		t.Fatalf("read the wait-for graph %s: %v", when, err)
	}
	waitsOn := map[int32][]int32{}
	for rows.Next() {
		var pid int32
		var blockers []int32
		if err := rows.Scan(&pid, &blockers); err != nil {
			t.Fatalf("read the wait-for graph %s: %v", when, err)
		}
		waitsOn[pid] = blockers
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the wait-for graph %s: %v", when, err)
	}
	state := map[int32]int{}
	var walk func(pid int32, path []int32)
	walk = func(pid int32, path []int32) {
		state[pid] = 1
		for _, next := range waitsOn[pid] {
			switch state[next] {
			case 1:
				t.Fatalf("%s, the wait-for graph holds a cycle: %v waits on %d", when, append(path, pid), next)
			case 0:
				walk(next, append(path, pid))
			}
		}
		state[pid] = 2
	}
	for _, pid := range slices.Sorted(func(yield func(int32) bool) {
		for pid := range waitsOn {
			if !yield(pid) {
				return
			}
		}
	}) {
		if state[pid] == 0 {
			walk(pid, nil)
		}
	}
}

// awaitBlocked waits until backend pid waits behind another backend.
func awaitBlocked(t *testing.T, pool *store.Pool, pid uint32, what string) {
	t.Helper()
	testwait.Until(t, what+" to wait", func() (bool, bool) {
		var blocked bool
		if err := pool.QueryRow(context.Background(), `select cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
}

// beginOn begins a transaction on pool and answers it with its backend.
func beginOn(t *testing.T, pool *store.Pool) (pgx.Tx, uint32) {
	t.Helper()
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	var pid uint32
	if err := tx.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return tx, pid
}

// headCredits is the issue the stored head row of acme/widgets#number credits, nil for none.
func headCredits(t *testing.T, pool *store.Pool, number int) *string {
	t.Helper()
	var issue *string
	if err := pool.QueryRow(context.Background(), `select issue_key from pull_request_heads where repo = 'acme/widgets' and number = $1`, number).Scan(&issue); err != nil {
		t.Fatal(err)
	}
	return issue
}

// TestAHeadMoveWaitsOutsideForADestinationRowAnEarlierBuildHolds: beside an earlier build, a
// transaction that takes no owner lock holds the row of the issue a head write moves a pull
// request to, `for no key update` as that build's writers do and `for share` as its Inbox does,
// for more than 5 s. The write tries the owner (store.TryOwnerLocks), finds the row held, rolls
// back and waits for that row outside any transaction (store.WaitForOwnerRows), so no transaction
// of it is open past storetest.HeldWaitTransactionBound and it makes a few tries, not a spin; once
// the row is given back it records the move and answers nil. The build before this one passes
// this too, waiting for the row inside its transaction: what fails there is the age.
func TestAHeadMoveWaitsOutsideForADestinationRowAnEarlierBuildHolds(t *testing.T) {
	// Not parallel: it bounds the head write's transactions over a 5.5 s hold.
	for _, clause := range []string{"for no key update", "for share"} {
		t.Run(clause, func(t *testing.T) {
			database := storetest.Open(t)
			pool, ctx := database.Pool, t.Context()
			left, reached := seedHeadIssue(t, ctx, pool, 84), seedHeadIssue(t, ctx, pool, 85)
			broker := events.NewBroker()
			if err := UpsertPullRequestHead(ctx, pool, broker, attributedHeadRow(184, &left, sourceTitleBody)); err != nil {
				t.Fatal(err)
			}
			registerEarlierBuild(t, pool)
			holder, _ := beginOn(t, pool)
			if _, err := holder.Exec(ctx, `select 1 from issues where key = $1 `+clause, reached); err != nil {
				t.Fatal(err)
			}
			const name = "dispatch-head-legacy-row-writer"
			trace := newHeadWriteTrace("")
			writer := headWriterPool(t, pool, trace, name)
			stop := sampleNamed(t, pool, name)
			written := make(chan error, 1)
			go func() {
				written <- UpsertPullRequestHead(ctx, writer, broker, attributedHeadRow(184, &reached, sourceBranch))
			}()
			testwait.Quiet(t, "the head write's answer while the destination's row is held", written, storetest.HeldWaitSpan,
				"the destination's row is held this long, past a transaction's bound, while the write waits; an answer is the one sign it stopped waiting, and nothing reports a wait that goes on")
			requireNoWaitCycle(t, pool, "while the destination's row is held")
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the head write once the row is given back", written); err != nil {
				t.Fatalf("the head write after the release: %v", err)
			}
			requireShortWaiter(t, stop())
			if tries, waits := trace.tries.Load(), trace.rowWaits.Load(); tries > 3 || waits < 1 {
				t.Fatalf("the head write made %d owner tries and %d row waits, want at most 3 tries and a row wait", tries, waits)
			}
			if credited := headCredits(t, pool, 184); credited == nil || *credited != reached {
				t.Fatalf("the head credits %v, want %s", credited, reached)
			}
			if moved := attributionEvents(t, ctx, pool, reached); len(moved) != 1 {
				t.Fatalf("%s carries %d events, want the move", reached, len(moved))
			}
		})
	}
}

// TestAHeadWriteWaitsOutsideForAnIssueAnEarlierBuildDeletes: beside an earlier build, a delete of
// the issue a head row credits, which takes that issue's row and no owner lock as that build's
// delete does, queues on the head row a head write holds (its `on delete set null`). The write,
// let go once the delete queues, tries the issue it moves the row from, finds its row held,
// rolls back - which lets the delete through - waits for that row outside any transaction, and
// writes again from a row that credits nobody: no wait-for cycle forms at any step, and the write
// answers nil.
func TestAHeadWriteWaitsOutsideForAnIssueAnEarlierBuildDeletes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	left, reached := seedHeadIssue(t, ctx, pool, 86), seedHeadIssue(t, ctx, pool, 87)
	broker := events.NewBroker()
	// No broker on the first write: the issue it credits carries no event, so nothing but the
	// head row stands in its delete's way.
	if err := UpsertPullRequestHead(ctx, pool, nil, attributedHeadRow(186, &left, sourceTitleBody)); err != nil {
		t.Fatal(err)
	}
	registerEarlierBuild(t, pool)
	const name = "dispatch-head-deleted-issue-writer"
	trace := newHeadWriteTrace("select issue_key from pull_request_heads where repo = $1 and number = $2 for no key update")
	writer := headWriterPool(t, pool, trace, name)
	written := make(chan error, 1)
	go func() {
		written <- UpsertPullRequestHead(ctx, writer, broker, attributedHeadRow(186, &reached, sourceBranch))
	}()
	testwait.Receive(t, "the head write's lock of its row", trace.paused)
	release := sync.OnceFunc(func() { close(trace.release) })
	defer release()
	deleter, deleterPID := beginOn(t, pool)
	deleted := make(chan error, 1)
	go func() {
		deleted <- func() error {
			if _, err := deleter.Exec(ctx, `delete from issues where key = $1`, left); err != nil {
				return err
			}
			return deleter.Commit(ctx)
		}()
	}()
	awaitBlocked(t, pool, deleterPID, "the delete behind the head row")
	requireNoWaitCycle(t, pool, "with the delete queued on the head row")
	release()
	if err := testwait.Receive(t, "the delete once the head write rolled back", deleted); err != nil {
		t.Fatalf("delete %s: %v", left, err)
	}
	requireNoWaitCycle(t, pool, "after the delete")
	if err := testwait.Receive(t, "the head write", written); err != nil {
		t.Fatalf("the head write beside the delete: %v", err)
	}
	if waits := trace.rowWaits.Load(); waits < 1 {
		t.Fatalf("the head write made %d row waits, want one for the row being deleted", waits)
	}
	if credited := headCredits(t, pool, 186); credited == nil || *credited != reached {
		t.Fatalf("the head credits %v, want %s", credited, reached)
	}
}

// TestAHeadWriteBesideAnOldHeadWriterWaitingOnAnOwnerFormsNoCycle: a writer of the build before
// this one holds a delivery's claim, the head link read's lock and the head row, and waits for the
// owner of the issue it moves the row to, which a third transaction holds for more than 5 s. A
// head write of this build for another delivery of the same pull request claims its delivery,
// tries the link read's lock, finds it held, rolls back and waits for it outside any transaction.
// No wait-for cycle forms, no transaction of the new write is open past
// storetest.HeldWaitTransactionBound, and once the owner is given back both writers commit.
func TestAHeadWriteBesideAnOldHeadWriterWaitingOnAnOwnerFormsNoCycle(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	left, reached := seedHeadIssue(t, ctx, pool, 88), seedHeadIssue(t, ctx, pool, 89)
	broker := events.NewBroker()
	if err := UpsertPullRequestHead(ctx, pool, broker, attributedHeadRow(188, &left, sourceTitleBody)); err != nil {
		t.Fatal(err)
	}
	third, _ := beginOn(t, pool)
	if err := store.LockOwner(ctx, third, store.IssueOwner(reached)); err != nil {
		t.Fatal(err)
	}
	old, oldPID := beginOn(t, pool)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{beforeClaimEffect, []any{"delivery-of-the-build-before", effectPullRequestHead}},
		{beforeLockHeadLinkRead, []any{"acme/widgets", 188}},
		{beforeHeadIssueBefore, []any{"acme/widgets", 188}},
	} {
		if _, err := old.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("the old writer's %q: %v", statement.sql, err)
		}
	}
	oldDone := make(chan error, 1)
	go func() {
		oldDone <- func() error {
			if err := store.LockOwners(ctx, old, store.IssueOwner(left), store.IssueOwner(reached)); err != nil {
				return err
			}
			return old.Commit(ctx)
		}()
	}()
	awaitBlocked(t, pool, oldPID, "the old writer behind the owner")
	const name = "dispatch-head-beside-old-writer"
	writer := headWriterPool(t, pool, newHeadWriteTrace(""), name)
	stop := sampleNamed(t, pool, name)
	written := make(chan error, 1)
	go func() {
		written <- UpsertPullRequestHead(withDeliveryID(ctx, "delivery-of-this-build"), writer, broker, attributedHeadRow(188, &reached, sourceBranch))
	}()
	deadline := time.Now().Add(storetest.HeldWaitSpan)
	for time.Now().Before(deadline) {
		requireNoWaitCycle(t, pool, "with the old writer waiting on the owner")
		testwait.Span(t, 500*time.Millisecond, "the owner is held for HeldWaitSpan while the writers wait, and the lock graph is read again across it; no state shows a cycle that has not formed")
	}
	if err := third.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the old writer", oldDone); err != nil {
		t.Fatalf("the old writer: %v", err)
	}
	if err := testwait.Receive(t, "the head write of this build", written); err != nil {
		t.Fatalf("the head write of this build: %v", err)
	}
	requireShortWaiter(t, stop())
	if credited := headCredits(t, pool, 188); credited == nil || *credited != reached {
		t.Fatalf("the head credits %v, want %s", credited, reached)
	}
}

// ownerHolder is a transaction of its own that holds an issue's owner lock (store.LockOwner), as
// a writer of either build holds it, until release.
type ownerHolder struct {
	tx      pgx.Tx
	granted chan error
}

// queueOwnerHolder begins a transaction that takes owner's lock, waiting for it, and answers once
// its backend holds the lock or waits for it.
func queueOwnerHolder(t *testing.T, pool *store.Pool, owner store.Owner) *ownerHolder {
	t.Helper()
	tx, pid := beginOn(t, pool)
	holder := &ownerHolder{tx: tx, granted: make(chan error, 1)}
	go func() { holder.granted <- store.LockOwner(context.Background(), tx, owner) }()
	testwait.Until(t, fmt.Sprintf("owner holder %d to hold or queue", pid), func() (bool, bool) {
		var waitsOrHolds bool
		if err := pool.QueryRow(context.Background(), `
			select exists (select from pg_locks where pid = $1 and locktype = 'advisory')`, pid).Scan(&waitsOrHolds); err != nil {
			t.Fatal(err)
		}
		return waitsOrHolds, waitsOrHolds
	})
	return holder
}

// TestAHeadMoveOutlastsAQueueOfOwnerHolders: the owner of the issue a head write moves a pull
// request to is held for more than 5 s, and each time the write, waiting for it outside its
// transaction, is let through, another holder - a writer of either build - has queued behind it
// and takes the owner first, for five rounds. The write tries, rolls back and waits again each
// round, with no cap on its tries and no transaction open past storetest.HeldWaitTransactionBound,
// and once no holder queues any more it records the move and answers nil.
func TestAHeadMoveOutlastsAQueueOfOwnerHolders(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	left, reached := seedHeadIssue(t, ctx, pool, 90), seedHeadIssue(t, ctx, pool, 91)
	broker := events.NewBroker()
	if err := UpsertPullRequestHead(ctx, pool, broker, attributedHeadRow(190, &left, sourceTitleBody)); err != nil {
		t.Fatal(err)
	}
	owner := store.IssueOwner(reached)
	current := queueOwnerHolder(t, pool, owner)
	if err := testwait.Receive(t, "the first owner holder", current.granted); err != nil {
		t.Fatal(err)
	}
	const name = "dispatch-head-owner-queue-writer"
	trace := newHeadWriteTrace("")
	writer := headWriterPool(t, pool, trace, name)
	stop := sampleNamed(t, pool, name)
	written := make(chan error, 1)
	go func() {
		written <- UpsertPullRequestHead(ctx, writer, broker, attributedHeadRow(190, &reached, sourceBranch))
	}()
	first := time.Now()
	const rounds = 5
	for round := range rounds {
		storetest.WaitForSessionBehind(t, database, current.tx, name, store.OwnerHoldStatement)
		if round == 0 {
			testwait.Span(t, time.Until(first.Add(storetest.HeldWaitSpan)), "the first holder keeps the owner past a transaction's bound before the queue moves on, the stimulus the writer's transactions are measured against; nothing of the writer shows the hold has lasted it")
		}
		next := queueOwnerHolder(t, pool, owner)
		requireNoWaitCycle(t, pool, fmt.Sprintf("at round %d", round+1))
		if err := current.tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, fmt.Sprintf("owner holder of round %d", round+2), next.granted); err != nil {
			t.Fatal(err)
		}
		current = next
	}
	storetest.WaitForSessionBehind(t, database, current.tx, name, store.OwnerHoldStatement)
	if err := current.tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the head write once no holder queues", written); err != nil {
		t.Fatalf("the head write after the queue: %v", err)
	}
	requireShortWaiter(t, stop())
	if tries := trace.tries.Load(); tries < 4 {
		t.Fatalf("the head write made %d owner tries, want 4 or more: one each time a holder took the owner first", tries)
	}
	if moved := attributionEvents(t, ctx, pool, reached); len(moved) != 1 {
		t.Fatalf("%s carries %d events, want the move", reached, len(moved))
	}
}

// TestADuplicateHeadDeliveryWaitsInRollbackOnlyProbes keeps an earlier build's head claim
// uncommitted for more than 5 s. If it commits, the duplicate writes nothing; if it rolls back,
// this invocation writes the effect once. Failed short claims and rollback-only probes stay
// under the transaction-age bound. On the successful branch, pg_locks identifies the waiting
// probe and this invocation's protected head write as different virtual transactions.
func TestADuplicateHeadDeliveryWaitsInRollbackOnlyProbes(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	for _, commits := range []bool{true, false} {
		t.Run(fmt.Sprintf("older-commits-%t", commits), func(t *testing.T) {
			database := storetest.Open(t)
			pool, ctx := database.Pool, t.Context()
			const name = "dispatch-duplicate-head-claim"
			stop := sampleNamed(t, pool, name)
			old, _ := beginOn(t, pool)
			const delivery = "duplicate-head-delivery"
			if _, err := old.Exec(ctx, beforeClaimEffect, delivery, effectPullRequestHead); err != nil {
				t.Fatal(err)
			}
			oldHead := attributedHeadRow(196, nil, sourceNone)
			oldHead.HeadSHA = "older-writer"
			if _, err := upsertHeadRow(ctx, old, oldHead); err != nil {
				t.Fatal(err)
			}
			pause := ""
			if !commits {
				pause = "insert into pull_request_heads"
			}
			trace := newHeadWriteTrace(pause)
			release := sync.OnceFunc(func() { close(trace.release) })
			defer release()
			writer := headWriterPool(t, pool, trace, name)
			written := make(chan error, 1)
			head := attributedHeadRow(196, nil, sourceNone)
			head.HeadSHA = "this-writer"
			go func() {
				written <- UpsertPullRequestHead(withDeliveryID(ctx, delivery), writer, nil, head)
			}()
			testwait.Until(t, "the duplicate to wait behind the old claim", func() (bool, bool) {
				var queued bool
				if err := pool.QueryRow(ctx, `
					select exists (select from pg_stat_activity
					where datname = current_database() and application_name = $1
					  and cardinality(pg_blocking_pids(pid)) > 0)`, name).Scan(&queued); err != nil {
					t.Fatal(err)
				}
				return queued, queued
			})
			testwait.Quiet(t, "the duplicate's answer before the older claim ended", written, storetest.HeldWaitSpan,
				"the older claim is held this long, past a transaction's bound, while the duplicate waits; an answer is the one sign it stopped waiting, and nothing reports a wait that goes on")
			requireNoWaitCycle(t, pool, "while the older delivery claim is uncommitted")
			end := old.Rollback
			wantSHA := "this-writer"
			if commits {
				end, wantSHA = old.Commit, "older-writer"
			}
			if err := end(ctx); err != nil {
				t.Fatal(err)
			}
			var seen namedSamples
			if !commits {
				testwait.Receive(t, "the retried effect's protected head write", trace.paused)
				seen = stop()
				release()
			}
			if err := testwait.Receive(t, "the duplicate head delivery", written); err != nil {
				t.Fatalf("the duplicate after the older claim ended: %v", err)
			}
			if commits {
				seen = stop()
				t.Logf("the duplicate's longest transaction was open %s", seen.longest)
				if len(seen.writing) != 0 {
					t.Fatalf("the duplicate wrote head rows in %v after the older claim committed", seen.writing)
				}
			} else {
				t.Logf("the duplicate's longest transaction was open %s", seen.longest)
				if len(seen.waiting) == 0 || len(seen.writing) == 0 {
					t.Fatalf("missing pg_locks evidence: waiting %v, writing %v", seen.waiting, seen.writing)
				}
				for _, id := range seen.writing {
					if slices.Contains(seen.waiting, id) {
						t.Fatalf("the waiting claim and protected head write share virtualtransaction %s", id)
					}
				}
				t.Logf("claim requests in virtualtransactions %v; protected write in %v", seen.waiting, seen.writing)
			}
			requireShortWaiter(t, seen)
			var claims int
			if err := pool.QueryRow(ctx, `select count(*) from applied_deliveries where delivery_id = $1 and effect = $2`,
				delivery, effectPullRequestHead).Scan(&claims); err != nil || claims != 1 {
				t.Fatalf("committed head claims = %d, error %v; want one", claims, err)
			}
			if got := readHead(t, ctx, pool, "acme/widgets", 196); got.HeadSHA != wantSHA {
				t.Fatalf("stored head SHA %q, want %q", got.HeadSHA, wantSHA)
			}
		})
	}
}

// TestAnAttributionWriteLocksEveryOwnerItsTryDidNotTake: the attribution writer
// (writeHeadAttributionAndLinkRead) leaves its LockOwners out only where the transaction's try
// (store.TryOwnerLocks) took the owner of every event the writer appends. Then it runs no
// LockOwners statement, beside an earlier build too, where the try took the owners' rows as well.
// Where the try left one owner untaken, the writer takes every owner in LockOwners before its
// first append, and waits there for the transaction that holds the untaken one. With no try at
// all beside an earlier build, the writer runs LockOwners and locks the owners' rows `for no key
// update`, as before. In every case both events are appended once the writer holds both owners.
func TestAnAttributionWriteLocksEveryOwnerItsTryDidNotTake(t *testing.T) {
	t.Parallel()
	both := func(left, reached string) []store.Owner {
		return []store.Owner{store.IssueOwner(left), store.IssueOwner(reached)}
	}
	onlyLeft := func(left, _ string) []store.Owner { return []store.Owner{store.IssueOwner(left)} }
	none := func(string, string) []store.Owner { return nil }
	for _, row := range []struct {
		name string
		// legacy registers a live process of an earlier build, so owner locks take the owners' rows.
		legacy bool
		// tried is the owners the transaction tries before the writer runs.
		tried func(left, reached string) []store.Owner
		// held has another transaction hold the reached issue's owner lock, which the try leaves out.
		held bool
		// locks is whether the writer must run LockOwners.
		locks bool
	}{
		{name: "every-owner-tried", tried: both},
		{name: "every-owner-tried-beside-an-earlier-build", legacy: true, tried: both},
		{name: "one-owner-untaken", tried: onlyLeft, held: true, locks: true},
		{name: "no-try-beside-an-earlier-build", legacy: true, tried: none, locks: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			pool, ctx := database.Pool, t.Context()
			left, reached := seedHeadIssue(t, ctx, pool, 92), seedHeadIssue(t, ctx, pool, 93)
			if row.legacy {
				registerEarlierBuild(t, pool)
			}
			var holder pgx.Tx
			if row.held {
				holder, _ = beginOn(t, pool)
				if err := store.LockOwner(ctx, holder, store.IssueOwner(reached)); err != nil {
					t.Fatal(err)
				}
			}
			const name = "dispatch-attribution-owner-locks"
			trace := newHeadWriteTrace("")
			writer := headWriterPool(t, pool, trace, name)
			written := make(chan error, 1)
			go func() {
				written <- func() error {
					tx, err := writer.Begin(ctx)
					if err != nil {
						return err
					}
					defer func() { _ = tx.Rollback(context.Background()) }()
					var taken []store.Owner
					if tried := row.tried(left, reached); len(tried) > 0 {
						try, err := store.TryOwnerLocks(ctx, tx, tried...)
						if err != nil {
							return err
						}
						if len(try.Locked) > 0 || len(try.Rows) > 0 {
							return fmt.Errorf("the try found owners %v and rows %v held", try.Locked, try.Rows)
						}
						taken = try.Taken
					}
					head := attributedHeadRow(192, &reached, sourceBranch)
					if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
						_, err := writeHeadAttributionAndLinkRead(ctx, tx, batch, events.NewBroker(), head, &left, true, taken)
						return err
					}); err != nil {
						return err
					}
					return tx.Commit(ctx)
				}()
			}()
			if row.held {
				testwait.Until(t, "the writer to wait in LockOwners for the owner its try left untaken", func() (bool, bool) {
					select {
					case err := <-written:
						t.Fatalf("the writer answered %v while another transaction held %s's owner", err, reached)
					default:
					}
					var waiting bool
					if err := pool.QueryRow(ctx, `select exists (select from pg_stat_activity
						where datname = current_database() and application_name = $1
						  and cardinality(pg_blocking_pids(pid)) > 0 and query like '%owner_lock(''exclusive''%')`, name).Scan(&waiting); err != nil {
						t.Fatal(err)
					}
					return waiting, waiting
				})
				if err := holder.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if err := testwait.Receive(t, "the attribution writer", written); err != nil {
				t.Fatalf("the attribution writer: %v", err)
			}
			locks, rows := trace.locks.Load(), trace.rowWaits.Load()
			t.Logf("the writer ran %d LockOwners statements and %d row locks `for no key update` after %d owner tries", locks, rows, trace.tries.Load())
			if (locks > 0) != row.locks {
				t.Errorf("the writer ran %d LockOwners statements, want them run %t", locks, row.locks)
			}
			if row.legacy && row.locks && rows == 0 {
				t.Error("beside an earlier build, the writer's LockOwners took no owner row `for no key update`")
			}
			for _, issue := range []string{left, reached} {
				if moved := attributionEvents(t, ctx, pool, issue); len(moved) != 1 {
					t.Errorf("%s carries %d attribution events, want the move's one", issue, len(moved))
				}
			}
		})
	}
}
