package github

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
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	refreshLease          = 2 * githuboauth.Timeout
	refreshOutcomeTimeout = 10 * time.Second
	refreshPoll           = 50 * time.Millisecond
)

// Refresh replaces the expired tokens of c with new ones from GitHub. It works on the server's own pool, for a request too: GitHub has
// spent the old tokens once it answers, so the new ones have to be stored also where the request has ended.
func (s *Connections) Refresh(ctx context.Context, c Connection, provider Provider) (Connection, error) {
	principal := auth.Principal{Issuer: c.Issuer, Subject: c.Subject}
	for {
		claimant := uuid.NewString()
		var sealed *string
		var claimed Connection
		err := store.AsOwnerIn(ctx, s.pool, OwnerReadsOwnTokens, func(q store.Queryer) (err error) {
			claimed, err = scanConnection(q.QueryRow(ctx, `update github_connections
				set refresh_claimant = $6::uuid, refresh_claim_until = clock_timestamp() + make_interval(secs => $7)
				where issuer = $1 and subject = $2 and github_user_id = $3 and connection_generation = $4 and token_generation = $5
				and state = 'connected' and (refresh_claim_until is null or refresh_claim_until <= clock_timestamp())
				returning `+connectionColumns+`, refresh_token`,
				c.Issuer, c.Subject, c.GitHubUserID, c.ConnectionGeneration, c.TokenGeneration, claimant, refreshLease.Seconds()),
				principal, &sealed)
			return err
		})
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
		token, err := s.seal.open(connectionOwner(c.ReaderKey), refreshTokenKind, *sealed)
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

func (s *Connections) awaitRefresh(ctx context.Context, c Connection) (Connection, bool, error) {
	principal := auth.Principal{Issuer: c.Issuer, Subject: c.Subject}
	for wait := time.Duration(0); ; wait = refreshPoll {
		if err := clock.Real().Sleep(ctx, wait); err != nil {
			return c, false, err
		}
		var claimHeld bool
		next, err := scanConnection(s.pool.QueryRow(ctx, `select `+connectionColumns+`,
			coalesce(refresh_claim_until > clock_timestamp(), false)
			from github_connections where issuer = $1 and subject = $2`, c.Issuer, c.Subject), principal, &claimHeld)
		if err != nil {
			return c, false, fmt.Errorf("read the GitHub connection another process refreshes: %w", err)
		}
		if next.State != Connected || next.ReaderKey != c.ReaderKey {
			return next, false, nil
		}
		if !claimHeld {
			return next, true, nil
		}
	}
}

var errRefreshCommit = errors.New("commit the refreshed GitHub token")

func (s *Connections) commitRefresh(ctx context.Context, claimed Connection, claimant string, tokens githuboauth.Tokens, provider Provider) (Connection, error) {
	access, refresh := s.sealTokens(connectionOwner(claimed.ReaderKey), tokens)
	principal := auth.Principal{Issuer: claimed.Issuer, Subject: claimed.Subject}
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshOutcomeTimeout)
	defer cancel()
	wrote, err := s.writeRefresh(record, claimed, claimant, access, refresh, tokens)
	if errors.Is(err, errRefreshCommit) {
		settle, cancelSettle := context.WithTimeout(context.WithoutCancel(ctx), refreshOutcomeTimeout)
		defer cancelSettle()
		stands, readErr := s.refreshStands(settle, principal, access)
		if readErr != nil {
			return claimed, fmt.Errorf("%w; read its outcome: %w", err, readErr)
		}
		if stands {
			return s.Account(settle, principal)
		}
	}
	if err != nil {
		s.revokeToken(ctx, provider, claimed.GitHubUserID, tokens.AccessToken, "a refreshed GitHub token Dispatch could not record")
		return s.endRefresh(ctx, claimed, claimant, fmt.Errorf("record the refreshed GitHub token: %w", err))
	}
	if !wrote {
		next, err := s.Account(record, principal)
		s.revokeToken(ctx, provider, claimed.GitHubUserID, tokens.AccessToken, "a refreshed GitHub token whose connection ended meanwhile")
		return next, err
	}
	return s.Account(record, principal)
}

func (s *Connections) writeRefresh(ctx context.Context, claimed Connection, claimant, access string, refresh *string, tokens githuboauth.Tokens) (bool, error) {
	tx, err := s.pool.Begin(store.AsideFromRequest(ctx))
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

func (s *Connections) refreshStands(ctx context.Context, principal auth.Principal, access string) (bool, error) {
	var stands bool
	err := s.pool.QueryRow(ctx, `select state = 'connected' and access_token is not distinct from $3
		from github_connections where issuer = $1 and subject = $2 for update`,
		principal.Issuer, principal.Subject, access).Scan(&stands)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return stands, err
}

func (s *Connections) endRefresh(ctx context.Context, claimed Connection, claimant string, cause error) (Connection, error) {
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshOutcomeTimeout)
	defer cancel()
	if _, err := endConnections(record, s.pool, refreshFailed, claimed.Issuer, claimed.Subject, claimant); err != nil {
		return claimed, errors.Join(cause, fmt.Errorf("record that the GitHub connection needs reconnecting: %w", err))
	}
	next, err := s.Account(record, auth.Principal{Issuer: claimed.Issuer, Subject: claimed.Subject})
	return next, errors.Join(cause, err)
}

func (s *Connections) releaseRefresh(ctx context.Context, claimed Connection, claimant string, cause error) (Connection, error) {
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshOutcomeTimeout)
	defer cancel()
	if _, err := s.pool.Exec(record, `update github_connections set refresh_claimant = null, refresh_claim_until = null
		where issuer = $1 and subject = $2 and refresh_claimant = $3::uuid`, claimed.Issuer, claimed.Subject, claimant); err != nil {
		return claimed, errors.Join(cause, fmt.Errorf("release the GitHub connection's refresh claim: %w", err))
	}
	next, err := s.Account(record, auth.Principal{Issuer: claimed.Issuer, Subject: claimed.Subject})
	return next, errors.Join(cause, err)
}
