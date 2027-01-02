// Package github holds the link of a person's GitHub account with its sealed tokens, the authority of
// a repository, which says who may be shown its source, and the snippet cache that authority guards.
// The App's own client stands apart, in githubapp.
package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Connections are the principals' linked GitHub accounts, their tokens sealed under the signing keys.
type Connections struct {
	pool *store.Pool
	seal tokenSeal
}

func NewConnections(pool *store.Pool, keys auth.SigningKeys) *Connections {
	return &Connections{pool: pool, seal: newTokenSeal(keys)}
}

type Provider interface {
	Refresh(ctx context.Context, refreshToken string) (githuboauth.Tokens, error)
	Revoke(ctx context.Context, accessToken string) error
}

type Connection struct {
	ReaderKey
	State            string
	Login            string
	AccessExpiresAt  time.Time
	RefreshExpiresAt time.Time
	Now              time.Time
}

const (
	Connected = "connected"
	Unlinked  = "unlinked"
)

const connectionColumns = `state, coalesce(github_user_id, 0), coalesce(github_login, ''),
	connection_generation, token_generation, access_expires_at, refresh_expires_at, clock_timestamp()`

func (s *Connections) Account(ctx context.Context, principal auth.Principal) (Connection, error) {
	return s.AccountOn(ctx, s.pool, principal)
}

// AccountOn is Account read through q, which a request gives for its own principal.
func (s *Connections) AccountOn(ctx context.Context, q store.Queryer, principal auth.Principal) (Connection, error) {
	return scanConnection(q.QueryRow(ctx, `select `+connectionColumns+`
		from github_connections where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject), principal)
}

func scanConnection(row pgx.Row, principal auth.Principal, extra ...any) (Connection, error) {
	c := Connection{ReaderKey: ReaderKey{Issuer: principal.Issuer, Subject: principal.Subject}, State: Unlinked}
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

// Unlink ends the connection of principal in a transaction of pool, which a request gives for its own principal, asks provider
// to revoke its token, and is the account as the transaction left it. It reads that account there, and no row after it asked
// GitHub: the row policies judge a request by its caller as they were when it began. last is the last step of the transaction,
// nil for none, and takes the same account.
func (s *Connections) Unlink(
	ctx context.Context, pool *store.Pool, principal auth.Principal, provider Provider, last func(tx pgx.Tx, account Connection) error,
) (Connection, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return Connection{}, fmt.Errorf("begin GitHub disconnect: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from github_pending_links where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject); err != nil {
		return Connection{}, fmt.Errorf("end the principal's pending GitHub link flows: %w", err)
	}
	var sealed *string
	var githubUserID *int64
	if err := store.AsOwner(ctx, tx, OwnerEndsOwnConnection, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `select access_token, github_user_id from github_connections
			where issuer = $1 and subject = $2 and state <> 'unlinked' for update`, principal.Issuer, principal.Subject).Scan(&sealed, &githubUserID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read the GitHub connection of the principal: %w", err)
		}
		if _, err := endConnections(ctx, tx, unlinkedByItsPrincipal, principal.Issuer, principal.Subject); err != nil {
			return fmt.Errorf("end the GitHub connection of the principal: %w", err)
		}
		return nil
	}); err != nil {
		return Connection{}, err
	}
	if err := store.AsOwner(ctx, tx, OwnerEndsReaderProofs, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from github_reader_proofs where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject)
		return err
	}); err != nil {
		return Connection{}, fmt.Errorf("delete the principal's GitHub reader proofs: %w", err)
	}
	account, err := s.AccountOn(ctx, tx, principal)
	if err != nil {
		return Connection{}, fmt.Errorf("read the account after the GitHub disconnect: %w", err)
	}
	if last != nil {
		if err := last(tx, account); err != nil {
			return Connection{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Connection{}, fmt.Errorf("commit GitHub disconnect: %w", err)
	}
	s.revoke(ctx, provider, principal, githubUserID, sealed, "an unlinked GitHub account's token")
	return account, nil
}

func (s *Connections) revoke(ctx context.Context, provider Provider, principal auth.Principal, githubUserID *int64, sealed *string, what string) {
	if provider == nil || sealed == nil || githubUserID == nil {
		return
	}
	key := ReaderKey{Issuer: principal.Issuer, Subject: principal.Subject, GitHubUserID: *githubUserID}
	token, err := s.seal.open(connectionOwner(key), accessTokenKind, *sealed)
	if err != nil {
		slog.Warn("dispatch: "+what+" did not open, so GitHub was not asked to revoke it", "github_user_id", key.GitHubUserID, "reason", err.Error())
		return
	}
	s.revokeToken(ctx, provider, key.GitHubUserID, token, what)
}

func (s *Connections) revokeToken(ctx context.Context, provider Provider, githubUserID int64, token, what string) {
	if err := provider.Revoke(context.WithoutCancel(ctx), token); err != nil {
		slog.Warn("dispatch: GitHub did not revoke "+what, append([]any{"github_user_id", githubUserID}, apirefusal.LogFields(err)...)...)
	}
}

func connectionOwner(key ReaderKey) string {
	return strconv.Itoa(len(key.Issuer)) + ":" + key.Issuer + strconv.Itoa(len(key.Subject)) + ":" + key.Subject + ":" + strconv.FormatInt(key.GitHubUserID, 10)
}

func (s *Connections) sealTokens(owner string, tokens githuboauth.Tokens) (string, *string) {
	access := s.seal.seal(owner, accessTokenKind, tokens.AccessToken)
	if tokens.RefreshToken == "" {
		return access, nil
	}
	refresh := s.seal.seal(owner, refreshTokenKind, tokens.RefreshToken)
	return access, &refresh
}

const currentConnection = ` from github_connections
	where issuer = $1 and subject = $2 and github_user_id = $3 and connection_generation = $4 and token_generation = $5
	and state = 'connected' and (access_expires_at is null or clock_timestamp() < access_expires_at)`

func (s *Connections) AccessToken(ctx context.Context, c Connection) (string, error) {
	var sealed string
	err := s.pool.QueryRow(ctx, `select access_token`+currentConnection,
		c.Issuer, c.Subject, c.GitHubUserID, c.ConnectionGeneration, c.TokenGeneration).Scan(&sealed)
	if err != nil {
		return "", fmt.Errorf("the GitHub connection is not current: %w", err)
	}
	return s.seal.open(connectionOwner(c.ReaderKey), accessTokenKind, sealed)
}
