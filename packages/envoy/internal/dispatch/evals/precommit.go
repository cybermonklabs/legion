package evals

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// precommit.go folds the first paints of the cuts a publishing transaction marks stale before that
// transaction commits: a settings rewrite's (rewriteSettings) and a page's commit that publishes a
// move of the default repositories (commitPage, publishDefaults), the refresher's, and a register
// write that moves a logged eval's fold key (markMovedKey, Store.Register). The transaction folds
// the first paint of each cut it marks and stages it, and its commit points each mark at the
// staging (eval_figure_cuts_stale.painted) and records the first paint as folded (ready_through).
// A first paint then reads a cut's figures from before the write or from after it, never from
// between, and reads no day row: the commit lands the rows or the selection, the marks and the
// staged figures together, a read of the cut lays the staged rows over the stored ones
// (ReadStoredFiguresIn, readStagedPaints), and the commit's own eval_days changes (the rewrite's,
// the register write's, or the move's defaults changes) send the open pages the new figures. A
// commit leaves no first paint owed but a mark's that names a logged eval whose lock it does not
// hold, which the pass's refold folds under the eval's lock (refoldStaleCuts, FoldFirstPaint);
// until then a first paint of that cut reads the stored figures as they stood.
//
// The folded figures are not written into the stored figures in the commit, which so takes no
// figures lock (defaults.go, step 5): each fold stages its cut's, under the commit's staging (an
// eval_rebuilds row of reason settings and state staged, which no pass walks, verifies or flips,
// and which the first fold that has rows to stage begins: stagingFor), in the rebuilds' staging
// tables (eval_rebuild_range_figures, eval_rebuild_day_figures), which no read of the stored
// figures reads but through a mark. Each staged row records the stored row it was staged against
// (held and was_*, stageWrites). Once the commit and its drain are done, the staged rows are
// written into the stored figures and the marks point at nothing, in one transaction of its own
// (mergeStagedPaint): by the refresher for its own commits, and by a register write for its own. A
// read lays a staged row over the stored one, and the merge writes it, only where the stored row
// still stands as it was staged against, or none stands for a row to make (commitStaging): a stored
// row a write folded between the staging's fold and the merge, a readings write of the eval a
// register write staged, or a batch of the cut's refold, stands as that write left it, the fold of
// the rows that stand. So every read before the merge, and every read after it, reads the same
// figures. A pass merges, before its pages, any staging a mark still points at (a process that
// stopped between a commit and its merge), and the cleanup of the stagings leaves every one a mark
// points at and deletes the rest, their staged rows and then their eval_rebuilds rows
// (cleanRebuilds).
//
// A move writes no day row: it moves which rows a cut reads (the published defaults), which only
// its own transaction sees before it commits. Where its commit publishes the defaults alone, its
// folds run once its marks are known, side by side, each in a transaction of its own on a
// connection whose temporary tables of the selection's names hold the selection the commit wrote
// (shadowSelection), and each commits its staged rows before the publishing transaction does.
// Otherwise, and for a rewrite and a register write, whose rows only their own transaction holds
// before it commits, the transaction folds and stages each cut itself, one after another.

// firstPaintHook, nil in production, is called by a publishing transaction with the cuts it marks,
// in key order: inside the transaction just before its commit (committed false), and right after
// its commit (committed true). The checks read every first paint there (precommit_test.go).
var firstPaintHook func(cuts []staleCut, committed bool)

// firstPaintsAt calls firstPaintHook, where one is set.
func firstPaintsAt(cuts []staleCut, committed bool) {
	if firstPaintHook != nil {
		firstPaintHook(cuts, committed)
	}
}

// firstPaintFoldConns is the most first-paint folds of one publishing transaction that run side by
// side on connections of their own (commitPaints.planPaints), each holding one connection of the
// shared pool for its transaction.
const firstPaintFoldConns = 4

// commitPaints is one publishing transaction's fold of the first paints of the cuts it marks: the
// pool its folds take connections of, the build they write as, the first paint they fold (paintOf:
// firstPaintOf for a move, paintReached for a rewrite and a register write), the goroutines each
// fold folds on (workers, 0 for figureFoldWorkers), whether its folds run on connections of their
// own (connections), and the logged eval whose lock the transaction holds (locked, a register
// write's), whose first paint it folds where a mark names that eval and no other logged one. Its
// folds stage what they fold under staging, the id of the eval_rebuilds row of the transaction's
// staging, 0 until a fold has rows to stage (stagingFor), which mu guards while folds on
// connections of their own run. It keeps what it did for its log line (log).
type commitPaints struct {
	pool        *store.Pool
	build       string
	paintOf     func(time.Time) figureEnds
	workers     int
	connections bool
	locked      string
	mu          sync.Mutex
	staging     int64

	// began and ended bound the folds on connections of their own; writeBegan is when the
	// transaction began to fold, stage and record the first paints, and wrote how long it took
	// over them.
	began, ended time.Time
	writeBegan   time.Time
	wrote        time.Duration
	// marked is how many cuts the transaction marks; painted each cut whose first paint it folded
	// and recorded, with the plan; inTransaction how many of those it folded itself, evals how many
	// evals they fold, and left how many of the cuts it folded a mark written meanwhile left owed.
	// planned is how many cuts the folds on connections planned. staged is how many rows the plans
	// staged, and stagedTook how long their stagings took, summed over the cuts.
	marked        int
	painted       map[staleCut]paintPlan
	inTransaction int
	evals         int
	left          int
	planned       int
	staged        int
	stagedTook    time.Duration
}

// paintPlan is the first paint of one cut, folded: the evals the transaction's mark of it adds
// (adds), the mark it is folded for (the cut's mark as it stood with adds joined, mergedMark), the
// project's scope and how many evals it folds, how many rows it staged under the transaction's
// staging (stageWrites) and how long that took; none where the project's figures are folded
// nowhere (none) or the mark names a logged eval (logged), whose first paint stays owed.
type paintPlan struct {
	adds         []string
	mark         cutMark
	scope        figureScope
	entries      int
	staged       int
	stagedTook   time.Duration
	none, logged bool
}

// foldCtx is ctx carrying p's fold workers, where p names some.
func (p *commitPaints) foldCtx(ctx context.Context) context.Context {
	if p.workers > 0 {
		return withFoldWorkers(ctx, p.workers)
	}
	return ctx
}

// planPaints folds the first paint of each cut of marks, for the cut's mark as it stood (standing)
// with marks' evals joined (mergedMark), side by side, at most firstPaintFoldConns at once, each in
// a transaction of its own on a connection of the pool, which setup prepares (shadowSelection.setup)
// and which stages what it folds under p's staging and commits (planPaint): the first fold that has
// rows to stage begins the staging (stagingFor), so folds that stage nothing begin none. It answers
// each cut's plan.
func (p *commitPaints) planPaints(ctx context.Context, marks map[staleCut][]string, standing map[staleCut]cutMark,
	setup func(context.Context, pgx.Tx) error) (map[staleCut]paintPlan, error) {
	cuts := slices.SortedFunc(maps.Keys(marks), compareStaleCuts)
	plans, errs := make([]paintPlan, len(cuts)), make([]error, len(cuts))
	slots := make(chan struct{}, firstPaintFoldConns)
	var wait sync.WaitGroup
	for index, cut := range cuts {
		wait.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			stood, held := standing[cut]
			plans[index], errs[index] = p.planPaint(store.ForConcurrentWorker(ctx), cut, paintPlan{adds: marks[cut], mark: mergedMark(stood, held, marks[cut])}, setup)
		})
	}
	wait.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	planned := make(map[staleCut]paintPlan, len(cuts))
	for index, cut := range cuts {
		planned[cut] = plans[index]
	}
	return planned, nil
}

// planPaint is planPaints' fold of one cut, in a transaction of its own on a connection of the
// pool, which setup prepares and whose every statement is then parsed as it runs
// (describedQuerier): it reads the project's scope, folds and stages the cut's first paint
// (foldPlan), and commits, which drops the temporary tables setup made.
func (p *commitPaints) planPaint(ctx context.Context, cut staleCut, plan paintPlan, setup func(context.Context, pgx.Tx) error) (paintPlan, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return paintPlan{}, fmt.Errorf("begin the fold of the first paint of %s's cut of %s: %w", cut.project, cut.repo, err)
	}
	defer tx.Rollback(ctx)
	if err := setup(ctx, tx); err != nil {
		return paintPlan{}, err
	}
	q := describedQuerier{q: tx}
	scope, ok, err := readFigureScope(ctx, q, p.build, cut.project)
	if err != nil {
		return paintPlan{}, err
	}
	if !ok {
		plan.none = true
		return plan, nil
	}
	if plan, err = p.foldPlan(ctx, q, tx, scope, cut, plan); err != nil {
		return paintPlan{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return paintPlan{}, fmt.Errorf("commit the staged first paint of %s's cut of %s: %w", cut.project, cut.repo, err)
	}
	return plan, nil
}

// foldPlan folds, reading in q, the first paint plan is of, of cut of scope's project, and stages
// it in tx under p's staging: it reads the evals the plan's mark names (every eval of the project
// where it names none), and folds nothing where one of them is logged and not the eval whose lock
// the transaction holds (p.locked); otherwise it folds the first paint p.paintOf names of the
// scope's last end day (foldFigureEnds of the one cut) with the stored rows it is folded against,
// and, where that fold has a row to write or to delete, stages it (stageWrites) under p's staging,
// which the first fold that has rows to stage begins (stagingFor). A fold that has none stages
// nothing and begins no staging: no range or day of the first paint holds a row of the cut, and no
// stored row of them is left to delete. It answers the plan.
func (p *commitPaints) foldPlan(ctx context.Context, q delivery.Querier, tx pgx.Tx, scope figureScope, cut staleCut, plan paintPlan) (paintPlan, error) {
	entries, err := readEntries(ctx, q, cut.project, plan.mark.evals)
	if err != nil {
		return paintPlan{}, err
	}
	if slices.ContainsFunc(entries, func(entry Entry) bool { return !entry.Definition.Computed() && entry.Definition.EvalID != p.locked }) {
		plan.logged = true
		return plan, nil
	}
	plan.scope, plan.entries = scope, len(entries)
	writes := figureWrites{was: &storedWas{ranges: map[rangeFigureKey]rangeFigureRow{}, days: map[dayFigureKey]dayFigureRow{}}}
	if err := foldFigureEnds(p.foldCtx(ctx), q, scope, entriesByID(entries), &cut.repo, plan.mark.evals == nil, p.paintOf(scope.through), &writes); err != nil {
		return paintPlan{}, err
	}
	if len(writes.ranges)+len(writes.goneRanges)+len(writes.days)+len(writes.goneDays) == 0 {
		return plan, nil
	}
	began := time.Now()
	staging, err := p.stagingFor(ctx, tx)
	if err != nil {
		return paintPlan{}, err
	}
	if plan.staged, err = stageWrites(ctx, tx, staging, cut.project, writes); err != nil {
		return paintPlan{}, err
	}
	plan.stagedTook = time.Since(began)
	return plan, nil
}

// stagingFor answers p's staging, for a fold that stages rows in tx (foldPlan): the first such fold
// takes its id, and the staging's row (an eval_rebuilds row of reason settings and state staged,
// which no pass walks, verifies or flips) is written in tx where none stands, by the fold that took
// the id and, where the folds run on connections of their own, by each fold that stages under it.
// So every transaction that commits staged rows commits the row that names them, which the cleanup
// finds them by (cleanRebuilds), whichever of those folds commits first and whether the others
// commit or fail. A fold that writes the row while another's uncommitted write of it stands waits
// for that transaction to end, and the one it waits for waits on no other: each fold stages rows
// of its own cut alone. The folds of the publishing transaction itself share that transaction, so
// the fold that takes the id writes the row for all of them.
func (p *commitPaints) stagingFor(ctx context.Context, tx pgx.Tx) (int64, error) {
	staging, began, err := func() (int64, bool, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.staging != 0 {
			return p.staging, false, nil
		}
		var id int64
		if err := tx.QueryRow(ctx, `select nextval(pg_get_serial_sequence('eval_rebuilds', 'id'))`).Scan(&id); err != nil {
			return 0, false, fmt.Errorf("begin the staging of the first paints: %w", err)
		}
		p.staging = id
		return id, true, nil
	}()
	if err != nil {
		return 0, err
	}
	if !began && !p.connections {
		return staging, nil
	}
	if _, err := tx.Exec(ctx, `
		insert into eval_rebuilds (id, reason, built_by, state) overriding system value values ($1, $2, $3, 'staged')
		on conflict (id) do nothing
	`, staging, rebuildSettings, p.build); err != nil {
		return 0, fmt.Errorf("begin the staging %d of the first paints: %w", staging, err)
	}
	return staging, nil
}

// stageWrites stages w, the first paint of a cut of project folded, in tx under the staging
// staged (eval_rebuild_range_figures, eval_rebuild_day_figures): each range and day row to upsert
// as op `u`, and each one to delete as op `d`, each with the stored row it was staged against
// (w.was): held, and the stored row's fold key, figures and oldest updated_at or rows stamp
// (was_*), where a stored row holds its key; two COPYs. A read lays a staged row over the stored
// one, and the merge writes it, only where the stored row still stands as it was staged against
// (stagedStands). It answers how many rows it staged.
func stageWrites(ctx context.Context, tx pgx.Tx, staged int64, project string, w figureWrites) (int, error) {
	ranges := make([][]any, 0, len(w.ranges)+len(w.goneRanges))
	wasRange := func(key rangeFigureKey) []any {
		if was, held := w.was.ranges[key]; held {
			return []any{true, was.key, was.figures, was.oldest}
		}
		return []any{false, nil, nil, nil}
	}
	for _, row := range w.ranges {
		ranges = append(ranges, append([]any{staged, "u", project, row.repo, int32(row.days), row.end, row.eval, row.deployRepo, row.key, row.figures, row.oldest},
			wasRange(row.rangeFigureKey)...))
	}
	for _, key := range w.goneRanges {
		ranges = append(ranges, append([]any{staged, "d", project, key.repo, int32(key.days), key.end, key.eval, key.deployRepo, nil, nil, nil}, wasRange(key)...))
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"eval_rebuild_range_figures"}, []string{"rebuild_id", "op", "project_key", "repo", "days", "end_day",
		"eval_id", "deploy_repo", "fold_key", "figures", "oldest_updated_at", "held", "was_fold_key", "was_figures", "was_oldest_updated_at"},
		pgx.CopyFromRows(ranges)); err != nil {
		return 0, fmt.Errorf("stage %d range figures of %s's first paint: %w", len(ranges), project, err)
	}
	days := make([][]any, 0, len(w.days)+len(w.goneDays))
	wasDay := func(key dayFigureKey) []any {
		if was, held := w.was.days[key]; held {
			return []any{true, was.key, was.figures, was.stamp}
		}
		return []any{false, nil, nil, nil}
	}
	for _, row := range w.days {
		days = append(days, append([]any{staged, "u", project, row.repo, row.day, row.eval, row.deployRepo, row.key, row.figures, row.stamp},
			wasDay(row.dayFigureKey)...))
	}
	for _, key := range w.goneDays {
		days = append(days, append([]any{staged, "d", project, key.repo, key.day, key.eval, key.deployRepo, nil, nil, nil}, wasDay(key)...))
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"eval_rebuild_day_figures"}, []string{"rebuild_id", "op", "project_key", "repo", "day", "eval_id",
		"deploy_repo", "fold_key", "figures", "rows_stamp", "held", "was_fold_key", "was_figures", "was_rows_stamp"}, pgx.CopyFromRows(days)); err != nil {
		return 0, fmt.Errorf("stage %d day figures of %s's first paint: %w", len(days), project, err)
	}
	return len(ranges) + len(days), nil
}

// fold folds and stages, in tx, the publishing transaction, before it writes its marks
// (markStaleCuts), the first paint of each cut of marks (the cuts it is about to mark, each with
// the evals its mark adds), in the byte order of the cuts' keys, for the cut's mark as tx reads it
// with marks' evals joined (mergedMark). Where p folds on connections of their own, each cut's
// fold runs there, reading the selection tx wrote (shadowSelection, planPaints), and tx checks
// that their staging's rows stand, where they staged any: a staging whose rows the cleanup deleted
// fails the publication. Otherwise tx folds each cut itself, reading the rows and the selection it
// wrote (scopeOf), and stages it under the staging the first cut with rows to stage begins
// (stagingFor). A cut whose project's figures are folded nowhere, or whose mark names a logged
// eval, is left owed. It keeps each cut it folded, with the plan, for record.
func (p *commitPaints) fold(ctx context.Context, tx pgx.Tx, scopeOf func(string) (*figureScope, error), marks map[staleCut][]string) error {
	p.marked, p.painted = len(marks), map[staleCut]paintPlan{}
	if len(marks) == 0 {
		return nil
	}
	cuts := slices.SortedFunc(maps.Keys(marks), compareStaleCuts)
	standing, err := readCutMarks(ctx, tx, cuts)
	if err != nil {
		return err
	}
	var plans map[staleCut]paintPlan
	if p.connections {
		selection, err := readShadowSelection(ctx, tx, projectsOf(cuts))
		if err != nil {
			return err
		}
		p.began = time.Now()
		if plans, err = p.planPaints(ctx, marks, standing, selection.setup); err != nil {
			return err
		}
		p.ended, p.planned = time.Now(), len(plans)
	}
	p.writeBegan = time.Now()
	defer func() { p.wrote += time.Since(p.writeBegan) }()
	if p.connections && p.staging != 0 {
		tag, err := tx.Exec(ctx, `update eval_rebuilds set updated_at = now() where id = $1 and state = 'staged' and staged`, p.staging)
		if err != nil {
			return fmt.Errorf("hold the staging %d of the first paints: %w", p.staging, err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("hold the staging %d of the first paints: its staged rows are gone", p.staging)
		}
	}
	for _, cut := range cuts {
		plan, planned := plans[cut]
		if !planned {
			stood, held := standing[cut]
			plan = paintPlan{adds: marks[cut], mark: mergedMark(stood, held, marks[cut])}
			scope, err := scopeOf(cut.project)
			if err != nil {
				return err
			}
			if scope == nil {
				continue
			}
			if plan, err = p.foldPlan(ctx, tx, tx, *scope, cut, plan); err != nil {
				return err
			}
			p.inTransaction++
		}
		if plan.none || plan.logged {
			continue
		}
		p.painted[cut], p.evals = plan, p.evals+plan.entries
		p.staged, p.stagedTook = p.staged+plan.staged, p.stagedTook+plan.stagedTook
	}
	return nil
}

// record records with each mark tx wrote (markStaleCuts' answer, by cut), in tx, the first paint
// fold folded of its cut, where the mark is the one the paint was folded for (the mark's generation
// rule): ready_through, and the staging that holds it, none where the fold staged no row of the cut
// (recordStagedPaint). A mark another transaction wrote between the read fold folded for and tx's
// (a readings write's, which names a logged eval) leaves the first paint owed, and points at no
// staging of tx's. It answers the cuts it recorded, in key order.
func (p *commitPaints) record(ctx context.Context, tx pgx.Tx, written map[staleCut]cutMark) ([]staleCut, error) {
	began := time.Now()
	defer func() { p.wrote += time.Since(began) }()
	cuts := slices.SortedFunc(maps.Keys(p.painted), compareStaleCuts)
	recorded := cuts[:0]
	for _, cut := range cuts {
		plan := p.painted[cut]
		if mark, held := written[cut]; !held || mark.generation != plan.mark.generation || !sameEvals(mark.evals, plan.mark.evals) {
			delete(p.painted, cut)
			p.left++
			continue
		}
		staging := p.staging
		if plan.staged == 0 {
			staging = 0
		}
		if err := recordStagedPaint(ctx, tx, cut, plan.mark.generation, plan.scope.through, staging); err != nil {
			return nil, err
		}
		recorded = append(recorded, cut)
	}
	return recorded, nil
}

// recordStagedPaint records with cut's mark, in tx, that the first paint of through is folded
// (ready_through), the end day the cut is whole through from tx's commit, with the staged rows laid
// over the stored ones (held_through, which a read of the cut answers through until the cut's next
// first paint: builtCut.answers), and the staging whose rows hold it (painted; none for staging 0,
// a fold that staged no row, the cut's stored figures holding its first paint already), where the
// mark's generation is still generation, as recordFirstPaint does. So a walk of a new UTC day that
// moves the figures' through on before the staging's merge leaves a read of the cut on the
// staging's end day, the stored rows of the walk's new end day unread, until the first paint of
// that end day is folded.
func recordStagedPaint(ctx context.Context, tx pgx.Tx, cut staleCut, generation int64, through time.Time, staging int64) error {
	if _, err := tx.Exec(ctx, `update eval_figure_cuts_stale set ready_through = $3, held_through = $3, painted = nullif($5::bigint, 0) where project_key = $1 and repo = $2 and generation = $4`,
		cut.project, cut.repo, through, generation, staging); err != nil {
		return fmt.Errorf("record the first paint of %s's stale cut of %s: %w", cut.project, cut.repo, err)
	}
	return nil
}

// log logs, once the publishing transaction has committed, its fold of the first paints (what: the
// settings rewrite, or the move of the default repositories), where it marked a cut: the form of
// the folds (connections, a move's on connections of their own; transaction, in the transaction
// alone), how many cuts' first paints it staged and recorded and how many evals they fold, of the
// cuts it marked; how many the folds on connections planned, how many it folded itself and how many
// cuts a mark written meanwhile left owed; how long the folds on connections took (fold_ms); the
// staging, how many rows the plans staged (staged_rows) and how long those stagings took, summed
// over the cuts (staged_ms); the transaction's time folding, staging and recording the first paints
// (write_ms, from write_began), its commit (commit_ms) and its whole time from its begin to its
// commit (transaction_ms).
func (p *commitPaints) log(what string, began, commitBegan, committed time.Time) {
	if p.marked == 0 {
		return
	}
	form := "transaction"
	if p.connections {
		form = "connections"
	}
	slog.Info("dispatch: the first paints folded before the commit", "write", what, "form", form, "cuts", len(p.painted), "evals", p.evals,
		"marked", p.marked, "planned", p.planned, "in_transaction", p.inTransaction, "left_owed", p.left,
		"fold_ms", p.ended.Sub(p.began).Milliseconds(), "staging", p.staging, "staged_rows", p.staged, "staged_ms", p.stagedTook.Milliseconds(),
		"write_ms", p.wrote.Milliseconds(), "write_began", p.writeBegan.UTC().Format(time.RFC3339Nano),
		"commit_ms", committed.Sub(commitBegan).Milliseconds(), "transaction_ms", committed.Sub(began).Milliseconds())
}

// mergeStagedPaints writes into the stored figures the first paints staged under each staging a
// mark points at (painted), each staging in a transaction of its own (mergeStagedPaint): the one a
// commit of the refresher's pointed its marks at, once that commit and its drain are done, and any
// a process that stopped between a commit and its merge left, a register write's among them, which
// a pass merges before its pages. A merge writes a staged row only where the stored row still
// stands as it was staged against (paintMergeStatements), as a read lays it only there
// (commitStaging), so a read before the merge and one after it read the same figures, and a
// stored row a write folded meanwhile stands. It answers how many stagings it merged.
func mergeStagedPaints(ctx context.Context, pool *store.Pool) (int, error) {
	rows, err := pool.Query(ctx, `select distinct painted from eval_figure_cuts_stale where painted is not null order by painted`)
	if err != nil {
		return 0, fmt.Errorf("read the stagings of the first paints owed to the stored figures: %w", err)
	}
	stagings, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, fmt.Errorf("read the stagings of the first paints owed to the stored figures: %w", err)
	}
	for _, staging := range stagings {
		if err := mergeStagedPaint(ctx, pool, staging); err != nil {
			return 0, err
		}
	}
	return len(stagings), nil
}

// mergeStagedPaint is mergeStagedPaints' merge of the staging staging, in a transaction of its
// own: the figures lock of each project of a cut whose mark points at it, in the byte order of
// their keys; then those marks, locked in the byte order of their keys, read again, so a mark the
// flip's first transaction pointed at its own staging since (markStagedCuts) is merged no row of;
// then the rows the staging holds of the cuts those marks name (paintMergeStatements); then those
// marks point at nothing: the stored figures' lock (5) before the marks (7), in the eval tables'
// lock order (defaults.go). It logs what it wrote.
func mergeStagedPaint(ctx context.Context, pool *store.Pool, staging int64) error {
	began := time.Now()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the merge of the first paints of the staging %d: %w", staging, err)
	}
	defer tx.Rollback(ctx)
	cutsOf := func(lock string) ([]string, []string, error) {
		rows, err := tx.Query(ctx, `select project_key, repo from eval_figure_cuts_stale where painted = $1 order by project_key collate "C", repo collate "C"`+lock, staging)
		if err != nil {
			return nil, nil, fmt.Errorf("read the cuts of the staging %d: %w", staging, err)
		}
		var projects, repos []string
		var project, repo string
		if _, err := pgx.ForEachRow(rows, []any{&project, &repo}, func() error {
			projects, repos = append(projects, project), append(repos, repo)
			return nil
		}); err != nil {
			return nil, nil, fmt.Errorf("read the cuts of the staging %d: %w", staging, err)
		}
		return projects, repos, nil
	}
	projects, _, err := cutsOf("")
	if err != nil || len(projects) == 0 {
		return err
	}
	for _, project := range slices.Compact(projects) {
		if err := lockProjectFigures(ctx, tx, project); err != nil {
			return err
		}
	}
	projects, repos, err := cutsOf(" for update")
	if err != nil {
		return err
	}
	written := []any{"staging", staging, "cuts", len(projects)}
	for _, statement := range paintMergeStatements {
		tag, err := tx.Exec(ctx, statement.sql, staging, projects, repos)
		if err != nil {
			return fmt.Errorf("merge the first paints of the staging %d (%s): %w", staging, statement.what, err)
		}
		written = append(written, strings.ReplaceAll(statement.what, " ", "_"), tag.RowsAffected())
	}
	if _, err := tx.Exec(ctx, `update eval_figure_cuts_stale set painted = null where painted = $1`, staging); err != nil {
		return fmt.Errorf("point the marks of the staging %d at nothing: %w", staging, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the merge of the first paints of the staging %d: %w", staging, err)
	}
	slog.Info("dispatch: the stored figures took in the first paints a commit staged", append(written, "transaction_ms", time.Since(began).Milliseconds())...)
	return nil
}

// paintMergeStatements is mergeStagedPaint's writes of the stored figures, each set-based over the
// rows the staging $1 staged of the cuts $2 and $3 name pairwise (project, repository), and
// sending nothing else, as a batch of a flip's apply writes its staged rows (stagedRangeApplies,
// stagedDayApplies): of the range rows, an update only where the stored row stands as it was
// staged against (was_*) and the staged row moves it, an insert only where none stood and none
// stands (on conflict do nothing), in the byte order of their keys, a staged row of a project
// deleted since left, and a delete only where the stored row stands as it was staged against;
// then the day rows the same way. A stored row a write folded since the staging's fold stands as
// that write left it: the overlay of the staging laid none over it (commitStaging), so a read
// after the merge reads what a read before it read.
var paintMergeStatements = []struct{ what, sql string }{
	{"range figures written", `
		update eval_range_figures f
		set fold_key = s.fold_key, figures = s.figures, oldest_updated_at = s.oldest_updated_at, built_by = b.built_by
		from unnest($2::text[], $3::text[]) as cut(project_key, repo)
		join eval_rebuild_range_figures s on s.rebuild_id = $1 and s.project_key = cut.project_key and s.repo = cut.repo
		join eval_rebuilds b on b.id = s.rebuild_id
		where s.op = 'u' and s.held and f.project_key = s.project_key and f.repo = s.repo and f.days = s.days and f.end_day = s.end_day
			and f.eval_id = s.eval_id and f.deploy_repo = s.deploy_repo
			and (f.fold_key, f.figures, f.oldest_updated_at) = (s.was_fold_key, s.was_figures, s.was_oldest_updated_at)
			and (f.fold_key, f.figures, f.oldest_updated_at) is distinct from (s.fold_key, s.figures, s.oldest_updated_at)`},
	{"range figures made", `
		insert into eval_range_figures (project_key, repo, days, end_day, eval_id, deploy_repo, fold_key, figures, oldest_updated_at, built_by)
		select s.project_key, s.repo, s.days, s.end_day, s.eval_id, s.deploy_repo, s.fold_key, s.figures, s.oldest_updated_at, b.built_by
		from unnest($2::text[], $3::text[]) as cut(project_key, repo)
		join eval_rebuild_range_figures s on s.rebuild_id = $1 and s.project_key = cut.project_key and s.repo = cut.repo
		join eval_rebuilds b on b.id = s.rebuild_id
		join projects p on p.key = s.project_key
		where s.op = 'u' and not s.held
		order by s.project_key collate "C", s.repo collate "C", s.days, s.end_day, s.eval_id collate "C", s.deploy_repo collate "C"
		on conflict (project_key, repo, days, end_day, eval_id, deploy_repo) do nothing`},
	{"range figures deleted", `
		delete from eval_range_figures f
		using unnest($2::text[], $3::text[]) as cut(project_key, repo)
		join eval_rebuild_range_figures s on s.rebuild_id = $1 and s.project_key = cut.project_key and s.repo = cut.repo
		where s.op = 'd' and f.project_key = s.project_key and f.repo = s.repo and f.days = s.days and f.end_day = s.end_day
			and f.eval_id = s.eval_id and f.deploy_repo = s.deploy_repo
			and (f.fold_key, f.figures, f.oldest_updated_at) = (s.was_fold_key, s.was_figures, s.was_oldest_updated_at)`},
	{"day figures written", `
		update eval_day_figures f
		set fold_key = s.fold_key, figures = s.figures, rows_stamp = s.rows_stamp, built_by = b.built_by
		from unnest($2::text[], $3::text[]) as cut(project_key, repo)
		join eval_rebuild_day_figures s on s.rebuild_id = $1 and s.project_key = cut.project_key and s.repo = cut.repo
		join eval_rebuilds b on b.id = s.rebuild_id
		where s.op = 'u' and s.held and f.project_key = s.project_key and f.repo = s.repo and f.day = s.day
			and f.eval_id = s.eval_id and f.deploy_repo = s.deploy_repo
			and (f.fold_key, f.figures, f.rows_stamp) = (s.was_fold_key, s.was_figures, s.was_rows_stamp)
			and (f.fold_key, f.figures, f.rows_stamp) is distinct from (s.fold_key, s.figures, s.rows_stamp)`},
	{"day figures made", `
		insert into eval_day_figures (project_key, repo, day, eval_id, deploy_repo, fold_key, figures, rows_stamp, built_by)
		select s.project_key, s.repo, s.day, s.eval_id, s.deploy_repo, s.fold_key, s.figures, s.rows_stamp, b.built_by
		from unnest($2::text[], $3::text[]) as cut(project_key, repo)
		join eval_rebuild_day_figures s on s.rebuild_id = $1 and s.project_key = cut.project_key and s.repo = cut.repo
		join eval_rebuilds b on b.id = s.rebuild_id
		join projects p on p.key = s.project_key
		where s.op = 'u' and not s.held
		order by s.project_key collate "C", s.repo collate "C", s.day, s.eval_id collate "C", s.deploy_repo collate "C"
		on conflict (project_key, repo, day, eval_id, deploy_repo) do nothing`},
	{"day figures deleted", `
		delete from eval_day_figures f
		using unnest($2::text[], $3::text[]) as cut(project_key, repo)
		join eval_rebuild_day_figures s on s.rebuild_id = $1 and s.project_key = cut.project_key and s.repo = cut.repo
		where s.op = 'd' and f.project_key = s.project_key and f.repo = s.repo and f.day = s.day
			and f.eval_id = s.eval_id and f.deploy_repo = s.deploy_repo
			and (f.fold_key, f.figures, f.rows_stamp) = (s.was_fold_key, s.was_figures, s.was_rows_stamp)`},
}

// mergedMark is the mark markStaleCuts writes of a cut whose mark stood as standing (held: a mark
// held it) when it marks it naming adds: the next generation, naming the evals of both, or every
// eval where the standing mark names every one; generation 1 naming adds where none held it. Its
// first paint and its refold are to begin.
func mergedMark(standing cutMark, held bool, adds []string) cutMark {
	if !held {
		return cutMark{generation: 1, evals: adds}
	}
	merged := cutMark{generation: standing.generation + 1}
	if standing.evals != nil {
		merged.evals = slices.Compact(slices.Sorted(slices.Values(slices.Concat(standing.evals, adds))))
	}
	return merged
}

// sameEvals reports whether two marks name the same evals: both every eval (nil), or the same ids.
func sameEvals(a, b []string) bool {
	return (a == nil) == (b == nil) && slices.Equal(a, b)
}

// readCutMarks reads, in q, the mark of each of cuts that a mark holds, by cut: readCutMark's read
// of several, in one statement.
func readCutMarks(ctx context.Context, q delivery.Querier, cuts []staleCut) (map[staleCut]cutMark, error) {
	projects, repos := make([]string, len(cuts)), make([]string, len(cuts))
	for index, cut := range cuts {
		projects[index], repos[index] = cut.project, cut.repo
	}
	rows, err := q.Query(ctx, `
		select s.project_key, s.repo, s.generation, s.ready_through, s.next_day, s.evals from eval_figure_cuts_stale s
		join unnest($1::text[], $2::text[]) as given(project_key, repo) on given.project_key = s.project_key and given.repo = s.repo
	`, projects, repos)
	if err != nil {
		return nil, fmt.Errorf("read the marks of %d stale cuts: %w", len(cuts), err)
	}
	marks := make(map[staleCut]cutMark, len(cuts))
	var cut staleCut
	var mark cutMark
	if _, err := pgx.ForEachRow(rows, []any{&cut.project, &cut.repo, &mark.generation, &mark.ready, &mark.next, &mark.evals}, func() error {
		marks[cut], mark = mark, cutMark{}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the marks of %d stale cuts: %w", len(cuts), err)
	}
	return marks, nil
}

// projectsOf is the projects of cuts, in key order, each once.
func projectsOf(cuts []staleCut) []string {
	projects := make([]string, 0, len(cuts))
	for _, cut := range cuts {
		projects = append(projects, cut.project)
	}
	slices.Sort(projects)
	return slices.Compact(projects)
}

// shadowSelection is the selection a move's transaction wrote, as it reads it once it has written
// it: the rows of the two views the evals' reads select a project's rows through, of the projects
// whose cuts it folds (eval_project_owners, eval_project_repos). Each fold connection reads it in
// place of the committed selection through temporary tables of those names (setup): an unqualified
// name finds a temporary table before any other, and every read of a first paint's fold names them
// unqualified. The views name the tables they read by themselves, which a temporary table of a
// table's name would not move, so the views themselves are shadowed.
type shadowSelection struct {
	ownerProjects, owners []string
	via                   []bool
	repoProjects, repos   []string
}

// readShadowSelection reads, in tx, the shadowSelection of projects.
func readShadowSelection(ctx context.Context, tx pgx.Tx, projects []string) (shadowSelection, error) {
	var s shadowSelection
	read := func(what, sql string, scans []any, add func()) error {
		rows, err := tx.Query(ctx, sql, projects)
		if err != nil {
			return fmt.Errorf("read %s for the first paints' folds: %w", what, err)
		}
		if _, err := pgx.ForEachRow(rows, scans, func() error {
			add()
			return nil
		}); err != nil {
			return fmt.Errorf("read %s for the first paints' folds: %w", what, err)
		}
		return nil
	}
	var project, owner, repo string
	var via bool
	if err := read("the keys the projects read", `select project_key, owner, via from eval_project_owners where project_key = any($1)`,
		[]any{&project, &owner, &via}, func() {
			s.ownerProjects, s.owners, s.via = append(s.ownerProjects, project), append(s.owners, owner), append(s.via, via)
		}); err != nil {
		return shadowSelection{}, err
	}
	if err := read("the projects' published defaults", `select project_key, repo from eval_project_repos where project_key = any($1)`,
		[]any{&project, &repo}, func() {
			s.repoProjects, s.repos = append(s.repoProjects, project), append(s.repos, repo)
		}); err != nil {
		return shadowSelection{}, err
	}
	return s, nil
}

// setup creates, in tx, a fold's transaction on a connection of its own, the temporary tables of
// the selection's names that hold s, each dropped when tx ends.
func (s shadowSelection) setup(ctx context.Context, tx pgx.Tx) error {
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`create temp table eval_project_owners (project_key text, owner text, via boolean) on commit drop`, nil},
		{`insert into pg_temp.eval_project_owners select * from unnest($1::text[], $2::text[], $3::boolean[])`, []any{s.ownerProjects, s.owners, s.via}},
		{`create temp table eval_project_repos (project_key text, repo text) on commit drop`, nil},
		{`insert into pg_temp.eval_project_repos select * from unnest($1::text[], $2::text[])`, []any{s.repoProjects, s.repos}},
	} {
		if _, err := tx.Exec(ctx, step.sql, append([]any{pgx.QueryExecModeDescribeExec}, step.args...)...); err != nil {
			return fmt.Errorf("hold the selection a move wrote for a first paint's fold: %w", err)
		}
	}
	return nil
}

// describedQuerier is q with each statement parsed as it runs (pgx.QueryExecModeDescribeExec), for
// a fold on a connection whose temporary tables shadow the selection (shadowSelection): a statement
// the connection prepared before it held them would read the committed relations.
type describedQuerier struct {
	q delivery.Querier
}

func (d describedQuerier) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return d.q.Query(ctx, sql, described(args)...)
}

func (d describedQuerier) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return d.q.QueryRow(ctx, sql, described(args)...)
}

// described is args led by pgx.QueryExecModeDescribeExec, where they name no mode of their own.
func described(args []any) []any {
	if len(args) > 0 {
		if _, named := args[0].(pgx.QueryExecMode); named {
			return args
		}
	}
	return append([]any{pgx.QueryExecModeDescribeExec}, args...)
}
