package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
)

// A GitHub account link in flight is a row of github_pending_links under its flow's nonce, which
// the link start writes (StartLink), its completion takes before it exchanges the code (ClaimLink)
// and deletes when it writes the connection (CompleteLink), and an unlink deletes at any point
// between (Unlink). The browser's signed flow cookie keeps the PKCE verifier; the row keeps the
// flow's expiry, its single use and the connection generation it started from, on the database's
// clock, which every process reads alike.

var (
	// ErrGitHubLinkNotPending is a completion whose flow no pending row names for its person and
	// principal: the flow was never started on this database, its pending bound passed, a
	// completion already took it, or an unlink ended it.
	ErrGitHubLinkNotPending = errors.New("the GitHub link flow is not pending")
	// ErrGitHubLinkEnded is a completion that took its flow and exchanged the code while an unlink
	// ended the flow, or while the principal's connection generation moved (an unlink, a
	// revocation, another completion): it links nothing.
	ErrGitHubLinkEnded = errors.New("the GitHub link ended while it completed")
)

// GitHubLinkClaim is a link flow a completion took (ClaimLink): its nonce and principal, the
// principal's connection generation when the flow started, and the database's time of the claim,
// which comes before the code exchange, so a token lifetime counted from it ends no later than
// GitHub's.
type GitHubLinkClaim struct {
	Nonce                string
	Principal            auth.Principal
	ConnectionGeneration int64
	ClaimedAt            time.Time
}

// StartLink records the link flow nonce that person, by their Dispatch login, starts for their
// verified principal, at the principal's current connection generation (zero for a principal that
// never linked one) and dated by the database's clock. It first deletes the principal's flows
// older than lifetime, which no completion can take any more.
func (s *GitHubConnections) StartLink(ctx context.Context, nonce, person string, principal auth.Principal, lifetime time.Duration) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the GitHub link start: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from github_pending_links where issuer = $1 and subject = $2
		and created_at <= clock_timestamp() - ($3::double precision) * interval '1 second'`,
		principal.Issuer, principal.Subject, lifetime.Seconds()); err != nil {
		return fmt.Errorf("delete the principal's lapsed GitHub link flows: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into github_pending_links (nonce, person, issuer, subject, connection_generation)
		values ($1, $2, $3, $4, coalesce((select connection_generation from github_connections where issuer = $3 and subject = $4), 0))`,
		nonce, person, principal.Issuer, principal.Subject); err != nil {
		return fmt.Errorf("record the GitHub link flow: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the GitHub link start: %w", err)
	}
	return nil
}

// ClaimLink takes the link flow nonce for its completion by person's principal: one statement
// marks the row consumed, so a second completion of the same flow, on any process, finds it taken.
// A row of another person or principal, one created lifetime ago or longer, one already consumed
// and one an unlink deleted are not taken (ErrGitHubLinkNotPending).
func (s *GitHubConnections) ClaimLink(ctx context.Context, nonce, person string, principal auth.Principal, lifetime time.Duration) (GitHubLinkClaim, error) {
	claim := GitHubLinkClaim{Nonce: nonce, Principal: principal}
	err := s.pool.QueryRow(ctx, `update github_pending_links set consumed_at = clock_timestamp()
		where nonce = $1 and person = $2 and issuer = $3 and subject = $4 and consumed_at is null
		and created_at > clock_timestamp() - ($5::double precision) * interval '1 second'
		returning connection_generation, consumed_at`,
		nonce, person, principal.Issuer, principal.Subject, lifetime.Seconds()).Scan(&claim.ConnectionGeneration, &claim.ClaimedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return GitHubLinkClaim{}, ErrGitHubLinkNotPending
	}
	if err != nil {
		return GitHubLinkClaim{}, fmt.Errorf("take the GitHub link flow: %w", err)
	}
	return claim, nil
}

// CompleteLink writes the connection of claim's principal to user, the GitHub account GitHub's
// /user named for tokens, which it seals for the principal and that account, each token's expiry
// counted from the claim's time. In one transaction it deletes the claimed row, which an unlink
// deletes too, and writes the connection only where the principal's connection generation is
// still the one the flow started from; the write moves that generation and the token generation
// on, and clears any refresh claim, so no proof, refresh or completion of the generation before
// it stands. Where the row is gone or the generation moved, nothing is written
// (ErrGitHubLinkEnded), and the tokens are the caller's to revoke.
func (s *GitHubConnections) CompleteLink(ctx context.Context, claim GitHubLinkClaim, user githuboauth.User, tokens githuboauth.Tokens) (GitHubConnection, error) {
	key := githubauthority.ReaderKey{Issuer: claim.Principal.Issuer, Subject: claim.Principal.Subject, GitHubUserID: user.ID}
	owner := githubConnectionOwner(key)
	access := s.seal.seal(owner, githubAccessToken, tokens.AccessToken)
	var refresh *string
	if tokens.RefreshToken != "" {
		sealed := s.seal.seal(owner, githubRefreshToken, tokens.RefreshToken)
		refresh = &sealed
	}
	accessExpires, refreshExpires := expiresAfter(claim.ClaimedAt, tokens.AccessExpiresIn), expiresAfter(claim.ClaimedAt, tokens.RefreshExpiresIn)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return GitHubConnection{}, fmt.Errorf("begin the GitHub link completion: %w", err)
	}
	defer tx.Rollback(ctx)
	taken, err := tx.Exec(ctx, `delete from github_pending_links where nonce = $1 and issuer = $2 and subject = $3 and consumed_at is not null`,
		claim.Nonce, key.Issuer, key.Subject)
	if err != nil {
		return GitHubConnection{}, fmt.Errorf("end the GitHub link flow: %w", err)
	}
	if taken.RowsAffected() == 0 {
		return GitHubConnection{}, ErrGitHubLinkEnded
	}
	args := []any{key.Issuer, key.Subject, user.ID, user.Login, access, refresh, accessExpires, refreshExpires}
	statement := `update github_connections set state = 'connected', github_user_id = $3, github_login = $4,
		access_token = $5, refresh_token = $6, access_expires_at = $7, refresh_expires_at = $8,
		connection_generation = connection_generation + 1, token_generation = token_generation + 1,
		refresh_claimant = null, refresh_claim_until = null, updated_at = clock_timestamp()
		where issuer = $1 and subject = $2 and connection_generation = $9`
	if claim.ConnectionGeneration == 0 {
		// No row stood when the flow started: the first connection of the principal, unless
		// another completion wrote one meanwhile.
		statement = `insert into github_connections (issuer, subject, state, github_user_id, github_login,
			access_token, refresh_token, access_expires_at, refresh_expires_at, connection_generation, token_generation)
			values ($1, $2, 'connected', $3, $4, $5, $6, $7, $8, 1, 1)
			on conflict (issuer, subject) do nothing`
	} else {
		args = append(args, claim.ConnectionGeneration)
	}
	written, err := tx.Exec(ctx, statement, args...)
	if err != nil {
		return GitHubConnection{}, fmt.Errorf("write the GitHub connection: %w", err)
	}
	if written.RowsAffected() == 0 {
		return GitHubConnection{}, ErrGitHubLinkEnded
	}
	if err := tx.Commit(ctx); err != nil {
		return GitHubConnection{}, fmt.Errorf("commit the GitHub link completion: %w", err)
	}
	return s.Get(ctx, claim.Principal)
}

// expiresAfter is lifetime after from, or nil, which the database keeps as no expiry, for a
// lifetime of zero: a token GitHub answered with no expiry.
func expiresAfter(from time.Time, lifetime time.Duration) *time.Time {
	if lifetime <= 0 {
		return nil
	}
	at := from.Add(lifetime)
	return &at
}
