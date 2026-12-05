package evals

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The refresher's part of the stored figures (figures.go): the change log's read that folds again
// the figures of the days whose rows a write left unfolded, and marks stale the cuts whose stored
// rows a new version left under another fold key, the figures walk, which builds a project's
// figures whole once and then each new end day, and the refold of each cut a move of a default
// repository, a new fold key, a readings write past its bound, a rewrite of a settings change or a
// fold of the walked figures a person's write held back or rolled back marked stale, which every
// pass runs batch after batch, each batch a short transaction of its own, until its mark is
// cleared:
// first the ranges and days a first paint of the cut reads, in a batch of their own, and then every
// end day of the cut, newest first. The boot folds the first paint of every such cut before the
// server serves (FoldFirstPaintsAtBoot).
//
// Every build that holds this code writes the figures, in the transaction of each write of day
// rows, and keeps them as the day rows are kept (eval_days.built_by, migration 20261117100006): a
// read serves a stored figure whichever build folded it (eval_range_figures.built_by). A project's
// figures are first folded whole by its figures walk (eval_days_walks, family `figures`), one walk
// whichever build's process runs it, and are built once that first walk is done
// (eval_figures_built), from which a read of an offered range folds the stored figures
// (figuresThrough); the walk then folds each end day a new UTC day adds. A release, a lost cursor
// of the figures or of the refresher refold every built figure aside, in a rebuild (rebuild.go),
// and stage only the figures that move: so a release whose folds agree with the build before it
// writes nothing, and one whose folds differ marks, in its flip's first transaction, every cut
// whose figures it staged and logs an eval_days change of each eval whose figures it moved, so the
// views read them, and the refold of those marks writes the staged figures in batches after it
// (rebuild_apply.go). The stored figures stay in use through a deploy, a roll of two builds and a
// rollback alike.
//
// While two builds whose folds differ roll, a figure a page's write folds is the fold of the
// build whose process made the write, as each day row is, until the release's rebuild flips: it
// folds again, before its flip, every end day a statement wrote figures of, and the ranges of every
// day a statement wrote rows of, while it ran.
//
// A write that leaves its fold to the next pass is logged like any other: a register write that
// moves an eval's fold key or listing logs its eval_versions change, and a write of day rows by a
// build that holds the day rows and not the figures (an earlier build of the change that brought
// them; the release before both holds neither) logs its eval_days change, by eval_days' trigger
// (migration 20261117100014). Every build that writes figures reads every such change from the
// figures' own cursor in the change log (figureChanges, eval_days_cursor's `figures` row), which
// no build without the figures reads, so a change such a build's refresher read off the refresher's
// own cursor is still folded. A read sees figures older than the rows from that write's commit
// until the next pass of a build with the figures, which the change's own notification wakes and
// which starts as soon as the pass running then ends, and the pass's own length. A register write
// of this build that moves a logged eval's fold key marks the eval's cuts stale and stages their
// first paints in its own transaction (markMovedKey, precommit.go), leaving owed only a cut whose
// mark names another logged eval too, and merges its staging after its commit and drain; of an
// eval another build's register write or the seed gave another fold key, a first paint reads the
// stored rows by their own stored definition (StoredFigures.storedListing), and an older range
// folds the day rows, until the pass has marked its cuts and folded their first paints
// (markMovedKeys, refoldStaleCuts).

// figuresCursor names the figures' own cursor in eval_days_cursor (figureChanges).
const figuresCursor = "figures"

// figuresPass is the stored figures' part of a pass's background work, after the feeds' pages and
// the walks of the day rows: the read of the change log (figureChanges), then, where no walk of the
// day rows in the open has days left, a batch of each figures walk (walkFigures), which waits for
// those walks (a walk begun again) so each range is folded once, from the rows as they leave them,
// rather than once more for each batch of days they move under it. It answers whether a figures
// walk has end days left. The refold of the stale cuts waits for no walk (refoldStaleCuts): a walk's
// writes fold the figures of the days they write in every cut (foldWalked).
func (r *refresh) figuresPass(ctx context.Context, walksPending bool, page int) (bool, error) {
	if err := r.figureChanges(ctx, page); err != nil {
		return false, err
	}
	r.report.parts.mark(partFigureChanges)
	if walksPending {
		return false, nil
	}
	return r.walkFigures(ctx)
}

// everyDay is the span of every day of an eval, for a write that may have moved its rows of any
// day (writeNamed, of the evals that read the deploy repository, once a repository holds no run).
var everyDay = daySpan{first: time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), last: time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)}

// figureChanges is the figures' read of the change log, page after page until one comes back
// short: every eval_days change after the figures' cursor, whichever build's write logged it, and
// every eval_versions change, each by project and eval. Of the evals of a page's eval_versions
// changes, each a new version a register write, a readings write or the seed wrote, it first marks
// stale each cut whose stored rows a moved fold key left folded under another (markMovedKeys),
// which the refold folds again in batches (refoldStaleCuts), where a fold of every day of such an
// eval in one transaction would hold its lock for its whole history. For each project it then folds
// again the figures of every day the page's eval_days changes span whose rows moved since they were
// folded (refoldChanged), each change's span apart and those that overlap or touch joined
// (daySpans.add): none where a build's write folded them in its own transaction, which costs the
// read of the moved-day test over the change's span, outside any transaction; none a mark's refold
// folds first (leaveToRefolds); and the days of a build that writes no figures. The marks come
// first because a write that moves an eval's fold key can log an eval_days change of the eval in
// the same page, as a readings write that registers a series of it does over the days it wrote
// (registerMissing): every stored day row of the eval in that span that the write did not fold
// again holds the fold key before the version, and in a cut the write did not mark, the fold of the
// span would fold every one of them in one transaction under the eval's lock. A write logs its
// version before its day rows, so a page that holds such an eval_days change holds the version's
// change too, or follows the page that marked its cuts. It then moves the cursor, so a pass that
// fails reads the same changes again. The cursor is the change log's as the refresher's own is
// (delivery.ChangeCursor): it starts at the log's head, the walks folding every figure before it;
// and one that may have passed over changes it never read (delivery.CursorLost) moves to the log's
// head and begins a rebuild of the built projects' figures (rebuild.go), which folds every one
// again aside and flips those that moved: the day rows' own cursor lost nothing.
//
// It watches for no person's write (flip_yield.go), and runs to its end in a pass that yielded to
// one: its fold of a page's moved days is one transaction for each project the page's changes name
// (refoldChanged), and the writes of a build with the figures leave it nothing long to fold there.
// Such a write folds the days it moves in its own transaction, or at the end of the walks' batch
// (foldWalked), or marks the cuts of a span longer than one transaction folds for the refold's
// budgeted batches, whose days the fold then leaves to them (leaveToRefolds): a readings write past
// its bound (foldWrittenPaints), a settings rewrite (rewriteSettings), a fold of the walks' days
// that a person's write held back or rolled back (markWalked), and a new version that moves a fold
// key, whose marks this read makes itself, before its folds (markMovedKeys). What it folds at
// length in one transaction is a long span of days written by a build that writes no figures,
// which happens only while two builds serve one database.
func (r *refresh) figureChanges(ctx context.Context, limit int) error {
	pool := r.store.database.Pool
	for {
		checked := r.clock()
		var cursor delivery.ChangeCursor
		err := pool.QueryRow(ctx, `select position, at, updated_at from eval_days_cursor where name = $1`, figuresCursor).Scan(
			&cursor.Seq, &cursor.At, &cursor.ReadAt)
		if errors.Is(err, pgx.ErrNoRows) {
			head, err := delivery.ChangesHead(ctx, pool)
			if err != nil {
				return fmt.Errorf("read the head of the delivery changes: %w", err)
			}
			head.ReadAt = checked
			return r.moveFigureCursor(ctx, head, false)
		}
		if err != nil {
			return fmt.Errorf("read the stored figures' change cursor: %w", err)
		}
		lost, err := delivery.CursorLost(ctx, pool, cursor, checked)
		if err != nil {
			return fmt.Errorf("read the delivery change at %d: %w", cursor.Seq, err)
		}
		if lost {
			head, err := delivery.ChangesHead(ctx, pool)
			if err != nil {
				return fmt.Errorf("read the head of the delivery changes: %w", err)
			}
			head.ReadAt = checked
			slog.Warn("dispatch: the stored figures' change cursor may have passed changes it never read; a rebuild of the built figures begins",
				"cursor", cursor.Seq, "head", head.Seq)
			return r.moveFigureCursor(ctx, head, true)
		}
		changes, err := delivery.ChangesSince(ctx, pool, cursor.Seq, limit)
		if err != nil {
			return fmt.Errorf("read the delivery changes after %d: %w", cursor.Seq, err)
		}
		spans, versioned := writtenSpans{}, map[string][]string{}
		for _, change := range changes {
			if change.Kind != delivery.ChangeKindEvalDays && change.Kind != delivery.ChangeKindEvalVersions {
				continue
			}
			// A project made since the pass loaded its projects is one too (refresh.knows): the
			// cursor passes its changes once this page commits.
			known, err := r.knows(ctx, change.Repo)
			if err != nil {
				return err
			}
			switch {
			case !known:
			case change.Kind == delivery.ChangeKindEvalDays && change.TOld != nil && change.TNew != nil:
				spans.add(change.Repo, change.Ref, measures.Midnight(*change.TOld), measures.Midnight(*change.TNew))
			case change.Kind == delivery.ChangeKindEvalVersions:
				versioned[change.Repo] = append(versioned[change.Repo], change.Ref)
			}
		}
		for _, project := range slices.Sorted(maps.Keys(versioned)) {
			if err := r.markMovedKeys(ctx, project, versioned[project]); err != nil {
				return err
			}
		}
		for _, project := range slices.Sorted(maps.Keys(spans)) {
			if err := r.refoldChanged(ctx, project, spans[project].sets()...); err != nil {
				return err
			}
		}
		if err := r.moveFigureCursor(ctx, cursor.Through(changes, limit, checked), false); err != nil {
			return err
		}
		if len(changes) < limit {
			return nil
		}
	}
}

// moveFigureCursor moves the figures' change cursor to cursor (its ReadAt stamping the row, as the
// refresher's change cursor is stamped, commitPage), and, where restart is set, begins a rebuild
// of the figures of every project whose figures are built (replaceRebuild), in one transaction: a
// change the lost cursor passed is read by no other pass, whichever build's process runs it. The
// walks that rebuild walks are read on the pool before the transaction begins (servedWalks), as
// commitPage reads a rebuild's, so the pass holds one connection at a time.
func (r *refresh) moveFigureCursor(ctx context.Context, cursor delivery.ChangeCursor, restart bool) error {
	var walks []walkKey
	if restart {
		served, err := r.servedWalks(ctx)
		if err != nil {
			return err
		}
		walks = slices.DeleteFunc(served, func(key walkKey) bool { return key.family != walkFigures })
	}
	tx, err := r.store.database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the stored figures' change cursor: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		insert into eval_days_cursor (name, position, at, updated_at) values ($1, $2, $3, $4)
		on conflict (name) do update set position = excluded.position, at = excluded.at, updated_at = excluded.updated_at
	`, figuresCursor, cursor.Seq, cursor.At, cursor.ReadAt); err != nil {
		return fmt.Errorf("move the stored figures' change cursor: %w", err)
	}
	if restart {
		if err := replaceRebuild(ctx, tx, rebuildCursor, r.build, walks); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the stored figures' change cursor: %w", err)
	}
	return nil
}

// refoldChanged folds again project's figures of the days of spans (sets of spans by eval id, each
// change's span apart: figureChanges) whose rows moved. It reads which days moved first, on the
// pool and in no transaction (movedFigureDays): every day of each change's span, which the change
// log records from the first of a transaction's days of the eval to the last (migration
// 20261117100014), under no lock a writer of day rows or readings waits on. Of those it leaves each
// day the refold of a stale mark of its cut folds again before any read of the cut reads a stored
// row that holds it (leaveToRefolds): every day of an eval whose mark owes its first paint, as a
// register write that moves the eval's fold key leaves its cuts (markMovedKey), as the marks of the
// page's moved fold keys, which figureChanges makes before it, leave theirs (markMovedKeys), and
// each day before the reach of a first paint a readings write past its bound or a rewrite of a
// settings change folded (foldWrittenPaints, rewriteSettings), so a change whose days the refold
// folds in budgeted batches (refoldStaleCuts) is not folded
// again here in one transaction under the eval's lock. Where none is left, as where the write
// folded its days in its own transaction, it is done. Otherwise it folds those days alone, in one
// transaction, under the locks of its logged evals among them (lockLogged), which every readings
// write, zero fill and register write of one takes too, so none of them writes a row of theirs
// between the read of the rows and the write of their figures: under the locks it reads those
// days' stamps again and the rows it folds (refoldFigures), so a day a write folded since the
// first read is found folded and one it moved is folded from the rows as they stand. A write that
// moves another day of the eval after the first read folds it in its own transaction, or logs a
// change of its own that a later read of the change log folds; one that committed before the
// first read is seen by it. The scope (readFigureScope) is read once, before the locks: only the
// refresher's own passes move it, one at a time.
func (r *refresh) refoldChanged(ctx context.Context, project string, spans ...map[string]daySpan) error {
	pool := r.store.database.Pool
	entries, err := readEntries(ctx, pool, project, spannedEvals(spans))
	if err != nil {
		return err
	}
	scope, ok, err := readFigureScope(ctx, pool, r.build, project)
	if err != nil || !ok {
		return err
	}
	byID := entriesByID(entries)
	moved, err := movedFigureDays(ctx, pool, scope, byID, spans...)
	if err != nil || len(moved) == 0 {
		return err
	}
	if err := leaveToRefolds(ctx, pool, project, moved); err != nil || len(moved) == 0 {
		return err
	}
	days := daySpans{}
	for group, held := range moved {
		for day := range held {
			days.add(group.eval, day, day)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the stored figures of %s: %w", project, err)
	}
	defer tx.Rollback(ctx)
	if _, err := lockLogged(ctx, tx, entries); err != nil {
		return err
	}
	if err := refoldFigures(ctx, tx, scope, byID, days.sets()...); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the stored figures of %s: %w", project, err)
	}
	return nil
}

// markMovedKeys marks stale, in a transaction of its own, each cut of project that holds a stored
// day row of one of evalIDs folded under another fold key than the eval's definition now has
// (foldKeyOf), naming those of evalIDs it holds such a row of (markStaleCuts): a new version moved
// the eval's fold key, and every stored row of the eval in the cut is to be folded again under the
// new one. The refold of the marks folds them in batches (refoldStaleCuts), the first paint of each
// cut first, each batch a short transaction under the locks of the logged evals it folds, where a
// fold of every day of the eval in one would hold the lock of a logged eval, which its readings
// writes wait on, for as long as its whole history takes. Until then, a first paint of an eval
// whose key moved reads the stored rows by their own stored definition
// (StoredFigures.storedListing), while a read of an older range folds its day rows.
// An eval whose stored rows all hold its key, as after a version that moved none (a target, a
// description) or a fold of its days since, is marked nowhere, and costs the reads alone. On the
// pool, before any transaction: the evals (readEntries), then the repository of each such stored
// day row of each eval, one range of eval_day_figures_eval_day for each, the evals in statements of
// at most statementBytes. A stored range row is folded with the day rows of its end day's batch, so
// a cut that holds a range row of another key holds a day row of it too. figureChanges makes a
// page's marks before it folds again the days of the page's eval_days changes (refoldChanged),
// which then leaves every day of such an eval in a marked cut to the refold (leaveToRefolds).
func (r *refresh) markMovedKeys(ctx context.Context, project string, evalIDs []string) error {
	pool := r.store.database.Pool
	slices.Sort(evalIDs)
	entries, err := readEntries(ctx, pool, project, slices.Compact(evalIDs))
	if err != nil {
		return err
	}
	keys := make([]int64, len(entries))
	for index, entry := range entries {
		keys[index] = foldKeyOf(entry)
	}
	marks := map[staleCut][]string{}
	size := func(entry *Entry) int { return 4 + len(entry.Definition.EvalID) + 4 + 8 }
	from := 0
	for chunk := range statementChunks(entries, paramBytes(2, project), size) {
		ids := make([]string, len(chunk))
		for index, entry := range chunk {
			ids[index] = entry.Definition.EvalID
		}
		rows, err := pool.Query(ctx, `
			select given.eval_id, f.repo
			from unnest($2::text[], $3::bigint[]) as given(eval_id, fold_key)
			cross join lateral (
				select distinct f.repo from eval_day_figures f
				where f.project_key = $1 and f.eval_id = given.eval_id and f.fold_key <> given.fold_key
			) f
		`, project, ids, keys[from:from+len(chunk)])
		if err != nil {
			return fmt.Errorf("read the stored day figures of %s folded under another fold key: %w", project, err)
		}
		from += len(chunk)
		var evalID, repo string
		if _, err := pgx.ForEachRow(rows, []any{&evalID, &repo}, func() error {
			cut := staleCut{project: project, repo: repo}
			marks[cut] = append(marks[cut], evalID)
			return nil
		}); err != nil {
			return fmt.Errorf("read the stored day figures of %s folded under another fold key: %w", project, err)
		}
	}
	if len(marks) == 0 {
		return nil
	}
	for _, evals := range marks {
		slices.Sort(evals)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the marks of %s's moved fold keys: %w", project, err)
	}
	defer tx.Rollback(ctx)
	if _, err := markStaleCuts(ctx, tx, marks); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the marks of %s's moved fold keys: %w", project, err)
	}
	slog.Info("dispatch: the stored figures marked stale the cuts of evals a new version gave another fold key", "project", project, "cuts", len(marks))
	return nil
}

// lockLogged takes the lock of each logged eval of entries (lockEvals), and answers when it took
// them, the zero time where entries hold no logged eval and it took none: a computed eval's rows
// are the refresher's alone, whose passes the refresher's lease runs one at a time, and a logged
// eval's rows are its readings writes' and its zero fill's too, which each take its lock before
// they read or write a row. The fold that takes them has read its entries before, and holds no
// transaction id while it waits; a register write that commits between the two moves the eval's
// fold key, which a read compares, and logs the eval_versions change whose read marks the cuts it
// folded under the old key to be folded again (markMovedKeys).
func lockLogged(ctx context.Context, tx pgx.Tx, entries []Entry) (time.Time, error) {
	var logged []string
	for _, entry := range entries {
		if !entry.Definition.Computed() {
			logged = append(logged, entry.Definition.EvalID)
		}
	}
	if len(logged) == 0 {
		return time.Time{}, nil
	}
	if err := lockEvals(ctx, tx, logged); err != nil {
		return time.Time{}, err
	}
	return time.Now(), nil
}

// heldUntil is how long the locks lockLogged took at locked were held at end, 0 where locked is
// the zero time: it took none.
func heldUntil(locked, end time.Time) time.Duration {
	if locked.IsZero() {
		return 0
	}
	return end.Sub(locked)
}

// noteWalked records that the pass's walk of family wrote project's rows of day, whose figures it
// folds at the end of the walk (foldWalked), by widening the walk's span of days to hold it: a
// walk's day is never the zero time, which widen reads as no day.
func (r *refresh) noteWalked(family, project string, day time.Time) {
	key := walkKey{family: family, project: project}
	if r.walked == nil {
		r.walked = map[walkKey]daySpan{}
	}
	r.walked[key] = r.walked[key].widen(day)
}

// foldWalked folds the figures of the days the pass's walks wrote (noteWalked) whose rows moved,
// one transaction per project once the walks' batches are written: a walk writes each day in a
// transaction of its own, and a range that holds several of a batch's days would be folded once
// for each of them in their own transactions, up to walkBatch times a pass. Until it commits, a
// read sees the figures of the rows before the batch, for the length of one pass, and a view
// recomputed then answers them; so the fold's commit logs a change of each eval whose figures it
// moved (foldFiguresOfDays), and the view is recomputed once more, from the figures of the rows
// it read. A pass that fails first leaves the days' stamps unmoved, and the next pass's read of
// the change log folds them (figureChanges).
//
// An owner key's walked days (owners.go) are folded into the figures of each project whose read
// folds its rows (readersOf, one read of every owner key walked), with that project's own, each
// walk's span apart from the others' (daySpans.add).
//
// Each project's fold yields to a person's write (watchedBatch, a batch of kind
// batchWalkedFigures): a write that waits as it would begin holds it back, and one that arrives
// while it runs rolls its transaction back whole, at its next statement or at its check before
// the commit; the projects folded before it stand, each committed. A pass that held back or
// rolled back work for a write before (yieldToWrite), such as a day of a walk in the open, begins
// no project's fold. The days of the projects it leaves unfolded are folded again by the refold:
// it marks their cuts stale, naming the evals of their spans (markWalked), once the watch has
// ended. So the figures' read of the walks' changes, which would otherwise fold the whole of a
// walk's span in one transaction of each project that watches for no write (refoldChanged), as
// long as a first whole build or a walk begun again makes it, leaves every day of those evals in
// those cuts to the refold's budgeted batches (leaveToRefolds, refoldStaleCuts); until the
// refold's first-paint batch commits, a first paint of those cuts reads the stored figures as they
// stood before the walk, while an older range folds their day rows. The readers of the walked
// owner keys (readersOf) are read once, before the first project's watch, as a read that writes
// nothing has no write to yield to.
func (r *refresh) foldWalked(ctx context.Context) error {
	walked := r.walked
	r.walked = nil
	var owners []string
	for key := range walked {
		if isOwner(key.project) {
			owners = append(owners, key.project)
		}
	}
	slices.Sort(owners)
	readers, err := readersOf(ctx, r.store.database.Pool, slices.Compact(owners))
	if err != nil {
		return err
	}
	byProject := writtenSpans{}
	for key, span := range walked {
		slugs := legionDaySlugs
		if key.family == walkDelivery {
			slugs = deliveryDaySlugs
		}
		projects := []string{key.project}
		if isOwner(key.project) {
			projects = readers[key.project]
		}
		for _, project := range projects {
			for _, slug := range slugs {
				byProject.add(project, EvalID(project, slug), span.first, span.last)
			}
		}
	}
	projects := slices.Sorted(maps.Keys(byProject))
	for index, project := range projects {
		yielded := r.writeYielded
		if !yielded {
			if yielded, _, err = r.watchedBatch(ctx, func(ctx context.Context) error {
				return r.store.foldFiguresOfDays(ctx, r.build, project, byProject[project])
			}, "batch", batchWalkedFigures, "check_walk", project); err != nil {
				return err
			}
		}
		if yielded {
			return r.markWalked(ctx, projects[index:], byProject)
		}
	}
	return nil
}

// markWalked marks stale, in a transaction of its own, the cuts of the walked figures a person's
// write left unfolded (foldWalked): of each of projects whose figures are folded
// (readFigureScope), each cut its stored figures hold or its day rows fold into (readFoldedCuts),
// naming the evals of the project's spans (markStaleCuts). Each mark owes the cut's first paint,
// so every day of those evals in the cut is the refold's to fold again before a read takes a
// stored row of it (cutMark.refoldsFirst), and the refold folds every end day of the cut. A first
// paint of such a cut reads no day row: it reads the stored figures as they stood before the
// walk, since the walk's rows of its days are written and the fold the write cancelled wrote none
// of their figures, one committed state, until the refold's first-paint batch of the mark commits
// (refoldStaleCuts, FoldFirstPaint), which logs a change of the cut so its open views read the
// walk's days at that commit (foldPaintOf). The figures walk of the pass after, which folds the
// new UTC day's last end day of every cut, this one among them, before that batch, leaves it so:
// the cut answers the end day its mark holds (held_through, builtCut.answers), the one the live
// view's window ends on until the next UTC midnight, so every live read of the cut reads the same
// stored figures as before that figures walk; only a window ending on the figures walk's new end
// day, which no live view reads until then, folds the day rows. It stages no first paint, as a
// publishing transaction of the refresher does (precommit.go): it runs to get out of a person's
// write's way, and a fold here would put back in that write's path the work the cancel took out of
// it. A person's write waits for it: two short reads of each project, a few probes of an index
// each, and the marks' statement.
func (r *refresh) markWalked(ctx context.Context, projects []string, spans writtenSpans) error {
	pool := r.store.database.Pool
	marks := map[staleCut][]string{}
	for _, project := range projects {
		_, ok, err := readFigureScope(ctx, pool, r.build, project)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		repos, err := readFoldedCuts(ctx, pool, project)
		if err != nil {
			return err
		}
		evals := slices.Sorted(maps.Keys(spans[project]))
		for _, repo := range repos {
			marks[staleCut{project: project, repo: repo}] = evals
		}
	}
	if len(marks) == 0 {
		return nil
	}
	if err := r.store.inTx(ctx, "the marks of the walked figures left unfolded", func(tx pgx.Tx) error {
		_, err := markStaleCuts(ctx, tx, marks)
		return err
	}); err != nil {
		return err
	}
	slog.Info("dispatch: the eval day-row refresher marked stale the cuts of the walked figures a person's write left unfolded",
		"projects", len(projects), "cuts", len(marks))
	return nil
}

// readFoldedCuts reads, in q, the repository of each cut of project's stored figures a day row of
// it holds or can fold into: each cut its stored day figures hold, and each cut a listed day row
// of a key it reads folds into (eval_project_owners, cutOf), its own and each owner key's. One
// statement, a walk of the distinct repositories of the project's stored day figures (their primary
// key) and of each key's listed day rows (eval_days_window), one probe of an index for each, so it
// reads no row of a day.
func readFoldedCuts(ctx context.Context, q delivery.Querier, project string) ([]string, error) {
	rows, err := q.Query(ctx, `
		with recursive stored(repo) as (
			(select f.repo from eval_day_figures f where f.project_key = $1 order by f.repo limit 1)
			union all
			select (select f.repo from eval_day_figures f where f.project_key = $1 and f.repo > stored.repo order by f.repo limit 1)
			from stored where stored.repo is not null
		)
		select repo from stored where repo is not null
		union
		select cut.repo
		from eval_project_owners o
		cross join lateral (
			with recursive held(repo) as (
				(select e.repo from eval_days e where e.project_key = o.owner and e.listed order by e.repo limit 1)
				union all
				select (select e.repo from eval_days e where e.project_key = o.owner and e.listed and e.repo > held.repo order by e.repo limit 1)
				from held where held.repo is not null
			)
			select o.owner as project_key, held.repo from held where held.repo is not null
		) d
		cross join lateral (select `+cutOf("d", "$1")+` as repo) cut
		where o.project_key = $1 and cut.repo is not null
	`, project)
	if err != nil {
		return nil, fmt.Errorf("read the cuts of %s's stored figures: %w", project, err)
	}
	repos, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the cuts of %s's stored figures: %w", project, err)
	}
	return repos, nil
}

// foldFiguresOfDays folds again, in a transaction of its own, project's figures of the days of
// spans whose rows moved (refoldProject, foldFiguresInTx's fold). Its evals are computed ones,
// whose rows the refresher alone writes, so it takes no eval's lock. It is a batch a person's
// write rolls back (foldWalked, watchedBatch): its first statement takes the watch's lock
// (joinWatch), and it ends with the watch's check before its commit (writeWatch.beforeCommit).
//
// The transaction writes no day row, so eval_days' triggers log nothing of it, and no trigger
// sits on the figure tables: it logs an eval_days change itself of each eval whose figures it
// folded again, spanning their days (eval_days_change_log, migration 20261117100014), in the
// change log's outbox as a day write's are. A view recomputed between the day rows' commits and
// this one read those rows beside the figures of before them, and nothing else would mark it once
// the figures stand. The fold could not run in the batch's last day commit instead: that commit
// logs a change only where the day's own rows moved, and a view recomputed between two earlier
// commits of the batch would still answer figures the last commit then moved. A fold that moves
// no figure logs nothing.
func (s *Store) foldFiguresOfDays(ctx context.Context, build, project string, spans daySpans) error {
	if len(spans) == 0 {
		return nil
	}
	watchOf(ctx).sending("its fold's transaction")
	tx, err := s.database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the stored figures of %s: %w", project, err)
	}
	defer tx.Rollback(ctx)
	if err := joinWatch(ctx, tx); err != nil {
		return err
	}
	folded, ok, err := refoldProject(ctx, tx, build, project, spans.sets()...)
	if err != nil || !ok {
		return err
	}
	for _, evalID := range slices.Sorted(maps.Keys(folded)) {
		if _, err := tx.Exec(ctx, `select eval_days_change_log($1, $2, $3::date, $4::date)`, project, evalID, folded[evalID].first, folded[evalID].last); err != nil {
			return fmt.Errorf("log the figures of %s folded again: %w", evalID, err)
		}
	}
	if err := watchOf(ctx).beforeCommit(); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the stored figures of %s: %w", project, err)
	}
	if len(folded) > 0 {
		s.drainChanges(ctx)
	}
	return nil
}

// walkFigures builds what the pass's batch (gapBatch) has left of each project's figures walk,
// whichever build's process runs it: from the first end day it has not built, or, where it is to
// begin (no record, a project's first), from the day after the project's first listed day row, it
// folds up to the batch's end days left of the walk through FigureLead days after today
// (buildFigureEnds), batch after batch, each batch a transaction of its own that records where the
// walk stands, so the figures and the walk that says how far they are folded commit together. The
// first batch of each project's walk in a pass folds one end day, and each later one as many as the
// schedule's budget (refresh.refoldBudget) holds at the time per end day of the batch before it
// (refoldBatchDays), as a stale cut's refold sizes its batches: each holds the locks of the
// project's logged evals (lockLogged), which a readings write of one of them waits on, and the
// server's schedule holds a batch to about 250 ms (refoldBatchBudget), where a batch of the gap's
// whole batch of end days of every eval and cut of a long history would hold them for seconds; one
// with no budget folds the rest of the gap's batch in its second batch. It stops between two
// batches for an owed wake (yields). The batch that reaches the last end day records the project's
// figures built through it (eval_figures_built), which the first whole walk sets and every later
// day moves on; so once a walk has built the last end day, each later UTC day's first walking pass
// builds the end day that day adds, two days after the new today. A project with no listed day row
// stands past the last end day, and one whose first row is later than that stands at the day after
// it, built: no range before holds a row, and the write of its first rows folds them. A release
// folds built figures again aside, in its rebuild (rebuild.go), not here. It answers whether end
// days before the last are left, which asks for the pass that builds them.
func (r *refresh) walkFigures(ctx context.Context) (bool, error) {
	walks, err := r.store.readWalks(ctx)
	if err != nil {
		return false, err
	}
	last := r.today.AddDate(0, 0, FigureLead)
	pending := false
	for _, project := range r.projects {
		if r.yields(ctx) {
			return true, nil
		}
		key := walkKey{family: walkFigures, project: project}
		next := walks[key].next
		begun := next == nil
		if begun {
			start, err := r.store.figuresStart(ctx, project)
			if err != nil {
				return false, err
			}
			if start == nil {
				start = new(last.AddDate(0, 0, 1))
			}
			next = start
		}
		if next.After(last) {
			if begun {
				if err := r.recordFiguresBuilt(ctx, key, *next); err != nil {
					return false, err
				}
			}
			continue
		}
		for days := 1; ; {
			end, ok := r.batched.through(key, r.batch, *next, last)
			if !ok {
				pending = true
				break
			}
			if most := next.AddDate(0, 0, days-1); end.After(most) {
				end = most
			}
			began := time.Now()
			if err := r.buildFigures(ctx, key, *next, end, end.Equal(last)); err != nil {
				return false, err
			}
			built := int(end.Sub(*next)/(24*time.Hour)) + 1
			r.batched.spend(key, built)
			r.walkBuilt++
			if !end.Before(last) {
				break
			}
			if r.yields(ctx) {
				return true, nil
			}
			days = refoldBatchDays(built, time.Since(began), r.refoldBudget, r.batch)
			next = new(end.AddDate(0, 0, 1))
		}
	}
	return pending, nil
}

// recordFiguresBuilt records, in one transaction, that key's walk stands at next, past the last end
// day, and that its project's figures are built through the day before it: a project whose ranges
// before next hold no row.
func (r *refresh) recordFiguresBuilt(ctx context.Context, key walkKey, next time.Time) error {
	tx, err := r.store.database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the figures walk of %s: %w", key.project, err)
	}
	defer tx.Rollback(ctx)
	if err := r.recordWalkIn(ctx, tx, key, next); err != nil {
		return err
	}
	if err := markFiguresBuilt(ctx, tx, key.project, next.AddDate(0, 0, -1), r.build); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the figures walk of %s: %w", key.project, err)
	}
	return nil
}

// buildFigures is one batch of key's figures walk: the figures of every range of the project that
// ends on a day from first through last, where the walk stands after them, and, where built (the
// batch reaches the last end day), the project's figures built through last, in one transaction.
func (r *refresh) buildFigures(ctx context.Context, key walkKey, first, last time.Time, built bool) error {
	tx, err := r.store.database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the figures walk of %s: %w", key.project, err)
	}
	defer tx.Rollback(ctx)
	entries, err := readEntries(ctx, tx, key.project, nil)
	if err != nil {
		return err
	}
	byID := entriesByID(entries)
	if _, err := lockLogged(ctx, tx, entries); err != nil {
		return err
	}
	scope := figureScope{build: r.build, project: key.project, through: last}
	if err := buildFigureEnds(ctx, tx, scope, byID, nil, true, endsThrough(first, last)); err != nil {
		return err
	}
	if err := r.recordWalkIn(ctx, tx, key, last.AddDate(0, 0, 1)); err != nil {
		return err
	}
	if built {
		if err := markFiguresBuilt(ctx, tx, key.project, last, r.build); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the figures walk of %s through %s: %w", key.project, last.Format(time.DateOnly), err)
	}
	return nil
}

// markFiguresBuilt records in q that project's figures are built through through, by build where
// no build had built them before: eval_figures_built's row is made by the first whole walk and
// moves on with each later day, never back.
func markFiguresBuilt(ctx context.Context, q executor, project string, through time.Time, build string) error {
	if _, err := q.Exec(ctx, `
		insert into eval_figures_built (project_key, through, built_by, updated_at) values ($1, $2, $3, now())
		on conflict (project_key) do update set through = excluded.through, updated_at = excluded.updated_at
		where eval_figures_built.through < excluded.through
	`, project, through, build); err != nil {
		return fmt.Errorf("record the stored figures of %s built through %s: %w", project, through.Format(time.DateOnly), err)
	}
	return nil
}

// figuresStart is the first end day of project's figures walk: the day after its first listed day
// row, its own or one of an owner key it reads (eval_project_owners, owners.go), whose figures it
// folds, nil where it reads none.
func (s *Store) figuresStart(ctx context.Context, project string) (*time.Time, error) {
	var first *time.Time
	if err := s.database.Pool.QueryRow(ctx, `
		select min(d.day) from eval_project_owners o join eval_days d on d.project_key = o.owner
		where o.project_key = $1 and d.listed
	`, project).Scan(&first); err != nil {
		return nil, fmt.Errorf("read the first day row of %s: %w", project, err)
	}
	if first == nil {
		return nil, nil
	}
	start := measures.Midnight(*first).AddDate(0, 0, 1)
	return &start, nil
}

// builtCut is how far one project's stored figures are built (eval_figures_built); which of its
// evals a stale mark of the cut a read reads names (eval_figure_cuts_stale): none where no mark
// holds the cut, every one where the mark names every eval (every, its evals null), and else each
// eval stale holds; what the mark's generation has folded again of those evals since the move,
// or the new version of a fold key, that marked the cut: its first paint (paint, firstPaintOf the
// mark's ready_through; nil until its first-paint batch commits) and the end days of its refold
// after next (next_day; nil until the refold's first batch commits); the last end day a read of
// the cut answers through (answers); when the write that made the mark ran (marked); and the
// stagings the mark lays over the stored rows (ReadStoredFiguresIn).
type builtCut struct {
	through time.Time
	every   bool
	stale   map[string]bool
	paint   *figureEnds
	next    *time.Time
	// answers is the last end day a read of the cut answers through: through, or, where the mark owes
	// its first paint (cutMark.owesFirstPaint), the end day the cut was last whole through, which the
	// mark holds (held_through), and the zero time where it holds none, so no read of the cut is
	// served. A walk of a new UTC day moves through on and folds the new last end day of every cut,
	// a marked one among them, before the first-paint batch of its mark (refresh: figuresPass, then
	// refoldStaleCuts): an owed cut's stored rows of the new end day then lie beside rows of its
	// first paint from before the walk, and its reads answer the end day before, one state, until
	// that batch commits and moves held_through on (recordFirstPaint). On UTC day N the live view's
	// window ends on N+1 (api's evalDaysOf), whose ranges the walk of day N-1 wrote (FigureLead); the
	// walk of day N moves through on from N+1 to N+2, and an owed cut answers N+1, so every live read
	// of it reads the stored figures from before that walk and folds no day row. Only a window
	// ending on N+2 folds the day rows, and no live view reads one until the next UTC midnight. That
	// is the one case left: a mark whose first paint stays owed until then meets the live window
	// ending on N+2, whose read folds the day rows, and the read logs it at WARN
	// (firstPaintPastHeld, logPastHeld). It needs a mark owed for about a day, from the walk just
	// after midnight N to midnight N+1, since every pass folds the owed first paints before any other
	// batch (refoldStaleCuts): a refresher that runs no pass, or whose passes fail or yield before
	// their first-paint batches, for that long.
	answers time.Time
	// marked is when the write that made the cut's mark ran (marked_at, which a later mark of the cut
	// leaves), the zero time where no mark holds the cut.
	marked time.Time
	// current is the first paint of answers (firstPaintOf), the rows a first paint of the cut reads,
	// nil where answers is the zero time.
	current *figureEnds
	// staged is the staging whose rows hold the first paint the mark's publishing transaction
	// folded, until the refresher writes them into the stored figures (the mark's painted,
	// precommit.go), nil for none.
	staged *int64
	// flip is the batched flip's rebuild whose staged figures of the cut a read lays over the stored
	// ones (the mark's staged_rebuild, where flipLaid holds: flipStaging), nil for none.
	flip *int64
}

// serves reports whether the stored figures of the cut answer evalID, an eval of the project, over
// window and compare (nil for none): no stale mark of the cut names it, every stored row the read
// reads of it is one the mark's generation has folded again from the rows that stand (refolded),
// or the read is a first paint of the cut (firstPaintRead), which answers the cut's last committed
// figures, with the stagings its mark lays over them, whatever a mark names.
func (b builtCut) serves(evalID string, window Range, compare *Range) bool {
	return !b.every && !b.stale[evalID] || b.refolded(window, compare) || b.firstPaintRead(window, compare)
}

// firstPaintRead reports whether window and compare are a first paint of the cut: every stored row
// the read reads is one of the first paint of the end day the cut answers through (answers).
func (b builtCut) firstPaintRead(window Range, compare *Range) bool {
	return b.current != nil && builtCut{paint: b.current}.refolded(window, compare)
}

// firstPaintPastHeld reports whether a read of window and compare that ends past the end day the
// cut answers through, which its caller folds from the day rows (ReadStoredFiguresIn), is a first
// paint of the end day its figures are built through (firstPaintOf), the cut's mark owing its
// first paint: a read the stored figures would serve once the first-paint batch of the mark
// commits, the one case left of a first paint that folds day rows (answers). A read of an older
// window or compare range, whose day rows the evals a mark names fold by design, is none.
func (b builtCut) firstPaintPastHeld(window Range, compare *Range) bool {
	return b.answers.Before(b.through) && builtCut{paint: new(firstPaintOf(b.through))}.refolded(window, compare)
}

// refolded reports whether every stored row a read of window and compare reads of an eval the
// cut's mark names (ReadStoredFiguresIn: the range of the window, that of the compare range, and
// the day row of each day of the window) is one the mark's generation has folded again: a row of
// its first paint, or one of the end days its refold has done, each after next, and the days from
// next on, refoldCut folding the day before each end day it folds. A first paint of the cut reads
// rows of its first paint alone; a read of a window and a compare range of the past reads them once
// the refold, newest end day first, has passed the compare range's end and the window's first day.
// Every other stored row of those evals may still hold the fold of the rows before the move, or a
// fold under the fold key before the new version.
func (b builtCut) refolded(window Range, compare *Range) bool {
	ended := func(end time.Time) bool {
		return b.paint != nil && b.paint.holds(end) || b.next != nil && end.After(*b.next)
	}
	if !ended(window.To) || compare != nil && !ended(compare.To) {
		return false
	}
	// The window's days lie in the first paint's, or from next on, or from the first paint's first
	// day on where the first paint's days run on into those from next on.
	inPaint := b.paint != nil && !window.From.Before(b.paint.days.From)
	return inPaint && !window.To.After(b.paint.days.To) ||
		b.next != nil && !window.From.Before(*b.next) ||
		inPaint && b.next != nil && !b.next.After(b.paint.days.To)
}

// figuresThrough reads in q, for each of projects whose stored figures are built, the last end day
// they are built through (eval_figures_built), which of its evals a mark of its cut of repo ("" for
// its own rows) names stale (eval_figure_cuts_stale), what the mark's generation has folded again
// of them (its ready_through and next_day, builtCut), the end day the cut answers through
// (builtCut.answers: that last end day, or, where the mark owes its first paint, the end day it
// holds the cut was last whole through, held_through), when the write that made the mark ran
// (marked_at), and the stagings the mark lays over the stored rows: the first paint its publishing
// transaction staged (painted), and the batched flip's staged figures where flipLaid holds
// (staged_rebuild). A read of the cut over a range of FigureLengths ending on or before the end day
// the cut answers through may read the stored figures of every eval no mark names (figures.go),
// whichever build serves the read and whichever folded them, of every eval a mark names where
// every stored row it reads is one the mark's generation has folded again, and of every eval where
// the read is a first paint of the cut (builtCut.serves), and reads the day rows of every other. A
// project is absent until the first whole walk of its figures by any build is done (the first
// release that holds the stored figures, or a project made later), and stays once it is, through
// every later release, roll and rollback. An eval a move of a default repository or a rewrite of a
// settings change moved rows of in a cut, or a new version gave another fold key (markMovedKeys),
// is named stale there from the commit of the mark until the commit of its refold's last batch
// (refoldStaleCuts); a first paint of the cut reads the stored figures throughout, with the
// stagings the mark lays over them, and an older range the day rows of the evals the mark names
// until the refold has come down past it; every other eval of the cut is read from its stored
// figures throughout, since no mark names it. Once a walk of a new UTC day has moved the figures'
// through on, a cut whose mark owes the first paint of the new last end day answers the end day
// before until that first paint's batch commits: the end day the live view's window ends on that
// UTC day, so every live read of the cut reads the stored figures from before the walk; only a
// window ending on the new end day, which no live view reads until the next UTC midnight, reads
// the day rows (builtCut.answers). One statement: a primary-key probe of each project's mark.
func figuresThrough(ctx context.Context, q delivery.Querier, projects []string, repo string) (map[string]builtCut, error) {
	rows, err := q.Query(ctx, `
		select b.project_key, b.through, s.project_key is not null, s.evals, s.ready_through, s.held_through, s.marked_at, s.next_day, s.painted,
			case when `+flipLaid+` then s.staged_rebuild end
		from eval_figures_built b
		left join eval_figure_cuts_stale s on s.project_key = b.project_key and s.repo = $2
		where b.project_key = any($1)
	`, projects, repo)
	if err != nil {
		return nil, fmt.Errorf("read how far the stored figures of %v are built: %w", projects, err)
	}
	built := map[string]builtCut{}
	var project string
	var day time.Time
	var marked bool
	var evals []string
	var ready, whole, stood, next *time.Time
	var staged, flip *int64
	if _, err := pgx.ForEachRow(rows, []any{&project, &day, &marked, &evals, &ready, &whole, &stood, &next, &staged, &flip}, func() error {
		cut := builtCut{through: measures.Midnight(day), every: marked && evals == nil}
		cut.answers = cut.through
		if marked && (cutMark{ready: ready}).owesFirstPaint(day) {
			cut.answers = time.Time{}
			if whole != nil {
				cut.answers = measures.Midnight(*whole)
			}
		}
		if !cut.answers.IsZero() {
			cut.current = new(firstPaintOf(cut.answers))
		}
		if stood != nil {
			cut.marked = *stood
		}
		if len(evals) > 0 {
			cut.stale = make(map[string]bool, len(evals))
			for _, evalID := range evals {
				cut.stale[evalID] = true
			}
		}
		if ready != nil {
			cut.paint = new(firstPaintOf(measures.Midnight(*ready)))
		}
		if next != nil {
			cut.next = new(measures.Midnight(*next))
		}
		if staged != nil {
			cut.staged = new(*staged)
		}
		if flip != nil {
			cut.flip = new(*flip)
		}
		built[project] = cut
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read how far the stored figures of %v are built: %w", projects, err)
	}
	return built, nil
}

// staleCut is one cut of a project's stored figures, by its repository (every deploy repository
// of it), that a move of a default repository, a rewrite of a settings change, a readings write, a
// new version of a fold key or a fold of the walked figures a person's write left marked stale
// (eval_figure_cuts_stale, figures.go, markMovedKeys, markWalked).
type staleCut struct {
	project, repo string
}

// compareStaleCuts orders stale cuts by project and then by repository, each by its bytes, as the
// marks' primary key does under `collate "C"`.
func compareStaleCuts(a, b staleCut) int {
	return cmp.Or(strings.Compare(a.project, b.project), strings.Compare(a.repo, b.repo))
}

// markStaleCuts marks each cut of marks stale, in tx, the commit of the move of the default
// repositories that moves what they fold (publishDefaults), the transaction of a rewrite of a
// settings change that moves rows of some (rewriteSettings), a readings write's (foldWrittenPaints),
// a register write's (markMovedKey), the marks of the fold keys new versions moved (markMovedKeys),
// those of the walked figures a person's write left unfolded (markWalked) or the flip's first
// transaction's (markStagedCuts),
// naming the evals marks holds for it: the ids of the project's evals whose rows the move moved
// into or out of the cut (staleMarksOf), whose stored rows of the cut hold another fold key, or
// whose walked days the fold left, none of which holds ','. A cut no mark holds is marked at
// generation 1, naming those evals, its first paint and its refold to begin (ready_through and
// next_day null), held at the end day its project's figures are built through as tx reads it
// (held_through, null where they are built nowhere): no mark held the cut, so its first paint
// stood whole there, and a read of it answers through that end day until its first paint is folded
// (builtCut.answers), whatever walk moves the figures on before then, and made at tx's now()
// (marked_at, the column's default). One a mark holds already, whose refold may have begun, is
// marked at its next generation, its first paint to be folded again and its refold to begin again
// from the cut's last end day (ready_through and next_day null), naming the evals of both marks,
// or every eval where the standing mark names every one (null), its held_through and marked_at
// left as the standing mark holds them, the end day the cut was last whole through and when the
// mark was made, by store.StaleCutMerge, the conflict clause the boot's rename pass marks its cuts
// by too (store's markRenamedCuts): so a read of the cut reads none of the stored figures the
// generation before folded of the evals it names, a refold begun before the mark folds again,
// under the defaults and the fold keys that stand, every eval either mark named, and no mark it
// set is cleared (refoldStaleCuts). A cut of a project deleted since is left. In statements of at
// most statementBytes, each in the byte order of the marks' keys, the order every writer of them
// takes them in. It answers the mark it wrote of each cut, by cut, as readCutMark would read it in
// tx after it: its generation and its evals, its first paint and its refold to begin (ready and
// next nil); a cut it left has none.
func markStaleCuts(ctx context.Context, tx pgx.Tx, marks map[staleCut][]string) (map[staleCut]cutMark, error) {
	cuts := slices.SortedFunc(maps.Keys(marks), compareStaleCuts)
	joined := make(map[staleCut]string, len(marks))
	for cut, evals := range marks {
		joined[cut] = strings.Join(evals, ",")
	}
	written := make(map[staleCut]cutMark, len(marks))
	size := func(cut *staleCut) int { return 3*4 + len(cut.project) + len(cut.repo) + len(joined[*cut]) }
	for chunk := range statementChunks(cuts, paramBytes(3), size) {
		projects, repos, evals := make([]string, len(chunk)), make([]string, len(chunk)), make([]string, len(chunk))
		for index, cut := range chunk {
			projects[index], repos[index], evals[index] = cut.project, cut.repo, joined[cut]
		}
		rows, err := tx.Query(ctx, `
			insert into eval_figure_cuts_stale (project_key, repo, generation, ready_through, next_day, evals, held_through)
			select given.project_key, given.repo, 1, null, null, string_to_array(given.evals, ','),
				(select b.through from eval_figures_built b where b.project_key = given.project_key)
			from unnest($1::text[], $2::text[], $3::text[]) with ordinality as given(project_key, repo, evals, sent)
			join projects p on p.key = given.project_key
			order by given.sent
			`+store.StaleCutMerge+`
			returning project_key, repo, generation, evals
		`, projects, repos, evals)
		if err != nil {
			return nil, fmt.Errorf("mark %d cuts of the stored figures stale: %w", len(chunk), err)
		}
		var cut staleCut
		var mark cutMark
		if _, err := pgx.ForEachRow(rows, []any{&cut.project, &cut.repo, &mark.generation, &mark.evals}, func() error {
			written[cut] = mark
			return nil
		}); err != nil {
			return nil, fmt.Errorf("mark %d cuts of the stored figures stale: %w", len(chunk), err)
		}
	}
	return written, nil
}

// cutsOfRepos reads, in q, the cut of project's stored figures that a day row of each of repos
// folds into (cutOf): the project's own rows (""), a repository's own cut, and, of a row stored
// under legionfacts.DefaultRepo, the cut of the repository the project publishes as its default,
// none where it publishes none. It answers the cut of each of repos that some cut folds, by the
// repository. The repositories go in statements of at most statementBytes.
func cutsOfRepos(ctx context.Context, q delivery.Querier, project string, repos []string) (map[string]string, error) {
	cuts := map[string]string{}
	for chunk := range statementChunks(repos, paramBytes(1, project), textBytes) {
		rows, err := q.Query(ctx, `
			select d.repo, cut.repo from (select $1::text as project_key, given.repo from unnest($2::text[]) as given(repo)) d
			cross join lateral (select `+cutOf("d", "$1")+` as repo) cut
			where cut.repo is not null
		`, project, chunk)
		if err != nil {
			return nil, fmt.Errorf("read the cuts of %s's day rows: %w", project, err)
		}
		var repo, cut string
		if _, err := pgx.ForEachRow(rows, []any{&repo, &cut}, func() error {
			cuts[repo] = cut
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the cuts of %s's day rows: %w", project, err)
		}
	}
	return cuts, nil
}

// evalCuts is each cut of project's stored figures that a day row of an eval of one of repos folds
// into (cutsOfRepos), once each, in the byte order of their keys.
func evalCuts(ctx context.Context, q delivery.Querier, project string, repos []string) ([]staleCut, error) {
	byRepo, err := cutsOfRepos(ctx, q, project, repos)
	if err != nil {
		return nil, err
	}
	cuts := make([]staleCut, 0, len(byRepo))
	for _, repo := range byRepo {
		cuts = append(cuts, staleCut{project: project, repo: repo})
	}
	slices.SortFunc(cuts, compareStaleCuts)
	return slices.Compact(cuts), nil
}

// foldWrittenPaints is the stored figures' part of a readings write of entry's eval, a logged one,
// whose days pass what a write folds in its own transaction (inlineFoldDaySeries, WriteReadings),
// in tx, under the eval's lock the write holds. It writes the stored figures before the marks, in
// the eval tables' lock order (defaults.go). It reads, with no lock, the mark of each cut of
// scope's project that the
// rows it wrote of repos fold into (evalCuts, readCutMark), and of each cut no mark holds, or whose
// mark names the eval alone, folds the first paint (firstPaintOf) with the day rows of every day
// its ranges hold, from its reach on (paintReach, foldFigureEnds). Once every one of those first
// paints is folded, it writes them all at once (writeFigures), under the project's figures lock,
// which it takes then, so a writer that waits for that lock, a readings write of another eval of
// the project among them, waits for none of those folds. It then marks every one of those cuts
// stale, naming the eval (markStaleCuts), and records the first paint it folded of a cut with the
// cut's mark (recordFirstPaint) where the mark it wrote names the eval alone at the generation its
// read foretold: one past the generation it read, or 1 where no mark stood. So a first paint of
// such a cut reads the stored figures the write folded from the write's commit on, and every other
// read of the eval in the cut folds its day rows (builtCut.serves) until the refresher's refold,
// in budgeted batches, newest end day first, has folded it again (refoldStaleCuts); the day rows of
// the reach leave no day the first paint's ranges hold moved for the figures' read of the write's
// change, which leaves every earlier day to that refold (leaveToRefolds). The refold writes no day
// row, so it logs no change: a view is sent the write's one change and no other, and every read
// before the refold's end answers the fold of the rows that stand, as every read after it does.
//
// A cut whose mark names another eval too keeps its first paint owed, and so does a cut whose mark
// another writer moved between the read and the write's own mark, such as a move of a default
// repository, which can move what the cut folds after the write folded it. The refresher's pass
// folds such a first paint before the rest of its refold, under the locks of every eval the mark
// names (FoldFirstPaint), locks the write cannot take after its row locks, and until then a first
// paint of the cut reads the stored figures as they stood before the write, one committed state,
// and every other read of the eval in the cut folds its day rows. Every stored row the write folds
// is its own eval's, folded from the eval's rows as its commit leaves them, since every other
// writer of those rows takes the eval's lock the write holds; of a cut whose first paint stays
// owed, no read but a first paint takes them for the eval until a batch of the mark's generation
// has folded them again (builtCut.serves).
func foldWrittenPaints(ctx context.Context, tx pgx.Tx, scope figureScope, entry Entry, repos []string) error {
	evalID := entry.Definition.EvalID
	cuts, err := evalCuts(ctx, tx, scope.project, repos)
	if err != nil || len(cuts) == 0 {
		return err
	}
	alone := []string{evalID}
	entries := entriesByID([]Entry{entry})
	paint := paintReached(scope.through)
	// foretold is the generation of each cut's mark once the write has marked it, of each cut whose
	// first paint it folded, as the read foretells it; writes is what those folds write.
	foretold := map[staleCut]int64{}
	var writes figureWrites
	for _, cut := range cuts {
		standing, held, err := readCutMark(ctx, tx, cut)
		if err != nil {
			return err
		}
		if held && !slices.Equal(standing.evals, alone) {
			continue
		}
		if err := foldFigureEnds(ctx, tx, scope, entries, &cut.repo, false, paint, &writes); err != nil {
			return err
		}
		foretold[cut] = standing.generation + 1
	}
	if len(foretold) > 0 {
		if err := writeFigures(ctx, tx, scope, writes); err != nil {
			return err
		}
	}
	marks := make(map[staleCut][]string, len(cuts))
	for _, cut := range cuts {
		marks[cut] = alone
	}
	written, err := markStaleCuts(ctx, tx, marks)
	if err != nil {
		return err
	}
	for _, cut := range cuts {
		generation, folded := foretold[cut]
		if mark := written[cut]; folded && mark.generation == generation && slices.Equal(mark.evals, alone) {
			if err := recordFirstPaint(ctx, tx, cut, scope.through, generation); err != nil {
				return err
			}
		}
	}
	return nil
}

// markMovedKey marks stale, in tx, a register write's, naming definition's eval, a logged eval
// whose fold key the write moved (foldKeyOf), each cut of its project that holds a stored day row
// of it (eval_day_figures_eval_day) or a day row of repos, the repositories of the rows of each
// series the write listed or unlisted (relistDays), where the project's figures are folded
// (readFigureScope), and folds the first paint of each of those cuts and stages it before it marks
// them, as a refresher's publishing transaction does (commitPaints.fold, record, precommit.go):
// with the day rows of every day its ranges hold, from its reach on (paintReached), under the
// definition and the series tx holds, and under the eval's lock the write holds, the one lock its
// fold needs (commitPaints.locked); it takes no figures lock. A cut whose mark names another
// logged eval too keeps its first paint owed, and its first paint reads the stored figures as they
// stood until the refold's first-paint batch commits. It answers the fold, whose staging the
// register write merges into the stored figures once it has committed and drained
// (Store.Register, mergeStagedPaint); nil where it marked no cut. Every stored figure of the eval
// outside the first paints folds its rows under the key before, and a range that held no listed
// row of it may hold rows of a series the write listed, which no stored row folds. So a first paint
// of those cuts reads, from the write's commit on, the figures of the listing the write left, and
// every other read of the eval in them folds its day rows, which hold that listing, until the
// refresher's refold has folded them again in budgeted batches (refoldStaleCuts). The figures'
// read of the change a relisting logs over the series' whole history leaves the days before the
// first paint's reach to that refold (leaveToRefolds), where it would fold every one of them in one
// transaction under the eval's lock. The read of the stored day rows reads one of each day and cut
// the eval holds, as the figures' read of the new version does again (markMovedKeys). The staged
// figures record build, the running build (Registration.BuiltBy), which such a write must name.
func markMovedKey(ctx context.Context, tx pgx.Tx, build string, definition Definition, repos []string) (*commitPaints, error) {
	scopeOf := figureScopeReader(ctx, tx, build)
	scope, err := scopeOf(definition.ProjectKey)
	if err != nil || scope == nil {
		return nil, err
	}
	if build == "" {
		return nil, fmt.Errorf("evals: a register write that moves the fold key of %s needs the running build, which the figures it folds record", definition.EvalID)
	}
	rows, err := tx.Query(ctx, `select distinct repo from eval_day_figures where project_key = $1 and eval_id = $2`, definition.ProjectKey, definition.EvalID)
	if err != nil {
		return nil, fmt.Errorf("read the cuts of %s's stored day figures: %w", definition.EvalID, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the cuts of %s's stored day figures: %w", definition.EvalID, err)
	}
	cuts, err := evalCuts(ctx, tx, definition.ProjectKey, slices.Concat(repos, stored))
	if err != nil || len(cuts) == 0 {
		return nil, err
	}
	marks := make(map[staleCut][]string, len(cuts))
	for _, cut := range cuts {
		marks[cut] = []string{definition.EvalID}
	}
	paints := &commitPaints{build: build, paintOf: paintReached, locked: definition.EvalID}
	if err := paints.fold(ctx, tx, scopeOf, marks); err != nil {
		return nil, err
	}
	written, err := markStaleCuts(ctx, tx, marks)
	if err != nil {
		return nil, err
	}
	if _, err := paints.record(ctx, tx, written); err != nil {
		return nil, err
	}
	return paints, nil
}

// refoldBatchBudget is about how long the server's schedule holds one batch of a stale cut's refold,
// and one batch of a project's figures walk, to (serverRefresherSchedule, refoldStaleCuts,
// walkFigures, refoldBatchDays). refoldCut and buildFigures hold the locks of the logged evals they
// fold (lockLogged) for the whole batch, and a readings write of such an eval waits on that lock,
// so the server's batch is kept well inside the 2 s a write has to reach every open page: a batch
// of 28 end days of INFRA's late history, 5.7 s on the build farm, would hold the write past it. A
// schedule with no budget, a test's or RefreshThrough's, has no readings write beside it to keep
// waiting short.
const refoldBatchBudget = 250 * time.Millisecond

// refoldBatchDays is how many end days the next batch of a stale cut's refold, or of a project's
// figures walk, folds, after a batch of days end days whose transaction took took: as many as
// budget (the schedule's, refresherSchedule.refoldBudget) holds at that batch's time per end day,
// at least one and at most most (the pass's batch size, refresh.batch). A batch that took no time
// the clock can tell asks for most, and so does every batch where budget is none, which bounds no
// batch by time.
func refoldBatchDays(days int, took, budget time.Duration, most int) int {
	most = max(most, 1)
	if budget <= 0 || took <= 0 {
		return most
	}
	return min(max(int(budget*time.Duration(days)/took), 1), most)
}

// firstPaintOf is the first paint of a stale cut of a project whose figures are folded through
// through (readFigureScope): the stored rows a first paint of an offered range reads, which a
// stale cut's first-paint batch folds before the rest of its refold (FoldFirstPaint) and a read of
// the cut then reads where it reads no other (builtCut.refolded). Its windows end on the last
// FigureLead+1 end days, from through-FigureLead to through: the refresher's pass of a UTC day
// folds the figures through FigureLead days after it (FigureLead), so a read from midnight to
// midnight of the days before today, as the tests' reads of a preset make it, ends today,
// through-FigureLead (api/evals.go's evalDaysOf); the live view's read of a preset, from its days
// before the moment it reads to that moment (api's evalsQuery), ends tomorrow, the end day after;
// and just after a midnight, before the pass of the new day moves through on, each ends a day
// later, up to through. Every range of FigureLengths ends on each of them, the windows of every
// offered length; and on each day one of FigureLengths before each of them, the compare ranges
// such a window names: the range of the same length before it, or one day longer, as the live
// view reads a preset's, or kept a day back by a page held open across a midnight, each of
// whatever length, since a compare range need not be as long as its window. One window back too:
// every range ends on each day 84 or 85 days before each compare end of a window of 84 or 85
// days (FigureLengths' two longest, the 84-day preset and the live view's 85 days), the compare
// ranges of the reads one window back, of 84 or 85 days, whose window ends where such a compare
// range of the current window ends, and so on an end day above; a read may name one of them
// beside the reads of the current window.
// Its days are every day such a window holds, from twice figureSpan days before its first window
// end day, the first day of the earliest 85-day window one window back, through the day before
// through: a read reads the day rows of its window, the per-day arrays, with its ranges
// (ReadStoredFiguresIn). At FigureLengths' eight lengths it is 24 end days of 8 ranges each and 172
// days, where the cut's whole refold folds every end day of the cut's history.
func firstPaintOf(through time.Time) figureEnds {
	longest := []int{figureSpan - 1, figureSpan}
	var ends []time.Time
	for back := range FigureLead + 1 {
		end := through.AddDate(0, 0, -back)
		ends = append(ends, end)
		for _, n := range FigureLengths {
			ends = append(ends, end.AddDate(0, 0, -n))
		}
		for _, n := range longest {
			for _, m := range longest {
				ends = append(ends, end.AddDate(0, 0, -n-m))
			}
		}
	}
	slices.SortFunc(ends, time.Time.Compare)
	ends = slices.CompactFunc(ends, time.Time.Equal)
	days := Range{From: through.AddDate(0, 0, -FigureLead-2*figureSpan), To: through}
	return figureEnds{first: ends[0], last: ends[len(ends)-1], picked: ends, days: days}
}

// cutMark is a stale cut's mark as a batch of its refold reads it (eval_figure_cuts_stale): its
// generation, the end day its project's figures were folded through when the generation's first
// paint was folded (ready_through, nil before its first-paint batch), the newest end day its
// refold has not folded (next_day, nil before the refold's first batch), the evals it names (nil
// for every eval), and the staged figures its refold applies in place of a fold of the rows
// (staged, nil where it folds them: stagedOf).
type cutMark struct {
	generation  int64
	ready, next *time.Time
	evals       []string
	staged      *stagedCut
}

// stagedCut is the staged figures of a cut a rebuild's flip left its mark's refold to apply
// (flipRebuild, applyStagedFigures): the rebuild that staged them and the first end day they hold
// (staged_rebuild, staged_first).
type stagedCut struct {
	rebuild int64
	first   time.Time
}

// stagedOf is the staged figures a mark of generation applies, read as staged_rebuild,
// staged_first and staged_generation: those a flip named on the mark it wrote, whatever that mark's
// generation (markStagedCuts), nil where it named none, and nil on a mark made again since (another
// generation than the flip wrote), whose refold folds the rows again as every other does, the
// staged figures unused. The flip's staging holds every write the mark it wrote owes a fold of:
// those that moved day rows or stored figures since the rebuild's fold (eval_rebuild_moved, was_*,
// which its apply leaves to a fold of the rows), and those that moved what the cut reads or an
// eval's definition, which the rebuild folds again before it flips (the `refold` records of a
// default move or a register write: recordMovedRefolds, recordDefinitionRefold, queueRefolds).
func stagedOf(generation int64, rebuild *int64, first *time.Time, stagedGeneration *int64) *stagedCut {
	if rebuild == nil || first == nil || stagedGeneration == nil || *stagedGeneration != generation {
		return nil
	}
	return &stagedCut{rebuild: *rebuild, first: measures.Midnight(*first)}
}

// readCutMark reads, in tx, the mark of cut, and false where no mark holds it. Its statement stays
// on one line: a check holds a readings write at it by its text (lock_order_test.go's
// secondMarkRead).
func readCutMark(ctx context.Context, tx pgx.Tx, cut staleCut) (cutMark, bool, error) {
	var mark cutMark
	var rebuild, stagedGeneration *int64
	var first *time.Time
	err := tx.QueryRow(ctx, `
		select generation, ready_through, next_day, evals, staged_rebuild, staged_first, staged_generation from eval_figure_cuts_stale where project_key = $1 and repo = $2
	`, cut.project, cut.repo).Scan(&mark.generation, &mark.ready, &mark.next, &mark.evals, &rebuild, &first, &stagedGeneration)
	if errors.Is(err, pgx.ErrNoRows) {
		return cutMark{}, false, nil
	}
	if err != nil {
		return cutMark{}, false, fmt.Errorf("read the mark of %s's stale cut of %s: %w", cut.project, cut.repo, err)
	}
	mark.staged = stagedOf(mark.generation, rebuild, first, stagedGeneration)
	return mark, true, nil
}

// owesFirstPaint reports whether the mark owes the first paint of a cut whose project's figures are
// folded through through: its generation has folded none, or one of an earlier end day, a UTC day
// or more before, whose windows end before the ones a first paint now reads (firstPaintOf).
func (m cutMark) owesFirstPaint(through time.Time) bool {
	return m.ready == nil || m.ready.Before(through)
}

// paintReach is the first day a stored range of the first paint p holds (firstPaintOf): figureSpan
// days before its first end day, the first day of the longest range that ends on it. Its day rows
// begin later, on the first day of its earliest window (p.days).
func paintReach(p figureEnds) time.Time {
	return p.first.AddDate(0, 0, -figureSpan)
}

// paintReached is the first paint of through (firstPaintOf) with the day rows of every day a stored
// range of it holds folded too, from its reach on (paintReach), as a write of day rows folds it
// that leaves the rest of a cut's figures to the refold: a readings write past inlineFoldDaySeries
// (foldWrittenPaints) and a rewrite of a settings change (rewriteSettings). The figures' read of
// such a write's change (refoldChanged) leaves every day before the reach to the refold
// (leaveToRefolds) and finds every day from it on folded, so it folds none of them again.
func paintReached(through time.Time) figureEnds {
	paint := firstPaintOf(through)
	paint.days.From = paintReach(paint)
	return paint
}

// refoldsFirst reports whether the refold of m's generation, of an eval m names, folds again every
// stored row of the eval in m's cut that holds day before any read of the cut reads one of them
// (builtCut.refolded). Where m owes the first paint its generation began with (ready nil), every
// day does: a first paint reads the stored figures as they stood (with any flip staging laid over
// them) and an older range folds the eval's day rows until the first-paint batch folds the cut
// from the rows that stand then, and the refold then folds every end day from the scope's last back
// to the cut's first (refoldStaleCuts). So does every day of a mark whose refold applies a flip's
// figures (staged), but those whose rows a statement moved since the rebuild began building, which
// the apply leaves to the figures' read of the change log (leaveToRefolds, stagedRangeApplies).
// Otherwise a day does that no stored row the generation has folded again holds: one before its
// first paint's reach (paintReach) and, where its refold has begun, before the first day a range
// of an end day after next holds (figureSpan-1 days before next), whose ranges the refold folds
// once it comes down to them. A later mark of the cut owes all that and more (markStaleCuts).
func (m cutMark) refoldsFirst(day time.Time) bool {
	if m.ready == nil || m.staged != nil {
		return true
	}
	first := paintReach(firstPaintOf(measures.Midnight(*m.ready)))
	if m.next != nil {
		if refolded := measures.Midnight(*m.next).AddDate(0, 0, 1-figureSpan); refolded.Before(first) {
			first = refolded
		}
	}
	return day.Before(first)
}

// leaveToRefolds takes out of moved, project's days that moved by eval and cut (movedFigureDays),
// each day the refold of the stale mark of its cut folds again before any read of the cut reads a
// stored row of the eval that holds it, where the mark names the eval (cutMark.refoldsFirst), and
// each eval and cut it leaves no day of. A day of an eval of a mark whose refold applies a flip's
// staged figures (cutMark.staged) is left only where no statement moved the eval's rows of it
// since its rebuild began building (eval_rebuild_moved, of the project's own key or an owner key
// it reads): the apply leaves the staged figures of such a day (stagedRangeApplies), so this read
// folds it from the rows that stand. One read of project's marks, in q, and, where moved holds a
// day of an eval a mark that applies staged figures names, the probes of those days alone
// (movedSinceRebuilds).
func leaveToRefolds(ctx context.Context, q delivery.Querier, project string, moved map[figureGroupKey]map[time.Time]bool) error {
	rows, err := q.Query(ctx, `
		select repo, generation, ready_through, next_day, evals, staged_rebuild, staged_first, staged_generation from eval_figure_cuts_stale where project_key = $1
	`, project)
	if err != nil {
		return fmt.Errorf("read the stale cuts of %s: %w", project, err)
	}
	marks := map[string]cutMark{}
	var rebuilds []int64
	var repo string
	var mark cutMark
	var rebuild, stagedGeneration *int64
	var first *time.Time
	if _, err := pgx.ForEachRow(rows, []any{&repo, &mark.generation, &mark.ready, &mark.next, &mark.evals, &rebuild, &first, &stagedGeneration}, func() error {
		if mark.staged = stagedOf(mark.generation, rebuild, first, stagedGeneration); mark.staged != nil && !slices.Contains(rebuilds, mark.staged.rebuild) {
			rebuilds = append(rebuilds, mark.staged.rebuild)
		}
		marks[repo], mark = mark, cutMark{}
		return nil
	}); err != nil {
		return fmt.Errorf("read the stale cuts of %s: %w", project, err)
	}
	// named is the mark of group's cut, where one holds it and names group's eval.
	named := func(group figureGroupKey) (cutMark, bool) {
		mark, held := marks[group.repo]
		return mark, held && (mark.evals == nil || slices.Contains(mark.evals, group.eval))
	}
	since := map[evalDay]bool{}
	for group, days := range moved {
		if mark, ok := named(group); ok && mark.staged != nil {
			for day := range days {
				since[evalDay{eval: group.eval, day: day}] = false
			}
		}
	}
	if err := movedSinceRebuilds(ctx, q, project, rebuilds, since); err != nil {
		return err
	}
	for group, days := range moved {
		mark, ok := named(group)
		if !ok {
			continue
		}
		maps.DeleteFunc(days, func(day time.Time, _ bool) bool {
			return mark.refoldsFirst(day) && (mark.staged == nil || !since[evalDay{eval: group.eval, day: day}])
		})
		if len(days) == 0 {
			delete(moved, group)
		}
	}
	return nil
}

// evalDay is one day of one eval of a project, by the eval's id as the project reads it.
type evalDay struct {
	eval string
	day  time.Time
}

// movedSinceRebuilds sets true each eval and day of asked, of project, whose day rows a statement
// moved since one of rebuilds began building (eval_rebuild_moved), under the project's own key or
// an owner key it reads, each eval by its id as the project reads it. It probes each day by
// eval_rebuild_moved's primary key, a probe a key, under the key's own spelling of the eval's id
// (evalIDAs), as movedDays.probe does, the days in statements of at most statementBytes, and reads
// nothing where asked is empty.
func movedSinceRebuilds(ctx context.Context, q delivery.Querier, project string, rebuilds []int64, asked map[evalDay]bool) error {
	size := func(day *evalDay) int { return 2*4 + len(day.eval) + 4 }
	for chunk := range statementChunks(slices.Collect(maps.Keys(asked)), paramBytes(3, project)+len(rebuilds)*(4+8), size) {
		evalIDs, days := make([]string, len(chunk)), make([]time.Time, len(chunk))
		for index, one := range chunk {
			evalIDs[index], days[index] = one.eval, one.day
		}
		rows, err := q.Query(ctx, `
			select given.eval_id, given.day from unnest($3::text[], $4::date[]) as given(eval_id, day)
			where exists (select 1 from eval_project_owners o cross join lateral (
				select 1 from eval_rebuild_moved m where m.rebuild_id = any($2) and m.project_key = o.owner
					and m.eval_id = `+evalIDAs("o.owner", "given.eval_id", "$1")+` and m.day = given.day
				limit 1) moved where o.project_key = $1)
		`, project, rebuilds, evalIDs, days)
		if err != nil {
			return fmt.Errorf("read the days of %s moved since its rebuild began: %w", project, err)
		}
		var one evalDay
		if _, err := pgx.ForEachRow(rows, []any{&one.eval, &one.day}, func() error {
			one.day = measures.Midnight(one.day)
			asked[one] = true
			return nil
		}); err != nil {
			return fmt.Errorf("read the days of %s moved since its rebuild began: %w", project, err)
		}
	}
	return nil
}

// FirstPaint is what one first-paint batch of a stale cut folded (FoldFirstPaint): the zero value
// where the cut's mark owed none.
type FirstPaint struct {
	// Folded is whether the mark owed the cut's first paint and the batch folded it.
	Folded bool
	// Applied is whether the batch applied a flip's staged figures of the first paint
	// (applyStagedPaint), folded already, rather than folding the rows.
	Applied bool
	// Through is the last end day the project's figures were folded through, whose first paint
	// (firstPaintOf) the batch folded and recorded with the mark (ready_through), where the mark's
	// generation was still the one the batch read.
	Through time.Time
	// Evals is how many evals the batch folded: those the mark names, or every eval of the project
	// where it names none.
	Evals int
	// Transaction is how long the batch's transaction took, and LocksHeld how long it held the locks
	// of the logged evals it folded, from their take to its commit, 0 where it took none; of an
	// applied batch, how long it held the project's figures lock.
	Transaction, LocksHeld time.Duration
	// staged is the batch of an applied one (applyStagedPaint): what it wrote, and whether it left a
	// staged figure for a day moved since the rebuild began (stagedSkipped) and so recorded no first
	// paint. fellBack is whether the batch folded the first paint from the rows after such a batch,
	// reading the day rows in reads statements of rows rows (figureTimes).
	staged      stagedBatch
	fellBack    bool
	reads, rows int
}

// FoldFirstPaint folds, in a transaction of its own on pool, as build, the first paint of project's
// stale cut of repo where the cut's mark owes one, under the locks of the logged evals it folds
// (foldOwedFirstPaint), and answers what it folded: none where no mark holds the cut, its project's
// figures are folded nowhere (readFigureScope) or its generation has folded the first paint of the
// scope's last end day already. Until its commit a first paint of the cut reads the stored figures
// as they stood, with the flip's staged figures where its mark lays them (ReadStoredFiguresIn), and
// from it the first paint it folded, whose commit logs a change of the cut so its open views read it
// (foldPaintOf). Its caller holds the refresher's lease (RefresherLease), so no batch of the cut's
// refold runs beside it: a refresher pass, which folds every owed first paint before the rest of
// each refold (refoldStaleCuts), the boot (FoldFirstPaintsAtBoot), and any caller outside this
// package, which must hold it too. It logs the batch as the refold logs each of its batches.
func FoldFirstPaint(ctx context.Context, pool *store.Pool, build, project, repo string) (FirstPaint, error) {
	return foldOwedFirstPaint(ctx, pool, build, staleCut{project: project, repo: repo})
}

// firstPaintDrainWarning is logged when the outbox drain after a first-paint batch's commit fails.
const firstPaintDrainWarning = "dispatch: a first paint's fold could not move its change into the delivery change log; the next drain moves it"

// paintBatch is what firstPaintBatch read and, where the cut's mark owed its first paint, folded
// in one transaction: whether a mark holds the cut (held), the mark as read (with mark.staged
// cleared when folding from the rows), whether the project's figures are folded (scoped) and their
// scope, whether the mark owed its first paint (owed), whether it folded from the rows (fromRows)
// with the day-row read counts (times), and what foldFirstPaint folded and when it took its locks.
type paintBatch struct {
	mark     cutMark
	held     bool
	scope    figureScope
	scoped   bool
	owed     bool
	fromRows bool
	times    figureTimes
	paint    FirstPaint
	locked   time.Time
}

// firstPaintBatch reads, in tx, cut's mark (readCutMark) and its project's figure scope
// (readFigureScope) as build, clears mark.staged where fromRows is set so a fallback folds from
// the day rows, and where the mark owes cut's first paint (cutMark.owesFirstPaint) folds it
// (foldFirstPaint), counting the day-row reads when fromRows is set (withFigureTimes). Both
// FoldFirstPaint (foldOwedFirstPaintIn) and the refold's owed-first-paint branch (refoldStaleOnce)
// run this one function in their transaction.
func firstPaintBatch(ctx context.Context, tx pgx.Tx, build string, cut staleCut, fromRows bool) (paintBatch, error) {
	mark, held, err := readCutMark(ctx, tx, cut)
	if err != nil || !held {
		return paintBatch{}, err
	}
	if fromRows {
		mark.staged = nil
	}
	scope, scoped, err := readFigureScope(ctx, tx, build, cut.project)
	if err != nil {
		return paintBatch{}, err
	}
	batch := paintBatch{mark: mark, held: true, scope: scope, scoped: scoped, fromRows: fromRows}
	if !scoped || !mark.owesFirstPaint(scope.through) {
		return batch, nil
	}
	batch.owed = true
	if fromRows {
		ctx = withFigureTimes(ctx, &batch.times)
	}
	batch.paint, batch.locked, err = foldFirstPaint(ctx, tx, scope, cut, mark)
	if err != nil {
		return paintBatch{}, err
	}
	return batch, nil
}

// firstPaintCommitted finishes a committed first-paint batch of cut after its transaction commits:
// it records the transaction's duration, moves one batch of the delivery change log's outbox into
// the log (delivery.DrainAfterCommit, with firstPaintDrainWarning), records how long the batch
// held its locks and its fallback row-read counts, logs the batch (logFirstPaint), and answers the
// finished FirstPaint. Both foldOwedFirstPaintIn and refoldStaleOnce call this one function after
// a first-paint commit.
func firstPaintCommitted(ctx context.Context, pool *store.Pool, cut staleCut, batch paintBatch, began time.Time) FirstPaint {
	paint := batch.paint
	paint.Transaction = time.Since(began)
	delivery.DrainAfterCommit(ctx, pool, firstPaintDrainWarning)
	paint.LocksHeld = heldUntil(batch.locked, time.Now())
	paint.fellBack, paint.reads, paint.rows = batch.fromRows, batch.times.reads, batch.times.rows
	logFirstPaint(cut, paint)
	return paint
}

// foldOwedFirstPaint is FoldFirstPaint's first-paint batch of cut in a transaction of its own on
// pool, as build: it runs firstPaintBatch, rolls back where nothing was owed, commits where the
// cut owed its first paint, and finishes the commit with firstPaintCommitted. A batch that applies
// a flip's staged figures and leaves one for a day moved since the rebuild began
// (FirstPaint.staged) commits what it applied, records no first paint, and is followed at once by a
// batch that folds the first paint from the rows (fellBack), as the refold's first-paint batch does:
// the skipped figure may be of a cut whose rows no write moved, which no read of the change log
// folds again. It answers what it folded.
func foldOwedFirstPaint(ctx context.Context, pool *store.Pool, build string, cut staleCut) (FirstPaint, error) {
	paint, err := foldOwedFirstPaintIn(ctx, pool, build, cut, false)
	if err != nil || !paint.staged.skipped {
		return paint, err
	}
	return foldOwedFirstPaintIn(ctx, pool, build, cut, true)
}

// foldOwedFirstPaintIn is one transaction of foldOwedFirstPaint, folding the first paint from the
// rows where fromRows is set, whatever the mark's staged figures.
func foldOwedFirstPaintIn(ctx context.Context, pool *store.Pool, build string, cut staleCut, fromRows bool) (FirstPaint, error) {
	began := time.Now()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return FirstPaint{}, fmt.Errorf("begin the first paint of %s's stale cut of %s: %w", cut.project, cut.repo, err)
	}
	defer tx.Rollback(ctx)
	batch, err := firstPaintBatch(ctx, tx, build, cut, fromRows)
	if err != nil || !batch.owed {
		return FirstPaint{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return FirstPaint{}, fmt.Errorf("commit the first paint of %s's stale cut of %s: %w", cut.project, cut.repo, err)
	}
	return firstPaintCommitted(ctx, pool, cut, batch, began), nil
}

// foldFirstPaint is a first-paint batch of cut in tx, whose mark reads mark and whose project's
// figures are folded through scope.through: it reads the evals the mark names, every eval of the
// project where it names none, takes the locks of the logged evals among them, none where every one
// is computed (lockLogged), and folds under them the first paint of scope.through (firstPaintOf,
// foldPaintOf). A mark whose refold applies a flip's staged figures (cutMark.staged) has those of
// the first paint applied instead, under the project's figures lock alone (applyStagedPaint): the
// apply reads no day row, and writes the figures a first paint of the cut read from the flip's
// first transaction on (flipStaging), so it logs no change. It answers what it folded, and when it
// took the locks, the zero time where it took none.
func foldFirstPaint(ctx context.Context, tx pgx.Tx, scope figureScope, cut staleCut, mark cutMark) (FirstPaint, time.Time, error) {
	if mark.staged != nil {
		return applyStagedPaint(ctx, tx, scope, cut, mark, firstPaintOf(scope.through))
	}
	entries, err := readEntries(ctx, tx, scope.project, mark.evals)
	if err != nil {
		return FirstPaint{}, time.Time{}, err
	}
	locked, err := lockLogged(ctx, tx, entries)
	if err != nil {
		return FirstPaint{}, time.Time{}, err
	}
	paint, err := foldPaintOf(ctx, tx, scope, cut, mark, entries)
	return paint, locked, err
}

// foldPaintOf folds again, in tx, the first paint of scope.through (firstPaintOf), of
// entries, the evals cut's mark names (every eval of the project where it names none), with the
// folds and the deletes of the rows that no row holds any more that every batch of the refold makes
// (buildFigureEnds of the one cut), and records scope.through with the mark (ready_through) where
// its generation is the one read: a move that marked the cut again since leaves its first paint
// owed (markStaleCuts). It logs an eval_days change of no eval and no span, repo the project and
// ref the cut (delivery.EvalDaysWrittenByFirstPaint): a first paint of the cut read the stored
// figures as they stood until this commit, so the project's evals views are recomputed at once,
// and the figures' read of the change log folds nothing for it (figureChanges reads a span alone).
// It takes no lock: its caller holds the locks of the logged evals of entries (foldFirstPaint,
// lockLogged). The first paint's figures stay true to their rows after it as every stored figure
// does: each write of day rows folds the figures of the days it moved in every cut the rows reach,
// a stale one among them (foldFiguresInTx, refoldProject, which no mark keeps from a cut).
func foldPaintOf(ctx context.Context, tx pgx.Tx, scope figureScope, cut staleCut, mark cutMark, entries []Entry) (FirstPaint, error) {
	if err := buildFigureEnds(ctx, tx, scope, entriesByID(entries), &cut.repo, mark.evals == nil, firstPaintOf(scope.through)); err != nil {
		return FirstPaint{}, err
	}
	if err := recordFirstPaint(ctx, tx, cut, scope.through, mark.generation); err != nil {
		return FirstPaint{}, err
	}
	if _, err := tx.Exec(ctx, `select delivery_change_log_pending($1, $2, $3, $4, null, null)`,
		delivery.ChangeKindEvalDays, delivery.EvalDaysWrittenByFirstPaint, cut.project, cut.repo); err != nil {
		return FirstPaint{}, fmt.Errorf("log the first paint of %s's stale cut of %s: %w", cut.project, cut.repo, err)
	}
	return FirstPaint{Folded: true, Through: scope.through, Evals: len(entries)}, nil
}

// recordFirstPaint records, in tx, through with cut's mark (ready_through), the last end day whose
// first paint (firstPaintOf) a batch folded, and moves the end day the cut was last whole through
// (held_through) on to it, which a read of the cut answers through from the batch's commit
// (builtCut.answers), where the mark's generation is still generation: a move that marked the cut
// again since leaves its first paint owed (markStaleCuts).
func recordFirstPaint(ctx context.Context, tx pgx.Tx, cut staleCut, through time.Time, generation int64) error {
	if _, err := tx.Exec(ctx, `update eval_figure_cuts_stale set ready_through = $3, held_through = $3 where project_key = $1 and repo = $2 and generation = $4`,
		cut.project, cut.repo, through, generation); err != nil {
		return fmt.Errorf("record the first paint of %s's stale cut of %s: %w", cut.project, cut.repo, err)
	}
	return nil
}

// logFirstPaint logs the first-paint batch of cut that folded paint, as refoldStaleBatch logs a
// batch of the refold; an applied one as an applied batch of the refold (logStagedBatch). A fold
// after an applied batch left a staged figure for a moved day says so (fell_back), with the
// statements that read the day rows it folded and the rows they read.
func logFirstPaint(cut staleCut, paint FirstPaint) {
	if paint.Applied {
		logStagedBatch(cut, true, paint.staged, false, paint.Transaction, paint.LocksHeld)
		return
	}
	args := []any{"project", cut.project, "repo", cut.repo, "through", paint.Through.Format(time.DateOnly), "evals", paint.Evals,
		"transaction_ms", paint.Transaction.Milliseconds(), "locks_held_ms", paint.LocksHeld.Milliseconds()}
	if paint.fellBack {
		args = append(args, "fell_back", true, "statements", paint.reads, "rows", paint.rows)
	}
	slog.Info("dispatch: the stored figures folded the first paint of a stale cut", args...)
}

// owedFirstPaints reads in q each stale cut whose mark owes its first paint (cutMark.owesFirstPaint)
// and whose project's figures are folded (readFigureScope), in the byte order of their keys: one
// read of the marks, and one of each marked project's scope.
func owedFirstPaints(ctx context.Context, q delivery.Querier) ([]staleCut, error) {
	rows, err := q.Query(ctx, `select project_key, repo, ready_through from eval_figure_cuts_stale order by project_key collate "C", repo collate "C"`)
	if err != nil {
		return nil, fmt.Errorf("read the stale cuts of the stored figures: %w", err)
	}
	type marked struct {
		cut  staleCut
		mark cutMark
	}
	marks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (marked, error) {
		var one marked
		err := row.Scan(&one.cut.project, &one.cut.repo, &one.mark.ready)
		return one, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the stale cuts of the stored figures: %w", err)
	}
	var owed []staleCut
	scopeOf := figureScopeReader(ctx, q, "")
	for _, one := range marks {
		scope, err := scopeOf(one.cut.project)
		if err != nil {
			return nil, err
		}
		if scope != nil && one.mark.owesFirstPaint(scope.through) {
			owed = append(owed, one.cut)
		}
	}
	return owed, nil
}

// firstPaintBootWait is how long the boot waits before it reads the stale marks again while another
// process holds the refresher's lease (FoldFirstPaintsAtBoot), and firstPaintBootLogEvery how often
// it says in its log which lease it waits on, as the parent status fix's boot waits
// (api.RunParentStatusFixAtBoot).
const (
	firstPaintBootWait     = time.Second
	firstPaintBootLogEvery = 15 * time.Second
)

// FirstPaintsAtBoot is what the boot's fold of the stale cuts' first paints did
// (FoldFirstPaintsAtBoot): how many marks' first paints this process folded, how many evals they
// named in all (every eval of its project for a mark that names every eval), and whether it waited
// for another process that held the refresher's lease.
type FirstPaintsAtBoot struct {
	Marks, Evals int
	Waited       bool
}

// LogArgs is p as the counts of a boot line.
func (p FirstPaintsAtBoot) LogArgs() []any {
	return []any{"marks", p.Marks, "evals", p.Evals, "waited", p.Waited}
}

// FoldFirstPaintsAtBoot has the first paint of every stale cut whose mark owes one folded before
// the server serves (owedFirstPaints), so the first read after a restart or a deploy of a cut
// whose mark owes its first paint (such as a mark the boot's rename pass made, or a mark left owed
// by a logged eval or a new UTC day) reads the new stored figures rather than the stored figures
// from before the marking write. Where no process holds the refresher's lease (RefresherLease) it
// takes it, as a refresher pass does (duty.Exclusive with no period), reads the owed marks again
// under it and folds each one's first paint (FoldFirstPaint), each in a transaction of its own;
// while another process holds it, that process's refresher pass folds them first in its refold
// (refoldStaleCuts), and the boot waits firstPaintBootWait and reads the marks again, saying in
// its log every firstPaintBootLogEvery which lease it waits on: a try of a lease another process
// holds would log a skip at each try (duty.Exclusive). It answers once no mark owes a first paint,
// or with ctx's error once ctx ends, which the boot bounds: the server then serves, and until a
// refresher pass folds a mark still owed, a first paint of its cut reads the stored figures as
// they stood before its marking write (through held_through), while an older range folds day rows.
// leases is the lease pool's connection the refresher's loop takes its lease on, which the loop
// does not hold yet.
func FoldFirstPaintsAtBoot(ctx context.Context, pool *store.Pool, leases duty.Leases, build string) (FirstPaintsAtBoot, error) {
	var done FirstPaintsAtBoot
	var logged time.Time
	for {
		owed, err := owedFirstPaints(ctx, pool)
		if err != nil || len(owed) == 0 {
			return done, err
		}
		held, err := duty.LeaseHeld(ctx, pool, RefresherLease)
		if err != nil {
			return done, err
		}
		if !held {
			var failed error
			ran := duty.Exclusive(ctx, nil, leases, RefresherLease, time.Time{}, 0, func(ctx context.Context) {
				var cuts []staleCut
				if cuts, failed = owedFirstPaints(ctx, pool); failed != nil {
					return
				}
				for _, cut := range cuts {
					paint, err := FoldFirstPaint(ctx, pool, build, cut.project, cut.repo)
					if err != nil {
						failed = err
						return
					}
					if paint.Folded {
						done.Marks++
						done.Evals += paint.Evals
					}
				}
			})
			if failed != nil {
				return done, failed
			}
			if ran {
				continue
			}
			// Another process took the lease between the read and the try, or the try failed and
			// logged why: wait as for a lease another process holds.
		}
		done.Waited = true
		if now := time.Now(); now.Sub(logged) >= firstPaintBootLogEvery {
			slog.Info("dispatch: the boot waits for the first paints of the stale cuts of the stored figures, which another process folds under its lease",
				"lease", RefresherLease, "marks", len(owed))
			logged = now
		}
		select {
		case <-ctx.Done():
			return done, ctx.Err()
		case <-time.After(firstPaintBootWait):
		}
	}
}

// refoldStaleCuts folds again each stale cut to its end, whichever build's process runs it, the
// cuts in the byte order of their keys, each batch a transaction of its own. It folds first the
// first paint of each cut whose mark owes one (owedFirstPaints, one read of the marks and of each
// marked project's scope), a batch of its own that reads the mark again (FoldFirstPaint), so a
// first paint of every marked cut reads the newly folded figures from that batch's commit on (and
// the stored figures as they stood before it), and then each cut's refold, batch after batch until
// its mark is cleared (refoldStaleBatch), newest end day
// first. The first batch of each cut's refold in a pass folds one end day, short wherever the
// refold stands (a pass that goes on after a stop begins where the mark left it, however far back
// in the cut's history), and each later one as many as the schedule's budget (refresh.refoldBudget)
// holds at the time per end day of the cut's batch before it (refoldBatchDays): the server's
// schedule holds a batch to about 250 ms (refoldBatchBudget), so none holds the locks of the
// project's logged evals for long, and one with no budget folds the pass's batch size in each later
// batch. It stops between two batches for an owed wake (yields), so a pass folds at least one batch
// and a change waits behind one batch rather than the whole refold; the owed pass, which the loop
// starts at once, goes on from where the marks stand, first paints first. That first batch comes
// before the first check because the walks' own writes owe a wake as any change does (yields): a
// check before it would stop the refold of every pass whose walks wrote, and of each pass of the
// run those wakes start, so no batch would fold while the walks have days left. A pass that held
// back or rolled back work for a person's write (yieldToWrite) begins no batch, not even a first
// paint, so the write waits for none of the refold; the pass the write's own change wakes goes on
// with it. It answers whether a mark is left, which only one of those two stops leaves, so no
// RefresherGap paces a refold: every pass runs it once its pages and its read of the figures'
// changes are done (figureChanges), and a pass that builds the walks' batch (refresh's gap pass)
// only once that batch's walks and the figures walk are done too (figuresPass), so a move such a
// pass's pages publish waits behind them.
func (r *refresh) refoldStaleCuts(ctx context.Context) (bool, error) {
	pool := r.store.database.Pool
	rows, err := pool.Query(ctx, `select project_key, repo from eval_figure_cuts_stale order by project_key collate "C", repo collate "C"`)
	if err != nil {
		return false, fmt.Errorf("read the stale cuts of the stored figures: %w", err)
	}
	cuts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (staleCut, error) {
		var cut staleCut
		err := row.Scan(&cut.project, &cut.repo)
		return cut, err
	})
	if err != nil {
		return false, fmt.Errorf("read the stale cuts of the stored figures: %w", err)
	}
	if len(cuts) == 0 {
		return false, nil
	}
	if r.writeYielded {
		return true, nil
	}
	owed, err := owedFirstPaints(ctx, pool)
	if err != nil {
		return false, err
	}
	folded := false
	for _, cut := range owed {
		if folded && r.yields(ctx) {
			return true, nil
		}
		paint, err := FoldFirstPaint(ctx, pool, r.build, cut.project, cut.repo)
		if err != nil {
			return false, err
		}
		if paint.Folded {
			folded = true
			r.walkBuilt++
		}
	}
	for _, cut := range cuts {
		days, foldDays := 1, 1
		for done := false; !done; {
			if folded && r.yields(ctx) {
				return true, nil
			}
			batch, err := r.refoldStaleBatch(ctx, cut, days, foldDays)
			if err != nil {
				return false, err
			}
			folded, done = true, batch.done
			r.walkBuilt++
			switch {
			case batch.painted:
			case batch.fellBack:
				foldDays = refoldBatchDays(foldDays, batch.took, r.refoldBudget, r.batch)
			default:
				days = refoldBatchDays(days, batch.took, r.refoldBudget, r.batch)
			}
		}
	}
	return false, nil
}

// staleBatch is what one batch of a stale cut's refold did (refoldStaleBatch): whether the cut is
// done, its mark cleared or held by no mark any more; whether the batch folded the cut's first
// paint, which its mark owed again, in place of end days of the refold; whether an apply of a
// flip's staged figures left one for a moved day (skipped), and whether it then folded from the
// rows (fellBack); and how long its transaction took, the fold's alone where it fell back.
type staleBatch struct {
	done, painted     bool
	skipped, fellBack bool
	took              time.Duration
}

// refoldStaleBatch is one batch of days end days of the stale cut's refold, in one transaction: it
// reads the cut's mark, folds again the evals it names (every eval where it names none) from the
// newest end day the mark's refold has not folded, or, where it is to begin, from the last end day
// the project's figures are folded through, back towards the cut's first end day (refoldCut), and
// records with the mark where the refold stands, or, once the batch folded the cut's first end
// day, deletes the mark, so a read of the cut reads every eval's stored figures from this commit on
// (figuresThrough). Where the mark owes its first paint (cutMark.owesFirstPaint: a move marked the
// cut again since the pass folded the first paints, or the pass of a new UTC day moved the
// project's figures on), the batch folds that instead (foldFirstPaint), and no end day of the
// refold. Each write of the mark writes it only where its generation is the one the batch read: a
// move, or the boot's rename pass of another process, that marked the cut again since leaves it
// stale, its first paint and its refold to begin again (markStaleCuts), and a batch whose delete so
// takes no mark answers the cut not done, so the refold goes on with the mark that stands. A cut no
// mark holds any more, or of a project none of whose figures are folded, is done. A mark whose
// refold applies a flip's staged figures (cutMark.staged) has the staged figures of those end days
// applied, under the project's figures lock alone, in place of a fold of its rows
// (applyStagedEnds). An apply that leaves a staged figure for a day moved since the rebuild began
// (stagedSkipped), which may be of a cut whose rows no write moved and which no read of the change
// log folds again, commits what it applied, moves the mark on by nothing, and is followed at once
// by a batch that folds from the rows, as a refold batch does, under the locks of the logged evals
// the mark names: the first paint where it owes one, or else foldDays end days from the newest the
// apply had to apply. Its caller sizes foldDays by the time of such folds alone (refoldBatchDays),
// beginning at one end day, as it sizes a refold's batches, since an apply's time per end day says
// nothing of a fold's. It answers what the batch did and how long its transaction took, the fold's
// where it fell back, which sizes the next batch where it folded or applied end days
// (refoldBatchDays), and logs both beside how long it held the locks of the logged evals it folds,
// from their take (lockLogged) to its commit, 0 where it took none: the wait a readings write of
// one of them may have had; of an applied batch, how long it held the figures lock
// (logStagedBatch).
func (r *refresh) refoldStaleBatch(ctx context.Context, cut staleCut, days, foldDays int) (staleBatch, error) {
	batch, err := r.refoldStaleOnce(ctx, cut, days, false)
	if err != nil || !batch.skipped {
		return batch, err
	}
	return r.refoldStaleOnce(ctx, cut, foldDays, true)
}

// refoldStaleOnce is one transaction of refoldStaleBatch, folding from the rows where fromRows is
// set, whatever the mark's staged figures, and counting the statements that read them
// (figureTimes).
func (r *refresh) refoldStaleOnce(ctx context.Context, cut staleCut, days int, fromRows bool) (staleBatch, error) {
	began := time.Now()
	var times figureTimes
	batch := staleBatch{done: true, fellBack: fromRows}
	var first paintBatch
	var last, next, locked time.Time
	var applied *stagedBatch
	if err := r.store.inTx(ctx, "a stale cut's refold", func(tx pgx.Tx) error {
		var err error
		if first, err = firstPaintBatch(ctx, tx, r.build, cut, fromRows); err != nil || !first.held {
			return err
		}
		if first.owed {
			batch.done, batch.painted, batch.skipped = false, true, first.paint.staged.skipped
			return nil
		}
		mark, scope, ok := first.mark, first.scope, first.scoped
		last = scope.through
		if mark.next != nil && mark.next.Before(last) {
			last = measures.Midnight(*mark.next)
		}
		switch {
		case ok && mark.staged != nil:
			applied = &stagedBatch{}
			if next, batch.done, *applied, err = applyStagedEnds(ctx, tx, cut, mark, last, days); err != nil {
				return err
			}
			locked = applied.locked
			if batch.skipped = applied.skipped; batch.skipped {
				batch.done = false
				return nil
			}
		case ok:
			foldCtx := ctx
			if fromRows {
				foldCtx = withFigureTimes(ctx, &times)
			}
			if next, batch.done, locked, err = refoldCut(foldCtx, tx, scope, cut.repo, mark.evals, mark.next, days); err != nil {
				return err
			}
		}
		if batch.done {
			var deleted pgconn.CommandTag
			deleted, err = tx.Exec(ctx, `delete from eval_figure_cuts_stale where project_key = $1 and repo = $2 and generation = $3`,
				cut.project, cut.repo, mark.generation)
			batch.done = deleted.RowsAffected() > 0
		} else {
			_, err = tx.Exec(ctx, `update eval_figure_cuts_stale set next_day = $3 where project_key = $1 and repo = $2 and generation = $4`,
				cut.project, cut.repo, next, mark.generation)
		}
		if err != nil {
			return fmt.Errorf("record the refold of %s's stale cut of %s: %w", cut.project, cut.repo, err)
		}
		return nil
	}); err != nil {
		return staleBatch{}, err
	}
	if batch.painted {
		batch.took = firstPaintCommitted(ctx, r.store.database.Pool, cut, first, began).Transaction
		return batch, nil
	}
	batch.took = time.Since(began)
	held := heldUntil(locked, time.Now())
	if applied != nil {
		logStagedBatch(cut, false, *applied, batch.done, batch.took, held)
		return batch, nil
	}
	args := []any{"project", cut.project, "repo", cut.repo, "from", first.mark.next, "next", next.Format(time.DateOnly), "done", batch.done,
		"transaction_ms", batch.took.Milliseconds(), "locks_held_ms", held.Milliseconds()}
	if fromRows {
		args = append(args, "fell_back", true, "first_end", next.AddDate(0, 0, 1).Format(time.DateOnly), "last_end", last.Format(time.DateOnly),
			"statements", times.reads, "rows", times.rows)
	}
	slog.Info("dispatch: the eval day-row refresher folded a batch of a stale cut of the stored figures", args...)
	return batch, nil
}

// refoldCut folds again, in tx, under scope, the stored figures of scope's project's cut of repo,
// every deploy repository of it, of each eval evals names, or of every eval of the project where
// evals is nil, newest end day first: each range that ends on a day from from, or from the last end
// day scope's figures are folded through where from is nil, back through at most days end days in
// all and to the cut's first end day at most (cutStart), and the day row of every day before one of
// them (buildFigureEnds of the one cut), under the locks of the logged evals among them
// (lockLogged), which every readings write of one takes too. It writes and deletes the stored rows
// of those evals alone, so the stored figures of every other eval of the cut, whose rows no move
// that marked the cut moved, stand as they are. It answers the newest end day it left, whether it
// folded the cut's first end day, and when it took those locks (the zero time where it took none):
// a cut's refold is whole once a run of calls from nil reaches it, so the one call of a transaction
// that passes days past the scope's span folds a cut whole, as a move's own commit could where
// that fits the 2 s a move has to reach every open page. A cut that holds no stored figure and no
// row has nothing to fold. Newest first, every end day after the one it left stands folded from
// the rows that stand once it commits, of which a read reads the stored figures
// (builtCut.refolded): the refold begins at the last end day its project's figures were folded
// through after the move that marked the cut, and the figures walk folds each later one from the
// rows as they then stand (walkFigures).
func refoldCut(ctx context.Context, tx pgx.Tx, scope figureScope, repo string, evals []string, from *time.Time, days int) (next time.Time, done bool, locked time.Time, err error) {
	entries, err := readEntries(ctx, tx, scope.project, evals)
	if err != nil {
		return time.Time{}, false, time.Time{}, err
	}
	if locked, err = lockLogged(ctx, tx, entries); err != nil {
		return time.Time{}, false, time.Time{}, err
	}
	start, err := cutStart(ctx, tx, scope.project, repo)
	if err != nil || start == nil {
		return time.Time{}, err == nil, locked, err
	}
	last := scope.through
	if from != nil && from.Before(last) {
		last = *from
	}
	if last.Before(*start) {
		return last, true, locked, nil
	}
	first := last.AddDate(0, 0, 1-max(days, 1))
	if first.Before(*start) {
		first = *start
	}
	if err := buildFigureEnds(ctx, tx, scope, entriesByID(entries), &repo, evals == nil, endsThrough(first, last)); err != nil {
		return time.Time{}, false, locked, err
	}
	return first.AddDate(0, 0, -1), first.Equal(*start), locked, nil
}

// cutStart is the first end day of project's cut of repo, the last its refold folds, newest end day
// first (refoldCut): the earliest of the first end day of a stored range row of the cut and the day
// after the first day its stored day rows or its rows hold, so the refold deletes every stored
// figure a move left with no row and folds every row the move brought (cutOf: the rows of repo the
// project reads, and its own rows stored under legionfacts.DefaultRepo where repo is its published
// default); nil where none holds one. The stored range rows count apart from the day rows: the
// cut's first paint (foldFirstPaint) deletes the day rows of every day its windows hold that holds
// no row any more, but only the range rows of its own end days, and the refold must still delete
// the rest. Each batch of the refold reads it again, so a write that adds rows before it, which
// folds their figures itself, moves the refold's end with it. One probe of the stored day rows'
// primary key, one of the stored range rows' for each of FigureLengths, the lengths every build
// stores, one of eval_days_window for each key the project reads, and one for its rows under
// legionfacts.DefaultRepo.
func cutStart(ctx context.Context, q delivery.Querier, project, repo string) (*time.Time, error) {
	var first *time.Time
	if err := q.QueryRow(ctx, `
		select least(
			(select min(day) from eval_day_figures where project_key = $1 and repo = $2) + 1,
			(select min(ranged.end_day) from unnest($3::int[]) as length(days) cross join lateral (
				select r.end_day from eval_range_figures r where r.project_key = $1 and r.repo = $2 and r.days = length.days order by r.end_day limit 1
			) ranged),
			(select min(owned.day) from eval_project_owners o cross join lateral (
				select d.day from eval_days d where d.project_key = o.owner and d.listed and d.repo = $2 order by d.day limit 1
			) owned where o.project_key = $1) + 1,
			(select min(d.day) from eval_days d where d.project_key = $1 and d.listed and d.repo = '`+legionfacts.DefaultRepo+`'
				and (select p.repo from eval_project_repos p where p.project_key = $1) = $2) + 1)
	`, project, repo, FigureLengths).Scan(&first); err != nil {
		return nil, fmt.Errorf("read the first end day of %s's cut of %s: %w", project, repo, err)
	}
	if first == nil {
		return nil, nil
	}
	return new(measures.Midnight(*first)), nil
}
