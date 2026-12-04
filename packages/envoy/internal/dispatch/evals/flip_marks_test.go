package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/testwait"
)

// flip_marks_test.go holds the checks of what the flip's first transaction (T0) lays over the
// stored figures of a cut a write marked before it (rebuild_apply.go, markStagedCuts): T0 points
// every mark it writes at its staging, whatever the mark's generation; that staging holds every
// write made since the rebuild folded the cut, a default move and a register write by their refold
// records (recordMovedRefolds, recordDefinitionRefold, queueRefolds); and from T0's commit no read
// lays a form 3 staging that committed before it, nor does that staging's merge write anything.

// reverifyRead is the statement a pass's check run reads its rebuild's queue by (readQueued), the
// first time in a pass (verifyQueued) its read of the delivery and Legion days: ahead of its queue of
// the refold records a write left since the pass began (queueRefolds) and of its fold of the end
// days queued, after the pass's refold of the stale cuts (refoldStaleCuts). A write made as it
// starts is folded into the flip's staging in the same pass, and its marks stand when T0 meets them.
const reverifyRead = `from eval_rebuild_reverify where rebuild_id = $1 and family = any($2)`

// wholeBatch is a pass's batch that holds every day and end day of the checks' histories, so the
// pass whose check run a write's refold record reaches folds every end day the record queues and
// flips in that pass.
const wholeBatch = 400

// oldReadingDays is how many days before today writeOldReading logs its reading, and
// seedOldPierPullRequest merges its pull request: before every day the first paint of a cut reads
// (firstPaintOf: its oldest range is 85 days long and ends 170 days before today, so it holds no day
// before the 255th), so the stored figures of that day and of the ranges that hold it are folded
// by no first paint, and neither a write's staged first paints nor their merge into the stored
// figures, whose triggers queue the end days they write for the rebuild, reach them.
const oldReadingDays = 300

// holdBeforeFlip makes passes of r's release until the first that reaches its flip's first
// transaction (T0), and holds that transaction back for a person's write (holdFlip) signalled as the
// pass reads the cuts T0 marks (stagedMarksRead), as the hub's handler of a save signals one: the
// rebuild has walked, folded and checked every day and end day, and stands building, its flip left
// to a later pass. It fails the test where 100 passes reach no flip, or the rebuild does not stand
// building after it.
func (r *refresherRig) holdBeforeFlip(t *testing.T) {
	t.Helper()
	plain, writes := r.registry, r.writes
	r.writes = NewPersonWrites()
	held := false
	r.registry = r.tracedStore(t, &beforeStatement{marker: stagedMarksRead, do: func() {
		held = true
		r.writes.Note(delivery.SettingsChannel)("")
	}})
	for passes := 0; !held; passes++ {
		if passes == 100 {
			t.Fatal("100 passes of the release reached no flip")
		}
		r.pass(t)
	}
	r.registry, r.writes = plain, writes
	if building, flipped := r.count(t, rebuildsBuilding), r.count(t, rebuildsFlipped); building != 1 || flipped != 0 {
		t.Fatalf("the pass held back for a person's write left %d rebuilds building and %d flipped, and the check needs the release's building", building, flipped)
	}
}

// flippedRebuildID is the rebuild that flipped; it fails the test where not one did.
func (r *refresherRig) flippedRebuildID(t *testing.T) int64 {
	t.Helper()
	if flipped := r.count(t, rebuildsFlipped); flipped != 1 {
		t.Fatalf("%d rebuilds flipped, and the check needs the release's one", flipped)
	}
	var rb int64
	if err := r.database.Pool.QueryRow(t.Context(), `select id from eval_rebuilds where state = 'flipped'`).Scan(&rb); err != nil {
		t.Fatalf("read the flipped rebuild: %v", err)
	}
	return rb
}

// flipMark is what a cut's mark lays over its stored figures: its generation, whether it lays the
// staging of the flip it is read for (staged_rebuild that rebuild at the mark's own generation:
// flipLaid, stagedOf), and the staging of a commit's first paints it points at (painted), nil for
// none.
type flipMark struct {
	generation int64
	flip       bool
	painted    *int64
}

func (m flipMark) String() string {
	painted := "none"
	if m.painted != nil {
		painted = fmt.Sprint(*m.painted)
	}
	return fmt.Sprintf("generation %d, laying the flip's staging %t, pointing at the staging %s", m.generation, m.flip, painted)
}

// flipMarks is the flipMark of every mark, by cut, for the flip of rb.
func (r *refresherRig) flipMarks(t *testing.T, rb int64) map[staleCut]flipMark {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(), `
		select project_key, repo, generation, coalesce(staged_rebuild = $1 and staged_generation = generation, false), painted
		from eval_figure_cuts_stale`, rb)
	if err != nil {
		t.Fatalf("read the marks: %v", err)
	}
	marks := map[staleCut]flipMark{}
	var cut staleCut
	var generation int64
	var flip bool
	var painted *int64
	if _, err := pgx.ForEachRow(rows, []any{&cut.project, &cut.repo, &generation, &flip, &painted}, func() error {
		mark := flipMark{generation: generation, flip: flip}
		if painted != nil {
			mark.painted = new(*painted)
		}
		marks[cut] = mark
		return nil
	}); err != nil {
		t.Fatalf("read the marks: %v", err)
	}
	return marks
}

// flipStagingFailures lays every figure the rebuild rb staged of project (eval_rebuild_range_figures,
// eval_rebuild_day_figures) over stored, the stored figures: one to make or update in place of the
// stored row of its key, and one to delete in place of none. It compares what that lays of project,
// bit for bit (figureRow.same), with truth (truthFigures, the fold of the day rows that stand under
// the definitions and the defaults that stand): the state the flip's staging holds from T0's commit,
// whose batches write it into the stored figures. It answers the failures, a few of each kind, and
// how many staged figures it laid.
func (r *refresherRig) flipStagingFailures(t *testing.T, what string, rb int64, project string, stored, truth map[string]figureRow) ([]string, int) {
	t.Helper()
	ctx := t.Context()
	ours := func(line string) bool {
		return strings.HasPrefix(line, "range "+project+" ") || strings.HasPrefix(line, "day "+project+" ")
	}
	laid := map[string]figureRow{}
	for line, row := range stored {
		if ours(line) {
			laid[line] = row
		}
	}
	staged := 0
	lay := func(op, line string, row figureRow) {
		staged++
		if op == "d" {
			delete(laid, line)
			return
		}
		laid[line] = row
	}
	ranges, err := r.database.Pool.Query(ctx, `
		select op, repo, deploy_repo, days, end_day, eval_id, fold_key, figures, oldest_updated_at
		from eval_rebuild_range_figures where rebuild_id = $1 and project_key = $2`, rb, project)
	if err != nil {
		t.Fatalf("%s: read the staged range figures of %s: %v", what, project, err)
	}
	var op, repo, deployRepo, evalID string
	var days int
	var day time.Time
	var key, stamp *int64
	var figures []byte
	var oldest *time.Time
	if _, err := pgx.ForEachRow(ranges, []any{&op, &repo, &deployRepo, &days, &day, &evalID, &key, &figures, &oldest}, func() error {
		row := figureRow{figures: slices.Clone(figures)}
		if key != nil {
			row.foldKey = *key
		}
		if oldest != nil {
			row.oldest = oldest.UTC()
		}
		lay(op, rangeLine(project, repo, deployRepo, days, day.UTC(), evalID), row)
		return nil
	}); err != nil {
		t.Fatalf("%s: read the staged range figures of %s: %v", what, project, err)
	}
	dayRows, err := r.database.Pool.Query(ctx, `
		select op, repo, deploy_repo, day, eval_id, fold_key, figures, rows_stamp
		from eval_rebuild_day_figures where rebuild_id = $1 and project_key = $2`, rb, project)
	if err != nil {
		t.Fatalf("%s: read the staged day figures of %s: %v", what, project, err)
	}
	if _, err := pgx.ForEachRow(dayRows, []any{&op, &repo, &deployRepo, &day, &evalID, &key, &figures, &stamp}, func() error {
		row := figureRow{figures: slices.Clone(figures)}
		if key != nil {
			row.foldKey = *key
		}
		if stamp != nil {
			row.stamp = *stamp
		}
		lay(op, dayFigureLine(project, repo, deployRepo, day.UTC(), evalID), row)
		return nil
	}); err != nil {
		t.Fatalf("%s: read the staged day figures of %s: %v", what, project, err)
	}
	var wrong []string
	for _, line := range slices.Sorted(maps.Keys(truth)) {
		if !ours(line) {
			continue
		}
		if row, held := laid[line]; !held {
			wrong = append(wrong, "missing "+line)
		} else if !row.same(truth[line]) {
			wrong = append(wrong, fmt.Sprintf("stale %s (fold key %d, the fold's %d)", line, row.foldKey, truth[line].foldKey))
		}
	}
	for _, line := range slices.Sorted(maps.Keys(laid)) {
		if _, held := truth[line]; !held {
			wrong = append(wrong, "extra "+line)
		}
	}
	if len(wrong) == 0 {
		return nil, staged
	}
	failures := []string{fmt.Sprintf("%s: %d figures of %s the flip's staging lays over the stored ones are not the fold of the day rows that stand, of the %d staged", what, len(wrong), project, staged)}
	for _, line := range wrong[:min(len(wrong), 8)] {
		failures = append(failures, what+": "+line)
	}
	return failures, staged
}

// TestACutMarkedBeforeTheFlipsFirstTransactionAnswersTheNewStateFromItsCommit (part 1 of the flip's
// fix): over the batched flip's history (seedFlipHistory: the main delivery project's newest
// deploy-frequency row moved and its figures folded from it, every stored figure of LEGION under
// another fold key), a release rebuilds both projects. As the pass that flips reads the cuts its
// first transaction (T0) marks (stagedMarksRead), after the pass's refold, two writes mark cuts T0
// marks too, each leaving its first paint owed, as a readings write past its bound, a new fold key
// or the rename pass leaves a mark (markStaleCuts): the first marks the main project's own cut and
// LEGION's, the second the main project's own cut again, at generation 2. A read then, of the first
// paint of every stored cut (flipPaintReads), in one snapshot as the eval list reads
// (snapshotPaints), states every eval from the stored figures, bit for bit as the read before the
// release. T0 marks each of the two cuts at its next generation and points it at its staging
// (staged_rebuild at the mark's own generation), whatever generation the mark held. From its commit
// every first paint states the fold of the day rows that stand (the eval list's DayWindowIn), from
// the stored figures with the flip's staging laid over them, some of them other values than before
// the flip, and the same after each batch of the apply (applyAllStaged); once every batch has
// committed every stored figure is the fold of the rows that stand. It logs the writes, marked cuts
// and answers it compared, and fails where any is none. Red where T0 points only marks of
// generation 1 at its staging, as at b54ec8d0: the main project's own cut, marked before T0, states
// the figures folded from the moved row from T0's commit until its batch.
func TestACutMarkedBeforeTheFlipsFirstTransactionAnswersTheNewStateFromItsCommit(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	h := r.seedFlipHistory(t)
	cuts, reads, plain := h.cuts, h.paint, r.registry
	entries := r.entriesOf(t, cuts)
	before := snapshotPaints(t, "before the release", plain, cuts, reads, entries)
	expectPaints(t, "before the release", before, nil)
	own, legion := staleCut{project: h.main}, staleCut{project: h.legion}
	writes := []map[staleCut][]string{
		{own: {EvalID(h.main, SlugDeployFrequency)}, legion: {EvalID(h.legion, legionDaySlugs[0])}},
		{own: {EvalID(h.main, SlugPROpenToMerge)}},
	}
	var failures []string
	compared := 0
	marked := map[staleCut]int64{}
	r.registry = r.tracedStore(t, &beforeStatement{marker: stagedMarksRead, do: func() {
		for index, marks := range writes {
			tx, err := r.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin marking write %d: %v", index+1, err)
			}
			written, err := markStaleCuts(ctx, tx, marks)
			if err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("marking write %d: %v", index+1, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit marking write %d: %v", index+1, err)
			}
			for cut, mark := range written {
				marked[cut] = mark.generation
			}
		}
		what := "once two writes marked cuts, before the flip's first transaction"
		got := snapshotPaints(t, what, plain, cuts, reads, entries)
		failures = append(failures, paintFailures(what, got, &before)...)
		compared += len(got.stated)
	}})
	r.release("marked-before-flip-build")
	rb := r.flipRelease(t, func(int) {})
	r.registry = plain
	if marked[own] != 2 || marked[legion] != 1 {
		t.Fatalf("before the flip's first transaction the writes left the marks %v, and the check needs the main project's own cut at generation 2 and LEGION's at 1", marked)
	}
	marks := r.flipMarks(t, rb)
	what := "once the flip's first transaction committed"
	flipped := snapshotPaints(t, what, plain, cuts, reads, entries)
	failures = append(failures, paintFailures(what, flipped, nil)...)
	compared += len(flipped.stated)
	moved := 0
	for key, stated := range flipped.stated {
		if stated != before.stated[key] {
			moved++
		}
	}
	if moved == 0 {
		failures = append(failures, "no first paint states other values once the flip's first transaction committed, so the state before the flip is told from none after it")
	}
	for _, cut := range slices.SortedFunc(maps.Keys(marked), compareStaleCuts) {
		if mark := marks[cut]; mark.generation != marked[cut]+1 || !mark.flip {
			failures = append(failures, fmt.Sprintf("the flip's first transaction left %s's cut %q, marked at generation %d before it, at %s, and the check needs generation %d laying its staging",
				cut.project, cut.repo, marked[cut], mark, marked[cut]+1))
		}
	}
	batches, fellBack := r.applyAllStaged(t, func(what string) {
		got := snapshotPaints(t, what, plain, cuts, reads, entries)
		failures = append(failures, paintFailures(what, got, &flipped)...)
		compared += len(got.stated)
	})
	if left := r.staleMarks(t); len(left) != 0 {
		failures = append(failures, fmt.Sprintf("the batches left %d cuts marked", len(left)))
	}
	t.Logf("compared %d writes (2 marking writes before the flip's first transaction, that transaction, and the %d batches of its apply, %d of them folded from the rows), %d cuts marked before it of the %d it marked, and %d answers of the first paints of %d cuts; %d answers moved at its commit",
		3+batches, batches, fellBack, len(marked), len(marks), compared, len(cuts), moved)
	if len(marked) == 0 || len(marks) == 0 || compared == 0 {
		t.Errorf("compared %d cuts marked before the flip, %d marks and %d answers, and the check needs some of each", len(marked), len(marks), compared)
	}
	if len(failures) > 0 {
		t.Fatalf("%d first paints or marks of the cuts marked before the flip's first transaction hold another state than the one they should:\n\t%s", len(failures),
			strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
	expectTruth(t, "once every batch committed", r.storedFigures(t), r.truthFigures(t))
}

// seedOldPierPullRequest writes, beside seedPierAndQuay's history, a pull request of acme/quay that
// names PIER-2 alone, a second issue of PIER that owns no repository, merged oldReadingDays days
// before today: QUAY counts it through the repository, and PIER none, until PIER's default moves to
// acme/quay. The stored ranges that hold its day end on days no first paint holds.
func seedOldPierPullRequest(t *testing.T, r *refresherRig) {
	t.Helper()
	day := refresherToday.AddDate(0, 0, -oldReadingDays)
	r.exec(t, "the second issue", `insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		values ('PIER-2', 'PIER', 2, 'Older pier work', 'in_progress', '00000002', '{"kind":"system","id":"default-repository-test"}', $1)`,
		day.AddDate(0, 0, -1))
	r.exec(t, "PIER's next issue number", `update projects set next_number = 3 where key = 'PIER'`)
	if err := delivery.UpsertPullRequest(t.Context(), r.database.Pool, delivery.DeliveryPullRequest{
		Repo: quayRepo, Number: 2, Title: "PIER-2: an older change of the pier", URL: "https://github.com/" + quayRepo + "/pull/2", Author: "dev-ana",
		CreatedAt: new(day.Add(8 * time.Hour)), MergedAt: new(day.Add(9 * time.Hour)), Sessions: []string{},
		Attribution: &delivery.AttributionInputs{TitleKeys: []string{"PIER-2"}, CitedIssues: []string{}, BranchKeys: []string{}, CommitKeys: []string{},
			BodyTrailerKeys: []string{}, CommitTrailerKeys: []string{}},
	}); err != nil {
		t.Fatalf("write %s#2: %v", quayRepo, err)
	}
}

// TestADefaultMoveAfterTheRebuildsFoldIsFoldedIntoTheFlipsStaging (the default move's refold
// record): over seedPierAndQuay's history and an older pull request of acme/quay naming PIER-2
// (seedOldPierPullRequest), settled, every stored figure of PIER and QUAY is put under another fold
// key (foldOtherwise), so a release's rebuild stages every one of them. The release's passes walk,
// fold and check the rebuild, and its first pass to reach the flip holds T0 back for a person's write
// (holdBeforeFlip). PIER's default then moves to acme/quay, which a page alone publishes
// (pageAlone): its commit marks at least three cuts of the two projects, stages and merges their
// first paints (precommit.go) and records each project for the rebuild to fold again, and a short
// transaction after it queues every end day of each from the earliest first end day of the rows it
// reads after the move, of its stored figures and of its staged ones (recordMovedRefolds,
// queueRefolds, refoldStart): QUAY, which reads the older pull request's rows no more, from the
// first end day of its figures. T0 then commits before any batch of the refold of the move's marks:
// the flip's part of a pass alone (finishRebuild), with a batch that holds every end day
// (wholeBatch), its check run folding the queued end days and its flip marking each cut the move
// marked at its next generation, laying its staging. From T0's commit: the flip's staging of each
// project, laid over the stored figures, is bit for bit the fold of the day rows that stand under the
// moved selection (flipStagingFailures, truthFigures); every first paint of the cuts the move marked
// (flipPaintReads), in one snapshot as the eval list reads, states the fold of the day rows that
// stand (DayWindowIn), from the stored figures, some of them other values than before the move; the
// same after each batch of the apply; and once every batch has committed every stored figure is the
// fold of the rows that stand. It logs the writes, marked cuts and answers it compared, and fails
// where any is none. Red where the move's page commit records no refold record: the flip's staging
// of the ranges that hold the older pull request's day, which no first paint holds, keeps the
// selection from before the move, and its batches write it into the stored figures. Red too where
// the queue takes each project's end days from the first row it reads alone (figuresStart, as
// before the fix): QUAY's figures of the days before its first row after the move stand in the
// flip's staging as the selection before the move folded them.
func TestADefaultMoveAfterTheRebuildsFoldIsFoldedIntoTheFlipsStaging(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	seedPierAndQuay(t, r)
	seedOldPierPullRequest(t, r)
	r.settle(t)
	projects := []string{"PIER", "QUAY"}
	for _, project := range projects {
		r.foldOtherwise(t, project)
	}
	plain := r.registry
	r.release("moved-before-flip-build")
	r.holdBeforeFlip(t)
	var candidates []staleCut
	for _, cut := range r.paintCuts(t) {
		if slices.Contains(projects, cut.project) {
			candidates = append(candidates, cut)
		}
	}
	through := r.figuresFolded(t)["PIER"]
	reads := flipPaintReads(through)
	before := snapshotPaints(t, "before the move", plain, candidates, reads, r.entriesOf(t, candidates))

	r.exec(t, "move PIER's default repository", `update projects set default_repo = $1 where key = 'PIER'`, quayRepo)
	r.pageAlone(t)
	moveMarks := r.staleMarks(t)
	if len(moveMarks) < 3 {
		t.Fatalf("the move marked %v, and the check needs at least three cuts", slices.SortedFunc(maps.Keys(moveMarks), compareStaleCuts))
	}
	cuts := slices.SortedFunc(maps.Keys(moveMarks), compareStaleCuts)
	queued := r.count(t, `select count(*) from eval_rebuild_reverify q join eval_rebuilds b on b.id = q.rebuild_id and b.state = 'building'
		where q.family = $1 and q.project_key = any($2)`, walkFigures, projects)

	pass := r.registry.newRefresh(r.build, r.now, wholeBatch)
	if err := pass.load(ctx, r.seeds); err != nil {
		t.Fatalf("load the flip's pass: %v", err)
	}
	rebuilding, err := r.registry.readRebuild(ctx)
	if err != nil || rebuilding == nil {
		t.Fatalf("read the rebuild that is building: %v (%v)", rebuilding, err)
	}
	pass.batched, pass.rebuilding = &gapBatch{}, rebuilding
	if _, err := pass.finishRebuild(ctx, false); err != nil {
		t.Fatalf("the flip's part of a pass: %v", err)
	}
	rb := r.flippedRebuildID(t)

	var failures []string
	truth, stored := r.truthFigures(t), r.storedFigures(t)
	laid := 0
	for _, project := range projects {
		wrong, staged := r.flipStagingFailures(t, "once the flip's first transaction committed", rb, project, stored, truth)
		failures, laid = append(failures, wrong...), laid+staged
	}
	marks := r.flipMarks(t, rb)
	for _, cut := range cuts {
		if mark := marks[cut]; mark.generation != moveMarks[cut].generation+1 || !mark.flip {
			failures = append(failures, fmt.Sprintf("the flip's first transaction left %s's cut %q, which the move marked at generation %d, at %s, and the check needs generation %d laying its staging",
				cut.project, cut.repo, moveMarks[cut].generation, mark, moveMarks[cut].generation+1))
		}
	}
	entries := r.entriesOf(t, cuts)
	what := "once the flip's first transaction committed"
	flipped := snapshotPaints(t, what, plain, cuts, reads, entries)
	failures = append(failures, paintFailures(what, flipped, nil)...)
	compared := len(flipped.stated)
	moved := 0
	for key, stated := range flipped.stated {
		if was, held := before.stated[key]; held && stated != was {
			moved++
		}
	}
	if moved == 0 {
		failures = append(failures, "no first paint of a cut the move marked states other values than before the move, so the moved selection is told from the one before it nowhere")
	}
	batches, fellBack := r.applyAllStaged(t, func(what string) {
		got := snapshotPaints(t, what, plain, cuts, reads, entries)
		failures = append(failures, paintFailures(what, got, &flipped)...)
		compared += len(got.stated)
	})
	if left := r.staleMarks(t); len(left) != 0 {
		failures = append(failures, fmt.Sprintf("the batches left %d cuts marked", len(left)))
	}
	t.Logf("compared %d writes (the move's page commit, the queue of its %d end days, the flip's first transaction and the %d batches of its apply, %d of them folded from the rows), %d cuts the move marked, %d staged figures laid over the stored ones, and %d answers of first paints; the move moved %d answers",
		3+batches, queued, batches, fellBack, len(cuts), laid, compared, moved)
	if len(cuts) == 0 || laid == 0 || compared == 0 {
		t.Errorf("compared %d marked cuts, %d staged figures and %d answers, and the check needs some of each", len(cuts), laid, compared)
	}
	if len(failures) > 0 {
		t.Fatalf("%d staged figures, marks or first paints of the cuts the move marked before the flip's first transaction hold another state than the one they should:\n\t%s", len(failures),
			strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
	expectTruth(t, "once every batch committed", r.storedFigures(t), r.truthFigures(t))
}

// writeOldReading logs one reading of EVAL's review-latency (seedLoggedQuantile), of the project's
// own rows, oldReadingDays days before today.
func (r *refresherRig) writeOldReading(t *testing.T) {
	t.Helper()
	reading := row(t, map[string]any{"series": "minutes", "row_kind": "review", "row_key": "old", "value": 40.0,
		"measured_at": refresherToday.AddDate(0, 0, -oldReadingDays).Add(9 * time.Hour)})
	if _, err := r.registry.WriteReadings(t.Context(), Batch{Project: r.project, Slug: "review-latency", Rows: []json.RawMessage{reading}, Caller: alice, BuiltBy: r.build}); err != nil {
		t.Fatalf("log review-latency's reading of %d days before today: %v", oldReadingDays, err)
	}
}

// registerLatencyAgg is the register write of EVAL's review-latency (seedLoggedQuantile) that folds
// its minutes by agg, which moves its fold key.
func (r *refresherRig) registerLatencyAgg(agg string) Registration {
	return Registration{Project: r.project, Slug: "review-latency", Caller: alice, BuiltBy: r.build,
		Series: []SeriesChange{{Series: "minutes", SeriesComputationChange: SeriesComputationChange{Agg: Set(agg)}}}}
}

// TestARegisterWriteDuringTheRebuildIsFoldedIntoTheFlipsStagingUnderItsNewDefinition (part 2 of the
// flip's fix, the register write's refold record): over EVAL's Legion history and its logged
// review-latency (seedLegionEval, seedLoggedQuantile), with a reading of it oldReadingDays days
// before today (writeOldReading), settled, every stored figure of EVAL is put under another fold
// key (foldOtherwise), so a release's rebuild stages every one of them, review-latency's folded by
// its quantile. The first pass of the release to reach the flip holds T0 back for a person's write
// (holdBeforeFlip). As the next pass's check run reads its queue (reverifyRead), after the pass's
// refold, a register write folds review-latency's minutes by their largest value, which moves its
// fold key: it marks the eval's two cuts, the project's own and acme/web's, stages and merges their
// first paints, and records the project for the rebuild to fold again (recordDefinitionRefold). The
// check run queues the record's end days (queueRefolds), every one from the eval's first, folds them
// with a batch that holds them all (wholeBatch), and the pass flips. From T0's commit: the flip's
// staging of EVAL, laid over the stored figures, is bit for bit the fold of the day rows that stand
// under the definitions that stand, review-latency's by its largest value (flipStagingFailures);
// T0 marks both cuts again, laying its staging; every first paint of both cuts (stagingReads), in
// one snapshot as the eval list reads, states the fold of the day rows that stand (DayWindowIn), from
// the stored figures, review-latency's other values than before the release; the same after each
// batch of the apply; and once every batch has committed every stored figure is the fold of the rows
// that stand. It logs the writes, marked cuts and answers it compared, and fails where any is none.
// Red where the register write records no refold record: the flip's staging of the ranges that hold
// the older reading's day, which no first paint holds and so no merge of the write's staging
// queues, keeps review-latency's quantile, and its batches write it into the stored figures.
func TestARegisterWriteDuringTheRebuildIsFoldedIntoTheFlipsStagingUnderItsNewDefinition(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	r.seedLegionEval(t)
	r.seedLoggedQuantile(t)
	r.writeOldReading(t)
	r.settle(t)
	r.foldOtherwise(t, r.project)
	evalID, through := EvalID(r.project, "review-latency"), r.figuresFolded(t)[r.project]
	cuts, reads, plain := r.stagingCuts(), stagingReads(through), r.registry
	before := snapshotPaints(t, "before the release", plain, cuts, reads, r.entriesOf(t, cuts))
	r.release("redefined-before-flip-build")
	r.holdBeforeFlip(t)
	wrote := false
	r.registry = r.tracedStore(t, &beforeStatement{marker: reverifyRead, do: func() {
		registered, err := plain.Register(ctx, r.registerLatencyAgg(AggMax))
		if err != nil || !registered.Wrote {
			t.Fatalf("fold review-latency's minutes by their largest value: %+v (%v)", registered, err)
		}
		wrote = true
	}})
	r.batch = wholeBatch
	r.pass(t)
	r.registry, r.batch = plain, walkBatch
	if !wrote {
		t.Fatal("the pass after the held flip ran no check run, and the check needs the register write as one begins")
	}
	rb := r.flippedRebuildID(t)

	var failures []string
	if records := r.count(t, `select count(*) from eval_rebuild_reverify where family = $1`, refoldFamily); records != 0 {
		failures = append(failures, fmt.Sprintf("%d refold records stand once the flip's first transaction committed", records))
	}
	wrong, laid := r.flipStagingFailures(t, "once the flip's first transaction committed", rb, r.project, r.storedFigures(t), r.truthFigures(t))
	failures = append(failures, wrong...)
	marks := r.flipMarks(t, rb)
	for _, cut := range cuts {
		if mark := marks[cut]; !mark.flip {
			failures = append(failures, fmt.Sprintf("the flip's first transaction left %s's cut %q at %s, and the check needs it laying its staging", cut.project, cut.repo, mark))
		}
	}
	entries := r.entriesOf(t, cuts)
	what := "once the flip's first transaction committed"
	flipped := snapshotPaints(t, what, plain, cuts, reads, entries)
	failures = append(failures, paintFailures(what, flipped, nil)...)
	compared := len(before.stated) + len(flipped.stated)
	moved := movedAnswers(flipped, before, evalID)
	if moved == 0 {
		failures = append(failures, "no first paint of "+evalID+" states other values than before the release, so its new definition is told from the one before it nowhere")
	}
	batches, fellBack := r.applyAllStaged(t, func(what string) {
		got := snapshotPaints(t, what, plain, cuts, reads, entries)
		failures = append(failures, paintFailures(what, got, &flipped)...)
		compared += len(got.stated)
	})
	if left := r.staleMarks(t); len(left) != 0 {
		failures = append(failures, fmt.Sprintf("the batches left %d cuts marked", len(left)))
	}
	t.Logf("compared %d writes (the register write, the flip's first transaction and the %d batches of its apply, %d of them folded from the rows), %d cuts it marked, %d staged figures laid over the stored ones, and %d answers of first paints; %d answers of %s moved",
		2+batches, batches, fellBack, len(cuts), laid, compared, moved, evalID)
	if laid == 0 || compared == 0 {
		t.Errorf("compared %d staged figures and %d answers, and the check needs some of each", laid, compared)
	}
	if len(failures) > 0 {
		t.Fatalf("%d staged figures, marks or first paints of the register write's cuts hold another state than the one they should:\n\t%s", len(failures),
			strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
	expectTruth(t, "once every batch committed", r.storedFigures(t), r.truthFigures(t))
}

// foldStagingAsThePreviousRelease puts the staged first paints of evalID that the staging holds in
// the form a fold by the previous release's definition gives them, as addStoredSeries and
// foldOtherwise put the stored ones: each staged range figure to make or update holds series too,
// with one statistic, and each staged figure of the eval to make or update is under another fold
// key. The rows each was staged against (held and was_*) stand as they were. It answers how many
// range figures it put so.
func (r *refresherRig) foldStagingAsThePreviousRelease(t *testing.T, staging int64, evalID, series string) int {
	t.Helper()
	type staged struct {
		project, repo, deployRepo string
		days                      int32
		end                       string
		figures                   []byte
	}
	rows, err := r.database.Pool.Query(t.Context(), `
		select project_key, repo, days, end_day::text, deploy_repo, figures from eval_rebuild_range_figures
		where rebuild_id = $1 and eval_id = $2 and op = 'u'`, staging, evalID)
	if err != nil {
		t.Fatalf("read the staged range figures of %s: %v", evalID, err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (staged, error) {
		var one staged
		return one, row.Scan(&one.project, &one.repo, &one.days, &one.end, &one.deployRepo, &one.figures)
	})
	if err != nil {
		t.Fatalf("read the staged range figures of %s: %v", evalID, err)
	}
	one := 1.0
	for _, row := range held {
		folded, via, err := decodeFigures(row.figures)
		if err != nil {
			t.Fatalf("decode a staged range figure of %s: %v", evalID, err)
		}
		folded[series] = Statistics{"value": &one}
		r.exec(t, "put a staged range figure in the previous release's form", `
			update eval_rebuild_range_figures set figures = $8, fold_key = fold_key + 1
			where rebuild_id = $1 and project_key = $2 and repo = $3 and days = $4 and end_day = $5::date and eval_id = $6 and deploy_repo = $7
		`, staging, row.project, row.repo, row.days, row.end, evalID, row.deployRepo, encodeFigures(folded, via))
	}
	r.exec(t, "put the staged day figures under another fold key", `update eval_rebuild_day_figures set fold_key = fold_key + 1 where rebuild_id = $1 and eval_id = $2 and op = 'u'`,
		staging, evalID)
	return len(held)
}

// previousReleaseFailures checks got, a read of first paints over which a staging of evalID that
// the previous release's definition folded lies (foldStagingAsThePreviousRelease): every answer is
// read from the stored figures, none from the day rows; every eval but evalID states the fold of
// its day rows; and every answer of evalID states the series the staging holds, series among them,
// by the definition that folded them (StoredFigures.storedListing). It answers the failures and
// how many answers of evalID state series.
func previousReleaseFailures(t *testing.T, what string, got paintStates, evalID, series string) ([]string, int) {
	t.Helper()
	var failures []string
	for _, key := range slices.Sorted(maps.Keys(got.stated)) {
		switch {
		case !got.fromFigures[key]:
			failures = append(failures, fmt.Sprintf("%s: the read of %s states it from the day rows", what, key))
		case strings.HasSuffix(key, ": "+evalID):
		case got.stated[key] != got.folded[key]:
			failures = append(failures, fmt.Sprintf("%s: the read of %s states it otherwise than the fold of its day rows", what, key))
		}
	}
	held := answersSeries(t, got, evalID, series)
	stating := 0
	for _, key := range slices.Sorted(maps.Keys(held)) {
		if held[key] {
			stating++
		} else {
			failures = append(failures, fmt.Sprintf("%s: the read of %s states no %s series, which the staging laid over it holds", what, key, series))
		}
	}
	if len(held) == 0 {
		failures = append(failures, fmt.Sprintf("%s: no read states %s", what, evalID))
	}
	return failures, stating
}

// TestARegisterWritesStagingUnmergedAtTheFlipLeavesEveryReadInOneState (part 3 of the flip's fix):
// over EVAL's Legion history and its logged review-latency (seedLegionEval, seedLoggedQuantile),
// settled, every stored figure of EVAL is put under another fold key and review-latency's stored
// ranges hold a series its definition no longer lists (foldOtherwise, addStoredSeries), as the
// previous release's definition folded them, so a release's rebuild stages every one. The first
// pass of the release to reach the flip holds T0 back for a person's write (holdBeforeFlip). As the
// next pass's check run reads its queue (reverifyRead), a register write folds review-latency's
// minutes by their largest value: it stages the first paint of the eval's two cuts, the project's
// own and acme/web's, points their marks at that staging and records the project for the rebuild,
// and is held at the first statement of its merge (mergeCutsRead), so the staging stands unmerged.
// Its staged first paints are put in the form the previous release's fold gives them
// (foldStagingAsThePreviousRelease), as a register write served by a process of that release
// during the roll stages them. Every read of the first paint of both cuts (stagingReads), each in
// one snapshot as the eval list reads (snapshotPaints), is in one state on R4's definition for its
// moment, every eval from the stored figures and none from the day rows:
//   - before T0, the staging laid over the stored figures: review-latency by the previous release's
//     definition (storedListing), the retired series in every answer, every other eval the fold of
//     its day rows (previousReleaseFailures);
//   - between T0's commit and the staging's merge: the fold of the day rows that stand under the
//     definitions that stand (DayWindowIn), the retired series in no answer: T0 points both marks at
//     its own staging and at no staging of a commit's (markStagedCuts' painted null), and its
//     staging folds the register write's definition (the check run's queue of the record);
//   - after the merge, which writes no stored figure of review-latency, bit for bit the same;
//   - and after each batch of the apply, the last among them, the same, after which every stored
//     figure is the fold of the rows that stand under the newest definition.
//
// It logs the writes, marked cuts and answers it compared, and fails where any is none. Red where a
// read lays a form 3 staging from before T0 over the flip's staging (T0's marks keep painted): from
// T0's commit review-latency states the retired series, and the merge writes the staging into the
// stored figures.
func TestARegisterWritesStagingUnmergedAtTheFlipLeavesEveryReadInOneState(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	r.seedLegionEval(t)
	r.seedLoggedQuantile(t)
	r.settle(t)
	evalID := EvalID(r.project, "review-latency")
	r.foldOtherwise(t, r.project)
	r.addStoredSeries(t, evalID, retiredSeries)
	through := r.figuresFolded(t)[r.project]
	cuts, reads, plain := r.stagingCuts(), stagingReads(through), r.registry
	r.release("staged-at-flip-build")
	r.holdBeforeFlip(t)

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
	var entries map[string][]Entry
	var staging int64
	var failures []string
	compared, recast, stating := 0, 0, 0
	wrote := false
	r.registry = r.tracedStore(t, &beforeStatement{marker: reverifyRead, do: func() {
		wrote = true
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
		if painted, stagings := r.expectStagingMarks(t, "once the register write committed", cuts, []string{evalID}, 1, false); painted != len(cuts) || stagings != 1 {
			t.Fatalf("once the register write committed %d marks point at %d stagings, and the check needs each of its %d cuts' marks at its one staging", painted, stagings, len(cuts))
		}
		if err := r.database.Pool.QueryRow(t.Context(), `select distinct painted from eval_figure_cuts_stale where project_key = $1 and painted is not null`, r.project).Scan(&staging); err != nil {
			t.Fatalf("read the register write's staging: %v", err)
		}
		recast = r.foldStagingAsThePreviousRelease(t, staging, evalID, retiredSeries)
		entries = r.entriesOf(t, cuts)
		what := "before the flip's first transaction, the register write's staging unmerged"
		got := snapshotPaints(t, what, plain, cuts, reads, entries)
		wrong, n := previousReleaseFailures(t, what, got, evalID, retiredSeries)
		failures, stating, compared = append(failures, wrong...), n, compared+len(got.stated)
	}})
	r.batch = wholeBatch
	r.pass(t)
	r.registry, r.batch = plain, walkBatch
	if !wrote {
		t.Fatal("the pass after the held flip ran no check run, and the check needs the register write as one begins")
	}
	rb := r.flippedRebuildID(t)
	if recast == 0 || stating == 0 {
		failures = append(failures, fmt.Sprintf("the register write staged %d range figures, and %d answers before the flip stated them, and the check needs some of each", recast, stating))
	}
	marks := r.flipMarks(t, rb)
	for _, cut := range cuts {
		if mark := marks[cut]; !mark.flip || mark.painted != nil {
			failures = append(failures, fmt.Sprintf("the flip's first transaction left %s's cut %q at %s, and the check needs it laying its staging and pointing at none of a commit's", cut.project, cut.repo, mark))
		}
	}
	what := "between the flip's first transaction and the merge of the register write's staging"
	between := snapshotPaints(t, what, plain, cuts, reads, entries)
	failures = append(failures, paintFailures(what, between, nil)...)
	compared += len(between.stated)
	retired := answersSeries(t, between, evalID, retiredSeries)
	for _, key := range slices.Sorted(maps.Keys(retired)) {
		if retired[key] {
			failures = append(failures, fmt.Sprintf("%s: the read of %s states the %s series, which the definition that stands does not list", what, key, retiredSeries))
		}
	}
	stored := r.storedFigures(t)
	letMerge()
	if got := testwait.Receive(t, "the register write's answer", steps); got.err != nil {
		t.Fatalf("the register write: %v", got.err)
	}
	if written := figuresWritten(stored, r.storedFigures(t), evalID); len(written) > 0 {
		failures = append(failures, fmt.Sprintf("the merge of the register write's staging after the flip's first transaction wrote %d stored figures of %s, which the flip's staging covers: %v",
			len(written), evalID, slices.Sorted(maps.Keys(written))[:min(len(written), 4)]))
	}
	what = "after the merge of the register write's staging"
	merged := snapshotPaints(t, what, plain, cuts, reads, entries)
	failures = append(failures, paintFailures(what+", against the read just before it", merged, &between)...)
	failures = append(failures, paintFailures(what, merged, nil)...)
	compared += len(merged.stated)
	batches, fellBack := r.applyAllStaged(t, func(what string) {
		got := snapshotPaints(t, what, plain, cuts, reads, entries)
		failures = append(failures, paintFailures(what, got, &merged)...)
		failures = append(failures, paintFailures(what, got, nil)...)
		compared += len(got.stated)
	})
	if left := r.staleMarks(t); len(left) != 0 {
		failures = append(failures, fmt.Sprintf("the batches left %d cuts marked", len(left)))
	}
	t.Logf("compared %d writes (the register write, its staging's merge, the flip's first transaction between them, and the %d batches of its apply, %d of them folded from the rows), %d cuts the register write marked, %d range figures of its staging, and %d answers of first paints, %d of them before the flip stating the staging's series",
		3+batches, batches, fellBack, len(cuts), recast, compared, stating)
	if batches == 0 || compared == 0 {
		t.Errorf("compared %d batches and %d answers, and the check needs some of each", batches, compared)
	}
	if len(failures) > 0 {
		t.Fatalf("%d first paints, marks or stored figures of the register write's cuts hold another state than the one they should:\n\t%s", len(failures),
			strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
	expectTruth(t, "once every batch committed", r.storedFigures(t), r.truthFigures(t))
}
