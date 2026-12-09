package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
)

const (
	// githubRefreshLease is how long a refresh claim holds a connection (refresh_claim_until): two
	// of GitHub's request bounds, so a claim never lapses while its claimant may still be answered
	// and no second process spends the same one-use refresh token beside it.
	githubRefreshLease = 2 * githuboauth.Timeout
	// githubRefreshOutcomeTimeout bounds the statement that records a refresh's outcome, which runs
	// whether or not the request that asked for the refresh is still waiting.
	githubRefreshOutcomeTimeout = 10 * time.Second
	// githubRefreshPoll is how often a process that lost the claim reads the connection again.
	githubRefreshPoll = 50 * time.Millisecond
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
// and records the outcome in a statement conditioned on c's connection and token generations and
// on its own claim, so an unlink or a revocation meanwhile defeats it:
//
//   - a new pair is sealed and written under the next token generation, its lifetimes counted from
//     the claim's time; where the connection moved meanwhile, the new access token is revoked at
//     GitHub instead, and nothing is written;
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
// The refresh and the write of its outcome run on ctx's values without its cancellation, so a
// request that stops waiting cannot leave a spent refresh token unrecorded. The error names what
// failed, for the caller's log; the connection answered with it is the one to read either way.
func (s *GitHubConnections) Refresh(ctx context.Context, c GitHubConnection, provider GitHubProvider) (GitHubConnection, error) {
	principal := auth.Principal{Issuer: c.Issuer, Subject: c.Subject}
	for {
		claimant := uuid.NewString()
		var sealed *string
		var refreshExpires *time.Time
		var claimedAt time.Time
		claimed, err := scanGitHubConnection(s.pool.QueryRow(ctx, `update github_connections
			set refresh_claimant = $6::uuid, refresh_claim_until = clock_timestamp() + ($7::double precision) * interval '1 second'
			where issuer = $1 and subject = $2 and github_user_id = $3 and connection_generation = $4 and token_generation = $5
			and state = 'connected' and (refresh_claim_until is null or refresh_claim_until <= clock_timestamp())
			returning `+githubConnectionColumns+`, refresh_token, refresh_expires_at, clock_timestamp()`,
			c.Issuer, c.Subject, c.GitHubUserID, c.ConnectionGeneration, c.TokenGeneration, claimant, githubRefreshLease.Seconds()),
			principal, &sealed, &refreshExpires, &claimedAt)
		if err != nil {
			return c, fmt.Errorf("claim the GitHub connection's refresh: %w", err)
		}
		if claimedAt.IsZero() {
			// Another process holds the claim, or the connection moved: read its outcome.
			next, held, err := s.awaitRefresh(ctx, c)
			if err != nil || !held {
				return next, err
			}
			continue
		}
		if sealed == nil || refreshExpires != nil && !claimedAt.Before(*refreshExpires) {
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
		return s.commitRefresh(ctx, claimed, claimant, claimedAt, tokens, provider)
	}
}

// awaitRefresh reads c's connection each githubRefreshPoll while another process's refresh claim
// holds it at c's generations, and answers it once it moved (the claimant's new token generation,
// its reconnect_required, an unlink or a revocation) with held false, or once the claim lapsed
// unanswered or was released with held true, for the caller to claim it in its turn. ctx ending
// ends the wait with c and ctx's error.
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
		if next.State != "connected" || next.ReaderKey != c.ReaderKey ||
			next.ConnectionGeneration != c.ConnectionGeneration || next.TokenGeneration != c.TokenGeneration {
			return next, false, nil
		}
		if !claimHeld {
			return next, true, nil
		}
		timer.Reset(githubRefreshPoll)
	}
}

// commitRefresh writes tokens, the pair GitHub rotated for claimed under claimant's claim made at
// claimedAt, under the next token generation, where claimed's generations and the claim still
// stand; where they do not, it revokes the new access token, which nothing will hold.
func (s *GitHubConnections) commitRefresh(ctx context.Context, claimed GitHubConnection, claimant string, claimedAt time.Time, tokens githuboauth.Tokens, provider GitHubProvider) (GitHubConnection, error) {
	owner := githubConnectionOwner(claimed.ReaderKey)
	access := s.seal.seal(owner, githubAccessToken, tokens.AccessToken)
	var refresh *string
	if tokens.RefreshToken != "" {
		sealed := s.seal.seal(owner, githubRefreshToken, tokens.RefreshToken)
		refresh = &sealed
	}
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), githubRefreshOutcomeTimeout)
	defer cancel()
	written, err := s.pool.Exec(record, `update github_connections set access_token = $6, refresh_token = $7,
		access_expires_at = $8, refresh_expires_at = $9, token_generation = token_generation + 1,
		refresh_claimant = null, refresh_claim_until = null, updated_at = clock_timestamp()
		where issuer = $1 and subject = $2 and connection_generation = $3 and token_generation = $4
		and refresh_claimant = $5::uuid and state = 'connected'`,
		claimed.Issuer, claimed.Subject, claimed.ConnectionGeneration, claimed.TokenGeneration, claimant,
		access, refresh, expiresAfter(claimedAt, tokens.AccessExpiresIn), expiresAfter(claimedAt, tokens.RefreshExpiresIn))
	if err != nil {
		// GitHub spent the old refresh token and Dispatch could not keep the new one: the pair is
		// lost to it either way.
		s.revokeToken(ctx, provider, claimed.GitHubUserID, tokens.AccessToken, "a refreshed GitHub token Dispatch could not record")
		return s.endRefresh(ctx, claimed, claimant, fmt.Errorf("record the refreshed GitHub token: %w", err))
	}
	if written.RowsAffected() == 0 {
		s.revokeToken(ctx, provider, claimed.GitHubUserID, tokens.AccessToken, "a refreshed GitHub token whose connection ended meanwhile")
	}
	return s.Get(record, auth.Principal{Issuer: claimed.Issuer, Subject: claimed.Subject})
}

// endRefresh makes claimed reconnect_required with no token, where claimed's generations and
// claimant's claim still stand, because of cause, and answers the connection as it then stands with
// cause.
func (s *GitHubConnections) endRefresh(ctx context.Context, claimed GitHubConnection, claimant string, cause error) (GitHubConnection, error) {
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), githubRefreshOutcomeTimeout)
	defer cancel()
	if _, err := s.pool.Exec(record, `update github_connections set state = 'reconnect_required', access_token = null,
		refresh_token = null, refresh_claimant = null, refresh_claim_until = null, updated_at = clock_timestamp()
		where issuer = $1 and subject = $2 and connection_generation = $3 and token_generation = $4
		and refresh_claimant = $5::uuid and state = 'connected'`,
		claimed.Issuer, claimed.Subject, claimed.ConnectionGeneration, claimed.TokenGeneration, claimant); err != nil {
		return claimed, errors.Join(cause, fmt.Errorf("record that the GitHub connection needs reconnecting: %w", err))
	}
	next, err := s.Get(record, auth.Principal{Issuer: claimed.Issuer, Subject: claimed.Subject})
	return next, errors.Join(cause, err)
}

// releaseRefresh ends claimant's claim on claimed and leaves the connection as it was, because of
// cause, which spent no refresh token; it answers the connection as it then stands with cause.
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
