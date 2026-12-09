package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
)

// GitHubConnections reads sealed GitHub connections. Keys are immutable verified principals, not email addresses.
type GitHubConnections struct {
	pool *Pool
	seal githubTokenSeal
}

func NewGitHubConnections(pool *Pool, keys auth.SigningKeys) *GitHubConnections {
	return &GitHubConnections{pool: pool, seal: newGithubTokenSeal(keys)}
}

// GitHubConnection contains metadata only. Tokens never enter an API response or shared cache.
type GitHubConnection struct {
	githubauthority.ReaderKey
	State            string
	Login            string
	AccessExpiresAt  time.Time
	RefreshExpiresAt time.Time
	Now              time.Time
}

// Get reads current connection state, including an ended connection's generation. No row means generation zero.
func (s *GitHubConnections) Get(ctx context.Context, principal auth.Principal) (GitHubConnection, error) {
	c := GitHubConnection{ReaderKey: githubauthority.ReaderKey{Issuer: principal.Issuer, Subject: principal.Subject}, State: "unlinked"}
	var access, refresh *time.Time
	err := s.pool.QueryRow(ctx, `select state, coalesce(github_user_id, 0), coalesce(github_login, ''),
		connection_generation, token_generation, access_expires_at, refresh_expires_at, clock_timestamp()
		from github_connections where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject).
		Scan(&c.State, &c.GitHubUserID, &c.Login, &c.ConnectionGeneration, &c.TokenGeneration, &access, &refresh, &c.Now)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, nil
	}
	if access != nil {
		c.AccessExpiresAt = *access
	}
	if refresh != nil {
		c.RefreshExpiresAt = *refresh
	}
	return c, err
}

// Disconnect ends the connection of principal, the caller's own verified principal, and answers
// the connection as it stands after the end. It sets the state to unlinked, removes both sealed
// tokens, the GitHub identity and the token expiries, and moves the connection generation, so no
// proof, refresh or callback made under the earlier generation stands. It also deletes the reader
// proofs of principal. It changes no row of another principal. A connection that is already
// unlinked, or a principal with no row, is answered as it is, and nothing moves.
func (s *GitHubConnections) Disconnect(ctx context.Context, principal auth.Principal) (GitHubConnection, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return GitHubConnection{}, fmt.Errorf("begin GitHub disconnect: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `update github_connections set state = 'unlinked', github_user_id = null, github_login = null,
		access_token = null, refresh_token = null, access_expires_at = null, refresh_expires_at = null,
		connection_generation = connection_generation + 1, updated_at = clock_timestamp()
		where issuer = $1 and subject = $2 and state <> 'unlinked'`, principal.Issuer, principal.Subject); err != nil {
		return GitHubConnection{}, fmt.Errorf("end the GitHub connection of the principal: %w", err)
	}
	// A separate statement sees proofs a publisher committed before the update obtained its lock.
	if _, err := tx.Exec(ctx, `delete from github_reader_proofs where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject); err != nil {
		return GitHubConnection{}, fmt.Errorf("delete the principal's GitHub reader proofs: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return GitHubConnection{}, fmt.Errorf("commit GitHub disconnect: %w", err)
	}
	return s.Get(ctx, principal)
}

// githubConnectionOwner binds a seal to both the principal and GitHub identity. Length prefixes
// prevent a delimiter inside an issuer or subject from making another pair's binding.
func githubConnectionOwner(key githubauthority.ReaderKey) string {
	return strconv.Itoa(len(key.Issuer)) + ":" + key.Issuer + strconv.Itoa(len(key.Subject)) + ":" + key.Subject + ":" + strconv.FormatInt(key.GitHubUserID, 10)
}

// AccessToken opens only the current connected token of c. A changed or expired connection opens none.
func (s *GitHubConnections) AccessToken(ctx context.Context, c GitHubConnection) (string, error) {
	var sealed string
	err := s.pool.QueryRow(ctx, `select access_token from github_connections
		where issuer = $1 and subject = $2 and github_user_id = $3 and connection_generation = $4
		and token_generation = $5 and state = 'connected'
		and (access_expires_at is null or clock_timestamp() < access_expires_at)`,
		c.Issuer, c.Subject, c.GitHubUserID, c.ConnectionGeneration, c.TokenGeneration).Scan(&sealed)
	if err != nil {
		return "", fmt.Errorf("the GitHub connection is not current: %w", err)
	}
	return s.seal.open(githubConnectionOwner(c.ReaderKey), githubAccessToken, sealed)
}
