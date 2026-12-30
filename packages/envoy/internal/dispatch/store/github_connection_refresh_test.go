package store

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/store/commitfaulttest"
	"github.com/sjawhar/envoy/internal/runlimit"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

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

func (p *heldProvider) Revoke(ctx context.Context, accessToken string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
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

func rotatedPair(int) (githuboauth.Tokens, error) {
	return githuboauth.Tokens{AccessToken: "rotated_access_not_a_secret", RefreshToken: "rotated_refresh_not_a_secret",
		AccessExpiresIn: 8 * time.Hour, RefreshExpiresIn: 184 * 24 * time.Hour}, nil
}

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

func TestARealGitHubRefreshAtItsRequestsLimitKeepsOnlyUnsentTokens(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, phase := range []string{"before a connection", "waiting for a connection", "after a connection"} {
		t.Run(phase, func(t *testing.T) {
			connections, c := expiredConnection(t, database)
			principal := auth.Principal{Issuer: c.Issuer, Subject: c.Subject}
			readTokens := func() (access, refresh *string, claimed bool) {
				t.Helper()
				if err := database.Pool.QueryRow(t.Context(), `select access_token, refresh_token,
					refresh_claimant is not null or refresh_claim_until is not null
					from github_connections where issuer = $1 and subject = $2`, c.Issuer, c.Subject).Scan(&access, &refresh, &claimed); err != nil {
					t.Fatal(err)
				}
				return
			}
			access, refresh, _ := readTokens()
			if access == nil || refresh == nil {
				t.Fatal("the original connection holds no token pair")
			}
			start := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
			runs := clocktest.New(start)
			request, end := (runlimit.Limit{Clock: runs, Until: start.Add(10 * time.Minute)}).End(t.Context())
			defer end()
			waiting, received, release := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
			var requests atomic.Int64
			github := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				requests.Add(1)
				received <- struct{}{}
				<-release
			}))
			if phase != "after a connection" {
				github.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
					waiting <- struct{}{}
					<-release
					return nil, nil
				}}
				github.StartTLS()
			} else {
				github.Start()
			}
			t.Cleanup(github.Close)
			defer close(release)
			var connected atomic.Bool
			request = httptrace.WithClientTrace(request, &httptrace.ClientTrace{
				GetConn: func(string) {
					if phase == "before a connection" {
						runs.Advance(10 * time.Minute)
					}
				},
				GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
			})
			provider := githuboauth.New("Iv1.client", "client-secret-not-a-secret", github.URL, github.URL)
			type outcome struct {
				connection GitHubConnection
				err        error
			}
			answered := make(chan outcome, 1)
			go func() {
				next, err := connections.Refresh(request, c, provider)
				answered <- outcome{next, err}
			}()
			switch phase {
			case "waiting for a connection":
				testwait.Receive(t, "the refresh's TLS handshake before connection handoff", waiting)
				runs.Advance(10 * time.Minute)
			case "after a connection":
				testwait.Receive(t, "the token endpoint to receive the refresh", received)
				runs.Advance(10 * time.Minute)
			}
			result := testwait.Receive(t, "the real refresh to settle after its request's limit", answered)
			unsent := phase != "after a connection"
			wantState := GitHubReconnectRequired
			if unsent {
				wantState = GitHubConnected
			}
			if !errors.Is(request.Err(), context.DeadlineExceeded) || !errors.Is(result.err, context.DeadlineExceeded) {
				t.Errorf("the refresh at its request's limit: %v; request %v, want deadline exceeded", result.err, request.Err())
			}
			if errors.Is(result.err, githuboauth.ErrUnsent) != unsent || errors.Is(result.err, githuboauth.ErrClient) || errors.Is(result.err, githuboauth.ErrRefused) {
				t.Errorf("the refresh's error: %v, want unsent %t and no provider refusal", result.err, unsent)
			}
			if result.connection.State != wantState || result.connection.ConnectionGeneration != c.ConnectionGeneration || result.connection.TokenGeneration != c.TokenGeneration {
				t.Errorf("the refresh returned state %s at generations %d/%d, want %s at %d/%d",
					result.connection.State, result.connection.ConnectionGeneration, result.connection.TokenGeneration,
					wantState, c.ConnectionGeneration, c.TokenGeneration)
			}
			stored, err := connections.Get(t.Context(), principal)
			if err != nil || stored.State != wantState || stored.ConnectionGeneration != c.ConnectionGeneration || stored.TokenGeneration != c.TokenGeneration {
				t.Errorf("the stored connection is %s at generations %d/%d, %v; want %s at %d/%d",
					stored.State, stored.ConnectionGeneration, stored.TokenGeneration, err, wantState, c.ConnectionGeneration, c.TokenGeneration)
			}
			keptAccess, keptRefresh, claimed := readTokens()
			if claimed {
				t.Error("the refresh's claim is still held")
			}
			if unsent {
				if keptAccess == nil || keptRefresh == nil || *keptAccess != *access || *keptRefresh != *refresh {
					t.Error("the unsent refresh changed the original stored token pair")
				} else {
					owner := githubConnectionOwner(c.ReaderKey)
					openedAccess, accessErr := connections.seal.open(owner, githubAccessToken, *keptAccess)
					openedRefresh, refreshErr := connections.seal.open(owner, githubRefreshToken, *keptRefresh)
					if accessErr != nil || refreshErr != nil || openedAccess != "throwaway_access" || openedRefresh != "throwaway_refresh" {
						t.Error("the unsent refresh no longer opens to the original access and refresh tokens")
					}
				}
				if connected.Load() || requests.Load() != 0 {
					t.Errorf("the unsent refresh got a connection %t and sent %d requests, want neither", connected.Load(), requests.Load())
				}
			} else {
				if keptAccess != nil || keptRefresh != nil {
					t.Error("the refresh with an unknown outcome kept a token")
				}
				if !connected.Load() || requests.Load() != 1 {
					t.Errorf("the unknown refresh got a connection %t and sent %d requests, want a connection and one request", connected.Load(), requests.Load())
				}
			}
		})
	}
}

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

type answeredProvider struct {
	*heldProvider
	answered func(refreshing context.Context)
}

func (p answeredProvider) Refresh(ctx context.Context, refreshToken string) (githuboauth.Tokens, error) {
	tokens, err := p.heldProvider.Refresh(ctx, refreshToken)
	p.answered(ctx)
	return tokens, err
}

func TestARefreshAnsweredAsItsRequestsLimitPassesIsSettled(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const rotated = "rotated_access_not_a_secret"
	for _, row := range []struct {
		name      string
		refused   error
		unlinked  bool
		wantState string
		wantToken string
		revoked   []string
	}{
		{name: "a rotated pair", wantState: GitHubConnected, wantToken: rotated},
		{name: "a rotated pair whose connection ended meanwhile", unlinked: true, wantState: GitHubUnlinked, revoked: []string{rotated}},
		{name: "a refused refresh token", refused: githuboauth.ErrRefused, wantState: GitHubReconnectRequired},
		{name: "an unsent request", refused: githuboauth.ErrUnsent, wantState: GitHubConnected},
	} {
		t.Run(row.name, func(t *testing.T) {
			connections, c := expiredConnection(t, database)
			principal := auth.Principal{Issuer: c.Issuer, Subject: c.Subject}
			start := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
			runs := clocktest.New(start)
			request, endRequest := (runlimit.Limit{Clock: runs, Until: start.Add(10 * time.Minute)}).End(t.Context())
			defer endRequest()
			provider := &heldProvider{answer: func(n int) (githuboauth.Tokens, error) {
				if row.refused != nil {
					return githuboauth.Tokens{}, row.refused
				}
				return rotatedPair(n)
			}}
			next, err := connections.Refresh(request, c, answeredProvider{provider, func(refreshing context.Context) {
				if row.unlinked {
					if _, err := connections.Unlink(t.Context(), principal, nil); err != nil {
						t.Errorf("the unlink during the refresh: %v", err)
					}
				}
				if err := refreshing.Err(); err != nil {
					t.Errorf("the exchange ended before its request's limit: %v", err)
				}
				runs.Advance(10 * time.Minute)
				if err := refreshing.Err(); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("the exchange at its request's limit: %v, want deadline exceeded", err)
				}
			}})
			if !errors.Is(err, row.refused) || next.State != row.wantState {
				t.Errorf("the refresh answered %+v, %v; want state %s and the error %v", next, err, row.wantState, row.refused)
			}
			stored, err := connections.Get(t.Context(), principal)
			if err != nil || stored.State != row.wantState {
				t.Fatalf("the database holds %+v, %v; want state %s", stored, err, row.wantState)
			}
			var claimed bool
			if err := database.Pool.QueryRow(t.Context(), `select refresh_claimant is not null or refresh_claim_until is not null
				from github_connections where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject).Scan(&claimed); err != nil {
				t.Fatal(err)
			}
			if claimed {
				t.Error("the refresh's claim is still held")
			}
			if row.wantToken != "" {
				token, err := connections.AccessToken(t.Context(), stored)
				if err != nil || token != row.wantToken || stored.TokenGeneration != c.TokenGeneration+1 {
					t.Errorf("the connection opens to %q at token generation %d, %v; want %q at %d",
						token, stored.TokenGeneration, err, row.wantToken, c.TokenGeneration+1)
				}
			}
			if _, revoked := provider.seen(); !slices.Equal(revoked, row.revoked) {
				t.Errorf("revoked %q at GitHub, want %q", revoked, row.revoked)
			}
		})
	}
}

func TestARefreshWhoseWriteAnswerFailsSettlesBeforeAnyRevoke(t *testing.T) {
	t.Parallel()
	fault := commitfaulttest.New()
	const write = "token_generation = token_generation + 1"
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		fault.Configure(config)
		config.ConnConfig.Tracer = heldCallWatch{}
	})
	const rotated = "rotated_access_not_a_secret"
	connections := NewGitHubConnections(database.Pool, testSigningKey)
	principal := auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}
	var committed atomic.Bool
	fault.AfterCommit = func() { committed.Store(true) }
	refresh := func(t *testing.T, mode commitfaulttest.Mode) (GitHubConnection, GitHubConnection, *heldProvider, error) {
		t.Helper()
		refreshing, c := expiredConnection(t, database)
		provider := &heldProvider{answer: rotatedPair}
		committed.Store(false)
		fault.Arm(mode, write)
		next, err := refreshing.Refresh(poolguard.WithTransactionTracking(t.Context()), c, provider)
		return c, next, provider, err
	}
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
		c, next, provider, err := refresh(t, commitfaulttest.LostAnswer)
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

	t.Run("lost answer past the request's limit", func(t *testing.T) {
		refreshing, c := expiredConnection(t, database)
		start := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
		runs := clocktest.New(start)
		request, endRequest := (runlimit.Limit{Clock: runs, Until: start.Add(10 * time.Minute)}).End(poolguard.WithTransactionTracking(t.Context()))
		defer endRequest()
		provider := &heldProvider{answer: rotatedPair}
		committed.Store(false)
		fault.Arm(commitfaulttest.LostAnswer, write)
		next, err := refreshing.Refresh(request, c, answeredProvider{provider, func(context.Context) { runs.Advance(10 * time.Minute) }})
		if !committed.Load() {
			t.Fatalf("the fault met no commit of the refresh's write: %+v, %v", next, err)
		}
		if err != nil || next.State != GitHubConnected || next.TokenGeneration != c.TokenGeneration+1 {
			t.Errorf("the refresh answered %+v, %v; want the connection its write left and no error", next, err)
		}
		if held, token, claimed := stored(t); held.TokenGeneration != c.TokenGeneration+1 || token != rotated || claimed {
			t.Errorf("the database holds %+v opening to %q, claim held %t; want the rotated pair at token generation %d and no claim", held, token, claimed, c.TokenGeneration+1)
		}
		if _, revoked := provider.seen(); len(revoked) != 0 {
			t.Errorf("revoked %q at GitHub, want nothing: the connection holds the rotated access token", revoked)
		}
	})

	t.Run("unsent", func(t *testing.T) {
		c, next, provider, err := refresh(t, commitfaulttest.Unsent)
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
		ctx, call := heldCallContext(poolguard.WithTransactionTracking(t.Context()))
		fault.Arm(commitfaulttest.Held, write)
		go func() {
			_, err := refreshing.Refresh(ctx, c, provider)
			answered <- err
		}()
		held := testwait.Receive(t, "the refresh's held commit", fault.Held)
		call.awaitQueuedBehindItsCommit(t, database, answered)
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
		c, next, provider, err := refresh(t, commitfaulttest.LostAnswer)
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
		_, next, provider, err := refresh(t, commitfaulttest.LostAnswer)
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
		c, next, provider, err := refresh(t, commitfaulttest.LostAnswer)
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

	t.Run("unknown", func(t *testing.T) {
		_, next, provider, err := refresh(t, commitfaulttest.Cut)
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

type revokeWith func(ctx context.Context) error

func (revokeWith) Refresh(context.Context, string) (githuboauth.Tokens, error) {
	return githuboauth.Tokens{}, errors.New("no refresh is asked for")
}

func (revoke revokeWith) Revoke(ctx context.Context, _ string) error { return revoke(ctx) }

func TestARevokeBegunAfterItsRequestsLimitHasItsOwnBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		client, leave := context.WithCancel(t.Context())
		request, end := (runlimit.Limit{Clock: clock.Real(), Until: time.Now().Add(10 * time.Minute)}).End(client)
		defer end()
		leave()
		time.Sleep(10 * time.Minute)
		var begun, bounded, ended error
		(&GitHubConnections{}).revokeToken(request, revokeWith(func(ctx context.Context) error {
			begun = ctx.Err()
			time.Sleep(githubRefreshOutcomeTimeout - time.Nanosecond)
			bounded = ctx.Err()
			time.Sleep(time.Nanosecond)
			synctest.Wait()
			ended = ctx.Err()
			return nil
		}), 7, "token", "a test's token")
		if begun != nil || bounded != nil || !errors.Is(ended, context.DeadlineExceeded) {
			t.Fatalf("a revoke after its client and its request's limit: %v as it began, %v within its own bound and %v at it; want nil, nil and its deadline passed",
				begun, bounded, ended)
		}
	})
}
