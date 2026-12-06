package evals

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rig tests of the first paints across a release: no first paint folds day rows, before a
// release's rebuild flips, at its flip's first transaction (T0), or through the batches that apply
// what it staged; and each first paint is wholly one state (figures_read.go).

// retiredSeries is the series the previous release's definition of an eval listed and this one's
// does not, which TestAFoldKeyReleaseKeepsEveryFirstPaintInOneState writes into that eval's stored
// range figures.
const retiredSeries = "retired"

// paintFailures checks got, a snapshot of first paints (readPaintStates): every answer read from
// the stored figures, none from the day rows, and each stating what want states of it, or, where
// want is nil, the fold of the day rows that stand. It answers the failures, at most a few of each
// kind.
func paintFailures(what string, got paintStates, want *paintStates) []string {
	var failures []string
	differ, folded := 0, 0
	for _, key := range slices.Sorted(maps.Keys(got.stated)) {
		expected := got.folded[key]
		if want != nil {
			was, held := want.stated[key]
			if !held {
				failures = append(failures, fmt.Sprintf("%s: the read of %s states what the state it is checked against does not", what, key))
				continue
			}
			expected = was
		}
		if !got.fromFigures[key] {
			if folded++; folded <= 4 {
				failures = append(failures, fmt.Sprintf("%s: the read of %s states it from the day rows, and no first paint folds them", what, key))
			}
		}
		if stated := got.stated[key]; stated != expected {
			if differ++; differ <= 6 {
				failures = append(failures, fmt.Sprintf("%s: the read of %s states %d bytes that differ from the %d of the state it is checked against at byte %d",
					what, key, len(stated), len(expected), firstDiffering(stated, expected)))
			}
		}
	}
	if differ > 0 || folded > 0 {
		failures = append(failures, fmt.Sprintf("%s: %d of %d answers differ from the state they are checked against, and %d are folded from the day rows", what, differ, len(got.stated), folded))
	}
	return failures
}

// expectPaints fails t with paintFailures' failures.
func expectPaints(t *testing.T, what string, got paintStates, want *paintStates) {
	t.Helper()
	if failures := paintFailures(what, got, want); len(failures) > 0 {
		t.Fatalf("%s: %d first paints hold another state than the one they should:\n\t%s", what, len(failures), strings.Join(failures, "\n\t"))
	}
}

// answersSeries reports, of each answer of state of evalID, whether its values hold a series named
// series, by the answer's key (paintStateKey).
func answersSeries(t *testing.T, state paintStates, evalID, series string) map[string]bool {
	t.Helper()
	held := map[string]bool{}
	for key, stated := range state.stated {
		if !strings.HasSuffix(key, ": "+evalID) {
			continue
		}
		var values []SeriesValues
		if err := json.Unmarshal([]byte(stated), &values); err != nil {
			t.Fatalf("decode the values the read of %s states: %v", key, err)
		}
		held[key] = slices.ContainsFunc(values, func(one SeriesValues) bool { return one.Series.Series == series })
	}
	return held
}

// addStoredSeries writes series into each stored range figure of evalID, with one statistic, as
// the previous release's definition, which listed it, folded them.
func (r *refresherRig) addStoredSeries(t *testing.T, evalID, series string) {
	t.Helper()
	type stored struct {
		project, repo, deployRepo string
		days                      int32
		end                       string
		figures                   []byte
	}
	rows, err := r.database.Pool.Query(t.Context(), `select project_key, repo, days, end_day::text, deploy_repo, figures from eval_range_figures where eval_id = $1`, evalID)
	if err != nil {
		t.Fatalf("read %s's stored range figures: %v", evalID, err)
	}
	var held []stored
	for rows.Next() {
		var one stored
		if err := rows.Scan(&one.project, &one.repo, &one.days, &one.end, &one.deployRepo, &one.figures); err != nil {
			rows.Close()
			t.Fatalf("read %s's stored range figures: %v", evalID, err)
		}
		held = append(held, one)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s's stored range figures: %v", evalID, err)
	}
	if len(held) == 0 {
		t.Fatalf("%s holds no stored range figure, and the check needs some", evalID)
	}
	one := 1.0
	for _, row := range held {
		folded, via, err := decodeFigures(row.figures)
		if err != nil {
			t.Fatalf("decode a stored range figure of %s: %v", evalID, err)
		}
		folded[series] = Statistics{"value": &one}
		r.exec(t, "write the retired series into a stored range figure", `
			update eval_range_figures set figures = $7
			where project_key = $1 and repo = $2 and days = $3 and end_day = $4::date and eval_id = $5 and deploy_repo = $6
		`, row.project, row.repo, row.days, row.end, evalID, row.deployRepo, encodeFigures(folded, via))
	}
}

// TestAFoldKeyReleaseKeepsEveryFirstPaintInOneState: over the settled delivery and Legion
// histories (seedHistories), every stored figure is put under another fold key, as a release
// whose foldKeyOf differs from the build that folded them finds them, and the main delivery
// project's deploy-frequency's stored range figures hold a series its definition no longer lists
// (retiredSeries), as the previous release's definition folded them. The release's rebuild then
// stages every figure under its own key, and its batched flip lands it. Every first paint of every
// stored cut (flipPaintReads) is read from the stored figures, none from the day rows,
// throughout:
//   - before the release and through every pass before its flip, each states one answer, the
//     stored figures' own: deploy-frequency answers the retired series in every read whose stored
//     range figure holds it, by the definition that folded its rows (StoredFigures.storedListing),
//     and every other eval the fold of its day rows, which its stored figures hold under their
//     other key;
//   - the flip's first transaction logs one eval_days change, marked the rebuild's, of every eval
//     whose figures it staged, so the live hub recomputes an open page's evals view at once
//     (delivery.EvalDaysWrittenByRebuild);
//   - from its commit, each states the fold of the day rows that stand by this release's
//     definitions, the retired series answered nowhere, though no batch has written a staged
//     figure yet (flipStaging);
//   - and the same through each first-paint batch and each later batch of every marked cut
//     (applyAllStaged), after which every stored figure is the fold of the rows that stand
//     (expectTruth).
//
// Red where a first paint of rows of another key answers by the running build's listing: before
// the flip deploy-frequency answers no retired series, its window and compare range read from
// figures its definition did not fold.
func TestAFoldKeyReleaseKeepsEveryFirstPaintInOneState(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	deliveries, _ := r.seedHistories(t)
	r.settle(t)
	main := deliveries.Project
	retired := EvalID(main, SlugDeployFrequency)
	r.exec(t, "put every stored range under another fold key", `update eval_range_figures set fold_key = fold_key + 1`)
	r.exec(t, "put every stored day under another fold key", `update eval_day_figures set fold_key = fold_key + 1`)
	r.addStoredSeries(t, retired, retiredSeries)
	through := r.figuresFolded(t)[main]
	cuts := r.storedCuts(t)
	reads := flipPaintReads(through)
	before := r.readPaintStates(t, "the previous release's stored figures", cuts, reads)
	var failures []string
	retiredReads := 0
	for _, key := range slices.Sorted(maps.Keys(before.stated)) {
		switch {
		case !before.fromFigures[key]:
			failures = append(failures, fmt.Sprintf("the read of %s states it from the day rows", key))
		case strings.HasSuffix(key, ": "+retired):
		case before.stated[key] != before.folded[key]:
			failures = append(failures, fmt.Sprintf("the read of %s states it otherwise than the fold of its day rows, which its stored figures hold", key))
		}
	}
	for _, held := range answersSeries(t, before, retired, retiredSeries) {
		if held {
			retiredReads++
		}
	}
	if retiredReads == 0 {
		failures = append(failures, "no first paint states "+retired+" with the "+retiredSeries+" series its stored range figures hold")
	}
	if len(failures) > 0 {
		t.Fatalf("before the release, %d first paints of the previous release's figures are not its state:\n\t%s", len(failures), strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}

	r.release("fold-key-release")
	var seq int64
	r.flipRelease(t, func(passes int) {
		what := fmt.Sprintf("before the flip, after %d passes of the release", passes)
		expectPaints(t, what, r.readPaintStates(t, what, cuts, reads), &before)
		seq = r.latestSeq(t)
	})
	marks := r.staleMarks(t)
	if len(marks) == 0 || r.stagedMarksHeld(t) != len(marks) {
		t.Fatalf("the flip's first transaction made %d marks, %d of them applying its staged figures, and the check needs every one to", len(marks), r.stagedMarksHeld(t))
	}
	logged := r.rebuildChanges(t, seq, "the flip's first transaction")
	for cut, mark := range marks {
		for _, evalID := range mark.evals {
			if logged[evalID] == 0 {
				t.Errorf("the flip's first transaction staged figures of %s in %s's cut of %q and logged no eval_days change of it", evalID, cut.project, cut.repo)
			}
		}
	}
	flipped := r.readPaintStates(t, "once the flip's first transaction committed", cuts, reads)
	expectPaints(t, "once the flip's first transaction committed", flipped, nil)
	for key, held := range answersSeries(t, flipped, retired, retiredSeries) {
		if held {
			t.Errorf("once the flip's first transaction committed the read of %s states the %s series, which its definition does not list", key, retiredSeries)
		}
	}
	batches, fellBack := r.applyAllStaged(t, func(what string) {
		expectPaints(t, what, r.readPaintStates(t, what, cuts, reads), &flipped)
	})
	if left := r.staleMarks(t); len(left) != 0 {
		t.Errorf("the batches left %d cuts marked", len(left))
	}
	expectTruth(t, "once every batch committed", r.storedFigures(t), r.truthFigures(t))
	t.Logf("%d marks, %d eval_days changes of the flip, %d batches of the apply, %d of them folded from the rows; %d reads of each of %d cuts after each",
		len(marks), len(logged), batches, fellBack, len(reads), len(cuts))
}

// TestABatchedFlipsSpanKeepsEveryFirstPaintInOneState: over the settled delivery and Legion
// histories, a day row of the main delivery project's deploy-frequency moved and its figures
// folded, as an earlier build whose rules differed leaves them, and every stored figure of LEGION
// under another fold key (seedFlipHistory), a release rebuilds both, and its batched flip lands
// it. Every first paint of every stored cut (flipPaintReads) is read from the stored figures, none
// from the day rows, throughout the span from the flip's first transaction (T0) to its last batch:
//   - before the flip, each states what it stated before the release, the fold of the day rows;
//   - from T0's commit, which writes no stored figure and moves the main project's row back, each
//     states the fold of the day rows that stand: the flip's staged figures lie over the stored
//     ones (flipStaging);
//   - a later write marks the main project's own cut again (generation 2, its first paint owed),
//     and each still states that answer: the staged figures lie over the stored ones until the
//     refold of the new generation has folded its first paint (flipLaid);
//   - a write moves the main project's day row as it was moved before the release, and writes no
//     stored figure, as a write whose fold answers the figures the rebuild staged against leaves
//     them: each states the fold of the day rows that stand, the write's row among them, at once,
//     since no staged figure that folds a day a statement moved since the rebuild began lies over
//     the stored ones (flipMoved.unmovedInWindow for the day rows, flipMoved for the range rows),
//     which stand as the fold of those rows; and the same once the figures' read of the write's
//     change (figureChanges) has read it;
//   - and the same through each first-paint batch (the own cut's folded from its rows at its new
//     generation, the others applied) and each later batch of every marked cut (applyAllStaged),
//     after which every stored figure is the fold of the rows that stand (expectTruth) and the
//     passes after it delete the staged rows.
//
// Red where no staged figure of the flip lies over the stored ones after T0's commit: from that
// commit the first paint of the main project's deploy-frequency states the figures folded from
// the moved row, which the flip moved back.
func TestABatchedFlipsSpanKeepsEveryFirstPaintInOneState(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	h := r.seedFlipHistory(t)
	cuts, reads := h.cuts, h.paint
	before := r.readPaintStates(t, "before the release", cuts, reads)
	expectPaints(t, "before the release", before, nil)

	r.release("batched-flip-build")
	r.flipRelease(t, func(passes int) {
		what := fmt.Sprintf("before the flip, after %d passes of the release", passes)
		expectPaints(t, what, r.readPaintStates(t, what, cuts, reads), &before)
	})
	marks := r.staleMarks(t)
	if len(marks) == 0 || r.stagedMarksHeld(t) != len(marks) {
		t.Fatalf("the flip's first transaction made %d marks, %d of them applying its staged figures, and the check needs every one to", len(marks), r.stagedMarksHeld(t))
	}
	own := staleCut{project: h.main}
	if _, held := marks[own]; !held {
		t.Fatalf("the flip's first transaction marked %v, and the check needs %s's own cut", slices.SortedFunc(maps.Keys(marks), compareStaleCuts), h.main)
	}
	flipped := r.readPaintStates(t, "once the flip's first transaction committed", cuts, reads)
	expectPaints(t, "once the flip's first transaction committed", flipped, nil)
	moved := 0
	for key, stated := range flipped.stated {
		if stated != before.stated[key] {
			moved++
		}
	}
	if moved == 0 {
		t.Fatal("no first paint states other values once the flip's first transaction committed, and the check needs the moved row's")
	}

	// A later write marks the main project's own cut again, as a readings write past its bound or a
	// register write does, naming its deploy-frequency.
	tx, err := r.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the later write: %v", err)
	}
	written, err := markStaleCuts(t.Context(), tx, map[staleCut][]string{own: {EvalID(h.main, SlugDeployFrequency)}})
	if err != nil {
		_ = tx.Rollback(t.Context())
		t.Fatalf("mark %s's own cut again: %v", h.main, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the later write: %v", err)
	}
	if mark := written[own]; mark.generation != 2 {
		t.Fatalf("the later write left %s's own cut marked at %s, and the check needs generation 2", h.main, mark)
	}
	expectPaints(t, "once a later write marked the own cut again", r.readPaintStates(t, "once the own cut is marked again", cuts, reads), &flipped)

	// A write that moves the row again as it stood before the release, and writes no stored figure:
	// the fold of the rows that stand is then the stored figures the rebuild staged against.
	r.moveNewestDeployFrequency(t, h.main)
	again := r.readPaintStates(t, "once the write moved the row again", cuts, reads)
	expectPaints(t, "once a write moved the row again, writing no figure", again, nil)
	if failures := paintFailures("the write's answers against the flip's", again, &flipped); len(failures) == 0 {
		t.Fatal("the write moved no first paint, and the check needs one it moved")
	}
	// The write's change, moved from the outbox into the change log, as the write's own drain or the
	// next pass moves it, is what the figures' read of the change log reads.
	if _, err := delivery.DrainPending(t.Context(), r.database.Pool); err != nil {
		t.Fatalf("drain the change log's outbox: %v", err)
	}
	changes := r.registry.newRefresh(r.build, r.now, r.batch)
	if err := changes.load(t.Context(), r.seeds); err != nil {
		t.Fatalf("load the pass that reads the changes: %v", err)
	}
	if err := changes.figureChanges(t.Context(), refresherPage); err != nil {
		t.Fatalf("read the changes: %v", err)
	}
	folded := r.readPaintStates(t, "once the write's change is folded", cuts, reads)
	expectPaints(t, "once the figures' read of the write's change folded it", folded, &again)
	expectPaints(t, "once the figures' read of the write's change folded it", folded, nil)

	batches, fellBack := r.applyAllStaged(t, func(what string) {
		expectPaints(t, what, r.readPaintStates(t, what, cuts, reads), &folded)
	})
	if batches-len(marks) <= len(marks) {
		t.Errorf("the apply ran %d batches past the first paints of %d cuts, and the check needs a cut of several", batches-len(marks), len(marks))
	}
	if left := r.staleMarks(t); len(left) != 0 {
		t.Errorf("the batches left %d cuts marked", len(left))
	}
	expectTruth(t, "once every batch committed", r.storedFigures(t), r.truthFigures(t))
	r.settle(t)
	if staged := r.count(t, `select (select count(*) from eval_rebuild_range_figures) + (select count(*) from eval_rebuild_day_figures)`); staged != 0 {
		t.Errorf("the passes after the batches left %d staged figures", staged)
	}
	t.Logf("%d marks, %d first paints moved by the flip, %d batches of the apply, %d of them folded from the rows; %d reads of each of %d cuts after each",
		len(marks), moved, batches, fellBack, len(reads), len(cuts))
}

// commitHold is a tracer (storetest.TracedStore, storetest.Traced) that holds open, at its commit,
// each transaction of the pool it traces that sent a statement arm matches: as the transaction
// sends its commit it calls held with the transaction's backend, on the goroutine that commits it,
// and the commit goes on once held returns. The transaction has then sent every other statement,
// and holds every lock it took. It is a test's hook, as firstPaintHook and refoldQueueHook are: no
// production code sets one, and no sleep or clock holds the transaction, held alone.
type commitHold struct {
	arm   func(pgx.TraceQueryStartData) bool
	held  func(pid uint32)
	mu    sync.Mutex
	armed map[*pgx.Conn]bool
}

func (h *commitHold) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h.mu.Lock()
	hold := false
	switch {
	case data.SQL == "commit":
		hold = h.armed[conn]
		delete(h.armed, conn)
	case data.SQL == "rollback":
		delete(h.armed, conn)
	case h.arm(data):
		if h.armed == nil {
			h.armed = map[*pgx.Conn]bool{}
		}
		h.armed[conn] = true
	}
	h.mu.Unlock()
	if hold {
		h.held(conn.PgConn().PID())
	}
	return ctx
}

func (h *commitHold) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// figuresLockTaken is the statement each writer of a project's stored figures takes the project's
// figures lock by (lockProjectFigures), each batch of a flip's apply among them
// (applyStagedFigures), and holds it to its commit.
const figuresLockTaken = `select eval_figures_lock($1)`

// firstPaintLogged matches the statement a first-paint batch of a stale cut logs its first_paint
// change by (foldPaintOf, delivery.EvalDaysWrittenByFirstPaint), its last before its commit.
func firstPaintLogged(data pgx.TraceQueryStartData) bool {
	return strings.Contains(data.SQL, "delivery_change_log_pending") && len(data.Args) > 1 && data.Args[1] == delivery.EvalDaysWrittenByFirstPaint
}

// paintStatesIn makes, in q, each of reads of each of cuts, of its one repository or of none for
// the project's own rows, of the evals entries holds of the cut's project, as readPaintStates makes
// them (listStateOf, listState.valuesOf), and answers what every eval of each states, whether the
// stored figures answered it, and the fold of its day rows. It fails no test, so a goroutine other
// than the test's can make it (readWhileHeld).
func paintStatesIn(ctx context.Context, q delivery.Querier, cuts []staleCut, reads []paintRead, entries map[string][]Entry) (paintStates, error) {
	ranges := make([]Range, 0, 2*len(reads))
	for _, read := range reads {
		ranges = append(ranges, read.window)
		if read.compare != nil {
			ranges = append(ranges, *read.compare)
		}
	}
	states := paintStates{stated: map[string]string{}, fromFigures: map[string]bool{}, folded: map[string]string{}}
	for _, cut := range cuts {
		var repos []string
		if cut.repo != "" {
			repos = []string{cut.repo}
		}
		state, err := listStateOf(ctx, q, cut.project, repos, entries[cut.project], ranges...)
		if err != nil {
			return paintStates{}, err
		}
		for _, read := range reads {
			stated, folded, fromFigures, err := state.valuesOf(ctx, read.window, read.compare)
			if err != nil {
				return paintStates{}, err
			}
			for id, fold := range folded {
				key := paintStateKey(cut, read.name, id)
				states.stated[key], states.fromFigures[key], states.folded[key] = stated[id], fromFigures[id], fold
			}
		}
	}
	if len(states.stated) == 0 {
		return paintStates{}, fmt.Errorf("the reads of %v stated no eval, and the check needs some", cuts)
	}
	return states, nil
}

// snapshotPaints makes paintStatesIn's reads in one snapshot of s (BeginSnapshot), as the eval list
// reads, and fails the test on an error.
func snapshotPaints(t *testing.T, what string, s *Store, cuts []staleCut, reads []paintRead, entries map[string][]Entry) paintStates {
	t.Helper()
	tx, err := s.BeginSnapshot(t.Context())
	if err != nil {
		t.Fatalf("%s: begin the read of the first paints: %v", what, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	states, err := paintStatesIn(t.Context(), tx, cuts, reads, entries)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return states
}

// queuedBehindHeld reads whether the backend $2 waits on a lock the backend $1 holds, directly or
// behind an earlier waiter (storetest.QueuedBehind's recursion, from the holder's backend rather
// than from the reading one's), and the locks $2 waits for.
const queuedBehindHeld = `
	with recursive waiting(pid) as (
		select pid from pg_locks where not granted and $1::integer = any(pg_blocking_pids(pid))
		union
		select blocked.pid from pg_locks blocked, waiting where not blocked.granted and waiting.pid = any(pg_blocking_pids(blocked.pid))
	)
	select exists (select 1 from waiting where pid = $2::integer),
		coalesce((select string_agg(format('%s %s', l.locktype, l.mode), '; ') from pg_locks l where l.pid = $2::integer and not l.granted), '')`

// paintsAnswer is what a read of first paints made off the test's goroutine answered
// (readWhileHeld).
type paintsAnswer struct {
	states paintStates
	err    error
}

// heldRead is a read of first paints begun while a transaction was held open at its commit
// (readWhileHeld): what names it, how its backend waited where it queued behind the held
// transaction rather than answering while that was open ("" where it answered), and its answer,
// which a read that queued sends once the transaction has committed.
type heldRead struct {
	what, waited string
	answer       <-chan paintsAnswer
}

// readWhileHeld begins, on a goroutine of its own, every read of reads of each of cuts in one
// snapshot of s (paintStatesIn), as the eval list reads, while the transaction of the backend
// holder is held open at its commit (commitHold), and waits, on the test's goroutine, until the
// read has answered or its backend queues behind holder (queuedBehindHeld). The wait ends on one
// of those two facts, its one bound the test binary's deadline (testwait.Until). It answers the
// read, whose answer a read that queued sends once held lets the transaction commit.
func readWhileHeld(t *testing.T, what string, s *Store, holder uint32, cuts []staleCut, reads []paintRead, entries map[string][]Entry) heldRead {
	t.Helper()
	ctx := t.Context()
	answers, backends := make(chan paintsAnswer, 1), make(chan uint32, 1)
	go func() {
		tx, err := s.BeginSnapshot(ctx)
		if err != nil {
			backends <- 0
			answers <- paintsAnswer{err: fmt.Errorf("begin the read of the first paints: %w", err)}
			return
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		backends <- tx.Conn().PgConn().PID()
		states, err := paintStatesIn(ctx, tx, cuts, reads, entries)
		answers <- paintsAnswer{states: states, err: err}
	}()
	reader := testwait.Receive(t, what+": the backend of the read", backends)
	waited := testwait.Until(t, fmt.Sprintf("%s: the read on backend %d to answer, or to queue behind backend %d", what, reader, holder), func() (string, bool) {
		if len(answers) > 0 {
			return "", true
		}
		var queued bool
		var waits string
		if err := s.database.Pool.QueryRow(ctx, queuedBehindHeld, int64(holder), int64(reader)).Scan(&queued, &waits); err != nil {
			t.Fatalf("%s: read the waits of backend %d: %v", what, reader, err)
		}
		if !queued {
			return "", false
		}
		return fmt.Sprintf("backend %d queued behind backend %d, waiting for %s", reader, holder, cmp.Or(waits, "a lock")), true
	})
	return heldRead{what: what, waited: waited, answer: answers}
}

// expectHeldReads takes the answer of each read of held, once the transactions they were begun
// beside have committed, and answers the failures of each, a read that queued behind its held
// transaction and every failure paintFailures finds of its answer against want (nil: the fold of
// the day rows that stand), and how many answers it compared.
func expectHeldReads(t *testing.T, held []heldRead, want *paintStates) ([]string, int) {
	t.Helper()
	var failures []string
	compared := 0
	for _, read := range held {
		got := testwait.Receive(t, read.what+": the answer of the read", read.answer)
		if got.err != nil {
			t.Fatalf("%s: %v", read.what, got.err)
		}
		if read.waited != "" {
			failures = append(failures, fmt.Sprintf("%s: the read did not return before the held transaction committed: %s", read.what, read.waited))
		}
		failures = append(failures, paintFailures(read.what, got.states, want)...)
		compared += len(got.states.stated)
	}
	return failures, compared
}

// holdsFiguresLock reports whether the backend pid holds a project's figures lock
// (lockProjectFigures: the two-key advisory lock whose first key eval_figures_lock_key answers,
// which pg_locks shows as classid, with objsubid 2).
func (r *refresherRig) holdsFiguresLock(t *testing.T, pid uint32) bool {
	t.Helper()
	var held bool
	if err := r.database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from pg_locks l, eval_figures_lock_key('') lock_keys
			where l.pid = $1::integer and l.locktype = 'advisory' and l.granted and l.objsubid = 2
				and l.classid = (lock_keys.namespace::bigint & 4294967295)::oid)
	`, int64(pid)).Scan(&held); err != nil {
		t.Fatalf("read the locks of backend %d: %v", pid, err)
	}
	return held
}

// foldFirstPaintsHeld folds the first paint of each of cuts, in their order, as the refold's
// first-paint batch of its mark folds it (FoldFirstPaint), each batch held open at its commit
// (commitHold, at its log of the first_paint change, firstPaintLogged), where a read of the cut
// begins (readWhileHeld). It checks that each read begun then returns while the batch is open and
// states what want states of the cut (expectHeldReads: the state before the batch), that a read
// once the batch has committed states the fold of the day rows that stand, from the stored
// figures, and that the change log holds the batch's first_paint change of the cut
// (delivery.FirstPaintFolded), which has the cut's open views read it again. It answers the
// failures it found and how many answers it compared.
func (r *refresherRig) foldFirstPaintsHeld(t *testing.T, plain *Store, cuts []staleCut, reads []paintRead, entries map[string][]Entry, want *paintStates) ([]string, int) {
	t.Helper()
	ctx := t.Context()
	if _, err := delivery.DrainPending(ctx, r.database.Pool); err != nil {
		t.Fatalf("drain the change log's outbox: %v", err)
	}
	seq := r.latestSeq(t)
	var held []heldRead
	var holding staleCut
	hold := &commitHold{arm: firstPaintLogged}
	hold.held = func(pid uint32) {
		what := fmt.Sprintf("while the first-paint batch of %s's cut %q is open", holding.project, holding.repo)
		held = append(held, readWhileHeld(t, what, plain, pid, []staleCut{holding}, reads, entries))
	}
	pool := r.tracedStore(t, hold).database.Pool
	var failures []string
	compared := 0
	for _, cut := range cuts {
		holding = cut
		heldBefore := len(held)
		paint, err := FoldFirstPaint(ctx, pool, r.build, cut.project, cut.repo)
		if err != nil {
			t.Fatalf("fold the first paint of %s's cut %q: %v", cut.project, cut.repo, err)
		}
		if !paint.Folded || len(held) != heldBefore+1 {
			t.Fatalf("the first-paint batch of %s's cut %q folded %t and was held %d times at its commit, and the check needs it folded and held once",
				cut.project, cut.repo, paint.Folded, len(held)-heldBefore)
		}
		what := fmt.Sprintf("once the first-paint batch of %s's cut %q committed", cut.project, cut.repo)
		folded := snapshotPaints(t, what, plain, []staleCut{cut}, reads, entries)
		failures = append(failures, paintFailures(what, folded, nil)...)
		compared += len(folded.stated)
	}
	heldFailures, heldCompared := expectHeldReads(t, held, want)
	failures = append(failures, heldFailures...)
	if _, err := delivery.DrainPending(ctx, r.database.Pool); err != nil {
		t.Fatalf("drain the change log's outbox: %v", err)
	}
	changes, err := delivery.ChangesSince(ctx, r.database.Pool, seq, 100000)
	if err != nil {
		t.Fatalf("read the change log after %d: %v", seq, err)
	}
	for _, cut := range cuts {
		if !slices.ContainsFunc(changes, func(change delivery.Change) bool {
			return delivery.FirstPaintFolded(change) && change.Repo == cut.project && change.Ref == cut.repo
		}) {
			failures = append(failures, fmt.Sprintf("the first-paint batch of %s's cut %q logged no first_paint change of the cut, which has its open views read it again",
				cut.project, cut.repo))
		}
	}
	return failures, compared + heldCompared
}

// TestAFirstPaintBegunWhileTheFlipsFirstTransactionIsOpenReturnsBeforeItCommits: over the batched
// flip's history (seedFlipHistory), a release rebuilds both projects, and its flip's first
// transaction (T0) is held open at its commit (commitHold, armed by T0's first statement,
// flipRowRead), when it has written the day rows, marked the cuts whose figures its rebuild staged
// and taken the refold lock (refoldsQueued), every statement but its commit. A read of the first
// paint of every stored cut (flipPaintReads), begun then in one snapshot as the eval list reads
// (readWhileHeld), returns while T0 is open, its backend queued behind T0's on no lock, and states
// every eval from the stored figures, none from the day rows, bit for bit as the read before the
// release does, which states the fold of the day rows that stood then: every figure from before
// the flip. Once T0 has committed, every first paint states the fold of the day rows that stand,
// from the stored figures, some of them other values than before: every figure from after the
// flip. It logs the writes, marked cuts and reads it compared, and fails where any is none. Red
// where a first paint takes the refold lock in share mode, as a register write does
// (recordDefinitionRefold): the read queues behind T0 until it commits.
func TestAFirstPaintBegunWhileTheFlipsFirstTransactionIsOpenReturnsBeforeItCommits(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	h := r.seedFlipHistory(t)
	cuts, reads := h.cuts, h.paint
	plain := r.registry
	entries := r.entriesOf(t, cuts)
	before := snapshotPaints(t, "before the release", plain, cuts, reads, entries)
	expectPaints(t, "before the release", before, nil)

	r.release("t0-held-build")
	var held []heldRead
	hold := &commitHold{arm: func(data pgx.TraceQueryStartData) bool { return data.SQL == flipRowRead }}
	hold.held = func(pid uint32) {
		held = append(held, readWhileHeld(t, "while the flip's first transaction is open", plain, pid, cuts, reads, entries))
	}
	r.registry = r.tracedStore(t, hold)
	r.flipRelease(t, func(int) {})
	r.registry = plain
	if len(held) != 1 {
		t.Fatalf("%d first transactions of the flip committed with a read begun while they were open, and the check needs the one", len(held))
	}
	failures, compared := expectHeldReads(t, held, &before)
	marks := r.staleMarks(t)
	flipped := snapshotPaints(t, "once the flip's first transaction committed", plain, cuts, reads, entries)
	failures = append(failures, paintFailures("once the flip's first transaction committed", flipped, nil)...)
	moved := 0
	for key, stated := range flipped.stated {
		if stated != before.stated[key] {
			moved++
		}
	}
	if moved == 0 {
		failures = append(failures, "no first paint states other values once the flip's first transaction committed, so a read of the state before the flip is told from none after it")
	}
	t.Logf("compared 1 write (the flip's first transaction), %d cuts it marked and %d answers of the read begun while it was open, of %d cuts; %d answers moved at its commit",
		len(marks), compared, len(cuts), moved)
	if len(marks) == 0 || compared == 0 {
		t.Errorf("compared %d marked cuts and %d answers, and the check needs some of each", len(marks), compared)
	}
	if len(failures) > 0 {
		t.Fatalf("%d first paints of the flip's first transaction hold another state than the one they should:\n\t%s", len(failures),
			strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
}

// TestAFirstPaintBegunWhileABatchHoldsTheFiguresLockReturnsBeforeItCommits: over the batched
// flip's history (seedFlipHistory), a release's flip commits its first transaction, and each batch
// that applies what its rebuild staged (applyAllStaged: each marked cut's first-paint batch, then
// the batches of its refold) is held open at its commit (commitHold, armed by the batch's take of a
// project's figures lock, figuresLockTaken), holding eval_figures_lock, which pg_locks shows
// (holdsFiguresLock). A read of the first paint of every stored cut (flipPaintReads), begun then
// in one snapshot as the eval list reads (readWhileHeld), returns while the batch is open, its
// backend queued behind the batch's on no lock, and states every eval from the stored figures,
// none from the day rows, bit for bit as the read once the flip's first transaction committed,
// which states the fold of the day rows that stand: every figure from after the flip, the staged
// figures laid over the stored ones where the batch has yet to write them (flipStaging). A read
// once each batch has committed states the same. Once every batch has committed, every stored
// figure is the fold of the rows that stand. It logs the writes (the batches held), marked cuts
// and reads it compared, and fails where any is none. Red where a first paint takes
// eval_figures_lock: the read queues behind the batch until it commits.
func TestAFirstPaintBegunWhileABatchHoldsTheFiguresLockReturnsBeforeItCommits(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	h := r.seedFlipHistory(t)
	cuts, reads := h.cuts, h.paint
	plain := r.registry
	entries := r.entriesOf(t, cuts)
	r.release("batch-held-build")
	r.flipRelease(t, func(int) {})
	marks := r.staleMarks(t)
	if len(marks) == 0 {
		t.Fatal("the flip's first transaction marked no cut, and the check needs the batches of their apply")
	}
	flipped := snapshotPaints(t, "once the flip's first transaction committed", plain, cuts, reads, entries)
	expectPaints(t, "once the flip's first transaction committed", flipped, nil)

	var held []heldRead
	locked := 0
	hold := &commitHold{arm: func(data pgx.TraceQueryStartData) bool { return data.SQL == figuresLockTaken }}
	hold.held = func(pid uint32) {
		if r.holdsFiguresLock(t, pid) {
			locked++
		}
		held = append(held, readWhileHeld(t, fmt.Sprintf("while batch %d holds the figures lock", len(held)+1), plain, pid, cuts, reads, entries))
	}
	r.registry = r.tracedStore(t, hold)
	batches, fellBack := r.applyAllStaged(t, func(what string) {
		expectPaints(t, what, snapshotPaints(t, what, plain, cuts, reads, entries), &flipped)
	})
	r.registry = plain
	failures, compared := expectHeldReads(t, held, &flipped)
	if locked != len(held) {
		failures = append(failures, fmt.Sprintf("%d of the %d batches held at their commits held a figures lock there", locked, len(held)))
	}
	if left := r.staleMarks(t); len(left) != 0 {
		failures = append(failures, fmt.Sprintf("the batches left %d cuts marked", len(left)))
	}
	expectTruth(t, "once every batch committed", r.storedFigures(t), r.truthFigures(t))
	t.Logf("compared %d writes (the batches held at their commits, of the %d the apply ran, %d of them folded from the rows), %d marked cuts and %d answers of the reads begun while they were open, of %d cuts",
		len(held), batches, fellBack, len(marks), compared, len(cuts))
	if len(held) == 0 || compared == 0 {
		t.Errorf("compared %d batches and %d answers, and the check needs some of each", len(held), compared)
	}
	if len(failures) > 0 {
		t.Fatalf("%d first paints of the batches hold another state than the one they should:\n\t%s", len(failures),
			strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
}
