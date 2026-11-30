package evals

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// defaults.go publishes the projects' default repositories (eval_days_defaults, migration
// 20261117100006), the selection every read of a project's day rows makes among the owner keys'
// rows (owners.go): a person's write of a project's default repository
// (PUT /api/v1/projects/{key}/default-repository, projects.default_repo) moves no read until the
// refresher's page that reads it publishes it, and that page's commit makes visible, with the new
// defaults, the marks of the stored cuts it moves, the project's own rows ("") among them, each
// naming the evals whose rows it moved there. Once that commit and its drain have published the
// move, the page folds under the new defaults the first paint of each marked cut whose mark names
// no logged eval, each cut in a transaction of its own (figures.go, foldMarkedFirstPaints). So a
// read in one snapshot answers the old defaults whole, their figures among them, or the new ones
// whole: a read of a first paint of a cut the move marked from the stored figures of its first
// paint once that is folded, after the commit or in the first batch of the pass's refold, and from
// the day rows of the evals the mark names before; a read of an older range from those day rows
// until the stored rows it reads of them are folded again (refoldStaleCuts); and every other eval
// of the cut from its stored figures, whose rows the move did not move. A default moves more than
// its own project's reads: a pull request whose issue is held through a project's default
// repository (a condition of its attribution list, delivery_days.go) counts for that project while
// its default is the pull request's repository and for the repository's other readers otherwise, so
// the move moves what each of them reads. The move rewrites no day row and no member: every owner
// key's rows are written whatever the defaults are, its zero rows from its own first input day on,
// and the published defaults decide who reads them (eval_project_owners).

// The eval tables' lock order. A transaction that takes locks of more than one of these steps
// takes them in this order, and those of one step in the order the step gives, so two writers wait
// for each other in turn and never in a cycle:
//
//  1. The eval locks (lockEvals), one for each key in the order of the keys, before any row lock:
//     the readings and register writes, the seed, the zero fill, and each fold of a logged eval's
//     stored figures in a transaction of its own (lockLogged). The commit of a refresher's page,
//     the transaction of a settings rewrite and the fold of the first paints after them
//     (foldMarkedFirstPaints) take none: the day rows and stored figures they write are of
//     computed evals, whose rows are the refresher's alone. A rebuild's flip takes none either,
//     and writes the stored figures of logged evals too, under the lock of step 5.
//  2. eval_days: its rows, in the byte order of their keys (writeDays); or, in the boot's rename
//     pass, the whole table in share row exclusive mode, before any other lock of the pass's line
//     of the eval tables (store's repoRenameLines).
//  3. eval_day_owners: the change trigger of eval_days writes a key's row in the statement that
//     writes the key's day rows (migration 20261117100014), a rebuild's stage writes rows with no
//     day row (recordOwners), and the rename pass writes them behind eval_days' lock.
//  4. eval_day_members and eval_days_owed, in either order: only the refresher, whose lease runs
//     one pass at a time, and the rename pass, behind eval_days' lock, write them.
//  5. The stored figures (eval_range_figures, eval_day_figures) of a project and the end days of
//     them queued for the rebuild that is building (eval_rebuild_reverify, family `figures`):
//     first the project's figures lock (lockProjectFigures), held to the commit, and then its
//     stored rows and queued end days. Every writer of the stored figures takes it before its first
//     stored row of the project (writeFigures, figurePlan.foldAndWrite), a rebuild's flip takes it
//     for every project it staged figures of before its first (flipStatements), and the queue's
//     trigger takes it before each end day it queues, whoever queues it (migration
//     20261120072042), the rebuild's own queue of the days it builds again (queueFigureEnds)
//     among them. Only transactions of the refresher take the lock of more than one project, such
//     as a page's commit, the flip and the rebuild's queue.
//  6. eval_days_defaults, in the byte order of its keys, each row a transaction moves locked before
//     it writes any: publishDefaults locks every published row (readPublishedDefaults), and the
//     rename pass those of every pair's old name in one statement (store's lockRenamedDefaults).
//     The pass takes them right after eval_days' own lock, ahead of its owner and member writes:
//     behind that lock no writer of day rows holds a row of steps 3 or 4, and a rebuild's stage,
//     which writes owner rows with no day row, takes no default, so neither waits on the pass in a
//     cycle.
//  7. eval_figure_cuts_stale, in the byte order of its keys (markStaleCuts, markRenamedCuts). The
//     rename pass writes its marks, of every pair in one statement, right after the defaults' lock
//     and so ahead of its owner and member writes too, as step 6 says: a rebuild's stage writes no
//     mark either.
//
// The writers that take more than one step take them in that order: a readings write its eval's
// lock, its day rows and its eval's stored figures, and, past inlineFoldDaySeries, the marks of the
// cuts its rows reach after those figures (1, 2, 5, 7: foldWrittenPaints); a register write its
// eval's lock, the day rows it relists and, where it moves a logged eval's fold key, the marks of
// the eval's cuts (1, 2, 7); the zero fill its evals' locks, their rows and their stored figures
// (1, 2, 5); the commit of a page the rows, owner rows and members of its spans, then their stored
// figures, then the defaults and the marks of the move it publishes (2 to 7); the transaction of a
// settings rewrite its rows, owner rows and members and then its marks, and no stored figure (2
// to 4, 7); the fold of the first paints after a commit, a stale cut's first-paint batch
// (FoldFirstPaint) and each other batch of its refold the locks of the logged evals they fold, the
// stored figures of the cut and then its mark (1, 5, 7); a batch of a figures walk the locks of
// the project's logged evals and then its stored figures (1, 5); a rebuild's flip its day rows,
// owner rows and members and then its stored figures (2 to 5); and the rename pass steps 2, 6, 7,
// 3 and 4, as steps 6 and 7 say.
//
// So no two of them wait for each other in a cycle. At step 5 the figures lock lets one open
// transaction at a time hold a project's stored rows or queued end days, and one that waits for it
// holds no row or end day of the project, nor any lock of steps 6 or 7; and no two transactions
// that take the locks of more than one project run at once, since only the refresher's do, one pass
// at a time. The rebuild takes end days it has folded again off its queue with no lock, in
// transactions that take no lock a writer of the stored figures holds, so an insert of such an end
// day waits only for that transaction's commit. A readings write past inlineFoldDaySeries and the
// refresher's fold of a first paint of one of its cuts, of another eval's rows, both write the
// stored figures and then a mark of the cut, so neither holds a mark while it waits for the
// figures lock the other holds.

// defaultsMove is what a page publishes of the projects' default repositories (syncDefaults):
// every project's default repository as it stands (live, by project), the projects whose published
// default it moves (moved, in key order), and the project whose published default is the deploy
// repository the delivery settings name (judging: the project whose evals DeployRepoEvals reads
// for that repository) before and after it, "" for none.
type defaultsMove struct {
	live              map[string]string
	moved             []string
	deployRepo        string
	judgingWas, judge string
}

// syncDefaults reads the projects' default repositories and the published ones, and where they
// differ records in w what the page's commit publishes (publishDefaults). One statement, which
// reads every project's row and the deploy repository of the delivery settings
// (delivery_settings.deploy_repo), by which judgingProject names the judging project, not the one
// the day rows stand built under (DeployRepoIn), which lags it until the refresher's rewrite of a
// settings change commits.
func (r *refresh) syncDefaults(ctx context.Context, w *pageWork) error {
	pool := r.store.database.Pool
	live, published := map[string]string{}, map[string]string{}
	rows, err := pool.Query(ctx, `
		select 'live', key, default_repo from projects where default_repo is not null
		union all
		select 'published', project_key, repo from eval_days_defaults
		union all
		select 'deploy', '', deploy_repo from delivery_settings where singleton
	`)
	if err != nil {
		return fmt.Errorf("read the projects' default repositories: %w", err)
	}
	var side, project, repo, deployRepo string
	if _, err := pgx.ForEachRow(rows, []any{&side, &project, &repo}, func() error {
		switch side {
		case "live":
			live[project] = repo
		case "published":
			published[project] = repo
		default:
			deployRepo = repo
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read the projects' default repositories: %w", err)
	}
	var moved []string
	for _, project := range slices.Sorted(maps.Keys(live)) {
		if was, held := published[project]; !held || was != live[project] {
			moved = append(moved, project)
		}
	}
	for _, project := range slices.Sorted(maps.Keys(published)) {
		if _, held := live[project]; !held {
			moved = append(moved, project)
		}
	}
	if len(moved) == 0 {
		return nil
	}
	slices.Sort(moved)
	w.defaults = &defaultsMove{
		live: live, moved: moved, deployRepo: deployRepo,
		judgingWas: judgingProject(published, deployRepo), judge: judgingProject(live, deployRepo),
	}
	return nil
}

// judgingProject is the one project of defaults (default repository by project) whose default is
// deployRepo, compared without case as DeployRepoEvals compares it, "" where none or more than one
// is, or no deploy repository is set.
func judgingProject(defaults map[string]string, deployRepo string) string {
	var judges []string
	for project, repo := range defaults {
		if deployRepo != "" && strings.EqualFold(repo, deployRepo) {
			judges = append(judges, project)
		}
	}
	if len(judges) != 1 {
		return ""
	}
	return judges[0]
}

// publishDefaults publishes, in tx, the page's commit, the default repositories move holds: every
// project's published default replaced by the one it stands at, every published row locked first
// in the byte order of its key (readPublishedDefaults); then, for each project the move moves, one
// eval_days change of no eval under that project (delivery.EvalDaysWrittenByDefaults); each cut
// the move moves rows into or out of marked stale, naming the evals whose rows it moved
// (staleMarksOf, markStaleCuts); and, where the judging project moved (judgingProject), one more
// change under the deploy repository (delivery.JudgingMoved). It takes the defaults' locks and
// then the marks', and no eval lock, in the eval tables' lock order, and folds no first paint:
// the page folds those of the cuts it marks once the commit and its drain have published the
// move, each cut in a transaction of its own (commitPage, foldMarkedFirstPaints). The
// projects it moves are those whose own default it moves, and every project whose owner keys
// (eval_project_owners, with whether it reads each through the repository) the new defaults move,
// read in tx before and after the write: a default move moves the readers of every key a list of
// which holds a condition of the moved project, whatever their own defaults. The cuts it moves of
// a project are those of its old and its new published default, whose cut holds its own rows
// stored under legionfacts.DefaultRepo (cutOf), where its own default moves, and, for each owner
// key it gains, loses or reads otherwise through the repository, that of the key's repository and
// the project's own rows (""), each of which folds the key's rows (noteMovedCuts). It folds the
// history of none of them: on the farm at ten times INFRA's rate, Postgres just restarted, the fold
// of the project's own rows over every day of its delivery evals that the commit made before took
// 3.45 s of the 3.9 s from the PUT to the commit, past R14's 2 s, and at INFRA's size the two
// defaults' cuts hold about 290,000 range rows. Of those cuts the marks name the evals that hold
// its rows under legionfacts.DefaultRepo, 6 of INFRA's 40, and those of the owner keys it gains or
// loses, and every other eval's stored figures of them stand, read as they are meanwhile. Every
// write of the commit lands together, so a read answers the old defaults and figures or the new
// ones, and a first paint of a cut the move marked from the day rows of the evals its mark names
// until the fold after the commit or the pass's refold has folded it. The refresher's pass whose
// page commits the move folds each marked cut again once the work of the pass before its refold is
// done, its pages, and, in a pass that builds the gap's batch of the walks, that batch and the
// figures walk's too (refresh): first each first paint still owed, and then the rest of the marked
// evals, newest end day first, batch after batch, each in a short transaction of its own
// (refoldStaleCuts). It answers what the commit published, which the page logs once it commits
// (movePublished.log), and the marks it wrote, whose cuts' first paints the page folds after its
// drain.
func publishDefaults(ctx context.Context, tx pgx.Tx, move *defaultsMove) (movePublished, error) {
	projects := slices.AppendSeq(make([]string, 0, len(move.live)), maps.Keys(move.live))
	slices.Sort(projects)
	repos := make([]string, len(projects))
	for i, project := range projects {
		repos[i] = move.live[project]
	}
	was, err := readPublishedDefaults(ctx, tx)
	if err != nil {
		return movePublished{}, err
	}
	before, err := readOwnerPairs(ctx, tx)
	if err != nil {
		return movePublished{}, err
	}
	// projects is never nil, so a move that clears the last default deletes every published one:
	// a nil slice would be sent as null, `project_key = any(null)` is null, and the delete would
	// take none.
	if _, err := tx.Exec(ctx, `delete from eval_days_defaults where not (project_key = any($1))`, projects); err != nil {
		return movePublished{}, fmt.Errorf("publish the default repositories: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into eval_days_defaults (project_key, repo)
		select given.project_key, given.repo from unnest($1::text[], $2::text[]) as given(project_key, repo)
		join projects p on p.key = given.project_key
		order by given.project_key collate "C"
		on conflict (project_key) do update set repo = excluded.repo where eval_days_defaults.repo is distinct from excluded.repo
	`, projects, repos); err != nil {
		return movePublished{}, fmt.Errorf("publish the default repositories: %w", err)
	}
	after, err := readOwnerPairs(ctx, tx)
	if err != nil {
		return movePublished{}, err
	}
	moved := slices.Clone(move.moved)
	for project := range maps.Keys(before) {
		if !maps.Equal(before[project], after[project]) {
			moved = append(moved, project)
		}
	}
	for project := range maps.Keys(after) {
		if _, held := before[project]; !held {
			moved = append(moved, project)
		}
	}
	slices.Sort(moved)
	moved = slices.Compact(moved)
	cuts := map[staleCut]*movedCut{}
	for _, project := range moved {
		if _, err := tx.Exec(ctx, `select delivery_change_log_pending($1, $2, $3, null, null, null)`,
			delivery.ChangeKindEvalDays, delivery.EvalDaysWrittenByDefaults, project); err != nil {
			return movePublished{}, fmt.Errorf("log the default repository %s publishes: %w", project, err)
		}
		noteMovedCuts(cuts, project, was[project], move.live[project], before[project], after[project])
	}
	marks, err := staleMarksOf(ctx, tx, cuts)
	if err != nil {
		return movePublished{}, err
	}
	written, err := markStaleCuts(ctx, tx, marks)
	if err != nil {
		return movePublished{}, err
	}
	published := movePublished{projects: len(moved), cuts: len(marks), marked: written}
	for _, evals := range marks {
		published.evals += len(evals)
	}
	if move.judgingWas != move.judge {
		if _, err := tx.Exec(ctx, `select delivery_change_log_pending($1, $2, $3, $4, null, null)`,
			delivery.ChangeKindEvalDays, delivery.EvalDaysWrittenByDefaults, move.deployRepo, delivery.DefaultsJudgingRef); err != nil {
			return movePublished{}, fmt.Errorf("log the change of the project whose published default is the deploy repository: %w", err)
		}
	}
	return published, nil
}

// movePublished is what the commit of a move of the default repositories did (publishDefaults):
// how many projects it moved, how many cuts it marked stale and how many evals the marks name in
// all, and the marks it wrote (markStaleCuts), whose cuts' first paints the page folds after the
// commit and its drain (foldMarkedFirstPaints).
type movePublished struct {
	projects, cuts, evals int
	marked                map[staleCut]cutMark
}

// log logs the commit of a move, whose transaction began at began and committed at committed:
// beside the counts, how long the transaction took. The fold of the first paints after it logs
// each first paint it folds (logFirstPaint).
func (p movePublished) log(began, committed time.Time) {
	slog.Info("dispatch: the eval day-row refresher published a move of the default repositories", "projects", p.projects, "cuts_marked", p.cuts,
		"evals", p.evals, "transaction_ms", committed.Sub(began).Milliseconds())
}

// markedPaints is how many first paints foldMarkedFirstPaints folded, and how long the fold took
// as its caller timed it (rewriteTimes).
type markedPaints struct {
	folded int
	took   time.Duration
}

// foldMarkedFirstPaints folds, as the pass's build (r.build), the first paints of the cuts of
// marked, the marks a commit wrote (markStaleCuts), in the key order of the cuts
// (compareStaleCuts), once that commit and its drain have published what it wrote (commitPage
// after publishDefaults, rewriteSettings): each cut in a transaction of its own on the store's pool
// (foldMarkedFirstPaint), which reads the cut's mark again and folds its first paint where the
// mark owes one and names only computed evals. paintOf selects the end days and day rows to fold:
// the settings rewrite also folds the day rows back to the paint's reach (paintReached).
//
// It takes no eval lock: computed evals need none under the refresher's lease. A cut whose mark
// names a logged eval, explicitly or by naming every eval, is left owed: the pass's refold folds it
// under the logged evals' locks before any other batch (refoldStaleCuts, FoldFirstPaint), and a
// read folds the marked evals' day rows until then. It stops after a fold where a wake is owed
// (duty.WakeOwed), so a change saved meanwhile waits behind one cut's fold, not all of them, and
// the pass's refold, which folds owed first paints first, folds the rest. Its folds are not the
// walks' (refresh.walkBuilt): a page's own change, once drained, wakes the loop, and a fold counted
// there would let that wake stop a pass's walks before their first write (refresh.yields). It
// answers how many first paints it folded.
func (r *refresh) foldMarkedFirstPaints(ctx context.Context, marked map[staleCut]cutMark, paintOf func(time.Time) figureEnds) (markedPaints, error) {
	var paints markedPaints
	for _, cut := range slices.SortedFunc(maps.Keys(marked), compareStaleCuts) {
		paint, err := foldMarkedFirstPaint(ctx, r.store.database.Pool, r.build, cut, paintOf)
		if err != nil {
			return markedPaints{}, err
		}
		if !paint.Folded {
			continue
		}
		paints.folded++
		if duty.WakeOwed(ctx) {
			break
		}
	}
	return paints, nil
}

// foldMarkedFirstPaint is foldMarkedFirstPaints' fold of one cut, in a transaction of its own on
// pool: it reads the cut's mark and its project's scope, and folds nothing where no mark holds the
// cut, its project's figures are folded nowhere (readFigureScope) or the mark owes no first paint
// (cutMark.owesFirstPaint); it reads the evals the mark names, every eval of the project where it
// names none, and folds nothing where one of them is logged; otherwise it folds the first paint
// paintOf selects of the scope's last end day (foldPaintOf), which records it with the mark only
// where the mark's generation is still the one it read, commits, and logs the fold as a batch of
// the refold logs a first paint (logFirstPaint). It answers what it folded.
func foldMarkedFirstPaint(ctx context.Context, pool *store.Pool, build string, cut staleCut, paintOf func(time.Time) figureEnds) (FirstPaint, error) {
	began := time.Now()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return FirstPaint{}, fmt.Errorf("begin the first paint of %s's stale cut of %s: %w", cut.project, cut.repo, err)
	}
	defer tx.Rollback(ctx)
	mark, held, err := readCutMark(ctx, tx, cut)
	if err != nil || !held {
		return FirstPaint{}, err
	}
	scope, ok, err := readFigureScope(ctx, tx, build, cut.project)
	if err != nil || !ok || !mark.owesFirstPaint(scope) {
		return FirstPaint{}, err
	}
	entries, err := readEntries(ctx, tx, cut.project, mark.evals)
	if err != nil {
		return FirstPaint{}, err
	}
	if slices.ContainsFunc(entries, func(entry Entry) bool { return !entry.Definition.Computed() }) {
		return FirstPaint{}, nil
	}
	paint, err := foldPaintOf(ctx, tx, scope, cut, mark, entries, paintOf(scope.through))
	if err != nil {
		return FirstPaint{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return FirstPaint{}, fmt.Errorf("commit the first paint of %s's stale cut of %s: %w", cut.project, cut.repo, err)
	}
	paint.Transaction = time.Since(began)
	logFirstPaint(cut, paint)
	return paint, nil
}

// movedCut is what a move of the default repositories moves of one cut of a project's stored
// figures (noteMovedCuts): the project's own rows stored under legionfacts.DefaultRepo, where its
// published default moves to or from the cut's repository (ownDefault), and the rows of each owner
// key whose reading by the project it moves (owners).
type movedCut struct {
	ownDefault bool
	owners     map[string]bool
}

// noteMovedCuts records in cuts the cuts of project's stored figures a move of the default
// repositories moves (publishDefaults), and what it moves of each, its published default moving
// from was to now ("" for none) and the owner keys it reads, with whether through the repository,
// from before to after: the cuts of was and of now where they differ, which hold its own rows
// stored under legionfacts.DefaultRepo (cutOf), and, for each owner key it gains, loses or reads
// otherwise, the cut of the key's repository, which folds the key's rows of that repository (an
// owner key's rows are of its own repository, OwnerKey), and the project's own cut (""), which
// folds the key's all-repositories rows.
func noteMovedCuts(cuts map[staleCut]*movedCut, project, was, now string, before, after map[string]bool) {
	cut := func(repo string) *movedCut {
		key := staleCut{project: project, repo: repo}
		if cuts[key] == nil {
			cuts[key] = &movedCut{owners: map[string]bool{}}
		}
		return cuts[key]
	}
	if was != now {
		for _, repo := range []string{was, now} {
			if repo != "" {
				cut(repo).ownDefault = true
			}
		}
	}
	for _, pairs := range []map[string]bool{before, after} {
		for owner := range pairs {
			viaBefore, readBefore := before[owner]
			viaAfter, readAfter := after[owner]
			if readBefore && readAfter && viaBefore == viaAfter {
				continue
			}
			if repo, _, _, ok := parseOwner(owner); ok {
				cut(repo).owners[owner] = true
				cut("").owners[owner] = true
			}
		}
	}
}

// staleMarksOf reads in tx, the commit of the move, the evals whose rows the move moves in each
// of cuts (noteMovedCuts), from the rows stored as it commits, so an eval whatever its name or
// kind is named once it holds such a row, a new eval among them: of a cut the project's published
// default moves to or from, each of the project's evals that holds a listed row under
// legionfacts.DefaultRepo (DefaultRowEvalsQuery); and of a cut whose owner keys it moves, each of
// the project's evals of a slug a listed row of one of those keys holds (ownerEvalsQuery, asReader).
// It answers each cut's ids in byte order, and leaves out a cut that holds no row the move moved,
// whose stored figures stand. The reads are bounded by eval_days' indexes, inside R14's 2 s: the
// first one range of eval_days_window for each project whose default moves, every listed row it
// holds under legionfacts.DefaultRepo (at INFRA's size, 21,993 rows of 6 of its 40 evals); the
// second a walk of each owner key's eval ids through eval_days_stamps, one probe for each eval of
// it and one past the last, in statements of at most statementBytes.
func staleMarksOf(ctx context.Context, tx pgx.Tx, cuts map[staleCut]*movedCut) (map[staleCut][]string, error) {
	var projects, owners []string
	for cut, moved := range cuts {
		if moved.ownDefault && !slices.Contains(projects, cut.project) {
			projects = append(projects, cut.project)
		}
		for owner := range moved.owners {
			if !slices.Contains(owners, owner) {
				owners = append(owners, owner)
			}
		}
	}
	defaultRows := map[string][]string{}
	if len(projects) > 0 {
		rows, err := tx.Query(ctx, DefaultRowEvalsQuery, projects)
		if err != nil {
			return nil, fmt.Errorf("read the evals of %v that hold rows under %s: %w", projects, legionfacts.DefaultRepo, err)
		}
		var project, evalID string
		if _, err := pgx.ForEachRow(rows, []any{&project, &evalID}, func() error {
			defaultRows[project] = append(defaultRows[project], evalID)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the evals of %v that hold rows under %s: %w", projects, legionfacts.DefaultRepo, err)
		}
	}
	ownerRows := map[string][]string{}
	slices.Sort(owners)
	for chunk := range statementChunks(owners, paramBytes(1), textBytes) {
		rows, err := tx.Query(ctx, ownerEvalsQuery, chunk)
		if err != nil {
			return nil, fmt.Errorf("read the evals of %d owner keys a move of the default repositories moves: %w", len(chunk), err)
		}
		var owner, evalID string
		if _, err := pgx.ForEachRow(rows, []any{&owner, &evalID}, func() error {
			ownerRows[owner] = append(ownerRows[owner], evalID)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the evals of %d owner keys a move of the default repositories moves: %w", len(chunk), err)
		}
	}
	marks := map[staleCut][]string{}
	for cut, moved := range cuts {
		evals := map[string]bool{}
		if moved.ownDefault {
			for _, evalID := range defaultRows[cut.project] {
				evals[evalID] = true
			}
		}
		for owner := range moved.owners {
			for _, evalID := range ownerRows[owner] {
				evals[asReader(owner, cut.project, evalID)] = true
			}
		}
		if len(evals) > 0 {
			marks[cut] = slices.Sorted(maps.Keys(evals))
		}
	}
	return marks, nil
}

// DefaultRowEvalsQuery reads the evals of each project $1 names that hold a listed row stored
// under legionfacts.DefaultRepo, each row a project and one of its evals: the evals a move of the
// project's published default names in the cuts of the two defaults (staleMarksOf), the evals the
// boot's rename pass names in the cuts of a renamed default, which its statement reads with the
// same predicate (store's markRenamedCuts, which cannot import this package), and the bench's k16
// fallback marks its default's cut with, as a move of that default marks it. One range of
// eval_days_window (project_key, repo, day) for each project, bounded by its key and that
// repository, every row of which it reads.
const DefaultRowEvalsQuery = `
	select distinct d.project_key, d.eval_id from eval_days d
	where d.project_key = any($1::text[]) and d.repo = '` + legionfacts.DefaultRepo + `' and d.listed
`

// ownerEvalsQuery reads the evals of each owner key $1 names that hold a listed row (staleMarksOf):
// for each key, a walk of its eval ids through eval_days_stamps (project_key, eval_id, writer, day),
// each probe the first listed row of the key after the eval before, so one probe for each eval of
// the key and one past its last, rather than every row of it.
const ownerEvalsQuery = `
	select o.owner, held.eval_id
	from unnest($1::text[]) as o(owner)
	cross join lateral (
		with recursive held(eval_id) as (
			(select e.eval_id from eval_days e where e.project_key = o.owner and e.listed order by e.eval_id limit 1)
			union all
			select (select e.eval_id from eval_days e where e.project_key = o.owner and e.listed and e.eval_id > held.eval_id order by e.eval_id limit 1)
			from held where held.eval_id is not null
		)
		select eval_id from held where eval_id is not null
	) held
`

// readPublishedDefaults reads in q every project's published default repository, by project: a
// project that publishes none is in none. It reads them for update, in the byte order of their
// keys, so in a transaction it holds the lock of every published row from then on, before the
// transaction writes one: publishDefaults' place for them in the eval tables' lock order.
func readPublishedDefaults(ctx context.Context, q delivery.Querier) (map[string]string, error) {
	rows, err := q.Query(ctx, `select project_key, repo from eval_days_defaults order by project_key collate "C" for update`)
	if err != nil {
		return nil, fmt.Errorf("read the published default repositories: %w", err)
	}
	published := map[string]string{}
	var project, repo string
	if _, err := pgx.ForEachRow(rows, []any{&project, &repo}, func() error {
		published[project] = repo
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the published default repositories: %w", err)
	}
	return published, nil
}

// readOwnerPairs reads in q the owner keys each project reads under the published defaults, with
// whether it reads each through the repository (eval_project_owners, less each project's own key),
// by project: a project that reads none is in none.
func readOwnerPairs(ctx context.Context, q delivery.Querier) (map[string]map[string]bool, error) {
	rows, err := q.Query(ctx, `select project_key, owner, via from eval_project_owners where owner <> project_key`)
	if err != nil {
		return nil, fmt.Errorf("read the owner keys each project reads: %w", err)
	}
	pairs := map[string]map[string]bool{}
	var project, owner string
	var via bool
	if _, err := pgx.ForEachRow(rows, []any{&project, &owner, &via}, func() error {
		if pairs[project] == nil {
			pairs[project] = map[string]bool{}
		}
		pairs[project][owner] = via
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the owner keys each project reads: %w", err)
	}
	return pairs, nil
}
