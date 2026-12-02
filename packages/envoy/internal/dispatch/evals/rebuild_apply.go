package evals

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
)

// A rebuild's flip holds no project's stored figures for longer than one batch. Its first
// transaction (flipRebuild, flipStatements) flips the day rows, the members, the serving records,
// the walks and the figures' marker, and writes no stored figure: in their place it marks stale
// every cut whose figures the rebuild staged, naming the evals it staged them of (markStagedCuts).
// From its commit a read of such an eval in such a cut folds the day rows it flipped
// (builtCut.serves), the fold the staged figures hold, and every other eval reads its stored
// figures, which the rebuild found the fold of those rows already, so it staged none of them. The
// refold of each of those marks (refoldStaleCuts) then applies the staged figures rather than
// folding the rows again: the first paint of every marked cut first (applyStagedPaint), then each
// cut newest end day first (applyStagedEnds), each batch a transaction of its own under the
// project's figures lock alone, sized to the refold's budget (refoldBatchDays), each moving the
// mark on as a batch of the refold does, the last deleting it. A read of an eval the mark names
// reads its stored figures as soon as the batch that applied the rows it reads has committed
// (builtCut.refolded), the same fold of the same rows it folded before.
//
// No batch writes a staged figure over a write made since the rebuild began building: a statement
// trigger on eval_days records each key, eval and day a statement moves while the rebuild builds,
// and once it flipped while its marks apply its staging (eval_rebuild_moved, migration
// 20261120072042), and each statement of a batch leaves a staged figure that folds a recorded day
// (stagedRangeApplies). The record names no cut, so the batch leaves such a figure in every cut of
// the eval, in one whose rows no write moved too, where no read of the change log folds it again.
// So a batch that left one (stagedSkipped) commits what it applied, moves the mark on by nothing,
// and is followed at once by a batch that folds from the rows, as a refold batch does, under the
// locks of the logged evals the mark names: the cut's first paint, or the newest end days of the
// span, as many as the time of such folds alone holds within the refold's budget
// (refoldStaleBatch). Each such batch logs as a refold batch does, saying it fell back.
//
// A mark made again since the flip (generation above 1), by a move of a default repository, a
// rewrite, a readings write past its inline bound, a new fold key or the rename pass, folds the
// rows again as every other refold does, and leaves the staged figures unused (stagedOf); so does
// a cut a mark held already when the flip marked it, whose refold owes the evals of both marks.

// stagedMark is what a flip marks of one cut: the evals whose figures the rebuild staged in it, in
// the byte order of their ids, and the first end day those staged figures hold (a staged range's
// end day, or the day after a staged day's).
type stagedMark struct {
	cut   staleCut
	evals []string
	first time.Time
}

// stagedMarks reads, on the pool, the cuts whose figures the rebuild rb staged (stagedMark), in
// the byte order of their keys: one read of rb's staged range and day figures, grouped by cut and
// eval.
func (s *Store) stagedMarks(ctx context.Context, rb int64) ([]stagedMark, error) {
	rows, err := s.database.Pool.Query(ctx, `
		select project_key, repo, array_agg(eval_id order by eval_id collate "C"), min(first_end)
		from (
			select project_key, repo, eval_id, min(first_end) as first_end
			from (
				select project_key, repo, eval_id, min(end_day) as first_end from eval_rebuild_range_figures where rebuild_id = $1
				group by project_key, repo, eval_id
				union all
				select project_key, repo, eval_id, min(day) + 1 from eval_rebuild_day_figures where rebuild_id = $1
				group by project_key, repo, eval_id
			) staged
			group by project_key, repo, eval_id
		) evals
		group by project_key, repo
		order by project_key collate "C", repo collate "C"
	`, rb)
	if err != nil {
		return nil, fmt.Errorf("read the cuts the rebuild %d staged figures of: %w", rb, err)
	}
	var marks []stagedMark
	var one stagedMark
	if _, err := pgx.ForEachRow(rows, []any{&one.cut.project, &one.cut.repo, &one.evals, &one.first}, func() error {
		one.first = measures.Midnight(one.first)
		marks, one = append(marks, one), stagedMark{}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the cuts the rebuild %d staged figures of: %w", rb, err)
	}
	return marks, nil
}

// markStagedCuts marks stale, in tx, the first transaction of the flip of the rebuild rb, each cut
// of staged, naming the evals the rebuild staged figures of in it (markStaleCuts), and, on the mark
// of each cut no mark held before, generation 1, records rb and the first end day its staged
// figures hold, for the mark's refold to apply them (staged_rebuild, staged_first), in statements
// of at most statementBytes: a cut a mark held already is marked at its next generation, whose
// refold folds the rows of the evals of both marks again. It writes the marks after the flip's day
// rows, so no mark of rb stands while they move, and the record of the days moved since rb began
// (eval_rebuild_moved, migration 20261120072042) holds none of them. It answers how many cuts it
// marked and how many of them apply staged figures.
func markStagedCuts(ctx context.Context, tx pgx.Tx, rb int64, staged []stagedMark) (int, int64, error) {
	marks := make(map[staleCut][]string, len(staged))
	for _, one := range staged {
		marks[one.cut] = one.evals
	}
	written, err := markStaleCuts(ctx, tx, marks)
	if err != nil {
		return 0, 0, err
	}
	fresh := slices.DeleteFunc(slices.Clone(staged), func(one stagedMark) bool {
		mark, held := written[one.cut]
		return !held || mark.generation != 1
	})
	var applying int64
	size := func(one *stagedMark) int { return 3*4 + len(one.cut.project) + len(one.cut.repo) + 4 }
	for chunk := range statementChunks(fresh, paramBytes(3)+4+8, size) {
		projects, repos, firsts := make([]string, len(chunk)), make([]string, len(chunk)), make([]time.Time, len(chunk))
		for index, one := range chunk {
			projects[index], repos[index], firsts[index] = one.cut.project, one.cut.repo, one.first
		}
		tag, err := tx.Exec(ctx, `
			update eval_figure_cuts_stale s set staged_rebuild = $1, staged_first = given.first_end
			from unnest($2::text[], $3::text[], $4::date[]) as given(project_key, repo, first_end)
			where s.project_key = given.project_key and s.repo = given.repo and s.generation = 1
		`, rb, projects, repos, firsts)
		if err != nil {
			return 0, 0, fmt.Errorf("record the staged figures of %d cuts the flip of the rebuild %d marked: %w", len(chunk), rb, err)
		}
		applying += tag.RowsAffected()
	}
	return len(written), applying, nil
}

// stagedOwners is the keys the project $2 reads (eval_project_owners: its own, then the owner keys
// it reads), read once for each statement of a batch, under which movedProbe looks up the days a
// statement moved since the rebuild $1 began building (eval_rebuild_moved, migration
// 20261120072042).
const stagedOwners = `
		with owners as materialized (select o.owner from eval_project_owners o where o.project_key = $2)`

// movedProbe is the condition that a day a staged figure s folds holds a day row a statement moved
// under a key of owners, under the key's own eval id: a staged range s.days days long ending on
// s.end_day folds the days from s.end_day - s.days to the day before s.end_day, and a staged day
// figure its own day. %s is the first day and %s the end, exclusive. Each key's probe is a lateral
// subquery that stops at its first row (limit 1), which Postgres plans on its own and never joins
// into the outer query, so it is one range of eval_rebuild_moved's primary key (rebuild, key, eval,
// day) bounded by all four columns: a staged figure costs an index lookup a key. Written as a join
// of owners and eval_rebuild_moved, the planner, which takes owners for hundreds of keys
// (eval_project_owners' estimate) where a project reads a few, merged the two and probed the index
// by the rebuild and the days alone, reading every eval's moved days of the staged figure's span.
const movedProbe = `exists (select 1 from owners o cross join lateral (
				select 1 from eval_rebuild_moved m where m.rebuild_id = $1 and m.project_key = o.owner
					and m.eval_id = o.owner || substr(s.eval_id, length(s.project_key) + 1) and m.day >= %s and m.day < %s
				limit 1) moved)`

// rangeUnmoved and dayUnmoved are the condition that no day a staged range figure, and a staged
// day figure, folds was moved (movedProbe); rangeMoved and dayMoved that one was.
var (
	rangeUnmoved = "\n\t\t\tand not " + fmt.Sprintf(movedProbe, "s.end_day - s.days", "s.end_day")
	dayUnmoved   = "\n\t\t\tand not " + fmt.Sprintf(movedProbe, "s.day", "s.day + 1")
	rangeMoved   = "\n\t\t\tand " + fmt.Sprintf(movedProbe, "s.end_day - s.days", "s.end_day")
	dayMoved     = "\n\t\t\tand " + fmt.Sprintf(movedProbe, "s.day", "s.day + 1")
)

// stagedRangeApplies applies a rebuild's staged range figures ($1) of one cut (project $2, repo
// $3) ending on the end days $5, of every length of $4 (FigureLengths, so each length is a range of
// the staged rows' primary key), each in the byte order of its keys: an update only where the
// stored figure stands as it was staged against (was_*), an insert where no stored figure stood and
// none stands (on conflict do nothing), and a delete only where the stored figure stands as it was
// staged against. So a stored figure a write moved since it was staged is left as that write left
// it: the write folded it from the rows as they stood. And each leaves a staged figure that folds a
// day whose rows a statement moved since the rebuild began building (rangeUnmoved): such a write
// may leave the stored figure as it was staged against, a write of a build that folds no stored
// figure or one whose fold answers those figures again, and the staged figure then folds rows that
// no longer stand. The batch's check after them (stagedSkipped) finds each figure so left, and its
// span is folded from the rows instead. A staged row of a project deleted since is left.
var stagedRangeApplies = []struct{ what, sql string }{
	{"range figures written", stagedOwners + `
		update eval_range_figures f
		set fold_key = s.fold_key, figures = s.figures, oldest_updated_at = s.oldest_updated_at, built_by = b.built_by
		from eval_rebuild_range_figures s join eval_rebuilds b on b.id = s.rebuild_id
		where s.rebuild_id = $1 and s.project_key = $2 and s.repo = $3 and s.days = any($4::int[]) and s.end_day = any($5::date[])
			and s.op = 'u' and s.held and f.project_key = s.project_key and f.repo = s.repo and f.days = s.days
			and f.end_day = s.end_day and f.eval_id = s.eval_id and f.deploy_repo = s.deploy_repo
			and (f.fold_key, f.figures, f.oldest_updated_at) = (s.was_fold_key, s.was_figures, s.was_oldest_updated_at)` + rangeUnmoved},
	{"range figures made", stagedOwners + `
		insert into eval_range_figures (project_key, repo, days, end_day, eval_id, deploy_repo, fold_key, figures, oldest_updated_at, built_by)
		select s.project_key, s.repo, s.days, s.end_day, s.eval_id, s.deploy_repo, s.fold_key, s.figures, s.oldest_updated_at, b.built_by
		from eval_rebuild_range_figures s join eval_rebuilds b on b.id = s.rebuild_id join projects p on p.key = s.project_key
		where s.rebuild_id = $1 and s.project_key = $2 and s.repo = $3 and s.days = any($4::int[]) and s.end_day = any($5::date[])
			and s.op = 'u' and not s.held` + rangeUnmoved + `
		order by s.days, s.end_day, s.eval_id collate "C", s.deploy_repo collate "C"
		on conflict (project_key, repo, days, end_day, eval_id, deploy_repo) do nothing`},
	{"range figures deleted", stagedOwners + `
		delete from eval_range_figures f using eval_rebuild_range_figures s
		where s.rebuild_id = $1 and s.project_key = $2 and s.repo = $3 and s.days = any($4::int[]) and s.end_day = any($5::date[])
			and s.op = 'd' and f.project_key = s.project_key and f.repo = s.repo and f.days = s.days
			and f.end_day = s.end_day and f.eval_id = s.eval_id and f.deploy_repo = s.deploy_repo
			and (f.fold_key, f.figures, f.oldest_updated_at) = (s.was_fold_key, s.was_figures, s.was_oldest_updated_at)` + rangeUnmoved},
}

// stagedDayApplies applies a rebuild's staged day figures ($1) of one cut (project $2, repo $3) of
// the days from $4 to $5, exclusive, a range of the staged rows' primary key, as stagedRangeApplies
// applies its ranges, and leaves, as it does, the staged figure of a day whose rows a statement
// moved since the rebuild began building (dayUnmoved).
var stagedDayApplies = []struct{ what, sql string }{
	{"day figures written", stagedOwners + `
		update eval_day_figures f
		set fold_key = s.fold_key, figures = s.figures, rows_stamp = s.rows_stamp, built_by = b.built_by
		from eval_rebuild_day_figures s join eval_rebuilds b on b.id = s.rebuild_id
		where s.rebuild_id = $1 and s.project_key = $2 and s.repo = $3 and s.day >= $4 and s.day < $5
			and s.op = 'u' and s.held and f.project_key = s.project_key and f.repo = s.repo and f.day = s.day
			and f.eval_id = s.eval_id and f.deploy_repo = s.deploy_repo
			and (f.fold_key, f.figures, f.rows_stamp) = (s.was_fold_key, s.was_figures, s.was_rows_stamp)` + dayUnmoved},
	{"day figures made", stagedOwners + `
		insert into eval_day_figures (project_key, repo, day, eval_id, deploy_repo, fold_key, figures, rows_stamp, built_by)
		select s.project_key, s.repo, s.day, s.eval_id, s.deploy_repo, s.fold_key, s.figures, s.rows_stamp, b.built_by
		from eval_rebuild_day_figures s join eval_rebuilds b on b.id = s.rebuild_id join projects p on p.key = s.project_key
		where s.rebuild_id = $1 and s.project_key = $2 and s.repo = $3 and s.day >= $4 and s.day < $5
			and s.op = 'u' and not s.held` + dayUnmoved + `
		order by s.day, s.eval_id collate "C", s.deploy_repo collate "C"
		on conflict (project_key, repo, day, eval_id, deploy_repo) do nothing`},
	{"day figures deleted", stagedOwners + `
		delete from eval_day_figures f using eval_rebuild_day_figures s
		where s.rebuild_id = $1 and s.project_key = $2 and s.repo = $3 and s.day >= $4 and s.day < $5
			and s.op = 'd' and f.project_key = s.project_key and f.repo = s.repo and f.day = s.day
			and f.eval_id = s.eval_id and f.deploy_repo = s.deploy_repo
			and (f.fold_key, f.figures, f.rows_stamp) = (s.was_fold_key, s.was_figures, s.was_rows_stamp)` + dayUnmoved},
}

// storedRangeOf and storedDayOf are the stored figure of the key of a staged range figure and of a
// staged day figure s.
const (
	storedRangeOf = `select 1 from eval_range_figures f where f.project_key = s.project_key and f.repo = s.repo and f.days = s.days
					and f.end_day = s.end_day and f.eval_id = s.eval_id and f.deploy_repo = s.deploy_repo`
	storedDayOf = `select 1 from eval_day_figures f where f.project_key = s.project_key and f.repo = s.repo and f.day = s.day
					and f.eval_id = s.eval_id and f.deploy_repo = s.deploy_repo`
)

// stagedSkipped is the check a batch makes after its statements (applyStagedFigures), with their
// parameters and the days from $6 to $7, exclusive: whether they left a staged figure of the cut
// they would have written but for a day a statement moved since the rebuild began building
// (rangeMoved, dayMoved), one whose key's stored figure stands as it was staged against, or none
// stands of a figure to make. The record of the moved days (eval_rebuild_moved) names a key, an
// eval and a day and no cut, so the statements leave such a figure in every cut of the eval, also
// in one whose rows the write did not touch; there the stored figure stays as it stood before the
// flip, and no read of the change log folds it again where the cut's own rows of the day stand as
// its stored day figure records them, or the cut holds none. Both are needed: the statements' skip
// keeps the batch from committing a staged figure over such a write, and this check, which reads
// what they left as it was staged against, could not tell such a figure from an applied one once a
// statement had written it. It reads the staged figures only where a statement moved a day row of
// one of the project's keys since the rebuild began building at all, a check made once, a probe of
// eval_rebuild_moved's primary key a key: where none did, no staged figure folds a moved day.
var stagedSkipped = stagedOwners + `
		select case when exists (select 1 from owners o cross join lateral (
				select 1 from eval_rebuild_moved m where m.rebuild_id = $1 and m.project_key = o.owner limit 1) moved)
			then exists (
				select 1 from eval_rebuild_range_figures s
				where s.rebuild_id = $1 and s.project_key = $2 and s.repo = $3 and s.days = any($4::int[]) and s.end_day = any($5::date[])
					and case when s.op = 'u' and not s.held then not exists (` + storedRangeOf + `)
						else exists (` + storedRangeOf + `
							and (f.fold_key, f.figures, f.oldest_updated_at) = (s.was_fold_key, s.was_figures, s.was_oldest_updated_at)) end` + rangeMoved + `
			) or exists (
				select 1 from eval_rebuild_day_figures s
				where s.rebuild_id = $1 and s.project_key = $2 and s.repo = $3 and s.day >= $6 and s.day < $7
					and case when s.op = 'u' and not s.held then not exists (` + storedDayOf + `)
						else exists (` + storedDayOf + `
							and (f.fold_key, f.figures, f.rows_stamp) = (s.was_fold_key, s.was_figures, s.was_rows_stamp)) end` + dayMoved + `
			)
			else false end`

// stagedBatch is one batch of a cut's staged figures (applyStagedFigures): its end days, from first
// through last (both the last end day of the first paint for a first-paint batch,
// applyStagedPaint), what each of its statements wrote, made or deleted, as the pairs of its line
// (logStagedBatch), when it took the project's figures lock, and whether it left a staged figure
// for a moved day (stagedSkipped).
type stagedBatch struct {
	first, last time.Time
	written     []any
	locked      time.Time
	skipped     bool
}

// writtenNone is what a batch that sends no statement wrote (applyStagedEnds): each statement of
// stagedRangeApplies and stagedDayApplies, named as applyStagedFigures names it, with no row.
func writtenNone() []any {
	written := make([]any, 0, 2*(len(stagedRangeApplies)+len(stagedDayApplies)))
	for _, statement := range slices.Concat(stagedRangeApplies, stagedDayApplies) {
		written = append(written, strings.ReplaceAll(statement.what, " ", "_"), int64(0))
	}
	return written
}

// applyStagedFigures applies, in tx, the figures the rebuild rb staged of cut's ranges ending on
// each end day of ends and of its days (stagedRangeApplies, stagedDayApplies), once tx holds the
// project's figures lock (lockProjectFigures), the one lock it takes: so no writer of the project's
// stored figures runs beside it, and none waits for it longer than the batch. It takes no lock of
// an eval: it reads no day row, and a readings write that moves a stored figure it applies, under
// that eval's lock, waits for the figures lock before it writes one, and folds the rows as they
// stand. It then checks whether the statements left a staged figure for a day moved since the
// rebuild began (stagedSkipped), one more statement whose probes of eval_rebuild_moved are the
// statements' own. A write whose moved day commits after the check moves its rows' stamps past
// the figures the batch wrote, and the figures' read of its change folds them again
// (movedFigureDays). It answers the batch, its end days left to its caller: what each statement
// wrote, named as flipRebuild names its own, when it took the lock, and whether the check found
// such a figure.
func applyStagedFigures(ctx context.Context, tx pgx.Tx, rb int64, cut staleCut, ends figureEnds) (stagedBatch, error) {
	if err := lockProjectFigures(ctx, tx, cut.project); err != nil {
		return stagedBatch{}, err
	}
	batch := stagedBatch{written: make([]any, 0, 2*(len(stagedRangeApplies)+len(stagedDayApplies))), locked: time.Now()}
	endDays := slices.Collect(ends.endDays())
	for _, statement := range stagedRangeApplies {
		tag, err := tx.Exec(ctx, statement.sql, rb, cut.project, cut.repo, FigureLengths, endDays)
		if err != nil {
			return stagedBatch{}, fmt.Errorf("apply the staged figures of %s's cut of %s (%s): %w", cut.project, cut.repo, statement.what, err)
		}
		batch.written = append(batch.written, strings.ReplaceAll(statement.what, " ", "_"), tag.RowsAffected())
	}
	for _, statement := range stagedDayApplies {
		tag, err := tx.Exec(ctx, statement.sql, rb, cut.project, cut.repo, ends.days.From, ends.days.To)
		if err != nil {
			return stagedBatch{}, fmt.Errorf("apply the staged figures of %s's cut of %s (%s): %w", cut.project, cut.repo, statement.what, err)
		}
		batch.written = append(batch.written, strings.ReplaceAll(statement.what, " ", "_"), tag.RowsAffected())
	}
	if err := tx.QueryRow(ctx, stagedSkipped, rb, cut.project, cut.repo, FigureLengths, endDays, ends.days.From, ends.days.To).Scan(&batch.skipped); err != nil {
		return stagedBatch{}, fmt.Errorf("check the staged figures of %s's cut of %s for moved days: %w", cut.project, cut.repo, err)
	}
	return batch, nil
}

// applyStagedPaint is the first-paint batch of cut whose mark applies a flip's staged figures
// (cutMark.staged), in tx: it applies the staged figures of paint, the first paint of
// scope.through (firstPaintOf), and records scope.through with the mark (recordFirstPaint) where
// its generation is the one read. From its commit a first paint of the cut reads the stored
// figures of every eval the mark names (builtCut.refolded). Where the apply left a staged figure
// for a moved day (stagedSkipped) it records no first paint, and answers the paint skipped: its
// caller commits what it applied and folds the first paint from the rows (foldOwedFirstPaint). It
// answers the first paint, applied, and when it took the figures lock.
func applyStagedPaint(ctx context.Context, tx pgx.Tx, scope figureScope, cut staleCut, mark cutMark, paint figureEnds) (FirstPaint, time.Time, error) {
	batch, err := applyStagedFigures(ctx, tx, mark.staged.rebuild, cut, paint)
	if err != nil {
		return FirstPaint{}, time.Time{}, err
	}
	batch.first, batch.last = scope.through, scope.through
	applied := FirstPaint{Applied: true, Through: scope.through, Evals: len(mark.evals), staged: batch}
	if batch.skipped {
		return applied, batch.locked, nil
	}
	if err := recordFirstPaint(ctx, tx, cut, scope.through, mark.generation); err != nil {
		return FirstPaint{}, batch.locked, err
	}
	applied.Folded = true
	return applied, batch.locked, nil
}

// applyStagedEnds is a batch of at most days end days of cut's staged figures past its first paint,
// whose mark applies them (cutMark.staged), in tx, as refoldCut is a batch of a refold: from last,
// the newest end day the mark's refold has not applied, or, where it is to begin, the last end day
// its project's figures are folded through (refoldStaleOnce), back towards the first end day the
// staged figures hold, the ranges ending on each and the day before each (endsThrough,
// applyStagedFigures). An end day past the last the rebuild folded holds no staged figure: the
// figures walk folded it from the rows the flip left. It answers the newest end day it left,
// whether it applied the first end day the staged figures hold, and the batch; where the batch
// left a staged figure for a moved day (stagedBatch.skipped) its caller moves the mark on by
// neither, and folds the span's newest end days from the rows (refoldStaleBatch).
func applyStagedEnds(ctx context.Context, tx pgx.Tx, cut staleCut, mark cutMark, last time.Time, days int) (time.Time, bool, stagedBatch, error) {
	start := mark.staged.first
	if last.Before(start) {
		return last, true, stagedBatch{first: start, last: last, written: writtenNone()}, nil
	}
	first := last.AddDate(0, 0, 1-max(days, 1))
	if first.Before(start) {
		first = start
	}
	batch, err := applyStagedFigures(ctx, tx, mark.staged.rebuild, cut, endsThrough(first, last))
	if err != nil {
		return time.Time{}, false, stagedBatch{}, err
	}
	batch.first, batch.last = first, last
	return first.AddDate(0, 0, -1), first.Equal(start), batch, nil
}

// logStagedBatch logs one batch of a cut's staged figures: the first paint (paint) or its end days,
// from the batch's first through its last, whether the cut is done, whether it left a staged figure
// for a moved day (moved_left: the batch then folds from the rows, and logs that fold too), what
// each of its statements wrote, how long its transaction took and how long it held the project's
// figures lock.
func logStagedBatch(cut staleCut, paint bool, batch stagedBatch, done bool, took, held time.Duration) {
	args := append([]any{"project", cut.project, "repo", cut.repo, "first_paint", paint, "first_end", batch.first.Format(time.DateOnly),
		"last_end", batch.last.Format(time.DateOnly), "done", done, "moved_left", batch.skipped}, batch.written...)
	slog.Info("dispatch: the eval day-row refresher applied a batch of a rebuild's staged figures",
		append(args, "transaction_ms", took.Milliseconds(), "figures_lock_ms", held.Milliseconds())...)
}
