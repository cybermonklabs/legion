package github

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
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/commitfaulttest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const reconnectRequired = "reconnect_required"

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

func rotatedPair(int) (githuboauth.Tokens, error) {
	return githuboauth.Tokens{AccessToken: "rotated_access_not_a_secret", RefreshToken: "rotated_refresh_not_a_secret",
		AccessExpiresIn: 8 * time.Hour, RefreshExpiresIn: 184 * 24 * time.Hour}, nil
}

func expiredConnection(t *testing.T, database *store.Store) (*Connections, Connection) {
	t.Helper()
	exec(t, database, `delete from github_connections`)
	connections, reader := linkedReader(t, database)
	exec(t, database, `update github_connections set access_expires_at = now() - interval '1 minute',
		refresh_expires_at = now() + interval '1 day' where subject = 'alice'`)
	c, err := connections.Account(t.Context(), auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject})
	if err != nil || c.State != "connected" || !c.Now.After(c.AccessExpiresAt) {
		t.Fatalf("the expired connection: %+v, %v", c, err)
	}
	return connections, c
}

func TestTwoProcessesRefreshAConnectionOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	first, c := expiredConnection(t, database)
	second := NewConnections(database.Pool, testSigningKey)
	provider := &heldProvider{arrived: make(chan struct{}, 2), release: make(chan struct{}), answer: rotatedPair}
	results := make(chan Connection, 2)
	failures := make(chan error, 2)
	statements := &storetest.StatementArgsRecorder{}
	traced := storetest.Traced(t, database.Pool, statements, nil)
	watched := func(process *Connections) *Connections {
		return &Connections{seal: process.seal, pool: traced}
	}
	for _, process := range []*Connections{watched(first), watched(second)} {
		go func() {
			next, err := process.Refresh(t.Context(), c, provider)
			failures <- err
			results <- next
		}()
	}
	<-provider.arrived
	testwait.Until(t, "ten reads of the held claim by the process that waits for the refresh", func() (int, bool) {
		if refreshes, _ := provider.seen(); len(refreshes) != 1 || refreshes[0] != "throwaway_refresh" {
			t.Fatalf("refreshes while one is held: %q, want the one refresh token once", refreshes)
		}
		reads := len(statements.Matching("refresh_claim_until > clock_timestamp()"))
		return reads, reads >= 10
	})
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
	database := storetest.Open(t)
	for name, row := range map[string]struct {
		answer    error
		prepare   string
		wantState string
		asked     int
	}{
		"bad_refresh_token":       {fmt.Errorf("%w: bad_refresh_token", githuboauth.ErrRefused), "", reconnectRequired, 1},
		"a lost answer":           {errors.New("GitHub's answer to POST /login/oauth/access_token was cut off: unexpected EOF"), "", reconnectRequired, 1},
		"an unsent request":       {githuboauth.ErrUnsent, "", "connected", 1},
		"a refused client":        {githuboauth.ErrClient, "", "connected", 1},
		"an expired refresh":      {nil, `update github_connections set refresh_expires_at = now() - interval '1 second'`, reconnectRequired, 0},
		"no refresh token at all": {nil, `update github_connections set refresh_token = null, refresh_expires_at = null`, reconnectRequired, 0},
	} {
		connections, c := expiredConnection(t, database)
		if row.prepare != "" {
			exec(t, database, row.prepare)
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

func TestARefreshIsRefusedAConnectionOnlyBeforeItAsksGitHub(t *testing.T) {
	t.Parallel()
	bounds := connwait.Bounds{First: 100 * time.Millisecond, Later: 400 * time.Millisecond}
	database := storetest.WithConnectionWaits(t, storetest.Open(t), bounds)
	connections, c := expiredConnection(t, database)
	provider := &heldProvider{arrived: make(chan struct{}, 2), release: make(chan struct{}), answer: rotatedPair}
	type outcome struct {
		next Connection
		err  error
	}
	refresh := func() <-chan outcome {
		done := make(chan outcome, 1)
		go aborttest.Handle(t.Context(), func(ctx context.Context) {
			next, err := connections.Refresh(ctx, c, provider)
			done <- outcome{next, err}
		})
		return done
	}
	release := storetest.HoldConnections(t, database.Pool, 0)
	before := testwait.Receive(t, "the refresh that gets no connection for its claim", refresh())
	release()
	if _, refused := connwait.Refused(before.err); !refused {
		t.Errorf("a refresh with no connection for its claim ended with %v, want a refused wait", before.err)
	}
	if refreshes, _ := provider.seen(); len(refreshes) != 0 {
		t.Fatalf("GitHub was asked %d times by a refresh that claimed nothing", len(refreshes))
	}

	done := refresh()
	testwait.Receive(t, "GitHub to be asked", provider.arrived)
	release = storetest.HoldConnections(t, database.Pool, 0)
	close(provider.release)
	select {
	case early := <-done:
		t.Fatalf("the refresh that GitHub answered ended with no connection to store the token: %+v, %v", early.next, early.err)
	case <-time.After(4 * bounds.Later):
	}
	release()
	after := testwait.Receive(t, "the refresh that waited to store its token", done)
	if after.err != nil || after.next.State != "connected" || after.next.TokenGeneration != c.TokenGeneration+1 {
		t.Errorf("the refresh that waited to store its token: %+v, %v, want connected at token generation %d", after.next, after.err, c.TokenGeneration+1)
	}
}

type acquireLimits struct {
	answered       atomic.Bool
	waits, limited atomic.Int64
}

func (a *acquireLimits) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if a.answered.Load() {
		a.waits.Add(1)
		if _, limited := ctx.Deadline(); limited {
			a.limited.Add(1)
		}
	}
	return ctx
}

func (*acquireLimits) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {}

func (*acquireLimits) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*acquireLimits) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTheStoreOfARefreshedTokenWaitsForAConnectionUnderNoTimeLimit(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	linked, c := expiredConnection(t, database)
	acquires := &acquireLimits{}
	connections := &Connections{seal: linked.seal, pool: storetest.Traced(t, database.Pool, acquires, nil)}
	next, err := connections.Refresh(t.Context(), c, &heldProvider{answer: func(n int) (githuboauth.Tokens, error) {
		acquires.answered.Store(true)
		return rotatedPair(n)
	}})
	if err != nil || next.TokenGeneration != c.TokenGeneration+1 {
		t.Fatalf("the refresh: %+v, %v, want token generation %d", next, err, c.TokenGeneration+1)
	}
	if waits, limited := acquires.waits.Load(), acquires.limited.Load(); waits == 0 || limited != 0 {
		t.Errorf("%d of the %d waits for a connection after GitHub's answer had a time limit, want none of at least one", limited, waits)
	}
}

func TestARefreshWhoseLeaseEndsWhileItWaitsStillStoresItsToken(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	connections, c := expiredConnection(t, database)
	provider := &heldProvider{arrived: make(chan struct{}, 1), release: make(chan struct{}), answer: rotatedPair}
	done := make(chan error, 1)
	go func() {
		_, err := connections.Refresh(t.Context(), c, provider)
		done <- err
	}()
	testwait.Receive(t, "GitHub to be asked", provider.arrived)
	exec(t, database, `update github_connections set refresh_claim_until = now() - interval '1 second' where subject = 'alice'`)
	spent := &heldProvider{answer: func(int) (githuboauth.Tokens, error) {
		return githuboauth.Tokens{}, fmt.Errorf("%w: bad_refresh_token", githuboauth.ErrRefused)
	}}
	if next, err := connections.Refresh(t.Context(), c, spent); err == nil || next.State != reconnectRequired {
		t.Fatalf("the second process, whose refresh token GitHub had spent: %+v, %v, want %s and an error", next, err, reconnectRequired)
	}
	close(provider.release)
	if err := testwait.Receive(t, "the first refresh to end", done); err != nil {
		t.Errorf("the first refresh: %v", err)
	}
	stored, err := connections.Account(t.Context(), auth.Principal{Issuer: c.Issuer, Subject: c.Subject})
	if err != nil || stored.State != Connected || stored.TokenGeneration != c.TokenGeneration+1 {
		t.Fatalf("the connection: %+v, %v, want it connected at token generation %d", stored, err, c.TokenGeneration+1)
	}
	if token, err := connections.AccessToken(t.Context(), stored); err != nil || token != "rotated_access_not_a_secret" {
		t.Errorf("the connection opens to %q, %v, want the token that GitHub gave the first refresh", token, err)
	}
	if _, revoked := provider.seen(); len(revoked) != 0 {
		t.Errorf("revoked %q at GitHub, want nothing", revoked)
	}
}

func TestALateStoreOfARefreshedTokenKeepsWhatTheLinkBecameMeanwhile(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		meanwhile func(t *testing.T, database *store.Store, connections *Connections, c Connection)
		state     string
		renewals  int64
	}{
		"GitHub revoked the authorization": {func(t *testing.T, database *store.Store, _ *Connections, c Connection) {
			if ended, err := endConnections(t.Context(), database.Pool, revokedAtGitHub, c.GitHubUserID); err != nil || ended.RowsAffected() != 1 {
				t.Fatalf("the revocation at GitHub ended %d links, %v, want one", ended.RowsAffected(), err)
			}
		}, reconnectRequired, 0},
		"another process renewed the link once the lease ended": {func(t *testing.T, database *store.Store, connections *Connections, c Connection) {
			exec(t, database, `update github_connections set refresh_claim_until = now() - interval '1 second' where subject = 'alice'`)
			newer := &heldProvider{answer: func(n int) (githuboauth.Tokens, error) {
				tokens, err := rotatedPair(n)
				tokens.AccessToken = "newer_access_not_a_secret"
				return tokens, err
			}}
			if next, err := connections.Refresh(t.Context(), c, newer); err != nil || next.TokenGeneration != c.TokenGeneration+1 {
				t.Fatalf("the renewal of the other process: %+v, %v, want token generation %d", next, err, c.TokenGeneration+1)
			}
		}, Connected, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			connections, c := expiredConnection(t, database)
			provider := &heldProvider{arrived: make(chan struct{}, 1), release: make(chan struct{}), answer: rotatedPair}
			done := make(chan error, 1)
			go func() {
				_, err := connections.Refresh(t.Context(), c, provider)
				done <- err
			}()
			testwait.Receive(t, "GitHub to be asked", provider.arrived)
			row.meanwhile(t, database, connections, c)
			close(provider.release)
			if err := testwait.Receive(t, "the late refresh to end", done); err != nil {
				t.Errorf("the late refresh: %v", err)
			}
			stored, err := connections.Account(t.Context(), auth.Principal{Issuer: c.Issuer, Subject: c.Subject})
			if err != nil || stored.State != row.state || stored.TokenGeneration != c.TokenGeneration+row.renewals {
				t.Errorf("the link after the late store: %+v, %v, want it %s at token generation %d", stored, err, row.state, c.TokenGeneration+row.renewals)
			}
			if _, revoked := provider.seen(); !slices.Equal(revoked, []string{"rotated_access_not_a_secret"}) {
				t.Errorf("revoked %q at GitHub, want the late token that the link does not hold", revoked)
			}
		})
	}
}

func TestAnUnlinkDefeatsAHeldRefresh(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	connections, c := expiredConnection(t, database)
	provider := &heldProvider{arrived: make(chan struct{}, 1), release: make(chan struct{}), answer: rotatedPair}
	done := make(chan Connection, 1)
	go func() {
		next, _ := connections.Refresh(t.Context(), c, provider)
		done <- next
	}()
	<-provider.arrived
	ended, err := connections.Unlink(t.Context(), database.Pool, auth.Principal{Issuer: c.Issuer, Subject: c.Subject}, nil)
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

func TestARefreshWhoseWriteAnswerFailsSettlesBeforeAnyRevoke(t *testing.T) {
	t.Parallel()
	fault := commitfaulttest.New()
	const write = "token_generation = token_generation + 1"
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		fault.Configure(config)
		config.ConnConfig.Tracer = heldCallWatch{}
	})
	const rotated = "rotated_access_not_a_secret"
	connections := NewConnections(database.Pool, testSigningKey)
	principal := auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}
	var committed atomic.Bool
	fault.AfterCommit = func() { committed.Store(true) }
	refresh := func(t *testing.T, mode commitfaulttest.Mode) (Connection, Connection, *heldProvider, error) {
		t.Helper()
		refreshing, c := expiredConnection(t, database)
		provider := &heldProvider{answer: rotatedPair}
		committed.Store(false)
		fault.Arm(mode, write)
		next, err := refreshing.Refresh(poolguard.WithTransactionTracking(t.Context()), c, provider)
		return c, next, provider, err
	}
	stored := func(t *testing.T) (Connection, string, bool) {
		t.Helper()
		c, err := connections.Account(t.Context(), principal)
		if err != nil {
			t.Fatal(err)
		}
		var claimed bool
		if err := database.Pool.QueryRow(t.Context(), `select refresh_claimant is not null from github_connections
			where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject).Scan(&claimed); err != nil {
			t.Fatal(err)
		}
		if c.State != Connected {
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
		if held.State != Connected || held.TokenGeneration != c.TokenGeneration+1 || token != rotated || claimed {
			t.Errorf("the database holds %+v opening to %q, claim held %t; want the rotated pair at token generation %d and no claim", held, token, claimed, c.TokenGeneration+1)
		}
		if _, revoked := provider.seen(); len(revoked) != 0 {
			t.Errorf("revoked %q at GitHub, want nothing: the connection holds the rotated access token", revoked)
		}
		if err != nil || next.State != Connected || next.TokenGeneration != c.TokenGeneration+1 {
			t.Errorf("the refresh answered %+v, %v; want the connection its write left and no error", next, err)
		}
	})

	t.Run("unsent", func(t *testing.T) {
		c, next, provider, err := refresh(t, commitfaulttest.Unsent)
		held, _, claimed := stored(t)
		if held.State != reconnectRequired || held.TokenGeneration != c.TokenGeneration || claimed {
			t.Errorf("the database holds %+v, claim held %t; want it reconnect_required at token generation %d and no claim", held, claimed, c.TokenGeneration)
		}
		if _, revoked := provider.seen(); !slices.Equal(revoked, []string{rotated}) {
			t.Errorf("revoked %q at GitHub, want the rotated access token, which no row holds", revoked)
		}
		if err == nil || next.State != reconnectRequired {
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
			if _, err := connections.Unlink(t.Context(), database.Pool, principal, nil); err != nil {
				t.Errorf("the unlink after the commit: %v", err)
			}
		}
		defer func() { fault.AfterCommit = func() { committed.Store(true) } }()
		c, next, provider, err := refresh(t, commitfaulttest.LostAnswer)
		if !committed.Load() {
			t.Fatalf("the fault met no commit of the refresh's write: %+v, %v", next, err)
		}
		held, _, _ := stored(t)
		if held.State != Unlinked || held.ConnectionGeneration != c.ConnectionGeneration+1 {
			t.Errorf("the database holds %+v, want the unlink's connection at generation %d", held, c.ConnectionGeneration+1)
		}
		var tokens bool
		if err := database.Pool.QueryRow(t.Context(), `select access_token is not null or refresh_token is not null from github_connections
			where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject).Scan(&tokens); err != nil || tokens {
			t.Errorf("the unlinked connection holds a token: %t, %v", tokens, err)
		}
		if err == nil || next.State != Unlinked || next.ConnectionGeneration != held.ConnectionGeneration {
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
			if _, err := EndAuthority(t.Context(), tx, AuthorityChange{GitHubUserID: 10}); err != nil {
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
		if held.State != reconnectRequired || claimed {
			t.Errorf("the database holds %+v, claim held %t; want the revocation's reconnect_required and no claim", held, claimed)
		}
		if _, revoked := provider.seen(); !slices.Equal(revoked, []string{rotated}) {
			t.Errorf("revoked %q at GitHub, want the rotated access token, which no row holds", revoked)
		}
		if err == nil || next.State != reconnectRequired {
			t.Errorf("the refresh answered %+v, %v; want the revoked connection and its error", next, err)
		}
	})

	t.Run("relink after commit", func(t *testing.T) {
		again := githuboauth.Tokens{AccessToken: "relinked_access_not_a_secret", RefreshToken: "relinked_refresh_not_a_secret"}
		fault.AfterCommit = func() {
			committed.Store(true)
			if err := connections.StartLink(t.Context(), "relinked", "alice@example.com", principal, linkLifetime); err != nil {
				t.Errorf("the relink's start: %v", err)
				return
			}
			claim, err := connections.ClaimLink(t.Context(), "relinked", "alice@example.com", principal, linkLifetime)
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
		if held.State != Connected || held.ConnectionGeneration != c.ConnectionGeneration+1 || token != again.AccessToken {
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
