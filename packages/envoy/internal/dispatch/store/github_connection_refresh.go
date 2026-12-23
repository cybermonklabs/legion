package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
)

const (
	githubRefreshLease          = 2 * githuboauth.Timeout
	githubRefreshOutcomeTimeout = 10 * time.Second
	githubRefreshPoll           = 50 * time.Millisecond
)

// Refresh renews the expired access token of c, a connected connection Get read, and answers the
// connection as it then stands, which a caller reads instead of c: connected under the next token
// generation, reconnect_required, or as an unlink or a revocation left it.
//
// One process at a time refreshes a connection, across every process of the database: the one
// whose conditional write claims the row at c's generations (refresh_claimant, for
// githubRefreshLease). Every other one waits, reading the row each githubRefreshPoll until the
// claimant's outcome is committed or its claim lapses, and never spends the same refresh token.
// The claimant holds no transaction and no database connection while it asks GitHub (provider),
// and records the outcome in a statement conditioned on its own claim and on the connection still
// being connected, so an unlink or a revocation meanwhile defeats it:
//
//   - a new pair is sealed and written under the next token generation, its lifetimes counted from
//     the database's time of the claim (the claimed connection's Now); where the connection moved
//     meanwhile, the new access token is revoked at GitHub instead, and nothing is written; a write
//     whose COMMIT answered an error is read back first (commitRefresh);
//   - GitHub's refusal of the refresh token (githuboauth.ErrRefused), and an outcome Dispatch
//     cannot know (an answer cut off or not given, which may have spent the token), make the
//     connection reconnect_required with no token, so no proof is made with it and the person
//     links again;
//   - a request that never reached GitHub (githuboauth.ErrUnsent) and GitHub's refusal of the
//     client (githuboauth.ErrClient) spent nothing: the claim is released and the connection stays
//     as it was, expired, for a later read to refresh;
//   - a connection with no refresh token, or whose refresh token has expired, becomes
//     reconnect_required without asking GitHub.
//
// Those two conditions hold the connection at the generations of the claim: every write that
// moves a connection's generations either clears its claim (an unlink, a new link, another
// refresh's outcome) or leaves it not connected (a revocation), and a claim is written only at
// the generations its claimant read.
//
// The refresh and the write of its outcome run on ctx's values without its cancellation, so a
// request that stops waiting cannot leave a spent refresh token unrecorded. The error names what
// failed, for the caller's log; the connection answered with it is the one to read either way.
func (s *GitHubConnections) Refresh(ctx context.Context, c GitHubConnection, provider GitHubProvider) (GitHubConnection, error) {
	principal := auth.Principal{Issuer: c.Issuer, Subject: c.Subject}
	for {
		claimant := uuid.NewString()
		var sealed *string
		claimed, err := scanGitHubConnection(s.pool.QueryRow(ctx, `update github_connections
			set refresh_claimant = $6::uuid, refresh_claim_until = clock_timestamp() + make_interval(secs => $7)
			where issuer = $1 and subject = $2 and github_user_id = $3 and connection_generation = $4 and token_generation = $5
			and state = 'connected' and (refresh_claim_until is null or refresh_claim_until <= clock_timestamp())
			returning `+githubConnectionColumns+`, refresh_token`,
			c.Issuer, c.Subject, c.GitHubUserID, c.ConnectionGeneration, c.TokenGeneration, claimant, githubRefreshLease.Seconds()),
			principal, &sealed)
		if err != nil {
			return c, fmt.Errorf("claim the GitHub connection's refresh: %w", err)
		}
		if claimed.Now.IsZero() {
			next, held, err := s.awaitRefresh(ctx, c)
			if err != nil || !held {
				return next, err
			}
			continue
		}
		if sealed == nil || !claimed.RefreshExpiresAt.IsZero() && !claimed.Now.Before(claimed.RefreshExpiresAt) {
			return s.endRefresh(ctx, claimed, claimant, errors.New("the GitHub connection holds no refresh token that has not expired"))
		}
		token, err := s.seal.open(githubConnectionOwner(c.ReaderKey), githubRefreshToken, *sealed)
		if err != nil {
			return s.endRefresh(ctx, claimed, claimant, err)
		}
		tokens, err := provider.Refresh(context.WithoutCancel(ctx), token)
		switch {
		case errors.Is(err, githuboauth.ErrUnsent), errors.Is(err, githuboauth.ErrClient):
			return s.releaseRefresh(ctx, claimed, claimant, err)
		case err != nil:
			return s.endRefresh(ctx, claimed, claimant, err)
		}
		return s.commitRefresh(ctx, claimed, claimant, tokens, provider)
	}
}

func (s *GitHubConnections) awaitRefresh(ctx context.Context, c GitHubConnection) (GitHubConnection, bool, error) {
	principal := auth.Principal{Issuer: c.Issuer, Subject: c.Subject}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return c, false, ctx.Err()
		case <-timer.C:
		}
		var claimHeld bool
		next, err := scanGitHubConnection(s.pool.QueryRow(ctx, `select `+githubConnectionColumns+`,
			coalesce(refresh_claim_until > clock_timestamp(), false)
			from github_connections where issuer = $1 and subject = $2`, c.Issuer, c.Subject), principal, &claimHeld)
		if err != nil {
			return c, false, fmt.Errorf("read the GitHub connection another process refreshes: %w", err)
		}
		if next.State != GitHubConnected || next.ReaderKey != c.ReaderKey {
			return next, false, nil
		}
		if !claimHeld {
			return next, true, nil
		}
		timer.Reset(githubRefreshPoll)
	}
}

var errRefreshCommit = errors.New("commit the refreshed GitHub token")

func (s *GitHubConnections) commitRefresh(ctx context.Context, claimed GitHubConnection, claimant string, tokens githuboauth.Tokens, provider GitHubProvider) (GitHubConnection, error) {
	access, refresh := s.sealTokens(githubConnectionOwner(claimed.ReaderKey), tokens)
	principal := auth.Principal{Issuer: claimed.Issuer, Subject: claimed.Subject}
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), githubRefreshOutcomeTimeout)
	defer cancel()
	wrote, err := s.writeRefresh(record, claimed, claimant, access, refresh, tokens)
	if errors.Is(err, errRefreshCommit) {
		settle, cancelSettle := context.WithTimeout(context.WithoutCancel(ctx), githubRefreshOutcomeTimeout)
		defer cancelSettle()
		stands, readErr := s.refreshStands(settle, principal, access)
		if readErr != nil {
			return claimed, fmt.Errorf("%w; read its outcome: %w", err, readErr)
		}
		if stands {
			return s.Get(settle, principal)
		}
	}
	if err != nil {
		s.revokeToken(ctx, provider, claimed.GitHubUserID, tokens.AccessToken, "a refreshed GitHub token Dispatch could not record")
		return s.endRefresh(ctx, claimed, claimant, fmt.Errorf("record the refreshed GitHub token: %w", err))
	}
	if !wrote {
		next, err := s.Get(record, principal)
		s.revokeToken(ctx, provider, claimed.GitHubUserID, tokens.AccessToken, "a refreshed GitHub token whose connection ended meanwhile")
		return next, err
	}
	return s.Get(record, principal)
}

func (s *GitHubConnections) writeRefresh(ctx context.Context, claimed GitHubConnection, claimant, access string, refresh *string, tokens githuboauth.Tokens) (bool, error) {
	tx, err := s.pool.Begin(WithoutBeforeCommit(ctx))
	if err != nil {
		return false, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	written, err := tx.Exec(ctx, `update github_connections set access_token = $4, refresh_token = $5,
		access_expires_at = $6, refresh_expires_at = $7, token_generation = token_generation + 1,
		refresh_claimant = null, refresh_claim_until = null, updated_at = clock_timestamp()
		where issuer = $1 and subject = $2 and refresh_claimant = $3::uuid and state = 'connected'`,
		claimed.Issuer, claimed.Subject, claimant,
		access, refresh, expiresAfter(claimed.Now, tokens.AccessExpiresIn), expiresAfter(claimed.Now, tokens.RefreshExpiresIn))
	if err != nil || written.RowsAffected() == 0 {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("%w: %w", errRefreshCommit, err)
	}
	return true, nil
}

func (s *GitHubConnections) refreshStands(ctx context.Context, principal auth.Principal, access string) (bool, error) {
	var stands bool
	err := s.pool.QueryRow(ctx, `select state = 'connected' and access_token is not distinct from $3
		from github_connections where issuer = $1 and subject = $2 for update`,
		principal.Issuer, principal.Subject, access).Scan(&stands)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return stands, err
}

func (s *GitHubConnections) endRefresh(ctx context.Context, claimed GitHubConnection, claimant string, cause error) (GitHubConnection, error) {
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), githubRefreshOutcomeTimeout)
	defer cancel()
	if _, err := s.pool.Exec(record, `update github_connections set state = 'reconnect_required', access_token = null,
		refresh_token = null, refresh_claimant = null, refresh_claim_until = null, updated_at = clock_timestamp()
		where issuer = $1 and subject = $2 and refresh_claimant = $3::uuid and state = 'connected'`,
		claimed.Issuer, claimed.Subject, claimant); err != nil {
		return claimed, errors.Join(cause, fmt.Errorf("record that the GitHub connection needs reconnecting: %w", err))
	}
	next, err := s.Get(record, auth.Principal{Issuer: claimed.Issuer, Subject: claimed.Subject})
	return next, errors.Join(cause, err)
}

func (s *GitHubConnections) releaseRefresh(ctx context.Context, claimed GitHubConnection, claimant string, cause error) (GitHubConnection, error) {
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), githubRefreshOutcomeTimeout)
	defer cancel()
	if _, err := s.pool.Exec(record, `update github_connections set refresh_claimant = null, refresh_claim_until = null
		where issuer = $1 and subject = $2 and refresh_claimant = $3::uuid`, claimed.Issuer, claimed.Subject, claimant); err != nil {
		return claimed, errors.Join(cause, fmt.Errorf("release the GitHub connection's refresh claim: %w", err))
	}
	next, err := s.Get(record, auth.Principal{Issuer: claimed.Issuer, Subject: claimed.Subject})
	return next, errors.Join(cause, err)
}
