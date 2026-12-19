package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// GitHubAuthorityChannel is the Postgres channel that EndGitHubAuthority notifies in the
// transaction of a GitHub authority event that moved a repository generation. Postgres delivers
// the notification only when that transaction commits. The notification carries no payload. Each
// Dispatch process that hears it reads the durable generations again and removes its hot copies of
// each repository whose generation moved (api's runGitHubSnippetEvictions). The notification is a
// hint and never authority: every snippet request reads the durable generation before it returns
// lines, so a process that misses a notification still serves no older authority.
const GitHubAuthorityChannel = "dispatch_github_authority"

// GitHubAuthorityChange is what one verified GitHub authority event ends. Each field can only end
// authority. None of them grants a reader anything.
type GitHubAuthorityChange struct {
	// RepositoryIDs are GitHub's numeric ids of the repositories that the event names. A
	// repository's generation row holds its id once a visibility decision for it was published.
	RepositoryIDs []int64
	// Repositories are the names that a repository event's repository has now, in lower case as
	// Dispatch keeps its rows. A cold read that started before the event holds a generation row with
	// no id yet, and the name is what ends that read's answer.
	Repositories []string
	// EveryRepository ends every repository's evidence. An installation event is sent with it when
	// its list of repositories did not fit its envelope.
	EveryRepository bool
	// GitHubUserID is the numeric GitHub user whose authorization of the App was revoked, or 0.
	GitHubUserID int64
}

// GitHubAuthorityEnded counts what EndGitHubAuthority ended.
type GitHubAuthorityEnded struct {
	// Repositories is how many repository generations moved.
	Repositories int64
	// Connections is how many GitHub connections ended.
	Connections int64
}

// EndGitHubAuthority ends, in tx, the authority that change names, and answers what it ended.
//
// It moves the generation of each repository that the change names by id or by name, or of every
// repository. A moved generation ends every visibility decision and every private-reader proof
// that a read made at an earlier generation (githubauthority.Judge), on every process at once,
// because each request reads the generation from this row. A claimed read that started before the
// move cannot publish its answer afterwards, because Publish compares the generation that the read
// started at with this row, under the row's lock. When a generation moved, it notifies
// GitHubAuthorityChannel.
// It also invalidates cold reads whose row has no numeric id yet.
// Their repository identity is not known until GitHub answers.
//
// For a revoked authorization, it ends every connection of that GitHub user that is not unlinked:
// the state becomes reconnect_required, both sealed tokens are removed, and the connection
// generation moves, so no proof made under the old generation stands and no refresh or callback
// that started before the end can write over it. It also deletes that user's reader proofs. It
// changes no connection of another GitHub user and no repository generation, so the proofs of
// every other reader of the same repository stand.
//
// Each write is a try (TryWrite): a generation row a publication or a claim holds, and a
// connection or a proof row a link, a refresh, an unlink or a publication holds, end it with
// ErrRowsBusy, waiting for none, for a caller under Pool.RunHolding to wait for outside tx and
// write again.
func EndGitHubAuthority(ctx context.Context, tx pgx.Tx, change GitHubAuthorityChange) (GitHubAuthorityEnded, error) {
	var ended GitHubAuthorityEnded
	if change.EveryRepository || len(change.RepositoryIDs) > 0 || len(change.Repositories) > 0 {
		tag, err := TryWrite(ctx, tx, `update github_repository_generations set generation = generation + 1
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
		tag, err := TryWrite(ctx, tx, `update github_connections set state = 'reconnect_required', access_token = null,
			refresh_token = null, connection_generation = connection_generation + 1, updated_at = clock_timestamp()
			where github_user_id = $1 and state <> 'unlinked'`, change.GitHubUserID)
		if err != nil {
			return ended, fmt.Errorf("end the GitHub connections of user %d: %w", change.GitHubUserID, err)
		}
		ended.Connections = tag.RowsAffected()
		if _, err := TryWrite(ctx, tx, `delete from github_reader_proofs where github_user_id = $1`, change.GitHubUserID); err != nil {
			return ended, fmt.Errorf("delete the reader proofs of user %d: %w", change.GitHubUserID, err)
		}
	}
	return ended, nil
}

// Generations answers the durable invalidation generation of each of repositories that has a
// generation row. A repository with no row has no entry, which a reader takes as generation zero.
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
