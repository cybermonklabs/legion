package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A transaction the worker opens runs under keptCountBegin's two bounds from its first statement.
// Control: a begin that sets neither leaves the session's own values.
func TestKeptCountUnitBoundsItsWholeTransaction(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	tx, err := w.workers[0].begin(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var transaction, statement int64
	if err := tx.QueryRow(w.ctx, `select
		(select setting::bigint from pg_settings where name = 'transaction_timeout'),
		(select setting::bigint from pg_settings where name = 'statement_timeout')`).Scan(&transaction, &statement); err != nil {
		t.Fatal(err)
	}
	if transaction != keptCountTransactionBound.Milliseconds() || statement != keptCountStatementBound.Milliseconds() {
		t.Fatalf("the worker's transaction runs under transaction_timeout %d ms and statement_timeout %d ms, want %d and %d",
			transaction, statement, keptCountTransactionBound.Milliseconds(), keptCountStatementBound.Milliseconds())
	}
}

// A unit that a bound ends switches the worker to one-ask units, and a one-ask recount that a
// bound ends leaves its ask marked and goes on with the marked asks after it, so one ask that
// cannot be counted within the bounds holds back no other. Each row holds the slower of two marked
// asks past one bound: its count's statement past the statement_timeout (57014), or the unit's
// client stalled before its commit past the transaction_timeout (25P04). Controls: with every unit
// counting a whole batch, the worker fails on the slow ask's batch on each pass and never counts
// the quick one; with keptCountTimedOut blind to a row's code, that row does the same.
func TestKeptCountsDoesNotLetOneTimedOutAskHoldBackTheOthers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		code string
		hold func(w *keptWorld, worker *KeptCounts, slow string)
	}{
		{"a statement past its statement_timeout", "57014", func(w *keptWorld, _ *KeptCounts, slow string) {
			w.asWorker(`
				create table slow_kept_ask (id text);
				insert into slow_kept_ask values ($1);
				create function delay_kept_ask() returns trigger language plpgsql as $$
				begin
					if exists (select from slow_kept_ask where id = new.target_id) then
						perform pg_sleep(30);
					end if;
					return new;
				end $$;
				create trigger delay_kept_ask before insert on backlink_counts
					for each row execute function delay_kept_ask();
			`, slow)
		}},
		{"a client stall past its transaction_timeout", "25P04", func(w *keptWorld, worker *KeptCounts, slow string) {
			worker.BeforeCommit = func(asks []string) {
				if !slices.Contains(asks, slow) {
					return
				}
				// The unit holds the slow ask's advisory lock, so this returns once its transaction ends.
				ctx, cancel := context.WithTimeout(w.ctx, keptUnitGuard)
				defer cancel()
				if _, err := w.pools[1].Exec(ctx, `select pg_advisory_xact_lock(hashtext('backlink_counts'), hashtext($1))`, slow); err != nil {
					w.t.Errorf("the unit's transaction held the slow ask's advisory lock through its client's stall: %v", err)
				}
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newKeptWorld(t)
			slow, quick := min(w.ids.ask, w.ids.other), max(w.ids.ask, w.ids.other)
			w.asWorker(`insert into backlink_marks (target_kind, target_id) values ('ask', $1), ('ask', $2)`, slow, quick)
			worker := w.workers[0]
			row.hold(w, worker, slow)
			for _, unit := range []string{"the unit of both asks", "the one-ask unit of the slow ask"} {
				if _, err := worker.Pass(w.ctx); !store.ReadSQLState(err).Is(row.code) {
					t.Fatalf("%s answered %v, want its bound's %s", unit, err, row.code)
				}
			}
			if worked, err := worker.Pass(w.ctx); err != nil || !worked {
				t.Fatalf("the worker did not go on to the quick ask: worked=%t, error=%v", worked, err)
			}
			w.requireStored(quick, "after the slow ask's units ended at a bound")
			var owed bool
			if err := w.pools[0].QueryRow(w.ctx, `select exists (
				select from backlink_marks where target_kind = 'ask' and target_id = $1
			)`, slow).Scan(&owed); err != nil || !owed {
				t.Fatalf("the slow ask's mark was lost: owed=%t, error=%v", owed, err)
			}
		})
	}
}

// A worker that stores nothing, because the triggers are not the ones it trusts, while a mark
// stands and its next read of what is left to fill is already due, waits keptCountRetry after each
// such unit, and runs the next unit only when that wait ends: the units never reach the read of
// what is left to fill, which alone moves that read's moment. Once it trusts the storage again
// and has counted what was left, its idle wait looks for a mark again a poll later, well before
// that read's moment.
func TestTheWorkerWaitsAfterAUnitThatStoresNothing(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'a-marking-writer', 'ask', $1, 'mentions')`, w.ids.ask)
	clk := clocktest.New(time.Now())
	worker := &KeptCounts{Pool: w.pools[0], Clock: clk, manifest: "another build's", fillAfter: clk.Now().Add(-time.Minute)}
	ctx, cancel := context.WithCancel(w.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	first := clk.Now().Add(keptCountRetry)
	clk.AwaitArmedAt(t, "the wait after a unit that stored nothing", first)
	clk.Advance(keptCountRetry)
	clk.AwaitArmedAt(t, "the wait after the next unit that stored nothing", first.Add(keptCountRetry))
	var marked bool
	if err := w.pools[0].QueryRow(w.ctx, `select exists (select 1 from backlink_marks where target_id = $1)`, w.ids.ask).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if !marked {
		t.Fatal("a worker that trusts no storage deleted the ask's mark")
	}
	cancel()
	<-done
	worker.manifest = ""
	for range 500 {
		worked, err := worker.Pass(w.ctx)
		if err != nil {
			t.Fatalf("a unit under trusted storage: %v", err)
		}
		if !worked {
			break
		}
	}
	if worker.fillAfter.IsZero() {
		t.Fatal("the worker counted what was left and set no moment for its next read of it")
	}
	idle, stop := context.WithCancel(w.ctx)
	waited := make(chan struct{})
	go func() {
		defer close(waited)
		worker.wait(idle, clk)
	}()
	clk.AwaitArmedAt(t, "the idle poll once the storage is trusted again", clk.Now().Add(keptCountPoll))
	stop()
	<-waited
}

// A marking write's commit sends no notification, so it takes no part in Postgres's notify lock:
// PreCommit_Notify takes that one lock of the database at the commit of a transaction that queued a
// notification, and every notifying commit queues on it while it holds all its own locks. A session
// listening on the channel the marking functions notified hears nothing from the commit of a write
// that left a mark and a pending row.
func TestAMarkingWritersCommitSendsNoNotification(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	listener, err := pgx.ConnectConfig(w.ctx, w.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open the listener: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close(context.Background()) })
	if _, err := listener.Exec(w.ctx, `listen dispatch_backlink_marks`); err != nil {
		t.Fatal(err)
	}
	w.replica(`
		insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'a-marking-writer', 'ask', $1, 'mentions');
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('block', 'KEPT/doc#b9', 'paragraph', 'project', 'live', '{}', now(), '{}', 0);`, w.ids.ask)
	var marked, pending bool
	if err := w.pools[0].QueryRow(w.ctx, `select exists (select from backlink_marks where target_id = $1),
		exists (select from backlink_pending where kind = 'graph_node' and key = 'block:KEPT/doc#b9')`, w.ids.ask).Scan(&marked, &pending); err != nil {
		t.Fatal(err)
	}
	if !marked || !pending {
		t.Fatalf("control: the write left a mark (%t) and a pending row (%t), want both", marked, pending)
	}
	heard, cancel := context.WithTimeout(w.ctx, 500*time.Millisecond)
	defer cancel()
	notification, err := listener.WaitForNotification(heard)
	if err == nil {
		t.Errorf("the marking write's commit notified %s: it took Postgres's notify lock at its commit", notification.Channel)
	} else if heard.Err() == nil {
		t.Fatalf("wait for a notification: %v", err)
	}
}

// An idle worker stores the count of an ask a write marked within a poll of the write's commit and
// the unit that counts it, with no notification to wake it: it reads whether a mark stands every
// keptCountPoll. The time from the commit to the stored count is logged.
func TestAMarkedAskIsCountedWithinAPollOfItsWrite(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	ctx, cancel := context.WithCancel(w.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.workers[0].Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	var before time.Time
	if err := w.pools[0].QueryRow(w.ctx, `select clock_timestamp()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'a-later-writer', 'ask', $1, 'mentions')`, w.ids.ask)
	committed := time.Now()
	limit := keptCountPoll + time.Second
	type reading struct {
		counted bool
		took    time.Duration
	}
	read := testwait.Until(t, "the marked ask's count stored, or a poll and its unit past", func() (reading, bool) {
		var counted bool
		if err := w.pools[0].QueryRow(w.ctx, `select not exists (select from backlink_marks where target_id = $1)
			and exists (select from backlink_counts where target_id = $1 and counted_at > $2)`, w.ids.ask, before).Scan(&counted); err != nil {
			t.Fatal(err)
		}
		took := time.Since(committed)
		return reading{counted, took}, counted || took > limit
	})
	if !read.counted {
		t.Fatalf("the marked ask's count was not stored %s after the write's commit, want within a poll (%s) and its unit", read.took, keptCountPoll)
	}
	t.Logf("the marked ask's count was stored %s after the write's commit", read.took)
}

// keptUnitGuard is the deadline the test gives a unit it holds, and a wait of its own on what the
// unit holds: far enough past keptCountTransactionBound that a unit under its bounds ends first on
// a loaded machine, so only a unit with no bound reaches it.
const keptUnitGuard = 10 * time.Second

// Each of the worker's transactions begins with keptCountBegin, so a unit something holds ends at a
// bound, leaves the ask's mark, and the worker's next unit counts the ask once nothing holds it.
// In the first row a transaction of the test locks the ask's stored count, and the unit that counts
// the ask again waits on that lock in its write of the count until its statement_timeout ends the
// statement (57014). In the second the unit's client stalls in BeforeCommit, between two of its
// statements, where no statement's timer runs, until a session of the test is granted the advisory
// lock the unit took on the ask: only the end of the unit's transaction frees it, which its
// transaction_timeout brings while the client stalls (25P04). Control: with no bound the first
// row's unit waits on the lock and the second row's lock stays held, each until keptUnitGuard, and
// each row fails on its own line.
func TestAUnitHeldPastItsBoundEndsThereAndTheNextUnitCountsTheAsk(t *testing.T) {
	t.Parallel()
	t.Run("a statement past its statement_timeout", func(t *testing.T) {
		t.Parallel()
		w := newKeptWorld(t)
		w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'a-held-writer', 'ask', $1, 'mentions')`, w.ids.ask)
		holder, err := w.pools[1].Begin(w.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if _, err := holder.Exec(w.ctx, `select from backlink_counts where target_kind = 'ask' and target_id = $1 for update`, w.ids.ask); err != nil {
			t.Fatalf("lock the ask's stored count: %v", err)
		}
		worker := &KeptCounts{Pool: w.pools[0]}
		took, err := passUntilHeld(t, w, worker, func() bool { return false })
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "57014" || !strings.Contains(pgErr.Message, "statement timeout") {
			t.Fatalf("the unit that waited on the count's lock ended after %s with %v, want its statement_timeout (57014) at %s", took, err, keptCountStatementBound)
		}
		t.Logf("the unit that waited on the count's lock ended after %s at its statement_timeout", took)
		w.requireMarked("after the unit its statement_timeout ended")
		if err := holder.Rollback(w.ctx); err != nil {
			t.Fatal(err)
		}
		w.countOnward(worker, "once the count's lock was free")
	})
	t.Run("a client stall past its transaction_timeout", func(t *testing.T) {
		t.Parallel()
		w := newKeptWorld(t)
		w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'a-stalled-writer', 'ask', $1, 'mentions')`, w.ids.ask)
		worker := &KeptCounts{Pool: w.pools[0]}
		var stalled bool
		var stall time.Duration
		var waited error
		worker.BeforeCommit = func(asks []string) {
			stalled = true
			ctx, cancel := context.WithTimeout(w.ctx, keptUnitGuard)
			defer cancel()
			began := time.Now()
			_, waited = w.pools[1].Exec(ctx, `select pg_advisory_xact_lock(hashtext('backlink_counts'), hashtext($1))`, asks[0])
			stall = time.Since(began)
		}
		took, err := passUntilHeld(t, w, worker, func() bool { return stalled })
		if waited != nil {
			t.Fatalf("the unit's transaction held the ask's advisory lock through %s of its client's stall: the test's wait for it ended with %v", stall, waited)
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "25P04" {
			t.Fatalf("the unit whose transaction ended %s into its client's stall answered %v, want its transaction_timeout (25P04)", stall, err)
		}
		t.Logf("the unit's transaction ended %s into its client's stall, and the unit answered after %s: %v", stall, took, err)
		w.requireMarked("after the unit its transaction_timeout ended")
		worker.BeforeCommit = nil
		w.countOnward(worker, "once its client no longer stalled")
	})
}

// keptIndexBuildLockTimeout is the lock_timeout of the test's concurrent index build: past
// keptCountTransactionBound, so a unit under its bounds ends before the build gives up, and short
// of keptUnitGuard, so the build gives up while a unit with no bound still holds it.
const keptIndexBuildLockTimeout = 8 * time.Second

// A concurrent index build, as Dispatch's migrations run one (20261221100612's on user_threads),
// waits for each transaction whose snapshot is older than the build, a unit of the worker's among
// them, and gives up at its lock_timeout. Under the unit's bounds the build completes while the
// worker counts an ask whose statement cannot end: a session of the test holds refs, which the
// count reads, in access exclusive mode, so the unit's statement waits until its statement_timeout
// ends the unit, and the build completes once it has. Once the holder lets go the worker counts the
// ask, and every read of the world's asks answers as the live count does. Control: with no bound
// the unit waits until keptUnitGuard, and the build gives up at its lock_timeout (55P03) first.
func TestAConcurrentIndexBuildCompletesWhileTheWorkerCountsASlowAsk(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'a-slow-writer', 'ask', $1, 'mentions')`, w.ids.ask)
	holder, err := w.pools[1].Begin(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	holderPID := int32(holder.Conn().PgConn().PID())
	if _, err := holder.Exec(w.ctx, `lock table refs in access exclusive mode`); err != nil {
		t.Fatalf("hold refs: %v", err)
	}
	// The worker runs on a pool of one connection, so the test watches that one backend queue
	// behind the holder. It reads the backend's blockers on a connection of its own rather than
	// the holder's (storetest.WaitForQueuedBehind): the build waits for every transaction that
	// holds a snapshot, and a read in the holder's transaction can leave it one.
	single := storetest.SingleConnection(t, w.database)
	var workerPID int32
	if err := single.Pool.QueryRow(w.ctx, `select pg_backend_pid()`).Scan(&workerPID); err != nil {
		t.Fatal(err)
	}
	worker := &KeptCounts{Pool: single.Pool}
	unit := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(w.ctx, keptUnitGuard)
		defer cancel()
		_, err := worker.Pass(ctx)
		unit <- err
	}()
	testwait.UntilBeforeAnswer(t, "the worker's backend queued behind the session holding refs", "the worker's unit", unit, func() (bool, bool) {
		var queued bool
		if err := w.pools[1].QueryRow(w.ctx, `select $1::int = any(pg_blocking_pids($2::int))`, holderPID, workerPID).Scan(&queued); err != nil {
			t.Fatalf("read the worker's backend's blockers: %v", err)
		}
		return queued, queued
	})
	build, err := w.pools[1].Acquire(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer build.Release()
	if _, err := build.Exec(w.ctx, `select set_config('lock_timeout', $1, false)`, strconv.FormatInt(keptIndexBuildLockTimeout.Milliseconds(), 10)); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	_, err = build.Exec(w.ctx, `create index concurrently kept_counts_index_build on user_threads (login)`)
	took := time.Since(began)
	if _, reset := build.Exec(w.ctx, `reset lock_timeout`); reset != nil {
		t.Fatal(reset)
	}
	if err != nil {
		t.Fatalf("the concurrent index build gave up after %s while the worker counted the held ask: %v", took, err)
	}
	t.Logf("the concurrent index build completed after %s while the worker counted the held ask", took)
	err = testwait.Receive(t, "the worker's unit to end", unit)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("the unit that waited on refs ended with %v, want its statement_timeout (57014)", err)
	}
	w.requireMarked("after the unit its statement_timeout ended")
	if err := holder.Rollback(w.ctx); err != nil {
		t.Fatal(err)
	}
	w.countOnward(worker, "once refs was free")
}

// keptKeysUnrelatedTuples is how many graph_tuples rows from blocks that name none of the world's
// targets the reader-keys test adds, so a read that reads the table rather than the ask's links
// shows in its row count.
const keptKeysUnrelatedTuples = 20000

// keptKeysCommentTuples is how many graph_tuples rows from comments the reader-keys test holds when
// the planner's statistics are taken, each naming an issue of its own, so those statistics read a
// target as named by few tuples.
const keptKeysCommentTuples = 1000

// The reader-keys read of one ask reads only the ask's own links from graph_tuples, under a generic
// plan and under a custom one, while the planner's statistics are those of a store whose tuples all
// came from comments and that held no node reserved for its author beyond the world's one, so they
// read `from_kind = 'block'` as about one row and such nodes as few. A read that scans the table,
// or keys graph_tuples_as_of_out on the kind of source, reads every block tuple, and one that reads
// the sources once for each such node reads the ask's links that many times; at production's size,
// tens of millions of tuples, either outlasts the unit's bounds. Controls: the statement now in
// production reads every block tuple once for each such node; without the graph_tuples arm's
// to_kind <> 'value' alone, the table once; without the byte order of its from_kind test, every
// block tuple; without the lateral lookup alone, the ask's links once for each such node.
func TestTheReaderKeysReadOfAnAskReadsOnlyItsOwnLinks(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.write(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'comment', 'kept-comment-' || g, 'mentions', 'issue', 'KEPT-' || g, now(), '{}', 0, true
		from generate_series(1, ` + strconv.Itoa(keptKeysCommentTuples) + `) g`)
	// With autovacuum off on both tables, nothing analyzes them again after these statistics.
	for _, statement := range []string{
		`alter table graph_tuples set (autovacuum_enabled = false)`,
		`alter table graph_nodes set (autovacuum_enabled = false)`,
		`analyze graph_tuples, graph_nodes`,
		`select pg_restore_attribute_stats('schemaname', 'public', 'relname', 'graph_tuples', 'attname', 'from_kind', 'inherited', false,
			'null_frac', 0::real, 'avg_width', 8::integer, 'n_distinct', 1::real,
			'most_common_vals', '{comment}'::text, 'most_common_freqs', '{1}'::real[])`,
	} {
		if _, err := w.pools[1].Exec(w.ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	w.write(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'block', 'KEPT/doc#u' || g, 'mentions', 'issue', 'KEPT-' || g, now(), '{}', 0, true
		from generate_series(1, ` + strconv.Itoa(keptKeysUnrelatedTuples) + `) g`)
	w.write(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select 'session', 'kept-hidden-' || g, 'session', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0
		from generate_series(1, 7) g`)
	var linked int
	if err := w.pools[1].QueryRow(w.ctx, `select count(*) from graph_tuples where to_kind in ('ask', 'ask_block')
		and (to_id = $1 or to_id in (select node_id from ask_blocks where ask_id = $1::uuid))`, w.ids.ask).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	conn, err := w.pools[1].Acquire(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	kinds := make([]string, len(credentialComparedKinds))
	for i, kind := range credentialComparedKinds {
		kinds[i] = store.QuoteLiteral(kind)
	}
	plans := map[string]json.RawMessage{
		"generic": explaintest.AnalyzedGenericPlan(t, w.ctx, conn, "kept_keys", keptCountKeysSQL, []string{"text", "text[]"},
			[]string{store.QuoteLiteral(w.ids.ask), "array[" + strings.Join(kinds, ", ") + "]::text[]"}),
		"custom": explaintest.AnalyzedPlanUnder(t, w.ctx, w.pools[1], keptCountKeysSQL, nil, w.ids.ask, credentialComparedKinds),
	}
	for _, mode := range []string{"generic", "custom"} {
		read := 0.0
		for _, scan := range explaintest.ScanReads(t, plans[mode]) {
			// A bitmap read is reported for its index scan and its heap scan; the heap scan's is the read.
			if scan.Relation == "graph_tuples" && scan.Node.Type != "Bitmap Index Scan" {
				read += scan.RowsRead
			}
		}
		t.Logf("%s plan: the reader-keys read read %.0f graph_tuples rows, and %d name the ask or a part of it", mode, read, linked)
		if read > float64(linked) {
			t.Errorf("%s plan: the reader-keys read of one ask read %.0f graph_tuples rows, where %d name the ask or a part of it, out of %d: it reads the table, or the ask's links more than once. Plan: %s",
				mode, read, linked, keptKeysUnrelatedTuples+keptKeysCommentTuples+linked, plans[mode])
		}
	}
}

// The first statement of a unit's transaction that pgx prepares, in a round trip of its own before
// the one that runs it, takes the transaction's REPEATABLE READ snapshot at its parse, and a
// migration's concurrent index build waits for that snapshot. The unit's bounds are in force
// before then (keptCountBegin), so while the unit's client stalls right after that prepare,
// PostgreSQL ends the transaction's backend at its transaction_timeout, and the unit answers an
// error once its client resumes. Control: with the bounds set by a statement with arguments after
// BEGIN, that statement is the one prepared, its parse takes the snapshot before any bound is in
// force, and the backend holds it for as long as the client stalls.
func TestAUnitsTransactionEndsAtItsBoundWhileItsClientStallsAfterItsFirstPrepare(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	stall := &keptPrepareStall{stalled: make(chan uint32, 1), release: make(chan struct{})}
	single := storetest.Reopened(t, w.database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.Tracer = stall
	})
	worker := &KeptCounts{Pool: single.Pool}
	unit := make(chan error, 1)
	go func() {
		_, err := worker.Pass(w.ctx)
		unit <- err
	}()
	released := false
	defer func() {
		if !released {
			close(stall.release)
		}
	}()
	backend := testwait.Receive(t, "the first statement of the unit's transaction to be prepared", stall.stalled)
	testwait.Until(t, "PostgreSQL to end the stalled unit's transaction", func() (string, bool) {
		var state, xmin string
		err := w.pools[1].QueryRow(w.ctx, `select coalesce(state, 'none'), coalesce(backend_xmin::text, 'none') from pg_stat_activity
			where pid = $1 and datname = current_database()`, int64(backend)).Scan(&state, &xmin)
		if errors.Is(err, pgx.ErrNoRows) {
			return "ended", true
		}
		if err != nil {
			return "unread: " + err.Error(), false
		}
		return fmt.Sprintf("backend %d %s, holding a snapshot of xmin %s", backend, state, xmin), false
	})
	released = true
	close(stall.release)
	err := testwait.Receive(t, "the unit to answer once its client resumes", unit)
	if err == nil {
		t.Fatal("the unit answered no error once its client resumed past its transaction's end")
	}
	t.Logf("the unit answered %v once its client resumed", err)
}

// keptPrepareStall is a tracer that stalls its connection's client right after pgx has prepared
// the first statement it prepares, before the round trip that runs it, until release closes, and
// sends the connection's backend on stalled as it stalls.
type keptPrepareStall struct {
	stalled  chan uint32
	release  chan struct{}
	prepared atomic.Bool
}

func (*keptPrepareStall) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*keptPrepareStall) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*keptPrepareStall) TracePrepareStart(ctx context.Context, _ *pgx.Conn, _ pgx.TracePrepareStartData) context.Context {
	return ctx
}

func (s *keptPrepareStall) TracePrepareEnd(_ context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	if data.Err != nil || s.prepared.Swap(true) {
		return
	}
	s.stalled <- conn.PgConn().PID()
	<-s.release
}

// passUntilHeld runs worker's units, each under keptUnitGuard, until one answers an error or held
// says the unit the test holds ran, and answers how long that unit took and its error. A worker
// that runs out of work first fails t.
func passUntilHeld(t *testing.T, w *keptWorld, worker *KeptCounts, held func() bool) (time.Duration, error) {
	t.Helper()
	for range 10 {
		ctx, cancel := context.WithTimeout(w.ctx, keptUnitGuard)
		began := time.Now()
		worked, err := worker.Pass(ctx)
		cancel()
		if err != nil || held() {
			return time.Since(began), err
		}
		if !worked {
			t.Fatal("the worker ran out of work before the unit the test holds")
		}
	}
	t.Fatal("the worker ran 10 units, and none was the unit the test holds")
	return 0, nil
}

// requireMarked holds the world's ask to a standing mark: a unit that a bound ended left it.
func (w *keptWorld) requireMarked(when string) {
	w.t.Helper()
	var marked bool
	if err := w.pools[0].QueryRow(w.ctx, `select exists (select from backlink_marks where target_kind = 'ask' and target_id = $1)`, w.ids.ask).Scan(&marked); err != nil {
		w.t.Fatal(err)
	}
	if !marked {
		w.t.Fatalf("%s, the ask holds no mark: %s", when, w.state())
	}
}

// countOnward runs worker's units until it has no work, and then holds every read of the world's
// asks to the live count, the world's ask's from its stored row.
func (w *keptWorld) countOnward(worker *KeptCounts, when string) {
	w.t.Helper()
	for range 500 {
		worked, err := worker.Pass(w.ctx)
		if err != nil {
			w.t.Fatalf("%s, a unit: %v", when, err)
		}
		if !worked {
			w.requireStored(w.ids.ask, when)
			w.requireAsLive(when)
			return
		}
	}
	w.t.Fatalf("%s, the worker still had work after 500 units", when)
}
