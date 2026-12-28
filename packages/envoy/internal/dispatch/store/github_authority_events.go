package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const GitHubAuthorityChannel = "dispatch_github_authority"

// GitHubAuthorityChange is what one event ends. RevokedAt is when GitHub's revocation of
// GitHubUserID arrived: a connection linked since then stands, since the revocation is of one that
// it replaced. The zero time ends each of them.
type GitHubAuthorityChange struct {
	RepositoryIDs   []int64
	Repositories    []string
	EveryRepository bool
	GitHubUserID    int64
	RevokedAt       time.Time
}

type GitHubAuthorityEnded struct {
	Repositories int64
	Connections  int64
}

func EndGitHubAuthority(ctx context.Context, tx pgx.Tx, change GitHubAuthorityChange) (GitHubAuthorityEnded, error) {
	var ended GitHubAuthorityEnded
	if change.EveryRepository || len(change.RepositoryIDs) > 0 || len(change.Repositories) > 0 {
		tag, err := tx.Exec(ctx, `update github_repository_generations set generation = generation + 1
			where $3 or repository_id = any($1::bigint[]) or repository = any($2::text[])
			or (repository_id is null and cardinality($1::bigint[]) > 0)`,
			change.RepositoryIDs, change.Repositories, change.EveryRepository)
		if err != nil {
			return ended, fmt.Errorf("move the repository generations: %w", err)
		}
		ended.Repositories = tag.RowsAffected()
		if ended.Repositories > 0 {
			if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, GitHubAuthorityChannel); err != nil {
				return ended, fmt.Errorf("announce the repository generations: %w", err)
			}
		}
	}
	if change.GitHubUserID > 0 {
		var issuers, subjects []string
		err := tx.QueryRow(ctx, `with ended as (
				update github_connections set state = 'reconnect_required', access_token = null,
				refresh_token = null, connection_generation = connection_generation + 1, updated_at = clock_timestamp()
				where github_user_id = $1 and state <> 'unlinked' and (updated_at <= $2 or $3)
				returning issuer, subject)
			select coalesce(array_agg(issuer order by issuer, subject), '{}'), coalesce(array_agg(subject order by issuer, subject), '{}') from ended`,
			change.GitHubUserID, change.RevokedAt, change.RevokedAt.IsZero()).Scan(&issuers, &subjects)
		if err != nil {
			return ended, fmt.Errorf("end the GitHub connections of user %d: %w", change.GitHubUserID, err)
		}
		ended.Connections = int64(len(subjects))
		if _, err := tx.Exec(ctx, `delete from github_reader_proofs p using unnest($1::text[], $2::text[]) e(issuer, subject)
			where p.issuer = e.issuer and p.subject = e.subject`, issuers, subjects); err != nil {
			return ended, fmt.Errorf("delete the reader proofs of user %d: %w", change.GitHubUserID, err)
		}
	}
	return ended, nil
}

func (s GitHubSnippets) Generations(ctx context.Context, repositories []string) (map[string]int64, error) {
	rows, err := s.Pool.Query(ctx, `select repository, generation from github_repository_generations
		where repository = any($1::text[])`, repositories)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	generations := make(map[string]int64, len(repositories))
	for rows.Next() {
		var repository string
		var generation int64
		if err := rows.Scan(&repository, &generation); err != nil {
			return nil, err
		}
		generations[repository] = generation
	}
	return generations, rows.Err()
}
