package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
)

type GitHubConnections struct {
	pool *Pool
	seal githubTokenSeal
}

func NewGitHubConnections(pool *Pool, keys auth.SigningKeys) *GitHubConnections {
	return &GitHubConnections{pool: pool, seal: newGithubTokenSeal(keys)}
}

type GitHubProvider interface {
	Refresh(ctx context.Context, refreshToken string) (githuboauth.Tokens, error)
	Revoke(ctx context.Context, accessToken string) error
}

type GitHubConnection struct {
	githubauthority.ReaderKey
	State            string
	Login            string
	AccessExpiresAt  time.Time
	RefreshExpiresAt time.Time
	Now              time.Time
}

const (
	GitHubConnected         = "connected"
	GitHubReconnectRequired = "reconnect_required"
	GitHubUnlinked          = "unlinked"
)

var GitHubConnectionStates = []string{GitHubConnected, GitHubReconnectRequired, GitHubUnlinked}

const githubConnectionColumns = `state, coalesce(github_user_id, 0), coalesce(github_login, ''),
	connection_generation, token_generation, access_expires_at, refresh_expires_at, clock_timestamp()`

func (s *GitHubConnections) Get(ctx context.Context, principal auth.Principal) (GitHubConnection, error) {
	return scanGitHubConnection(s.pool.QueryRow(ctx, `select `+githubConnectionColumns+`
		from github_connections where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject), principal)
}

// GitHubSnippetRevocation reports which snippet credentials can be used while a revocation is pending.
type GitHubSnippetRevocation struct {
	Pending       bool
	CachedAppOnly bool
}

// GetForSnippet reads the connection and its pending revocation policy together.
func (s *GitHubConnections) GetForSnippet(ctx context.Context, principal auth.Principal) (GitHubConnection, GitHubSnippetRevocation, error) {
	var cachedAppOnly *bool
	c, err := scanGitHubConnection(s.pool.QueryRow(ctx, `select `+githubConnectionColumns+`,
		(select bool_or(p.cached_app_only) from github_revocations_pending p where p.github_user_id = c.github_user_id)
		from github_connections c where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject), principal, &cachedAppOnly)
	return c, GitHubSnippetRevocation{
		Pending:       cachedAppOnly != nil,
		CachedAppOnly: cachedAppOnly != nil && *cachedAppOnly,
	}, err
}

func scanGitHubConnection(row pgx.Row, principal auth.Principal, extra ...any) (GitHubConnection, error) {
	c := GitHubConnection{ReaderKey: githubauthority.ReaderKey{Issuer: principal.Issuer, Subject: principal.Subject}, State: GitHubUnlinked}
	var access, refresh *time.Time
	err := row.Scan(append([]any{&c.State, &c.GitHubUserID, &c.Login, &c.ConnectionGeneration, &c.TokenGeneration, &access, &refresh, &c.Now}, extra...)...)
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

func (s *GitHubConnections) Unlink(ctx context.Context, principal auth.Principal, provider GitHubProvider) (GitHubConnection, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return GitHubConnection{}, fmt.Errorf("begin GitHub disconnect: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from github_pending_links where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject); err != nil {
		return GitHubConnection{}, fmt.Errorf("end the principal's pending GitHub link flows: %w", err)
	}
	var sealed *string
	var githubUserID *int64
	err = tx.QueryRow(ctx, `select access_token, github_user_id from github_connections
		where issuer = $1 and subject = $2 and state <> 'unlinked' for update`, principal.Issuer, principal.Subject).Scan(&sealed, &githubUserID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return GitHubConnection{}, fmt.Errorf("read the GitHub connection of the principal: %w", err)
	}
	if _, err := tx.Exec(ctx, `update github_connections set state = 'unlinked', github_user_id = null, github_login = null,
		access_token = null, refresh_token = null, access_expires_at = null, refresh_expires_at = null,
		refresh_claimant = null, refresh_claim_until = null,
		connection_generation = connection_generation + 1, updated_at = clock_timestamp()
		where issuer = $1 and subject = $2 and state <> 'unlinked'`, principal.Issuer, principal.Subject); err != nil {
		return GitHubConnection{}, fmt.Errorf("end the GitHub connection of the principal: %w", err)
	}
	if _, err := tx.Exec(ctx, `delete from github_reader_proofs where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject); err != nil {
		return GitHubConnection{}, fmt.Errorf("delete the principal's GitHub reader proofs: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return GitHubConnection{}, fmt.Errorf("commit GitHub disconnect: %w", err)
	}
	s.revoke(ctx, provider, principal, githubUserID, sealed, "an unlinked GitHub account's token")
	return s.Get(ctx, principal)
}

func (s *GitHubConnections) revoke(ctx context.Context, provider GitHubProvider, principal auth.Principal, githubUserID *int64, sealed *string, what string) {
	if provider == nil || sealed == nil || githubUserID == nil {
		return
	}
	key := githubauthority.ReaderKey{Issuer: principal.Issuer, Subject: principal.Subject, GitHubUserID: *githubUserID}
	token, err := s.seal.open(githubConnectionOwner(key), githubAccessToken, *sealed)
	if err != nil {
		slog.Warn("dispatch: "+what+" did not open, so GitHub was not asked to revoke it", "github_user_id", key.GitHubUserID, "reason", err.Error())
		return
	}
	s.revokeToken(ctx, provider, key.GitHubUserID, token, what)
}

func (s *GitHubConnections) revokeToken(ctx context.Context, provider GitHubProvider, githubUserID int64, token, what string) {
	if err := provider.Revoke(context.WithoutCancel(ctx), token); err != nil {
		slog.Warn("dispatch: GitHub did not revoke "+what, "github_user_id", githubUserID, "error", err)
	}
}

func githubConnectionOwner(key githubauthority.ReaderKey) string {
	return strconv.Itoa(len(key.Issuer)) + ":" + key.Issuer + strconv.Itoa(len(key.Subject)) + ":" + key.Subject + ":" + strconv.FormatInt(key.GitHubUserID, 10)
}

func (s *GitHubConnections) sealTokens(owner string, tokens githuboauth.Tokens) (string, *string) {
	access := s.seal.seal(owner, githubAccessToken, tokens.AccessToken)
	if tokens.RefreshToken == "" {
		return access, nil
	}
	refresh := s.seal.seal(owner, githubRefreshToken, tokens.RefreshToken)
	return access, &refresh
}

func (s *GitHubConnections) AccessToken(ctx context.Context, c GitHubConnection) (string, error) {
	var sealed string
	err := s.pool.QueryRow(ctx, `select access_token from github_connections
		where issuer = $1 and subject = $2 and github_user_id = $3 and connection_generation = $4
		and token_generation = $5 and state = 'connected'
		and not exists (select from github_revocations_pending p where p.github_user_id = $3)
		and (access_expires_at is null or clock_timestamp() < access_expires_at)`,
		c.Issuer, c.Subject, c.GitHubUserID, c.ConnectionGeneration, c.TokenGeneration).Scan(&sealed)
	if err != nil {
		return "", fmt.Errorf("the GitHub connection is not current: %w", err)
	}
	return s.seal.open(githubConnectionOwner(c.ReaderKey), githubAccessToken, sealed)
}
