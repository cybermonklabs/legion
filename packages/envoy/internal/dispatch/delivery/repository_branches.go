package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const repositoryBranchesQuery = `
	select lower(default_repo) as repo from projects where default_repo is not null
	union
	select lower(repo) from issues where repo is not null
	union
	select lower(repo) from pull_request_heads where issue_key is not null and attribution_complete
	union
	select lower(repo) from delivery_pull_requests where issue_key is not null
	order by repo`

func RefreshRepositoryBranches(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client) error {
	ctx = githubrate.WithCaller(ctx, "repository_branches")
	rows, err := pool.Query(ctx, repositoryBranchesQuery)
	if err != nil {
		return fmt.Errorf("list the repositories Dispatch resolves: %w", err)
	}
	repositories, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list the repositories Dispatch resolves: %w", err)
	}
	var failures []error
	for _, repo := range repositories {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		readAt := time.Now()
		answer, err := readRepository(ctx, client, repo)
		if cannotSeeRepository(err) {
			continue
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("read the default branch of %s: %w", repo, err))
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
		select default_branch from repository_default_branches where repo = lower($1)
	), written as (
		insert into repository_default_branches (repo, default_branch, read_at)
		values (lower($1), $2, $3)
		on conflict (repo) do update set default_branch = excluded.default_branch, read_at = excluded.read_at
		where repository_default_branches.read_at < excluded.read_at
		returning 1
	)
	select exists(select 1 from written) and (select default_branch from prior) is distinct from $2::text`

func recordRepositoryBranch(ctx context.Context, pool *store.Pool, broker *events.Broker, repo, branch string, readAt time.Time) error {
	if branch == "" {
		return nil
	}
	if err := writeRepositoryBranch(ctx, pool, broker, repo, branch, readAt); err != nil {
		return fmt.Errorf("record the default branch of %s: %w", repo, err)
	}
	return nil
}

func writeRepositoryBranch(ctx context.Context, pool *store.Pool, broker *events.Broker, repo, branch string, readAt time.Time) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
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
	var corrected []model.Event
	if changed {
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
