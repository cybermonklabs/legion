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
	// ErrGitHubLinkOutcomeUnknown is a completion whose COMMIT answered no outcome and whose
	// outcome could not be read afterwards either: the connection may hold its tokens, so the
	// caller must not revoke them.
	ErrGitHubLinkOutcomeUnknown = errors.New("the GitHub link completion's outcome is unknown")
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

// ClaimLink takes the link flow nonce for its completion by person's principal: one statement
// marks the row consumed, so a second completion of the same flow, on any process, finds it taken.
// A row of another person or principal, one created lifetime ago or longer, one already consumed
// and one an unlink deleted are not taken (ErrGitHubLinkNotPending). It writes in a transaction of
// its own: a write attempt records a bare write as durable before it is sent (bareStatement), so
// only a conflict PostgreSQL answers inside a transaction leaves the completion free to run again,
// which it may, since nothing has gone to GitHub yet.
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

// CompleteLink writes the connection of claim's principal to user, the GitHub account GitHub's
// /user named for tokens, which it seals for the principal and that account, each token's expiry
// counted from the claim's time. In one transaction it deletes the claimed row, which an unlink
// deletes too, and writes the connection only where the principal's connection generation is
// still the one the flow started from; the write moves that generation and the token generation
// on, and clears any refresh claim, so no proof, refresh or completion of the generation before
// it stands. Where the row is gone or the generation moved, nothing is written
// (ErrGitHubLinkEnded).
//
// A relink, a flow started while the principal was connected, writes over that connection's token
// pair. After the claimed row's delete, in the order Unlink takes the two, it reads under the
// row's lock the sealed access token and the GitHub account of the connected row it replaces, and
// once the write commits, where provider is given, it revokes that access token at GitHub
// (GitHubProvider.Revoke), opened for the account it was sealed for, which may be another than
// user: that token alone, never the App's whole grant for the user. A revocation that fails, and
// a token no signing key of the set opens any more, are logged without the token and change
// nothing of the answer.
//
// It answers nil once the write commits and reads nothing of the database after it, so no later
// failure can make the caller revoke tokens the connection holds; on an error nothing is revoked
// and the tokens are the caller's to revoke. A COMMIT that answers an error may still have
// committed (its answer lost on the way back), so CompleteLink then settles the outcome
// (completionStands) before it answers: nil where the write stands, the commit's error where it
// does not, and ErrGitHubLinkOutcomeUnknown, whose tokens the caller must keep, where the database
// cannot say. A caller reads the connection it wrote with Get.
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
	// The connected row a relink replaces, whose access token is revoked once the write commits.
	var replaced *string
	var replacedUserID *int64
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

// completionStands reads, after a COMMIT of claim's completion answered an error, whether the
// completion's write stands: the principal's connected row holds access, the very sealed access
// token the completion wrote, which no other write ever holds, at the connection generation it
// wrote, one past claim's. The completion's transaction deleted claim's pending row first and holds
// that row's lock until it commits or aborts, and a COMMIT whose answer was lost can still be
// committing, so the read waits on that lock: only once the transaction has ended does the
// connection row tell its outcome. An unlink or relink after the commit leaves another row, which
// is no write of this completion's. The error is the database's where it could not be read within
// ctx.
func (s *GitHubConnections) completionStands(ctx context.Context, claim GitHubLinkClaim, access string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select 1 from github_pending_links where nonce = $1 and issuer = $2 and subject = $3 for update`,
		claim.Nonce, claim.Principal.Issuer, claim.Principal.Subject); err != nil {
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

// expiresAfter is lifetime after from, or nil, which the database keeps as no expiry, for a
// lifetime of zero: a token GitHub answered with no expiry.
func expiresAfter(from time.Time, lifetime time.Duration) *time.Time {
	if lifetime <= 0 {
		return nil
	}
	at := from.Add(lifetime)
	return &at
}
