package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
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
