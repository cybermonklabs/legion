package github

import (
	"context"

	"github.com/jackc/pgx/v5/pgconn"
)

// A connectionEnd is why connections end, as the statement that ends them. The three differ on
// purpose: a principal's unlink forgets the account and any refresh in flight, a revocation at GitHub
// ends the account's authority everywhere it is linked and leaves a held refresh to find that out,
// and a failed refresh keeps the connection's generation, so that the reader's proofs stand.
type connectionEnd string

const (
	unlinkedByItsPrincipal connectionEnd = `update github_connections set state = 'unlinked', github_user_id = null, github_login = null,
		access_token = null, refresh_token = null, access_expires_at = null, refresh_expires_at = null,
		refresh_claimant = null, refresh_claim_until = null,
		connection_generation = connection_generation + 1, updated_at = clock_timestamp()
		where issuer = $1 and subject = $2 and state <> 'unlinked'`
	revokedAtGitHub connectionEnd = `update github_connections set state = 'reconnect_required', access_token = null,
			refresh_token = null, connection_generation = connection_generation + 1, updated_at = clock_timestamp()
			where github_user_id = $1 and state <> 'unlinked'`
	refreshFailed connectionEnd = `update github_connections set state = 'reconnect_required', access_token = null,
		refresh_token = null, refresh_claimant = null, refresh_claim_until = null, updated_at = clock_timestamp()
		where issuer = $1 and subject = $2 and refresh_claimant = $3::uuid and state = 'connected'`
)

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func endConnections(ctx context.Context, q execer, end connectionEnd, args ...any) (pgconn.CommandTag, error) {
	return q.Exec(ctx, string(end), args...)
}
