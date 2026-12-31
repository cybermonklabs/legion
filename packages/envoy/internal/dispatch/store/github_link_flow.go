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

var (
	ErrGitHubLinkNotPending     = errors.New("the GitHub link flow is not pending")
	ErrGitHubLinkEnded          = errors.New("the GitHub link ended while it completed")
	ErrGitHubLinkOutcomeUnknown = errors.New("the GitHub link completion's outcome is unknown")
)

type GitHubLinkClaim struct {
	Nonce                string
	Principal            auth.Principal
	ConnectionGeneration int64
	ClaimedAt            time.Time
}

func (s *GitHubConnections) StartLink(ctx context.Context, nonce, person string, principal auth.Principal, lifetime time.Duration) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the GitHub link start: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from github_pending_links where issuer = $1 and subject = $2
		and created_at <= clock_timestamp() - make_interval(secs => $3)`,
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

func (s *GitHubConnections) ClaimLink(ctx context.Context, nonce, person string, principal auth.Principal, lifetime time.Duration) (GitHubLinkClaim, error) {
	claim := GitHubLinkClaim{Nonce: nonce, Principal: principal}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return GitHubLinkClaim{}, fmt.Errorf("begin the take of the GitHub link flow: %w", err)
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `update github_pending_links set consumed_at = clock_timestamp()
		where nonce = $1 and person = $2 and issuer = $3 and subject = $4 and consumed_at is null
		and created_at > clock_timestamp() - make_interval(secs => $5)
		returning connection_generation, consumed_at`,
		nonce, person, principal.Issuer, principal.Subject, lifetime.Seconds()).Scan(&claim.ConnectionGeneration, &claim.ClaimedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return GitHubLinkClaim{}, ErrGitHubLinkNotPending
	}
	if err != nil {
		return GitHubLinkClaim{}, fmt.Errorf("take the GitHub link flow: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return GitHubLinkClaim{}, fmt.Errorf("commit the take of the GitHub link flow: %w", err)
	}
	return claim, nil
}

func (s *GitHubConnections) CompleteLink(ctx context.Context, claim GitHubLinkClaim, user githuboauth.User, tokens githuboauth.Tokens, provider GitHubProvider) error {
	key := githubauthority.ReaderKey{Issuer: claim.Principal.Issuer, Subject: claim.Principal.Subject, GitHubUserID: user.ID}
	access, refresh := s.sealTokens(githubConnectionOwner(key), tokens)
	accessExpires, refreshExpires := expiresAfter(claim.ClaimedAt, tokens.AccessExpiresIn), expiresAfter(claim.ClaimedAt, tokens.RefreshExpiresIn)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the GitHub link completion: %w", err)
	}
	defer tx.Rollback(ctx)
	taken, err := tx.Exec(ctx, `delete from github_pending_links where nonce = $1 and issuer = $2 and subject = $3 and consumed_at is not null`,
		claim.Nonce, key.Issuer, key.Subject)
	if err != nil {
		return fmt.Errorf("end the GitHub link flow: %w", err)
	}
	if taken.RowsAffected() == 0 {
		return ErrGitHubLinkEnded
	}
	var replaced *string
	var replacedUserID *int64
	args := []any{key.Issuer, key.Subject, user.ID, user.Login, access, refresh, accessExpires, refreshExpires}
	statement := `update github_connections set state = 'connected', github_user_id = $3, github_login = $4,
		access_token = $5, refresh_token = $6, access_expires_at = $7, refresh_expires_at = $8,
		connection_generation = connection_generation + 1, token_generation = token_generation + 1,
		refresh_claimant = null, refresh_claim_until = null, updated_at = clock_timestamp()
		where issuer = $1 and subject = $2 and connection_generation = $9`
	if claim.ConnectionGeneration == 0 {
		statement = `insert into github_connections (issuer, subject, state, github_user_id, github_login,
			access_token, refresh_token, access_expires_at, refresh_expires_at, connection_generation, token_generation)
			values ($1, $2, 'connected', $3, $4, $5, $6, $7, $8, 1, 1)
			on conflict (issuer, subject) do nothing`
	} else {
		args = append(args, claim.ConnectionGeneration)
		err = tx.QueryRow(ctx, `select access_token, github_user_id from github_connections
			where issuer = $1 and subject = $2 and state = 'connected' and connection_generation = $3 for update`,
			key.Issuer, key.Subject, claim.ConnectionGeneration).Scan(&replaced, &replacedUserID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read the GitHub connection the link replaces: %w", err)
		}
	}
	written, err := tx.Exec(ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("write the GitHub connection: %w", err)
	}
	if written.RowsAffected() == 0 {
		return ErrGitHubLinkEnded
	}
	if err := tx.Commit(ctx); err != nil {
		if CommitStoredNothing(err) {
			return fmt.Errorf("commit the GitHub link completion: %w", err)
		}
		stands, readErr := s.completionStands(ctx, claim, access)
		if readErr != nil {
			return fmt.Errorf("%w: commit the GitHub link completion: %w; read its outcome: %w", ErrGitHubLinkOutcomeUnknown, err, readErr)
		}
		if !stands {
			return fmt.Errorf("commit the GitHub link completion: %w", err)
		}
	}
	s.revoke(ctx, provider, claim.Principal, replacedUserID, replaced, "the token a GitHub relink replaced")
	return nil
}

func (s *GitHubConnections) completionStands(ctx context.Context, claim GitHubLinkClaim, access string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockPendingLink(ctx, tx, claim); err != nil {
		return false, fmt.Errorf("wait for the completion's transaction: %w", err)
	}
	var held int
	err = tx.QueryRow(ctx, `select count(*) from github_connections
		where issuer = $1 and subject = $2 and state = 'connected' and access_token = $3 and connection_generation = $4`,
		claim.Principal.Issuer, claim.Principal.Subject, access, claim.ConnectionGeneration+1).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("read the principal's connection: %w", err)
	}
	return held == 1, nil
}

func lockPendingLink(ctx context.Context, tx pgx.Tx, claim GitHubLinkClaim) error {
	return ExecLockWait(ctx, tx, `select 1 from github_pending_links where nonce = $1 and issuer = $2 and subject = $3 for update`,
		claim.Nonce, claim.Principal.Issuer, claim.Principal.Subject)
}

func expiresAfter(from time.Time, lifetime time.Duration) *time.Time {
	if lifetime <= 0 {
		return nil
	}
	at := from.Add(lifetime)
	return &at
}
