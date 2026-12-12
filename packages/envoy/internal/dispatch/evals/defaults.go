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
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// defaults.go publishes the projects' default repositories (eval_days_defaults, migration
// 20261117100006), the selection every read of a project's day rows makes among the owner keys'
// rows (owners.go): a person's write of a project's default repository
// (PUT /api/v1/projects/{key}/default-repository, projects.default_repo) moves no read until the
// refresher's page that reads it publishes it, in that page's commit, so a read in one snapshot
// answers the old defaults whole or the new ones whole. A default moves more than its own project's
// reads: a pull request whose issue is held through a project's default repository (a condition of
// its attribution list, delivery_days.go) counts for that project while its default is the pull
// request's repository and for the repository's other readers otherwise, so the move moves what
// each of them reads. The move rewrites no day row and no member: every owner key's rows are
// written whatever the defaults are, its zero rows from its own first input day on, and the
// published defaults decide who reads them (eval_project_owners).

// The eval tables' lock order. A transaction that takes locks of more than one of these steps
// takes them in this order, and those of one step in the order the step gives, so two writers wait
// for each other in turn and never in a cycle:
//
//  1. The eval locks (lockEvals), one for each key in the order of the keys, before any row lock:
//     the readings and register writes, the seed and the zero fill. The commit of a refresher's
//     page and the transaction of a settings rewrite take none: the day rows they write are of
//     computed evals, whose rows are the refresher's alone.
//  2. eval_days: its rows, in the byte order of their keys (writeDays); or, in the boot's rename
//     pass, the whole table in share row exclusive mode, before any other lock of the pass's line
//     of the eval tables (store's repoRenameLines).
//  3. eval_day_owners: the change trigger of eval_days writes a key's row in the statement that
//     writes the key's day rows (migration 20261117100014), a rebuild's stage writes rows with no
//     day row (recordOwners), and the rename pass writes them behind eval_days' lock.
//  4. eval_day_members and eval_days_owed, in either order: only the refresher, whose lease runs
//     one pass at a time, and the rename pass, behind eval_days' lock, write them.
//  5. eval_days_defaults, in the byte order of its keys, each row a transaction moves locked before
//     it writes any: publishDefaults locks every published row (readPublishedDefaults), and the
//     rename pass those of every pair's old name in one statement (store's lockRenamedDefaults).
//     The pass takes them right after eval_days' own lock, ahead of its owner and member writes:
//     behind that lock no writer of day rows holds a row of steps 3 or 4, and a rebuild's stage,
//     which writes owner rows with no day row, takes no default, so neither waits on the pass in a
//     cycle.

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
// eval_days change of no eval under that project (delivery.EvalDaysWrittenByDefaults); and, where
// the judging project moved (judgingProject), one more change under the deploy repository
// (delivery.JudgingMoved). It takes the defaults' locks, and no eval lock, in the eval tables'
// lock order. The projects it moves are those whose own default it moves, and every project whose
// owner keys (eval_project_owners, with whether it reads each through the repository) the new
// defaults move, read in tx before and after the write: a default move moves the readers of every
// key a list of which holds a condition of the moved project, whatever their own defaults. Every
// write of the commit lands together, so a read answers the old defaults or the new ones. It
// answers how many projects the commit moved, which the page logs once it commits
// (movePublished.log).
func publishDefaults(ctx context.Context, tx pgx.Tx, build string, move *defaultsMove) (movePublished, error) {
	projects := slices.AppendSeq(make([]string, 0, len(move.live)), maps.Keys(move.live))
	slices.Sort(projects)
	repos := make([]string, len(projects))
	for i, project := range projects {
		repos[i] = move.live[project]
	}
	if _, err := readPublishedDefaults(ctx, tx); err != nil {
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
	for _, project := range moved {
		if _, err := tx.Exec(ctx, `select delivery_change_log_pending($1, $2, $3, null, null, null)`,
			delivery.ChangeKindEvalDays, delivery.EvalDaysWrittenByDefaults, project); err != nil {
			return movePublished{}, fmt.Errorf("log the default repository %s publishes: %w", project, err)
		}
	}
	if move.judgingWas != move.judge {
		if _, err := tx.Exec(ctx, `select delivery_change_log_pending($1, $2, $3, $4, null, null)`,
			delivery.ChangeKindEvalDays, delivery.EvalDaysWrittenByDefaults, move.deployRepo, delivery.DefaultsJudgingRef); err != nil {
			return movePublished{}, fmt.Errorf("log the change of the project whose published default is the deploy repository: %w", err)
		}
	}
	return movePublished{projects: len(moved)}, nil
}

// movePublished is what the commit of a move of the default repositories did (publishDefaults):
// how many projects it moved.
type movePublished struct {
	projects int
}

// log logs the commit of a move, whose transaction began at began and committed at committed:
// beside the count, how long the transaction took.
func (p movePublished) log(began, committed time.Time) {
	slog.Info("dispatch: the eval day-row refresher published a move of the default repositories", "projects", p.projects,
		"transaction_ms", committed.Sub(began).Milliseconds())
}

// readPublishedDefaults reads in q every project's published default repository, by project: a
// project that publishes none is in none. It reads them for update, in the byte order of their
// keys, so in a transaction it holds the lock of every published row from then on, before the
// transaction writes one: publishDefaults' place for them in the eval tables' lock order.
func readPublishedDefaults(ctx context.Context, q store.Queryer) (map[string]string, error) {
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
func readOwnerPairs(ctx context.Context, q store.Queryer) (map[string]map[string]bool, error) {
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
