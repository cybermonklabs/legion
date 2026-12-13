package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/store/commitfault"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldProvider is GitHub's token side as a test holds it: each refresh is recorded, signals
// arrived when it is set, waits for release when it is set, and answers what answer gives the
// numbered refresh; each revocation is recorded.
type heldProvider struct {
	mu        sync.Mutex
	refreshes []string
	revoked   []string
	arrived   chan struct{}
	release   chan struct{}
	answer    func(int) (githuboauth.Tokens, error)
}

func (p *heldProvider) Refresh(_ context.Context, refreshToken string) (githuboauth.Tokens, error) {
	p.mu.Lock()
	p.refreshes = append(p.refreshes, refreshToken)
	n := len(p.refreshes)
	p.mu.Unlock()
	if p.arrived != nil {
		p.arrived <- struct{}{}
	}
	if p.release != nil {
		<-p.release
	}
	return p.answer(n)
}

func (p *heldProvider) Revoke(_ context.Context, accessToken string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.revoked = append(p.revoked, accessToken)
	return nil
}

func (p *heldProvider) seen() (refreshes, revoked []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.refreshes), slices.Clone(p.revoked)
}

// rotatedPair is the pair a refresh rotates to (refresh-rotated's shape, throwaway values).
func rotatedPair(int) (githuboauth.Tokens, error) {
	return githuboauth.Tokens{AccessToken: "rotated_access_not_a_secret", RefreshToken: "rotated_refresh_not_a_secret",
		AccessExpiresIn: 8 * time.Hour, RefreshExpiresIn: 184 * 24 * time.Hour}, nil
}

// expiredConnection seeds alice's connected connection at generations 2 and 3
// (githubAuthorityConnection) with its access token expired a minute ago and its refresh token
// good for a day, and answers it as Get reads it.
func expiredConnection(t *testing.T, database *Store) (*GitHubConnections, GitHubConnection) {
	t.Helper()
	githubAuthorityExec(t, database, `delete from github_connections`)
	connections, reader := githubAuthorityConnection(t, database)
	githubAuthorityExec(t, database, `update github_connections set access_expires_at = now() - interval '1 minute',
		refresh_expires_at = now() + interval '1 day' where subject = 'alice'`)
	c, err := connections.Get(t.Context(), auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject})
	if err != nil || c.State != "connected" || !c.Now.After(c.AccessExpiresAt) {
		t.Fatalf("the expired connection: %+v, %v", c, err)
	}
	return connections, c
}

// Two processes that find the same expired token refresh it once: the one whose claim wins asks
// GitHub, while the other waits on the row and never spends the same refresh token, and both read
// the pair the winner committed under the next token generation, which opens.
func TestTwoProcessesRefreshAConnectionOnce(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	first, c := expiredConnection(t, database)
	second := NewGitHubConnections(database.Pool, testSigningKey)
	provider := &heldProvider{arrived: make(chan struct{}, 2), release: make(chan struct{}), answer: rotatedPair}
	results := make(chan GitHubConnection, 2)
	failures := make(chan error, 2)
	for _, process := range []*GitHubConnections{first, second} {
		go func() {
			next, err := process.Refresh(t.Context(), c, provider)
			failures <- err
			results <- next
		}()
	}
	<-provider.arrived
	// Many of the waiter's polls pass while the winner's refresh is held.
	time.Sleep(10 * githubRefreshPoll)
	if refreshes, _ := provider.seen(); len(refreshes) != 1 || refreshes[0] != "throwaway_refresh" {
		t.Fatalf("refreshes while one is held: %q, want the one refresh token once", refreshes)
	}
	close(provider.release)
	for range 2 {
		if err := <-failures; err != nil {
			t.Errorf("a refresh failed: %v", err)
		}
		next := <-results
		if next.State != "connected" || next.ConnectionGeneration != c.ConnectionGeneration || next.TokenGeneration != c.TokenGeneration+1 {
			t.Errorf("a process read %+v, want connected at token generation %d", next, c.TokenGeneration+1)
			continue
		}
		if token, err := first.AccessToken(t.Context(), next); err != nil || token != "rotated_access_not_a_secret" {
			t.Errorf("the committed successor does not open: %v", err)
		}
	}
	if refreshes, _ := provider.seen(); len(refreshes) != 1 {
		t.Errorf("refreshes GitHub received: %d, want 1", len(refreshes))
	}
}

// A refresh GitHub refuses, and one whose answer is lost, make the connection reconnect_required
// with no token, and the claim is gone; a refresh that never reached GitHub and GitHub's refusal of
// the client spent nothing, so the connection stays connected and expired with its tokens, the
// claim released for a later refresh; a connection whose refresh token expired is
// reconnect_required without asking GitHub.
func TestARefreshOutcomeEndsReleasesOrNeverAsks(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for name, row := range map[string]struct {
		answer    error
		prepare   string
		wantState string
		asked     int
	}{
		"bad_refresh_token":       {fmt.Errorf("%w: bad_refresh_token", githuboauth.ErrRefused), "", "reconnect_required", 1},
		"a lost answer":           {errors.New("GitHub's answer to POST /login/oauth/access_token was cut off: unexpected EOF"), "", "reconnect_required", 1},
		"an unsent request":       {githuboauth.ErrUnsent, "", "connected", 1},
		"a refused client":        {githuboauth.ErrClient, "", "connected", 1},
		"an expired refresh":      {nil, `update github_connections set refresh_expires_at = now() - interval '1 second'`, "reconnect_required", 0},
		"no refresh token at all": {nil, `update github_connections set refresh_token = null, refresh_expires_at = null`, "reconnect_required", 0},
	} {
		connections, c := expiredConnection(t, database)
		if row.prepare != "" {
			githubAuthorityExec(t, database, row.prepare)
		}
		provider := &heldProvider{answer: func(int) (githuboauth.Tokens, error) { return githuboauth.Tokens{}, row.answer }}
		next, err := connections.Refresh(t.Context(), c, provider)
		if err == nil || next.State != row.wantState || next.TokenGeneration != c.TokenGeneration || next.ConnectionGeneration != c.ConnectionGeneration {
			t.Errorf("%s: %+v, %v, want state %s at the same generations and an error", name, next, err, row.wantState)
		}
		if refreshes, _ := provider.seen(); len(refreshes) != row.asked {
			t.Errorf("%s: GitHub was asked %d times, want %d", name, len(refreshes), row.asked)
		}
		var tokens, claimed bool
		if err := database.Pool.QueryRow(t.Context(), `select access_token is not null and refresh_token is not null,
			refresh_claimant is not null from github_connections where subject = 'alice'`).Scan(&tokens, &claimed); err != nil {
			t.Fatal(err)
		}
		if claimed || tokens != (row.wantState == "connected" && row.prepare == "") {
			t.Errorf("%s: tokens kept %t, claim held %t", name, tokens, claimed)
		}
	}
}

// An unlink while a refresh is held ends the generation the refresh claimed under: the pair GitHub
// rotated is written nowhere and is revoked at GitHub, and the connection stays unlinked.
func TestAnUnlinkDefeatsAHeldRefresh(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	connections, c := expiredConnection(t, database)
	provider := &heldProvider{arrived: make(chan struct{}, 1), release: make(chan struct{}), answer: rotatedPair}
	done := make(chan GitHubConnection, 1)
	go func() {
		next, _ := connections.Refresh(t.Context(), c, provider)
		done <- next
	}()
	<-provider.arrived
	ended, err := connections.Unlink(t.Context(), auth.Principal{Issuer: c.Issuer, Subject: c.Subject}, nil)
	if err != nil || ended.State != "unlinked" || ended.ConnectionGeneration != c.ConnectionGeneration+1 {
		t.Fatalf("the unlink under the held refresh: %+v, %v", ended, err)
	}
	close(provider.release)
	if next := <-done; next.State != "unlinked" || next.ConnectionGeneration != ended.ConnectionGeneration {
		t.Errorf("the released refresh answered %+v, want the unlinked connection", next)
	}
	if _, revoked := provider.seen(); !slices.Equal(revoked, []string{"rotated_access_not_a_secret"}) {
		t.Errorf("revoked %q, want the rotated access token the ended connection will never hold", revoked)
	}
	var tokens bool
	if err := database.Pool.QueryRow(t.Context(), `select access_token is null and refresh_token is null from github_connections where subject = 'alice'`).Scan(&tokens); err != nil || !tokens {
		t.Errorf("the ended connection holds a token: %v", err)
	}
}

// A refresh whose write's commit answers an error settles what the database holds before it
// revokes anything, as a link completion does: an answer lost after Postgres committed leaves the
// connection connected under the next token generation with the rotated pair, which nothing
// revokes; a commit Postgres never got writes nothing, so the rotated access token, which no row
// holds, is revoked and the connection is reconnect_required; a commit held while the refresh reads
// its outcome is waited for, and stands; an unlink, a revocation or a relink that lands after the
// commit wins and keeps its connection, and only the rotated access token, which no row then holds,
// is revoked; and where the outcome cannot be read, nothing is revoked. The fault finds the
// refresh's write by its text, which a cached statement does not send, so the pool sends each
// statement with its text; each case shows the fault met the write.
func TestARefreshWhoseWriteAnswerFailsSettlesBeforeAnyRevoke(t *testing.T) {
	t.Parallel()
	fault := commitfault.New()
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.DialFunc = fault.Wrap(nil)
		config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	})
	const write = "token_generation = token_generation + 1"
	const rotated = "rotated_access_not_a_secret"
	connections := NewGitHubConnections(database.Pool, testSigningKey)
	principal := auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}
	var committed atomic.Bool
	fault.AfterCommit = func() { committed.Store(true) }
	// refresh refreshes alice's expired connection to GitHub's rotation, with the fault armed with
	// mode on its write, and answers the connection it began from, its answer, its GitHub and its
	// error. The refresh runs on a tracked context, as a request's does, so a transaction of its
	// still open when it next asks the pool for a connection is refused.
	refresh := func(t *testing.T, mode commitfault.Mode) (GitHubConnection, GitHubConnection, *heldProvider, error) {
		t.Helper()
		refreshing, c := expiredConnection(t, database)
		provider := &heldProvider{answer: rotatedPair}
		committed.Store(false)
		fault.Arm(mode, write)
		next, err := refreshing.Refresh(WithTransactionTracking(t.Context()), c, provider)
		return c, next, provider, err
	}
	// stored is alice's connection as the database holds it, the access token it opens to, and
	// whether a refresh claim is still on it.
	stored := func(t *testing.T) (GitHubConnection, string, bool) {
		t.Helper()
		c, err := connections.Get(t.Context(), principal)
		if err != nil {
			t.Fatal(err)
		}
		var claimed bool
		if err := database.Pool.QueryRow(t.Context(), `select refresh_claimant is not null from github_connections
			where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject).Scan(&claimed); err != nil {
			t.Fatal(err)
		}
		if c.State != GitHubConnected {
			return c, "", claimed
		}
		token, err := connections.AccessToken(t.Context(), c)
		if err != nil {
			t.Fatal(err)
		}
		return c, token, claimed
	}

	t.Run("lost answer", func(t *testing.T) {
		c, next, provider, err := refresh(t, commitfault.LostAnswer)
		if !committed.Load() {
			t.Fatalf("the fault met no commit of the refresh's write: %+v, %v", next, err)
		}
		held, token, claimed := stored(t)
		if held.State != GitHubConnected || held.TokenGeneration != c.TokenGeneration+1 || token != rotated || claimed {
			t.Errorf("the database holds %+v opening to %q, claim held %t; want the rotated pair at token generation %d and no claim", held, token, claimed, c.TokenGeneration+1)
		}
		if _, revoked := provider.seen(); len(revoked) != 0 {
			t.Errorf("revoked %q at GitHub, want nothing: the connection holds the rotated access token", revoked)
		}
		if err != nil || next.State != GitHubConnected || next.TokenGeneration != c.TokenGeneration+1 {
			t.Errorf("the refresh answered %+v, %v; want the connection its write left and no error", next, err)
		}
	})

	t.Run("unsent", func(t *testing.T) {
		c, next, provider, err := refresh(t, commitfault.Unsent)
		held, _, claimed := stored(t)
		if held.State != GitHubReconnectRequired || held.TokenGeneration != c.TokenGeneration || claimed {
			t.Errorf("the database holds %+v, claim held %t; want it reconnect_required at token generation %d and no claim", held, claimed, c.TokenGeneration)
		}
		if _, revoked := provider.seen(); !slices.Equal(revoked, []string{rotated}) {
			t.Errorf("revoked %q at GitHub, want the rotated access token, which no row holds", revoked)
		}
		if err == nil || next.State != GitHubReconnectRequired {
			t.Errorf("the refresh answered %+v, %v; want reconnect_required and its error", next, err)
		}
	})

	t.Run("held", func(t *testing.T) {
		refreshing, c := expiredConnection(t, database)
		provider := &heldProvider{answer: rotatedPair}
		answered := make(chan error, 1)
		fault.Arm(commitfault.Held, write)
		go func() {
			_, err := refreshing.Refresh(WithTransactionTracking(t.Context()), c, provider)
			answered <- err
		}()
		held := testwait.Receive(t, "the refresh's held commit", fault.Held)
		// The held commit's transaction locks alice's row until it ends: the refresh's next statement
		// on that row waits for it, whatever that statement is.
		testwait.Eventually(t, "a statement of the refresh to wait on the row its held commit locks, or the refresh to answer", func() bool {
			var waiting int
			err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity
				where datname = current_database() and wait_event_type = 'Lock' and query like '%github_connections%'`).Scan(&waiting)
			return len(answered) != 0 || err == nil && waiting == 1
		})
		select {
		case err := <-answered:
			_ = held.Release()
			t.Fatalf("the refresh answered %v while its commit was held", err)
		default:
		}
		if err := held.Release(); err != nil {
			t.Fatal(err)
		}
		err := testwait.Receive(t, "the held refresh's answer", answered)
		if _, revoked := provider.seen(); len(revoked) != 0 {
			t.Errorf("revoked %q at GitHub, want nothing: the connection holds the rotated access token", revoked)
		}
		if got, token, _ := stored(t); got.TokenGeneration != c.TokenGeneration+1 || token != rotated {
			t.Errorf("the database holds %+v opening to %q, want the rotated pair at token generation %d", got, token, c.TokenGeneration+1)
		}
		if err != nil {
			t.Errorf("the held refresh: %v, want nil once its commit committed", err)
		}
	})

	t.Run("unlink after commit", func(t *testing.T) {
		fault.AfterCommit = func() {
			committed.Store(true)
			if _, err := connections.Unlink(t.Context(), principal, nil); err != nil {
				t.Errorf("the unlink after the commit: %v", err)
			}
		}
		defer func() { fault.AfterCommit = func() { committed.Store(true) } }()
		c, next, provider, err := refresh(t, commitfault.LostAnswer)
		if !committed.Load() {
			t.Fatalf("the fault met no commit of the refresh's write: %+v, %v", next, err)
		}
		held, _, _ := stored(t)
		if held.State != GitHubUnlinked || held.ConnectionGeneration != c.ConnectionGeneration+1 {
			t.Errorf("the database holds %+v, want the unlink's connection at generation %d", held, c.ConnectionGeneration+1)
		}
		var tokens bool
		if err := database.Pool.QueryRow(t.Context(), `select access_token is not null or refresh_token is not null from github_connections
			where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject).Scan(&tokens); err != nil || tokens {
			t.Errorf("the unlinked connection holds a token: %t, %v", tokens, err)
		}
		if err == nil || next.State != GitHubUnlinked || next.ConnectionGeneration != held.ConnectionGeneration {
			t.Errorf("the refresh answered %+v, %v; want the unlinked connection and its error", next, err)
		}
		if _, revoked := provider.seen(); !slices.Equal(revoked, []string{rotated}) {
			t.Errorf("revoked %q at GitHub, want the rotated access token, which no row holds", revoked)
		}
	})

	t.Run("revocation after commit", func(t *testing.T) {
		fault.AfterCommit = func() {
			committed.Store(true)
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Errorf("the revocation after the commit: %v", err)
				return
			}
			defer tx.Rollback(t.Context())
			if _, err := EndGitHubAuthority(t.Context(), tx, GitHubAuthorityChange{GitHubUserID: 10}); err != nil {
				t.Errorf("the revocation after the commit: %v", err)
				return
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Errorf("the revocation after the commit: %v", err)
			}
		}
		defer func() { fault.AfterCommit = func() { committed.Store(true) } }()
		_, next, provider, err := refresh(t, commitfault.LostAnswer)
		if !committed.Load() {
			t.Fatalf("the fault met no commit of the refresh's write: %+v, %v", next, err)
		}
		held, _, claimed := stored(t)
		var tokens bool
		if err := database.Pool.QueryRow(t.Context(), `select access_token is not null or refresh_token is not null from github_connections
			where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject).Scan(&tokens); err != nil || tokens {
			t.Errorf("the revoked connection holds a token: %t, %v", tokens, err)
		}
		if held.State != GitHubReconnectRequired || claimed {
			t.Errorf("the database holds %+v, claim held %t; want the revocation's reconnect_required and no claim", held, claimed)
		}
		if _, revoked := provider.seen(); !slices.Equal(revoked, []string{rotated}) {
			t.Errorf("revoked %q at GitHub, want the rotated access token, which no row holds", revoked)
		}
		if err == nil || next.State != GitHubReconnectRequired {
			t.Errorf("the refresh answered %+v, %v; want the revoked connection and its error", next, err)
		}
	})

	t.Run("relink after commit", func(t *testing.T) {
		again := githuboauth.Tokens{AccessToken: "relinked_access_not_a_secret", RefreshToken: "relinked_refresh_not_a_secret"}
		fault.AfterCommit = func() {
			committed.Store(true)
			if err := connections.StartLink(t.Context(), "relinked", "alice@example.com", principal, githubLinkLifetime); err != nil {
				t.Errorf("the relink's start: %v", err)
				return
			}
			claim, err := connections.ClaimLink(t.Context(), "relinked", "alice@example.com", principal, githubLinkLifetime)
			if err != nil {
				t.Errorf("the relink's claim: %v", err)
				return
			}
			if err := connections.CompleteLink(t.Context(), claim, githuboauth.User{ID: 10, Login: "alice"}, again, nil); err != nil {
				t.Errorf("the relink after the commit: %v", err)
			}
		}
		defer func() { fault.AfterCommit = func() { committed.Store(true) } }()
		c, next, provider, err := refresh(t, commitfault.LostAnswer)
		if !committed.Load() {
			t.Fatalf("the fault met no commit of the refresh's write: %+v, %v", next, err)
		}
		held, token, _ := stored(t)
		if held.State != GitHubConnected || held.ConnectionGeneration != c.ConnectionGeneration+1 || token != again.AccessToken {
			t.Errorf("the database holds %+v opening to %q, want the relink's connection at generation %d", held, token, c.ConnectionGeneration+1)
		}
		if err == nil || next.ConnectionGeneration != held.ConnectionGeneration {
			t.Errorf("the refresh answered %+v, %v; want the relink's connection and its error", next, err)
		}
		if _, revoked := provider.seen(); !slices.Equal(revoked, []string{rotated}) {
			t.Errorf("revoked %q at GitHub, want the rotated access token alone, never the relink's", revoked)
		}
	})

	// Last: a cut fault leaves the pool unable to reach the database.
	t.Run("unknown", func(t *testing.T) {
		_, next, provider, err := refresh(t, commitfault.Cut)
		if !committed.Load() {
			t.Fatalf("the fault met no commit of the refresh's write: %+v, %v", next, err)
		}
		if _, revoked := provider.seen(); len(revoked) != 0 {
			t.Errorf("revoked %q at GitHub, want nothing: the database may hold the rotated access token", revoked)
		}
		if err == nil {
			t.Errorf("the refresh answered %+v and no error, want the error of an outcome it could not read", next)
		}
	})
}
