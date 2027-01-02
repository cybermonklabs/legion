package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	repositoryBranchStaleAfter = time.Hour
	repositoryBranchRetryAfter = 2 * WindowReconcileInterval
	repositoryBranchReadsLimit = 45 * time.Second
	repositoryBranchReadLimit  = 25 * time.Second
	repositoryBranchWriteLimit = 15 * time.Second
	repositoryBranchDelayLimit = 5 * time.Second
	repositoryCorrectionsLimit = 30 * time.Second
)

const repositoryBranchCorrectionBatch = 500

const repositoryBranchesQuery = `
	with repositories as (
		select lower(default_repo) as repo from projects where default_repo is not null
		union
		select lower(repo) from issues where repo is not null
		union
		select lower(repo) from pull_request_heads where issue_key is not null and attribution_complete
	)
	select repositories.repo from repositories
	cross join lateral (
		select exists (
			select from (select key, default_repo from projects union select project_key, repo from issues) n(project, repo)
			where lower(n.repo) = repositories.repo and not exists (select from project_repository_ids r
				where r.project = n.project and r.repo = repositories.repo)) as missing
	) id
	left join repository_default_branches b using (repo)
	left join repository_default_branch_read_retries retry using (repo)
	where (b.read_at is null or b.read_at <= statement_timestamp() - $1::interval or id.missing)
		and (retry.retry_at is null or retry.retry_at <= statement_timestamp())
		and ($2::text = '' or repositories.repo = $2)
	order by coalesce(retry.retry_at, case when not id.missing then b.read_at end) nulls first, repositories.repo`

func refreshRepositoryBranches(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repository string) error {
	ctx = store.WithBackgroundPass(ctx)
	reads, cancel := context.WithTimeout(ctx, repositoryBranchReadsLimit)
	defer cancel()
	return refreshRepositoryBranchesIn(ctx, reads, pool, broker, client, repository)
}

func refreshRepositoryBranchesIn(ctx, reads context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repository string) error {
	failed := readRepositoryBranches(ctx, githubrate.WithCaller(reads, "repository_branches"), pool, broker, client, repository)
	corrections, cancel := context.WithTimeout(ctx, repositoryCorrectionsLimit)
	defer cancel()
	return errors.Join(failed, correctOwedRepositories(corrections, pool, broker, repository))
}

func readRepositoryBranches(ctx, reads context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repository string) error {
	due, err := queryRepositories(reads, pool, repositoryBranchesQuery, repositoryBranchStaleAfter, repository)
	if err != nil {
		return fmt.Errorf("list the repositories whose default branch is due a read: %w", err)
	}
	var failures []error
	// What GitHub named each repository is stored once the pass has asked GitHub all it asks, so
	// the time those writes take moves no read of GitHub.
	var named []pendingNames
	defer func() { storeRepositoryNames(ctx, named...) }()
	for i, repo := range due {
		if err := reads.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		retry, names, err := recordRepositoryFromGitHub(reads, pool, broker, client, repo)
		named = append(named, names)
		if err != nil && !cannotSeeRepository(err) {
			failures = append(failures, err)
		}
		if err != nil && ctx.Err() == nil && (i == 0 || reads.Err() == nil) {
			if err := delayRepositoryRead(ctx, pool, repo, retry); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

func correctOwedRepositories(ctx context.Context, pool *store.Pool, broker *events.Broker, repository string) error {
	if broker == nil {
		return nil
	}
	owed, err := queryRepositories(ctx, pool, `select repo from repository_default_branches
		where corrections_after is not null and ($1::text = '' or repo = $1) order by random()`, repository)
	if err != nil {
		return fmt.Errorf("list the repositories that owe corrections: %w", err)
	}
	var failures []error
	for _, repo := range owed {
		if ctx.Err() != nil {
			break
		}
		failures = append(failures, correctFinalizedPullRequests(ctx, pool, broker, repo))
	}
	return errors.Join(failures...)
}

func queryRepositories(ctx context.Context, pool *store.Pool, query string, args ...any) ([]string, error) {
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type repositoryRetry struct {
	at          time.Time
	writeFailed bool
}

func recordRepositoryFromGitHub(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repo string) (repositoryRetry, pendingNames, error) {
	readAt := time.Now()
	retry := repositoryRetry{at: readAt.Add(repositoryBranchRetryAfter)}
	readCtx, cancelRead := context.WithTimeout(ctx, repositoryBranchReadLimit)
	answer, err := readRepository(readCtx, client, repo)
	cancelRead()
	if err != nil {
		if cannotSeeRepository(err) {
			retry.at = readAt.Add(repositoryBranchStaleAfter)
		}
		return retry, pendingNames{}, fmt.Errorf("read the default branch of %s: %w", repo, err)
	}
	if answer.DefaultBranch == "" {
		return retry, pendingNames{}, fmt.Errorf("read the default branch of %s: GitHub returned none", repo)
	}
	retry.writeFailed = true
	if err := errors.Join(recordRepositoryBranch(ctx, pool, broker, repo, answer.DefaultBranch, readAt),
		recordProjectRepositoryIDs(ctx, pool, repo, answer.ID)); err != nil {
		return retry, pendingNames{}, err
	}
	return retry, pendingNames{pool: pool, repo: repo, answer: answer, readAt: readAt}, endRepositoryWait(ctx, pool, repo)
}

// recordRepositoryNames stores what GitHub's repository read at readAt named besides the default
// branch, the fork, the name and GitHub's id, beside the default branch that the same read stored
// (recordRepositoryBranch), as one observation: it writes only where the row's read_at is readAt
// and its default branch is the one this read named, so named_at = read_at marks a row whose branch
// and names come from one read, even where another process stored a read at the same microsecond. It also stores
// observed_from, a time no later than the read's start on the database's clock: the database's
// statement_timestamp() read after GitHub answered, less the time since readAt that Go's monotonic
// clock measured after that timestamp returned, so a process whose wall clock runs ahead of the
// database's still names no time after a clear it did not see. It writes nothing where a later read
// named the row, or where a clear (repository_fact_clears) that the statement sees, recorded at or
// after observed_from, names the repository by id or name, or every repository: the read may predate
// the change that the clear records. A clear that commits while the statement runs can miss it, so a
// reader of the names must check the clears again against observed_from. Nothing reads them yet.
func recordRepositoryNames(ctx context.Context, pool *store.Pool, repo string, answer githubapp.RepositoryAnswer, readAt time.Time) error {
	// A read that names no id stores no names: a clear by id could not name its row.
	if answer.DefaultBranch == "" || answer.FullName == "" || answer.ID <= 0 {
		return nil
	}
	clock := factsClockOf(ctx)
	databaseNow, err := clock.databaseNow(ctx, pool)
	if err != nil {
		return fmt.Errorf("read the database's time to store what GitHub named %s: %w", repo, err)
	}
	observedFrom := databaseNow.Add(-clock.since(readAt))
	if _, err := duty.ExecFenced(ctx, pool, `
		update repository_default_branches
		set fork = $2, full_name = $3, named_at = $4, observed_from = $6, repository_id = nullif($5::bigint, 0)
		where repo = lower($1) and read_at = $4 and default_branch = $7 and (named_at is null or named_at < $4)
			and not exists (select from repository_fact_clears c where c.cleared_at >= $6
				and (c.kind = 'every' or (c.kind = 'id' and c.key = $5::bigint::text)
					or (c.kind = 'name' and c.key in (lower($1), lower($3)))))`,
		repo, answer.Fork, answer.FullName, readAt, answer.ID, observedFrom, answer.DefaultBranch); err != nil {
		return fmt.Errorf("record what GitHub named %s: %w", repo, err)
	}
	return nil
}

// pendingNames is what one read of GitHub named a repository, which store saves beside the branch
// that the same read stored (recordRepositoryNames). A writer stores it only after it has done what
// main does with the read: the pass once it has asked GitHub all it asks, a results read once it
// has made every decision it asks GitHub for (DeferRepositoryNames), and another read once it has
// taken its answer from the process's cache. The zero value stores nothing.
type pendingNames struct {
	pool   *store.Pool
	repo   string
	answer githubapp.RepositoryAnswer
	readAt time.Time
}

// store saves the names now, or, under a results read that defers them (DeferRepositoryNames), when
// that read ends.
func (p pendingNames) store(ctx context.Context) {
	if p.pool == nil {
		return
	}
	if later, deferred := ctx.Value(namesLaterKey{}).(*namesLater); deferred && later.hold(p) {
		return
	}
	storeRepositoryNames(ctx, p)
}

// storeRepositoryNames saves what reads named under one time limit for them all, and stops once ctx
// ends or the limit passes, so a database that does not answer holds a pass, or a results read, for
// the limit at most. A names write that fails or does not run leaves the row with names of another
// read, or none, so it pairs no branch with them; it is logged.
func storeRepositoryNames(ctx context.Context, named ...pendingNames) {
	ctx, cancel := context.WithTimeout(ctx, repositoryNamesWriteLimit)
	defer cancel()
	for index, p := range named {
		if p.pool == nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			slog.Warn("dispatch: save what GitHub named repositories", "repo", p.repo, "left", len(named)-index, "error", err)
			return
		}
		if err := recordRepositoryNames(ctx, p.pool, p.repo, p.answer, p.readAt); err != nil {
			slog.Warn("dispatch: save what GitHub named a repository", append([]any{"repo", p.repo}, apirefusal.LogFields(err)...)...)
		}
	}
}

// DeferRepositoryNames gives a results read a ctx under which what its reads of GitHub name a
// repository waits, and the function that stores it, which the read calls once it has made every
// decision it asks GitHub for. So the time those writes take moves none of its requests, as in main.
// A read that holds none stores nothing; a store after that function ran is not held.
func DeferRepositoryNames(ctx context.Context) (context.Context, func(context.Context)) {
	later := &namesLater{}
	return context.WithValue(ctx, namesLaterKey{}, later), later.storeHeld
}

type namesLaterKey struct{}

type namesLater struct {
	mu     sync.Mutex
	held   []pendingNames
	stored bool
}

func (l *namesLater) hold(p pendingNames) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stored {
		return false
	}
	l.held = append(l.held, p)
	return true
}

func (l *namesLater) storeHeld(ctx context.Context) {
	l.mu.Lock()
	held := l.held
	l.held, l.stored = nil, true
	l.mu.Unlock()
	storeRepositoryNames(ctx, held...)
}

// repositoryNamesWriteLimit bounds the statements that store what a pass, or a results read, named.
const repositoryNamesWriteLimit = 10 * time.Second

// repositoryFactsClock is where recordRepositoryNames reads the database's time and the time a read
// of GitHub has taken, and where forgetEndedRepositoryNames takes the time of a clear.
// databaseFactsClock, the one production uses, asks the database and Go's monotonic clock, and
// gives no clear time, so a clear takes its statement's time; a test gives its own (withFactsClock)
// to run the process's wall clock ahead of or behind the database's, or to place a clear in time.
type repositoryFactsClock interface {
	databaseNow(ctx context.Context, pool *store.Pool) (time.Time, error)
	since(readAt time.Time) time.Duration
	clearTime() *time.Time
}

type databaseFactsClock struct{}

func (databaseFactsClock) databaseNow(ctx context.Context, pool *store.Pool) (time.Time, error) {
	var now time.Time
	err := pool.QueryRow(ctx, `select statement_timestamp()`).Scan(&now)
	return now, err
}

func (databaseFactsClock) since(readAt time.Time) time.Duration { return time.Since(readAt) }

func (databaseFactsClock) clearTime() *time.Time { return nil }

type factsClockKey struct{}

func factsClockOf(ctx context.Context) repositoryFactsClock {
	if clock, ok := ctx.Value(factsClockKey{}).(repositoryFactsClock); ok {
		return clock
	}
	return databaseFactsClock{}
}

// forgetEndedRepositoryNames clears, in the transaction that applies a GitHub authority event or a
// change of a repository's default branch, what GitHub named each repository that change names by
// id or name, or every repository where it names all: the App can have lost it, or it has a new
// name, owner or default branch. It first records a clear of each scope in repository_fact_clears
// at its statement's time (a test's clock can place it), whether or not a row exists yet, so a read
// of GitHub whose observed_from is at or before the clear names no row later, once the clear's
// transaction has committed before the names write's statement starts (recordRepositoryNames). It then clears fork and full_name of each matching row and moves
// its named_at to at least the clear, leaving the branch as it is. A row that holds no id clears
// with any change that names repositories by id, as github_repository_generations moves.
func forgetEndedRepositoryNames(ctx context.Context, tx pgx.Tx, change github.AuthorityChange) error {
	if !change.EveryRepository && len(change.RepositoryIDs) == 0 && len(change.Repositories) == 0 {
		return nil
	}
	kinds, keys := []string{}, []string{}
	if change.EveryRepository {
		kinds, keys = append(kinds, "every"), append(keys, "")
	}
	for _, id := range change.RepositoryIDs {
		kinds, keys = append(kinds, "id"), append(keys, strconv.FormatInt(id, 10))
	}
	names := make([]string, 0, len(change.Repositories))
	for _, name := range change.Repositories {
		names = append(names, strings.ToLower(name))
		kinds, keys = append(kinds, "name"), append(keys, strings.ToLower(name))
	}
	if _, err := tx.Exec(ctx, `
		insert into repository_fact_clears (kind, key, cleared_at)
		select distinct kind, key, coalesce($3::timestamptz, statement_timestamp()) from unnest($1::text[], $2::text[]) s(kind, key)
		on conflict (kind, key) do update set cleared_at = greatest(repository_fact_clears.cleared_at, excluded.cleared_at)`,
		kinds, keys, factsClockOf(ctx).clearTime()); err != nil {
		return fmt.Errorf("record the clears of what GitHub named the repositories a change names: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		update repository_default_branches
		set fork = null, full_name = null, named_at = greatest(named_at, statement_timestamp())
		where $3 or repository_id = any($1::bigint[]) or repo = any($2::text[])
			or (repository_id is null and cardinality($1::bigint[]) > 0)`,
		change.RepositoryIDs, names, change.EveryRepository); err != nil {
		return fmt.Errorf("forget what GitHub named the repositories a change names: %w", err)
	}
	return nil
}

func endRepositoryWait(ctx context.Context, pool *store.Pool, repo string) error {
	if _, err := duty.ExecFenced(ctx, pool, `delete from repository_default_branch_read_retries where repo = lower($1)`, repo); err != nil {
		return fmt.Errorf("end the wait of %s: %w", repo, err)
	}
	return nil
}

func delayRepositoryRead(ctx context.Context, pool *store.Pool, repo string, retry repositoryRetry) error {
	ctx, cancel := context.WithTimeout(ctx, repositoryBranchDelayLimit)
	defer cancel()
	if _, err := duty.ExecFenced(ctx, pool, `
		insert into repository_default_branch_read_retries (repo, retry_at, write_failed) values (lower($1), $2, $3)
		on conflict (repo) do update set retry_at = excluded.retry_at, write_failed = excluded.write_failed`,
		repo, retry.at, retry.writeFailed); err != nil {
		return fmt.Errorf("delay the next default branch read of %s: %w", repo, err)
	}
	return nil
}

// recordProjectRepositoryIDs records GitHub's id of repo, from a GitHub answer that names repo, for each project
// that names repo as its default repository or as an issue's own. A recorded id never changes, so
// a rename keeps it and a repository that later reuses the name is not the project's.
func recordProjectRepositoryIDs(ctx context.Context, pool *store.Pool, repo string, id int64) error {
	ctx, cancel := context.WithTimeout(store.WithSystemWork(ctx), repositoryBranchWriteLimit)
	defer cancel()
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin recording the GitHub id of %s: %w", repo, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	_, err = tx.Exec(ctx, `insert into project_repository_ids (project, repo, repository_id)
		select n.project, lower($1), nullif($2::bigint, 0) from (select key from projects where lower(default_repo) = lower($1)
			union select project_key from issues where lower(repo) = lower($1)) n(project) order by n.project
		on conflict (project, repo) do update set repository_id = excluded.repository_id, recorded_at = excluded.recorded_at
		where project_repository_ids.repository_id is null and excluded.repository_id is not null`, repo, id)
	if err != nil {
		return fmt.Errorf("record the GitHub id of %s for the projects that name it: %w", repo, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the GitHub id of %s for the projects that name it: %w", repo, err)
	}
	return nil
}

// RecordProjectRepository reads repo from GitHub as the branch pass does, when a project's write
// names it as the default repository: it records the repository's default branch and, for each
// project that names repo, GitHub's id of it, so a project's id is recorded at its setup. Where it
// fails, it stores no wait and leaves the one of an earlier pass, so the next branch pass tries the
// repository again unless that wait still runs.
func RecordProjectRepository(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repo string) error {
	_, names, err := recordRepositoryFromGitHub(githubrate.WithCaller(ctx, "repository_branches"), pool, broker, client, repo)
	names.store(ctx)
	return err
}

const repositoryBranchLockKey = `hashtextextended('dispatch.repository-default-branch:' || lower($1), 0)`

// LockRepositoryHeadWrites takes, in tx, the lock of each of repositories that a write of a pull
// request's head shares and the write of the repository's default branch holds alone, to tx's end.
// The default branch's write then takes owner locks, so a transaction that takes this lock and owner
// locks takes this lock first, and before LockPullRequestHead's.
func LockRepositoryHeadWrites(ctx context.Context, tx pgx.Tx, repositories []string) error {
	names := make([]string, len(repositories))
	for index, repository := range repositories {
		names[index] = strings.ToLower(repository)
	}
	return store.LockAdvisoriesShared(ctx, tx, repositoryBranchLockKey, names)
}

const recordRepositoryBranchQuery = `
	with prior as (
		select b.repo is null as first_answer, ` + store.RepositoryDefaultBranch + ` as effective
		from (values (lower($1))) h(repo) ` + store.PullRequestDefaultBranchJoins + `
	), written as (
		insert into repository_default_branches (repo, default_branch, read_at)
		values (lower($1), $2, $3)
		on conflict (repo) do update set default_branch = excluded.default_branch, read_at = excluded.read_at
		where repository_default_branches.read_at < excluded.read_at
		returning repo, default_branch, read_at
	), ended_wait as (
		update repository_default_branch_read_retries set retry_at = least(retry_at, statement_timestamp())
		where repo = lower($1) and not write_failed and exists (select from written)
	)
	select coalesce((
		select prior.first_answer or prior.effective is distinct from ` + store.RepositoryDefaultBranch + `
		from prior cross join written b left join merge_window_repositories r using (repo)
	), false)`

func recordRepositoryBranch(ctx context.Context, pool *store.Pool, broker *events.Broker, repo, branch string, readAt time.Time) error {
	if branch == "" {
		return nil
	}
	if err := writeRepositoryBranch(ctx, pool, broker, repo, branch, readAt, nil); err != nil {
		return fmt.Errorf("record the default branch of %s: %w", repo, err)
	}
	return nil
}

func writeRepositoryBranch(ctx context.Context, pool *store.Pool, broker *events.Broker, repo, branch string, readAt time.Time,
	writeWindow func(context.Context, pgx.Tx) (bool, error),
) error {
	// The branch decides which merges deliver, for issues that a request which learns it does not see, too.
	ctx, cancel := context.WithTimeout(store.WithSystemWork(ctx), repositoryBranchWriteLimit)
	defer cancel()
	return inRepositoryBranchWrite(ctx, pool, broker, repo, func(ctx context.Context, tx pgx.Tx, most int) ([]model.Event, error) {
		var changed, windowChanged bool
		if err := tx.QueryRow(ctx, recordRepositoryBranchQuery, repo, branch, readAt).Scan(&changed); err != nil {
			return nil, err
		}
		if writeWindow != nil {
			var err error
			if windowChanged, err = writeWindow(ctx, tx); err != nil {
				return nil, err
			}
		}
		if changed {
			if err := OweOpenTaskPullIssues(ctx, tx, repo, branch, ""); err != nil {
				return nil, err
			}
		}
		if broker == nil || !changed && !windowChanged {
			return nil, nil
		}
		if _, err := tx.Exec(ctx, `update repository_default_branches set corrections_after = 0 where repo = lower($1)`, repo); err != nil {
			return nil, err
		}
		corrected, _, err := correctFinalizedBatch(ctx, tx, broker, repo, most)
		return corrected, err
	})
}

func inRepositoryBranchWrite(ctx context.Context, pool *store.Pool, broker *events.Broker, repo string,
	write func(ctx context.Context, tx pgx.Tx, most int) ([]model.Event, error),
) error {
	lock := store.AdvisoryLock{Key: repositoryBranchLockKey, Arg: strings.ToLower(repo)}
	var written []model.Event
	if err := pool.InBackground(ctx, store.BackgroundStep{
		Name: "repository-branch", Subject: lock.Arg, Hold: repositoryBranchWriteLimit,
		Options: pgx.TxOptions{IsoLevel: pgx.ReadCommitted},
		Opening: func(ctx context.Context, tx pgx.Tx, most int) (err error) {
			if err := duty.CheckFence(ctx, tx); err != nil {
				return err
			}
			if err := store.LockAdvisory(ctx, tx, lock); err != nil {
				return err
			}
			written, err = write(ctx, tx, most)
			return err
		},
		Work: func(context.Context, pgx.Tx) error { return nil },
	}); err != nil {
		return err
	}
	broker.Publish(written...)
	return nil
}

func correctFinalizedPullRequests(ctx context.Context, pool *store.Pool, broker *events.Broker, repo string) error {
	ctx, cancel := context.WithTimeout(ctx, repositoryBranchWriteLimit)
	defer cancel()
	for batches, owed := 0, true; owed; batches++ {
		if err := inRepositoryBranchWrite(ctx, pool, broker, repo, func(ctx context.Context, tx pgx.Tx, most int) (corrected []model.Event, err error) {
			corrected, owed, err = correctFinalizedBatch(ctx, tx, broker, repo, most)
			return corrected, err
		}); err != nil {
			if batches > 0 && ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("correct the finished pull requests of %s: %w", repo, err)
		}
	}
	return nil
}

const nextCorrections = `
	with batch as (
		select b.corrections_after as after, h.number
		from repository_default_branches b
		left join lateral (
			select h.number from pull_request_heads h
			where lower(h.repo) = b.repo and h.number > b.corrections_after
				and ` + creditedFinishedPullRequest + `
			order by h.number limit $2
		) h on true
		where b.repo = lower($1) and b.corrections_after is not null
	), place as (
		select min(after) as after, max(number) as until, count(number) = $2 as more from batch having count(*) > 0
	), stored as (
		update repository_default_branches set corrections_after = case when place.more then place.until end
		from place where repo = lower($1)
	)
	select after, coalesce(until, after), more from place`

func correctFinalizedBatch(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, most int) (corrected []model.Event, more bool, err error) {
	limit := repositoryBranchCorrectionBatch
	if most > 0 {
		limit = min(limit, most)
	}
	var after, until int
	err = tx.QueryRow(ctx, nextCorrections, repo, limit).Scan(&after, &until, &more)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("take the next finished pull requests that a default branch corrects: %w", err)
	}
	corrected, err = appendFinalizedEvents(ctx, tx, broker, finalizedCorrections, repo, after, until)
	return corrected, more, err
}
