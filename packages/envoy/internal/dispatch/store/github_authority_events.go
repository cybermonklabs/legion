package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const GitHubAuthorityChannel = "dispatch_github_authority"

// GitHubAuthorityChange is the authority a GitHub event ends. GitHubUserID names a user whose grant
// of the App was revoked. The revocation ends each connection of the user that is not unlinked and
// deletes the user's reader proofs, but when ConnectionsWrittenBy is not zero it ends only the
// connections linked at or before that time (github_connections.linked_at, which only
// CompleteLink writes) and keeps the proofs of a connection it left. A connection with no
// linked_at, as each one linked before that column was added, counts as linked before that time.
//
// Only an envelope the intake parked sets ConnectionsWrittenBy, in the reconcile's replay and in a
// delivery of it after the park, to the time the intake parked the revocation
// (delivery_owed_envelopes.owed_since: Postgres's statement time after the park takes its delivery
// lock, on the same clock that writes linked_at). GitHub sends the revocation after it revokes the
// grant, and the intake parks it at least envelopeParkAge (35 minutes) after the stream stored it,
// or after the listener received it where the stream's time cannot be read (githubAuthorityHandBack).
// A link writes linked_at within its own request, seconds after its token exchange with GitHub.
// So a link whose token exchange came before the revocation does not write linked_at after the
// park, and a connection linked after the park was linked after the grant was revoked.
// The cut-off is not updated_at: a
// refresh moves updated_at and links nothing, and a refresh stored after the park can hold a token
// GitHub issued before it revoked the grant. A link written between the receipt and the park is
// ended with the rest: that fails closed.
//
// What it misses: a link whose request takes longer than the time from the revocation to the park
// (a token exchange before the revocation, and its linked_at written after the park) is left.
type GitHubAuthorityChange struct {
	RepositoryIDs        []int64
	Repositories         []string
	EveryRepository      bool
	GitHubUserID         int64
	ConnectionsWrittenBy time.Time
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
		var writtenBy *time.Time
		if !change.ConnectionsWrittenBy.IsZero() {
			writtenBy = &change.ConnectionsWrittenBy
		}
		tag, err := tx.Exec(ctx, `update github_connections set state = 'reconnect_required', access_token = null,
			refresh_token = null, connection_generation = connection_generation + 1, updated_at = clock_timestamp()
			where github_user_id = $1 and state <> 'unlinked' and ($2::timestamptz is null or linked_at is null or linked_at <= $2::timestamptz)`,
			change.GitHubUserID, writtenBy)
		if err != nil {
			return ended, fmt.Errorf("end the GitHub connections of user %d: %w", change.GitHubUserID, err)
		}
		ended.Connections = tag.RowsAffected()
		// A proof stands only for a connection that is connected at the proof's generations. So
		// this deletes each proof of the user but those of a connection the revocation left.
		if _, err := tx.Exec(ctx, `delete from github_reader_proofs p where p.github_user_id = $1 and not exists (
			select 1 from github_connections c where c.issuer = p.issuer and c.subject = p.subject
			and c.github_user_id = p.github_user_id and c.state = 'connected'
			and c.connection_generation = p.connection_generation and c.token_generation = p.token_generation)`,
			change.GitHubUserID); err != nil {
			return ended, fmt.Errorf("delete the reader proofs of user %d: %w", change.GitHubUserID, err)
		}
	}
	return ended, nil
}

// RecordPendingGitHubRevocation keeps a revocation and its reader gate until the delivery applies.
func RecordPendingGitHubRevocation(ctx context.Context, tx pgx.Tx, guid string, userID int64, received time.Time, cachedAppOnly bool) error {
	var receivedAt *time.Time
	if !received.IsZero() {
		receivedAt = &received
	}
	_, err := tx.Exec(ctx, `
		insert into github_revocations_pending as pending (delivery_guid, github_user_id, received_at, cached_app_only)
		values ($1, $2, coalesce($3::timestamptz, statement_timestamp()), $4)
		on conflict (delivery_guid) do update set cached_app_only = true
		where excluded.cached_app_only and not pending.cached_app_only`, guid, userID, receivedAt, cachedAppOnly)
	return err
}

// ClearPendingGitHubRevocation ends the gate of the exact revocation being committed.
func ClearPendingGitHubRevocation(ctx context.Context, tx pgx.Tx, guid string) error {
	_, err := tx.Exec(ctx, `delete from github_revocations_pending where delivery_guid = $1`, guid)
	return err
}

func (s GitHubSnippets) Generations(ctx context.Context, repositories []string) (map[string]int64, error) {
	generations := make(map[string]int64, len(repositories))
	err := AsOwnerIn(ctx, s.Pool, OwnerReadsGitHubSnippetGenerations, func(q Queryer) error {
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
