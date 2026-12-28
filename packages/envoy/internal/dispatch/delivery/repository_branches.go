package delivery

import (
	"context"
	"errors"
	"fmt"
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
	where (b.read_at is null or b.read_at <= statement_timestamp() - $1::interval)
		and (retry.retry_at is null or retry.retry_at <= statement_timestamp())
	order by repositories.repo`

func RefreshRepositoryBranches(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client) error {
	ctx, cancel := context.WithTimeout(ctx, repositoryBranchPassLimit)
	defer cancel()
	ctx = githubrate.WithCaller(ctx, "repository_branches")
	rows, err := pool.Query(ctx, repositoryBranchesQuery, repositoryBranchStaleAfter)
	if err != nil {
		return fmt.Errorf("list the repositories Dispatch resolves: %w", err)
	}
	repositories, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list the repositories Dispatch resolves: %w", err)
	}
	var failures []error
	for _, repo := range repositories {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		readAt := time.Now()
		readCtx, cancelRead := context.WithTimeout(ctx, repositoryBranchReadLimit)
		answer, err := readRepository(readCtx, client, repo)
		cancelRead()
		if err == nil && answer.DefaultBranch == "" {
			err = errors.New("GitHub returned no default branch")
		}
		if err != nil {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(failures, err)...)
			}
			delay := repositoryBranchRetryAfter
			if cannotSeeRepository(err) {
				delay = repositoryBranchStaleAfter
			} else {
				failures = append(failures, fmt.Errorf("read the default branch of %s: %w", repo, err))
			}
			if _, err := pool.Exec(ctx, `
				insert into repository_default_branch_read_retries (repo, retry_at) values ($1, $2)
				on conflict (repo) do update set retry_at = excluded.retry_at`, repo, readAt.Add(delay)); err != nil {
				failures = append(failures, fmt.Errorf("delay the next default branch read of %s: %w", repo, err))
			}
			continue
		}
		if err := recordRepositoryBranch(ctx, pool, broker, repo, answer.DefaultBranch, readAt); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

const repositoryBranchLockKey = `hashtextextended('dispatch.repository-default-branch:' || lower(repo), 0)`

func lockRepositoryHeadWrites(ctx context.Context, tx pgx.Tx, repositories []string) error {
	return store.ExecLockWait(ctx, tx, `
		select pg_advisory_xact_lock_shared(`+repositoryBranchLockKey+`)
		from (select distinct lower(repo) as repo from unnest($1::text[]) named(repo) order by 1) locked`, repositories)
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
	ctx, cancel := context.WithTimeout(ctx, repositoryBranchWriteLimit)
	defer cancel()
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(`+repositoryBranchLockKey+`)
		from (values ($1::text)) named(repo)`, repo); err != nil {
		return err
	}
	var changed bool
	if err := tx.QueryRow(ctx, recordRepositoryBranchQuery, repo, branch, readAt).Scan(&changed); err != nil {
		return err
	}
	var windowChanged bool
	if writeWindow != nil {
		windowChanged, err = writeWindow(ctx, tx)
		if err != nil {
			return err
		}
	}
	var corrected []model.Event
	if broker != nil && (changed || windowChanged) {
		corrected, err = appendFinalizedEvents(ctx, tx, broker, finalizedCorrections, repo)
		if err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for _, event := range corrected {
		broker.Publish(event)
	}
	return nil
}
