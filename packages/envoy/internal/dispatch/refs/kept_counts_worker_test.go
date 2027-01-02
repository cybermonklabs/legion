package refs

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A transaction the worker opens runs under keptCountSettings' two bounds from its first statement.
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

func TestACancelByRequestIsNoEndAtAUnitsBound(t *testing.T) {
	t.Parallel()
	for message, want := range map[string]bool{
		"canceling statement due to statement timeout": true,
		"canceling statement due to user request":      false,
	} {
		if got := keptCountTimedOut(&pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: message}); got != want {
			t.Errorf("keptCountTimedOut(%s %q) = %v, want %v", pgerrcode.QueryCanceled, message, got, want)
		}
	}
}

// A worker that stores nothing, because the triggers are not the ones it trusts, while a mark
// stands and its next read of what is left to fill is already due, waits keptCountRetry after each
// such unit, and runs the next unit only when that wait ends: the units never reach the read of
// what is left to fill, which alone moves that read's moment. Once it trusts the storage again
// and has counted what was left, its idle wait is that read's moment again.
func TestTheWorkerWaitsAfterAUnitThatStoresNothing(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'a-marking-writer', 'ask', $1, 'mentions')`, w.ids.ask)
	clk := clocktest.New(time.Now())
	worker := &KeptCounts{Pool: w.pools[0], Clock: clk, manifest: "another build's", fillAfter: clk.Now().Add(-time.Minute)}
	ctx, cancel := context.WithCancel(w.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(ctx, make(chan struct{}))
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
		worker.wait(idle, clk, make(chan struct{}))
	}()
	clk.AwaitArmedAt(t, "the idle wait once the storage is trusted again", worker.fillAfter)
	stop()
	<-waited
}

// kept for one release: event-woken-notices
func TestAMarkedAskIsCountedOnItsNotification(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.settle()
	wake := hubtest.Wakes(t, w.database, KeptCountsChannel)[0]
	testwait.Receive(t, "the wake that follows the hub's LISTEN", wake)
	w.requireIdleWorkerCounts(wake, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'ask', $2, 'mentions')`)
}

// A mark committed with an event is counted after the read of the event log that finds the event. The
// wake here is the log's alone, so the mark's own notification reaches nobody.
func TestAMarkedAskIsCountedOnItsEventAlone(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.settle()
	w.requireIdleWorkerCounts(hubtest.Wakes(t, w.database, events.EventsChannel)[0], `
		insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'ask', $2, 'mentions');
		insert into events (project_key, seq, type, actor, payload, notify)
			values ('KEPT', 1, 'test.mention', '{"kind":"user","id":"alice"}', '{}', false)`)
}

// requireIdleWorkerCounts runs a worker whose clock stands still on wake, and makes link, a write of one
// more link from the world's comment to its bare ask, once that worker waits.
func (w *keptWorld) requireIdleWorkerCounts(wake <-chan struct{}, link string) {
	w.t.Helper()
	t := w.t
	stored := func() (count int) {
		t.Helper()
		if err := w.pools[0].QueryRow(w.ctx, `select count from backlink_counts where target_id = $1`, w.ids.bare).Scan(&count); err != nil {
			t.Fatalf("read the stored count: %v", err)
		}
		return count
	}
	before := stored()
	clk := clocktest.New(time.Now())
	idleUntil := clk.Now().Add(time.Hour)
	worker := &KeptCounts{Pool: w.pools[0], Clock: clk, fillAfter: idleUntil}
	running, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		worker.Run(running, wake)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the worker to return", stopped)
	})
	clk.AwaitArmedAt(t, "the idle worker's wait", idleUntil)

	w.write(link, w.ids.comment, w.ids.bare)
	testwait.Until(t, "the worker to count the ask's new link", func() (int, bool) {
		count := stored()
		return count, count == before+1
	})
}

// A migration of a later release takes the notification out of the two functions that leave the marks. The worker then
// still counts the ask that a write marks, and its marks are the same.
//
// kept for one release: event-woken-notices
func TestTheWorkerCountsOnceTheMarksNotifyNothing(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	for signature, parts := range map[string][]string{
		"public.backlink_mark_links(text[], text[])": {
			"declare\n  marked bigint;\n  pending bigint;\n", "  get diagnostics marked = row_count;\n", "  get diagnostics pending = row_count;\n",
			"  if marked + pending > 0 then\n    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');\n  end if;\n",
		},
		"public.backlink_mark_pending(text, text[])": {
			"declare\n  pending bigint;\n", "  get diagnostics pending = row_count;\n",
			"  if pending > 0 then\n    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');\n  end if;\n",
		},
	} {
		definition := w.functionDefinition(signature)
		for _, part := range parts {
			if strings.Count(definition, part) != 1 {
				t.Fatalf("%s does not hold %q once: %s", signature, part, definition)
			}
			definition = strings.Replace(definition, part, "", 1)
		}
		w.exec(definition)
	}
	var manifest string
	if err := w.pools[0].QueryRow(w.ctx, keptCountManifestSQL).Scan(&manifest); err != nil {
		t.Fatal(err)
	}
	if manifest != keptCountQuietManifest {
		t.Fatalf("the marking functions without their notification have the manifest %q, and keptCountQuietManifest is %q", manifest, keptCountQuietManifest)
	}

	stored := func() (count int) {
		t.Helper()
		if err := w.pools[0].QueryRow(w.ctx, `select count from backlink_counts where target_id = $1`, w.ids.bare).Scan(&count); err != nil {
			t.Fatalf("read the stored count: %v", err)
		}
		return count
	}
	before := stored()
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'ask', $2, 'mentions')`, w.ids.comment, w.ids.bare)
	w.settle()
	if after := stored(); after != before+1 {
		t.Fatalf("the worker holds %d links to the ask after one more, want %d", after, before+1)
	}
}

// keptUnitGuard is the deadline the test gives a unit it holds, and a wait of its own on what the
// unit holds: far enough past keptCountTransactionBound that a unit under its bounds ends first on
// a loaded machine, so only a unit with no bound reaches it.
const keptUnitGuard = 10 * time.Second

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
	holderPID := int32(storetest.ConnOf(holder).PgConn().PID())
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
	if !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the unit that waited on refs ended with %v, want its statement_timeout (%s)", err, pgerrcode.QueryCanceled)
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
	} {
		if _, err := w.pools[1].Exec(w.ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := testdb.ExecSetupMaintenance(w.ctx, w.pools[1], `analyze graph_tuples, graph_nodes`); err != nil {
		t.Fatalf("analyze graph_tuples, graph_nodes: %v", err)
	}
	statistics := `select pg_restore_attribute_stats('schemaname', 'public', 'relname', 'graph_tuples', 'attname', 'from_kind', 'inherited', false,
		'null_frac', 0::real, 'avg_width', 8::integer, 'n_distinct', 1::real,
		'most_common_vals', '{comment}'::text, 'most_common_freqs', '{1}'::real[])`
	if _, err := w.pools[1].Exec(w.ctx, statistics); err != nil {
		t.Fatalf("%s: %v", statistics, err)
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
