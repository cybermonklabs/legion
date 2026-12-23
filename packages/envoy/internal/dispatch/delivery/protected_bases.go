package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const configuredRepositories = `
	select key as project, lower(default_repo) as repo from projects where default_repo is not null
	union all
	select project_key, lower(repo) from issues where repo is not null`

// ProjectConfiguresRepository does not grant configuration authority through a pull request link.
func ProjectConfiguresRepository(ctx context.Context, q store.Queryer, project, repo string) (bool, error) {
	var configured bool
	err := q.QueryRow(ctx, `select exists (select 1 from (`+configuredRepositories+`) c
		where ($1='' or c.project = $1) and c.repo = lower($2))`, project, repo).Scan(&configured)
	return configured, err
}

// PutProtectedBases replaces the explicitly configured refs without removing the seeded default.
func PutProtectedBases(ctx context.Context, tx pgx.Tx, repo string, bases []string) ([]string, error) {
	repo = strings.ToLower(repo)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('repository-protected-bases:' || $1, 0))`, repo); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `delete from repository_protected_bases
		where repo = $1 and source = 'explicit' and not (base_ref = any($2))`, repo, bases); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `insert into repository_protected_bases (repo, base_ref, source)
		select $1, ref, 'explicit' from unnest($2::text[]) ref on conflict do nothing`, repo, bases); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select distinct base_ref from repository_protected_bases where repo = $1 order by base_ref`, repo)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (r *Reconcile) seedProtectedBases(ctx context.Context) error {
	rows, err := r.pool.Query(ctx, `select distinct c.repo from (`+configuredRepositories+`) c
		where c.repo <> '' and not exists (select 1 from repository_protected_bases b
			where b.repo = c.repo and b.source = 'github_default') order by c.repo`)
	if err != nil {
		return err
	}
	repositories, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var failures []error
	for _, repo := range repositories {
		if err := seedProtectedDefault(ctx, r.pool, r.github, repo); err != nil && !cannotSeeRepository(err) {
			failures = append(failures, fmt.Errorf("seed protected default for %s: %w", repo, err))
		}
	}
	return errors.Join(failures...)
}

func ensureProtectedBase(ctx context.Context, pool *store.Pool, client *githubapp.Client, repo, base string) error {
	if client == nil {
		return nil
	}
	needsSeed, err := protectedBaseNeedsDefault(ctx, pool, repo, base)
	if err != nil || !needsSeed {
		return err
	}
	return seedProtectedDefault(ctx, pool, client, repo)
}

func protectedBaseNeedsDefault(ctx context.Context, q store.Queryer, repo, base string) (bool, error) {
	var needsSeed bool
	err := q.QueryRow(ctx, `select exists (select 1 from (`+configuredRepositories+`) c where c.repo=lower($1))
		and not exists (select 1 from repository_protected_bases b
			where b.repo=lower($1) and (b.source='github_default' or b.base_ref=$2))`, repo, base).Scan(&needsSeed)
	return needsSeed, err
}

func seedProtectedDefault(ctx context.Context, pool *store.Pool, client *githubapp.Client, repo string) error {
	answer, err := readRepository(ctx, client, repo)
	if err != nil {
		return err
	}
	if answer.DefaultBranch == "" || !strings.EqualFold(answer.FullName, repo) {
		return fmt.Errorf("repository metadata did not name a default branch for %s", repo)
	}
	_, err = pool.Exec(ctx, `insert into repository_protected_bases (repo, base_ref, source)
		select lower($1), $2, 'github_default'
		where exists (select 1 from (`+configuredRepositories+`) c where c.repo = lower($1))
		on conflict do nothing`, repo, answer.DefaultBranch)
	return err
}
