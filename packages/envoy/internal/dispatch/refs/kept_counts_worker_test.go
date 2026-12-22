package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A worker that stores nothing, because the triggers are not the ones it trusts, while a mark
// stands and its next read of what is left to fill is already due, waits keptCountRetry after each
// such unit, and runs the next unit only when that wait ends: the units never reach the read of
// what is left to fill, which alone moves that read's moment. Once it trusts the storage again
// and has counted what was left, its idle wait is that read's moment again.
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

// keptUnitGuard is the deadline the test gives a unit it holds, and a wait of its own on what the
// unit holds: far enough past keptCountTransactionBound that a unit under its bounds ends first on
// a loaded machine, so only a unit with no bound reaches it.
const keptUnitGuard = 10 * time.Second

// Each of the worker's transactions runs under keptCountBounds, so a unit something holds ends at
// a bound, leaves the ask's mark, and the worker's next unit counts the ask once nothing holds it.
// In the first row a transaction of the test locks the ask's stored count, and the unit that counts
// the ask again waits on that lock in its write of the count until its statement_timeout ends the
// statement (57014). In the second the unit's client stalls in BeforeCommit, between two of its
// statements, where no statement's timer runs, until a session of the test is granted the advisory
// lock the unit took on the ask: only the end of the unit's transaction frees it, which its
// transaction_timeout brings while the client stalls. Control: with no bound the first row's unit
// waits on the lock and the second row's lock stays held, each until keptUnitGuard, and each row
// fails on its own line.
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
		if err == nil {
			t.Fatalf("the unit whose transaction ended %s into its client's stall answered no error", stall)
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
	if _, err := holder.Exec(w.ctx, `lock table refs in access exclusive mode`); err != nil {
		t.Fatalf("hold refs: %v", err)
	}
	worker := &KeptCounts{Pool: w.pools[0]}
	unit := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(w.ctx, keptUnitGuard)
		defer cancel()
		_, err := worker.Pass(ctx)
		unit <- err
	}()
	testwait.UntilBeforeAnswer(t, "the worker's unit waiting on refs", "the worker's unit", unit, func() (bool, bool) {
		var waiting bool
		if err := w.pools[1].QueryRow(w.ctx, `select exists (select from pg_locks
			where locktype = 'relation' and relation = 'refs'::regclass and not granted
				and database = (select oid from pg_database where datname = current_database()))`).Scan(&waiting); err != nil {
			t.Fatalf("read whether the worker's unit waits on refs: %v", err)
		}
		return waiting, waiting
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

// keptKeysUnrelatedTuples is how many graph_tuples rows that name none of the world's targets the
// reader-keys test adds, so a read that reads the table rather than the ask's links shows in its
// row count.
const keptKeysUnrelatedTuples = 20000

// The reader-keys read of one ask reads only the ask's own links from graph_tuples, under a generic
// plan and under a custom one, while nodes reserved for their author stand that the planner's
// statistics do not show, so it estimates few of them. A read that scans the table reads every
// tuple, and one that reads the sources once for each such node reads the ask's links that many
// times; at production's size, tens of millions of tuples, either outlasts the unit's bounds.
// Controls: without the graph_tuples arm's to_kind <> 'value' and the lateral lookup the read reads
// the table once for each such node; without to_kind <> 'value' alone, the table once; without the
// lateral lookup alone, the ask's links once for each such node.
func TestTheReaderKeysReadOfAnAskReadsOnlyItsOwnLinks(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.write(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'block', 'KEPT/doc#u' || g, 'mentions', 'issue', 'KEPT-' || g, now(), '{}', 0, true
		from generate_series(1, ` + strconv.Itoa(keptKeysUnrelatedTuples) + `) g`)
	conn, err := w.pools[1].Acquire(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(w.ctx, `analyze graph_tuples, graph_nodes`); err != nil {
		t.Fatal(err)
	}
	w.write(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select 'session', 'kept-hidden-' || g, 'session', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0
		from generate_series(1, 7) g`)
	var linked int
	if err := conn.QueryRow(w.ctx, `select count(*) from graph_tuples where to_kind in ('ask', 'ask_block')
		and (to_id = $1 or to_id in (select node_id from ask_blocks where ask_id = $1::uuid))`, w.ids.ask).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(w.ctx, `prepare kept_keys (text, text[]) as `+keptCountKeysSQL); err != nil {
		t.Fatal(err)
	}
	// EXPLAIN takes no bound parameters, so the execute names its values as literals.
	kinds := make([]string, len(credentialComparedKinds))
	for i, kind := range credentialComparedKinds {
		kinds[i] = store.QuoteLiteral(kind)
	}
	execute := `explain (analyze, format json) execute kept_keys (` + store.QuoteLiteral(w.ids.ask) + `, array[` + strings.Join(kinds, ", ") + `]::text[])`
	for _, mode := range []string{"force_generic_plan", "force_custom_plan"} {
		if _, err := conn.Exec(w.ctx, `select set_config('plan_cache_mode', $1, false)`, mode); err != nil {
			t.Fatal(err)
		}
		var plan []byte
		if err := conn.QueryRow(w.ctx, execute).Scan(&plan); err != nil {
			t.Fatalf("%s: explain the reader-keys read: %v", mode, err)
		}
		read, err := keptRowsRead(plan, "graph_tuples")
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		t.Logf("%s: the reader-keys read read %.0f graph_tuples rows, and %d name the ask or a part of it", mode, read, linked)
		if read > float64(linked) {
			t.Errorf("%s: the reader-keys read of one ask read %.0f graph_tuples rows, where %d name the ask or a part of it, out of %d: it reads the table, or the ask's links more than once. Plan: %s",
				mode, read, linked, keptKeysUnrelatedTuples+linked, plan)
		}
	}
	if _, err := conn.Exec(w.ctx, `deallocate kept_keys; reset plan_cache_mode`); err != nil {
		t.Fatal(err)
	}
}

// keptRowsRead is the rows the plan's scans of relation read, from an EXPLAIN (ANALYZE, FORMAT
// JSON): each scan node's rows returned and rows its filters removed, times its loops.
func keptRowsRead(plan []byte, relation string) (float64, error) {
	var explained []struct {
		Plan map[string]any `json:"Plan"`
	}
	if err := json.Unmarshal(plan, &explained); err != nil || len(explained) != 1 {
		return 0, fmt.Errorf("read the plan %s: %v", plan, err)
	}
	var walk func(node map[string]any) float64
	walk = func(node map[string]any) float64 {
		number := func(key string) float64 { value, _ := node[key].(float64); return value }
		read := 0.0
		if node["Relation Name"] == relation {
			read = (number("Actual Rows") + number("Rows Removed by Filter") + number("Rows Removed by Index Recheck")) * number("Actual Loops")
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			if child, ok := child.(map[string]any); ok {
				read += walk(child)
			}
		}
		return read
	}
	return walk(explained[0].Plan), nil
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
