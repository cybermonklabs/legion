package embedqueue

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// passTracer follows the transactions of the pool it traces (storetest.Traced): how many are open
// at once, at most, and how many are open now, from each connection's begin to the end of its
// commit or rollback, whatever that answered, or to the end of a begin that failed, which opened
// none (pgx sends no rollback for it: a begin the pass's cancellation cuts off is one); and how
// many statements of each class (passStatementClass) started. A class it holds back holds the
// first want statements of that class each at its start, inside its transaction, until want of
// them have started, so a pass that can run want transactions at once runs them, and one that
// cannot leaves the hold unreached.
type passTracer struct {
	mu      sync.Mutex
	open    map[uint32]bool
	most    int
	started map[string]int
	holds   map[string]*passHold
}

// passHold is one class's hold: how many statements it holds back, how many have arrived, and the
// channel the last of them closes.
type passHold struct {
	want, arrived int
	reached       chan struct{}
}

func newPassTracer() *passTracer {
	return &passTracer{open: map[uint32]bool{}, started: map[string]int{}, holds: map[string]*passHold{}}
}

// hold makes the first want statements of class wait at their start until want have started.
func (p *passTracer) hold(class string, want int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.holds[class] = &passHold{want: want, reached: make(chan struct{})}
}

// passStatementClass names the statements of a pass the tests count and hold: the refresh of a
// batch of issues, a window part's statement, a row part's and the reconciliation of the window
// ledger.
func passStatementClass(sql string) string {
	switch {
	case sql == refreshIssues:
		return "refresh"
	case slices.Contains(windowPartStatements[:], sql):
		return "window part"
	case slices.Contains(rowPartStatements, sql):
		return "row part"
	case sql == reconcileWindowParts:
		return "reconcile"
	}
	return ""
}

// passTracerSQL carries a statement's SQL from its start to its end.
type passTracerSQL struct{}

func (p *passTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = context.WithValue(ctx, passTracerSQL{}, data.SQL)
	p.mu.Lock()
	if data.SQL == "begin" {
		p.open[conn.PgConn().PID()] = true
		p.most = max(p.most, len(p.open))
	}
	class := passStatementClass(data.SQL)
	p.started[class]++
	hold := p.holds[class]
	if hold == nil || hold.arrived == hold.want {
		p.mu.Unlock()
		return ctx
	}
	hold.arrived++
	if hold.arrived == hold.want {
		close(hold.reached)
	}
	p.mu.Unlock()
	// Within the transaction's work budget, so a pass that never runs want at once still ends.
	select {
	case <-hold.reached:
	case <-time.After(2 * time.Second):
	}
	return ctx
}

func (p *passTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	sql, _ := ctx.Value(passTracerSQL{}).(string)
	if sql != "commit" && sql != "rollback" && (sql != "begin" || data.Err == nil) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.open, conn.PgConn().PID())
}

// reading answers the most transactions open at once, how many are open now, how many statements
// of class started and whether class's hold was reached.
func (p *passTracer) reading(class string) (most, open, started int, reached bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	hold := p.holds[class]
	return p.most, len(p.open), p.started[class], hold != nil && hold.arrived == hold.want
}

// seedStaleIssues writes count issues of project and then changes their titles with their table's
// triggers off, so each one's state row records other inputs than its own and the refresh of the
// next pass refreshes it.
func seedStaleIssues(t *testing.T, database *store.Store, project string, count int) {
	t.Helper()
	mustExec(t, database.Pool, `insert into projects (key, name, default_assignee) values ($1, 'Test', 'alice')`, project)
	mustExec(t, database.Pool, `insert into issues (key, project_key, number, title, created_by, rank)
		select $1 || '-' || g, $1, g, 'Issue ' || g, '{"kind":"user","id":"alice"}', 'A' from generate_series(1, $2::int) g`, project, count)
	withTableTriggersOff(t, database, "issues", func(q querier) {
		mustExec(t, q, `update issues set title = 'Restored ' || title where project_key = $1`, project)
	})
}

// TestAPassRunsItsWorkersTransactionsAtOnceAndNoMore holds a fill to countsPassWorkers
// transactions at once, on a pool whose tracer counts the transactions open: the refresh's batches
// and then the parts' repairs each reach countsPassWorkers at once, held at their first statements
// until that many have started, and at no moment are more open, the finds and the groups' recounts
// on the pass's own goroutine among them. The pass runs under a context that tracks its holder's
// connections, as the counts loop's does (RunCounts), and none of its transactions is refused a
// connection for one another holds (store.ErrNestedAcquire). When the fill returns no transaction
// of it is open.
func TestAPassRunsItsWorkersTransactionsAtOnceAndNoMore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	// Five batches of the refresh, more than the workers.
	seedStaleIssues(t, database, "PWRK", 5*coverageRefreshBatch)
	insertPartRows(t, database.Pool, "document_block", "10000000#a", "80000000#a")
	tracer := newPassTracer()
	tracer.hold("refresh", countsPassWorkers)
	tracer.hold("window part", countsPassWorkers)
	counts := quietCounts(&store.Store{Pool: storetest.Traced(t, database.Pool, tracer, nil)})
	if err := counts.fill(store.WithTransactionTracking(context.Background())); err != nil {
		t.Fatalf("the fill: %v", err)
	}
	for _, class := range []string{"refresh", "window part"} {
		most, open, started, reached := tracer.reading(class)
		if !reached {
			t.Errorf("%s: %d statements started, and %d were never open at once", class, started, countsPassWorkers)
		}
		if most > countsPassWorkers || open != 0 {
			t.Errorf("the pass had %d transactions open at once and %d open once it returned, want at most %d and none", most, open, countsPassWorkers)
		}
	}
	if _, _, started, _ := tracer.reading("window part"); started != windowParts {
		t.Errorf("the fill ran %d window part statements, want one for each of the %d parts", started, windowParts)
	}
	requireWindowLedger(t, database)
	requireMainsAnswer(t, database, "after a fill of four transactions at once")
}

// TestARecountRunsItsRecountWorkersTransactionsAtOnceAndNoMore holds a recount, which runs beside
// the writes it counts, to countsRecountWorkers transactions at once, fewer than a fill's
// countsPassWorkers: its refresh's batches and its parts' repairs each reach countsRecountWorkers
// at once, held at their first statements until that many have started, and at no moment are more
// open. When the recount returns no transaction of it is open.
func TestARecountRunsItsRecountWorkersTransactionsAtOnceAndNoMore(t *testing.T) {
	t.Parallel()
	if countsRecountWorkers >= countsPassWorkers {
		t.Fatalf("a recount runs %d transactions at once and a fill %d, want the recount fewer", countsRecountWorkers, countsPassWorkers)
	}
	database := storetest.Open(t)
	insertPartRows(t, database.Pool, "document_block", "10000000#a", "80000000#a")
	fillCounts(t, database)
	seedStaleIssues(t, database, "RWRK", 5*coverageRefreshBatch)
	tracer := newPassTracer()
	tracer.hold("refresh", countsRecountWorkers)
	tracer.hold("window part", countsRecountWorkers)
	counts := quietCounts(&store.Store{Pool: storetest.Traced(t, database.Pool, tracer, nil)})
	if err := counts.recount(store.WithTransactionTracking(context.Background())); err != nil {
		t.Fatalf("the recount: %v", err)
	}
	for _, class := range []string{"refresh", "window part"} {
		most, open, started, reached := tracer.reading(class)
		if !reached {
			t.Errorf("%s: %d statements started, and %d were never open at once", class, started, countsRecountWorkers)
		}
		if most > countsRecountWorkers || open != 0 {
			t.Errorf("the recount had %d transactions open at once and %d open once it returned, want at most %d and none", most, open, countsRecountWorkers)
		}
	}
	requireWindowLedger(t, database)
	requireMainsAnswer(t, database, "after a recount of two transactions at once")
}

// TestAPartWaitsForItsOwnLockAloneAndReplacesWhatItsHolderCommitted holds the transaction lock of
// one window part (partKey) from another transaction, as another process's repair of that part
// holds it, and replaces that part's ledger with a wrong count under it. A recount waits for that
// part's lock while it repairs the next part, then repairs the part once the holder commits: its
// statement's snapshot follows the holder's commit, so it replaces the wrong count rather than
// adding its own beside it, and the ledger and the report come out exact.
func TestAPartWaitsForItsOwnLockAloneAndReplacesWhatItsHolderCommitted(t *testing.T) {
	// Not parallel: the held part's repair waits under the counts transaction's 1 s lock_timeout.
	database := storetest.Open(t)
	ctx := context.Background()
	// document_block's parts are its ids' first three hex digits: 070 and 071.
	const held, next = 0x070, 0x071
	insertPartRows(t, database.Pool, "document_block", "07000000#a", "07100000#a")
	fillCounts(t, database)
	withTableTriggersOff(t, database, "embeddings", func(q querier) {
		insertPartRows(t, q, "document_block", "07100000#b")
	})
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	heldPart := partKey(windowPartsLedger, "document_block", held)
	mustExec(t, holder, heldPart.Xact, heldPart.Args...)
	mustExec(t, holder, `delete from search_coverage_window_parts where kind = 'document_block' and part = $1`, held)
	mustExec(t, holder, `insert into search_coverage_window_parts (kind, part, model, matched, dead, items)
		values ('document_block', $1, '', false, false, 1000)`, held)
	ended := make(chan error, 1)
	go func() { ended <- quietCounts(database).recount(ctx) }()
	testwait.Until(t, "the recount to wait for the held part's lock and to repair the next part meanwhile (waiters, the next part's items)", func() ([2]int64, bool) {
		waiters, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		var items int64
		if err := database.Pool.QueryRow(ctx, `select coalesce(sum(items), 0)::bigint from search_coverage_window_parts
			where kind = 'document_block' and part = $1`, next).Scan(&items); err != nil {
			t.Fatal(err)
		}
		return [2]int64{int64(waiters), items}, waiters == 1 && items == 2
	})
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the recount once the held part's lock was given back", ended); err != nil {
		t.Fatalf("the recount: %v", err)
	}
	requireWindowLedger(t, database)
	requireMainsAnswer(t, database, "after a part's repair waited for another holder of its lock")
}

// TestTwoProcessesPassesAtOnceLeaveEveryPartExact runs two recounts at once, each on a pool of its
// own as two server processes run them, each its countsRecountWorkers transactions at once, twice,
// while a writer inserts and deletes windows and document versions across the parts with their
// triggers on. Before them rows of every ledger were written with their tables' triggers off, so
// both passes repair parts that drifted. However the two passes' repairs of each part interleave,
// each part's ledgers come out its exact count, and the report answers what main's statements
// answer.
func TestTwoProcessesPassesAtOnceLeaveEveryPartExact(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seed := seedRowParts(t, database, "TWOP")
	seedWindowStates(t, database.Pool)
	fillCounts(t, database)
	withTableTriggersOff(t, database, "embeddings", func(q querier) {
		for _, kind := range windowCoverageKinds {
			insertPartRows(t, q, kind, kind+"/00#off", kind+"/7f#off", kind+"/ff#off")
		}
		insertPartRows(t, q, "document_block", "00000000#off", "7f000000#off", "ff000000#off")
	})
	withTableTriggersOff(t, database, "artifact_versions", func(q querier) {
		insertVersions(t, q, seed.document, partUUID(0x00, 1), partUUID(0x7f, 1), partUUID(0xff, 1))
	})
	second := storetest.SecondProcess(t, database)
	// A recount that fails ends the test before close(stop): the cleanup then ends the writer's
	// statements through its context and waits for it.
	writing, stopWriting := context.WithCancel(testwait.Context(t))
	stop := make(chan struct{})
	written := make(chan error, 1)
	writerEnded := make(chan struct{})
	t.Cleanup(func() {
		stopWriting()
		<-writerEnded
	})
	go func() {
		defer close(writerEnded)
		written <- func() error {
			for n := 0; ; n++ {
				select {
				case <-stop:
					return nil
				default:
				}
				id := []string{"20", "a0", "e0"}[n%3] + strings.Repeat("0", 6) + "#live"
				if _, err := database.Pool.Exec(writing, `insert into embeddings (kind, id, text_snapshot, content_hash)
					values ('document_block', $1, 'A window written during the passes', 'live') on conflict do nothing`, id); err != nil {
					return err
				}
				if n%2 == 1 {
					if _, err := database.Pool.Exec(writing, `delete from embeddings where kind = 'document_block' and id = $1`, id); err != nil {
						return err
					}
				}
				version := partUUID([]int{0x10, 0x90, 0xf0}[n%3], n)
				if _, err := database.Pool.Exec(writing, `insert into artifact_versions (id, artifact_id, number, markdown, authors)
					values ($1::uuid, $2::uuid, 1000 + $3::int, 'A version written during the passes', '[]')`, version, seed.document, n); err != nil {
					return err
				}
			}
		}()
	}()
	for range 2 {
		ended := make(chan error, 2)
		for _, database := range []*store.Store{database, second} {
			go func() { ended <- quietCounts(database).recount(ctx) }()
		}
		for range 2 {
			if err := testwait.Receive(t, "both processes' recounts", ended); err != nil {
				t.Fatalf("a recount: %v", err)
			}
		}
	}
	close(stop)
	if err := testwait.Receive(t, "the writer", written); err != nil {
		t.Fatalf("the writer: %v", err)
	}
	requireWindowLedger(t, database)
	requireRowLedger(t, database)
	requireMainsAnswer(t, database, "after two processes' passes at once beside live writes")
}

// TestAFailedPartEndsThePassWithNoneOfItsTransactionsLeftOpen makes the window ledger refuse the
// repair of document_block's first part, so both its attempts fail while the pass's other
// transactions run. The fill fails naming that part, sends no reconciliation, leaves the counts
// not filled and the window base as it was, and has no transaction open once it returns: the pass
// waits for every transaction it started before it answers.
func TestAFailedPartEndsThePassWithNoneOfItsTransactionsLeftOpen(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	insertPartRows(t, database.Pool, "document_block", "", "80000000#a")
	mustExec(t, database.Pool, `alter table search_coverage_window_parts add constraint refuse_repair
		check (kind <> 'document_block' or part <> 0) not valid`)
	tracer := newPassTracer()
	counts := quietCounts(&store.Store{Pool: storetest.Traced(t, database.Pool, tracer, nil)})
	err := counts.fill(ctx)
	if err == nil || !strings.Contains(err.Error(), "repair window coverage document_block part 0") {
		t.Fatalf("the fill answered %v, want the failure of document_block's part 0", err)
	}
	if _, open, _, _ := tracer.reading(""); open != 0 {
		t.Errorf("the failed fill had %d transactions open once it returned, want none", open)
	}
	if _, _, reconciled, _ := tracer.reading("reconcile"); reconciled != 0 {
		t.Errorf("the failed fill sent %d reconciliations, want none", reconciled)
	}
	var filled bool
	var baseRows int
	if err := database.Pool.QueryRow(ctx, `select exists(select 1 from search_coverage_filled),
		(select count(*) from search_coverage_counts where kind = any($1::text[]))`, windowCoverageKinds).Scan(&filled, &baseRows); err != nil {
		t.Fatal(err)
	}
	if filled || baseRows != 0 {
		t.Fatalf("the failed fill left filled=%t and %d window base rows, want neither", filled, baseRows)
	}
	if _, err := Coverage(ctx, database, ""); !errors.Is(err, ErrCoverageNotFilled) {
		t.Fatalf("Coverage answers %v after the failed fill, want ErrCoverageNotFilled", err)
	}
}

// TestAWindowPartCountsATextWhoseFirst64CharactersAreWhiteSpace holds the window part statement's
// test of a text (windowHasText) to the counting trigger's: rows written with their triggers off,
// so only the recount counts them, whose text is white space for its first 64 characters or more
// and then holds something, short, or long enough to be compressed or stored out of line, or is
// white space alone, short or long, are counted by the recount exactly as the trigger's regular
// expression over the whole text counts them (requireWindowLedger), and the report answers what
// main's statements answer.
func TestAWindowPartCountsATextWhoseFirst64CharactersAreWhiteSpace(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fillCounts(t, database)
	texts := map[string]string{
		"spaces then a word":      strings.Repeat(" ", 100) + "word",
		"mixed white space, word": strings.Repeat(" \t\n", 30) + "x",
		"ideographic spaces, x":   strings.Repeat("\u3000", 70) + "x",
		"white space alone":       strings.Repeat(" \t\n", 40),
		"long white space alone":  strings.Repeat(" \n", 4000),
		"long spaces then text":   strings.Repeat(" ", 80) + strings.Repeat("A window's text, long enough to compress. ", 200),
	}
	withTableTriggersOff(t, database, "embeddings", func(q querier) {
		part := 0
		for name, text := range texts {
			part += 0x20
			mustExec(t, q, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('document_block', $1, $2, $3)`,
				strings.Repeat(string("0123456789abcdef"[part/16]), 2)+"000000#"+strings.ReplaceAll(name, " ", "-"), text, name)
		}
		// Incompressible, so stored out of line: random hex after 64 spaces.
		mustExec(t, q, `insert into embeddings (kind, id, text_snapshot, content_hash)
			select 'document_block', 'f0000000#out-of-line', repeat(' ', 64) || string_agg(md5(g::text), ''), 'out-of-line'
			from generate_series(1, 300) g`)
	})
	if err := quietCounts(database).recount(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireWindowLedger(t, database)
	requireMainsAnswer(t, database, "after a recount of texts led by white space")
}
