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
//
// The claim and each write of an outcome is a try (TryWrite) in a transaction of its own: a row
// another refresh, a link, an unlink, an authority event or a snippet publication holds is waited
// for outside it, in tries that roll back, and the write made again (Pool.RunHolding). None of
// these transactions is part of the request that found the token expired, so none takes a commit
// step ctx carries (WithoutBeforeCommit): a keyed request's mark of its key would commit with the
// claim, and a repeat of that request, failed before its own write, would be answered as made.
func (s *GitHubConnections) Refresh(ctx context.Context, c GitHubConnection, provider GitHubProvider) (GitHubConnection, error) {
	principal := auth.Principal{Issuer: c.Issuer, Subject: c.Subject}
	for {
		claimant := uuid.NewString()
		var sealed *string
		var claimed GitHubConnection
		err := s.pool.RunHolding(WithoutBeforeCommit(ctx), pgx.TxOptions{}, nil, func(tx pgx.Tx) error {
			sealed = nil
			return TryRow(ctx, tx, func(row pgx.Row) error {
				var err error
				claimed, err = scanGitHubConnection(row, principal, &sealed)
				return err
			}, `update github_connections
			set refresh_claimant = $6::uuid, refresh_claim_until = clock_timestamp() + make_interval(secs => $7)
			where issuer = $1 and subject = $2 and github_user_id = $3 and connection_generation = $4 and token_generation = $5
			and state = 'connected' and (refresh_claim_until is null or refresh_claim_until <= clock_timestamp())
			returning `+githubConnectionColumns+`, refresh_token`,
				c.Issuer, c.Subject, c.GitHubUserID, c.ConnectionGeneration, c.TokenGeneration, claimant, githubRefreshLease.Seconds())
		})
		if err != nil {
			return c, fmt.Errorf("claim the GitHub connection's refresh: %w", err)
		}
		if claimed.Now.IsZero() {
			// Another process holds the claim, or the connection moved: read its outcome.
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
		if next.State != GitHubConnected || next.ReaderKey != c.ReaderKey {
			return next, false, nil
		}
		if !claimHeld {
			return next, true, nil
		}
		timer.Reset(githubRefreshPoll)
	}
}

// errRefreshCommit marks a COMMIT of a refresh's write that answered an error: the write may stand.
var errRefreshCommit = errors.New("commit the refreshed GitHub token")

// commitRefresh writes tokens, the pair GitHub rotated for claimed under claimant's claim, under
// the next token generation, each lifetime counted from claimed.Now, the database's time of the
// claim, where the claim still stands on a connected row (Refresh says why that row is still at
// claimed's generations); where it does not, it revokes the new access token, which nothing will
// hold.
//
// A write whose COMMIT answered an error may have committed, and its connection then holds the new
// access token, which a revocation would break. So the token is revoked, and the connection made
// reconnect_required, only once refreshStands reads that the write does not stand. Where that read
// fails too, the token is kept and the error answered: if the write did not commit, the token stays
// live at GitHub, held by no row, until its access expiry.
func (s *GitHubConnections) commitRefresh(ctx context.Context, claimed GitHubConnection, claimant string, tokens githuboauth.Tokens, provider GitHubProvider) (GitHubConnection, error) {
	access, refresh := s.sealTokens(githubConnectionOwner(claimed.ReaderKey), tokens)
	principal := auth.Principal{Issuer: claimed.Issuer, Subject: claimed.Subject}
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), githubRefreshOutcomeTimeout)
	defer cancel()
	wrote, err := s.writeRefresh(record, claimed, claimant, access, refresh, tokens)
	if errors.Is(err, errRefreshCommit) {
		// A COMMIT whose answer never comes can spend all of record's deadline.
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
		// GitHub spent the old refresh token and Dispatch did not keep the new one: the pair is lost
		// to it either way.
		s.revokeToken(ctx, provider, claimed.GitHubUserID, tokens.AccessToken, "a refreshed GitHub token Dispatch could not record")
		return s.endRefresh(ctx, claimed, claimant, fmt.Errorf("record the refreshed GitHub token: %w", err))
	}
	if !wrote {
		// The read goes first: the revocation may take up to githuboauth.Timeout, which would
		// leave the read none of record's deadline.
		next, err := s.Get(record, principal)
		s.revokeToken(ctx, provider, claimed.GitHubUserID, tokens.AccessToken, "a refreshed GitHub token whose connection ended meanwhile")
		return next, err
	}
	return s.Get(record, principal)
}

// writeRefresh writes commitRefresh's pair where claimant's claim still stands on a connected row,
// and answers whether it did. The write is a transaction of its own, so only its COMMIT can leave
// its outcome unknown, an error marked errRefreshCommit; with any other error nothing was written.
// The transaction ends before writeRefresh returns, so no connection is held while GitHub is asked
// to revoke. The pair is no part of the request that found the token expired, so the request's
// BeforeCommit step stays out of it.
func (s *GitHubConnections) writeRefresh(ctx context.Context, claimed GitHubConnection, claimant, access string, refresh *string, tokens githuboauth.Tokens) (bool, error) {
	var written, committed bool
	var commitErr error
	err := s.pool.RunHolding(WithoutBeforeCommit(ctx), pgx.TxOptions{}, nil, func(tx pgx.Tx) error {
		written, committed, commitErr = false, false, nil
		tag, err := TryWrite(ctx, tx, `update github_connections set access_token = $4, refresh_token = $5,
			access_expires_at = $6, refresh_expires_at = $7, token_generation = token_generation + 1,
			refresh_claimant = null, refresh_claim_until = null, updated_at = clock_timestamp()
			where issuer = $1 and subject = $2 and refresh_claimant = $3::uuid and state = 'connected'`,
			claimed.Issuer, claimed.Subject, claimant,
			access, refresh, expiresAfter(claimed.Now, tokens.AccessExpiresIn), expiresAfter(claimed.Now, tokens.RefreshExpiresIn))
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		written = true
		if err := tx.Commit(ctx); err != nil {
			commitErr = err
			return err
		}
		committed = true
		return nil
	})
	switch {
	case commitErr != nil:
		return false, fmt.Errorf("%w: %w", errRefreshCommit, commitErr)
	case err != nil:
		return false, err
	}
	return written && committed, nil
}

// refreshStands reads, after the COMMIT of a refresh's write answered an error, whether that write
// stands: principal's row is connected and holds access, the very sealed access token the write
// stored, which no other write holds (each seal draws a nonce of its own). A COMMIT whose answer was
// lost can still be committing, and its transaction holds the row's lock until it ends, so the read's
// transaction takes the row by principal alone NOWAIT first and reads it, and where the row is held,
// waits for it in tries outside any transaction and begins again (Pool.RunHolding's wait for its
// step's rows): a predicate on the token or the state would pass over the row as it stood before
// the write instead of waiting for it. An unlink, a relink or a revocation after the commit leaves a
// row that is not this write's. The error is the database's where the row could not be read within
// ctx.
func (s *GitHubConnections) refreshStands(ctx context.Context, principal auth.Principal, access string) (bool, error) {
	const row = `select 1 from github_connections where issuer = $1 and subject = $2 for update`
	wait := HoldKeys().AwaitingRows(row, row+` nowait`, principal.Issuer, principal.Subject)
	var stands bool
	err := s.pool.RunHolding(ctx, pgx.TxOptions{}, []HoldStep{wait}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `select state = 'connected' and access_token is not distinct from $3
			from github_connections where issuer = $1 and subject = $2`,
			principal.Issuer, principal.Subject, access).Scan(&stands)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return stands, err
}

// endRefresh makes claimed reconnect_required with no token, where claimant's claim still stands on
// a connected row, because of cause, and answers the connection as it then stands with cause.
func (s *GitHubConnections) endRefresh(ctx context.Context, claimed GitHubConnection, claimant string, cause error) (GitHubConnection, error) {
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), githubRefreshOutcomeTimeout)
	defer cancel()
	if err := s.pool.RunHolding(WithoutBeforeCommit(record), pgx.TxOptions{}, nil, func(tx pgx.Tx) error {
		_, err := TryWrite(record, tx, `update github_connections set state = 'reconnect_required', access_token = null,
			refresh_token = null, refresh_claimant = null, refresh_claim_until = null, updated_at = clock_timestamp()
			where issuer = $1 and subject = $2 and refresh_claimant = $3::uuid and state = 'connected'`,
			claimed.Issuer, claimed.Subject, claimant)
		return err
	}); err != nil {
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
	if err := s.pool.RunHolding(WithoutBeforeCommit(record), pgx.TxOptions{}, nil, func(tx pgx.Tx) error {
		_, err := TryWrite(record, tx, `update github_connections set refresh_claimant = null, refresh_claim_until = null
			where issuer = $1 and subject = $2 and refresh_claimant = $3::uuid`, claimed.Issuer, claimed.Subject, claimant)
		return err
	}); err != nil {
		return claimed, errors.Join(cause, fmt.Errorf("release the GitHub connection's refresh claim: %w", err))
	}
	next, err := s.Get(record, auth.Principal{Issuer: claimed.Issuer, Subject: claimed.Subject})
	return next, errors.Join(cause, err)
}
