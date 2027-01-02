package github

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AuthorityChannel is notified when EndAuthority moves a repository's generation.
const AuthorityChannel = "dispatch_github_authority"

type AuthorityChange struct {
	RepositoryIDs   []int64
	Repositories    []string
	EveryRepository bool
	GitHubUserID    int64
}

type AuthorityEnded struct {
	Repositories int64
	Connections  int64
}

// EndAuthority ends what change names in its caller's transaction, so that the event that says so
// commits with it.
func EndAuthority(ctx context.Context, tx pgx.Tx, change AuthorityChange) (AuthorityEnded, error) {
	var ended AuthorityEnded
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
			if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, AuthorityChannel); err != nil {
				return ended, fmt.Errorf("announce the repository generations: %w", err)
			}
		}
	}
	if change.GitHubUserID > 0 {
		tag, err := endConnections(ctx, tx, revokedAtGitHub, change.GitHubUserID)
		if err != nil {
			return ended, fmt.Errorf("end the GitHub connections of user %d: %w", change.GitHubUserID, err)
		}
		ended.Connections = tag.RowsAffected()
		if _, err := tx.Exec(ctx, `delete from github_reader_proofs where github_user_id = $1`, change.GitHubUserID); err != nil {
			return ended, fmt.Errorf("delete the reader proofs of user %d: %w", change.GitHubUserID, err)
		}
	}
	return ended, nil
}

// GenerationsForNobody reads for the server alone: a generation says nothing of who may see its repository.
func GenerationsForNobody(ctx context.Context, q store.Queryer, repositories []string) (map[string]int64, error) {
	generations := make(map[string]int64, len(repositories))
	err := store.AsOwnerIn(ctx, q, OwnerReadsSnippetGenerations, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `select repository, generation from github_repository_generations
			where repository = any($1::text[])`, repositories)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var repository string
			var generation int64
			if err := rows.Scan(&repository, &generation); err != nil {
				return err
			}
			generations[repository] = generation
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return generations, nil
}

// StartGenerationForNobody makes the generation row of repository where it has none, as Claim does, and answers
// its generation. It reads for the server alone, as GenerationsForNobody does.
func StartGenerationForNobody(ctx context.Context, q store.Queryer, repository string) (int64, error) {
	var generation int64
	err := store.AsOwnerIn(ctx, q, OwnerStartsComparedGeneration, func(q store.Queryer) error {
		return q.QueryRow(ctx, `with started as (
				insert into github_repository_generations (repository) values ($1) on conflict do nothing returning generation
			)
			select generation from started
			union all
			select generation from github_repository_generations where repository = $1
			limit 1`, repository).Scan(&generation)
	})
	if err != nil {
		return 0, fmt.Errorf("start the generation of %s: %w", repository, err)
	}
	return generation, nil
}
