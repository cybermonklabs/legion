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
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// flip_yield_test.go holds the checks of the refresher's work that yields to a person's write
// (flip_yield.go): a rebuild's flip whose first transaction yields, a rebuild's batches (those of
// its walks of the day rows and of its figures walks, and its check runs) and a page's work after
// its settings rewrite.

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
// database holds otherwise: the moments rows were written and marks made (marked_at), the stamps
// folded from them, the time of a last value an unowned-p0 row takes from its write
// (WriteUnownedP0Day), and the rebuild a mark's staged figures are of (stagedMarksHeld counts
// those).
var (
	flippedTables = []string{"eval_days", "eval_day_members", "eval_days_serving", "eval_days_walks", "eval_figures_built", "eval_figure_cuts_stale"}
	stagedTables  = []string{"eval_range_figures", "eval_day_figures"}
	flipDrop      = []string{"updated_at", "marked_at", "oldest_updated_at", "rows_stamp", "last_at", "last_recorded_at", "staged_rebuild"}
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

// flipOutcome is what a flip left that ran with nothing in its way (flipOutcomeOf): the tables its
// first transaction writes (flippedTables), how many marks apply its staged figures, and the stored
// figures once every batch of the apply has committed (stagedTables), each but flipDrop's columns.
type flipOutcome struct {
	flipped  map[string]string
	applying int
	stored   map[string]string
}

// flipOutcomeOf reads the outcome of r's flip, which has flipped: the tables its first transaction
// wrote and how many marks apply its staged figures, then, once every batch of the apply has
// committed (applyAllStaged), the stored figures, which it checks are the fold of the rows that
// stand (expectTruth), what naming the flip.
func (r *refresherRig) flipOutcomeOf(t *testing.T, what string) flipOutcome {
	t.Helper()
	var outcome flipOutcome
	var err error
	if outcome.flipped, err = tablesText(t.Context(), r.database.Pool, flippedTables, flipDrop...); err != nil {
		t.Fatal(err)
	}
	outcome.applying = r.stagedMarksHeld(t)
	r.applyAllStaged(t, nil)
	if outcome.stored, err = tablesText(t.Context(), r.database.Pool, stagedTables, flipDrop...); err != nil {
		t.Fatal(err)
	}
	expectTruth(t, "once every batch of "+what+" committed", r.storedFigures(t), r.truthFigures(t))
	return outcome
}

// expectFlipOutcome checks that r's flip, which has flipped, what naming it, left want, the outcome
// of the flip of names (flipOutcomeOf): the same tables its first transaction writes, as many marks
// applying its staged figures, and, once every batch of the apply has committed (applyAllStaged),
// the same stored figures, the fold of the rows that stand (expectTruth).
func (r *refresherRig) expectFlipOutcome(t *testing.T, want flipOutcome, what, of string) {
	t.Helper()
	flipped, err := tablesText(t.Context(), r.database.Pool, flippedTables, flipDrop...)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range tablesDiffer(flipped, want.flipped) {
		t.Errorf("%s left otherwise than %s: %s", what, of, line)
	}
	if applying := r.stagedMarksHeld(t); applying != want.applying {
		t.Errorf("%s left %d marks applying its staged figures, and %s %d", what, applying, of, want.applying)
	}
	r.applyAllStaged(t, nil)
	stored, err := tablesText(t.Context(), r.database.Pool, stagedTables, flipDrop...)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range tablesDiffer(stored, want.stored) {
		t.Errorf("once every batch after %s committed, the stored figures differ from %s: %s", what, of, line)
	}
	expectTruth(t, "once every batch committed", r.storedFigures(t), r.truthFigures(t))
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
	want := once.flipOutcomeOf(t, "the flip that ran once")
	if want.applying == 0 {
		t.Fatal("the flip that ran once left no mark applying its staged figures, and the check needs some")
	}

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
			r.expectFlipOutcome(t, want, "the flip after the cancel at "+point.name, "the flip that ran once")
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

	intOf := func(line map[string]slog.Value, key string) int64 {
		if value, held := line[key]; held && value.Kind() == slog.KindInt64 {
			return value.Int64()
		}
		return -1
	}
	records := recorder.Records()
	begun, rolledBack, flippedLines := logLines(records, flipBegan), logLines(records, flipRolledBack), logLines(records, flipCommitted)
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

// rebuildTables is every table of a rebuild's record, staging and queue: what a check run a
// person's write rolled back leaves as it found it.
var rebuildTables = []string{
	"eval_rebuilds", "eval_rebuild_days", "eval_rebuild_members", "eval_rebuild_range_figures", "eval_rebuild_day_figures",
	"eval_rebuild_walks", "eval_rebuild_firsts", "eval_rebuild_reverify", "eval_rebuild_moved",
}

// The messages of the lines a flip's first transaction logs as it begins, as a person's write rolls
// it back and as it flips, and those a batch that yields to a person's write (watchedBatch: a batch
// of the rebuild or a day of a walk in the open) and a page log when they yield to one.
const (
	flipBegan       = "dispatch: the eval day-row refresher began a flip's first transaction"
	flipRolledBack  = "dispatch: the eval day-row refresher rolled back a flip's first transaction for a person's write"
	flipCommitted   = "dispatch: the eval day-row refresher flipped a rebuild"
	batchHeld       = "dispatch: the eval day-row refresher held a batch back for a person's write"
	batchRolledBack = "dispatch: the eval day-row refresher rolled back a batch for a person's write"
	pageRolledBack  = "dispatch: the eval day-row refresher rolled back a page for a person's write"
)

// arriveAfter marks the context of a statement once whose answer writeArrival brings its write in
// (TraceQueryEnd).
type arriveAfter struct{}

// writeArrival is a tracer (storetest.TracedStore) of a pass that brings a person's write in at one
// statement of it. Once arm has matched a statement (from the first, where arm is nil), at the
// first statement at matches, or, where after is set, once that statement has answered and before
// the work's next step, it calls before, where it is set, and signals a save of the delivery
// settings on writes, as the hub's handler does (PersonWrites.Note). Where the statement runs under
// a watch (watchOf), it then waits for the statement's context to end, the watch's cancel, so the
// cancel lands there, and counts it; guard ends that wait at the test binary's deadline, for a
// context no watch cancels, which it records (stuck). A statement no watch runs it under goes on at
// once, which it counts (unwatched): what the work does then shows that it watched nothing.
type writeArrival struct {
	writes  PersonWrites
	arm, at func(pgx.TraceQueryStartData) bool
	after   bool
	before  func()
	guard   context.Context

	mu                 sync.Mutex
	armed, arrived     bool
	cancels, unwatched int
	stuck              []string
}

func (a *writeArrival) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	a.mu.Lock()
	if a.arm != nil && !a.armed {
		a.armed = a.arm(data)
		a.mu.Unlock()
		return ctx
	}
	fire := !a.arrived && a.at(data)
	a.arrived = a.arrived || fire
	a.mu.Unlock()
	switch {
	case !fire:
		return ctx
	case a.after:
		return context.WithValue(ctx, arriveAfter{}, data.SQL)
	}
	a.arrive(ctx, data.SQL)
	return ctx
}

func (a *writeArrival) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if sql, ok := ctx.Value(arriveAfter{}).(string); ok {
		a.arrive(ctx, sql)
	}
}

// arrive brings the write in at the statement sql, whose context is ctx.
func (a *writeArrival) arrive(ctx context.Context, sql string) {
	if a.before != nil {
		a.before()
	}
	a.writes.Note(delivery.SettingsChannel)("")
	if watchOf(ctx) == nil {
		a.mu.Lock()
		a.unwatched++
		a.mu.Unlock()
		return
	}
	select {
	case <-ctx.Done():
		a.mu.Lock()
		a.cancels++
		a.mu.Unlock()
	case <-a.guard.Done():
		a.mu.Lock()
		a.stuck = append(a.stuck, sql)
		a.mu.Unlock()
	}
}

// fired reports whether the write has arrived.
func (a *writeArrival) fired() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.arrived
}

// counts is how many statements a watch cancelled once the write arrived and how many ran under no
// watch, and the statements whose context no watch cancelled.
func (a *writeArrival) counts() (int, int, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cancels, a.unwatched, slices.Clone(a.stuck)
}

// sqlHolds matches each statement whose text holds every one of parts.
func sqlHolds(parts ...string) func(pgx.TraceQueryStartData) bool {
	return func(data pgx.TraceQueryStartData) bool {
		for _, part := range parts {
			if !strings.Contains(data.SQL, part) {
				return false
			}
		}
		return true
	}
}

// nth matches the nth statement match matches, counted from 1. Its count is a tracer's, which calls
// it under its own lock.
func nth(n int, match func(pgx.TraceQueryStartData) bool) func(pgx.TraceQueryStartData) bool {
	seen := 0
	return func(data pgx.TraceQueryStartData) bool {
		if !match(data) {
			return false
		}
		seen++
		return seen == n
	}
}

// readsQueued matches a read of the building rebuild's queue of family (readQueued), with which the
// check runs of the day rows' families, or those of the figures, begin (verifyQueued).
func readsQueued(family string) func(pgx.TraceQueryStartData) bool {
	return func(data pgx.TraceQueryStartData) bool {
		if !strings.Contains(data.SQL, "from eval_rebuild_reverify where rebuild_id = $1 and family = any($2)") || len(data.Args) < 2 {
			return false
		}
		families, ok := data.Args[1].([]string)
		return ok && slices.Contains(families, family)
	}
}

// checkRunPoint is one step of a check run a person's write arrives at (writeArrival): once the
// pass has read the rebuild's queue of family, the first statement at matches, or, where after is
// set, the moment it has answered.
type checkRunPoint struct {
	name   string
	family string
	at     func(pgx.TraceQueryStartData) bool
	after  bool
}

// checkRunPoints is each step of a check run a person's write arrives at: of a run of the delivery
// walk's days (verifyDays, stageDays), its read of the stored rows it compares and a statement of
// its transaction; of a run of a project's end days (stageFigures), its read of the stored figures
// it compares, a statement of its transaction and, once its last statement has answered (its drop
// of the end days from the queue), its check before the commit.
func checkRunPoints() []checkRunPoint {
	return []checkRunPoint{
		{name: "the days' read of the stored rows", family: walkDelivery, at: sqlHolds("from eval_days", "writer = $2", "day = any($4::date[])")},
		{name: "the days' transaction", family: walkDelivery,
			at: sqlHolds("delete from eval_rebuild_days where rebuild_id = $1 and project_key = $2 and eval_id = any($3)")},
		{name: "the end days' read of the stored figures", family: walkFigures,
			at: sqlHolds("deploy_repo, fold_key, figures, oldest_updated_at from eval_range_figures")},
		{name: "the end days' transaction", family: walkFigures, at: sqlHolds("delete from eval_rebuild_range_figures where rebuild_id = $1 and project_key = $2")},
		{name: "the end days' check before the commit", family: walkFigures, after: true, at: func(data pgx.TraceQueryStartData) bool {
			return strings.Contains(data.SQL, "delete from eval_rebuild_reverify queued") && len(data.Args) > 1 && data.Args[1] == walkFigures
		}},
	}
}

// passOf makes one pass of the rig, as refreshIn does, whose pages read at most page rows of each
// feed, with batch, the walks' batch of the gap, nil for a pass that builds none of it (refresh),
// and answers what it wrote.
func (r *refresherRig) passOf(t *testing.T, page int, batch *gapBatch) refreshed {
	t.Helper()
	if _, err := r.horizon.Await(t.Context()); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}
	report, _, err := r.registry.refresh(t.Context(), RefresherDeps{Horizon: r.horizon, Build: r.build, Writes: r.writes},
		refresherSchedule{gap: RefresherGap, page: page, batch: r.batch, now: func() time.Time { return r.now }}, r.seeds, batch)
	if err != nil {
		t.Fatalf("the refresher's pass failed: %v", err)
	}
	return report
}

// logLines is the attributes of each of records whose message is message, in their order.
func logLines(records []slog.Record, message string) []map[string]slog.Value {
	var lines []map[string]slog.Value
	for _, record := range records {
		if record.Message != message {
			continue
		}
		values := map[string]slog.Value{}
		record.Attrs(func(attr slog.Attr) bool {
			values[attr.Key] = attr.Value.Resolve()
			return true
		})
		lines = append(lines, values)
	}
	return lines
}

// expectRollbackTimes checks that line, a rollback's (logRollback), states how long the work ran
// and each time of its rollback, each in milliseconds, none of them negative.
func expectRollbackTimes(t *testing.T, what string, line map[string]slog.Value) {
	t.Helper()
	for _, key := range []string{"ran_ms", "known_to_cancel_ms", "known_to_return_ms", "known_to_rollback_ms"} {
		if value, held := line[key]; !held || value.Kind() != slog.KindFloat64 || value.Float64() < 0 {
			t.Errorf("%s: the line states %s %v (held %t), want milliseconds, none negative", what, key, value, held)
		}
	}
}

// TestAPersonsWriteCancelsARebuildsCheckRunInFlight: over the settled, moved delivery history,
// walked two days a pass, a new build's rebuild whose queue a plain write of four days it had built
// fills (writeDuringRebuild) runs on to its check runs (verifyQueued), and a person's write arrives
// while one runs, a case for each step of a run (checkRunPoints): of a run of the delivery walk's
// days, its read of the stored rows and a statement of its transaction; of a run of a project's end
// days, its read of the stored figures, a statement of its transaction and its check before the
// commit. The write cancels the run: the pass ends yielded with work left and the rebuild building,
// and the rebuild's record, staging and queue (rebuildTables) hold what they held as the run was
// about to send that step. The passes after it run the run again, and the flip then lands with the
// result of the same rebuild that ran with no write, a rig of its own over the same history: the
// same day rows, members, serving records, walks, figures' marker and marks, as many marks applying
// the staged figures, and once every batch of the apply has committed (applyAllStaged), the same
// stored figures, the fold of the rows that stand (expectTruth). Red where a run does not watch the
// signal: the pass completes the run before it ends, which takes its days off the queue.
func TestAPersonsWriteCancelsARebuildsCheckRunInFlight(t *testing.T) {
	t.Parallel()
	once, deliveries := newSettingsRigByIssue(t, 2)
	once.writeDuringRebuild(t, deliveries)
	once.flipRelease(t, func(int) {})
	want := once.flipOutcomeOf(t, "the rebuild that ran with no write")

	for _, point := range checkRunPoints() {
		t.Run(point.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, deliveries := newSettingsRigByIssue(t, 2)
			r.writeDuringRebuild(t, deliveries)
			r.writes = NewPersonWrites()
			var before map[string]string
			var beforeErr error
			arrival := &writeArrival{writes: r.writes, arm: readsQueued(point.family), at: point.at, after: point.after, guard: testwait.Context(t),
				before: func() { before, beforeErr = tablesText(context.Background(), r.database.Pool, rebuildTables) }}
			r.registry = r.tracedStore(t, arrival)
			var report refreshed
			for passes := 1; !arrival.fired(); passes++ {
				if passes > 100 {
					t.Fatalf("100 passes of the rebuild reached no %s", point.name)
				}
				if r.count(t, rebuildsFlipped) != 0 {
					t.Fatalf("the rebuild flipped before a person's write reached %s", point.name)
				}
				report, _ = r.pass(t)
			}
			if beforeErr != nil || before == nil {
				t.Fatalf("read the rebuild's tables as the write arrived: %v", beforeErr)
			}
			after, err := tablesText(ctx, r.database.Pool, rebuildTables)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range tablesDiffer(after, before) {
				t.Errorf("the check run a person's write arrived in at %s ran on: %s", point.name, line)
			}
			if !report.yielded || !report.walksLeft || r.count(t, rebuildsBuilding) != 1 || r.count(t, rebuildsFlipped) != 0 {
				t.Errorf("the pass whose check run a person's write arrived in at %s left yielded %t, work left %t, %d rebuilds building and %d flipped; want true, true, 1 and 0",
					point.name, report.yielded, report.walksLeft, r.count(t, rebuildsBuilding), r.count(t, rebuildsFlipped))
			}
			if cancels, unwatched, stuck := arrival.counts(); cancels != 1 || unwatched != 0 || len(stuck) > 0 {
				t.Errorf("at %s a watch cancelled %d statements, %d ran under no watch and %q waited for a cancel no watch made; want 1, 0 and none",
					point.name, cancels, unwatched, stuck)
			}
			if t.Failed() {
				return
			}

			for passes := 1; r.count(t, rebuildsFlipped) == 0; passes++ {
				if passes > 100 {
					t.Fatal("100 passes after the cancel left the rebuild unflipped")
				}
				r.pass(t)
			}
			r.expectFlipOutcome(t, want, "the flip after the cancel at "+point.name, "the rebuild with no write")
		})
	}
}

// TestAPassesFirstCheckRunTakesAPersonsWriteThatWaits: over the same rebuild (writeDuringRebuild),
// a person's write arrives as the pass that first reaches the rebuild's check runs reads its queue
// (verifyQueued), before its first run, in a test's pass, where no wake is owed and so no rule of an
// owed wake stops a run (yields). The first run takes the write and begins nothing: the pass ends
// yielded with work left and the rebuild building, its record, staging and queue (rebuildTables) as
// they were, and the pass logs one line that it held a batch of the rebuild back, naming the batch a
// check run, the write's channel, the run's family and how long the write had waited, and none that
// it rolled a batch back. The next pass, with no write waiting, runs it. Red where a run takes no
// write before it begins: the run begins, its watch takes the write and rolls it back, which its
// line says. Not parallel: it reads the default logger's records.
func TestAPassesFirstCheckRunTakesAPersonsWriteThatWaits(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	r, deliveries := newSettingsRigByIssue(t, 2)
	r.writeDuringRebuild(t, deliveries)
	r.writes = NewPersonWrites()
	var before map[string]string
	var beforeErr error
	arrival := &writeArrival{writes: r.writes, at: readsQueued(walkDelivery), guard: testwait.Context(t),
		before: func() { before, beforeErr = tablesText(context.Background(), r.database.Pool, rebuildTables) }}
	r.registry = r.tracedStore(t, arrival)
	var report refreshed
	seen := 0
	for passes := 1; !arrival.fired(); passes++ {
		if passes > 100 {
			t.Fatal("100 passes of the rebuild reached none of its check runs")
		}
		seen = len(recorder.Records())
		report, _ = r.pass(t)
	}
	if beforeErr != nil || before == nil {
		t.Fatalf("read the rebuild's tables as the write arrived: %v", beforeErr)
	}
	records := recorder.Records()[seen:]
	held, rolledBack := logLines(records, batchHeld), logLines(records, batchRolledBack)
	if len(held) != 1 || len(rolledBack) != 0 {
		t.Fatalf("the pass whose first check run met a person's write waiting logged %d lines of a run held back and %d of a run rolled back; want 1 and 0",
			len(held), len(rolledBack))
	}
	line := held[0]
	if line["batch"].String() != batchCheck || line["channel"].String() != delivery.SettingsChannel || line["check_family"].String() != walkDelivery {
		t.Errorf("the line of the run held back names the batch %q, the channel %q and the run's family %q; want %q, %q and %q",
			line["batch"], line["channel"], line["check_family"], batchCheck, delivery.SettingsChannel, walkDelivery)
	}
	if known, ok := line["known_ms"]; !ok || known.Kind() != slog.KindFloat64 || known.Float64() < 0 {
		t.Errorf("the line of the run held back states known_ms %v (held %t), want how long the write had waited", known, ok)
	}
	if !report.yielded || !report.walksLeft || r.count(t, rebuildsBuilding) != 1 {
		t.Errorf("the pass that held its first check run back left yielded %t, work left %t and %d rebuilds building; want true, true and 1",
			report.yielded, report.walksLeft, r.count(t, rebuildsBuilding))
	}
	after, err := tablesText(t.Context(), r.database.Pool, rebuildTables)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range tablesDiffer(after, before) {
		t.Errorf("the pass that held its first check run back moved the rebuild: %s", line)
	}
	queued := r.queue(t)
	r.pass(t)
	left, ran := r.queue(t), 0
	for line := range queued {
		if !left[line] {
			ran++
		}
	}
	if ran == 0 {
		t.Errorf("the pass after the one held back took none of the %d queued days off the queue", len(queued))
	}
	t.Logf("the line of the run held back: %v", line)
}

// TestACancelledCheckRunLeavesItsDaysInThePassesBatch: over the same rebuild
// (writeDuringRebuild), a person's write cancels the pass's first check run, of the delivery walk's
// first days (verifyDays), at a statement of its transaction. The pass, made with a batch of the
// test's own as the loop makes it, spends none of that batch on the rebuild's delivery walk, and the
// next pass, which the loop gives the same batch (runRefresher keeps a yielded pass's batch), takes
// the first half of the run's days off the queue and leaves the rest, the next run of its scope
// half the one cancelled (gapBatch.sizes): the delivery walk's first queued day of the run's two.
// Red where a run's days are spent before it runs: the cancelled run spent the walk's batch, and
// the next pass leaves its days queued; and red with no shrink: the next pass takes both off.
func TestACancelledCheckRunLeavesItsDaysInThePassesBatch(t *testing.T) {
	t.Parallel()
	r, deliveries := newSettingsRigByIssue(t, 2)
	r.writeDuringRebuild(t, deliveries)
	r.writes = NewPersonWrites()
	arrival := &writeArrival{writes: r.writes, arm: readsQueued(walkDelivery), guard: testwait.Context(t),
		at: sqlHolds("delete from eval_rebuild_days where rebuild_id = $1 and project_key = $2 and eval_id = any($3)")}
	r.registry = r.tracedStore(t, arrival)
	var batch *gapBatch
	var queued map[string]bool
	var report refreshed
	for passes := 1; !arrival.fired(); passes++ {
		if passes > 100 {
			t.Fatal("100 passes of the rebuild reached no check run of the delivery walk")
		}
		batch, queued = &gapBatch{}, r.queue(t)
		report = r.passOf(t, refresherPage, batch)
	}
	if cancels, _, _ := arrival.counts(); cancels != 1 || !report.yielded {
		t.Fatalf("the pass whose check run a person's write arrived in cancelled %d statements and left yielded %t; want 1 and true", cancels, report.yielded)
	}
	var days []string
	for line := range queued {
		if fields := strings.Fields(line); fields[0] == walkDelivery && !slices.Contains(days, fields[2]) {
			days = append(days, fields[2])
		}
	}
	slices.Sort(days)
	if len(days) <= r.batch {
		t.Fatalf("the delivery walk's queue holds the days %v, and the check needs more than a batch of %d", days, r.batch)
	}
	run, half := days[:r.batch], max(r.batch/2, 1)
	if built := batch.built[rebuildBatchKey(walkKey{family: walkDelivery})]; built != 0 {
		t.Errorf("the pass whose check run a person's write rolled back spent %d days of its batch on the rebuild's delivery walk, and the run built none", built)
	}
	r.passOf(t, refresherPage, batch)
	left := r.queue(t)
	for line := range queued {
		fields := strings.Fields(line)
		if fields[0] != walkDelivery {
			continue
		}
		at := slices.Index(run, fields[2])
		switch {
		case at < 0:
		case at < half && left[line]:
			t.Errorf("the pass after the cancel, with the cancelled pass's batch, left %q queued, a day of the first half of the run the cancel rolled back", line)
		case at >= half && !left[line]:
			t.Errorf("the pass after the cancel, with the cancelled pass's batch, took %q off the queue, a day of the second half of the run the cancel rolled back, which the next run of its scope, half the one cancelled, leaves queued", line)
		}
	}
}

// readsRebuildFirsts matches a read of the first input days the building rebuild's walks of family
// found (rebuildFirsts), with which each batch of a rebuild's walk of the family begins
// (beginBatch, loadWalkFirsts).
func readsRebuildFirsts(family string) func(pgx.TraceQueryStartData) bool {
	return func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "from eval_rebuild_firsts where rebuild_id = $1 and family = $2") && len(data.Args) > 1 && data.Args[1] == family
	}
}

// nextText is a walk's first day not built, as a date, or "none" for a walk to begin.
func nextText(next *time.Time) string {
	if next == nil {
		return "none"
	}
	return next.Format(time.DateOnly)
}

// movedRebuildOutcome is the outcome of the flip (flipOutcomeOf) of a new build's rebuild over the
// settled, moved delivery history walked two days a pass (corruptDays), with no person's write in
// its way: what the same rebuild lands as once a write rolled one of its batches back.
func movedRebuildOutcome(t *testing.T) flipOutcome {
	t.Helper()
	r, deliveries := newSettingsRigByIssue(t, 2)
	r.corruptDays(t, deliveries.Project)
	r.release("release-build")
	r.flipRelease(t, func(int) {})
	return r.flipOutcomeOf(t, "the rebuild that ran with no write")
}

// rebuildBatchPoint is one step of a batch of a rebuild's walk a person's write arrives at
// (writeArrival): once arm has matched a statement, the first statement at matches, or, where
// after is set, the moment it has answered. statement is the step the line of the rollback names
// (writeWatch.sending).
type rebuildBatchPoint struct {
	name, statement string
	arm, at         func(pgx.TraceQueryStartData) bool
	after           bool
}

// expectBatchRolledBack runs, over the settled, moved delivery history walked two days a pass
// (corruptDays), a new build's rebuild, each pass with a batch of the gap of its own (gapBatch),
// until a person's write arrives in a batch of kind of its walk key at point, and checks that the
// write rolled the batch back: the pass ends yielded with work left and the rebuild building, a
// watch cancelled the statement the write arrived at, the rebuild's record, staging and queue
// (rebuildTables) hold what they held as the write arrived, the walk stands where it stood as the
// pass began, the pass spent none of its batch on the walk, and the pass logs one line of the
// rollback, naming the batch's kind, family, walk and days, the write's channel and project, the
// step and the times of the rollback (logRollback). The next pass, given the same batch, as the
// loop gives the pass after a yielded one (runRefresher), builds the first half of the batch again,
// the next batch of its scope half the one cancelled (gapBatch.sizes): the walk moves past where it
// stood, half the batch's days spent. The passes after it flip the rebuild, which lands as want,
// the outcome of the same rebuild that ran with no write (movedRebuildOutcome).
func expectBatchRolledBack(t *testing.T, recorder *logtest.Recorder, kind string, key walkKey, point rebuildBatchPoint, want flipOutcome) {
	t.Helper()
	r, deliveries := newSettingsRigByIssue(t, 2)
	r.corruptDays(t, deliveries.Project)
	r.release("release-build")
	r.writes = NewPersonWrites()
	var before map[string]string
	var beforeErr error
	arrival := &writeArrival{writes: r.writes, arm: point.arm, at: point.at, after: point.after, guard: testwait.Context(t),
		before: func() { before, beforeErr = tablesText(context.Background(), r.database.Pool, rebuildTables) }}
	r.registry = r.tracedStore(t, arrival)
	var batch *gapBatch
	var stood *time.Time
	var report refreshed
	seen := 0
	for passes := 1; !arrival.fired(); passes++ {
		if passes > 100 {
			t.Fatalf("100 passes of the rebuild reached no %s", point.name)
		}
		if r.count(t, rebuildsFlipped) != 0 {
			t.Fatalf("the rebuild flipped before a person's write reached %s", point.name)
		}
		batch, seen = &gapBatch{}, len(recorder.Records())
		stood, _ = r.rebuildNext(t, key.family, key.project)
		report = r.passOf(t, refresherPage, batch)
	}
	if beforeErr != nil || before == nil {
		t.Fatalf("read the rebuild's tables as the write arrived: %v", beforeErr)
	}
	after, err := tablesText(t.Context(), r.database.Pool, rebuildTables)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range tablesDiffer(after, before) {
		t.Errorf("the batch a person's write arrived in at %s ran on: %s", point.name, line)
	}
	if !report.yielded || !report.walksLeft || r.count(t, rebuildsBuilding) != 1 || r.count(t, rebuildsFlipped) != 0 {
		t.Errorf("the pass whose batch a person's write arrived in at %s left yielded %t, work left %t, %d rebuilds building and %d flipped; want true, true, 1 and 0",
			point.name, report.yielded, report.walksLeft, r.count(t, rebuildsBuilding), r.count(t, rebuildsFlipped))
	}
	if cancels, unwatched, stuck := arrival.counts(); cancels != 1 || unwatched != 0 || len(stuck) > 0 {
		t.Errorf("at %s a watch cancelled %d statements, %d ran under no watch and %q waited for a cancel no watch made; want 1, 0 and none",
			point.name, cancels, unwatched, stuck)
	}
	if at, _ := r.rebuildNext(t, key.family, key.project); !sameMoment(at, stood) {
		t.Errorf("the batch rolled back at %s left its walk at %s, and it stood at %s", point.name, nextText(at), nextText(stood))
	}
	spent := rebuildBatchKey(key)
	if built := batch.built[spent]; built != 0 {
		t.Errorf("the pass whose batch a person's write rolled back at %s spent %d days of its batch on the walk, and the batch built none", point.name, built)
	}
	lines := logLines(recorder.Records()[seen:], batchRolledBack)
	if len(lines) != 1 {
		t.Fatalf("the pass logged %d lines of a rebuild's batch rolled back, want 1", len(lines))
	}
	line := lines[0]
	if line["batch"].String() != kind || line["check_family"].String() != key.family || line["check_walk"].String() != key.project ||
		line["check_days"].Kind() != slog.KindInt64 || line["check_days"].Int64() != int64(r.batch) || line["channel"].String() != delivery.SettingsChannel ||
		line["project"].String() != "" || line["statement"].String() != point.statement {
		t.Errorf("the rollback's line names the batch %q of family %q, walk %q and days %v, the channel %q, project %q and statement %q; want %q, %q, %q, %d, %q, none and %q",
			line["batch"], line["check_family"], line["check_walk"], line["check_days"], line["channel"], line["project"], line["statement"],
			kind, key.family, key.project, r.batch, delivery.SettingsChannel, point.statement)
	}
	expectRollbackTimes(t, "the batch's rollback", line)
	if t.Failed() {
		return
	}

	r.passOf(t, refresherPage, batch)
	half := max(r.batch/2, 1)
	if next, _ := r.rebuildNext(t, key.family, key.project); next == nil || stood != nil && !next.After(*stood) || batch.built[spent] != half {
		t.Errorf("the pass after the cancel at %s, with the cancelled pass's batch, left the walk at %s, from %s, and spent %d days of the batch on it; want past it, and %d, half the batch of %d the cancel rolled back",
			point.name, nextText(next), nextText(stood), batch.built[spent], half, r.batch)
	}
	for passes := 1; r.count(t, rebuildsFlipped) == 0; passes++ {
		if passes > 100 {
			t.Fatal("100 passes after the cancel left the rebuild unflipped")
		}
		r.pass(t)
	}
	r.expectFlipOutcome(t, want, "the flip after the cancel at "+point.name, "the rebuild with no write")
	t.Logf("the rollback's line: %v", line)
}

// TestAPersonsWriteCancelsABatchOfARebuildsWalkInFlight: over the settled, moved delivery history,
// walked two days a pass, a new build's rebuild runs its delivery walk, and a person's write
// arrives in its second batch, a case for each step: a day's read of its pull requests, among the
// batch's day builds, and a statement of the transaction that stages the batch with the walk's
// progress. The write cancels the batch, which rolls back whole: the walk, its first input days
// and the staging stand as they stood, the pass spends none of its batch on the walk, and one line
// logs the rollback; the pass after it builds the first half of the batch again, and the flip lands
// with the result of the same rebuild that ran with no write (expectBatchRolledBack). Red where the
// batch runs under no watch: it stages its days and moves the walk before the pass ends. Not
// parallel: it reads the default logger's records.
func TestAPersonsWriteCancelsABatchOfARebuildsWalkInFlight(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	want := movedRebuildOutcome(t)
	for _, point := range []rebuildBatchPoint{
		{name: "a day's read of its pull requests", statement: "its day builds", arm: nth(2, readsRebuildFirsts(walkDelivery)),
			at: sqlHolds("from delivery_pull_requests", "merged_at >= d.from_at")},
		{name: "the batch's transaction", statement: "its staged rows' transaction", arm: nth(2, readsRebuildFirsts(walkDelivery)),
			at: sqlHolds("delete from eval_rebuild_days where rebuild_id = $1 and ($2 = '' or project_key = $2)")},
	} {
		t.Run(point.name, func(t *testing.T) {
			expectBatchRolledBack(t, recorder, batchWalk, walkKey{family: walkDelivery}, point, want)
		})
	}
}

// TestAPersonsWriteCancelsABatchOfARebuildsFiguresWalkInFlight: over the settled, moved delivery
// history, walked two days a pass, a new build's rebuild, its walks of the day rows done, folds the
// main project's figures, and a person's write arrives in the first batch of that figures walk, a
// case for each step: the batch's read of the stored figures it compares, a statement of the
// transaction that stages the figures with the walk's progress, and, once that transaction's last
// statement has answered, its check before the commit. The write cancels the batch, which rolls
// back whole: the walk is still to begin, the staging stands as it stood, the pass spends none of
// its batch on the walk, and one line logs the rollback; the pass after it builds the first half
// of the batch again, and the flip lands with the result of the same rebuild that ran with no
// write (expectBatchRolledBack). Red where the batch runs under no watch: it stages its figures
// and moves the walk before the pass ends. Not parallel: it reads the default logger's records.
func TestAPersonsWriteCancelsABatchOfARebuildsFiguresWalkInFlight(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	want := movedRebuildOutcome(t)
	project := deliveryseed.DefaultProject
	// The read of the first end day of the main project's figures walk, which begins its walk's
	// first batch (foldRebuild), and the statement of the batch's transaction that records the
	// walk's progress, its last.
	begins := func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "join eval_rebuild_days s on s.project_key = o.owner") && len(data.Args) > 0 && data.Args[0] == project
	}
	progress := func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "update eval_rebuild_walks set next_day = $4 where rebuild_id = $1 and family = $2 and project_key = $3") &&
			len(data.Args) > 2 && data.Args[1] == walkFigures && data.Args[2] == project
	}
	for _, point := range []rebuildBatchPoint{
		{name: "the batch's read of the stored figures", statement: "its reads", arm: begins,
			at: sqlHolds("deploy_repo, fold_key, figures, oldest_updated_at from eval_range_figures")},
		{name: "the batch's transaction", statement: "its staged figures' transaction", arm: begins,
			at: sqlHolds("delete from eval_rebuild_range_figures where rebuild_id = $1 and project_key = $2")},
		{name: "the batch's check before the commit", statement: "its staged figures' transaction", arm: begins, at: progress, after: true},
	} {
		t.Run(point.name, func(t *testing.T) {
			expectBatchRolledBack(t, recorder, batchFigures, walkKey{family: walkFigures, project: project}, point, want)
		})
	}
}

// TestAPassesFirstWalkBatchTakesAPersonsWriteThatWaits: over the settled delivery and Legion
// histories (seedHistories), a release's rebuild walks each family two days a pass, and a person's
// write arrives once the second pass has touched the rebuild (touchRebuild), its delivery walk and
// LEGION's Legion walk each with days left, in a test's pass, where no wake is owed and the walks
// in the open have nothing to build, so no rule of an owed wake stops a batch (yields). The pass's
// first batch, of the rebuild's delivery walk, takes the write and begins nothing, and no batch of
// the rebuild begins after it: the pass ends yielded with work left, the rebuild building and no day
// built, its record, staging and queue (rebuildTables) as they were, and it logs one line that it
// held the batch back, naming the batch, its family, walk and days, the write's channel and how
// long the write had waited, and none that it rolled a batch back. The next pass, with no write
// waiting, builds the batch. Red where a batch of the rebuild's walk takes no write and runs under
// no watch, the yields rule alone: it builds its batch, and the pass logs no line that it held one.
// Red where a pass that held a batch back goes on with its walks: the Legion walk's batch, which
// finds no write waiting, builds its days. Not parallel: it reads the default logger's records.
func TestAPassesFirstWalkBatchTakesAPersonsWriteThatWaits(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	r := newRefresherRig(t)
	_, legion := r.seedHistories(t)
	r.settle(t)
	r.batch = 2
	r.release("release-build")
	r.writes = NewPersonWrites()
	// The rebuild's delivery walk and LEGION's Legion walk, and where each stood as the write arrived.
	walks := []walkKey{{family: walkDelivery}, {family: walkLegion, project: legion.Project}}
	stood := make([]*time.Time, len(walks))
	var before map[string]string
	var beforeErr error
	arrival := &writeArrival{writes: r.writes, at: nth(2, sqlHolds("update eval_rebuilds set updated_at = now() where id = $1")), after: true,
		guard: testwait.Context(t),
		before: func() {
			before, beforeErr = tablesText(context.Background(), r.database.Pool, rebuildTables)
			for i, walk := range walks {
				stood[i], _ = r.rebuildNext(t, walk.family, walk.project)
			}
		}}
	r.registry = r.tracedStore(t, arrival)
	var report refreshed
	seen := 0
	for passes := 1; !arrival.fired(); passes++ {
		if passes > 100 {
			t.Fatal("100 passes of the release touched its rebuild less than twice")
		}
		seen = len(recorder.Records())
		report, _ = r.pass(t)
	}
	if beforeErr != nil || before == nil {
		t.Fatalf("read the rebuild's tables as the write arrived: %v", beforeErr)
	}
	for i, walk := range walks {
		if stood[i] == nil || stood[i].After(refresherToday) {
			t.Fatalf("as the write arrived the rebuild's %s walk of %q stood at %s, and the check needs it with days left", walk.family, walk.project, nextText(stood[i]))
		}
	}
	records := recorder.Records()[seen:]
	held, rolledBack := logLines(records, batchHeld), logLines(records, batchRolledBack)
	if len(held) != 1 || len(rolledBack) != 0 {
		t.Fatalf("the pass whose first batch met a person's write waiting logged %d lines of a batch held back and %d of a batch rolled back; want 1 and 0",
			len(held), len(rolledBack))
	}
	line := held[0]
	if line["batch"].String() != batchWalk || line["check_family"].String() != walkDelivery || line["check_walk"].String() != "" ||
		line["check_days"].Kind() != slog.KindInt64 || line["check_days"].Int64() != int64(r.batch) || line["channel"].String() != delivery.SettingsChannel {
		t.Errorf("the line of the batch held back names the batch %q of family %q, walk %q and days %v, and the channel %q; want %q, %q, none, %d and %q",
			line["batch"], line["check_family"], line["check_walk"], line["check_days"], line["channel"], batchWalk, walkDelivery, r.batch, delivery.SettingsChannel)
	}
	if known, ok := line["known_ms"]; !ok || known.Kind() != slog.KindFloat64 || known.Float64() < 0 {
		t.Errorf("the line of the batch held back states known_ms %v (held %t), want how long the write had waited", known, ok)
	}
	if cancels, unwatched, _ := arrival.counts(); cancels != 0 || unwatched != 1 {
		t.Errorf("the write arrived at %d statements a watch cancelled and %d no watch ran; want 0 and 1, the rebuild's touch", cancels, unwatched)
	}
	if !report.yielded || !report.walksLeft || r.count(t, rebuildsBuilding) != 1 || len(report.days) != 0 {
		t.Errorf("the pass that held its first batch back left yielded %t, work left %t and %d rebuilds building, and built the days %v; want true, true, 1 and none",
			report.yielded, report.walksLeft, r.count(t, rebuildsBuilding), report.sorted())
	}
	after, err := tablesText(t.Context(), r.database.Pool, rebuildTables)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range tablesDiffer(after, before) {
		t.Errorf("the pass that held its first batch back moved the rebuild: %s", line)
	}
	r.pass(t)
	if next, _ := r.rebuildNext(t, walkDelivery, ""); next == nil || !next.After(*stood[0]) {
		t.Errorf("the pass after the one held back left the rebuild's delivery walk at %s, where it stood at %s", nextText(next), nextText(stood[0]))
	}
	t.Logf("the line of the batch held back: %v", line)
}

// pageBacklog logs, behind the changes r has drained, a backlog of three changes that name no day,
// which a pass whose pages read one change each reads a page a change, and answers the last.
func (r *refresherRig) pageBacklog(t *testing.T) int64 {
	t.Helper()
	if _, err := delivery.DrainPending(t.Context(), r.database.Pool); err != nil {
		t.Fatalf("drain the change log's outbox: %v", err)
	}
	for n := range 3 {
		r.exec(t, "log a change of the backlog", `insert into delivery_changes (kind, repo, ref) values ('session_group', null, $1)`, fmt.Sprintf("backlog-%d", n))
	}
	return r.latestSeq(t)
}

// expectBuiltAsWalk checks that r's delivery and CI rows stand built under settings, and that its
// day rows and members are values and members, those a whole walk under them writes.
func (r *refresherRig) expectBuiltAsWalk(t *testing.T, what string, settings delivery.DeliverySettings, values map[string]DayRow, members map[string]string) {
	t.Helper()
	built, _, err := builtUnderIn(t.Context(), r.database.Pool)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if built == nil || !sameBuiltSettings(*built, settings) {
		t.Errorf("%s: the rows stand built under %+v, want %+v", what, built, settings)
	}
	if differ := sameValues(r.valuesOf(t, deliveryCut), values, rowFacts); len(differ) > 0 {
		t.Errorf("%s: the day rows differ from those a whole walk under the settings writes, first ones:\n\t%s", what, strings.Join(differ, "\n\t"))
	}
	if differ := sameValues(r.memberLines(t), members, func(at string) string { return at }); len(differ) > 0 {
		t.Errorf("%s: the members differ from those a whole walk under the settings writes, first ones:\n\t%s", what, strings.Join(differ, "\n\t"))
	}
}

// savedGate is the delivery settings of the settings rig's history (newSettingsHistory) with the
// staging gate named as a job every run holds, a save that moves evals, and the day rows and
// members a whole walk under it writes.
func savedGate(t *testing.T) (delivery.DeliverySettings, map[string]DayRow, map[string]string) {
	t.Helper()
	walk, deliveries := newSettingsHistory(t, walkBatch)
	saved := deliveries.Settings
	saved.StagingE2EJobName = new("build / image")
	if slugs, _ := settingsMoves(deliveries.Settings, saved); len(slugs) == 0 {
		t.Fatal("naming the staging gate as a job every run holds moves no eval, and the check needs a save that moves one")
	}
	walk.putSettings(t, saved, alice)
	walk.settle(t)
	return saved, walk.valuesOf(t, deliveryCut), walk.memberLines(t)
}

// TestAPersonsWriteCancelsThePageInFlight: over a settled history, a pass whose pages read one
// change each reads a backlog of changes that name no day, and once its first page has committed, a
// save of the delivery settings commits and its notification arrives while the second page's work
// after its settings rewrite runs, a case for each of its steps: the page's read of the projects'
// default repositories (syncDefaults), its commit's write of the cursors, and, once that, its last
// statement, has answered, its check before the commit. The write cancels the page: the change
// cursor stays where the first page left it, the pass ends yielded, and it logs one line of the
// rollback, naming the page, the cursor it read from, the write's channel and project, the step and
// how long it ran, the cancel and the rollback took. The next pass's first page reads the settings
// at the pass's start, rewrites the rows under them and reads the held page's change again: once
// it has run, the rows stand built under the saved settings, and the delivery and CI rows and the
// members are those a whole walk under them writes. Red where the page does not watch the signal:
// its commit moves the cursor past the change. Not parallel: it reads the default logger's
// records.
func TestAPersonsWriteCancelsThePageInFlight(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	saved, values, members := savedGate(t)
	cursors := sqlHolds("insert into eval_days_cursor (name, position, at, updated_at)", "unnest(")
	for _, point := range []struct {
		name, statement string
		at              func(pgx.TraceQueryStartData) bool
		after           bool
	}{
		{name: "the default repositories' read", statement: "the default repositories", at: sqlHolds("select 'live', key, default_repo from projects")},
		{name: "the commit's cursors", statement: "the page's commit", at: cursors},
		{name: "the check before the commit", statement: "the page's commit", at: cursors, after: true},
	} {
		t.Run(point.name, func(t *testing.T) {
			r, _ := newSettingsRig(t, walkBatch)
			last := r.pageBacklog(t)
			r.writes = NewPersonWrites()
			held := -1
			arrival := &writeArrival{writes: r.writes, at: nth(2, point.at), after: point.after, guard: testwait.Context(t), before: func() {
				held = r.changesCursor(t)
				r.putSettings(t, saved, alice)
			}}
			r.registry = r.tracedStore(t, arrival)
			seen := len(recorder.Records())
			report := r.passOf(t, 1, nil)
			if !arrival.fired() {
				t.Fatalf("the pass's second page reached no %s", point.name)
			}
			if at := r.changesCursor(t); at != held || !report.yielded || int64(held) >= last {
				t.Errorf("the pass whose page a person's write arrived in at %s left the change cursor at %d and yielded %t; want it where the held page read from, %d, before the backlog's last change %d, and true",
					point.name, at, report.yielded, held, last)
			}
			if cancels, unwatched, stuck := arrival.counts(); cancels != 1 || unwatched != 0 || len(stuck) > 0 {
				t.Errorf("at %s a watch cancelled %d statements, %d ran under no watch and %q waited for a cancel no watch made; want 1, 0 and none",
					point.name, cancels, unwatched, stuck)
			}
			lines := logLines(recorder.Records()[seen:], pageRolledBack)
			if len(lines) != 1 {
				t.Fatalf("the pass logged %d lines of a page rolled back, want 1", len(lines))
			}
			line := lines[0]
			if line["page"].Kind() != slog.KindInt64 || line["page"].Int64() != 2 || line["change_cursor"].Kind() != slog.KindInt64 ||
				line["change_cursor"].Int64() != int64(held) || line["channel"].String() != delivery.SettingsChannel ||
				line["project"].String() != "" || line["statement"].String() != point.statement {
				t.Errorf("the rollback's line names page %v, change_cursor %v, channel %q, project %q and statement %q; want 2, %d, %q, none and %q",
					line["page"], line["change_cursor"], line["channel"], line["project"], line["statement"], held, delivery.SettingsChannel, point.statement)
			}
			expectRollbackTimes(t, "the page's rollback", line)
			if t.Failed() {
				return
			}
			r.pass(t)
			if at := r.changesCursor(t); int64(at) < last {
				t.Errorf("the pass after the cancel left the change cursor at %d, before the backlog's last change %d", at, last)
			}
			r.expectBuiltAsWalk(t, "once the pass after the cancel ran", saved, values, members)
			t.Logf("the rollback's line: %v", line)
		})
	}
}

// TestAPageIsNotCancelledByTheWriteItServes: over a settled history, a pass whose pages read one
// change each reads a backlog of changes that name no day, and a save of the delivery settings
// commits and its notification arrives once a page has read its changes and before it reads the
// settings, a case for the pass's first page, whose settings load read before the save, and one
// for its second. The page takes the write, reads the settings, rewrites the rows under them and
// commits: no page of the pass is cancelled, and once it has run, the rows stand built under the
// saved settings, the delivery and CI rows and the members those a whole walk under them writes,
// and the change cursor past the backlog. Red where a page takes no write before it reads the
// settings: its watch takes the write it serves, and cancels it.
func TestAPageIsNotCancelledByTheWriteItServes(t *testing.T) {
	t.Parallel()
	saved, values, members := savedGate(t)
	changes := sqlHolds("from delivery_changes", "where seq > $1")
	for _, page := range []struct {
		name string
		nth  int
	}{{"the pass's first page", 1}, {"its second page", 2}} {
		t.Run(page.name, func(t *testing.T) {
			t.Parallel()
			r, _ := newSettingsRig(t, walkBatch)
			last := r.pageBacklog(t)
			r.writes = NewPersonWrites()
			arrival := &writeArrival{writes: r.writes, at: nth(page.nth, changes), after: true, guard: testwait.Context(t),
				before: func() { r.putSettings(t, saved, alice) }}
			r.registry = r.tracedStore(t, arrival)
			report := r.passOf(t, 1, nil)
			if !arrival.fired() {
				t.Fatalf("no read of %s's changes", page.name)
			}
			if report.yielded {
				t.Errorf("a person's write that arrived before %s read the settings cancelled the pass", page.name)
			}
			if at := r.changesCursor(t); int64(at) < last {
				t.Errorf("the pass left the change cursor at %d, before the backlog's last change %d", at, last)
			}
			r.expectBuiltAsWalk(t, "once the pass ran", saved, values, members)
		})
	}
}

// TestASettingsRewriteIsNeverCancelledByAPersonsWrite: over a settled history, a save of the
// delivery settings that moves evals commits, and as the rewrite of the pass's first page records
// the settings in its transaction, a second save, back to the settings the rows were walked under,
// commits and its notification arrives. The rewrite runs under no watch and commits: once the pass
// has run, the rows stand built under the first save. The page's work after it then yields to the
// second save: the pass ends yielded. The next pass rewrites the rows under the settings saved
// back: they stand built under them, and the delivery and CI rows and the members are those the
// history's walk wrote. Red where the page's watch covers its settings rewrite: the write rolls the
// rewrite back, and the rows still stand built under the settings before the first save.
func TestASettingsRewriteIsNeverCancelledByAPersonsWrite(t *testing.T) {
	t.Parallel()
	r, deliveries := newSettingsRig(t, walkBatch)
	original := deliveries.Settings
	values, members := r.valuesOf(t, deliveryCut), r.memberLines(t)
	saved := original
	saved.StagingE2EJobName = new("build / image")
	if slugs, _ := settingsMoves(original, saved); len(slugs) == 0 {
		t.Fatal("naming the staging gate as a job every run holds moves no eval, and the check needs a save that moves one")
	}
	r.putSettings(t, saved, alice)
	r.writes = NewPersonWrites()
	arrival := &writeArrival{writes: r.writes, at: sqlHolds("insert into eval_days_settings"), guard: testwait.Context(t),
		before: func() { r.putSettings(t, original, alice) }}
	r.registry = r.tracedStore(t, arrival)
	report := r.passOf(t, refresherPage, nil)
	if !arrival.fired() {
		t.Fatal("the pass's rewrite recorded no settings")
	}
	built, _, err := builtUnderIn(t.Context(), r.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if built == nil || !sameBuiltSettings(*built, saved) {
		t.Errorf("the rows stand built under %+v once a person's write arrived during the rewrite of a save, want the save's %+v", built, saved)
	}
	if cancels, unwatched, _ := arrival.counts(); cancels != 0 || unwatched != 1 || !report.yielded {
		t.Errorf("the rewrite's record of the settings ran under %d watches that cancelled it and %d contexts no watch runs, and the pass left yielded %t; want 0, 1 and true",
			cancels, unwatched, report.yielded)
	}
	r.pass(t)
	r.expectBuiltAsWalk(t, "once the pass after the second save ran", original, values, members)
	expectTruth(t, "once the pass after the second save ran", r.storedFigures(t), r.truthFigures(t))
}
