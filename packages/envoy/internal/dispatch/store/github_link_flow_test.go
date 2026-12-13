package store

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/testwait"
)

// githubLinkLifetime is the link flow's pending bound the router passes, ten minutes.
const githubLinkLifetime = 10 * time.Minute

// A link flow is taken once, by its own person and principal, within its pending bound: another
// person, another principal, a second completion and a flow past its bound take nothing. The one
// completion writes the connection under generation 1 with both tokens sealed for the principal
// and the GitHub account, and a token answer with no expiry (oauth-nonexpiring) keeps none.
func TestGitHubLinkFlowIsTakenOnceByItsOwnPrincipalWithinItsBound(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	connections := NewGitHubConnections(database.Pool, testSigningKey)
	alice := auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}
	if err := connections.StartLink(t.Context(), "nonce-1", "alice@example.com", alice, githubLinkLifetime); err != nil {
		t.Fatal(err)
	}
	for name, taker := range map[string]struct {
		person    string
		principal auth.Principal
	}{
		"another person":              {"bob@example.com", alice},
		"the address's other subject": {"alice@example.com", auth.Principal{Issuer: alice.Issuer, Subject: "alice-2"}},
		"another issuer":              {"alice@example.com", auth.Principal{Issuer: "https://other.example", Subject: "alice"}},
	} {
		if _, err := connections.ClaimLink(t.Context(), "nonce-1", taker.person, taker.principal, githubLinkLifetime); !errors.Is(err, ErrGitHubLinkNotPending) {
			t.Errorf("%s took alice's flow: %v", name, err)
		}
	}
	claim, err := connections.ClaimLink(t.Context(), "nonce-1", "alice@example.com", alice, githubLinkLifetime)
	if err != nil || claim.ConnectionGeneration != 0 || claim.ClaimedAt.IsZero() {
		t.Fatalf("alice's own completion: %+v, %v", claim, err)
	}
	if _, err := connections.ClaimLink(t.Context(), "nonce-1", "alice@example.com", alice, githubLinkLifetime); !errors.Is(err, ErrGitHubLinkNotPending) {
		t.Errorf("a second completion of the flow: %v, want ErrGitHubLinkNotPending", err)
	}
	user := githuboauth.User{ID: 7100001, Login: "octo-alice"}
	if err := connections.CompleteLink(t.Context(), claim, user, githuboauth.Tokens{AccessToken: "throwaway_access_not_a_secret"}, nil); err != nil {
		t.Fatalf("the completion: %v", err)
	}
	linked, err := connections.Get(t.Context(), alice)
	if err != nil || linked.State != "connected" || linked.GitHubUserID != user.ID || linked.Login != user.Login ||
		linked.ConnectionGeneration != 1 || !linked.AccessExpiresAt.IsZero() || !linked.RefreshExpiresAt.IsZero() {
		t.Fatalf("the completion wrote %+v, %v", linked, err)
	}
	if token, err := connections.AccessToken(t.Context(), linked); err != nil || token != "throwaway_access_not_a_secret" {
		t.Errorf("the linked access token: %v", err)
	}
	var pending int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from github_pending_links`).Scan(&pending); err != nil || pending != 0 {
		t.Errorf("pending flows after the completion: %d, %v", pending, err)
	}

	if err := connections.StartLink(t.Context(), "nonce-2", "alice@example.com", alice, githubLinkLifetime); err != nil {
		t.Fatal(err)
	}
	githubAuthorityExec(t, database, `update github_pending_links set created_at = now() - interval '11 minutes' where nonce = 'nonce-2'`)
	if _, err := connections.ClaimLink(t.Context(), "nonce-2", "alice@example.com", alice, githubLinkLifetime); !errors.Is(err, ErrGitHubLinkNotPending) {
		t.Errorf("a flow past its ten minutes: %v, want ErrGitHubLinkNotPending", err)
	}
	// The next start drops the lapsed flow.
	if err := connections.StartLink(t.Context(), "nonce-3", "alice@example.com", alice, githubLinkLifetime); err != nil {
		t.Fatal(err)
	}
	var lapsed int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from github_pending_links where nonce = 'nonce-2'`).Scan(&lapsed); err != nil || lapsed != 0 {
		t.Errorf("the lapsed flow after the next start: %d, %v", lapsed, err)
	}
}

// A completion that took its flow before an unlink, or before its principal's connection
// generation moved, writes nothing: the unlink deleted its flow, or the generation it started from
// no longer stands. The connection stays as the unlink left it, and the expiring pair a completion
// that does stand writes keeps both lifetimes from the claim's time.
func TestGitHubLinkCompletionLosesToAnUnlinkOrAMovedGeneration(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	connections := NewGitHubConnections(database.Pool, testSigningKey)
	alice := auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}
	user := githuboauth.User{ID: 7100001, Login: "octo-alice"}
	tokens := githuboauth.Tokens{AccessToken: "throwaway_access_not_a_secret", RefreshToken: "throwaway_refresh_not_a_secret",
		AccessExpiresIn: 8 * time.Hour, RefreshExpiresIn: 184 * 24 * time.Hour}
	take := func(nonce string) GitHubLinkClaim {
		t.Helper()
		if err := connections.StartLink(t.Context(), nonce, "alice@example.com", alice, githubLinkLifetime); err != nil {
			t.Fatal(err)
		}
		claim, err := connections.ClaimLink(t.Context(), nonce, "alice@example.com", alice, githubLinkLifetime)
		if err != nil {
			t.Fatal(err)
		}
		return claim
	}

	// A never-linked principal's unlink moves no connection, and still ends the flow in flight.
	held := take("held")
	if ended, err := connections.Unlink(t.Context(), alice, nil); err != nil || ended.State != "unlinked" || ended.ConnectionGeneration != 0 {
		t.Fatalf("the unlink: %+v, %v", ended, err)
	}
	if err := connections.CompleteLink(t.Context(), held, user, tokens, nil); !errors.Is(err, ErrGitHubLinkEnded) {
		t.Fatalf("a completion after the unlink: %v, want ErrGitHubLinkEnded", err)
	}
	if after, err := connections.Get(t.Context(), alice); err != nil || after.State != "unlinked" {
		t.Fatalf("the connection after the defeated completion: %+v, %v", after, err)
	}

	first := take("first")
	if err := connections.CompleteLink(t.Context(), first, user, tokens, nil); err != nil {
		t.Fatal(err)
	}
	linked, err := connections.Get(t.Context(), alice)
	if err != nil {
		t.Fatal(err)
	}
	if !linked.AccessExpiresAt.Equal(first.ClaimedAt.Add(tokens.AccessExpiresIn)) || !linked.RefreshExpiresAt.Equal(first.ClaimedAt.Add(tokens.RefreshExpiresIn)) {
		t.Errorf("the expiries %v and %v, want 8 hours and 184 days after the claim at %v", linked.AccessExpiresAt, linked.RefreshExpiresAt, first.ClaimedAt)
	}
	// A relink flow started at generation 1, overtaken by an unlink that moves it to 2.
	relink := take("relink")
	if relink.ConnectionGeneration != 1 {
		t.Fatalf("the relink started from generation %d, want 1", relink.ConnectionGeneration)
	}
	githubAuthorityExec(t, database, `update github_connections set connection_generation = connection_generation + 1 where subject = 'alice'`)
	if err := connections.CompleteLink(t.Context(), relink, user, tokens, nil); !errors.Is(err, ErrGitHubLinkEnded) {
		t.Fatalf("a completion whose generation moved: %v, want ErrGitHubLinkEnded", err)
	}
	if after, err := connections.Get(t.Context(), alice); err != nil || after.ConnectionGeneration != 2 || after.TokenGeneration != linked.TokenGeneration {
		t.Fatalf("the connection after the defeated relink: %+v, %v", after, err)
	}
}

// A relink revokes at GitHub the access token of the connection it replaces, opened for the GitHub
// account it was sealed for, and never the pair it writes: a relink from one GitHub account to
// another revokes the first account's token, and a relink under that same other account then
// revokes the token it held.
func TestAGitHubRelinkRevokesTheTokenItReplacesUnderTheAccountItWasSealedFor(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	connections := NewGitHubConnections(database.Pool, testSigningKey)
	alice := auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}
	link := func(nonce string, user githuboauth.User, access string, provider GitHubProvider) {
		t.Helper()
		if err := connections.StartLink(t.Context(), nonce, "alice@example.com", alice, githubLinkLifetime); err != nil {
			t.Fatal(err)
		}
		claim, err := connections.ClaimLink(t.Context(), nonce, "alice@example.com", alice, githubLinkLifetime)
		if err != nil {
			t.Fatal(err)
		}
		tokens := githuboauth.Tokens{AccessToken: access, RefreshToken: access + "_refresh"}
		if err := connections.CompleteLink(t.Context(), claim, user, tokens, provider); err != nil {
			t.Fatalf("the link %s to %s: %v", nonce, user.Login, err)
		}
	}
	first := githuboauth.User{ID: 7100001, Login: "octo-alice"}
	other := githuboauth.User{ID: 7100002, Login: "octo-alice-work"}
	link("first", first, "first_access_not_a_secret", nil)
	provider := &heldProvider{}

	link("to-other", other, "second_access_not_a_secret", provider)
	if _, revoked := provider.seen(); !slices.Equal(revoked, []string{"first_access_not_a_secret"}) {
		t.Fatalf("the relink to another GitHub account revoked %q, want the first account's access token once", revoked)
	}

	link("again", other, "third_access_not_a_secret", provider)
	if _, revoked := provider.seen(); !slices.Equal(revoked, []string{"first_access_not_a_secret", "second_access_not_a_secret"}) {
		t.Errorf("the relink under the same GitHub account revoked %q, want the second access token next", revoked)
	}
}

// commitFault sits on the wire between a test pool and Postgres and acts on the first simple-query
// COMMIT its connections send once armed: the way a COMMIT's answer, or the COMMIT itself, is lost
// in the network. pgx sends a transaction's COMMIT as the simple query "commit".
type commitFault struct {
	mu    sync.Mutex
	mode  string
	armed bool
	// afterCommit runs once Postgres answered a forwarded COMMIT, before the client is told of the
	// lost answer: a write another connection makes after the commit.
	afterCommit func()
	held        chan *faultConn
}

// arm makes the next COMMIT meet mode: "lost-answer" forwards it, waits for Postgres's answer and
// drops it; "unsent" drops it and the connection, so Postgres ends the transaction unanswered;
// "held" keeps it from Postgres, tells the client the connection broke, and hands the connection
// to held, whose release sends it.
func (f *commitFault) arm(mode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode, f.armed = mode, true
}

func (f *commitFault) take() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.armed {
		return ""
	}
	f.armed = false
	return f.mode
}

func (f *commitFault) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return &faultConn{Conn: conn, fault: f}, nil
}

type faultConn struct {
	net.Conn
	fault   *commitFault
	started bool
	broken  bool
	keep    bool
	pending []byte
}

// isCommit is whether p, whole frontend messages, holds the simple query COMMIT.
func isCommit(p []byte) bool {
	for len(p) >= 5 {
		size := int(binary.BigEndian.Uint32(p[1:5]))
		if size < 4 || len(p) < 1+size {
			return false
		}
		if p[0] == 'Q' && strings.EqualFold(strings.TrimRight(string(p[5:1+size]), "\x00; "), "commit") {
			return true
		}
		p = p[1+size:]
	}
	return false
}

// readUntilReady reads Postgres's answers on conn up to its ReadyForQuery.
func readUntilReady(conn net.Conn) error {
	header := make([]byte, 5)
	for {
		if _, err := io.ReadFull(conn, header); err != nil {
			return err
		}
		body := make([]byte, int(binary.BigEndian.Uint32(header[1:5]))-4)
		if _, err := io.ReadFull(conn, body); err != nil {
			return err
		}
		if header[0] == 'Z' {
			return nil
		}
	}
}

func (c *faultConn) Write(p []byte) (int, error) {
	if c.broken {
		return 0, net.ErrClosed
	}
	if !c.started {
		c.started = true
		return c.Conn.Write(p)
	}
	if !isCommit(p) {
		return c.Conn.Write(p)
	}
	switch c.fault.take() {
	case "lost-answer":
		if _, err := c.Conn.Write(p); err != nil {
			return 0, err
		}
		if err := readUntilReady(c.Conn); err != nil {
			return 0, err
		}
		if c.fault.afterCommit != nil {
			c.fault.afterCommit()
		}
		c.broken = true
		_ = c.Conn.Close()
		return len(p), nil
	case "unsent":
		c.broken = true
		_ = c.Conn.Close()
		return len(p), nil
	case "held":
		c.broken, c.keep, c.pending = true, true, slices.Clone(p)
		c.fault.held <- c
		return len(p), nil
	}
	return c.Conn.Write(p)
}

func (c *faultConn) Read(p []byte) (int, error) {
	if c.broken {
		return 0, io.ErrUnexpectedEOF
	}
	return c.Conn.Read(p)
}

func (c *faultConn) Close() error {
	if c.keep {
		return nil
	}
	return c.Conn.Close()
}

// receive is the next value of ch, or t's failure naming what once the test's wait gives up.
func receive[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	value, ok := testwait.Received(t, ch)
	if !ok {
		t.Fatalf("gave up waiting for %s", what)
	}
	return value
}

// release sends the held COMMIT to Postgres, waits for its answer and closes the connection.
func (c *faultConn) release() error {
	defer c.Conn.Close()
	if _, err := c.Conn.Write(c.pending); err != nil {
		return err
	}
	return readUntilReady(c.Conn)
}

// A completion whose COMMIT answered an error answers what the database committed, and only once
// the completion's transaction has ended: an answer lost after Postgres committed links (nil),
// with the connection holding the new token, which nothing revokes; a COMMIT Postgres never got
// links nothing and answers the error, the new token being the caller's to revoke; a COMMIT held
// while the completion reads its outcome is waited for, and links; an unlink or a relink that lands
// after the commit wins and the completion answers the error; and where the outcome cannot be read
// before the completion's deadline, it answers ErrGitHubLinkOutcomeUnknown, under which the caller
// keeps the token the connection may hold. Every COMMIT is the first link of a principal, an
// insert, so no row a nonlocking read could see stands before it commits.
func TestAGitHubLinkCompletionWhoseCommitAnswerFailsSettlesBeforeAnyRevoke(t *testing.T) {
	t.Parallel()
	fault := &commitFault{held: make(chan *faultConn, 1)}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.DialFunc = fault.dial })
	connections := NewGitHubConnections(database.Pool, testSigningKey)
	user := githuboauth.User{ID: 7100001, Login: "octo-alice"}
	// claimed is subject's link flow, taken, with the tokens its completion writes.
	claimed := func(t *testing.T, subject string) (GitHubLinkClaim, githuboauth.Tokens) {
		t.Helper()
		principal := auth.Principal{Issuer: "https://issuer.example", Subject: subject}
		if err := connections.StartLink(t.Context(), subject, subject+"@example.com", principal, githubLinkLifetime); err != nil {
			t.Fatal(err)
		}
		claim, err := connections.ClaimLink(t.Context(), subject, subject+"@example.com", principal, githubLinkLifetime)
		if err != nil {
			t.Fatal(err)
		}
		return claim, githuboauth.Tokens{AccessToken: subject + "_access_not_a_secret", RefreshToken: subject + "_refresh_not_a_secret"}
	}
	complete := func(t *testing.T, subject, mode string, ctx context.Context) (auth.Principal, githuboauth.Tokens, error) {
		t.Helper()
		claim, tokens := claimed(t, subject)
		fault.arm(mode)
		return claim.Principal, tokens, connections.CompleteLink(ctx, claim, user, tokens, nil)
	}
	holding := func(t *testing.T, principal auth.Principal) string {
		t.Helper()
		c, err := connections.Get(t.Context(), principal)
		if err != nil {
			t.Fatal(err)
		}
		if c.State != "connected" {
			return c.State
		}
		token, err := connections.AccessToken(t.Context(), c)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}

	t.Run("lost answer", func(t *testing.T) {
		principal, tokens, err := complete(t, "lost", "lost-answer", t.Context())
		if err != nil {
			t.Fatalf("a completion whose COMMIT answer was lost after Postgres committed: %v, want nil", err)
		}
		if held := holding(t, principal); held != tokens.AccessToken {
			t.Fatalf("the connection holds %q, want the completion's access token", held)
		}
		var pending int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from github_pending_links where nonce = 'lost'`).Scan(&pending); err != nil || pending != 0 {
			t.Fatalf("the committed completion's pending row: %d left, %v", pending, err)
		}
	})

	t.Run("unsent", func(t *testing.T) {
		principal, _, err := complete(t, "unsent", "unsent", t.Context())
		if err == nil || errors.Is(err, ErrGitHubLinkOutcomeUnknown) {
			t.Fatalf("a completion whose COMMIT never reached Postgres: %v, want its commit error", err)
		}
		if held := holding(t, principal); held != "unlinked" {
			t.Fatalf("the connection after an uncommitted completion: %q, want unlinked", held)
		}
	})

	t.Run("held", func(t *testing.T) {
		claim, tokens := claimed(t, "held")
		principal := claim.Principal
		answered := make(chan error, 1)
		fault.arm("held")
		go func() { answered <- connections.CompleteLink(t.Context(), claim, user, tokens, nil) }()
		held := receive(t, "the completion's held COMMIT", fault.held)
		// A read that does not wait on the fence answers at once, before the COMMIT it reads the
		// outcome of: the select below then names that answer.
		testwait.Eventually(t, "the completion's outcome read to wait on the transaction it settles, or the completion to answer", func() bool {
			var waiting int
			err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity
				where datname = current_database() and wait_event_type = 'Lock' and query like '%github_pending_links%for update%'`).Scan(&waiting)
			return len(answered) != 0 || err == nil && waiting == 1
		})
		select {
		case err := <-answered:
			_ = held.release()
			t.Fatalf("the completion answered %v while its COMMIT was held", err)
		default:
		}
		if err := held.release(); err != nil {
			t.Fatal(err)
		}
		if err := receive(t, "the held completion's answer", answered); err != nil {
			t.Fatalf("the held completion: %v, want nil once its COMMIT committed", err)
		}
		if got := holding(t, principal); got != tokens.AccessToken {
			t.Fatalf("the connection holds %q, want the held completion's access token", got)
		}
	})

	t.Run("unlink after commit", func(t *testing.T) {
		provider := &heldProvider{}
		principal := auth.Principal{Issuer: "https://issuer.example", Subject: "unlinked"}
		fault.afterCommit = func() {
			if _, err := connections.Unlink(t.Context(), principal, provider); err != nil {
				t.Errorf("the unlink after the commit: %v", err)
			}
		}
		defer func() { fault.afterCommit = nil }()
		_, tokens, err := complete(t, "unlinked", "lost-answer", t.Context())
		if err == nil || errors.Is(err, ErrGitHubLinkOutcomeUnknown) {
			t.Fatalf("a completion an unlink overtook after its commit: %v, want its commit error", err)
		}
		if held := holding(t, principal); held != "unlinked" {
			t.Fatalf("the connection after the unlink: %q, want unlinked", held)
		}
		if _, revoked := provider.seen(); !slices.Equal(revoked, []string{tokens.AccessToken}) {
			t.Errorf("the unlink revoked %q, want the completion's access token", revoked)
		}
	})

	t.Run("relink after commit", func(t *testing.T) {
		provider := &heldProvider{}
		principal := auth.Principal{Issuer: "https://issuer.example", Subject: "relinked"}
		again := githuboauth.Tokens{AccessToken: "relinked_again_access_not_a_secret", RefreshToken: "relinked_again_refresh_not_a_secret"}
		fault.afterCommit = func() {
			if err := connections.StartLink(t.Context(), "relinked-again", "relinked@example.com", principal, githubLinkLifetime); err != nil {
				t.Errorf("the relink's start: %v", err)
				return
			}
			claim, err := connections.ClaimLink(t.Context(), "relinked-again", "relinked@example.com", principal, githubLinkLifetime)
			if err != nil {
				t.Errorf("the relink's claim: %v", err)
				return
			}
			if err := connections.CompleteLink(t.Context(), claim, user, again, provider); err != nil {
				t.Errorf("the relink after the commit: %v", err)
			}
		}
		defer func() { fault.afterCommit = nil }()
		_, tokens, err := complete(t, "relinked", "lost-answer", t.Context())
		if err == nil || errors.Is(err, ErrGitHubLinkOutcomeUnknown) {
			t.Fatalf("a completion a relink overtook after its commit: %v, want its commit error", err)
		}
		if held := holding(t, principal); held != again.AccessToken {
			t.Fatalf("the connection after the relink holds %q, want the relink's access token", held)
		}
		if _, revoked := provider.seen(); !slices.Equal(revoked, []string{tokens.AccessToken}) {
			t.Errorf("the relink revoked %q, want the completion's access token it replaced", revoked)
		}
	})

	t.Run("unknown", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		claim, tokens := claimed(t, "unknown")
		principal := claim.Principal
		answered := make(chan error, 1)
		fault.arm("held")
		go func() { answered <- connections.CompleteLink(ctx, claim, user, tokens, nil) }()
		held := receive(t, "the completion's held COMMIT", fault.held)
		if err := receive(t, "the completion's answer past its deadline", answered); !errors.Is(err, ErrGitHubLinkOutcomeUnknown) {
			t.Fatalf("a completion whose outcome no read settled before its deadline: %v, want ErrGitHubLinkOutcomeUnknown", err)
		}
		if err := held.release(); err != nil {
			t.Fatal(err)
		}
		if got := holding(t, principal); got != tokens.AccessToken {
			t.Fatalf("the connection holds %q, want the access token the caller was told to keep", got)
		}
	})
}
