package specresults

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type RepositoryIDs struct {
	ID, OwnerID int64
}

// ReadRepositoryIDs proves the numeric identities behind one configured name through the App.
// A redirect to a differently named repository does not prove that name.
func ReadRepositoryIDs(ctx context.Context, client *githubapp.Client, token, repository string) (RepositoryIDs, error) {
	owner, name, _ := strings.Cut(repository, "/")
	var response struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
		Owner    struct {
			ID int64 `json:"id"`
		} `json:"owner"`
	}
	if err := client.ReadRepositoryObject(ctx, token, repository, githubapp.RepoPath(owner, name), &response); err != nil {
		return RepositoryIDs{}, err
	}
	if response.ID <= 0 || response.Owner.ID <= 0 || !strings.EqualFold(response.FullName, repository) {
		return RepositoryIDs{}, fmt.Errorf("GitHub did not identify the repository and owner of %s", repository)
	}
	return RepositoryIDs{ID: response.ID, OwnerID: response.Owner.ID}, nil
}

// DefaultRepositoryIDs distinguishes a different default, a pending confirmation and a refusal.
func DefaultRepositoryIDs(ctx context.Context, q store.Queryer, project, repository string) (ids RepositoryIDs, refusal string, matches bool, err error) {
	err = q.QueryRow(ctx, `
		select coalesce(i.repo_id, 0), coalesce(i.owner_id, 0), coalesce(i.refusal, '')
		from projects p left join project_default_repo_ids i
			on i.project = p.key and i.repo = lower(p.default_repo)
		where p.key = $1 and lower(p.default_repo) = lower($2)`, project, repository).Scan(&ids.ID, &ids.OwnerID, &refusal)
	if errors.Is(err, pgx.ErrNoRows) {
		return RepositoryIDs{}, "", false, nil
	}
	if err != nil {
		return RepositoryIDs{}, "", false, fmt.Errorf("read the default repository IDs of %s: %w", project, err)
	}
	return ids, refusal, true, nil
}

// RecordDefaultRepositoryIDs writes a new pin only after an authorized repository set.
// Where the name did not change, its project trigger does not mark the checks owed.
func RecordDefaultRepositoryIDs(ctx context.Context, tx pgx.Tx, project, repository string, ids RepositoryIDs, sameName bool) error {
	_, err := tx.Exec(ctx, `
		with prior as (
			select repo_id from project_default_repo_ids
			where project = $1 and repo = lower($2) and repo_id is not null
		), written as (
			insert into project_default_repo_ids (project, repo, repo_id, owner_id)
			values ($1, lower($2), $3, $4)
			on conflict (project, repo) do update set repo_id = excluded.repo_id, owner_id = excluded.owner_id, refusal = null
			where (project_default_repo_ids.repo_id, project_default_repo_ids.owner_id)
				is distinct from (excluded.repo_id, excluded.owner_id)
			returning repo_id
		)
		select check_states_owe_project($1) from written where $5 and not exists (select 1 from prior)
		union all
		select check_states_owe_pull_request($2, heads.number)
		from (
			select distinct h.number from pull_request_heads h
			where lower(h.repo) = lower($2) and h.state = 'open'
			  and exists (select 1 from written) and exists (select 1 from prior)
		) heads`, project, repository, ids.ID, ids.OwnerID, sameName)
	if err != nil {
		return fmt.Errorf("record the default repository IDs of %s: %w", project, err)
	}
	return nil
}

type ProjectOwingRepositoryIDs struct {
	Project, Repo string
}

func ProjectsOwingRepositoryIDs(ctx context.Context, q store.Queryer, change store.GitHubAuthorityChange) ([]ProjectOwingRepositoryIDs, error) {
	rows, err := q.Query(ctx, `
		select p.key, p.default_repo from projects p
		where p.default_repo is not null and not exists (
			select 1 from project_default_repo_ids i where i.project = p.key and i.repo = lower(p.default_repo))
		and ($3 or lower(p.default_repo) = any($2::text[]) or lower(p.default_repo) in (
			select lower(repository) from github_repository_generations where repository_id = any($1::bigint[])
			union
			select lower(repository) from github_repository_visibility where repository_id = any($1::bigint[])
			union
			select lower(repo) from pull_request_texts where base_repo_id = any($1::bigint[])
			union
			select repo from project_default_repo_ids where repo_id = any($1::bigint[])))
		order by p.default_repo, p.key`, change.RepositoryIDs, change.Repositories, change.EveryRepository)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ProjectOwingRepositoryIDs])
}

func knownRepositoryIDs(ctx context.Context, q store.Queryer, repository string) ([]RepositoryIDs, error) {
	rows, err := q.Query(ctx, `
		select base_repo_id, 0::bigint from pull_request_texts where lower(repo) = lower($1) and base_repo_id is not null
		union
		select repository_id, 0::bigint from github_repository_visibility where lower(repository) = lower($1)
		union
		select repo_id, owner_id from project_default_repo_ids where repo = lower($1) and repo_id is not null
		order by 1`, repository)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[RepositoryIDs])
}

// FillDefaultRepositoryIDs rechecks the default under the same lock as the setter. The fill
// must not override a concurrent set or an earlier fill, even when the name has not changed.
func FillDefaultRepositoryIDs(ctx context.Context, tx pgx.Tx, pending ProjectOwingRepositoryIDs, ids RepositoryIDs) error {
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(pending.Project)); err != nil {
		return err
	}
	known, err := knownRepositoryIDs(ctx, tx, pending.Repo)
	if err != nil {
		return err
	}
	var repo, owner *int64
	var refusal *string
	for _, previous := range known {
		if previous.ID != ids.ID {
			message := fmt.Sprintf("GitHub now names repository %d, but Dispatch previously read repository %d under this name", ids.ID, previous.ID)
			refusal = &message
			break
		}
		if previous.OwnerID != 0 && previous.OwnerID != ids.OwnerID {
			message := fmt.Sprintf("GitHub now names owner %d, but Dispatch previously read owner %d under this repository name", ids.OwnerID, previous.OwnerID)
			refusal = &message
			break
		}
	}
	if refusal == nil {
		repo, owner = &ids.ID, &ids.OwnerID
	}
	_, err = tx.Exec(ctx, `
		with written as (
			insert into project_default_repo_ids (project, repo, repo_id, owner_id, refusal)
			select key, lower(default_repo), $3, $4, $5 from projects
			where key = $1 and lower(default_repo) = lower($2)
			on conflict (project, repo) do nothing
			returning repo_id
		)
		select check_states_owe_project($1) from written where repo_id is not null`, pending.Project, pending.Repo, repo, owner, refusal)
	return err
}
