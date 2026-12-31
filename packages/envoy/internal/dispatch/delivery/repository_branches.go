package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	repositoryBranchStaleAfter = time.Hour
	repositoryBranchRetryAfter = 2 * WindowReconcileInterval
	repositoryBranchPassLimit  = 45 * time.Second
	repositoryBranchReadLimit  = 25 * time.Second
	repositoryBranchWriteLimit = 15 * time.Second
	repositoryBranchDelayLimit = 5 * time.Second
)

const repositoryBranchesQuery = `
	with repositories as (
		select lower(default_repo) as repo from projects where default_repo is not null
		union
		select lower(repo) from issues where repo is not null
		union
		select lower(repo) from pull_request_heads where issue_key is not null and attribution_complete
		union
		select lower(repo) from delivery_pull_requests where issue_key is not null
	)
	select repositories.repo from repositories
	left join repository_default_branches b using (repo)
	left join repository_default_branch_read_retries retry using (repo)
	where (b.read_at is null or b.read_at <= statement_timestamp() - $1::interval or exists (
			select from (select key, default_repo from projects union select project_key, repo from issues) n(project, repo)
			where lower(n.repo) = repositories.repo and not exists (select from project_repository_ids r
				where r.project = n.project and r.repo = repositories.repo)))
		and (retry.retry_at is null or retry.retry_at <= statement_timestamp())
		and ($2::text = '' or repositories.repo = $2)
	order by coalesce(retry.retry_at, b.read_at) nulls first, repositories.repo`

// RefreshRepositoryBranches is one pass over the repositories whose default branch or GitHub id is
// due a read, at most repositoryBranchPassLimit long. The repository that has waited longest goes
// first. One whose read or write fails waits before its next try, and that wait is stored even where
// the failed write used up the time of the pass, so no repository can be the first of every pass.
func RefreshRepositoryBranches(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client) error {
	return refreshRepositoryBranches(ctx, pool, broker, client, "")
}

func refreshRepositoryBranches(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repository string) error {
	pass, cancel := context.WithTimeout(ctx, repositoryBranchPassLimit)
	defer cancel()
	return refreshRepositoryBranchesIn(ctx, pass, pool, broker, client, repository)
}

func refreshRepositoryBranchesIn(ctx, pass context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repository string) error {
	pass = githubrate.WithCaller(pass, "repository_branches")
	rows, err := pool.Query(pass, repositoryBranchesQuery, repositoryBranchStaleAfter, repository)
	if err != nil {
		return fmt.Errorf("list the repositories Dispatch resolves: %w", err)
	}
	repositories, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list the repositories Dispatch resolves: %w", err)
	}
	var failures []error
	for _, repo := range repositories {
		if err := pass.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		readAt := time.Now()
		readCtx, cancelRead := context.WithTimeout(pass, repositoryBranchReadLimit)
		answer, err := readRepository(readCtx, client, repo)
		cancelRead()
		if err == nil && answer.DefaultBranch == "" {
			err = errors.New("GitHub returned no default branch")
		}
		if err != nil {
			if err := pass.Err(); err != nil {
				return errors.Join(append(failures, err)...)
			}
			delay := repositoryBranchRetryAfter
			if cannotSeeRepository(err) {
				delay = repositoryBranchStaleAfter
			} else {
				failures = append(failures, fmt.Errorf("read the default branch of %s: %w", repo, err))
			}
			if err := delayRepositoryRead(ctx, pool, repo, readAt.Add(delay)); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		if err := errors.Join(recordRepositoryBranch(pass, pool, broker, repo, answer.DefaultBranch, readAt),
			recordProjectRepositoryIDs(pass, pool, repo, answer.ID)); err != nil {
			failures = append(failures, err)
			if ctx.Err() == nil {
				failures = append(failures, delayRepositoryRead(ctx, pool, repo, readAt.Add(repositoryBranchRetryAfter)))
			}
		}
	}
	return errors.Join(failures...)
}

func delayRepositoryRead(ctx context.Context, pool *store.Pool, repo string, until time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, repositoryBranchDelayLimit)
	defer cancel()
	if _, err := duty.ExecFenced(ctx, pool, `
		insert into repository_default_branch_read_retries (repo, retry_at) values ($1, $2)
		on conflict (repo) do update set retry_at = excluded.retry_at`, repo, until); err != nil {
		return fmt.Errorf("delay the next default branch read of %s: %w", repo, err)
	}
	return nil
}

// recordProjectRepositoryIDs records GitHub's id of repo, from its repository read, for each project
// that names repo as its default repository or as an issue's own. A recorded id never changes, so
// a rename keeps it and a repository that later reuses the name is not the project's.
func recordProjectRepositoryIDs(ctx context.Context, pool *store.Pool, repo string, id int64) error {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin recording the GitHub id of %s: %w", repo, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	_, err = tx.Exec(ctx, `insert into project_repository_ids (project, repo, repository_id)
		select n.project, lower($1), nullif($2::bigint, 0) from (select key from projects where lower(default_repo) = lower($1)
			union select project_key from issues where lower(repo) = lower($1)) n(project)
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
// project that names repo, GitHub's id of it, so a project's id is recorded at its setup.
func RecordProjectRepository(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repo string) error {
	readAt := time.Now()
	readCtx, cancel := context.WithTimeout(githubrate.WithCaller(ctx, "repository_branches"), repositoryBranchReadLimit)
	answer, err := readRepository(readCtx, client, repo)
	cancel()
	if err != nil {
		return fmt.Errorf("read %s: %w", repo, err)
	}
	return errors.Join(recordRepositoryBranch(ctx, pool, broker, repo, answer.DefaultBranch, readAt),
		recordProjectRepositoryIDs(ctx, pool, repo, answer.ID))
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
	), cleared_retry as (
		delete from repository_default_branch_read_retries where repo = lower($1) and exists(select 1 from written)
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
	var corrected []model.Event
	if err := pool.InBackground(ctx, store.BackgroundStep{
		Name: "repository-branches", Subject: repo,
		Options: pgx.TxOptions{IsoLevel: pgx.ReadCommitted},
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			if err := duty.CheckFence(ctx, tx); err != nil {
				return err
			}
			corrected, err = writeRepositoryBranchInTx(ctx, tx, broker, repo, branch, readAt, writeWindow)
			return err
		},
		Work: func(context.Context, pgx.Tx) error { return nil },
	}); err != nil {
		return err
	}
	for _, event := range corrected {
		broker.Publish(event)
	}
	return nil
}

func writeRepositoryBranchInTx(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo, branch string, readAt time.Time,
	writeWindow func(context.Context, pgx.Tx) (bool, error),
) ([]model.Event, error) {
	if err := store.LockAdvisory(ctx, tx, store.AdvisoryLock{Key: repositoryBranchLockKey, Arg: strings.ToLower(repo)}); err != nil {
		return nil, err
	}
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
	if broker == nil || !changed && !windowChanged {
		return nil, nil
	}
	return appendFinalizedEvents(ctx, tx, broker, finalizedCorrections, repo)
}
