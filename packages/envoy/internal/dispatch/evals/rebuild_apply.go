package evals

import (
	"context"
	"errors"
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
// every cut whose figures the rebuild staged, naming the evals it staged them of, whatever mark
// held the cut before (markStagedCuts). From its commit a first paint of such a cut lays the staged
// figures over the stored ones where the batch that applies each would write it now (flipStaging),
// and reads no day row; a read of an older range of an eval the mark names folds the day rows it
// flipped (builtCut.serves), the fold the staged figures hold, and every other eval reads its
// stored figures, which the rebuild found the fold of those rows already, so it staged none of
// them. The refold of each of those marks (refoldStaleCuts) then applies the staged figures rather
// than folding the rows again: the first paint of every marked cut first (applyStagedPaint), then
// each cut newest end day first (applyStagedEnds), each batch a transaction of its own under the
// project's figures lock alone, sized to the refold's budget (refoldBatchDays), each moving the
// mark on as a batch of the refold does, the last deleting it. A read of an eval the mark names
// reads its stored figures as soon as the batch that applied the rows it reads has committed
// (builtCut.refolded), the same fold of the same rows it read before.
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
// A cut a mark held already when the flip marked it is marked at its next generation, and its
// refold applies the staged figures too: the rebuild folded again before the flip every write that
// moved what a cut reads or an eval's definition since its fold (a `refold` record of a default
// move or a register write, queueRefolds), and a write that moved day rows or stored figures since
// is left to a fold of the rows as above. A mark made again since the flip (another generation
// than the flip wrote), by a move of a default repository, a rewrite, a readings write past its
// inline bound, a new fold key or the rename pass, folds the rows again as every other refold
// does, and leaves the staged figures unused (stagedOf).
//
// A write that moves what a project's cuts read, or an eval's definition, while the rebuild builds
// records it in the rebuild's queue (family `refold`): a default move's page commit records each
// project whose cut it marks, every eval of it (recordMovedRefolds), and a register write that
// moves a logged eval's fold key records that eval alone (recordDefinitionRefold). A short
// transaction of the refresher's own then queues the record's end days for the rebuild's figures
// walk to fold again (queueRefolds), of every eval of the project or of the one eval, from the
// earliest first end day of the rows they read, of their stored figures and of their staged ones (a
// move can drop rows a project read, whose figures the fold again then deletes), through the last:
// right after a move's commit, at the start of every pass, and in the flip's pass before it reads
// the queue, so no record a process left between a commit and its queue stands past the next pass.
// The pass folds those end days at a refold's pace, before the other queued end days and none of
// them of the gap's batch (verifyQueued). The flip's first transaction checks, as its last
// statement before its commit, that no such record stands (refoldsQueued), under a lock a register
// write takes in share mode as it records one (refoldLockNamespace), and rolls back where one does,
// logging the records it found: the next pass queues them, folds them again and flips. Only a
// write that records one in the span from that pass's queue to the flip's check holds the flip
// back, so the flip goes through in the first pass whose span no such write falls in, whatever
// writes came before.

// refoldFamily is the family of a `refold` record of a rebuild's queue (eval_rebuild_reverify): a
// project, the eval whose figures its figures walk folds again ("" for every eval of the project)
// and refoldFirst (recordMovedRefolds, recordDefinitionRefold, queueRefolds), which no trigger
// locks for.
const refoldFamily = "refold"

// refoldFirst is the day every `refold` record names (recordMovedRefolds,
// recordDefinitionRefold): queueRefolds takes a record's end days from the start of its eval or
// project (refoldStart), so the day keys the record and folds nothing.
var refoldFirst = time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)

// refoldLockNamespace is the first key of the lock ("RFLD") that keeps a register write's
// `refold` record (recordDefinitionRefold) and the flip's check for one (refoldsQueued) apart: the
// transaction advisory lock (refoldLockNamespace, 0), which the flip's first transaction takes
// alone just before its check, its last statement but its commit, and holds to its commit, and a
// register write takes in share mode as it records one, after its marks. So a record the check does
// not see is of a write that commits after the flip: its own staging then lies over the flip's, its
// mark is made after the flip's, and its refold folds the rows (stagedOf). A register write waits
// for it at most the flip's check and commit. A default move's record needs no lock: the refresher
// commits it, in a page of a pass, and the flip in another part of a pass, one pass at a time. No
// other family of the module's two-key locks takes this first key (duty.leaseNamespace lists
// them). It is in no step of the eval tables' lock order (defaults.go): each takes it after its
// marks and takes no lock after it.
const refoldLockNamespace int32 = 0x52464C44

// errRefoldsQueued is the flip's first transaction's answer where a `refold` record of its rebuild
// stands (refoldsQueued): it rolls back, and a later pass queues and folds the record before it
// flips.
var errRefoldsQueued = errors.New("evals: a refold record stands queued for the rebuild")

// refoldsQueued takes, in tx, the flip's first transaction of rb, the refold lock
// (refoldLockNamespace) and answers how many `refold` records rb's queue holds.
func refoldsQueued(ctx context.Context, tx pgx.Tx, rb int64) (int, error) {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, 0)`, refoldLockNamespace); err != nil {
		return 0, fmt.Errorf("take the lock of the rebuild %d's refold records: %w", rb, err)
	}
	var n int
	if err := tx.QueryRow(ctx, `select count(*) from eval_rebuild_reverify where rebuild_id = $1 and family = $2`, rb, refoldFamily).Scan(&n); err != nil {
		return 0, fmt.Errorf("read the rebuild %d's refold records: %w", rb, err)
	}
	return n, nil
}

// recordDefinitionRefold records, in tx, a register write's that moved the fold key of
// definition's eval (Store.Register), under the refold lock in share mode (refoldLockNamespace),
// the eval and its project in the queue of the rebuild that is building where its figures walk
// folds the project (a `refold` record of that eval alone, of refoldFirst): one statement, which
// inserts nothing where no rebuild builds or the eval holds no day row. It takes no figures lock.
func recordDefinitionRefold(ctx context.Context, tx pgx.Tx, definition Definition) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock_shared($1, 0)`, refoldLockNamespace); err != nil {
		return fmt.Errorf("take the lock of the rebuild's refold records: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into eval_rebuild_reverify (rebuild_id, project_key, family, day, eval_id, refold)
		select w.rebuild_id, w.project_key, $3, $5, $2, true
		from eval_rebuild_walks w
		join eval_rebuilds b on b.id = w.rebuild_id and b.state = 'building'
		where w.family = $4 and w.project_key = $1 and exists (select 1 from eval_days d where d.project_key = $1 and d.eval_id = $2)
		on conflict do nothing
	`, definition.ProjectKey, definition.EvalID, refoldFamily, walkFigures, refoldFirst); err != nil {
		return fmt.Errorf("record the definition change of %s for the rebuild: %w", definition.EvalID, err)
	}
	return nil
}

// recordMovedRefolds records, in tx, a page's commit that publishes a move of the default
// repositories, each of projects, those whose cuts the move marks, in the queue of the rebuild that
// is building where its figures walk folds the project (a `refold` record of every eval of the
// project, "", of refoldFirst): one statement, which inserts nothing where no rebuild builds. A move
// writes no day row and no stored figure before its merge, so neither eval_rebuild_moved nor was_*
// sees what it moved; the record has the rebuild fold the project's figures again under the new
// defaults before it flips. It takes no figures lock.
func recordMovedRefolds(ctx context.Context, tx pgx.Tx, projects []string) error {
	if len(projects) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		insert into eval_rebuild_reverify (rebuild_id, project_key, family, day, refold)
		select w.rebuild_id, w.project_key, $2, $3, true
		from eval_rebuild_walks w join eval_rebuilds b on b.id = w.rebuild_id and b.state = 'building'
		where w.family = $4 and w.project_key = any($1)
		order by w.project_key collate "C"
		on conflict do nothing
	`, projects, refoldFamily, refoldFirst, walkFigures); err != nil {
		return fmt.Errorf("record the move of %v for the rebuild: %w", projects, err)
	}
	return nil
}

// refoldQueueHook, nil in production, is called by queueRefolds in its transaction just before its
// commit; an error it answers rolls the transaction back (refolds_test.go).
var refoldQueueHook func(ctx context.Context, tx pgx.Tx) error

// queueRefolds queues, in a transaction of its own, for each `refold` record of the building
// rebuild, the end days of the record's scope, its eval (a register write's,
// recordDefinitionRefold) or every eval of its project ("", a default move's, recordMovedRefolds),
// from the scope's start (refoldStart) through the last end day figures are stored for (FigureLead
// days after today), each under the record's eval and marked a refold record's (refold), for the
// rebuild's figures walk to fold again at a refold's pace (verifyQueued), and drops the records it
// read. An end day a trigger queued already (eval "", not a refold record's) takes the mark, so a
// project's record folds it at a refold's pace too; a trigger's later insert of it does nothing. A
// scope's start is the earliest of three first end days, so the fold again reaches every figure the
// record may have moved: that of the rows it reads now (figuresStart's), that of its stored
// figures, and that of the figures the rebuild staged of it. A move can drop rows a project read, so
// the rows it reads after the move can begin later than the figures folded of the rows before it,
// stored and staged, which the fold again then deletes (stageFigures stages each stored one no row
// holds any more, after deleting the staged ones). A record of a scope with no start, no row and no
// figure, is dropped. It takes the figures lock of each of those projects in the byte order of their
// keys first, as every queue insert takes it (eval_rebuild_reverify_figures_locked), and inserts the
// end days in one statement. It logs, for each scope, its project and eval, its start and which of
// the three it is, how many end days it queued or marked a refold record's, and the statement's
// time.
func (r *refresh) queueRefolds(ctx context.Context) error {
	pool := r.store.database.Pool
	rows, err := pool.Query(ctx, `
		select q.rebuild_id, q.project_key, q.eval_id, q.day from eval_rebuild_reverify q join eval_rebuilds b on b.id = q.rebuild_id and b.state = 'building'
		where q.family = $1 order by q.project_key collate "C", q.eval_id collate "C", q.day
	`, refoldFamily)
	if err != nil {
		return fmt.Errorf("read the refold records of the rebuild: %w", err)
	}
	type record struct {
		rebuild int64
		scope   refoldScope
		day     time.Time
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record, error) {
		var one record
		err := row.Scan(&one.rebuild, &one.scope.project, &one.scope.eval, &one.day)
		return one, err
	})
	if err != nil || len(records) == 0 {
		return err
	}
	rb := records[0].rebuild
	var scopes []refoldScope
	var sources []string
	var froms []time.Time
	for index, one := range records {
		if index > 0 && one.scope == records[index-1].scope {
			continue
		}
		start, source, err := r.store.refoldStart(ctx, rb, one.scope.project, one.scope.eval)
		if err != nil {
			return err
		}
		if start == nil {
			continue
		}
		scopes, sources, froms = append(scopes, one.scope), append(sources, source), append(froms, *start)
	}
	last := r.today.AddDate(0, 0, FigureLead)
	queued := map[refoldScope]int64{}
	var took time.Duration
	if err := r.store.inTx(ctx, "the end days a refold record queues", func(tx pgx.Tx) error {
		projects, evals := make([]string, len(scopes)), make([]string, len(scopes))
		for index, scope := range scopes {
			projects[index], evals[index] = scope.project, scope.eval
			if index > 0 && scope.project == scopes[index-1].project {
				continue
			}
			if err := lockProjectFigures(ctx, tx, scope.project); err != nil {
				return err
			}
		}
		began := time.Now()
		counts, err := tx.Query(ctx, `
			with queued as (
				insert into eval_rebuild_reverify (rebuild_id, project_key, family, day, eval_id, refold)
				select $1, given.project_key, $2, end_day::date, given.eval_id, true
				from unnest($3::text[], $4::text[], $5::date[]) as given(project_key, eval_id, first_day)
				cross join generate_series(given.first_day, $6::date, interval '1 day') as end_day
				order by given.project_key collate "C", given.eval_id collate "C", end_day
				on conflict (rebuild_id, project_key, family, day, eval_id) do update set refold = true where not eval_rebuild_reverify.refold
				returning project_key, eval_id
			)
			select project_key, eval_id, count(*) from queued group by project_key, eval_id
		`, rb, walkFigures, projects, evals, froms, last)
		if err != nil {
			return fmt.Errorf("queue the end days of %d refold records: %w", len(scopes), err)
		}
		var scope refoldScope
		var n int64
		if _, err := pgx.ForEachRow(counts, []any{&scope.project, &scope.eval, &n}, func() error {
			queued[scope] = n
			return nil
		}); err != nil {
			return fmt.Errorf("queue the end days of %d refold records: %w", len(scopes), err)
		}
		took = time.Since(began)
		recordProjects, recordEvals, recordDays := make([]string, len(records)), make([]string, len(records)), make([]time.Time, len(records))
		for index, one := range records {
			recordProjects[index], recordEvals[index], recordDays[index] = one.scope.project, one.scope.eval, one.day
		}
		if _, err := tx.Exec(ctx, `
			delete from eval_rebuild_reverify q using unnest($3::text[], $4::text[], $5::date[]) as given(project_key, eval_id, day)
			where q.rebuild_id = $1 and q.family = $2 and q.project_key = given.project_key and q.eval_id = given.eval_id and q.day = given.day
		`, rb, refoldFamily, recordProjects, recordEvals, recordDays); err != nil {
			return fmt.Errorf("drop %d refold records: %w", len(records), err)
		}
		if refoldQueueHook != nil {
			return refoldQueueHook(ctx, tx)
		}
		return nil
	}); err != nil {
		return err
	}
	for index, scope := range scopes {
		slog.Info("dispatch: the eval day-row refresher queued again the figures of a project a move or a definition change moved",
			"rebuild", rb, "project", scope.project, "eval", scope.eval, "from", froms[index].Format(time.DateOnly), "from_source", sources[index],
			"through", last.Format(time.DateOnly), "end_days", queued[scope], "statement_ms", took.Milliseconds())
	}
	return nil
}

// refoldScope is what a `refold` record folds again (queueRefolds) and what a batch of its end
// days folds (verifyQueued): a project's eval, or every eval of the project where eval is "".
type refoldScope struct {
	project, eval string
}

// The starts queueRefolds takes a record's end days from, as its log line names them: the first
// end day of the rows its scope reads (figuresStart's), of its stored figures and of the figures the
// rebuild staged of it (refoldStart).
const (
	refoldFromRows   = "rows"
	refoldFromStored = "stored figures"
	refoldFromStaged = "staged figures"
)

// refoldStart is the earliest of the three first end days queueRefolds folds eval of project again
// from, every eval of the project where eval is "", for the rebuild rb, and which it is
// (refoldFromRows, refoldFromStored, refoldFromStaged), nil where none is: the day after the first
// listed day row of them the project reads (eval_project_owners, as figuresStart reads it, an owner
// key's rows of the eval under the owner's eval id, evalIDAs), after their first stored day figure,
// and after the first day figure rb staged of them. One statement. A day figure is folded of each
// day that holds a row, so the day after the first stored day figure is the first end day of every
// stored figure of them, a range's end day being the day after one of the days it holds; and the
// day after the first stored or staged day figure is the first of the stored and the staged ones
// together, a staged range being folded of rows or staged against a stored range, whose days hold a
// stored or a staged day figure. The day figures are read by a range of their index of the project,
// or of the eval (eval_day_figures_eval_day), the staged ones by one of their primary key, and the
// day rows as figuresStart reads them.
func (s *Store) refoldStart(ctx context.Context, rb int64, project, eval string) (*time.Time, string, error) {
	rowsOf, figuresOf, args := "", "", []any{project, rb}
	if eval != "" {
		rowsOf, figuresOf, args = ` and d.eval_id = `+evalIDAs("o.owner", "$3", "o.project_key"), ` and eval_id = $3`, append(args, eval)
	}
	var rows, stored, staged *time.Time
	if err := s.database.Pool.QueryRow(ctx, `
		select
			(select min(d.day) + 1 from eval_project_owners o join eval_days d on d.project_key = o.owner where o.project_key = $1 and d.listed`+rowsOf+`),
			(select min(day) + 1 from eval_day_figures where project_key = $1`+figuresOf+`),
			(select min(day) + 1 from eval_rebuild_day_figures where rebuild_id = $2 and project_key = $1`+figuresOf+`)
	`, args...).Scan(&rows, &stored, &staged); err != nil {
		return nil, "", fmt.Errorf("read where %s's figures of %q are folded again from: %w", project, eval, err)
	}
	var start *time.Time
	source := ""
	for _, one := range []struct {
		day    *time.Time
		source string
	}{{rows, refoldFromRows}, {stored, refoldFromStored}, {staged, refoldFromStaged}} {
		if one.day != nil && (start == nil || one.day.Before(*start)) {
			start, source = new(measures.Midnight(*one.day)), one.source
		}
	}
	return start, source, nil
}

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
// of staged, naming the evals the rebuild staged figures of in it (markStaleCuts), and records on
// every mark it writes, whatever its generation, rb, the first end day its staged figures hold and
// the generation it wrote (staged_rebuild, staged_first, staged_generation), and points it at no
// staging of a commit's first paints (painted null), in statements of at most statementBytes. So
// from the transaction's commit a read of every such cut lays rb's staged figures over the stored
// ones (flipLaid, flipStaging), a cut a mark held before among them, and no commit's staging that
// committed before it: rb's staging folds what that commit wrote (verifyQueued, queueRefolds), and
// its merge after this commit writes no cut of it (mergeStagedPaint reads its cuts again under
// their marks' row locks). The mark's refold applies the staged figures for every generation the
// flip wrote (stagedOf checks generation = staged_generation); a mark made again since gets another
// generation and folds its rows again instead. It writes the marks after the flip's day rows, so no
// mark of rb stands while they move,
// and the record of the days moved since rb began (eval_rebuild_moved, migration 20261120072042)
// holds none of them. Its bound is the flip's first transaction's: one upsert of the marks and one
// update of them, each a statement per statementBytes of cuts, every cut whose figures rb staged,
// at INFRA's size every cut of every project in a release that moves every fold key. It answers
// how many cuts it marked and how many of them apply staged figures.
func markStagedCuts(ctx context.Context, tx pgx.Tx, rb int64, staged []stagedMark) (int, int64, error) {
	marks := make(map[staleCut][]string, len(staged))
	for _, one := range staged {
		marks[one.cut] = one.evals
	}
	written, err := markStaleCuts(ctx, tx, marks)
	if err != nil {
		return 0, 0, err
	}
	held := slices.DeleteFunc(slices.Clone(staged), func(one stagedMark) bool {
		_, held := written[one.cut]
		return !held
	})
	var applying int64
	size := func(one *stagedMark) int { return 3*4 + len(one.cut.project) + len(one.cut.repo) + 4 }
	for chunk := range statementChunks(held, paramBytes(3)+4+8, size) {
		projects, repos, firsts := make([]string, len(chunk)), make([]string, len(chunk)), make([]time.Time, len(chunk))
		for index, one := range chunk {
			projects[index], repos[index], firsts[index] = one.cut.project, one.cut.repo, one.first
		}
		var fresh int64
		if err := tx.QueryRow(ctx, `
			with laid as (
				update eval_figure_cuts_stale s set staged_rebuild = $1, staged_first = given.first_end, staged_generation = s.generation, painted = null
				from unnest($2::text[], $3::text[], $4::date[]) as given(project_key, repo, first_end)
				where s.project_key = given.project_key and s.repo = given.repo
				returning s.generation
			)
			select count(*) filter (where generation = 1) from laid
		`, rb, projects, repos, firsts).Scan(&fresh); err != nil {
			return 0, 0, fmt.Errorf("record the staged figures of %d cuts the flip of the rebuild %d marked: %w", len(chunk), rb, err)
		}
		applying += fresh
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
