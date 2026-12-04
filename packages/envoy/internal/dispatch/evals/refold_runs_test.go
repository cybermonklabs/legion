package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// refold_runs_test.go holds the checks of a rebuild's refold runs (verifyQueued): the end days a
// `refold` record queued (queueRefolds), of its eval alone (recordDefinitionRefold) or of every
// eval of its project (recordMovedRefolds), each folded in runs of up to the pass's batch of end
// days, with no time budget and none of them of the gap's batch, each run under the watch of a
// person's write (rebuildBatch), which stops a run's fold of a cut before its next eval
// (stageFigures) and an eval's fold before its next end day (figureGroup.foldEnds), at most one gap
// of them a pass (refresh.gap).

// refoldRunsBatch is the batch of the schedule the checks of the refold runs' size and bound give a
// pass: small, so the end days of one record are more than one run.
const refoldRunsBatch = 2

// longLatencyDays is how many days before today holdRefoldRebuild logs a reading of review-latency
// for TestARefoldRunFoldsAWholeBatchOfEndDaysWhateverTheBudget: more than walkBatch, so its record
// queues more end days than one run of the server's batch folds.
const longLatencyDays = 40

// holdRefoldRebuild seeds EVAL's Legion history and its logged review-latency (seedLegionEval,
// seedLoggedQuantile), and, where back is not zero, a reading of review-latency back days before
// today, settles them, puts every stored figure of EVAL under another fold key (foldOtherwise), so a
// release's rebuild stages every one, and makes the passes of that release, build, until the first
// that reaches its flip, which it holds back (holdBeforeFlip): the rebuild has built, folded and
// checked every day and end day, and stands building with its queue empty. It answers the rebuild.
func (r *refresherRig) holdRefoldRebuild(t *testing.T, build string, back int) int64 {
	t.Helper()
	r.seedLegionEval(t)
	r.seedLoggedQuantile(t)
	if back > 0 {
		reading := row(t, map[string]any{"series": "minutes", "row_kind": "review", "row_key": "long-ago", "value": 25.0,
			"measured_at": refresherToday.AddDate(0, 0, -back).Add(9 * time.Hour)})
		if _, err := r.registry.WriteReadings(t.Context(), Batch{Project: r.project, Slug: "review-latency", Rows: []json.RawMessage{reading}, Caller: alice, BuiltBy: r.build}); err != nil {
			t.Fatalf("log review-latency's reading of %d days before today: %v", back, err)
		}
	}
	r.settle(t)
	r.foldOtherwise(t, r.project)
	r.release(build)
	r.holdBeforeFlip(t)
	var rb int64
	if err := r.database.Pool.QueryRow(t.Context(), `select id from eval_rebuilds where state = 'building'`).Scan(&rb); err != nil {
		t.Fatalf("read the rebuild that is building: %v", err)
	}
	if queued := r.count(t, `select count(*) from eval_rebuild_reverify where rebuild_id = $1`, rb); queued != 0 {
		t.Fatalf("the rebuild held at its flip holds %d queued days, and the check needs its queue empty", queued)
	}
	return rb
}

// reviewLatency is the eval id of EVAL's logged review-latency (seedLoggedQuantile).
func (r *refresherRig) reviewLatency() string {
	return EvalID(r.project, "review-latency")
}

// recordLatencyRefold records review-latency's refold record, as a register write that moves its
// fold key does (recordDefinitionRefold).
func (r *refresherRig) recordLatencyRefold(ctx context.Context, tx pgx.Tx) error {
	return recordDefinitionRefold(ctx, tx, Definition{ProjectKey: r.project, EvalID: r.reviewLatency()})
}

// recordProjectRefold records EVAL's refold record of every eval, as a default move's page commit
// does (recordMovedRefolds).
func (r *refresherRig) recordProjectRefold(ctx context.Context, tx pgx.Tx) error {
	return recordMovedRefolds(ctx, tx, []string{r.project})
}

// queuedEnds is every end day the queue of the rebuild rb holds (eval_rebuild_reverify, family
// `figures`), in day order, the rows of a day in the order of their evals.
func (r *refresherRig) queuedEnds(t *testing.T, rb int64) []queuedDay {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(), `
		select project_key, day, eval_id, refold from eval_rebuild_reverify where rebuild_id = $1 and family = $2
		order by day, project_key collate "C", eval_id collate "C"`, rb, walkFigures)
	if err != nil {
		t.Fatalf("read the rebuild's queued end days: %v", err)
	}
	var ends []queuedDay
	var one queuedDay
	if _, err := pgx.ForEachRow(rows, []any{&one.project, &one.day, &one.eval, &one.refold}, func() error {
		one.day = one.day.UTC()
		ends = append(ends, one)
		return nil
	}); err != nil {
		t.Fatalf("read the rebuild's queued end days: %v", err)
	}
	return ends
}

// queueRefold records, in a transaction of its own, a refold record of the rebuild rb with record,
// queues its end days in a transaction of the refresher's (queueRefolds), and answers them, each as
// its date: the rebuild's queue then holds those end days of eval, each a refold record's, and
// nothing else, which the check needs a few of.
func (r *refresherRig) queueRefold(t *testing.T, rb int64, eval string, record func(context.Context, pgx.Tx) error) []string {
	t.Helper()
	ctx := t.Context()
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := record(ctx, tx); err != nil {
		t.Fatalf("record the refold record: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.registry.newRefresh(r.build, r.now, r.batch).queueRefolds(ctx); err != nil {
		t.Fatalf("queue the refold record's end days: %v", err)
	}
	var days []string
	for _, one := range r.queuedEnds(t, rb) {
		if one.project != r.project || one.eval != eval || !one.refold {
			t.Fatalf("the rebuild's queue holds %s's end day %s of the eval %q, a refold record's %t, and the check needs the end days of %q's record alone",
				one.project, one.day.Format(time.DateOnly), one.eval, one.refold, eval)
		}
		days = append(days, one.day.Format(time.DateOnly))
	}
	if records := r.count(t, `select count(*) from eval_rebuild_reverify where rebuild_id = $1 and family = $2`, rb, refoldFamily); records != 0 || len(days) < 3 {
		t.Fatalf("the record's queue left %d refold records and queued %d end days, and the check needs none and a few", records, len(days))
	}
	return days
}

// passUnder makes one pass of the rig in ctx, as refreshIn does, under a schedule whose gap is gap,
// whose batch is size and whose refold budget is budget, with batch, the walks' batch of the gap,
// and answers what it wrote.
func (r *refresherRig) passUnder(ctx context.Context, t *testing.T, gap time.Duration, size int, budget time.Duration, batch *gapBatch) refreshed {
	t.Helper()
	if _, err := r.horizon.Await(ctx); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}
	report, _, err := r.registry.refresh(ctx, RefresherDeps{Horizon: r.horizon, Build: r.build, Writes: r.writes},
		refresherSchedule{gap: gap, page: refresherPage, batch: size, refoldBudget: budget, now: func() time.Time { return r.now }}, r.seeds, batch)
	if err != nil {
		t.Fatalf("the refresher's pass failed: %v", err)
	}
	return report
}

// foldedRun is one run of a rebuild's queued end days a pass folded again (verifyQueued), as its
// drop of them from the queue names it (dropVerified): the eval it folded, "" for every eval, and
// its end days, each as its date.
type foldedRun struct {
	eval string
	days []string
}

func (f foldedRun) String() string {
	eval := f.eval
	if eval == "" {
		eval = "every eval"
	}
	return fmt.Sprintf("%s: %s", eval, strings.Join(f.days, " "))
}

// runTrace is a tracer (storetest.TracedStore) of the runs a pass folds of a rebuild's queued end
// days: each statement that drops end days of the stored figures from the queue (dropVerified), the
// last of a run's transaction.
type runTrace struct {
	mu   sync.Mutex
	runs []foldedRun
}

func (r *runTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	run, ok := foldedRunOf(data)
	if !ok {
		return ctx
	}
	r.mu.Lock()
	r.runs = append(r.runs, run)
	r.mu.Unlock()
	return ctx
}

func (r *runTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// taken is every run traced so far, in the order the pass folded them.
func (r *runTrace) taken() []foldedRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.runs)
}

// foldedRunOf is the run whose last statement data is, its drop of end days of the stored figures
// from the rebuild's queue (dropVerified), and false where data is no such statement.
func foldedRunOf(data pgx.TraceQueryStartData) (foldedRun, bool) {
	if !strings.Contains(data.SQL, "delete from eval_rebuild_reverify queued") || len(data.Args) < 5 || data.Args[1] != walkFigures {
		return foldedRun{}, false
	}
	days, _ := data.Args[3].([]time.Time)
	eval, _ := data.Args[4].(string)
	run := foldedRun{eval: eval}
	for _, day := range days {
		run.days = append(run.days, day.Format(time.DateOnly))
	}
	return run, true
}

// runCanceller is a tracer (storetest.TracedStore) of the runs a pass folds of a rebuild's queued
// end days, as runTrace is, that brings a person's write in at the last statement of every run of
// more than most end days (dropVerified), as writeArrival brings one in (arrive), whose writes and
// guard it holds: the run's watch cancels that statement, and the run rolls back whole. It records
// each run it traced, in order, and whether it brought a write in at it.
type runCanceller struct {
	most    int
	arrival writeArrival
	mu      sync.Mutex
	runs    []cancelledRun
}

// cancelledRun is one run a runCanceller traced, and whether it brought a write in at it.
type cancelledRun struct {
	foldedRun
	cancelled bool
}

func (c cancelledRun) String() string {
	if c.cancelled {
		return fmt.Sprintf("%d, cancelled", len(c.days))
	}
	return fmt.Sprint(len(c.days))
}

func (c *runCanceller) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	run, ok := foldedRunOf(data)
	if !ok {
		return ctx
	}
	cancel := len(run.days) > c.most
	c.mu.Lock()
	c.runs = append(c.runs, cancelledRun{foldedRun: run, cancelled: cancel})
	c.mu.Unlock()
	if cancel {
		c.arrival.arrive(ctx, data.SQL)
	}
	return ctx
}

func (c *runCanceller) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// taken is every run traced so far, in the order the passes folded them.
func (c *runCanceller) taken() []cancelledRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.runs)
}

// foldedOnce checks that runs, of eval alone, folded each of want once and no other end day; it
// answers the failures.
func foldedOnce(what, eval string, runs []foldedRun, want []string) []string {
	var failures []string
	folded := map[string]int{}
	for _, run := range runs {
		if run.eval != eval {
			failures = append(failures, fmt.Sprintf("%s folded the run %s, and the check wants runs of %q", what, run, eval))
		}
		for _, day := range run.days {
			folded[day]++
		}
	}
	for _, day := range want {
		if folded[day] != 1 {
			failures = append(failures, fmt.Sprintf("%s folded the end day %s %d times, want once", what, day, folded[day]))
		}
		delete(folded, day)
	}
	for _, day := range slices.Sorted(maps.Keys(folded)) {
		failures = append(failures, fmt.Sprintf("%s folded the end day %s, which the check did not queue for it", what, day))
	}
	return failures
}

// runSizes is how many end days each of runs folded, in their order.
func runSizes(runs []foldedRun) []int {
	sizes := make([]int, len(runs))
	for index, run := range runs {
		sizes[index] = len(run.days)
	}
	return sizes
}

// batchedSizes is the sizes of the runs that fold n consecutive end days a batch of batch end days
// at a time: batch each, the last the rest.
func batchedSizes(n, batch int) []int {
	var sizes []int
	for ; n > 0; n -= min(n, batch) {
		sizes = append(sizes, min(n, batch))
	}
	return sizes
}

// expectRefoldRunsPastASpentGap makes one pass of the rebuild rb, held at its flip with the end days
// queued of eval's refold record (holdRefoldRebuild, queueRefold), whose schedule's batch is
// refoldRunsBatch end days and whose batch of the gap (gapBatch) has spent those of EVAL's figures
// walk of the rebuild, and checks that it folds every one of queued (verifyQueued), each once, in
// refold runs of eval alone, more than one, each of refoldRunsBatch end days but the last, which
// holds the rest, leaves none of them queued and flips the rebuild. It logs the end days and runs it
// compared, and fails where either is none.
func (r *refresherRig) expectRefoldRunsPastASpentGap(t *testing.T, rb int64, eval string, queued []string) {
	t.Helper()
	trace := &runTrace{}
	plain := r.registry
	r.registry = r.tracedStore(t, trace)
	spent := &gapBatch{built: map[walkKey]int{rebuildBatchKey(walkKey{family: walkFigures, project: r.project}): refoldRunsBatch}}
	r.passUnder(t.Context(), t, RefresherGap, refoldRunsBatch, 0, spent)
	r.registry = plain
	runs := trace.taken()
	what := "the pass whose batch of the gap was spent"
	failures := foldedOnce(what, eval, runs, queued)
	if len(runs) < 2 {
		failures = append(failures, fmt.Sprintf("%s folded %d refold runs, and the check wants more than one: %v", what, len(runs), runs))
	}
	if sizes, want := runSizes(runs), batchedSizes(len(queued), refoldRunsBatch); !slices.Equal(sizes, want) {
		failures = append(failures, fmt.Sprintf("%s folded refold runs of %v end days; want %v, %d each and the last the rest", what, sizes, want, refoldRunsBatch))
	}
	if left := r.queuedEnds(t, rb); len(left) != 0 {
		failures = append(failures, fmt.Sprintf("%s left %d end days queued, the first %s", what, len(left), left[0].day.Format(time.DateOnly)))
	}
	if flipped := r.count(t, rebuildsFlipped); flipped != 1 {
		failures = append(failures, fmt.Sprintf("%s left %d rebuilds flipped, want the release's", what, flipped))
	}
	t.Logf("compared %d queued end days of the record of %q (%v) and %d refold runs of %v end days (%v)", len(queued), eval, queued, len(runs), runSizes(runs), runs)
	if len(queued) == 0 || len(runs) == 0 {
		t.Errorf("compared %d queued end days and %d runs, and the check needs some of each", len(queued), len(runs))
	}
	if len(failures) > 0 {
		t.Fatalf("%d checks of the refold runs past a spent batch of the gap hold another state than the one they should:\n\t%s", len(failures), strings.Join(failures, "\n\t"))
	}
}

// stagedXmins is the transaction that wrote each figure the rebuild rb staged of EVAL (its xmin), by
// rangeLine and dayFigureLine.
func (r *refresherRig) stagedXmins(t *testing.T, rb int64) map[string]string {
	t.Helper()
	ctx := t.Context()
	xmins := map[string]string{}
	rows, err := r.database.Pool.Query(ctx, `
		select xmin::text, repo, deploy_repo, days, end_day, eval_id from eval_rebuild_range_figures where rebuild_id = $1 and project_key = $2`, rb, r.project)
	if err != nil {
		t.Fatalf("read the staged range figures of %s: %v", r.project, err)
	}
	var xmin, repo, deployRepo, evalID string
	var days int
	var day time.Time
	if _, err := pgx.ForEachRow(rows, []any{&xmin, &repo, &deployRepo, &days, &day, &evalID}, func() error {
		xmins[rangeLine(r.project, repo, deployRepo, days, day.UTC(), evalID)] = xmin
		return nil
	}); err != nil {
		t.Fatalf("read the staged range figures of %s: %v", r.project, err)
	}
	rows, err = r.database.Pool.Query(ctx, `
		select xmin::text, repo, deploy_repo, day, eval_id from eval_rebuild_day_figures where rebuild_id = $1 and project_key = $2`, rb, r.project)
	if err != nil {
		t.Fatalf("read the staged day figures of %s: %v", r.project, err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&xmin, &repo, &deployRepo, &day, &evalID}, func() error {
		xmins[dayFigureLine(r.project, repo, deployRepo, day.UTC(), evalID)] = xmin
		return nil
	}); err != nil {
		t.Fatalf("read the staged day figures of %s: %v", r.project, err)
	}
	return xmins
}

// TestARegisterWriteDuringTheRebuildRefoldsItsOwnEvalAlone (a definition change's refold record of
// its eval): over the rebuild of EVAL held at its flip (holdRefoldRebuild), every stored figure of
// EVAL staged again, as the next pass's check run reads its queue (reverifyRead) a register write
// folds review-latency's minutes by their largest value, which moves its fold key: it marks the
// eval's two cuts, stages their first paints, records the eval for the rebuild
// (recordDefinitionRefold), commits, and is held at the first statement of its merge
// (mergeCutsRead), so no write of the stored figures queues an end day for every eval. The pass
// queues the record's end days of review-latency alone (queueRefolds), folds them again in refold
// runs of that eval (verifyQueued) and flips. Every figure the rebuild staged of EVAL's other evals
// keeps the transaction that wrote it (xmin) from before the write, none gone and none new; some
// of review-latency's are written again; and the flip's staging of EVAL, laid over the stored
// figures, is bit for bit the fold of the day rows that stand under the definitions that stand
// (flipStagingFailures), review-latency's by its largest value. It logs the staged figures it
// compared, and fails where either eval's are none. Red where the queue queues the record's end
// days for every eval: their runs stage every eval's figures of those end days again.
func TestARegisterWriteDuringTheRebuildRefoldsItsOwnEvalAlone(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	rb := r.holdRefoldRebuild(t, "own-eval-build", 0)
	evalID, plain := r.reviewLatency(), r.registry

	// step is what the register write tells the test: it committed and its merge is held
	// (merging), or it answered (err).
	type step struct {
		merging bool
		err     error
	}
	steps, merge := make(chan step, 2), make(chan struct{})
	var once sync.Once
	letMerge := func() { once.Do(func() { close(merge) }) }
	t.Cleanup(letMerge)
	writer := r.tracedStore(t, &beforeStatement{marker: mergeCutsRead, do: func() {
		steps <- step{merging: true}
		<-merge
	}})
	var before map[string]string
	r.registry = r.tracedStore(t, &beforeStatement{marker: reverifyRead, do: func() {
		before = r.stagedXmins(t, rb)
		go func() {
			registered, err := writer.Register(context.Background(), r.registerLatencyAgg(AggMax))
			if err == nil && !registered.Wrote {
				err = errors.New("the register write wrote nothing")
			}
			steps <- step{err: err}
		}()
		if got := testwait.Receive(t, "the register write's commit, its merge held", steps); !got.merging {
			t.Fatalf("the register write answered before its merge: %v", got.err)
		}
	}})
	r.pass(t)
	r.registry = plain
	if before == nil {
		t.Fatal("the pass after the held flip ran no check run, and the check needs the register write as one begins")
	}
	if flipped := r.flippedRebuildID(t); flipped != rb {
		t.Fatalf("the rebuild %d flipped, and the check needs the held one, %d", flipped, rb)
	}
	after := r.stagedXmins(t, rb)
	ours := func(line string) bool { return strings.HasSuffix(line, " "+evalID) }
	var failures []string
	others, moved := 0, 0
	for _, line := range slices.Sorted(maps.Keys(before)) {
		if ours(line) {
			if after[line] != before[line] {
				moved++
			}
			continue
		}
		others++
		switch xmin, held := after[line]; {
		case !held:
			failures = append(failures, "the pass deleted the staged "+line+", of an eval the register write did not move")
		case xmin != before[line]:
			failures = append(failures, fmt.Sprintf("the pass staged %s again, of an eval the register write did not move: transaction %s, where %s", line, xmin, before[line]))
		}
	}
	for _, line := range slices.Sorted(maps.Keys(after)) {
		if _, held := before[line]; !held {
			if ours(line) {
				moved++
				continue
			}
			failures = append(failures, "the pass staged "+line+", of an eval the register write did not move, where none was staged")
		}
	}
	stored, truth := r.storedFigures(t), r.truthFigures(t)
	wrong, laid := r.flipStagingFailures(t, "once the flip's first transaction committed", rb, r.project, stored, truth)
	failures = append(failures, wrong...)
	letMerge()
	if got := testwait.Receive(t, "the register write's answer", steps); got.err != nil {
		t.Fatalf("the register write: %v", got.err)
	}
	t.Logf("compared %d figures the rebuild staged of the evals the register write did not move, %d of %s it staged again, and %d staged figures laid over the stored ones",
		others, moved, evalID, laid)
	if others == 0 || moved == 0 || laid == 0 {
		t.Errorf("compared %d staged figures of the other evals, %d of %s and %d laid, and the check needs some of each", others, moved, evalID, laid)
	}
	if len(failures) > 0 {
		t.Fatalf("%d staged figures of %s hold another state than the one they should after a register write of %s:\n\t%s", len(failures), r.project, evalID,
			strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
}

// TestARegisterWritesRefoldRunsTakeNoneOfTheGapsBatch: over the rebuild of EVAL held at its flip
// (holdRefoldRebuild), a register write's refold record of review-latency (recordDefinitionRefold)
// queues the eval's end days (queueRefolds). A pass whose schedule's batch is two end days, and
// whose batch of the gap (gapBatch) has spent those of EVAL's figures walk of the rebuild, folds
// every one of them (verifyQueued), each once, in refold runs of review-latency alone, more than one,
// each of two end days but the last, which holds the rest, and flips
// (expectRefoldRunsPastASpentGap). Red where the refold runs spend the gap's batch: the pass folds
// none of the end days and leaves the rebuild building.
func TestARegisterWritesRefoldRunsTakeNoneOfTheGapsBatch(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	rb := r.holdRefoldRebuild(t, "eval-runs-build", 0)
	queued := r.queueRefold(t, rb, r.reviewLatency(), r.recordLatencyRefold)
	r.expectRefoldRunsPastASpentGap(t, rb, r.reviewLatency(), queued)
}

// TestADefaultMovesRefoldRunsTakeNoneOfTheGapsBatch: as
// TestARegisterWritesRefoldRunsTakeNoneOfTheGapsBatch, for a default move's refold record of EVAL
// (recordMovedRefolds), whose end days are of every eval of the project: the pass folds every one,
// each once, in refold runs of every eval, more than one, each of two end days but the last, which
// holds the rest, and flips. Red where the refold runs spend the gap's batch: the pass folds none of
// them.
func TestADefaultMovesRefoldRunsTakeNoneOfTheGapsBatch(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	rb := r.holdRefoldRebuild(t, "move-runs-build", 0)
	queued := r.queueRefold(t, rb, "", r.recordProjectRefold)
	r.expectRefoldRunsPastASpentGap(t, rb, "", queued)
}

// TestARefoldRunFoldsAWholeBatchOfEndDaysWhateverTheBudget (a refold run's size): over the rebuild
// of EVAL held at its flip (holdRefoldRebuild), with a reading of review-latency longLatencyDays
// days before today, a register write's refold record of review-latency queues more of the eval's
// end days than walkBatch. A pass whose schedule's batch is walkBatch and whose refold budget is a
// nanosecond, which every run outlasts, folds every one of them (verifyQueued), each once, in refold
// runs of review-latency alone, each of walkBatch end days but the last, which holds the rest, its
// first run too, and flips: no budget sizes a refold run. It logs the run sizes it saw, and fails
// where it saw no run. Red where the budget sizes the runs, as it sizes a stale cut's refold
// (refoldBatchDays from a first run of one end day): every run folds one end day.
func TestARefoldRunFoldsAWholeBatchOfEndDaysWhateverTheBudget(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	rb := r.holdRefoldRebuild(t, "whole-runs-build", longLatencyDays)
	evalID := r.reviewLatency()
	queued := r.queueRefold(t, rb, evalID, r.recordLatencyRefold)
	if len(queued) <= walkBatch {
		t.Fatalf("the record of %s queued %d end days, and the check needs more than a batch of %d", evalID, len(queued), walkBatch)
	}
	trace := &runTrace{}
	plain := r.registry
	r.registry = r.tracedStore(t, trace)
	r.passUnder(t.Context(), t, RefresherGap, walkBatch, time.Nanosecond, &gapBatch{})
	r.registry = plain
	runs := trace.taken()
	what := "the pass whose refold budget is a nanosecond"
	failures := foldedOnce(what, evalID, runs, queued)
	sizes, want := runSizes(runs), batchedSizes(len(queued), walkBatch)
	if !slices.Equal(sizes, want) {
		failures = append(failures, fmt.Sprintf("%s folded refold runs of %v end days; want %v, %d each and the last the rest", what, sizes, want, walkBatch))
	}
	if left := r.queuedEnds(t, rb); len(left) != 0 {
		failures = append(failures, fmt.Sprintf("%s left %d end days queued, the first %s", what, len(left), left[0].day.Format(time.DateOnly)))
	}
	if flipped := r.count(t, rebuildsFlipped); flipped != 1 {
		failures = append(failures, fmt.Sprintf("%s left %d rebuilds flipped, want the release's", what, flipped))
	}
	t.Logf("compared %d queued end days of the record of %s, from %s through %s, and %d refold runs of %v end days (want %v)",
		len(queued), evalID, queued[0], queued[len(queued)-1], len(runs), sizes, want)
	if len(runs) == 0 {
		t.Errorf("compared %d queued end days and no run, and the check needs some", len(queued))
	}
	if len(failures) > 0 {
		t.Fatalf("%d checks of the size of the refold runs hold another state than the one they should:\n\t%s", len(failures), strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
}

// TestARefoldRunTakesAPersonsWriteThatWaits (the watch's hold): over the rebuild of EVAL held at its
// flip (holdRefoldRebuild), a default move's refold record of EVAL queues its end days. A person's
// write arrives as the next pass reads the rebuild's queued end days (readsQueued), before its first
// refold run, which takes it and begins nothing: the pass ends yielded with work left and the
// rebuild building, its record, staging and queue (rebuildTables) as they were, and it logs one line
// that it held a batch back, naming a refold run of EVAL's figures, and none that it rolled one
// back. The next pass, with no write waiting, folds the end days and flips. Red where a batch takes
// no write that waits as it would begin: the run begins, its watch takes the write and rolls it back,
// which its line says. Not parallel: it reads the default logger's records.
func TestARefoldRunTakesAPersonsWriteThatWaits(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	r := newRefresherRig(t)
	rb := r.holdRefoldRebuild(t, "held-run-build", 0)
	queued := r.queueRefold(t, rb, "", r.recordProjectRefold)
	r.writes = NewPersonWrites()
	var before map[string]string
	var beforeErr error
	arrival := &writeArrival{writes: r.writes, at: readsQueued(walkFigures), guard: testwait.Context(t),
		before: func() { before, beforeErr = tablesText(context.Background(), r.database.Pool, rebuildTables) }}
	plain := r.registry
	r.registry = r.tracedStore(t, arrival)
	seen := len(recorder.Records())
	report, _ := r.pass(t)
	r.registry = plain
	if !arrival.fired() {
		t.Fatal("the pass read no queued end day, and the check needs a person's write as it does")
	}
	if beforeErr != nil || before == nil {
		t.Fatalf("read the rebuild's tables as the write arrived: %v", beforeErr)
	}
	var failures []string
	records := recorder.Records()[seen:]
	held, rolledBack := logLines(records, batchHeld), logLines(records, batchRolledBack)
	if len(held) != 1 || len(rolledBack) != 0 {
		failures = append(failures, fmt.Sprintf("the pass whose first refold run met a person's write waiting logged %d lines of a batch held back and %d of one rolled back; want 1 and 0",
			len(held), len(rolledBack)))
	} else if line := held[0]; line["batch"].String() != batchRefold || line["check_family"].String() != walkFigures || line["check_walk"].String() != r.project {
		failures = append(failures, fmt.Sprintf("the line of the batch held back names the batch %q, the family %q and the walk %q; want %q, %q and %q",
			line["batch"], line["check_family"], line["check_walk"], batchRefold, walkFigures, r.project))
	}
	if !report.yielded || !report.walksLeft || r.count(t, rebuildsBuilding) != 1 {
		failures = append(failures, fmt.Sprintf("the pass that held its first refold run back left yielded %t, work left %t and %d rebuilds building; want true, true and 1",
			report.yielded, report.walksLeft, r.count(t, rebuildsBuilding)))
	}
	after, err := tablesText(t.Context(), r.database.Pool, rebuildTables)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range tablesDiffer(after, before) {
		failures = append(failures, "the pass that held its first refold run back moved the rebuild: "+line)
	}
	r.pass(t)
	if left, flipped := len(r.queuedEnds(t, rb)), r.count(t, rebuildsFlipped); left != 0 || flipped != 1 {
		failures = append(failures, fmt.Sprintf("the pass after the one held back left %d end days queued and %d rebuilds flipped; want none and 1", left, flipped))
	}
	t.Logf("compared %d queued end days of EVAL's record, %d lines of a batch held back (%v) and the rebuild's %d tables", len(queued), len(held), held, len(rebuildTables))
	if len(failures) > 0 {
		t.Fatalf("%d checks of a refold run a person's write waited before hold another state than the one they should:\n\t%s", len(failures), strings.Join(failures, "\n\t"))
	}
}

// TestAPersonsWriteCancelsARefoldRunInFlight (the watch's cancel): over the rebuild of EVAL held at
// its flip (holdRefoldRebuild), a default move's refold record of EVAL queues its end days. Once the
// next pass has read the rebuild's queued end days (readsQueued), a person's write arrives as its
// first refold run sends a statement of its transaction, its delete of what the rebuild had staged
// of the run's end days (unstageFigures), and the run's watch cancels it: the pass ends yielded with
// work left and the rebuild building, its record, staging and queue (rebuildTables) as they were as
// the run was about to send that statement, its end days still queued, one statement cancelled and
// none run under no watch, and it logs one line that it rolled a refold run back. The passes after
// it fold the end days and flip. Red where a refold run runs under no watch: it runs on to its commit
// and takes its end days off the queue. Not parallel: it reads the default logger's records.
func TestAPersonsWriteCancelsARefoldRunInFlight(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	r := newRefresherRig(t)
	rb := r.holdRefoldRebuild(t, "cancelled-run-build", 0)
	queued := r.queueRefold(t, rb, "", r.recordProjectRefold)
	r.writes = NewPersonWrites()
	var before map[string]string
	var beforeErr error
	arrival := &writeArrival{writes: r.writes, arm: readsQueued(walkFigures), guard: testwait.Context(t),
		at:     sqlHolds("delete from eval_rebuild_range_figures where rebuild_id = $1 and project_key = $2"),
		before: func() { before, beforeErr = tablesText(context.Background(), r.database.Pool, rebuildTables) }}
	plain := r.registry
	r.registry = r.tracedStore(t, arrival)
	seen := len(recorder.Records())
	report, _ := r.pass(t)
	r.registry = plain
	if !arrival.fired() {
		t.Fatal("the pass sent no statement of a refold run's transaction, and the check needs a person's write as it does")
	}
	if beforeErr != nil || before == nil {
		t.Fatalf("read the rebuild's tables as the write arrived: %v", beforeErr)
	}
	var failures []string
	after, err := tablesText(t.Context(), r.database.Pool, rebuildTables)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range tablesDiffer(after, before) {
		failures = append(failures, "the refold run a person's write arrived in ran on: "+line)
	}
	if left := len(r.queuedEnds(t, rb)); left != len(queued) {
		failures = append(failures, fmt.Sprintf("the pass whose refold run a person's write cancelled left %d end days queued, of the %d queued", left, len(queued)))
	}
	if !report.yielded || !report.walksLeft || r.count(t, rebuildsBuilding) != 1 || r.count(t, rebuildsFlipped) != 0 {
		failures = append(failures, fmt.Sprintf("the pass whose refold run a person's write cancelled left yielded %t, work left %t, %d rebuilds building and %d flipped; want true, true, 1 and 0",
			report.yielded, report.walksLeft, r.count(t, rebuildsBuilding), r.count(t, rebuildsFlipped)))
	}
	if cancels, unwatched, stuck := arrival.counts(); cancels != 1 || unwatched != 0 || len(stuck) > 0 {
		failures = append(failures, fmt.Sprintf("a watch cancelled %d statements, %d ran under no watch and %q waited for a cancel no watch made; want 1, 0 and none",
			cancels, unwatched, stuck))
	}
	rolledBack := logLines(recorder.Records()[seen:], batchRolledBack)
	if len(rolledBack) != 1 || rolledBack[0]["batch"].String() != batchRefold || rolledBack[0]["check_walk"].String() != r.project {
		failures = append(failures, fmt.Sprintf("the pass logged the batches rolled back %v; want one, a refold run of %s", rolledBack, r.project))
	}
	for passes := 1; r.count(t, rebuildsFlipped) == 0; passes++ {
		if passes > 10 {
			failures = append(failures, "10 passes after the cancel left the rebuild unflipped")
			break
		}
		r.pass(t)
	}
	t.Logf("compared %d queued end days of EVAL's record, the rebuild's %d tables and the lines of the batches rolled back (%v)", len(queued), len(rebuildTables), rolledBack)
	if len(failures) > 0 {
		t.Fatalf("%d checks of a refold run a person's write cancelled hold another state than the one they should:\n\t%s", len(failures), strings.Join(failures, "\n\t"))
	}
}

// evalFold is one call of foldEvalHook: the cut, the eval it folds next, its index among the cut's
// evals and how many they are, and whether the work's context was done as it was called.
type evalFold struct {
	cut          figureCut
	eval         string
	index, evals int
	done         bool
}

func (f evalFold) String() string {
	return fmt.Sprintf("%s, eval %d of %d of the cut %q (deploy repository %q), context done %t", f.eval, f.index+1, f.evals, f.cut.repo, f.cut.deployRepo, f.done)
}

// TestAPersonsWriteDuringACutsFoldStopsTheRunBeforeTheCutsNextEval (the check before each eval's
// fold): over the rebuild of EVAL held at its flip (holdRefoldRebuild), a default move's refold
// record of EVAL queues its end days. The next pass's first refold run folds them, and as it is
// about to fold the first eval of the first cut that holds more than one (foldEvalHook), a person's
// write arrives, and the hook waits for the watch to cancel the run's context. The run then folds no
// eval after the cancel: the hook is called for none, the cut's second eval among them. The pass ends
// yielded with the rebuild building, it logs one line that it rolled a refold run back, at its fold
// of a cut, and every end day of the run stands queued. The passes after it fold the end days and
// flip. It logs the folds it compared, and fails where the write arrived at no cut of more than one
// eval. Red where the fold of a cut checks for a cancel before each cut alone: the run folds the
// cut's other evals after the cancel. Not parallel: it sets foldEvalHook, which every fold of a cut
// calls, and reads the default logger's records.
func TestAPersonsWriteDuringACutsFoldStopsTheRunBeforeTheCutsNextEval(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	r := newRefresherRig(t)
	rb := r.holdRefoldRebuild(t, "eval-cancel-build", 0)
	queued := r.queueRefold(t, rb, "", r.recordProjectRefold)
	r.writes = NewPersonWrites()
	guard := testwait.Context(t)
	var arrival *evalFold
	var after []evalFold
	cancelled := false
	foldEvalHook = func(ctx context.Context, cut figureCut, evals []string, index int) {
		if watchOf(ctx) == nil {
			return
		}
		one := evalFold{cut: cut, eval: evals[index], index: index, evals: len(evals), done: ctx.Err() != nil}
		switch {
		case arrival != nil:
			after = append(after, one)
			return
		case index != 0 || len(evals) < 2:
			return
		}
		arrival = &one
		r.writes.Note(delivery.SettingsChannel)("")
		select {
		case <-ctx.Done():
			cancelled = true
		case <-guard.Done():
		}
	}
	t.Cleanup(func() { foldEvalHook = nil })
	seen := len(recorder.Records())
	report, _ := r.pass(t)
	foldEvalHook = nil
	if arrival == nil {
		t.Fatal("the pass's refold run folded no cut of more than one eval, and the check needs a person's write as it begins one")
	}
	var failures []string
	if !cancelled {
		failures = append(failures, "the run's context was not done after the person's write arrived at "+arrival.String()+", before the cut's next eval")
	}
	if len(after) > 0 {
		failures = append(failures, fmt.Sprintf("the run folded %d evals after the cancel, the first %s", len(after), after[0]))
	}
	rolledBack := logLines(recorder.Records()[seen:], batchRolledBack)
	if len(rolledBack) != 1 || rolledBack[0]["batch"].String() != batchRefold || rolledBack[0]["check_walk"].String() != r.project ||
		rolledBack[0]["statement"].String() != "its fold of a cut" {
		failures = append(failures, fmt.Sprintf("the pass logged the batches rolled back %v; want one, a refold run of %s at its fold of a cut", rolledBack, r.project))
	}
	if left := len(r.queuedEnds(t, rb)); left != len(queued) {
		failures = append(failures, fmt.Sprintf("the pass whose refold run a person's write cancelled left %d end days queued, of the %d queued", left, len(queued)))
	}
	if !report.yielded || r.count(t, rebuildsBuilding) != 1 {
		failures = append(failures, fmt.Sprintf("the pass whose refold run a person's write cancelled left yielded %t and %d rebuilds building; want true and 1",
			report.yielded, r.count(t, rebuildsBuilding)))
	}
	for passes := 1; r.count(t, rebuildsFlipped) == 0; passes++ {
		if passes > 10 {
			failures = append(failures, "10 passes after the cancel left the rebuild unflipped")
			break
		}
		r.pass(t)
	}
	t.Logf("compared the write's arrival at %s, the context done before the next eval %t, %d evals folded after the cancel (%v), the lines of the batches rolled back (%v) and %d queued end days",
		arrival, cancelled, len(after), after, rolledBack, len(queued))
	if len(failures) > 0 {
		t.Fatalf("%d checks of a person's write during a cut's fold hold another state than the one they should:\n\t%s", len(failures), strings.Join(failures, "\n\t"))
	}
}

// endFold is one call of foldEndHook: the cut, the eval, the end day whose ranges the fold folds
// next (the zero time before its day rows), the last of its end days, and whether the work's
// context was done as it was called.
type endFold struct {
	cut       figureCut
	eval      string
	end, last time.Time
	done      bool
}

func (f endFold) String() string {
	next := "its day rows"
	if !f.end.IsZero() {
		next = "the end day " + f.end.Format(time.DateOnly)
	}
	return fmt.Sprintf("%s of %s, whose end days run through %s, of the cut %q (deploy repository %q), context done %t",
		next, f.eval, f.last.Format(time.DateOnly), f.cut.repo, f.cut.deployRepo, f.done)
}

// TestAPersonsWriteDuringAnEvalsFoldStopsItBeforeItsNextEndDay (the check between end days): over
// the rebuild of EVAL held at its flip (holdRefoldRebuild), a default move's refold record of EVAL
// queues its end days. The next pass's first refold run folds them, and as its fold of an eval of a
// cut is about to fold the ranges of an end day before the last of the eval's end days
// (foldEndHook), a person's write arrives, and the hook waits for the watch to cancel the run's
// context. The fold then folds no end day after the cancel, nor the eval's day rows: the hook is
// called for none, the eval's next end day among them. The pass ends yielded with the rebuild
// building, it logs one line that it rolled a refold run back, at its fold of a cut, and every end
// day of the run stands queued. The passes after it fold the end days and flip. It logs the folds
// it compared, and fails where the write arrived at no end day with another after it. Red where
// the fold of an eval checks for a cancel before it alone (endCheck answers no cancel): the fold
// goes on through the eval's end days after the cancel. Not parallel: it sets foldEndHook, which
// every fold of an eval calls, and reads the default logger's records.
func TestAPersonsWriteDuringAnEvalsFoldStopsItBeforeItsNextEndDay(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	r := newRefresherRig(t)
	rb := r.holdRefoldRebuild(t, "end-cancel-build", 0)
	queued := r.queueRefold(t, rb, "", r.recordProjectRefold)
	r.writes = NewPersonWrites()
	guard := testwait.Context(t)
	var arrival *endFold
	var after []endFold
	cancelled := false
	foldEndHook = func(ctx context.Context, cut figureCut, evalID string, end, last time.Time) {
		if watchOf(ctx) == nil {
			return
		}
		one := endFold{cut: cut, eval: evalID, end: end, last: last, done: ctx.Err() != nil}
		switch {
		case arrival != nil:
			after = append(after, one)
			return
		case end.IsZero() || !end.Before(last):
			return
		}
		arrival = &one
		r.writes.Note(delivery.SettingsChannel)("")
		select {
		case <-ctx.Done():
			cancelled = true
		case <-guard.Done():
		}
	}
	t.Cleanup(func() { foldEndHook = nil })
	seen := len(recorder.Records())
	report, _ := r.pass(t)
	foldEndHook = nil
	if arrival == nil {
		t.Fatal("the pass's refold run folded no end day of an eval before the last of the eval's end days, and the check needs a person's write as it begins one")
	}
	var failures []string
	if !cancelled {
		failures = append(failures, "the run's context was not done after the person's write arrived at "+arrival.String()+", before the eval's next end day")
	}
	if len(after) > 0 {
		failures = append(failures, fmt.Sprintf("the fold went on %d times after the cancel, the first to %s", len(after), after[0]))
	}
	rolledBack := logLines(recorder.Records()[seen:], batchRolledBack)
	if len(rolledBack) != 1 || rolledBack[0]["batch"].String() != batchRefold || rolledBack[0]["check_walk"].String() != r.project ||
		rolledBack[0]["statement"].String() != "its fold of a cut" {
		failures = append(failures, fmt.Sprintf("the pass logged the batches rolled back %v; want one, a refold run of %s at its fold of a cut", rolledBack, r.project))
	}
	if left := len(r.queuedEnds(t, rb)); left != len(queued) {
		failures = append(failures, fmt.Sprintf("the pass whose refold run a person's write cancelled left %d end days queued, of the %d queued", left, len(queued)))
	}
	if !report.yielded || r.count(t, rebuildsBuilding) != 1 {
		failures = append(failures, fmt.Sprintf("the pass whose refold run a person's write cancelled left yielded %t and %d rebuilds building; want true and 1",
			report.yielded, r.count(t, rebuildsBuilding)))
	}
	for passes := 1; r.count(t, rebuildsFlipped) == 0; passes++ {
		if passes > 10 {
			failures = append(failures, "10 passes after the cancel left the rebuild unflipped")
			break
		}
		r.pass(t)
	}
	t.Logf("compared the write's arrival at %s, the context done before the next end day %t, %d folds after the cancel (%v), the lines of the batches rolled back (%v) and %d queued end days",
		arrival, cancelled, len(after), after, rolledBack, len(queued))
	if len(failures) > 0 {
		t.Fatalf("%d checks of a person's write during an eval's fold hold another state than the one they should:\n\t%s", len(failures), strings.Join(failures, "\n\t"))
	}
}

// TestAPassWithAWakeOwedBeginsNoRefoldRunAfterItsFirst (the pass's yield): over the rebuild of EVAL
// held at its flip (holdRefoldRebuild), a default move's refold record of EVAL queues its end days,
// more than one run of the schedule's batch of two end days (refoldRunsBatch) the passes below run
// under. A pass made while a wake of its loop is owed (duty.WakeOwed), as when a change commits
// during it, folds one refold run, its first write, and begins none after it (yields): it ends
// yielded with work left, the rest of the end days queued and the rebuild building. A pass with no
// wake owed then folds the rest, each once, and flips. It logs the runs of each pass, and fails
// where either folded none. Red where a refold run begins with no check of the pass's yield: the
// pass with the wake owed folds every end day and flips.
func TestAPassWithAWakeOwedBeginsNoRefoldRunAfterItsFirst(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	rb := r.holdRefoldRebuild(t, "owed-run-build", 0)
	queued := r.queueRefold(t, rb, "", r.recordProjectRefold)
	r.batch = refoldRunsBatch
	trace := &runTrace{}
	plain := r.registry
	r.registry = r.tracedStore(t, trace)
	owed := make(chan struct{}, 1)
	owed <- struct{}{}
	report, _ := r.refreshIn(duty.WithWake(t.Context(), owed), t, &gapBatch{})
	first := trace.taken()
	var left []string
	for _, one := range r.queuedEnds(t, rb) {
		left = append(left, one.day.Format(time.DateOnly))
	}
	building := r.count(t, rebuildsBuilding)
	r.pass(t)
	r.registry = plain
	rest := trace.taken()[len(first):]
	var failures []string
	if len(first) != 1 {
		failures = append(failures, fmt.Sprintf("the pass with a wake owed folded %d refold runs (%v); want its first alone", len(first), first))
	}
	var folded []string
	for _, run := range first {
		folded = append(folded, run.days...)
	}
	if want := slices.DeleteFunc(slices.Clone(queued), func(day string) bool { return slices.Contains(folded, day) }); !slices.Equal(left, want) {
		failures = append(failures, fmt.Sprintf("the pass with a wake owed left the end days %v queued; want %v, those its run did not fold", left, want))
	}
	if !report.yielded || !report.walksLeft || building != 1 {
		failures = append(failures, fmt.Sprintf("the pass with a wake owed left yielded %t, work left %t and %d rebuilds building; want true, true and 1",
			report.yielded, report.walksLeft, building))
	}
	failures = append(failures, foldedOnce("the pass after the one with a wake owed", "", rest, left)...)
	if flipped := r.count(t, rebuildsFlipped); flipped != 1 {
		failures = append(failures, fmt.Sprintf("the pass after the one with a wake owed left %d rebuilds flipped; want the release's", flipped))
	}
	t.Logf("compared %d queued end days of EVAL's record (%v), the runs of the pass with a wake owed (%v) and of the pass after it (%v)", len(queued), queued, first, rest)
	if len(first) == 0 || len(left) == 0 || len(rest) == 0 {
		t.Errorf("compared %d runs of the pass with a wake owed, %d end days it left and %d runs after it, and the check needs some of each", len(first), len(left), len(rest))
	}
	if len(failures) > 0 {
		t.Fatalf("%d checks of the refold runs of a pass with a wake owed hold another state than the one they should:\n\t%s", len(failures), strings.Join(failures, "\n\t"))
	}
}

// TestAPassLeavesTheRefoldRunsPastItsGapToTheNextPass (the bound): over the rebuild of EVAL held at
// its flip (holdRefoldRebuild), a default move's refold record of EVAL queues its end days, more
// than one run of the schedule's batch of two end days (refoldRunsBatch) the passes below run
// under. A pass whose schedule's gap is a nanosecond, which its first refold run takes, begins no
// run after it (refresh.gap): it folds that run's end days, not all of them, leaves the rest queued,
// and the rebuild building with work left. The next pass, under the server's gap (RefresherGap),
// folds the rest, each once, and flips. It logs the runs of each pass, and fails where either
// folded none. Red with no bound: the first pass folds every end day and flips.
func TestAPassLeavesTheRefoldRunsPastItsGapToTheNextPass(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	rb := r.holdRefoldRebuild(t, "bounded-runs-build", 0)
	queued := r.queueRefold(t, rb, "", r.recordProjectRefold)
	trace := &runTrace{}
	plain := r.registry
	r.registry = r.tracedStore(t, trace)
	report := r.passUnder(ctx, t, time.Nanosecond, refoldRunsBatch, 0, &gapBatch{})
	first := trace.taken()
	var left []string
	for _, one := range r.queuedEnds(t, rb) {
		left = append(left, one.day.Format(time.DateOnly))
	}
	building := r.count(t, rebuildsBuilding)
	r.passUnder(ctx, t, RefresherGap, refoldRunsBatch, 0, &gapBatch{})
	r.registry = plain
	rest := trace.taken()[len(first):]
	var failures []string
	if len(first) != 1 {
		failures = append(failures, fmt.Sprintf("the pass whose gap its first refold run took folded %d refold runs (%v); want that first alone", len(first), first))
	}
	var folded []string
	for _, run := range first {
		folded = append(folded, run.days...)
	}
	if want := slices.DeleteFunc(slices.Clone(queued), func(day string) bool { return slices.Contains(folded, day) }); len(want) == 0 || !slices.Equal(left, want) {
		failures = append(failures, fmt.Sprintf("the pass whose gap its first refold run took left the end days %v queued; want %v, those its run did not fold, some of them", left, want))
	}
	if !report.walksLeft || building != 1 {
		failures = append(failures, fmt.Sprintf("the pass whose gap its first refold run took left work left %t and %d rebuilds building; want true and 1", report.walksLeft, building))
	}
	failures = append(failures, foldedOnce("the pass under the server's gap", "", rest, left)...)
	if flipped := r.count(t, rebuildsFlipped); flipped != 1 {
		failures = append(failures, fmt.Sprintf("the pass under the server's gap left %d rebuilds flipped; want the release's", flipped))
	}
	t.Logf("compared %d queued end days of EVAL's record (%v), the runs of the pass whose gap the first took (%v) and of the pass after it (%v)", len(queued), queued, first, rest)
	if len(first) == 0 || len(left) == 0 || len(rest) == 0 {
		t.Errorf("compared %d runs of the first pass, %d end days it left and %d runs after it, and the check needs some of each", len(first), len(left), len(rest))
	}
	if len(failures) > 0 {
		t.Fatalf("%d checks of the refold runs a pass's gap bounds hold another state than the one they should:\n\t%s", len(failures), strings.Join(failures, "\n\t"))
	}
}

// TestAnEndDayQueuedForAnEvalAndForEveryEvalIsFoldedOnceForEveryEval: over the rebuild of EVAL held
// at its flip (holdRefoldRebuild), a register write's refold record of review-latency queues the
// eval's end days, and a row of today's, one of them, stands queued for every eval of EVAL (eval
// "", no refold record's), as a write of the stored figures queues one. A pass folds today's end
// day once, in a run for every eval, and the eval's other end days, each once, in runs of the eval
// alone, none of which holds today; it leaves no row of the rebuild's queue, the eval's row of
// today and the row of every eval both dropped, and flips. It logs the runs it compared, and fails
// where none holds today. Red where a run of one eval folds its end days whatever row of every eval
// they hold: two runs fold today's end day.
func TestAnEndDayQueuedForAnEvalAndForEveryEvalIsFoldedOnceForEveryEval(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	rb := r.holdRefoldRebuild(t, "both-ways-build", 0)
	evalID := r.reviewLatency()
	queued := r.queueRefold(t, rb, evalID, r.recordLatencyRefold)
	today := refresherToday.Format(time.DateOnly)
	if !slices.Contains(queued, today) {
		t.Fatalf("the record of %s queued the end days %v, and the check needs today's, %s, among them", evalID, queued, today)
	}
	r.exec(t, "queue today's end day for every eval, as a write of the stored figures does",
		`insert into eval_rebuild_reverify (rebuild_id, project_key, family, day) values ($1, $2, $3, $4)`, rb, r.project, walkFigures, refresherToday)
	trace := &runTrace{}
	plain := r.registry
	r.registry = r.tracedStore(t, trace)
	r.pass(t)
	r.registry = plain
	runs := trace.taken()
	var failures []string
	var holding, ofEval []foldedRun
	for _, run := range runs {
		if slices.Contains(run.days, today) {
			holding = append(holding, run)
		}
		if run.eval == evalID {
			ofEval = append(ofEval, run)
		}
	}
	if len(holding) != 1 || holding[0].eval != "" {
		failures = append(failures, fmt.Sprintf("the pass folded today's end day in the runs %v; want one, of every eval", holding))
	}
	others := slices.DeleteFunc(slices.Clone(queued), func(day string) bool { return day == today })
	failures = append(failures, foldedOnce("the runs of "+evalID, evalID, ofEval, others)...)
	if left := r.queuedEnds(t, rb); len(left) != 0 {
		failures = append(failures, fmt.Sprintf("the pass left %d rows of the rebuild's queue, the first of the eval %q on %s", len(left), left[0].eval, left[0].day.Format(time.DateOnly)))
	}
	if flipped := r.count(t, rebuildsFlipped); flipped != 1 {
		failures = append(failures, fmt.Sprintf("the pass left %d rebuilds flipped; want the release's", flipped))
	}
	t.Logf("compared %d queued end days of %s (%v), today's queued for every eval too, and the %d runs of the pass (%v)", len(queued), evalID, queued, len(runs), runs)
	if len(holding) == 0 || len(ofEval) == 0 {
		t.Errorf("compared %d runs that hold today and %d runs of %s, and the check needs some of each", len(holding), len(ofEval), evalID)
	}
	if len(failures) > 0 {
		t.Fatalf("%d checks of an end day queued for an eval and for every eval hold another state than the one they should:\n\t%s", len(failures), strings.Join(failures, "\n\t"))
	}
}

// halvedRunsMost is the most end days of a run the canceller of the checks of a cancelled run's
// size (runCanceller) lets commit: it cancels every run of more.
const halvedRunsMost = 3

// halvedRunsSlack is how many passes past those the rule of the halved runs needs
// (halvedPasses) the checks of a cancelled run's size make before they fail a rebuild unflipped.
const halvedRunsSlack = 10

// halvedRun is one run of a scope's consecutive queued end days (verifyQueued) as the rule of the
// scope's size gives it (gapBatch.sizes): its end days, the size the scope stood at as it began,
// and whether a person's write cancelled it.
type halvedRun struct {
	days, size int
	cancelled  bool
}

func (h halvedRun) String() string {
	if h.cancelled {
		return fmt.Sprintf("%d, cancelled", h.days)
	}
	return fmt.Sprint(h.days)
}

// halvedPasses is the runs of each pass that fold n consecutive queued end days of one scope,
// under a pass's batch of size end days, where a person's write cancels every run of more than
// most: each run folds as many end days as the scope's size, and no more than are left; a cancel
// ends its pass and leaves the size half the cancelled run's end days, down to one, and a commit
// doubles the size, up to size.
func halvedPasses(n, size, most int) [][]halvedRun {
	var passes [][]halvedRun
	for scope := size; n > 0; {
		var pass []halvedRun
		for n > 0 {
			run := halvedRun{days: min(n, scope), size: scope}
			run.cancelled = run.days > most
			pass = append(pass, run)
			if run.cancelled {
				scope = max(run.days/2, 1)
				break
			}
			n -= run.days
			scope = min(scope*2, size)
		}
		passes = append(passes, pass)
	}
	return passes
}

// expectHalvedRuns makes passes of the rebuild rb, held at its flip (holdRefoldRebuild) with
// queued, consecutive end days its runs of kind fold of eval ("" for every eval), each pass under
// a schedule whose batch is walkBatch end days, all with one batch of the gap (gapBatch), as the
// loop gives the passes after a yielded one, and with a canceller (runCanceller) that brings a
// person's write in at the last statement of every run of more than halvedRunsMost end days,
// until the rebuild flips. A cancel leaves the next run of the scope half the end days of the one
// cancelled, down to one, and each run that commits doubles that size again, up to walkBatch
// (gapBatch.sizes); so each pass folds the runs the rule gives it (halvedPasses): the passes begin
// with runs of walkBatch, half, a quarter and an eighth of it, each cancelled, down to a run of
// halvedRunsMost end days or fewer, which commits, and each pass after it folds such a run and then
// one of twice its size, unless the queue holds no more. It checks the runs of each pass, that the
// runs that commit fold each queued end day once, that the line of each rollback names its run's
// end days and, where its scope's size was below walkBatch, that size (check_size), and no size at
// walkBatch, that no batch was held back, that a watch cancelled each write's statement, and that
// the passes flip with no end day queued. It logs the runs of each pass, and fails where it
// compared none. A rebuild still unflipped after halvedRunsSlack passes more than the rule needs
// fails it at once.
func (r *refresherRig) expectHalvedRuns(t *testing.T, recorder *logtest.Recorder, rb int64, kind, eval string, queued []string) {
	t.Helper()
	want := halvedPasses(len(queued), walkBatch, halvedRunsMost)
	r.writes = NewPersonWrites()
	canceller := &runCanceller{most: halvedRunsMost, arrival: writeArrival{writes: r.writes, guard: testwait.Context(t)}}
	plain := r.registry
	r.registry = r.tracedStore(t, canceller)
	batch := &gapBatch{}
	seen := len(recorder.Records())
	var passes [][]cancelledRun
	for r.count(t, rebuildsFlipped) == 0 {
		if len(passes) == len(want)+halvedRunsSlack {
			r.registry, r.writes = plain, nil
			t.Fatalf("%d passes left %d of the %d queued end days queued and the rebuild unflipped, where the rule of the halved runs flips it in %d passes (%v); the runs of each pass: %v",
				len(passes), len(r.queuedEnds(t, rb)), len(queued), len(want), want, passes)
		}
		before := len(canceller.taken())
		r.passUnder(t.Context(), t, RefresherGap, walkBatch, 0, batch)
		passes = append(passes, canceller.taken()[before:])
	}
	r.registry, r.writes = plain, nil
	var failures []string
	if len(passes) != len(want) {
		failures = append(failures, fmt.Sprintf("the rebuild flipped after %d passes; the rule of the halved runs wants %d", len(passes), len(want)))
	}
	var committed []foldedRun
	var began []int
	compared := 0
	for index, pass := range passes {
		var rule []halvedRun
		if index < len(want) {
			rule = want[index]
		}
		if !slices.EqualFunc(pass, rule, func(got cancelledRun, wanted halvedRun) bool {
			return len(got.days) == wanted.days && got.cancelled == wanted.cancelled
		}) {
			failures = append(failures, fmt.Sprintf("pass %d folded the runs of %v end days; the rule of the halved runs wants %v", index+1, pass, rule))
		}
		if len(pass) > 0 {
			began = append(began, len(pass[0].days))
		}
		for _, run := range pass {
			compared++
			if !run.cancelled {
				committed = append(committed, run.foldedRun)
			}
		}
	}
	failures = append(failures, foldedOnce("the runs that committed", eval, committed, queued)...)
	var cancelled []halvedRun
	for _, pass := range want {
		for _, run := range pass {
			if run.cancelled {
				cancelled = append(cancelled, run)
			}
		}
	}
	records := recorder.Records()[seen:]
	rolledBack, held := logLines(records, batchRolledBack), logLines(records, batchHeld)
	if len(held) != 0 {
		failures = append(failures, fmt.Sprintf("the passes logged %d batches held back, want none: %v", len(held), held))
	}
	if len(rolledBack) != len(cancelled) {
		failures = append(failures, fmt.Sprintf("the passes logged %d batches rolled back; the rule of the halved runs cancels %d (%v)", len(rolledBack), len(cancelled), cancelled))
	} else {
		for index, line := range rolledBack {
			run, days := cancelled[index], line["check_days"]
			size, sized := line["check_size"]
			switch {
			case line["batch"].String() != kind || line["check_walk"].String() != r.project || days.Kind() != slog.KindInt64 || days.Int64() != int64(run.days):
				failures = append(failures, fmt.Sprintf("rollback %d names the batch %q of %q and %v end days; want %q, %q and %d", index+1, line["batch"], line["check_walk"], days, kind, r.project, run.days))
			case run.size < walkBatch && (!sized || size.Kind() != slog.KindInt64 || size.Int64() != int64(run.size)):
				failures = append(failures, fmt.Sprintf("rollback %d, of a run of %d end days, names the size %v (named %t); want %d, below the pass's batch of %d", index+1, run.days, size, sized, run.size, walkBatch))
			case run.size >= walkBatch && sized:
				failures = append(failures, fmt.Sprintf("rollback %d, of a run of %d end days at the pass's batch of %d, names the size %v; want none", index+1, run.days, walkBatch, size))
			}
		}
	}
	if cancels, unwatched, stuck := canceller.arrival.counts(); cancels != len(cancelled) || unwatched != 0 || len(stuck) > 0 {
		failures = append(failures, fmt.Sprintf("a watch cancelled %d statements, %d ran under no watch and %q waited for a cancel no watch made; want %d, 0 and none",
			cancels, unwatched, stuck, len(cancelled)))
	}
	if left := r.queuedEnds(t, rb); len(left) != 0 {
		failures = append(failures, fmt.Sprintf("the passes left %d end days queued, the first %s", len(left), left[0].day.Format(time.DateOnly)))
	}
	t.Logf("compared %d queued end days, %s through %s, and %d %ss in %d passes, which began with runs of %v end days: %v; the rule of the halved runs wants %v",
		len(queued), queued[0], queued[len(queued)-1], compared, kind, len(passes), began, passes, want)
	if compared == 0 {
		t.Errorf("compared %d queued end days and no run, and the check needs some", len(queued))
	}
	if len(failures) > 0 {
		t.Fatalf("%d checks of the runs a person's write cancelled hold another state than the one they should:\n\t%s", len(failures), strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
}

// TestARefoldRunAPersonsWriteCancelledComesBackAtHalfItsSize (a cancelled run's size): over the
// rebuild of EVAL held at its flip (holdRefoldRebuild), with a reading of review-latency
// longLatencyDays days before today, a register write's refold record of review-latency queues
// more of the eval's consecutive end days than walkBatch. Passes whose schedule's batch is
// walkBatch, all with one batch of the gap, and a person's write at every refold run of more than
// halvedRunsMost end days fold them all and flip (expectHalvedRuns): the passes begin with runs of
// walkBatch, half, a quarter and an eighth of it, each cancelled, then a run of halvedRunsMost end
// days or fewer commits and the next is twice its size, and each pass after folds such a pair.
// It logs the runs of each pass, and fails where it saw none. Red with no shrink: each pass begins
// with a run of walkBatch end days, which its write cancels, and the passes leave the end days
// queued and the rebuild unflipped ("passes left ... end days queued"). Not parallel: it reads the
// default logger's records.
func TestARefoldRunAPersonsWriteCancelledComesBackAtHalfItsSize(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	r := newRefresherRig(t)
	rb := r.holdRefoldRebuild(t, "halved-runs-build", longLatencyDays)
	evalID := r.reviewLatency()
	queued := r.queueRefold(t, rb, evalID, r.recordLatencyRefold)
	if len(queued) <= walkBatch {
		t.Fatalf("the record of %s queued %d end days, and the check needs more than a batch of %d", evalID, len(queued), walkBatch)
	}
	r.expectHalvedRuns(t, recorder, rb, batchRefold, evalID, queued)
}

// TestACheckRunAPersonsWriteCancelledComesBackAtHalfItsSize: as
// TestARefoldRunAPersonsWriteCancelledComesBackAtHalfItsSize, for the check runs of a project's
// queued end days (verifyQueued), which spend the gap's batch: over the rebuild of EVAL held at its
// flip (holdRefoldRebuild), walkBatch consecutive end days of every eval of EVAL through the last
// end day stand queued, no refold record's, as a write of the stored figures queues them, as many
// as one batch of the gap gives EVAL's figures. Passes whose schedule's batch is walkBatch, all
// with that one batch, and a person's write at every check run of more than halvedRunsMost end
// days fold them all and flip, in runs that halve after each cancel and double after each commit
// (expectHalvedRuns). It logs the runs of each pass, and fails where it saw none. Red with no
// shrink: each pass begins with a check run of walkBatch end days, which its write cancels, and
// the passes leave the end days queued and the rebuild unflipped ("passes left ... end days
// queued"). Not parallel: it reads the default logger's records.
func TestACheckRunAPersonsWriteCancelledComesBackAtHalfItsSize(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	r := newRefresherRig(t)
	rb := r.holdRefoldRebuild(t, "halved-checks-build", 0)
	last := refresherToday.AddDate(0, 0, FigureLead)
	r.exec(t, "queue walkBatch end days of every eval of EVAL, as a write of the stored figures queues them", `
		insert into eval_rebuild_reverify (rebuild_id, project_key, family, day)
		select $1, $2, $3, end_day::date from generate_series($4::date, $5::date, interval '1 day') as end_day`,
		rb, r.project, walkFigures, last.AddDate(0, 0, 1-walkBatch), last)
	var queued []string
	for _, one := range r.queuedEnds(t, rb) {
		if one.project != r.project || one.eval != "" || one.refold {
			t.Fatalf("the rebuild's queue holds %s's end day %s of the eval %q, a refold record's %t, and the check needs EVAL's of every eval alone",
				one.project, one.day.Format(time.DateOnly), one.eval, one.refold)
		}
		queued = append(queued, one.day.Format(time.DateOnly))
	}
	if len(queued) != walkBatch {
		t.Fatalf("the rebuild's queue holds %d end days, and the check needs a batch of %d", len(queued), walkBatch)
	}
	r.expectHalvedRuns(t, recorder, rb, batchCheck, "", queued)
}

// wakeAt is a tracer (storetest.TracedStore) that makes a wake of the pass's loop owed, as a
// change that commits during the pass owes one: once arm has matched a statement, as the first
// statement at matches starts, it fills owed, the wake the pass's context carries (duty.WithWake).
type wakeAt struct {
	arm, at     func(pgx.TraceQueryStartData) bool
	owed        chan struct{}
	mu          sync.Mutex
	armed, owes bool
}

func (w *wakeAt) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case !w.armed:
		w.armed = w.arm(data)
	case !w.owes && w.at(data):
		w.owes = true
		w.owed <- struct{}{}
	}
	return ctx
}

func (w *wakeAt) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// fired reports whether the wake is owed.
func (w *wakeAt) fired() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.owes
}

// TestAWakeOwedBeforeARebuildWalksBatchLeavesItsScopesSize (no batch that builds nothing commits):
// over the settled delivery and Legion histories (seedHistories), a release's first pass, under a
// schedule of two days a batch and with a batch of the gap (gapBatch) whose sizes hold the scope of
// LEGION's Legion walk of the rebuild at one day, as a person's write's cancel leaves it
// (gapBatch.sizes), begins the rebuild and builds a batch of its delivery walk; and once the pass
// has touched the rebuild (touchRebuild), a wake of its loop becomes owed (duty.WakeOwed) as
// LEGION's Legion walk of the rebuild reads its first input day (legionStart), after the walk's
// check of the pass's yield and before its first batch. The walk then begins no batch (walkDays):
// the pass ends yielded, LEGION's walk still to begin, and its scope keeps its size of one day, since
// no batch of it committed. It logs what it compared, and fails where the wake came at no such read.
// Red where the walk's batch begins and stops for the wake before its first day (walkBatch): it
// builds nothing, and its scope's size doubles all the same.
func TestAWakeOwedBeforeARebuildWalksBatchLeavesItsScopesSize(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	_, legion := r.seedHistories(t)
	r.settle(t)
	r.batch = 2
	r.release("owed-walk-build")
	scope := batchScope{key: rebuildBatchKey(walkKey{family: walkLegion, project: legion.Project})}
	batch := &gapBatch{sizes: map[batchScope]int{scope: 1}}
	owed := make(chan struct{}, 1)
	wake := &wakeAt{owed: owed, arm: sqlHolds("update eval_rebuilds set updated_at = now() where id = $1"),
		at: func(data pgx.TraceQueryStartData) bool {
			return strings.Contains(data.SQL, "select min(closed_at) from issue_facts where project_key = $1") && len(data.Args) > 0 && data.Args[0] == legion.Project
		}}
	plain := r.registry
	r.registry = r.tracedStore(t, wake)
	report, _ := r.refreshIn(duty.WithWake(t.Context(), owed), t, batch)
	r.registry = plain
	if !wake.fired() {
		t.Fatalf("the release's first pass read no first input day of %s's Legion walk once it had touched the rebuild, and the check needs the wake owed as it does", legion.Project)
	}
	var failures []string
	deliveryNext, deliveryRebuilding := r.rebuildNext(t, walkDelivery, "")
	if !deliveryRebuilding || deliveryNext == nil {
		failures = append(failures, fmt.Sprintf("the pass left the rebuild's delivery walk at %s, rebuilding %t; the check needs a batch of it built before the wake",
			nextText(deliveryNext), deliveryRebuilding))
	}
	legionNext, legionRebuilding := r.rebuildNext(t, walkLegion, legion.Project)
	if !legionRebuilding || legionNext != nil {
		failures = append(failures, fmt.Sprintf("the pass left the rebuild's Legion walk of %s at %s, rebuilding %t; want it still to begin", legion.Project, nextText(legionNext), legionRebuilding))
	}
	if !report.yielded {
		failures = append(failures, "the pass whose wake became owed before the Legion walk's batch did not end yielded")
	}
	size := batch.sized(scope, r.batch)
	if size != 1 {
		failures = append(failures, fmt.Sprintf("the scope of %s's Legion walk of the rebuild stands at %d days after the pass; want 1, the size the cancel left it at, since no batch of it built a day",
			legion.Project, size))
	}
	t.Logf("compared the rebuild's delivery walk at %s, %s's Legion walk at %s, the pass yielded %t and the size of that walk's scope, %d days of the pass's %d",
		nextText(deliveryNext), legion.Project, nextText(legionNext), report.yielded, size, r.batch)
	if len(failures) > 0 {
		t.Fatalf("%d checks of a rebuild's walk stopped by a wake before its batch hold another state than the one they should:\n\t%s", len(failures), strings.Join(failures, "\n\t"))
	}
}
