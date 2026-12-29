package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	GitHubRepositoryObservationDelivery = "github_delivery"
	GitHubRepositoryObservationREST     = "repository_authority_rest"
)

var GitHubRepositoryObservationSources = []string{GitHubRepositoryObservationDelivery, GitHubRepositoryObservationREST}

type GitHubRepositoryObservation struct {
	Source, SourceKey                                 string
	RepositoryID                                      int64
	Repository, PreviousRepository, QueriedRepository string
	Action, Visibility                                string
	ObservedAt                                        time.Time
}

// RecordGitHubRepositoryObservation keeps delivery evidence immutable and only extends the read
// times of an identical REST fact; neither source writes grants or current-name state.
//
// An observation that renames a repository settles each pull request to which it gives a hidden claim, and waits for its
// writers. A retry would find the same work, so the default statement timeout does not end it.
func RecordGitHubRepositoryObservation(ctx context.Context, tx pgx.Tx, observation GitHubRepositoryObservation) (bool, error) {
	tag, err := ExecLockWaitTag(ctx, tx, `insert into github_repository_observations as o
		(source,source_key,repository_id,repository,previous_repository,queried_repository,action,visibility,observed_at,last_observed_at)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$9)
		on conflict (source,source_key) do update
		set observed_at = least(o.observed_at,excluded.observed_at),
		    last_observed_at = greatest(o.last_observed_at,excluded.last_observed_at)
		where o.source = 'repository_authority_rest'
			and o.repository_id = excluded.repository_id
			and o.queried_repository = excluded.queried_repository
			and o.visibility = excluded.visibility`,
		observation.Source, observation.SourceKey, observation.RepositoryID, observation.Repository,
		observation.PreviousRepository, observation.QueriedRepository, observation.Action, observation.Visibility, observation.ObservedAt)
	if err != nil {
		return false, fmt.Errorf("record repository identity observation: %w", err)
	}
	return tag.RowsAffected() != 0, nil
}

// RepositoryNameNowSQL is the owner/name that the last stored rename gave the repository with the id that is
// SQL. It gives no name where GitHub answered for the repository under one that no stored rename holds: a rename
// is missing then, and only GitHub knows which name is the last.
func RepositoryNameNowSQL(id string) string {
	return `select last.repository from (
		select repository from public.github_repository_observations
		where source = 'github_delivery' and repository_id = ` + id + `
		order by observed_at desc, source_key desc limit 1
	) last
	where not exists (
		select from public.github_repository_observations answered
		where answered.source = 'repository_authority_rest' and answered.repository_id = ` + id + ` and not exists (
			select from public.github_repository_observations known
			where known.source = 'github_delivery' and known.repository_id = ` + id + `
				and lower(answered.queried_repository) in (lower(known.repository), lower(known.previous_repository))))`
}

// RepositoryNameNow is the owner/name that the last stored rename gave the repository that GitHub
// knows by id.
func RepositoryNameNow(ctx context.Context, q Queryer, id int64) (string, bool, error) {
	var name string
	err := q.QueryRow(ctx, RepositoryNameNowSQL("$1"), id).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read the name of a renamed repository: %w", err)
	}
	return name, true, nil
}

// RepositoryIdentitiesSQL is each stored owner/name, in lower case, with the id of the repository that
// GitHub last gave it to. A name can be used again after a rename, so two names are one repository only
// where their ids are equal.
const RepositoryIdentitiesSQL = `select distinct on (named.name) named.name, o.repository_id
	from public.github_repository_observations o
	cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)
	where named.name <> ''
	order by named.name, o.last_observed_at desc, o.repository_id desc`

// RenamedRepository is the owner/name now of the repository that was renamed or transferred away
// from name, a lower-case owner/name, and false where Dispatch stores no such rename.
func RenamedRepository(ctx context.Context, q Queryer, name string) (string, bool, error) {
	var id int64
	err := q.QueryRow(ctx, `select repository_id from (`+RepositoryIdentitiesSQL+`) known where name = $1`, name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read a stored rename: %w", err)
	}
	now, known, err := RepositoryNameNow(ctx, q, id)
	return now, known && !strings.EqualFold(now, name), err
}

type RepositoryIdentityCursor struct {
	Cycle int64
	After string
}

func ReadRepositoryIdentityCursor(ctx context.Context, q Queryer) (RepositoryIdentityCursor, error) {
	var cursor RepositoryIdentityCursor
	if err := q.QueryRow(ctx, `select cycle,after_repository from github_repository_identity_cursor where singleton`).
		Scan(&cursor.Cycle, &cursor.After); err != nil {
		return cursor, fmt.Errorf("read repository identity cursor: %w", err)
	}
	return cursor, nil
}

// CommitRepositoryIdentityBatch advances only the cursor read before the provider calls and
// records its completed evidence in the same transaction, without holding SQL across those calls.
func CommitRepositoryIdentityBatch(ctx context.Context, pool *Pool, expected RepositoryIdentityCursor, through string, exhausted bool, observations []GitHubRepositoryObservation) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var next RepositoryIdentityCursor
	err = tx.QueryRow(ctx, `update github_repository_identity_cursor
		set cycle = cycle + case when $4 then 1 else 0 end,
		    after_repository = case when $4 then '' else $3 end
		where singleton and cycle = $1 and after_repository = $2
		returning cycle,after_repository`, expected.Cycle, expected.After, through, exhausted).
		Scan(&next.Cycle, &next.After)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("advance repository identity cursor: %w", err)
	}
	for _, observation := range observations {
		if _, err := RecordGitHubRepositoryObservation(ctx, tx, observation); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}
