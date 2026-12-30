package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
)

const (
	githubRefreshLease          = 2 * githuboauth.Timeout
	githubRefreshOutcomeTimeout = 10 * time.Second
	githubRefreshPoll           = 50 * time.Millisecond
)

// GitHubRevocationPendingError carries the snippet policy that stopped a refresh.
type GitHubRevocationPendingError struct {
	CachedAppOnly bool
}

func (*GitHubRevocationPendingError) Error() string { return "the GitHub user's revocation is pending" }

func (s *GitHubConnections) Refresh(ctx context.Context, c GitHubConnection, provider GitHubProvider) (GitHubConnection, error) {
	principal := auth.Principal{Issuer: c.Issuer, Subject: c.Subject}
	for {
		claimant := uuid.NewString()
		var sealed *string
		claimed, err := scanGitHubConnection(s.pool.QueryRow(ctx, `update github_connections
			set refresh_claimant = $6::uuid, refresh_claim_until = clock_timestamp() + make_interval(secs => $7)
			where issuer = $1 and subject = $2 and github_user_id = $3 and connection_generation = $4 and token_generation = $5
			and state = 'connected' and (refresh_claim_until is null or refresh_claim_until <= clock_timestamp())
			and not exists (select from github_revocations_pending p where p.github_user_id = $3)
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
	for wait := time.Duration(0); ; wait = githubRefreshPoll {
		if err := clock.Real().Sleep(ctx, wait); err != nil {
			return c, false, err
		}
		var claimHeld bool
		var cachedAppOnly *bool
		next, err := scanGitHubConnection(s.pool.QueryRow(ctx, `select `+githubConnectionColumns+`,
			coalesce(refresh_claim_until > clock_timestamp(), false),
			(select bool_or(p.cached_app_only) from github_revocations_pending p where p.github_user_id = c.github_user_id)
			from github_connections c where issuer = $1 and subject = $2`, c.Issuer, c.Subject), principal, &claimHeld, &cachedAppOnly)
		if err != nil {
			return c, false, fmt.Errorf("read the GitHub connection another process refreshes: %w", err)
		}
		if cachedAppOnly != nil {
			return next, false, &GitHubRevocationPendingError{CachedAppOnly: *cachedAppOnly}
		}
		if next.State != GitHubConnected || next.ReaderKey != c.ReaderKey {
			return next, false, nil
		}
		if !claimHeld {
			return next, true, nil
		}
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
