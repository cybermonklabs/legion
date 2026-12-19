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

// GitHubConnections reads and writes sealed GitHub connections and the pending flows that link
// them (github_link_flow.go). Keys are immutable verified principals, not email addresses.
type GitHubConnections struct {
	pool *Pool
	seal githubTokenSeal
}

func NewGitHubConnections(pool *Pool, keys auth.SigningKeys) *GitHubConnections {
	return &GitHubConnections{pool: pool, seal: newGithubTokenSeal(keys)}
}

// GitHubProvider is GitHub's side of a linked account's tokens: the refresh of a token pair and the
// revocation of one access token, as githuboauth.Client answers them. The store calls it only
// between its own short transactions, never inside one.
type GitHubProvider interface {
	Refresh(ctx context.Context, refreshToken string) (githuboauth.Tokens, error)
	Revoke(ctx context.Context, accessToken string) error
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

const (
	// GitHubConnected is a linked GitHub account, whose sealed tokens Dispatch keeps and reads with.
	GitHubConnected = "connected"
	// GitHubReconnectRequired is a link a revocation or a failed refresh ended, holding no token.
	GitHubReconnectRequired = "reconnect_required"
	// GitHubUnlinked is a principal's account that no link names: one Unlink ended, or none made.
	GitHubUnlinked = "unlinked"
)

// GitHubConnectionStates are the states a connection is in, each one github_connections stores.
var GitHubConnectionStates = []string{GitHubConnected, GitHubReconnectRequired, GitHubUnlinked}

// githubConnectionColumns are the columns of a connection row scanGitHubConnection reads, in its
// order, with the database's clock last.
const githubConnectionColumns = `state, coalesce(github_user_id, 0), coalesce(github_login, ''),
	connection_generation, token_generation, access_expires_at, refresh_expires_at, clock_timestamp()`

// Get reads current connection state, including an ended connection's generation. No row means generation zero.
func (s *GitHubConnections) Get(ctx context.Context, principal auth.Principal) (GitHubConnection, error) {
	return scanGitHubConnection(s.pool.QueryRow(ctx, `select `+githubConnectionColumns+`
		from github_connections where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject), principal)
}

// scanGitHubConnection is principal's connection as row holds it, githubConnectionColumns and then
// the values extra scans into; a row that does not exist is the unlinked connection of generation
// zero, and extra is left as it is.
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

// Unlink ends the connection of principal, the caller's own verified principal, and answers the
// connection as it stands after the end. It sets the state to unlinked, removes both sealed
// tokens, the GitHub identity and the token expiries, and moves the connection generation, so no
// proof, refresh or callback made under the earlier generation stands. It also deletes the reader
// proofs of principal and every link flow of principal still pending or completing
// (github_pending_links), so a completion that exchanged its code meanwhile links nothing
// (CompleteLink). It changes no row of another principal. A connection that is already unlinked,
// or a principal with no row, keeps its connection row as it is; its link flows end all the same.
//
// Where provider is given, it then revokes at GitHub the access token the ended connection held
// (GitHubProvider.Revoke): that token alone, never the App's whole grant for the user. It revokes
// after the transaction commits, so GitHub's answer holds no database connection. A revocation
// that fails, and a token no signing key of the set opens any more, are logged without the token
// and change nothing of the answer: the connection is ended in Dispatch either way.
//
// Each of its writes is a try (TryWrite): a row a link, a refresh, an authority event or a snippet
// publication holds is waited for outside the transaction, in tries that roll back, and the
// transaction is made again (Pool.RunHolding).
func (s *GitHubConnections) Unlink(ctx context.Context, principal auth.Principal, provider GitHubProvider) (GitHubConnection, error) {
	var sealed *string
	var githubUserID *int64
	err := s.pool.RunHolding(ctx, pgx.TxOptions{}, nil, func(tx pgx.Tx) error {
		sealed, githubUserID = nil, nil
		// The link flows go before the connection row, in the order CompleteLink takes the two (its
		// pending row, then the connection row): two transactions that lock them in opposite orders
		// could each hold the row the other waits for, and deadlock.
		if _, err := TryWrite(ctx, tx, `delete from github_pending_links where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject); err != nil {
			return fmt.Errorf("end the principal's pending GitHub link flows: %w", err)
		}
		if err := TryWriteRows(ctx, tx, func(rows pgx.Rows) error {
			for rows.Next() {
				if err := rows.Scan(&sealed, &githubUserID); err != nil {
					return err
				}
			}
			return rows.Err()
		}, `select access_token, github_user_id from github_connections
			where issuer = $1 and subject = $2 and state <> 'unlinked' for update`, principal.Issuer, principal.Subject); err != nil {
			return fmt.Errorf("read the GitHub connection of the principal: %w", err)
		}
		if _, err := TryWrite(ctx, tx, `update github_connections set state = 'unlinked', github_user_id = null, github_login = null,
			access_token = null, refresh_token = null, access_expires_at = null, refresh_expires_at = null,
			refresh_claimant = null, refresh_claim_until = null,
			connection_generation = connection_generation + 1, updated_at = clock_timestamp()
			where issuer = $1 and subject = $2 and state <> 'unlinked'`, principal.Issuer, principal.Subject); err != nil {
			return fmt.Errorf("end the GitHub connection of the principal: %w", err)
		}
		// A separate statement sees proofs a publisher committed before the update obtained its lock.
		if _, err := TryWrite(ctx, tx, `delete from github_reader_proofs where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject); err != nil {
			return fmt.Errorf("delete the principal's GitHub reader proofs: %w", err)
		}
		return nil
	})
	if err != nil {
		return GitHubConnection{}, fmt.Errorf("GitHub disconnect: %w", err)
	}
	s.revoke(ctx, provider, principal, githubUserID, sealed, "an unlinked GitHub account's token")
	return s.Get(ctx, principal)
}

// revoke revokes at GitHub the access token sealed holds for principal and the GitHub account
// githubUserID, what names the token in its log lines: on ctx's values with no cancellation of its
// own, so the request that asked for it ending cannot leave the token live. It logs a token that
// does not open, and a revocation that fails, never the token. It does nothing where provider,
// sealed or githubUserID is nil: no provider was given, or no row held a token to revoke.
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

// revokeToken revokes token at GitHub as revoke does, for an opened token.
func (s *GitHubConnections) revokeToken(ctx context.Context, provider GitHubProvider, githubUserID int64, token, what string) {
	if err := provider.Revoke(context.WithoutCancel(ctx), token); err != nil {
		slog.Warn("dispatch: GitHub did not revoke "+what, "github_user_id", githubUserID, "error", err)
	}
}

// githubConnectionOwner binds a seal to both the principal and GitHub identity. Length prefixes
// prevent a delimiter inside an issuer or subject from making another pair's binding.
func githubConnectionOwner(key githubauthority.ReaderKey) string {
	return strconv.Itoa(len(key.Issuer)) + ":" + key.Issuer + strconv.Itoa(len(key.Subject)) + ":" + key.Subject + ":" + strconv.FormatInt(key.GitHubUserID, 10)
}

// sealTokens is tokens sealed for owner: the access token, and the refresh token where GitHub
// issued one, else nil, which the database keeps as no refresh token.
func (s *GitHubConnections) sealTokens(owner string, tokens githuboauth.Tokens) (string, *string) {
	access := s.seal.seal(owner, githubAccessToken, tokens.AccessToken)
	if tokens.RefreshToken == "" {
		return access, nil
	}
	refresh := s.seal.seal(owner, githubRefreshToken, tokens.RefreshToken)
	return access, &refresh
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
