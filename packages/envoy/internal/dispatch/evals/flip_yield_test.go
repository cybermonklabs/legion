package evals

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// flip_yield_test.go holds the checks of a rebuild's flip whose first transaction yields to a
// person's write (flip_yield.go).

// The statements the tracers of these checks watch for: the read of the cuts a flip marks, a
// pass's last before the flip's first transaction (stagedMarks), and that transaction's first
// statement (flipRebuild).
const (
	stagedMarksRead = `array_agg(eval_id order by eval_id collate "C"), min(first_end)`
	flipRowRead     = `select state = 'building' from eval_rebuilds where id = $1 for update`
)

// The counts of the rebuilds that are building and of those that have flipped.
const (
	rebuildsBuilding = `select count(*) from eval_rebuilds where state = 'building'`
	rebuildsFlipped  = `select count(*) from eval_rebuilds where state = 'flipped'`
)

// flipStep is what a release's pass run on a goroutine of the test's own tells the test: its
// flip's first transaction began and is about to wait behind the hold (held), or the pass ended
// (report, err).
type flipStep struct {
	held   *heldFlip
	report *refreshed
	err    error
}

// heldFlip is the hold a first transaction waits behind: the transaction that holds the delivery
// family's serving record, and the first transaction's backend.
type heldFlip struct {
	holder pgx.Tx
	pid    uint32
}

// yieldHooks is a tracer (storetest.TracedStore) of a release's passes. At each read of the cuts
// a flip marks (stagedMarksRead), which a pass makes just before it would begin the flip's first
// transaction, whose number is in holds, it signals a person's write on writes, as the hub's
// handler does once a save of the delivery settings commits. At the first of those transactions
// it sees begin, it holds the delivery family's serving record in a transaction of its own on
// pool, which the first transaction's write of the serving records waits behind once it has
// written the day rows and the members, and hands the holder and the transaction's backend to the
// test (steps). It counts every first transaction it sees begin.
type yieldHooks struct {
	pool   *store.Pool
	writes PersonWrites
	holds  map[int32]bool
	steps  chan<- flipStep
	reads  atomic.Int32
	began  atomic.Int32
}

func (h *yieldHooks) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch {
	case strings.Contains(data.SQL, stagedMarksRead):
		if h.holds[h.reads.Add(1)] {
			h.writes.Note(delivery.SettingsChannel)("")
		}
	case data.SQL == flipRowRead:
		if h.began.Add(1) != 1 {
			return ctx
		}
		holder, err := h.pool.Begin(context.Background())
		if err != nil {
			h.steps <- flipStep{err: fmt.Errorf("begin the hold of the delivery family's serving record: %w", err)}
			return ctx
		}
		tag, err := holder.Exec(context.Background(), `select 1 from eval_days_serving where family = $1 and project_key = '' for update`, walkDelivery)
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("%d records, and the check needs the one", tag.RowsAffected())
		}
		if err != nil {
			_ = holder.Rollback(context.Background())
			h.steps <- flipStep{err: fmt.Errorf("hold the delivery family's serving record: %w", err)}
			return ctx
		}
		h.steps <- flipStep{held: &heldFlip{holder: holder, pid: conn.PgConn().PID()}}
	}
	return ctx
}

func (h *yieldHooks) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// passOn runs one pass of the rig, as pass does, on a goroutine of its own, which tells steps when
// it ends.
func (r *refresherRig) passOn(ctx context.Context, steps chan<- flipStep) {
	go func() {
		if _, err := r.horizon.Await(ctx); err != nil {
			steps <- flipStep{err: fmt.Errorf("await the event log's safe horizon: %w", err)}
			return
		}
		report, _, err := r.registry.refresh(ctx, RefresherDeps{Horizon: r.horizon, Build: r.build, Writes: r.writes},
			refresherSchedule{gap: RefresherGap, page: refresherPage, batch: r.batch, now: func() time.Time { return r.now }}, r.seeds, &gapBatch{})
		steps <- flipStep{report: &report, err: err}
	}()
}

// marksText is every mark of marks, a line each, in the byte order of their cuts.
func marksText(marks map[staleCut]cutMark) string {
	lines := make([]string, 0, len(marks))
	for _, cut := range slices.SortedFunc(maps.Keys(marks), compareStaleCuts) {
		lines = append(lines, fmt.Sprintf("%s %q %s", cut.project, cut.repo, marks[cut]))
	}
	return strings.Join(lines, "; ")
}

// TestAFlipsFirstTransactionYieldsToAPersonsWriteAndLeavesEveryFirstPaintInOneState: over the
// batched flip's history (seedFlipHistory), a release rebuilds both projects, its passes' flips
// yielding to a person's write (RefresherDeps.Writes, which a hook signals as the hub's handler of
// a save of the delivery settings or of a move of a default repository does). Every read of a
// first paint of every stored cut is the fold of its day rows throughout (readFlipPaints), and:
//   - through every pass before the flip, each states what it stated before the release, and no
//     mark is made;
//   - a write that arrives as the pass is about to begin the flip's first transaction (at its read
//     of the cuts the flip marks) holds the transaction back: the pass begins none, and ends
//     yielded with work left and the rebuild still building; each first paint states the old
//     state, with the old marks;
//   - the next pass begins the transaction, which a hold of the delivery family's serving record
//     makes wait at its write of the serving records, once it has written the day rows and the
//     members: each first paint read while it waits states the old state, with the old marks;
//   - a write then arrives and cancels the transaction in flight: the pass ends yielded, with work
//     left and the rebuild building, the transaction rolled back whole: each first paint states the
//     old state, with the old marks, and the day rows and members stand as they stood;
//   - the pass after it refolds the marks that stand, and holds the transaction back for another
//     write: each first paint states the old state still;
//   - the next transaction, the pass after, flips: each first paint states another answer, the
//     fold of the day rows that stand, and the same through each batch that applies the staged
//     figures, after which every stored figure is the fold of the rows that stand (expectTruth).
//     The loop counted two first transactions begun, one rolled back and two held back.
//
// Red where the transaction commits part of its work ahead of the cancel (the flip's marks
// committed in a transaction of their own ahead of it): while it waits its marks stand, and once it
// is cancelled the pass after it applies those marks' staged figures (refoldStaleCuts), folded from
// rows no transaction committed, so a first paint of the main project's deploy-frequency states
// them. Red where the pass reads no signal of a person's write: the pass that reaches the flip
// with the write waiting begins the transaction.
func TestAFlipsFirstTransactionYieldsToAPersonsWriteAndLeavesEveryFirstPaintInOneState(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRefresherRig(t)
	h := r.seedFlipHistory(t)
	cuts, paint := h.cuts, h.paint
	before := r.readFlipPaints(t, "before the release", cuts, paint)
	marks := marksText(r.staleMarks(t))
	oldState := func(what string) {
		t.Helper()
		expectSameState(t, what, r.readFlipPaints(t, what, cuts, paint), before)
		if got := marksText(r.staleMarks(t)); got != marks {
			t.Errorf("%s: the marks are [%s], not the old state's [%s]", what, got, marks)
		}
	}

	steps := make(chan flipStep, 4)
	r.writes = NewPersonWrites()
	hooks := &yieldHooks{pool: r.database.Pool, writes: r.writes, holds: map[int32]bool{1: true, 3: true}, steps: steps}
	r.registry = r.tracedStore(t, hooks)
	r.release("yielding-flip-build")

	// The passes up to the one that reaches the flip, which finds the hook's write waiting.
	for passes := 1; ; passes++ {
		if passes > 100 {
			t.Fatal("100 passes of the release reached no flip")
		}
		oldState(fmt.Sprintf("before the flip, after %d passes of the release", passes-1))
		r.passOn(ctx, steps)
		step := testwait.Receive(t, "the release's pass", steps)
		switch {
		case step.err != nil:
			t.Fatalf("pass %d of the release: %v", passes, step.err)
		case step.held != nil:
			_ = step.held.holder.Rollback(context.Background())
			t.Fatalf("pass %d of the release began the flip's first transaction with a person's write waiting", passes)
		case hooks.reads.Load() == 0:
			continue
		}
		if !step.report.yielded || !step.report.walksLeft || r.count(t, rebuildsBuilding) != 1 || hooks.began.Load() != 0 {
			t.Fatalf("the pass that found a person's write waiting at the flip left yielded %t, work left %t, %d rebuilds building and %d first transactions begun; want true, true, 1 and 0",
				step.report.yielded, step.report.walksLeft, r.count(t, rebuildsBuilding), hooks.began.Load())
		}
		break
	}
	oldState("once a pass held the flip's first transaction back for a person's write")
	rows, err := tablesText(ctx, r.database.Pool, []string{"eval_days", "eval_day_members"})
	if err != nil {
		t.Fatal(err)
	}

	// The next pass begins the transaction, which waits behind the hold at its write of the serving
	// records.
	r.passOn(ctx, steps)
	step := testwait.Receive(t, "the flip's first transaction's begin, or the pass's end", steps)
	if step.err != nil || step.held == nil {
		t.Fatalf("the pass after the one held back began no flip's first transaction: it ended (%t), or the hold failed: %v", step.report != nil, step.err)
	}
	holder := step.held.holder
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if early, ended := storetest.WaitForQueuedBehind[flipStep](t, holder, step.held.pid, steps); ended {
		t.Fatalf("the flip's first transaction ended before it waited behind the held serving record: %v", early.err)
	}
	var waiting string
	if err := holder.QueryRow(ctx, `select query from pg_stat_activity where pid = $1`, step.held.pid).Scan(&waiting); err != nil {
		t.Fatalf("read the statement the flip's first transaction waits in: %v", err)
	}
	if !strings.Contains(waiting, "insert into eval_days_serving") {
		t.Fatalf("the flip's first transaction waits in %q, and the check needs its write of the serving records, after its day rows and members", waiting)
	}
	oldState("while the flip's first transaction waits, its day rows and members written")

	// A person's write arrives and cancels the transaction.
	r.writes.Note(delivery.SettingsChannel)("")
	step = testwait.Receive(t, "the pass's end once a person's write cancelled its first transaction", steps)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the held serving record: %v", err)
	}
	if step.err != nil {
		t.Fatalf("the pass whose first transaction a person's write cancelled: %v", step.err)
	}
	if !step.report.yielded || !step.report.walksLeft || r.count(t, rebuildsBuilding) != 1 || r.count(t, rebuildsFlipped) != 0 {
		t.Fatalf("the pass whose first transaction a person's write cancelled left yielded %t, work left %t, %d rebuilds building, %d flipped; want true, true, 1, 0",
			step.report.yielded, step.report.walksLeft, r.count(t, rebuildsBuilding), r.count(t, rebuildsFlipped))
	}
	oldState("once the cancelled first transaction rolled back")
	after, err := tablesText(ctx, r.database.Pool, []string{"eval_days", "eval_day_members"})
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range tablesDiffer(after, rows) {
		t.Errorf("once the cancelled first transaction rolled back, %s", line)
	}

	// The pass after it refolds the marks that stand and holds the transaction back again.
	report, _ := r.pass(t)
	if !report.yielded || r.count(t, rebuildsBuilding) != 1 || hooks.began.Load() != 1 {
		t.Fatalf("the pass after the cancel left yielded %t, %d rebuilds building and %d first transactions begun; want true, 1 and 1",
			report.yielded, r.count(t, rebuildsBuilding), hooks.began.Load())
	}
	oldState("once the pass after the cancel refolded the marks that stand and held the flip's first transaction back again")

	// The next transaction flips.
	for passes := 1; r.count(t, rebuildsFlipped) == 0; passes++ {
		if passes > 10 {
			t.Fatal("10 passes after the cancel left the rebuild unflipped")
		}
		r.pass(t)
	}
	if flips := r.seeds.flips; flips.began != 2 || flips.cancelled != 1 || flips.held != 2 {
		t.Fatalf("the loop counted %d first transactions begun, %d rolled back and %d held back; want 2, 1 and 2", flips.began, flips.cancelled, flips.held)
	}
	flipped := r.readFlipPaints(t, "once the flip's first transaction committed", cuts, paint)
	moved := 0
	for key, stated := range flipped.stated {
		if before.stated[key] != stated {
			moved++
		}
	}
	if moved == 0 {
		t.Fatal("no read states other values once the flip's first transaction committed, and the check needs the moved row's")
	}
	batches, _ := r.applyAllStaged(t, func(what string) {
		expectSameState(t, what, r.readFlipPaints(t, what, cuts, paint), flipped)
	})
	expectTruth(t, "once every batch committed", r.storedFigures(t), r.truthFigures(t))
	t.Logf("%d reads moved by the flip; %d batches of the apply; %d reads of each of %d cuts after each", moved, batches, len(paint), len(cuts))
}

// flipTables is every table the flip's first transaction writes, with the rebuild's record and its
// staging, and the change log it logs into: what a first transaction a person's write rolled back
// leaves as it found it.
var flipTables = []string{
	"eval_rebuilds", "eval_rebuild_days", "eval_rebuild_members", "eval_rebuild_range_figures", "eval_rebuild_day_figures",
	"eval_rebuild_walks", "eval_rebuild_firsts", "eval_rebuild_reverify", "eval_rebuild_moved",
	"eval_days", "eval_day_members", "eval_days_serving", "eval_days_walks", "eval_figures_built", "eval_figure_cuts_stale",
	"eval_range_figures", "eval_day_figures", "delivery_changes", "delivery_changes_pending",
}

// flippedTables is what a flip's first transaction leaves of the day rows, the members, the
// serving records, the walks, the figures' marker and the marks, and stagedTables what the batches
// after it leave of the stored figures; flipDrop is the columns of them that a flip over another
// database holds otherwise: the moments rows were written, the stamps folded from them, the time
// of a last value an unowned-p0 row takes from its write (WriteUnownedP0Day), and the rebuild a
// mark's staged figures are of (stagedMarksHeld counts those).
var (
	flippedTables = []string{"eval_days", "eval_day_members", "eval_days_serving", "eval_days_walks", "eval_figures_built", "eval_figure_cuts_stale"}
	stagedTables  = []string{"eval_range_figures", "eval_day_figures"}
	flipDrop      = []string{"updated_at", "oldest_updated_at", "rows_stamp", "last_at", "last_recorded_at", "staged_rebuild"}
)

// tablesText is every row of each of tables, of its columns but drop, as JSON a line each, in the
// order of those lines, by table, read in one snapshot of pool.
func tablesText(ctx context.Context, pool *store.Pool, tables []string, drop ...string) (map[string]string, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin the read of %v: %w", tables, err)
	}
	defer tx.Rollback(ctx)
	// A nil slice is sent as null, and a jsonb less null is null.
	drop = append([]string{}, drop...)
	texts := make(map[string]string, len(tables))
	for _, table := range tables {
		var text string
		if err := tx.QueryRow(ctx, `
			select coalesce(string_agg(line, E'\n' order by line), '')
			from (select (to_jsonb(t) - $1::text[])::text as line from `+table+` t) lines
		`, drop).Scan(&text); err != nil {
			return nil, fmt.Errorf("read the rows of %s: %w", table, err)
		}
		texts[table] = text
	}
	return texts, nil
}

// tablesDiffer is a line for each table of want whose rows got does not hold as want holds them:
// how many rows of each the other lacks, and the first of them.
func tablesDiffer(got, want map[string]string) []string {
	rowsOf := func(text string) map[string]bool {
		rows := map[string]bool{}
		for line := range strings.SplitSeq(text, "\n") {
			if line != "" {
				rows[line] = true
			}
		}
		return rows
	}
	lacked := func(rows, of map[string]bool) (int, string) {
		var lacks []string
		for row := range rows {
			if !of[row] {
				lacks = append(lacks, row)
			}
		}
		if len(lacks) == 0 {
			return 0, "none"
		}
		first := slices.Min(lacks)
		if len(first) > 400 {
			first = first[:400] + "..."
		}
		return len(lacks), first
	}
	var lines []string
	for _, table := range slices.Sorted(maps.Keys(want)) {
		if got[table] == want[table] {
			continue
		}
		gotRows, wantRows := rowsOf(got[table]), rowsOf(want[table])
		extra, firstExtra := lacked(gotRows, wantRows)
		missing, firstMissing := lacked(wantRows, gotRows)
		lines = append(lines, fmt.Sprintf("%s holds %d rows it should not (the first %s) and lacks %d it should hold (the first %s)",
			table, extra, firstExtra, missing, firstMissing))
	}
	return lines
}

// cancelAfter marks the context of a statement once whose answer flipCanceller cancels the flip's
// first transaction (TraceQueryEnd).
type cancelAfter struct{}

// flipCanceller is a tracer (storetest.TracedStore) of a release's passes that cancels each of the
// first attempts first transactions of the flip it sees begin (flipRowRead) at the statement at
// names: as the transaction sends it, or, where after is set, once it has sent it and before the
// transaction's next step, it signals a person's write on writes, as the hub's handler does, and
// waits for the statement's context to end, the watch's cancel of the transaction, so the cancel
// lands there. guard ends that wait at the test binary's deadline, for a statement whose context no
// watch cancels, which it records (unwatched). At the first read of the cuts the flip marks
// (stagedMarksRead), a pass's last before the first transaction, it calls atStaged.
type flipCanceller struct {
	writes   PersonWrites
	at       func(sql string) bool
	after    bool
	attempts int32
	guard    context.Context
	atStaged func()

	mu        sync.Mutex
	conn      *pgx.Conn
	armed     bool
	staged    bool
	began     int32
	cancels   int32
	unwatched []string
}

func (c *flipCanceller) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	if strings.Contains(data.SQL, stagedMarksRead) {
		first := !c.staged
		c.staged, c.armed = true, false
		c.mu.Unlock()
		if first && c.atStaged != nil {
			c.atStaged()
		}
		return ctx
	}
	if data.SQL == flipRowRead {
		c.began++
		c.conn, c.armed = conn, c.began <= c.attempts
	}
	mine := c.armed && conn == c.conn
	fire := mine && c.at(data.SQL)
	if fire || mine && (data.SQL == "commit" || data.SQL == "rollback") {
		c.armed = false
	}
	c.mu.Unlock()
	switch {
	case !fire:
		return ctx
	case c.after:
		return context.WithValue(ctx, cancelAfter{}, data.SQL)
	}
	c.cancel(ctx, data.SQL)
	return ctx
}

func (c *flipCanceller) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if sql, ok := ctx.Value(cancelAfter{}).(string); ok {
		c.cancel(ctx, sql)
	}
}

// cancel signals a person's write and waits for ctx, the context of the statement sql, to end.
func (c *flipCanceller) cancel(ctx context.Context, sql string) {
	c.writes.Note(delivery.SettingsChannel)("")
	select {
	case <-ctx.Done():
		c.mu.Lock()
		c.cancels++
		c.mu.Unlock()
	case <-c.guard.Done():
		c.mu.Lock()
		c.unwatched = append(c.unwatched, sql)
		c.mu.Unlock()
	}
}

// counts is how many first transactions the canceller saw begin and how many it cancelled, and
// the statements whose context no watch cancelled.
func (c *flipCanceller) counts() (int32, int32, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.began, c.cancels, slices.Clone(c.unwatched)
}

// flipCancelPoints is each step of the flip's first transaction a check cancels it at: each
// statement it sends, by the statement as the transaction sends it (flipRebuild: the rebuild's
// row, the rebuild's mark, each of flipStatements, and markStagedCuts' marks and its record of
// the staged figures), and its check before the commit, once its last statement has answered.
func flipCancelPoints() []flipCancelPoint {
	points := []flipCancelPoint{
		{name: "the rebuild's row", at: func(sql string) bool { return sql == flipRowRead }},
		{name: "the rebuild's mark", at: func(sql string) bool { return strings.Contains(sql, "set_config('dispatch.eval_days_cause'") }},
	}
	for _, statement := range flipStatements {
		points = append(points, flipCancelPoint{name: statement.what, at: func(sql string) bool { return sql == statement.sql }})
	}
	staged := func(sql string) bool { return strings.Contains(sql, "set staged_rebuild = $1") }
	return append(points,
		flipCancelPoint{name: "cuts marked", at: func(sql string) bool { return strings.Contains(sql, "insert into eval_figure_cuts_stale") }},
		flipCancelPoint{name: "staged figures recorded", at: staged},
		flipCancelPoint{name: "the check before the commit", at: staged, after: true})
}

// flipCancelPoint is one step a check cancels the flip's first transaction at (flipCanceller).
type flipCancelPoint struct {
	name  string
	at    func(sql string) bool
	after bool
}

// TestACancelledFlipsFirstTransactionLosesOnlyItsOwnTransaction: over the batched flip's history
// (seedFlipHistory), a release's flip whose first transaction a person's write cancels, a case for
// each step of the transaction (flipCancelPoints: every statement it sends, and its check before
// the commit), loses that transaction alone: the pass that began it ends yielded, and every table
// the transaction writes, the rebuild's record, its staging and the change log (flipTables) hold
// what they held as the pass was about to begin it, so the rebuild is still building with its
// staged rows and every other step of it whole. The next pass's first transaction then flips it
// with the result of a flip that ran once with no cancel, a rig of its own over the same history:
// the same day rows, members, serving records, walks, figures' marker and marks, as many marks
// applying the staged figures, and once every batch of the apply has committed (applyAllStaged),
// the same stored figures, the fold of the rows that stand (expectTruth). Red where the
// transaction commits part of its work ahead of the step the cancel lands at (the flip's marks
// committed in a transaction of their own ahead of it): the marks stand once it has rolled back,
// or, where the cancel was to land on a mark, the transaction commits uncancelled.
func TestACancelledFlipsFirstTransactionLosesOnlyItsOwnTransaction(t *testing.T) {
	t.Parallel()
	const build = "cancelled-flip-build"
	once := newRefresherRig(t)
	once.seedFlipHistory(t)
	once.release(build)
	once.flipRelease(t, func(int) {})
	wantFlipped, err := tablesText(t.Context(), once.database.Pool, flippedTables, flipDrop...)
	if err != nil {
		t.Fatal(err)
	}
	wantApplying := once.stagedMarksHeld(t)
	if wantApplying == 0 {
		t.Fatal("the flip that ran once left no mark applying its staged figures, and the check needs some")
	}
	once.applyAllStaged(t, nil)
	wantStored, err := tablesText(t.Context(), once.database.Pool, stagedTables, flipDrop...)
	if err != nil {
		t.Fatal(err)
	}
	expectTruth(t, "once every batch of the flip that ran once committed", once.storedFigures(t), once.truthFigures(t))

	for _, point := range flipCancelPoints() {
		t.Run(point.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRefresherRig(t)
			r.seedFlipHistory(t)
			r.writes = NewPersonWrites()
			var before map[string]string
			var beforeErr error
			canceller := &flipCanceller{writes: r.writes, at: point.at, after: point.after, attempts: 1, guard: testwait.Context(t),
				atStaged: func() { before, beforeErr = tablesText(context.Background(), r.database.Pool, flipTables) }}
			r.registry = r.tracedStore(t, canceller)
			r.release(build)
			var report refreshed
			for passes := 1; ; passes++ {
				if passes > 100 {
					t.Fatal("100 passes of the release began no first transaction of its flip")
				}
				if report, _ = r.pass(t); r.count(t, rebuildsFlipped) != 0 {
					break
				}
				if began, _, _ := canceller.counts(); began != 0 {
					break
				}
			}
			began, cancels, unwatched := canceller.counts()
			if len(unwatched) > 0 {
				t.Fatalf("the flip's first transaction sent %q under a context no watch cancels", unwatched)
			}
			if beforeErr != nil || before == nil {
				t.Fatalf("read the tables as the pass was about to begin the flip's first transaction: %v", beforeErr)
			}
			if began != 1 || cancels != 1 || !report.yielded || r.count(t, rebuildsBuilding) != 1 || r.count(t, rebuildsFlipped) != 0 {
				t.Fatalf("the pass whose first transaction a person's write was to cancel at %s began %d, cancelled %d, and left yielded %t, %d rebuilds building and %d flipped; want 1, 1, true, 1 and 0",
					point.name, began, cancels, report.yielded, r.count(t, rebuildsBuilding), r.count(t, rebuildsFlipped))
			}
			if staged := r.count(t, `select count(*) from eval_rebuild_days s join eval_rebuilds b on b.id = s.rebuild_id where b.state = 'building'`); staged == 0 {
				t.Fatal("the building rebuild holds no staged day row, and the check needs some")
			}
			after, err := tablesText(ctx, r.database.Pool, flipTables)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range tablesDiffer(after, before) {
				t.Errorf("the first transaction cancelled at %s lost more than its own transaction: %s", point.name, line)
			}

			r.pass(t)
			if flips := r.seeds.flips; r.count(t, rebuildsFlipped) != 1 || flips.began != 2 || flips.cancelled != 1 {
				t.Fatalf("the pass after the cancel left %d rebuilds flipped, of %d first transactions begun and %d rolled back; want 1, 2 and 1",
					r.count(t, rebuildsFlipped), flips.began, flips.cancelled)
			}
			gotFlipped, err := tablesText(ctx, r.database.Pool, flippedTables, flipDrop...)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range tablesDiffer(gotFlipped, wantFlipped) {
				t.Errorf("the flip after the cancel at %s left otherwise than the flip that ran once: %s", point.name, line)
			}
			if applying := r.stagedMarksHeld(t); applying != wantApplying {
				t.Errorf("the flip after the cancel at %s left %d marks applying its staged figures, and the flip that ran once %d", point.name, applying, wantApplying)
			}
			r.applyAllStaged(t, nil)
			gotStored, err := tablesText(ctx, r.database.Pool, stagedTables, flipDrop...)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range tablesDiffer(gotStored, wantStored) {
				t.Errorf("once every batch after the flip cancelled at %s committed, the stored figures differ from the flip that ran once: %s", point.name, line)
			}
			expectTruth(t, "once every batch committed", r.storedFigures(t), r.truthFigures(t))
		})
	}
}

// TestAFlipsFirstTransactionCompletesOnceNoWriteArrivesWhileItRuns: over the batched flip's history
// (seedFlipHistory), a release's flip whose first three first transactions a person's write
// cancels as each sends its day rows (flipCanceller), and whose fourth none does: each of the three
// passes that begins one ends yielded with the rebuild unflipped, the transaction cancelled; the
// fourth transaction runs to its commit and the flip completes, the loop counting four begun,
// three rolled back and none held back. The log holds a line for each transaction begun, one for
// each rollback, naming the statement and stating known_to_cancel_ms, known_to_return_ms and
// known_to_rollback_ms, and the flip's line, stating attempt 4, attempts_cancelled 3, held 0 and
// since_first_attempt_ms. Red where the check before the commit finds a write waiting though none
// arrived: no transaction commits after the four the rig counts. Not parallel: it reads the default
// logger's records.
func TestAFlipsFirstTransactionCompletesOnceNoWriteArrivesWhileItRuns(t *testing.T) {
	const cancelled = 3
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	r := newRefresherRig(t)
	r.seedFlipHistory(t)
	r.writes = NewPersonWrites()
	dayRows := flipStatements[1]
	canceller := &flipCanceller{writes: r.writes, at: func(sql string) bool { return sql == dayRows.sql }, attempts: cancelled, guard: testwait.Context(t)}
	r.registry = r.tracedStore(t, canceller)
	r.release("completing-flip-build")
	for passes := 1; ; passes++ {
		if passes > 100+cancelled {
			t.Fatalf("%d passes of the release began too few first transactions of its flip", passes-1)
		}
		report, _ := r.pass(t)
		began, cancels, unwatched := canceller.counts()
		if len(unwatched) > 0 {
			t.Fatalf("the flip's first transaction sent %q under a context no watch cancels", unwatched)
		}
		if began > cancelled {
			break
		}
		if began > 0 && (!report.yielded || cancels != began || r.count(t, rebuildsFlipped) != 0) {
			t.Fatalf("the pass of first transaction %d left yielded %t, %d cancelled and %d rebuilds flipped; want true, %d and 0",
				began, report.yielded, cancels, r.count(t, rebuildsFlipped), began)
		}
	}
	if r.count(t, rebuildsFlipped) != 1 {
		t.Fatalf("after %d first transactions of the flip on the rig's own count, %d of them cancelled, none committed", cancelled+1, cancelled)
	}
	if flips := r.seeds.flips; flips.began != cancelled+1 || flips.cancelled != cancelled || flips.held != 0 {
		t.Fatalf("the loop counted %d first transactions begun, %d rolled back and %d held back; want %d, %d and 0",
			flips.began, flips.cancelled, flips.held, cancelled+1, cancelled)
	}

	attrs := func(record slog.Record) map[string]slog.Value {
		values := map[string]slog.Value{}
		record.Attrs(func(attr slog.Attr) bool {
			values[attr.Key] = attr.Value.Resolve()
			return true
		})
		return values
	}
	intOf := func(line map[string]slog.Value, key string) int64 {
		if value, held := line[key]; held && value.Kind() == slog.KindInt64 {
			return value.Int64()
		}
		return -1
	}
	var begun, rolledBack, flippedLines []map[string]slog.Value
	for _, record := range recorder.Records() {
		switch record.Message {
		case "dispatch: the eval day-row refresher began a flip's first transaction":
			begun = append(begun, attrs(record))
		case "dispatch: the eval day-row refresher rolled back a flip's first transaction for a person's write":
			rolledBack = append(rolledBack, attrs(record))
		case "dispatch: the eval day-row refresher flipped a rebuild":
			flippedLines = append(flippedLines, attrs(record))
		}
	}
	if len(begun) != cancelled+1 || len(rolledBack) != cancelled || len(flippedLines) != 1 {
		t.Fatalf("the log holds %d lines of first transactions begun, %d of rollbacks and %d of flips; want %d, %d and 1",
			len(begun), len(rolledBack), len(flippedLines), cancelled+1, cancelled)
	}
	for index, line := range rolledBack {
		if line["statement"].String() != dayRows.what || intOf(line, "attempt") != int64(index+1) {
			t.Errorf("rollback %d names attempt %s at %q, want attempt %d at %q", index+1, line["attempt"], line["statement"], index+1, dayRows.what)
		}
		for _, key := range []string{"known_to_cancel_ms", "known_to_return_ms", "known_to_rollback_ms"} {
			if value, held := line[key]; !held || value.Kind() != slog.KindFloat64 || value.Float64() < 0 {
				t.Errorf("rollback %d states %s %v (held %t), want the milliseconds from the moment the write was known", index+1, key, value, held)
			}
		}
	}
	flip := flippedLines[0]
	if intOf(flip, "attempt") != cancelled+1 || intOf(flip, "attempts_cancelled") != cancelled || intOf(flip, "held") != 0 {
		t.Errorf("the flip's line states attempt %s, attempts_cancelled %s and held %s; want %d, %d and 0",
			flip["attempt"], flip["attempts_cancelled"], flip["held"], cancelled+1, cancelled)
	}
	if since := intOf(flip, "since_first_attempt_ms"); since < 0 {
		t.Errorf("the flip's line states since_first_attempt_ms %v, want the milliseconds since the first attempt began", flip["since_first_attempt_ms"])
	}
	t.Logf("the flip's line: %v; the rollbacks: %v", flip, rolledBack)
}
