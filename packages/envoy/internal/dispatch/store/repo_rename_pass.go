package store

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The rename pass writes the new name of each rename pair (RepoRename) in place of its old name,
// in every stored repository field of Dispatch but those it never writes (below). The boot runs
// it once before it serves (cmd/dispatch/main.go). Writers that use refs.Renames store the new
// name from then on. Delivery intake and reconcile can still use the old name until the pass
// rewrites their settings. A previous release can also write an old name during a roll.
//
// The fields are the lines of repoRenameLines, read from the schema, and the pass writes them in
// that order. Each line is one transaction, so a line that fails leaves the lines before it
// written and does not stop the lines after it. A field matches by one of five rules:
//
//   - a name matches when its lower case is the pair's old name, and the pass writes the new
//     name;
//   - a URL matches by RepoURLRule, and the pass writes the new owner/name in place of the old
//     one and keeps every other character;
//   - a token of delivery_reconcile_progress.scope matches the old name, in any case, after the
//     start, a space, `=` or `,` and before the end, a space or `,`. That is how delivery's
//     searchProgressScope and runsProgressScope write a repository into a scope;
//   - a run step's name in delivery_reconcile_progress.step matches when it begins `runs/`,
//     `backfill/` or `reverts/` and ends with `/` and the old name, in any case, and the pass
//     writes the new name in place of that end. That is how delivery's repoStep names one
//     repository's run step and its reverts' search step;
//   - a pull request's name, owner/repo#n, matches when the part before `#` is the old name, in
//     any case, and the pass writes the new name in place of that part and keeps the number. That
//     is how the record of production events names each pull request a row ships or blames
//     (production_events.pull_requests), and, after `revert:`, a revert row's source_ref.
//
// Beside those fields the pass writes only the stale marks of the eval figures' cuts a rename
// moves (markRenamedCuts), and the generation and due time of a read owed the merge window that it
// folds into another (below). It writes no other column, updated_at included, and appends no
// event. It never writes repo_projects, the event log, the text of documents, comments, asks and
// messages, the reference tables read from that text (refs, block_refs, graph_edges),
// architecture_snapshots.files, a daemon's own readings (legion_current, legion_observations),
// the results of spec checks (spec_check_results), github_rate_limits, whose scope names no
// repository, or the head repository and the cited issues of a pull request's texts
// (pull_request_texts.head_repo and .cited_issues). A row of spec_check_results is the record of
// one CI run, with its repository as the run's results token named it, or as Dispatch's read of a
// CI-results run read it from GitHub, which the row's in-toto statement holds too: nothing updates
// or deletes such a row, and no read selects or compares by its repository column. The record of
// Dispatch's own read of a CI-results run (spec_check_run_reads) is written, since its repository
// is its key (its line, below). No statement of the server writes a pull_request_texts row, and the
// table's trigger (pull_request_texts_keys) sets cited_issues from the row's body again at each
// insert and update, so a write of that column would not hold. A texts row's repo follows its head
// row's new name through its foreign key (on update cascade). Nor does it write the one
// delivery_settings row, which only the release before this one reads and that release's own pass
// writes at its boot; nor the eval registry's rows built from the fields it writes: the
// repositories of the day rows and their members (eval_days and eval_day_members, repo), the
// stored figures (eval_range_figures and eval_day_figures, repo and deploy_repo), the settings the
// release before records the rows built under (eval_days_settings) and a rebuild's staged rows,
// which the refresher builds again from the renamed fields once their changes wake it; nor the
// eval readings' attributes (eval_readings), which hold what their writers sent, and the logged
// evals' day rows kept from them. The deploy repository of the day rows and their members
// (deploy_repo) and the repository of the rule they stand built under (eval_days_rules.repo) it
// writes, with the owner keys (repoRenameLines).
//
// A line whose table has a key with the repository in it can meet a collision: the new name gives
// a row the key of another row. Two keys are equal when their repository is equal in lower case.
// The row under the new name stays, and the pass deletes the row under the old name and logs its
// key. Where two rows under the old name meet, the row whose repository sorts first stays and is
// then written. A read owed the merge window (pull_request_link_reads) is the one exception: the
// pass folds the row under the old name into the row under the new name, which stays with a new
// generation and the sooner due time of the two, and counts the row among those it wrote, not
// those it deleted.

// repoRenameLockNamespace is the first key of the transaction advisory lock each line of the pass
// takes ("RNAM"), with 0 as its second key. Two processes that boot at once take turns on each
// line, and the second finds no field left to write. It is the two-key form, which Postgres keeps
// apart from the single-key locks. The other first keys of the two-key space are the copy locks'
// (docs.copiedAsksLockNamespace), the owner locks' (OwnerLockNamespace), the owner lock gate's
// (OwnerLockGateNamespace), the loop leases' (duty.leaseNamespace), the test hooks' (the api
// package's testHookLockNamespace), a conditional edit's admission's
// (docs.conditionalEditQueueLockNamespace), the issue dependencies' (api's
// lockProjectIssueDependencies) and the deployment's own issue dependencies' (api's
// lockDeploymentIssueDependencies), none of them this one.
const repoRenameLockNamespace int32 = 0x524E414D

// repoRenameLockTimeout is how long a statement of the pass waits for a lock: the advisory lock
// of a line that another process is writing, the table lock a line takes first
// (repoRenameLine.lock) while a writer of that table runs, or a row that a request holds. A line
// that waits longer fails and is logged, and the next boot writes it.
const repoRenameLockTimeout = `set local lock_timeout = '5s'`

// repoRenamesLeftTimeout bounds each count of the rows left on an old name, the one before the
// lines and the one after them. The count has a bound of its own, which the end of the pass's
// bound does not end, so a pass whose lines ran out of time still says how much they left. The
// count is one statement over the pass's tables.
const repoRenamesLeftTimeout = 10 * time.Second

type RepoRenamePass struct {
	Pairs int
	// Rows is the number of field values the pass wrote: the sum of the rows of each field's
	// INFO line. Deleted is the number of rows it deleted because the new name already had a
	// row with their key.
	Rows, Deleted int64
	// Failures is the number of lines that failed, plus one when the count of the rows left
	// failed. The boot adds one more when its read of the pairs failed.
	Failures int
	// Left is the number of rows that name an old name in a field of the pass after its writes,
	// or unknown where nothing counted them.
	Left RepoRenamesLeft
}

// RepoRenamesLeft is a count of the rows left on an old name, known only where the count ran and
// answered. Its zero value is unknown, so a count that did not run can never read as 0.
type RepoRenamesLeft struct {
	Rows    int64
	Counted bool
}

func (l RepoRenamesLeft) LogValue() slog.Value {
	if !l.Counted {
		return slog.StringValue("unknown")
	}
	return slog.Int64Value(l.Rows)
}

func (l RepoRenamesLeft) none() bool {
	return l.Counted && l.Rows == 0
}

func (p RepoRenamePass) LogArgs() []any {
	return []any{"pairs", p.Pairs, "rows", p.Rows, "deleted", p.Deleted, "failures", p.Failures, "left", p.Left}
}

func (p RepoRenamePass) Err() error {
	if p.Failures == 0 && p.Left.none() {
		return nil
	}
	return fmt.Errorf("the pass failed %d times and left %v rows on an old name; the next boot tries again",
		p.Failures, p.Left.LogValue())
}

// RewriteRenamedRepositories writes the new name of each pair in place of its old name in every
// field of repoRenameLines, one transaction for each line, and then counts the rows that still
// name an old name. It logs each field it wrote at INFO, each row it deleted at WARN, and each
// line or count that failed at ERROR, and goes on after a failure. A failure caused by ctx, such as
// the end of the boot's bound, fails the line in flight and each line after it; the count runs
// all the same, under repoRenamesLeftTimeout. With no pairs it reads and writes nothing, and no
// row can name an old name.
//
// It first counts those rows too, under repoRenamesLeftTimeout. Where that count finds none, it
// runs no line and answers none left, as a pass after a pass that wrote everything would. Where
// that count fails, it runs every line, and the failure is not counted.
func RewriteRenamedRepositories(ctx context.Context, pool *Pool, pairs []RepoRename) RepoRenamePass {
	pass := RepoRenamePass{Pairs: len(pairs)}
	if len(pairs) == 0 {
		pass.Left = RepoRenamesLeft{Counted: true}
		return pass
	}
	renames := make([]repoRename, 0, len(pairs))
	for _, pair := range pairs {
		renames = append(renames, repoRename{RepoRename: pair, url: NewRepoURLRule(pair.From, pair.To)})
	}
	if left, err := countRepoRenamesLeftBounded(ctx, pool, renames); err == nil && left == 0 {
		pass.Left = RepoRenamesLeft{Counted: true}
		return pass
	}
	for _, line := range repoRenameLines {
		rows, deleted, err := rewriteRepoRenameLine(ctx, pool, line, renames)
		if err != nil {
			pass.Failures++
			slog.Error("dispatch: rewrite a renamed repository's old name", "field", line.fields, "error", err)
			continue
		}
		pass.Rows += rows
		pass.Deleted += deleted
	}
	left, err := countRepoRenamesLeftBounded(ctx, pool, renames)
	if err != nil {
		pass.Failures++
		slog.Error("dispatch: count the rows left on a renamed repository's old name", "error", err)
		return pass
	}
	pass.Left = RepoRenamesLeft{Rows: left, Counted: true}
	return pass
}

func countRepoRenamesLeftBounded(ctx context.Context, pool *Pool, renames []repoRename) (int64, error) {
	countCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), repoRenamesLeftTimeout)
	defer cancel()
	return countRepoRenamesLeft(countCtx, pool, renames)
}

// rewriteRepoRenameLine runs line's statements in one transaction and commits it: after the pass's
// lock, the line's lock where it has one, its row locks and its copies, each over every pair at
// once, and then its steps for each pair. It answers the rows it wrote and the rows it deleted. It
// logs its writes and its deletions only once they are committed, so a line that fails logs
// nothing but its error.
//
// A line that holds its rows (hold) gives each statement after hold the keys of the rows it holds
// as $1 (heldRow): the rows hold locked, and each row a statement of the line has written since,
// under the key the write left it with.
func rewriteRepoRenameLine(ctx context.Context, pool *Pool, line repoRenameLine, renames []repoRename) (int64, int64, error) {
	// A line is a transaction like any other, so it is marked like any other: nothing it runs may
	// take a second pooled connection while it is open.
	ctx = WithTransactionTracking(ctx)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, repoRenameLockTimeout); err != nil {
		return 0, 0, fmt.Errorf("set the lock timeout: %w", err)
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, 0)`, repoRenameLockNamespace); err != nil {
		return 0, 0, fmt.Errorf("take the pass's lock: %w", err)
	}
	if line.lock != "" {
		if _, err := tx.Exec(ctx, line.lock); err != nil {
			return 0, 0, fmt.Errorf("lock the line's tables: %w", err)
		}
	}
	// pairs are the renames the line's statements are built from: each pair, after its respelling
	// where the line respells (repoRenameLine.renamesOf).
	pairs := line.renamesOf(renames)
	var held []string
	holding := map[string]bool{}
	keep := func(keys ...string) {
		for _, key := range keys {
			if !holding[key] {
				holding[key] = true
				held = append(held, key)
			}
		}
	}
	args := func() []any {
		if line.hold == nil {
			return nil
		}
		return []any{held}
	}
	if line.hold != nil {
		keys, err := returnedKeys(ctx, tx, line.hold(pairs))
		if err != nil {
			return 0, 0, fmt.Errorf("lock the delivery rows before rewriting them: %w", err)
		}
		keep(keys...)
	}
	// Lock every pair's rows before the first write. A trigger for an earlier pair must not
	// take the change log's lock ahead of a later pair's rows.
	if line.lockRows != nil {
		for _, statement := range line.lockRows(pairs) {
			if _, err := tx.Exec(ctx, statement, args()...); err != nil {
				return 0, 0, fmt.Errorf("lock the delivery rows before rewriting them: %w", err)
			}
		}
	}
	type written struct {
		field string
		rows  int64
		repoRename
	}
	type deletion struct {
		table, key string
		repoRename
	}
	var writes []written
	var deletions []deletion
	var rows int64
	// The copies run before every step, so their statement is the line's first that fires a
	// change trigger, and a statement fires its rows' triggers at its end: the insert waits for a
	// row another writer holds under a new name while the line does not hold the change log's
	// lock. The line holds each row they insert, and the steps write it.
	if line.copies != nil {
		copies := line.copies(pairs)
		copied, err := tx.Query(ctx, copies.sql, args()...)
		if err != nil {
			return 0, 0, fmt.Errorf("copy the rows of %s under the new names: %w", copies.table, err)
		}
		var inserted, key *string
		var pair *int
		if _, err := pgx.ForEachRow(copied, []any{&inserted, &pair, &key}, func() error {
			if inserted != nil {
				keep(*inserted)
			} else {
				deletions = append(deletions, deletion{copies.table, *key, pairs[*pair]})
			}
			return nil
		}); err != nil {
			return 0, 0, fmt.Errorf("copy the rows of %s under the new names: %w", copies.table, err)
		}
	}
	for _, r := range pairs {
		for _, step := range line.steps(r) {
			if step.deletes {
				keys, err := returnedKeys(ctx, tx, step.sql, args()...)
				if err != nil {
					return 0, 0, fmt.Errorf("delete the rows of %s whose key the new name %s holds: %w", step.table, r.To, err)
				}
				for _, key := range keys {
					deletions = append(deletions, deletion{step.table, key, r})
				}
				continue
			}
			var count int64
			if line.hold != nil {
				// The write returns the key of each row it wrote, as the write left it.
				keys, err := returnedKeys(ctx, tx, step.sql, args()...)
				if err != nil {
					return 0, 0, fmt.Errorf("write %s in place of %s: %w", r.To, r.From, err)
				}
				keep(keys...)
				count = int64(len(keys))
			} else {
				tag, err := tx.Exec(ctx, step.sql)
				if err != nil {
					return 0, 0, fmt.Errorf("write %s in place of %s: %w", r.To, r.From, err)
				}
				count = tag.RowsAffected()
			}
			if step.write != "" && count > 0 {
				writes = append(writes, written{step.table + "." + step.write, count, r})
				rows += count
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("commit: %w", err)
	}
	for _, d := range deletions {
		slog.Warn("dispatch: deleted a row whose key the renamed repository's new name already holds",
			"table", d.table, "key", d.key, "from", d.From, "to", d.To)
	}
	for _, w := range writes {
		slog.Info("dispatch: rewrote a renamed repository's old name", "field", w.field, "from", w.From, "to", w.To, "rows", w.rows)
	}
	return rows, int64(len(deletions)), nil
}

// returnedKeys runs a statement that returns one key for each row it locked, wrote or deleted, as
// text, and answers those keys.
func returnedKeys(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// countRepoRenamesLeft counts the rows that name an old name in a field of a line, in one
// statement over every line and pair. It reads them from the line's steps for the pair: a row of a
// step's table is left where it meets the step's where. A row counts once for its line and pair,
// however many of that line's steps it meets.
func countRepoRenamesLeft(ctx context.Context, pool *Pool, renames []repoRename) (int64, error) {
	type tableRows struct {
		table  string
		wheres []string
	}
	var terms []string
	for _, line := range repoRenameLines {
		for _, r := range line.renamesOf(renames) {
			var tables []tableRows
			for _, step := range line.steps(r) {
				i := slices.IndexFunc(tables, func(t tableRows) bool { return t.table == step.table })
				if i < 0 {
					i = len(tables)
					tables = append(tables, tableRows{table: step.table})
				}
				if !slices.Contains(tables[i].wheres, step.where) {
					tables[i].wheres = append(tables[i].wheres, step.where)
				}
			}
			for _, t := range tables {
				terms = append(terms, `(select count(*) from `+t.table+` where (`+strings.Join(t.wheres, `) or (`)+`))`)
			}
		}
	}
	var left int64
	if err := pool.QueryRow(ctx, `select `+strings.Join(terms, ` + `)).Scan(&left); err != nil {
		return 0, err
	}
	return left, nil
}

// repoRename is one pair, as the statements of the pass are built from it. The names go into the
// statements as literals (QuoteLiteral), as RewriteSQL puts the URL rule there, so no statement
// takes them as parameters. In a line that holds its rows (hold), each statement after hold takes
// one parameter, $1, the keys of the rows the line holds (heldRow); every other statement takes
// none.
//
// respell is set on a pair's respelling (respelling), which a line that keys a deploy source by its
// repository runs before the pair (repoRenameLine.respells): it moves each other spelling of case
// of the pair's new name to the new name itself, so the pair's rows, the new name's and the runs
// they are built from stand under one key, the new name in lower case (RepoRename).
type repoRename struct {
	RepoRename
	url     RepoURLRule
	respell bool
}

// respelling is r's respelling (repoRename.respell).
func (r repoRename) respelling() repoRename {
	return repoRename{RepoRename: r.RepoRename, url: r.url, respell: true}
}

// from and to are the pair's old and new name as SQL literals.
func (r repoRename) from() string { return QuoteLiteral(r.From) }
func (r repoRename) to() string   { return QuoteLiteral(r.To) }

// named is true where column, a repository name, is the old name in any case; for a respelling,
// the new name in a case other than its own.
func (r repoRename) named(column string) string {
	if r.respell {
		return `(lower(` + column + `) = ` + r.to() + ` and ` + column + ` <> ` + r.to() + `)`
	}
	return `lower(` + column + `) = ` + r.from()
}

// held is true where column, a repository name, is the new name as the line leaves it in place:
// in any case for a pair, and as spelled for a respelling, which moves every other spelling.
func (r repoRename) held(column string) string {
	if r.respell {
		return column + ` = ` + r.to()
	}
	return `lower(` + column + `) = ` + r.to()
}

// urlNamed is true where column, a URL, names the old name by the URL rule: the pattern RewriteSQL
// replaces. The rewrite changes each URL it matches, as the new name differs from the old one in
// lower case.
func (r repoRename) urlNamed(column string) string {
	return column + ` ~ ` + QuoteLiteral(r.url.pattern)
}

// token is the pattern of the old name as a token of a reconcile progress scope, as a SQL literal.
// Its lookahead leaves the separator after the name for the next match, so `,old,old` matches
// twice.
func (r repoRename) token() string {
	return QuoteLiteral(`(^|[ =,])` + regexp.QuoteMeta(r.From) + `(?=$|[ ,])`)
}

// tokenReplacement puts the new name in place of a match of token, after the separator the match
// began with.
func (r repoRename) tokenReplacement() string {
	return QuoteLiteral(`\1` + strings.ReplaceAll(r.To, `\`, `\\`))
}

// repoRenameLine is one line of the pass: the fields it writes in one transaction.
type repoRenameLine struct {
	// fields names the line's fields, as the ERROR line of a line that failed names them.
	fields string
	// lock, where it is set, is a statement the line runs once, after the pass's lock and before
	// its first step, that takes a table lock its steps must hold before any row lock of theirs.
	lock string
	// steps are the line's statements for one pair, in the order they run.
	steps func(r repoRename) []repoRenameStep
	// respells is set on a line whose fields key a deploy source by its repository: the rule its
	// rows stand built under, the rows and their members, the source key and the runs and jobs the
	// refresher builds them from (evals' keptRepos, sourceKey). It runs its steps for each pair's
	// respelling before the pair's (renamesOf), so a repository a read selects by its rule's exact
	// spelling (evals.DeployReposIn) stands under one key once the pair's rows join the new name's.
	respells bool
	// hold, where a line has it, is the line's first lock: it locks the rows the line writes,
	// before lockRows, and returns the key of each, as text (runKey and its like). Each
	// statement of the line after it writes only the rows the line holds (heldRow, heldOnly):
	// those, and each row a statement of the line has written since, under the key the write
	// left it with, so each write step of such a line is heldOnly's. A row another writer stores
	// under an old name after the line's locks stays there for the next pass, and no statement of
	// the line waits on it. Like lockRows and copies it takes the line's renames as renamesOf
	// answers them, a respelling among them where the line respells.
	hold func([]repoRename) string
	// lockRows names the rows a delivery line writes, in the order intake takes them, after hold.
	lockRows func([]repoRename) []string
	// copies, where a line has it, is the statement that writes the line's rows under their new
	// key, over every pair at once (repoRenameCopies). It runs after lockRows and before the
	// steps, so it is the line's first statement that fires a change trigger.
	copies func([]repoRename) repoRenameCopies
}

// renamesOf is the renames line runs its steps for, in order: each pair, after its respelling
// where line respells.
func (line repoRenameLine) renamesOf(renames []repoRename) []repoRename {
	if !line.respells {
		return renames
	}
	all := make([]repoRename, 0, 2*len(renames))
	for _, r := range renames {
		all = append(all, r.respelling(), r)
	}
	return all
}

// repoRenameStep is one statement of a line. table is the table that the statement writes or
// deletes from. where is the condition, on that table's columns with no alias, that a row of it
// meets while the statement still has that row to write or delete: a field of the row names the
// old name. The count of the rows left (countRepoRenamesLeft) reads only table and where, and a
// pass whose first count finds no row runs no line, so a field that no step's where reads is a
// field the pass never comes back to.
//
// write names the column of table that the statement writes: its rows are counted and logged at
// INFO, under the field table.write. deletes is true where the statement deletes the colliding
// rows of table: it returns the key of each row it deleted, as text, and each is counted and
// logged at WARN. A step that neither writes nor deletes is a statement whose rows a write step of
// the line counts already, or one that writes no field of the pass (markRenamedCuts).
type repoRenameStep struct {
	table, where string
	write        string
	deletes      bool
	sql          string
}

// repoRenameCopies is a statement that inserts a copy of rows of table under their pair's new
// name and deletes, as collisions, the rows under an old name it does not copy (storedCopies). A
// row that another writer stores under the new name while the statement runs collides too: the
// insert waits for that writer's row, finds the key taken and copies nothing, and the row under the
// old name is deleted. Postgres fires the statement's change triggers at its end, so that wait
// comes before the line takes the change log's lock. A copy, and not an update of the row's key,
// is what lets the statement take such a row as a collision: an update would wait for that writer
// and then fail on the duplicate key (23505). A row another writer stores under an old name after
// the line's locks is not one the line holds, and the statement neither copies nor deletes it.
//
// It returns three columns for each row it inserted or deleted: a row it inserted has its key
// (runKey, pullRequestKey), which its line then holds, and a null pair and deletion; a row it
// deleted has a null key, the index of its pair among the pass's pairs and its key as the deletion
// logs it, as text, and each is counted and logged at WARN as a collisions step's are. The row
// under the old name of each copy stays, for the line's steps to delete.
type repoRenameCopies struct {
	table, sql string
}

// The key of a row of each table whose line holds its rows (hold), as text over the table's own
// columns: a run by its repository and id, which name it in its jobs too, and a pull request by
// its repository and number.
const (
	runKey         = `jsonb_build_array(repo, run_id)::text`
	pullRequestKey = `jsonb_build_array(repo, number)::text`
)

// heldRow is true where key, a row's key as runKey and its like spell it, is the key of a row its
// line holds: one of the line's argument $1.
func heldRow(key string) string {
	return key + ` = any($1::text[])`
}

// heldOnly limits step, a write whose statement ends in its where, to the rows its line holds,
// whose key is key, and returns the key of each row it writes, as the write leaves it, which the
// line then holds.
func heldOnly(key string, step repoRenameStep) repoRenameStep {
	step.sql += ` and ` + heldRow(key) + ` returning ` + key
	return step
}

// nameWrite writes the new name in column of table wherever the column holds the old name.
func nameWrite(r repoRename, table, column string) repoRenameStep {
	where := r.named(column)
	return repoRenameStep{
		table: table,
		where: where,
		write: column,
		sql:   `update ` + table + ` set ` + column + ` = ` + r.to() + ` where ` + where,
	}
}

func urlWrite(r repoRename, table, column string) repoRenameStep {
	where := r.urlNamed(column)
	return repoRenameStep{
		table: table,
		where: where,
		write: column,
		sql:   `update ` + table + ` set ` + column + ` = ` + r.url.RewriteSQL(column) + ` where ` + where,
	}
}

// collisions deletes each row of table under the old name whose key, with the new name for its
// repository, is the key of another row: a row under the new name the line leaves in place
// (repoRename.held), or a row under the old name whose repository sorts first. The key is the
// table's repo column and keys. The subquery reads the table as the statement began, so of two rows
// under the old name the one that sorts first stays for the write after this. For a respelling the
// old name is the new name in another spelling of case (repoRename.named), and the row it keeps is
// the one spelled as the new name itself.
func collisions(r repoRename, table string, keys ...string) repoRenameStep {
	return collisionsIn(r, table, "repo", keys...)
}

// collisionsIn is collisions for a table whose repository column is repository rather than repo.
func collisionsIn(r repoRename, table, repository string, keys ...string) repoRenameStep {
	return collisionsOn(r, table, repository, keys, nil)
}

// collisionsOn is collisionsIn that also compares nullable key columns, as a UNIQUE NULLS NOT
// DISTINCT constraint does.
func collisionsOn(r repoRename, table, repository string, keys, nullableKeys []string) repoRenameStep {
	same := ""
	key := `'` + repository + `', d.` + repository
	addColumn := func(column, comparison string) {
		same += ` and t.` + column + comparison + `d.` + column
		key += `, '` + column + `', d.` + column
	}
	for _, column := range keys {
		addColumn(column, ` = `)
	}
	for _, column := range nullableKeys {
		addColumn(column, ` is not distinct from `)
	}
	return repoRenameStep{
		table:   table,
		where:   r.named(repository),
		deletes: true,
		sql: `delete from ` + table + ` d
			where ` + r.named("d."+repository) + `
			  and exists (
				select 1 from ` + table + ` t
				where (` + r.held("t."+repository) + ` or (` + r.named("t."+repository) + ` and t.` + repository + ` < d.` + repository + `))` + same + `)
			returning jsonb_build_object(` + key + `)::text`,
	}
}

// sharedSources deletes each github_workflow source that the new name makes read a repository
// another github_workflow source reads already: a source of its own project, or of another project
// where both have delivery on, whose repository, the one it names or else its project's default
// repository, is the new name. A rename would otherwise break the rule delivery's
// PutProjectSettings holds every save to, that a repository is one such source of a project
// (DELIVERY_SETTINGS_INPUT) and the source of one delivery-on project at most
// (DELIVERY_REPOSITORY_SHARED). where is the condition, on project_deploy_sources' columns with no
// alias, that a source reads the old name as the line finds it, and reads the same of the source d
// and its project's row dp. The source that reads the new name already stays, as a collision's row
// under the new name does, and the one deleted is logged with its whole row, its rule with it, so
// the project loses none of its settings unsaid.
func sharedSources(r repoRename, where, reads string) repoRenameStep {
	deliveryOn := func(project string) string {
		return `exists (select 1 from project_delivery_settings s where s.project_key = ` + project + ` and s.delivery)`
	}
	return repoRenameStep{
		table:   "project_deploy_sources",
		where:   where,
		deletes: true,
		sql: `delete from project_deploy_sources d using projects dp
			where dp.key = d.project_key and d.kind = 'github_workflow' and ` + reads + `
			  and exists (
				select 1 from project_deploy_sources t join projects tp on tp.key = t.project_key
				where t.kind = 'github_workflow' and t.id <> d.id and ` + r.held("coalesce(t.repo, tp.default_repo)") + `
				  and (t.project_key = d.project_key or (` + deliveryOn("d.project_key") + ` and ` + deliveryOn("t.project_key") + `)))
			returning jsonb_build_object('repo', d.repo, 'project_key', d.project_key, 'source', to_jsonb(d))::text`,
	}
}

// storedCopies is the first part of a copies statement (repoRenameCopies) over table, whose key
// is (repo, id), in a line that holds its rows by key (hold): stored, each held row under an old
// name, with its repository, its id, its pair, the pair's new name, its copy under that name as
// jsonb, and copies, whether the statement copies it. A row is not copied, and collides, where a
// row under the new name, in any case, holds its key, or where another row under an old name
// comes first for the same new name and id, in the order of the pairs and then of the
// repositories, as the lines that take a pair at a time meet them. The statement's parts all read
// the table as it began, so its delete reads which rows its insert copied from the insert's
// returned keys. The copy goes through the row's jsonb, so it carries every column of the table,
// a column a later migration adds included.
//
// A respelling (repoRename.respell) of a line that respells takes the rows that hold the pair's
// new name in a case other than its own, and copies them under the new name itself; the row
// that holds its key is then, as in the line's other statements (repoRename.held), the row
// spelled as the new name, and no other spelling of it.
func storedCopies(renames []repoRename, table, id, key string) string {
	pairs := make([]string, 0, len(renames))
	for i, r := range renames {
		old := r.from()
		if r.respell {
			old = r.to()
		}
		pairs = append(pairs, fmt.Sprintf(`(%d, %s, %s, %t)`, i, old, r.to(), r.respell))
	}
	return `stored as materialized (
			select s.repo, s.` + id + `, p.pair, p.new, to_jsonb(s) || jsonb_build_object('repo', p.new) as copy,
				row_number() over (partition by p.new, s.` + id + ` order by p.pair, s.repo) = 1
				and not exists (
					select 1 from ` + table + ` t
					where case when p.respell then t.repo = p.new else lower(t.repo) = p.new end and t.` + id + ` = s.` + id + `) as copies
			from ` + table + ` s
			join (values ` + strings.Join(pairs, `, `) + `) p (pair, old, new, respell)
				on lower(s.repo) = p.old and (not p.respell or s.repo <> p.new)
			where ` + heldRow(key) + `
		)`
}

// copiesAnswer is what a copies statement (repoRenameCopies) returns, from its CTEs copied, the
// rows its insert wrote, and deleted, the rows its delete took as collisions.
const copiesAnswer = `
		select key, null::integer, null::text from copied
		union all
		select null::text, pair, logged from deleted`

// copyRuns is the copies statement (repoRenameCopies) of the runs its line holds under an old
// name. The run under the old name of each copy keeps its jobs until the line's steps point them
// at the copy.
func copyRuns(renames []repoRename) repoRenameCopies {
	return repoRenameCopies{table: "delivery_runs", sql: `
		with ` + storedCopies(renames, "delivery_runs", "run_id", runKey) + `, copied as (
			insert into delivery_runs
			select moved.* from stored
			cross join lateral jsonb_populate_record(null::delivery_runs, stored.copy) moved
			where stored.copies
			on conflict (repo, run_id) do nothing
			returning repo, run_id, ` + runKey + ` as key
		), deleted as (
			delete from delivery_runs d using stored s
			where d.repo = s.repo and d.run_id = s.run_id
			  and not (s.copies and exists (select 1 from copied c where c.repo = s.new and c.run_id = s.run_id))
			returning s.pair, jsonb_build_object('repo', d.repo, 'run_id', d.run_id)::text as logged
		)` + copiesAnswer}
}

// copyPullRequests is the copies statement (repoRenameCopies) of the pull requests its line holds
// under an old name.
func copyPullRequests(renames []repoRename) repoRenameCopies {
	return repoRenameCopies{table: "delivery_pull_requests", sql: `
		with ` + storedCopies(renames, "delivery_pull_requests", "number", pullRequestKey) + `, copied as (
			insert into delivery_pull_requests
			select moved.* from stored
			cross join lateral jsonb_populate_record(null::delivery_pull_requests, stored.copy) moved
			where stored.copies
			on conflict (repo, number) do nothing
			returning repo, number, ` + pullRequestKey + ` as key
		), deleted as (
			delete from delivery_pull_requests d using stored s
			where d.repo = s.repo and d.number = s.number
			  and not (s.copies and exists (select 1 from copied c where c.repo = s.new and c.number = s.number))
			returning s.pair, jsonb_build_object('repo', d.repo, 'number', d.number)::text as logged
		)` + copiesAnswer}
}

// nameLine is the line of one name column of a table with no key that holds it.
func nameLine(table, column string) repoRenameLine {
	return repoRenameLine{
		fields: table + "." + column,
		steps:  func(r repoRename) []repoRenameStep { return []repoRenameStep{nameWrite(r, table, column)} },
	}
}

// ownerNamed is true where column, an owner key of the eval day rows (evals.OwnerKey), holds the
// old name as its repository, in any case: the key is ':' + repository + '|' + its sharers, and
// '|' + its lists where it carries any, which name projects alone. For a respelling it is true where
// column is a source key (':' + repository + '||>~', evals.sourceKey) of the new name in another
// spelling of case: the refresher keys a source key by its runs' repository, which the runs line
// respells, where the other keys of a repository take the spelling of the pull requests they
// count, whose spelling of the new name the pass leaves as it is.
func ownerNamed(r repoRename, column string) string {
	repo := `split_part(` + column + `, '|', 1)`
	if r.respell {
		return `(lower(` + repo + `) = ` + QuoteLiteral(":"+r.To) + ` and ` + repo + ` <> ` + QuoteLiteral(":"+r.To) +
			` and substr(` + column + `, length(` + repo + `) + 1) = '||>~')`
	}
	return `lower(` + repo + `) = ` + QuoteLiteral(":"+strings.ToLower(r.From))
}

// ownerRenamed is column, an owner key, with the new name for its repository.
func ownerRenamed(r repoRename, column string) string {
	return QuoteLiteral(":"+r.To) + ` || substr(` + column + `, length(split_part(` + column + `, '|', 1)) + 1)`
}

// ownerWrite writes the new name in the owner key of table's project_key, and, where the table
// holds eval ids under that key (eval_days), in the eval id's project too.
func ownerWrite(r repoRename, table string, evalIDs bool) repoRenameStep {
	where := ownerNamed(r, "project_key")
	set := `project_key = ` + ownerRenamed(r, "project_key")
	if evalIDs {
		set += `, eval_id = ` + ownerRenamed(r, "project_key") + ` || substr(eval_id, length(project_key) + 1)`
	}
	return repoRenameStep{
		table: table,
		where: where,
		write: "project_key",
		sql:   `update ` + table + ` set ` + set + ` where ` + where,
	}
}

// ownerCollisions deletes each row of table under an owner key of the old name, in its column
// owner, whose key, as the rename writes it, is the key of another row: a row under the renamed
// owner key (ownerRenamed), or a row under another owner key of the old name that renames to the
// same key and sorts first. The rename keeps what follows the repository in an owner key, its
// sharers and its lists, so two owner keys of the old name rename to one key only where they hold
// the old name in two spellings of case, which ownerNamed matches; two that differ in their
// sharers or their lists, such as the plain key and a key that carries a list, rename to two
// keys, and the rows of both stay. The eval id of a row holds its owner key too (ownerWrite
// rewrites both), so the keys compare the slug that follows it rather than the id. The subquery
// reads the table as the statement began, so of two rows under the old name that rename to one
// key the one that sorts first stays for the write after this.
//
// Where keys hold deploy_repo (eval_days, eval_day_members), the line writes the new name in place
// of a deploy repository of the old name too, in any case, whatever the row's owner key
// (nameWrite), so a row moves where either names the old name, and the keys compare both as the
// line writes them: a row the line leaves keeps its key, whatever it names, and the moving row of
// that key goes; of two moving rows that move to one key, the one a read selected stays, whose
// deploy repository is spelled as a recorded rule (eval_days_rules, which the line renames after
// them), and otherwise the one whose owner key, and then deploy repository, sorts first. Only a row
// that moves, or one under an owner key or a deploy repository of the new name, can hold the key a
// moving row moves to, so the subquery reads those alone, and it finds a row's twin by the equality
// of the two as the line writes them. The line moves the new name's other spellings before the
// pair's rows (repoRenameLine.respells), so the rows of the new name are spelled as it by then.
func ownerCollisions(r repoRename, table, owner string, keys ...string) repoRenameStep {
	deployed := slices.Contains(keys, "deploy_repo")
	// moves is true where the line writes the key of the row of prefix p ("d.", "t." or none).
	moves := func(p string) string {
		if deployed {
			return `(` + ownerNamed(r, p+owner) + ` or ` + r.named(p+"deploy_repo") + `)`
		}
		return `(` + ownerNamed(r, p+owner) + `)`
	}
	// written is column of the row of prefix p as the line writes it.
	written := func(p, column string) string {
		if column == "deploy_repo" {
			return `(case when ` + r.named(p+column) + ` then ` + r.to() + ` else ` + p + column + ` end)`
		}
		return `(case when ` + ownerNamed(r, p+column) + ` then ` + ownerRenamed(r, p+column) + ` else ` + p + column + ` end)`
	}
	// first is what orders two moving rows of one key, of which the lesser stays.
	first := func(p string) string { return p + owner }
	held := moves("t.") + ` or split_part(t.` + owner + `, '|', 1) = ` + QuoteLiteral(":"+r.To)
	if deployed {
		first = func(p string) string {
			return `(` + p + `deploy_repo not in (select repo from eval_days_rules), ` + p + owner + `, ` + p + `deploy_repo)`
		}
		held += ` or t.deploy_repo = ` + r.to()
	}
	same := ""
	key := `'` + owner + `', d.` + owner
	for _, column := range keys {
		switch column {
		case "eval_id":
			same += ` and substr(t.eval_id, length(t.` + owner + `) + 1) = substr(d.eval_id, length(d.` + owner + `) + 1)`
		case "deploy_repo":
			same += ` and ` + written("t.", column) + ` = ` + written("d.", column)
		default:
			same += ` and t.` + column + ` = d.` + column
		}
		key += `, '` + column + `', d.` + column + `::text`
	}
	return repoRenameStep{
		table:   table,
		where:   moves(""),
		deletes: true,
		sql: `delete from ` + table + ` d
			where ` + moves("d.") + `
			  and exists (
				select 1 from ` + table + ` t
				where (` + held + `)
				  and ` + written("t.", owner) + ` = ` + written("d.", owner) + same + `
				  and (not ` + moves("t.") + ` or ` + first("t.") + ` < ` + first("d.") + `))
			returning jsonb_build_object(` + key + `)::text`,
	}
}

// markRenamedCuts marks stale (eval_figure_cuts_stale) the stored eval figures' cut of the old name
// and the cut of the new name of each project whose published default (eval_days_defaults) the
// line's write after it moves from the old name, or that holds stored figures of a cut of the old
// name (eval_range_figures, eval_day_figures), each name matched in any case: the old name's cut
// under each spelling the stored figures hold it in, and, of a published default, under the old
// name. It marks them as evals.markStaleCuts marks the cuts a move of a default moves, but for every
// eval (evals null): a cut no mark holds at generation 1, and one a mark holds at its next
// generation, its first paint owed and its refold to begin again from the cut's last end day
// (ready_through and next_day null), for every eval whatever the standing mark named. It takes the
// cuts in the byte order of their keys, the order every writer of the marks takes them in. The boot
// folds the first paint of each mark after this pass and before it serves
// (evals.FoldFirstPaintsAtBoot).
//
// Beside those it marks, for every eval alike, each cut of each project whose stored figures fold
// the old name as their deploy repository (deploy_repo, in any case), or the new name in another
// spelling of case, whose rows the line's respelling moved (repoRenameLine.respells): the cut that
// holds the project's union of its deploy repositories (`*`) beside them, which a read of the cut
// reads. The line moved those rows to the new name, with the rule they stand built under
// (eval_days_rules), so those figures fold rows that stand under another name, and, where the new
// name held a rule and rows already, each project's union now folds the new name's rows of the
// same keys in place of the old name's, under the new name's rule. And where that rule, which the
// line keeps as it stands, names a project no rule of the old name names, it marks that project's
// cut of each repository a row of the new name's source key (lists {>~}, evals.sourceKey) stands
// in: from the line's commit that project reads the source key's moved rows
// (eval_project_owners), which none of its stored figures fold. The line renames the old name's
// rule after this, so it reads that rule as it stands, and the new name's spellings before it, so
// it reads the new name's rule and source key spelled as the new name. A later run finds no rule
// left on the old name, so it marks no cut through the new name's rule, and marks again only the
// cuts of a project that still holds stored figures of the old name or a respelling of the new one
// as their deploy repository, which the refold of the cut deletes.
//
// It runs just after lockRenamedDefaults, which holds the moved defaults' locks before any mark is
// written, and just before nameWrite writes eval_days_defaults. A later run finds no default left
// on the old name, so it marks no cut through a default and leaves the mark of such a cut, and its
// refold, as the run before it left them; it marks again only the cuts of a project that still
// holds stored figures of the old name, which the refold of the old name's cut deletes. A project
// that published the new name before the rename has no cut marked for its default.
//
// Its where is false: a mark holds no field the pass writes, and the mark of the old name's cut
// names the old name until the refresher's refold clears it, so the count of the rows left reads no
// mark. The line's write steps keep the line in that count until it commits, and the marks with it.
func markRenamedCuts(r repoRename) repoRenameStep {
	named, deployNamed := r.named("repo"), `(`+r.named("deploy_repo")+` or `+r.respelling().named("deploy_repo")+`)`
	return repoRenameStep{
		table: "eval_figure_cuts_stale",
		where: "false",
		sql: `with old as (
				select project_key, ` + r.from() + ` as repo from eval_days_defaults where ` + named + `
				union select project_key, repo from eval_range_figures where ` + named + `
				union select project_key, repo from eval_day_figures where ` + named + `
			), deployed as (
				select project_key, repo from eval_range_figures where ` + deployNamed + `
				union select project_key, repo from eval_day_figures where ` + deployNamed + `
				union select rule.project_key, held.repo
				from eval_days_rules rule
				join projects p on p.key = rule.project_key
				cross join lateral (
					select distinct d.repo from eval_day_owners o join eval_days d on d.project_key = o.owner
					where o.lists = '{>~}' and o.repo = ` + r.to() + `
				) held
				where rule.repo = ` + r.to() + `
				  and exists (select 1 from eval_days_rules was where ` + r.named("was.repo") + `)
				  and not exists (select 1 from eval_days_rules was where ` + r.named("was.repo") + ` and was.project_key = rule.project_key)
			)
			insert into eval_figure_cuts_stale (project_key, repo, generation, ready_through, next_day, evals)
			select project_key, repo, 1, null, null, null
			from (select project_key, repo from old union select project_key, ` + r.to() + ` from old union select project_key, repo from deployed) cut
			order by project_key collate "C", repo collate "C"
			on conflict (project_key, repo) do update set generation = eval_figure_cuts_stale.generation + 1, ready_through = null, next_day = null, evals = null`,
	}
}

// lockRenamedDefaults locks the default rows nameWrite on eval_days_defaults moves for update, in
// the byte order of their keys, before markRenamedCuts writes any mark: the place and the order
// the eval tables' lock order gives the defaults (evals/defaults.go), which evals.publishDefaults
// keeps too, every default row in the byte order of its key and then the marks, in one
// transaction. So a refresher of another process that publishes a move beside the pass waits for
// the line, or the line for it, and the two never wait on each other in a cycle, however many
// projects publish the old name. Keeping the lock in its own step leaves markRenamedCuts with no
// row lock beside its read of projects (api's TestNoForUpdateOnOwnerTables), while markRenamedCuts
// still writes every mark in one sorted statement. Its where is false for the reason
// markRenamedCuts' is.
func lockRenamedDefaults(r repoRename) repoRenameStep {
	return repoRenameStep{
		table: "eval_days_defaults",
		where: "false",
		sql:   `select project_key from eval_days_defaults where ` + r.named("repo") + ` order by project_key collate "C" for update`,
	}
}

// citedNamed is true where a delivery pull request cites an issue URL that names the old name.
func citedNamed(r repoRename) string {
	return `exists (select 1 from unnest(attribution_cited_issues) e(url) where ` + r.urlNamed("e.url") + `)`
}

// excludedNamed is true where the delivery settings exclude the old name.
func excludedNamed(r repoRename) string {
	return `exists (select 1 from unnest(excluded_repos) e(repo) where ` + r.named("e.repo") + `)`
}

// excludedRewritten is the excluded repositories of a row with each that is the old name written
// as the new name, in its place, and none dropped, so the search scope that lists them (delivery's
// searchProgressScope) stays the scope the progress line writes into the stored progress.
func excludedRewritten(r repoRename) string {
	return `array(
			select case when ` + r.named("e.repo") + ` then ` + r.to() + ` else e.repo end
			from unnest(excluded_repos) with ordinality e(repo, n) order by e.n)`
}

// projectSettingsExcludedWrite rewrites project_delivery_settings' excluded repositories
// (excludedRewritten). The statement spells its table, so the writers census (api's
// item_writer_census_test.go) reads that it writes no item row.
func projectSettingsExcludedWrite(r repoRename) repoRenameStep {
	return repoRenameStep{table: "project_delivery_settings", where: excludedNamed(r), write: "excluded_repos", sql: `
		update project_delivery_settings set excluded_repos = ` + excludedRewritten(r) + `
		where ` + excludedNamed(r)}
}

// stepNamed is true where column, a step of delivery_reconcile_progress, is a run step or a
// reverts' search step of the old name (delivery's repoStep): it begins `runs/`, `backfill/` or
// `reverts/` and ends with `/` and the old name.
func stepNamed(r repoRename, column string) string {
	end := QuoteLiteral("/" + r.From)
	return `((starts_with(` + column + `, 'runs/') or starts_with(` + column + `, 'backfill/') or starts_with(` + column + `, 'reverts/'))` +
		` and right(lower(` + column + `), length(` + end + `)) = ` + end + `)`
}

// renamedStep is column, a run step of the old name, with the new name in place of its end.
func renamedStep(r repoRename, column string) string {
	return `left(` + column + `, length(` + column + `) - length(` + r.from() + `)) || ` + r.to()
}

// pullRequestNamed is true where entry, a pull request named owner/repo#n, names the old name.
func pullRequestNamed(r repoRename, entry string) string {
	return `lower(split_part(` + entry + `, '#', 1)) = ` + r.from()
}

// renamedPullRequest is entry, a pull request of the old name, under the new name with its number.
func renamedPullRequest(r repoRename, entry string) string {
	return r.to() + ` || '#' || split_part(` + entry + `, '#', 2)`
}

// revertRefNamed is true where column, a source_ref of production_events, is a revert row's
// (revert:owner/repo#n, signals' RevertSourceRef) of the old name.
func revertRefNamed(r repoRename, column string) string {
	return `(starts_with(` + column + `, 'revert:') and ` + pullRequestNamed(r, `substr(`+column+`, 8)`) + `)`
}

// renamedRevertRef is column, a revert row's source_ref of the old name, under the new name.
func renamedRevertRef(r repoRename, column string) string {
	return `'revert:' || ` + renamedPullRequest(r, column)
}

// pullRequestsNamed is true where the pull requests of a production_events row name the old name.
func pullRequestsNamed(r repoRename) string {
	return `exists (select 1 from unnest(pull_requests) e(pr) where ` + pullRequestNamed(r, "e.pr") + `)`
}

// anyRepoRename joins the row predicates for a line that takes its locks across all pairs.
func anyRepoRename(renames []repoRename, predicate func(repoRename) string) string {
	terms := make([]string, 0, len(renames))
	for _, r := range renames {
		terms = append(terms, predicate(r))
	}
	return strings.Join(terms, " or ")
}

// repoRenameLines are the stored repository fields of Dispatch, in the order the pass writes them,
// one transaction for each line. They are each column of the schema that holds a repository name
// or a URL that names one, but for those the package comment says the pass never writes.
// delivery_attribution.repo is in neither list: its row is a cache of one pull request's resolved
// candidates, which goes with the pull request through its foreign key's `on delete cascade`
// (20261130071500) where the line that writes delivery_pull_requests deletes the old row after
// its copy under the new name (copyPullRequests), and which the refresher's read of the delivery
// days resolves again from the pull request's row.
var repoRenameLines = []repoRenameLine{
	nameLine("issues", "repo"),
	{
		// A github_workflow source that names no repository reads its project's default
		// repository, so the new name can make such a source read a repository another source
		// reads already, which is deleted first (sharedSources).
		fields: "projects.default_repo",
		steps: func(r repoRename) []repoRenameStep {
			return []repoRenameStep{
				sharedSources(r,
					`kind = 'github_workflow' and repo is null and exists (select 1 from projects p where p.key = project_key and `+r.named("p.default_repo")+`)`,
					`d.repo is null and `+r.named("dp.default_repo")),
				nameWrite(r, "projects", "default_repo"),
			}
		},
	},
	// The repository each issue's stored Legion facts name (legionfacts.ReadRepos), resolved
	// from the two lines above when the row was computed. Its trigger logs each row it writes
	// as an issue_facts change (20261117100002), which wakes the Legion board of its project and
	// the day-row refresher, which writes that issue's Legion day rows again, under the new name.
	nameLine("issue_facts", "repo"),
	// What a repository attributes is kept under its owner key in the eval day rows, their
	// members and their owed days (evals.OwnerKey, migration 20261117100006): the key holds the
	// repository's name, and so does the eval id of each row, so the pass rewrites both. A row
	// under the new name already (a repository renamed to one that holds rows) is left, and the
	// old name's row of the same key goes, as every other line's collision does. The rename keeps
	// a key's sharers and lists, so two keys of the old name meet only where they hold it in two
	// spellings of case, and one row of the two stays; the plain key and a key that carries a list
	// rename to two keys, and the rows of both move (ownerCollisions). The day-row refresher
	// writes the new name's rows again from their input, and the eval_days change each write logs
	// wakes the views that read them.
	//
	// The keys themselves (eval_day_owners) take the new name first, under the same rule. The
	// eval_days change trigger records the key of each row a statement writes or deletes
	// (eval_days_change_log, 20261117100014), so a write of the day rows first would record each
	// renamed key, and the line would then delete and log the owner row of every key it moves as
	// a collision. The trigger records again, too, the old key of each day row the line moves or
	// deletes, so after the day rows the line deletes each owner row of the old name whose renamed
	// key stands, unlogged: keys the owner write counted already.
	//
	// So the line writes owner rows before day rows, where the change trigger, the one other
	// writer of both, writes the owner row of a key in the statement that writes the key's day
	// rows, after them. The line therefore takes eval_days' own lock (lock), in share row exclusive
	// mode, before any owner row, and after the rules' lock alone (below): the place the eval
	// tables' lock order gives eval_days (evals/defaults.go). The lock waits for each running
	// transaction that wrote day rows, such as a refresher of another process that the changes of
	// the lines above woke during a roll, and holds off every later write of day rows until the line
	// commits, while reads go on; so no writer of day rows holds a row the line waits for, or waits
	// for an owner row the line wrote. A rebuild's stage writes owner rows and no day row (evals'
	// recordOwners), so it and the line wait for each other in turn. The lock waits under the pass's
	// lock timeout (repoRenameLockTimeout), as every lock of the pass does.
	//
	// The deploy repository of the day rows and their members (deploy_repo: the rows of the evals
	// that read the deploy repository, each repository's computed as if it were the one) and the
	// rule they stand built under (eval_days_rules, migration 20261123020640) take the new name in
	// the same line, a deploy repository of the old name in any case, so a renamed source keeps its
	// rows and its rule, with its project and its start: the refresher's pass finds the source's
	// rule recorded under the name the source and its runs hold (evals' syncSettings, syncKept) and
	// builds none of its rows again, and the reader of the repository's source key (':' +
	// repository + '||>~', evals.sourceKey), the project its rule records (eval_project_owners),
	// reads the key under its rule in every snapshot. They stand under one key, the new name in
	// lower case, with the runs and jobs they are built from (the runs line), so the refresher's
	// first pass finds one repository, its runs, its rows and its rule under one name
	// (refresh.keptRepos, syncKept): the line first moves the new name's other spellings of case in
	// the rule's repository, the rows' deploy repository and the source key to the new name itself
	// (its respelling, respells), keeping each moved rule's fields and times, and then the old
	// name's. A row that moves to the key of a row that stays goes and the twin stays, the two
	// columns compared as the line writes them (ownerCollisions): of the new name's spellings the
	// one spelled as the new name, and of the old name and the new the new name's, so the new
	// name's rule stays with its project, its start and its fields, and a read counts each such row
	// once. The rules move last, once markRenamedCuts has read the old name's. Their lock comes
	// first, before eval_days' (lock): a refresher's page commit and a settings rewrite's
	// publication write their rule rows before their first day row (evals.recordRules,
	// evals.recordRule), as the eval tables' lock order has them, so the line waits for such a
	// transaction holding no lock that one waits for, and one that comes after the line's lock
	// waits for the line holding no row the line writes. The release before writes no rule.
	//
	// The published defaults (eval_days_defaults) take the new name in the same transaction, so
	// the refresher sees no move of a default and marks no cut stale itself. But a project's own
	// Legion rows of an issue whose chain names no repository are stored under
	// legionfacts.DefaultRepo (':default'), never under a name, and a read folds them into the
	// cut of the default the project publishes: no row of them moves, and no change the pass's
	// writes log names them, so their stored figures stay in the old name's cut and the new
	// name's holds none of them. So the line, just before it writes the defaults, marks both cuts
	// of each project whose default it moves stale, every eval of them (markRenamedCuts), with
	// those default rows locked first, in the byte order of their keys, as the eval tables' lock
	// order has them and evals.publishDefaults takes them (every default, then the marks), so a
	// refresher of another process publishing beside it waits rather than deadlocks. The
	// refresher's next pass folds every marked cut again (evals.refoldStaleCuts, which every pass
	// runs), and a read of a marked cut folds the day rows until then.
	{
		fields: "eval_days.project_key, .deploy_repo, eval_day_members.project_key, .deploy_repo, eval_days_owed.project_key, " +
			"eval_day_owners.owner, eval_days_defaults.repo, eval_days_rules.repo",
		lock:     `lock table eval_days_rules, eval_days in share row exclusive mode`,
		respells: true,
		steps: func(r repoRename) []repoRenameStep {
			steps := []repoRenameStep{
				ownerCollisions(r, "eval_day_owners", "owner"),
				{
					table: "eval_day_owners", where: ownerNamed(r, "owner"), write: "owner",
					sql: `update eval_day_owners set owner = ` + ownerRenamed(r, "owner") + `, repo = ` + r.to() +
						` where ` + ownerNamed(r, "owner"),
				},
			}
			for _, one := range []struct {
				table string
				keys  []string
			}{
				{"eval_days", []string{"eval_id", "writer", "deploy_repo", "series", "repo", "day"}},
				{"eval_day_members", []string{"family", "deploy_repo", "row_key"}},
				{"eval_days_owed", []string{"family", "day"}},
			} {
				steps = append(steps, ownerCollisions(r, one.table, "project_key", one.keys...), ownerWrite(r, one.table, one.table == "eval_days"))
				if slices.Contains(one.keys, "deploy_repo") {
					steps = append(steps, nameWrite(r, one.table, "deploy_repo"))
				}
			}
			steps = append(steps, repoRenameStep{
				table: "eval_day_owners", where: ownerNamed(r, "owner"),
				sql: `delete from eval_day_owners d where ` + ownerNamed(r, "d.owner") + `
					and exists (select 1 from eval_day_owners t where t.owner = ` + ownerRenamed(r, "d.owner") + `)`,
			})
			// A respelling moves no published default (projects.default_repo is in lower case) and
			// marks no cut: the pair's marks after it read the figures it left (markRenamedCuts),
			// after the pair's defaults are locked, as the eval tables' lock order has them.
			if !r.respell {
				steps = append(steps, lockRenamedDefaults(r), markRenamedCuts(r), nameWrite(r, "eval_days_defaults", "repo"))
			}
			return append(steps, collisions(r, "eval_days_rules"), nameWrite(r, "eval_days_rules", "repo"))
		},
	},
	nameLine("check_results", "commit_repo"),
	{
		// A URL links one issue (issue_external_links_url), and readers compare a link in lower
		// case (issue_external_links_url_lower). So an old URL collides with every link whose
		// lower case is its rewrite in lower case. `old` reads the old URLs once, with their
		// rewrites, so the collision costs one scan of the table and a probe of the index for each
		// old URL.
		fields: "issue_external_links.url",
		steps: func(r repoRename) []repoRenameStep {
			where := r.urlNamed("url")
			return []repoRenameStep{
				{table: "issue_external_links", where: where, deletes: true, sql: `
					with old as materialized (
						select url, lower(` + r.url.RewriteSQL("url") + `) as rewritten
						from issue_external_links where ` + where + `
					), twinned as (
						select o.url from old o
						where exists (select 1 from issue_external_links n where lower(n.url) = o.rewritten)
						   or exists (select 1 from old p where p.rewritten = o.rewritten and p.url < o.url)
					)
					delete from issue_external_links l using twinned t where l.url = t.url
					returning jsonb_build_object('issue_key', l.issue_key, 'url', l.url)::text`},
				urlWrite(r, "issue_external_links", "url"),
			}
		},
	},
	{
		// pull_request_texts names its pull request by a foreign key on (repo, number) with
		// on update cascade and on delete cascade (20261130131125_pull_request_texts), so each
		// texts row follows its head row's new name, and goes with a head row this line deletes.
		fields: "pull_request_heads.repo, .url",
		steps: func(r repoRename) []repoRenameStep {
			return []repoRenameStep{
				collisions(r, "pull_request_heads", "number"),
				nameWrite(r, "pull_request_heads", "repo"),
				urlWrite(r, "pull_request_heads", "url"),
			}
		},
	},
	{
		fields: "pull_request_closes.repo",
		steps: func(r repoRename) []repoRenameStep {
			return []repoRenameStep{
				collisionsOn(r, "pull_request_closes", "repo", []string{"number", "issue_key", "rule"}, []string{"entry_event", "idle_since"}),
				nameWrite(r, "pull_request_closes", "repo"),
			}
		},
	},
	{
		// A read owed under an old name is owed under the new one, as the head row it reads for
		// is stored under the new one.
		fields: "pull_request_reads_owed.repo",
		steps: func(r repoRename) []repoRenameStep {
			return []repoRenameStep{
				collisions(r, "pull_request_reads_owed", "number"),
				nameWrite(r, "pull_request_reads_owed", "repo"),
			}
		},
	},
	{
		// The merge window selects the reads that issue links owe it by the repository's name in
		// lower case (delivery's WindowReconcile.readLinkedHeads), so it never makes a read owed
		// under the old name. One statement moves each such read under the new name, with its
		// generation and due time. A read the new name owes already is not dropped for it, as
		// collisions would drop it: it takes a new generation, as each write of an owed read takes
		// one (delivery's Attributor.QueueLinkedReads), so no read in flight that selected either
		// row's generation ends what the other owed, and the sooner due time of the two, so no
		// retry waits longer than either row asked. Rows under the old name in two spellings, which
		// no writer stores, are one read: the newest generation and the soonest due time. A read
		// the window ends meanwhile, under either name, ends only the row it selected: it ends that
		// row before the statement takes it, or it then finds the row moved, or holding a
		// generation it did not select, and ends nothing.
		fields: "pull_request_link_reads.repo",
		steps: func(r repoRename) []repoRenameStep {
			where := r.named("repo")
			return []repoRenameStep{{table: "pull_request_link_reads", where: where, write: "repo", sql: `
				with moved as (
					delete from pull_request_link_reads where ` + where + `
					returning number, generation, due_at
				)
				insert into pull_request_link_reads (repo, number, generation, due_at)
				select ` + r.to() + `, number, max(generation), min(due_at) from moved group by number order by number
				on conflict (repo, number) do update set
					generation = nextval('pull_request_link_read_generations'),
					due_at = least(pull_request_link_reads.due_at, excluded.due_at)`}}
		},
	},
	{
		fields: "pull_request_attribution_moves.repo",
		steps: func(r repoRename) []repoRenameStep {
			return []repoRenameStep{
				collisions(r, "pull_request_attribution_moves", "number"),
				nameWrite(r, "pull_request_attribution_moves", "repo"),
			}
		},
	},
	{
		fields: "commit_pull_reads.repo",
		steps: func(r repoRename) []repoRenameStep {
			return []repoRenameStep{
				collisions(r, "commit_pull_reads", "sha"),
				nameWrite(r, "commit_pull_reads", "repo"),
			}
		},
	},
	{
		fields: "branch_commits.repo",
		steps: func(r repoRename) []repoRenameStep {
			return []repoRenameStep{
				collisions(r, "branch_commits", "branch", "sha"),
				nameWrite(r, "branch_commits", "repo"),
			}
		},
	},
	{
		fields: "commit_holds.repo",
		steps: func(r repoRename) []repoRenameStep {
			return []repoRenameStep{
				collisions(r, "commit_holds", "commit_sha", "merge_sha"),
				nameWrite(r, "commit_holds", "repo"),
			}
		},
	},
	// A program's current deploy is its newest row under the repository's name
	// (delivery.CurrentDeploys), so the rows recorded under the old name join the new name's
	// history rather than leave the program with no deploy until its next one. No key of the
	// table holds the repository, so nothing collides.
	nameLine("deploys", "repo"),
	{
		// Each pull request is copied under the new name (copyPullRequests), or deleted where it
		// collides, and the old row of each copy is then deleted: a copy, as a run's is, so that a
		// pull request a webhook write stores under the new name while the line runs is a
		// collision and not a duplicate key. Each cited URL is rewritten in its place. A URL the
		// array then holds twice is kept once, at its first place, as delivery's citedIssues keeps
		// each URL once. The line writes only the pull requests it holds (hold), the ones it locked
		// first and its copies of them: a pull request another writer stores naming an old name
		// after the line's locks stays as it is for the next pass.
		fields: "delivery_pull_requests.repo, .url, .attribution_cited_issues",
		hold: func(renames []repoRename) string {
			where := anyRepoRename(renames, func(r repoRename) string {
				return r.named("repo") + " or " + r.urlNamed("url") + " or " + citedNamed(r)
			})
			return `select ` + pullRequestKey + ` from delivery_pull_requests where ` + where + ` order by repo, number for update`
		},
		copies: copyPullRequests,
		steps: func(r repoRename) []repoRenameStep {
			named, cited := r.named("repo"), citedNamed(r)
			return []repoRenameStep{
				// The held pull requests left under the old name are the ones copyPullRequests
				// copied, so this delete ends each move, and its rows are the pull requests the
				// line moved.
				heldOnly(pullRequestKey, repoRenameStep{table: "delivery_pull_requests", where: named, write: "repo", sql: `delete from delivery_pull_requests where ` + named}),
				heldOnly(pullRequestKey, urlWrite(r, "delivery_pull_requests", "url")),
				heldOnly(pullRequestKey, repoRenameStep{table: "delivery_pull_requests", where: cited, write: "attribution_cited_issues", sql: `
					update delivery_pull_requests set attribution_cited_issues = array(
						select cited.url from (
							select ` + r.url.RewriteSQL("e.url") + ` as url, min(e.n) as n
							from unnest(attribution_cited_issues) with ordinality e(url, n)
							group by 1
						) cited order by cited.n)
					where ` + cited}),
			}
		},
	},
	{
		// A run's jobs name it by (repo, run_id), and that foreign key has no ON UPDATE
		// (0081_delivery_runs), so a run cannot be renamed in place. Each run is copied under the
		// new name (copyRuns), or, where it collides, deleted with its jobs (ON DELETE CASCADE),
		// and the row under the new name keeps its own jobs. Then the jobs of each copied run are
		// pointed at the copy, and the old run, which no job names any more, is deleted. The line
		// writes only the runs it holds (hold), the runs it locked first and its copies of them. A
		// run another writer stores under an old name after those locks stays there with its
		// jobs, counted among the rows left, for the next pass, and the line, which holds the
		// change log's lock after its copies, never waits on such a row. Nor does it wait on a job
		// under a new name when it points a job at its copy: a job row names its run (the foreign
		// key), so no other writer can store a job of a run that is this line's own uncommitted
		// copy, and the old run's jobs are locked with it. The run's trigger logs the copy's insert
		// and the old row's delete as changes (delivery_runs_changed), so the refresher rewrites
		// the days of each moved run, and of the member it stood counted as before, from the
		// change log. The refresher keys a deploy source's rows by its runs' repository (evals'
		// keptRepos), so the line first moves the runs of the new name in another spelling of case
		// to the new name itself the same way (its respelling, respells), as the eval tables' line
		// moves the rule and the rows: then the old name's runs and the new name's stand under one
		// repository. A respelling leaves each run's URL as GitHub gave it.
		fields:   "delivery_runs.repo, .url with delivery_run_jobs.repo",
		respells: true,
		// Copying a run logs a change before its jobs move. Lock runs before jobs as intake
		// does, with the stronger lock needed to delete runs and move job keys. A respelling
		// locks the runs and jobs of the new name's other spellings, and none by URL.
		hold: func(renames []repoRename) string {
			runs := anyRepoRename(renames, func(r repoRename) string {
				if r.respell {
					return r.named("repo")
				}
				return r.named("repo") + " or " + r.urlNamed("url")
			})
			return `select ` + runKey + ` from delivery_runs where ` + runs + ` order by repo, run_id for update`
		},
		lockRows: func(renames []repoRename) []string {
			jobs := anyRepoRename(renames, func(r repoRename) string { return r.named("repo") })
			return []string{
				`select 1 from delivery_run_jobs where (` + jobs + `) and ` + heldRow(runKey) +
					` order by repo, run_id, name collate "C" for update`,
			}
		},
		copies: copyRuns,
		steps: func(r repoRename) []repoRenameStep {
			where := r.named("repo")
			steps := []repoRenameStep{
				heldOnly(runKey, nameWrite(r, "delivery_run_jobs", "repo")),
				// The held runs left under the old name are the ones copyRuns copied, so this
				// delete ends each move, and its rows are the runs the line moved.
				heldOnly(runKey, repoRenameStep{table: "delivery_runs", where: where, write: "repo", sql: `delete from delivery_runs where ` + where}),
			}
			if r.respell {
				return steps
			}
			return append(steps, heldOnly(runKey, urlWrite(r, "delivery_runs", "url")))
		},
	},
	{
		fields: "delivery_run_warnings.repo",
		steps: func(r repoRename) []repoRenameStep {
			return []repoRenameStep{
				collisions(r, "delivery_run_warnings", "run_id", "job_names", "apply_step"),
				nameWrite(r, "delivery_run_warnings", "repo"),
			}
		},
	},
	nameLine("delivery_changes", "repo"),
	{
		// A project's github_workflow sources read one repository each
		// (project_deploy_sources_one_per_repo), so a source under the old name whose project has
		// one under the new name is deleted, and that one stays; so is one whose new name another
		// source of its project reads through the default repository, or a source of another
		// delivery-on project reads, where its own project has delivery on (sharedSources). A
		// source that names none reads its project's default repository, which the projects line
		// writes.
		fields: "project_deploy_sources.repo",
		steps: func(r repoRename) []repoRenameStep {
			return []repoRenameStep{
				collisions(r, "project_deploy_sources", "project_key"),
				sharedSources(r, `kind = 'github_workflow' and `+r.named("repo"), `d.repo is not null and `+r.named("d.repo")),
				nameWrite(r, "project_deploy_sources", "repo"),
			}
		},
	},
	{
		fields: "project_delivery_settings.excluded_repos",
		steps: func(r repoRename) []repoRenameStep {
			return []repoRenameStep{projectSettingsExcludedWrite(r)}
		},
	},
	{
		// A run step's name carries its repository (delivery's repoStep) and its scope names it
		// too, and the reconcile backfills a step afresh when it finds no row under the step's name
		// or a row whose scope differs from the one it writes now. So the step's name and the scope
		// get the new name wherever the settings got it, and the progress stays: the renamed
		// repository imports nothing again. step is the table's key, so a step of the old name
		// whose new name a row holds already is deleted, and the row under the new name stays.
		fields: "delivery_reconcile_progress.step, .scope",
		steps: func(r repoRename) []repoRenameStep {
			named, scoped := stepNamed(r, "step"), `scope ~* `+r.token()
			return []repoRenameStep{
				{table: "delivery_reconcile_progress", where: named, deletes: true, sql: `
					delete from delivery_reconcile_progress d
					where ` + stepNamed(r, "d.step") + `
					  and exists (select 1 from delivery_reconcile_progress t where t.step = ` + renamedStep(r, "d.step") + `)
					returning jsonb_build_object('step', d.step)::text`},
				{table: "delivery_reconcile_progress", where: named, write: "step", sql: `
					update delivery_reconcile_progress set step = ` + renamedStep(r, "step") + ` where ` + named},
				{table: "delivery_reconcile_progress", where: scoped, write: "scope", sql: `
					update delivery_reconcile_progress
					set scope = regexp_replace(scope, ` + r.token() + `, ` + r.tokenReplacement() + `, 'gi')
					where ` + scoped},
			}
		},
	},
	{
		// A merged revert of a deploy repository (delivery_reverts) is keyed by its own repository
		// and number, so a revert under the old name whose twin the new name holds is deleted and
		// the twin stays. The repository of the pull request it reverts is no key, and is rewritten
		// in its place.
		fields: "delivery_reverts.repo, .reverts_repo",
		steps: func(r repoRename) []repoRenameStep {
			return []repoRenameStep{
				collisions(r, "delivery_reverts", "number"),
				nameWrite(r, "delivery_reverts", "repo"),
				nameWrite(r, "delivery_reverts", "reverts_repo"),
			}
		},
	},
	{
		// The record of production events names a repository in four fields: a row's repo and its
		// url, each pull request a row ships or blames, and a revert row's source_ref, which names
		// the revert as delivery_reverts names it and which the revert's signal reads its row back
		// by, so it moves with delivery_reverts.repo and the signal writes no second row.
		// source_ref is a key with project_key, so a revert row under the old name whose twin the
		// new name holds is deleted, and the twin stays. Each pull request is rewritten in its place.
		fields: "production_events.source_ref, .repo, .url, .pull_requests",
		steps: func(r repoRename) []repoRenameStep {
			named, pulls := revertRefNamed(r, "source_ref"), pullRequestsNamed(r)
			return []repoRenameStep{
				{table: "production_events", where: named, deletes: true, sql: `
					delete from production_events d
					where ` + revertRefNamed(r, "d.source_ref") + `
					  and exists (
						select 1 from production_events t
						where t.project_key = d.project_key and t.id <> d.id
						  and (t.source_ref = ` + renamedRevertRef(r, "d.source_ref") + `
						    or (` + revertRefNamed(r, "t.source_ref") + ` and t.source_ref < d.source_ref
						        and split_part(t.source_ref, '#', 2) = split_part(d.source_ref, '#', 2))))
					returning jsonb_build_object('project_key', d.project_key, 'source_ref', d.source_ref)::text`},
				{table: "production_events", where: named, write: "source_ref", sql: `
					update production_events set source_ref = ` + renamedRevertRef(r, "source_ref") + ` where ` + named},
				nameWrite(r, "production_events", "repo"),
				urlWrite(r, "production_events", "url"),
				{table: "production_events", where: pulls, write: "pull_requests", sql: `
					update production_events set pull_requests = array(
						select case when ` + pullRequestNamed(r, "e.pr") + ` then ` + renamedPullRequest(r, "e.pr") + ` else e.pr end
						from unnest(pull_requests) with ordinality e(pr, n) order by e.n)
					where ` + pulls},
			}
		},
	},
	{
		// The rule each deploy repository's deploy rows stand derived under, keyed by the
		// repository in lower case: a row under the old name whose twin the new name holds is
		// deleted, and the twin stays.
		fields: "production_deploy_rules.repo",
		steps: func(r repoRename) []repoRenameStep {
			return []repoRenameStep{
				collisions(r, "production_deploy_rules"),
				nameWrite(r, "production_deploy_rules", "repo"),
			}
		},
	},
	{
		// A source deleted for its twin takes its components with it (components_source_fkey,
		// ON DELETE CASCADE). The facts recorded for those components stay until the project's
		// next import, which deletes the facts of every component no source projects.
		fields: "architecture_sources.repo",
		steps: func(r repoRename) []repoRenameStep {
			return []repoRenameStep{
				collisions(r, "architecture_sources", "project_key"),
				nameWrite(r, "architecture_sources", "repo"),
			}
		},
	},
	nameLine("ci_reconcile_passes", "cursor_repository"),
	{
		// A read of a CI-results run is recorded once under the run's repository, its id and its
		// attempt (specresults.RecordRead), and a run is listed again under the name its repository
		// is called now. A read recorded under the old name is the read of the run under the new
		// one, so the record follows the rename, or the run would be read again and its results
		// written twice. The table keeps the repository in lower case, as both names of a pair are.
		fields: "spec_check_run_reads.repository",
		steps: func(r repoRename) []repoRenameStep {
			return []repoRenameStep{
				collisionsIn(r, "spec_check_run_reads", "repository", "run_id", "attempt"),
				nameWrite(r, "spec_check_run_reads", "repository"),
			}
		},
	},
}
