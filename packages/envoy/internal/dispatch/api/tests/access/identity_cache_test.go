//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var cacheSigningKey = auth.SingleSigningKey("identity-cache-signing-key")

var identityStatements = []struct {
	name    string
	pattern *regexp.Regexp
}{
	{"CurrentSessionGeneration", regexp.MustCompile(`(?is)^\s*select\s+generation\s+from\s+user_sessions\s+where\s+login\b`)},
	{"PgPeopleStore.Membership", regexp.MustCompile(`(?is)^\s*select\s+refresh_token\s*,\s*clock_timestamp\(\)\s*-\s*confirmed_at\b.*\bfrom\s+people\b`)},
	{"PgPeopleStore.Record", regexp.MustCompile(`(?is)^\s*with\s+stale\s+as\s*\(\s*update\s+people\s+set\s+last_request_at\s*=\s*now\(\)\s+where\s+email\s*=\s*\$1\s+and\s+.*?\s+returning\s+1\s*\)\s*` +
		`insert\s+into\s+people\s*\(\s*email\s*,\s*last_request_at\s*\)\s+select\s+\$1\s*,\s*now\(\)\s+where\s+not\s+exists\s*\(\s*select\s+1\s+from\s+stale\s*\)\s+on\s+conflict\s*\(\s*email\s*\)\s+do\s+nothing\s*$`)},
	{"the personal token's lookup", regexp.MustCompile(`(?is)\bfrom\s+agent_(read_)?tokens\s+where\s+token_hash\b`)},
}

var tokenUse = regexp.MustCompile(`(?is)^\s*update\s+agent_(read_)?tokens\s+set\s+last_used_at\b`)

type counted struct {
	statements map[string]int
	use        int
}

func (c counted) total() int {
	sum := 0
	for _, n := range c.statements {
		sum += n
	}
	return sum
}

// String names each identity statement that ran, with how many times, and the use writes.
func (c counted) String() string {
	parts := []string{}
	for _, statement := range identityStatements {
		if n := c.statements[statement.name]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s ×%d", statement.name, n))
		}
	}
	if c.use > 0 {
		parts = append(parts, fmt.Sprintf("the personal token's use ×%d", c.use))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

type statementCounter struct {
	sent *storetest.SentStatements
	from int
}

func (c *statementCounter) take(t *testing.T) counted {
	t.Helper()
	if blind := c.sent.Blind(); len(blind) > 0 {
		t.Fatalf("the statement recorder could not read what the server sent: %v", blind)
	}
	statements := c.sent.Statements()
	got := counted{statements: map[string]int{}}
	for _, statement := range statements[c.from:] {
		for _, identityStatement := range identityStatements {
			if identityStatement.pattern.MatchString(statement.SQL) {
				got.statements[identityStatement.name]++
			}
		}
		if tokenUse.MatchString(statement.SQL) {
			got.use++
		}
	}
	c.from = len(statements)
	return got
}

func TestIdentityStatementCounterDistinguishesRecordFromOtherPeopleWrites(t *testing.T) {
	t.Parallel()
	process := newAPIProcess(t, false, storetest.Open(t), func(p *cacheProcess) identity.Identity {
		return identity.HeaderIdentity{People: p.people, Cache: p.cache}
	})
	const login = "statement-counter@example.test"
	ctx := t.Context()
	process.counter.take(t)
	if err := process.people.SignIn(ctx, login, "refresh-token", ""); err != nil {
		t.Fatal(err)
	}
	if err := process.people.RecordRequest(ctx, login); err != nil {
		t.Fatal(err)
	}
	if got := process.counter.take(t); got.total() != 0 {
		t.Fatalf("SignIn and RecordRequest ran %s, want no identity statements", got)
	}
	if err := process.people.Record(ctx, login); err != nil {
		t.Fatal(err)
	}
	if got := process.counter.take(t); got.total() != 1 || got.statements["PgPeopleStore.Record"] != 1 {
		t.Fatalf("Record ran %s, want PgPeopleStore.Record ×1", got)
	}
}

type cacheProcess struct {
	raw      *store.Store
	counter  *statementCounter
	people   *peoplestore.PgPeopleStore
	sessions *peoplestore.PgSessionStore
	cache    *identity.Cache
	clock    *clocktest.Fake
	handler  http.Handler
}

func newCacheStores(t *testing.T, off bool, raw *store.Store) (*cacheProcess, *store.Store) {
	t.Helper()
	sent := &storetest.SentStatements{}
	recorded := storetest.SentStore(t, raw, sent)
	process := &cacheProcess{
		raw:      raw,
		counter:  &statementCounter{sent: sent},
		people:   peoplestore.NewPgPeopleStore(recorded.Pool, cacheSigningKey, nil),
		sessions: peoplestore.NewPgSessionStore(recorded.Pool),
		clock:    clocktest.New(time.Now()),
	}
	if !off {
		process.cache = identity.NewCache(process.clock)
	}
	return process, recorded
}

func standingDatabaseClock(t *testing.T, database *store.Store, at time.Time) *store.Store {
	t.Helper()
	at = at.UTC().Truncate(time.Microsecond)
	const schema = "standing_clock"
	if _, err := database.Pool.Exec(t.Context(), fmt.Sprintf(`
		create schema %[1]s;
		create function %[1]s.now() returns timestamptz language sql stable as $$ select '%[2]s'::timestamptz $$;
	`, schema, at.Format(time.RFC3339Nano))); err != nil {
		t.Fatalf("stand the database's clock still: %v", err)
	}
	standing := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = schema + ", public, pg_catalog"
	})
	var now time.Time
	if err := standing.Pool.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil || !now.Equal(at) {
		t.Fatalf("the standing clock reads %s (%v), want %s", now, err, at)
	}
	return standing
}

func documentsFor(t *testing.T, database *store.Store, broker *events.Broker, person identity.Identity) *docs.Service {
	t.Helper()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: person, Settle: time.Hour})
	testcleanup.Add(t, func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	return documents
}

func newAPIProcess(t *testing.T, off bool, raw *store.Store, person func(*cacheProcess) identity.Identity) *cacheProcess {
	t.Helper()
	process, recorded := newCacheStores(t, off, raw)
	broker := events.NewBroker()
	caller := person(process)
	deps, err := api.NewDeps(api.DepsInput{
		Store: recorded, Identity: caller, IdentityCache: process.cache, IdentityCacheOff: off,
		Docs: documentsFor(t, recorded, broker, caller), Events: broker,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, api.Register(mux, t.Context(), deps).Wait)
	process.handler = mux
	return process
}

func (p *cacheProcess) serve(request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	p.handler.ServeHTTP(response, request)
	return response
}

func (p *cacheProcess) mintToken(t *testing.T, asPerson func(*http.Request) *http.Request, name string, scopes []string) (id, secret string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"name": name, "scopes": scopes})
	if err != nil {
		t.Fatal(err)
	}
	request := asPerson(httptest.NewRequest(http.MethodPost, "http://dispatch.test/api/v1/me/agent-tokens", strings.NewReader(string(body))))
	request.Header.Set("Content-Type", "application/json")
	response := p.serve(request)
	if response.Code != http.StatusCreated {
		t.Fatalf("mint the %q token: status=%d body=%s", name, response.Code, response.Body.String())
	}
	var minted struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &minted); err != nil {
		t.Fatalf("read the minted token: %v", err)
	}
	return minted.ID, minted.Token
}

func bearer(token string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/api/v1/whoami", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	return request
}

func withCookie(cookie *http.Cookie) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/api/v1/whoami", nil)
	request.AddCookie(cookie)
	return request
}

const headerPerson = "header.person@d.example"

func asHeaderPerson(request *http.Request) *http.Request {
	request.Header.Set(identity.UserHeader, headerPerson)
	return request
}

type refusedRefresh struct{ t *testing.T }

func (r refusedRefresh) Refresh(context.Context, string) (oidc.Session, error) {
	r.t.Errorf("a membership confirmed at the row's sign-in was refreshed")
	return oidc.Session{}, oidc.ErrGrantRefused
}

type cacheRow struct {
	name    string
	build   func(t *testing.T, off bool) (*cacheProcess, func() *http.Request)
	reads   []string
	use     bool
	expires bool
}

func cacheRows() []cacheRow {
	const cookiePerson = "cookie.person@d.example"
	tokenRow := func(scopes []string) func(t *testing.T, off bool) (*cacheProcess, func() *http.Request) {
		return func(t *testing.T, off bool) (*cacheProcess, func() *http.Request) {
			process := newAPIProcess(t, off, storetest.Open(t), func(p *cacheProcess) identity.Identity {
				return identity.HeaderIdentity{People: p.people, Cache: p.cache}
			})
			_, secret := process.mintToken(t, asHeaderPerson, "the cache's token", scopes)
			return process, func() *http.Request { return bearer(secret) }
		}
	}
	return []cacheRow{
		{
			name: "a sign-in cookie",
			build: func(t *testing.T, off bool) (*cacheProcess, func() *http.Request) {
				process := newAPIProcess(t, off, storetest.Open(t), func(p *cacheProcess) identity.Identity {
					return identity.CookieIdentity{SigningKey: cacheSigningKey, Sessions: p.sessions, Cache: p.cache, Membership: &identity.Membership{
						People: p.people, SignIn: refusedRefresh{t}, Rule: identity.GroupRule{Group: "dispatch-members"}, Cache: p.cache,
					}}
				})
				ctx := t.Context()
				if err := process.people.SignIn(ctx, cookiePerson, "refresh-token", ""); err != nil {
					t.Fatalf("record the sign-in: %v", err)
				}
				generation, err := process.sessions.EnsureSession(ctx, cookiePerson)
				if err != nil {
					t.Fatalf("establish the session: %v", err)
				}
				cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(cookiePerson, generation, cacheSigningKey, false))
				if err != nil {
					t.Fatalf("parse the session cookie: %v", err)
				}
				return process, func() *http.Request { return withCookie(cookie) }
			},
			reads: []string{"CurrentSessionGeneration", "PgPeopleStore.Membership"},
		},
		{name: "a personal token that writes", build: tokenRow([]string{model.ScopePerson}), reads: []string{"the personal token's lookup"}, use: true, expires: true},
		{name: "a read-only personal token", build: tokenRow([]string{model.ScopeRead, model.ScopePerson}), reads: []string{"the personal token's lookup"}, use: true, expires: true},
		{
			name: "header identity",
			build: func(t *testing.T, off bool) (*cacheProcess, func() *http.Request) {
				process := newAPIProcess(t, off, storetest.Open(t), func(p *cacheProcess) identity.Identity {
					return identity.HeaderIdentity{People: p.people, Cache: p.cache}
				})
				return process, func() *http.Request {
					return asHeaderPerson(httptest.NewRequest(http.MethodGet, "http://dispatch.test/api/v1/whoami", nil))
				}
			},
			reads: []string{"PgPeopleStore.Record"},
		},
		{
			name: "Identity-Aware Proxy's identity",
			build: func(t *testing.T, off bool) (*cacheProcess, func() *http.Request) {
				const audience = "/projects/123456789012/global/backendServices/9876543210"
				keys := oidctest.New(t)
				signing := oidctest.NewES256Key(t, "iap-key")
				keys.Publish(signing)
				judged := clocktest.New(time.Now())
				process := newAPIProcess(t, off, storetest.Open(t), func(p *cacheProcess) identity.Identity {
					return identity.IAPIdentity{
						Verifier: oidc.NewIAPVerifierOn(audience, oidc.NewKeysAt(keys.URL()+"/keys"), judged),
						Rule:     identity.DomainRule{Domain: "example.com"},
						People:   p.people,
						Cache:    p.cache,
					}
				})
				assertion := keys.Mint(t, signing, map[string]any{
					"iss": oidc.IAPIssuer, "aud": audience, "sub": "accounts.google.com:118000000000000000001",
					"email": "a.person@example.com", "hd": "example.com",
					"iat": judged.Now().Add(-time.Minute).Unix(), "exp": judged.Now().Add(10 * time.Minute).Unix(),
				})
				return process, func() *http.Request {
					request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/api/v1/whoami", nil)
					request.Header.Set(identity.IAPAssertionHeader, assertion)
					return request
				}
			},
			reads: []string{"PgPeopleStore.Record"},
		},
	}
}

func (row cacheRow) oneRead() counted {
	once := counted{statements: map[string]int{}}
	for _, name := range row.reads {
		once.statements[name] = 1
	}
	if row.use {
		once.use = 1
	}
	return once
}

func identityCacheOff(t *testing.T) bool {
	t.Helper()
	off := os.Getenv("DISPATCH_IDENTITY_CACHE_TEST") == "off"
	if off {
		t.Log("DISPATCH_IDENTITY_CACHE_TEST=off: every process runs with no identity cache, so every row fails")
	}
	return off
}

// Within an entry's 5 seconds, repeated requests and socket checks on one credential run no
// identity statement: for each credential the cache keeps (cacheRows), 100 requests inside 5
// seconds on the cache's clock, which moves just short of 5 seconds across them, run its
// identity statements once, at the first request, and none after it; a token's use is written
// once. Every answer to a token names the expiry the first did (Dispatch-Token-Expires), so a kept
// answer is the same credential as a read one. Once the clock is at 5 seconds from the first read,
// the next request reads once again, and writes no use, which was written under a minute ago. The
// statements are read off the process's connections (storetest.SentStore), by their text.
//
// Its negative control is DISPATCH_IDENTITY_CACHE_TEST=off in the test's environment
// (identityCacheOff): every process is then built with api.DepsInput.IdentityCacheOff and
// identities with no cache, each request reads its credential again, and each row fails naming
// the statements its later requests ran.
func TestRepeatedRequestsOnOneCredentialRunNoIdentityStatement(t *testing.T) {
	t.Parallel()
	off := identityCacheOff(t)
	const requests = 100
	for _, row := range cacheRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			process, present := row.build(t, off)
			process.counter.take(t)
			want := row.oneRead()
			start := process.clock.Now()
			step := (identity.IdentityCacheTTL - time.Millisecond) / requests
			var expiry string
			later := counted{statements: map[string]int{}}
			for n := range requests {
				response := process.serve(present())
				if response.Code != http.StatusOK {
					t.Fatalf("request %d: status=%d body=%s, want 200", n+1, response.Code, response.Body.String())
				}
				switch got := response.Header().Get("Dispatch-Token-Expires"); {
				case n == 0:
					if row.expires && got == "" {
						t.Errorf("request 1 carried no Dispatch-Token-Expires header")
					}
					expiry = got
				case got != expiry:
					t.Errorf("request %d named the token's expiry %q, want %q as the first did", n+1, got, expiry)
				}
				got := process.counter.take(t)
				if n == 0 {
					if got.String() != want.String() {
						t.Errorf("the first request ran %s, want %s", got, want)
					}
				} else {
					for name, ran := range got.statements {
						later.statements[name] += ran
					}
					later.use += got.use
				}
				process.clock.Advance(step)
			}
			if later.total() > 0 || later.use > 0 {
				t.Errorf("requests 2 to %d, inside %s of the first, ran %s, want no identity statement and no use written",
					requests, identity.IdentityCacheTTL, later)
			}
			process.clock.Set(start.Add(identity.IdentityCacheTTL))
			if response := process.serve(present()); response.Code != http.StatusOK {
				t.Fatalf("the request %s after the first: status=%d body=%s, want 200", identity.IdentityCacheTTL, response.Code, response.Body.String())
			}
			again := counted{statements: want.statements}
			if got := process.counter.take(t); got.String() != again.String() {
				t.Errorf("the request %s after the first ran %s, want one read again, %s, and no use written within the minute", identity.IdentityCacheTTL, got, again)
			}
		})
	}
}

// Concurrent misses on one credential share one read: for each credential the cache keeps
// (cacheRows), twenty first requests on a fresh process, released together once each stands at a
// barrier, run its identity statements once between them and write a token's use once. Each is
// answered 200, and for a token each names the one expiry (Dispatch-Token-Expires).
//
// Its negative control is TestRepeatedRequestsOnOneCredentialRunNoIdentityStatement's
// (identityCacheOff): each request then reads its credential on its own, as it does on a cache
// whose concurrent misses are not joined, and each row fails naming the reads the twenty ran.
func TestConcurrentFirstRequestsOnOneCredentialShareOneRead(t *testing.T) {
	t.Parallel()
	off := identityCacheOff(t)
	const requests = 20
	for _, row := range cacheRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			process, present := row.build(t, off)
			process.counter.take(t)
			presented := make([]*http.Request, requests)
			for n := range presented {
				presented[n] = present()
			}
			var standing sync.WaitGroup
			standing.Add(requests)
			barrier := make(chan struct{})
			answers := make(chan *httptest.ResponseRecorder, requests)
			for _, request := range presented {
				go func() {
					standing.Done()
					<-barrier
					answers <- process.serve(request)
				}()
			}
			testwait.Returns(t, "the twenty requests to stand at the barrier", standing.Wait)
			close(barrier)
			expiries := make([]string, 0, requests)
			for n := range requests {
				response := testwait.Receive(t, fmt.Sprintf("answer %d of the twenty", n+1), answers)
				if response.Code != http.StatusOK {
					t.Errorf("a concurrent first request: status=%d body=%s, want 200", response.Code, response.Body.String())
				}
				expiries = append(expiries, response.Header().Get("Dispatch-Token-Expires"))
			}
			if named := slices.Compact(slices.Sorted(slices.Values(expiries))); len(named) != 1 || (named[0] != "") != row.expires {
				t.Errorf("the twenty answers named the token's expiry as %q, want each to name the same one for a token and none otherwise", named)
			}
			if got, want := process.counter.take(t), row.oneRead(); got.String() != want.String() {
				t.Errorf("twenty concurrent first requests ran %s, want %s: one read between them", got, want)
			}
		})
	}
}

// Each process writes a personal token's use at most once a minute, across the entries a busy
// token's requests refill: a token whose use SQL dates 59 seconds back is read three times, each
// read past the entry of the one before on the cache's clock, and none of the three writes its
// use, since the database finds a minute not yet passed at each; one whose use is dated 61
// seconds back has its use written by the first read alone, and the two refills after it, each a
// read of last_used_at again, write none. Requests inside an entry write nothing either. The
// database's clock stands still (standingDatabaseClock), so the second short of the minute stays
// short of it however long the runner takes.
func TestATokensUseIsWrittenAtMostOnceAMinuteAcrossRefills(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		ago    time.Duration
		writes []int
	}{
		{"its use 59 seconds ago", 59 * time.Second, []int{0, 0, 0}},
		{"its use 61 seconds ago", 61 * time.Second, []int{1, 0, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			process := newAPIProcess(t, false, standingDatabaseClock(t, storetest.Open(t), time.Now()), func(p *cacheProcess) identity.Identity {
				return identity.HeaderIdentity{People: p.people, Cache: p.cache}
			})
			id, secret := process.mintToken(t, asHeaderPerson, "a busy agent's token", []string{model.ScopePerson})
			var dated time.Time
			if err := process.raw.Pool.QueryRow(t.Context(), `
				update agent_tokens set last_used_at = now() - make_interval(secs => $2) where id = $1 returning last_used_at
			`, id, row.ago.Seconds()).Scan(&dated); err != nil {
				t.Fatalf("date the token's use %s back: %v", row.ago, err)
			}
			process.counter.take(t)
			for read, want := range row.writes {
				for range 3 {
					if response := process.serve(bearer(secret)); response.Code != http.StatusOK {
						t.Fatalf("read %d: status=%d body=%s, want 200", read+1, response.Code, response.Body.String())
					}
				}
				got := process.counter.take(t)
				if got.statements["the personal token's lookup"] != 1 || got.use != want {
					t.Errorf("read %d of the token, three requests inside one entry: ran %s, want the lookup once and the use written %d times", read+1, got, want)
				}
				process.clock.Advance(identity.IdentityCacheTTL)
			}
			var lastUsed time.Time
			if err := process.raw.Pool.QueryRow(t.Context(), `select last_used_at from agent_tokens where id = $1`, id).Scan(&lastUsed); err != nil {
				t.Fatalf("read the token's last use: %v", err)
			}
			if written := lastUsed.After(dated); written != (row.writes[0] == 1) {
				t.Errorf("the token's last use moved from %s to %s, want it moved %t", dated.Format(time.RFC3339Nano), lastUsed.Format(time.RFC3339Nano), row.writes[0] == 1)
			}
		})
	}
}

type revocationProcess struct {
	*cacheProcess
	issuer     *oidctest.Issuer
	membership *identity.Membership
}

const revokedPerson = "a.person@example.com"

func newRevocationProcess(t *testing.T) *revocationProcess {
	t.Helper()
	process, recorded := newCacheStores(t, false, storetest.Open(t))
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), "dispatch-client", "client-secret", "http://dispatch.test/auth/callback")
	flow := oidc.NewCodeFlow(issuer.URL(), "dispatch-client", "client-secret", "example.com", oidc.WithWaitArm(testwait.BoundArm(t)))
	rule := identity.DomainRule{Domain: "example.com"}
	membership := &identity.Membership{
		People: process.people, SignIn: flow, Rule: rule, Cache: process.cache,
		Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real()),
	}
	person := identity.CookieIdentity{SigningKey: cacheSigningKey, Sessions: process.sessions, Cache: process.cache, Membership: membership}
	broker := events.NewBroker()
	appCtx, err := routes.BuildAppContext(routes.AppContextOptions{
		SigningKey: cacheSigningKey, People: process.people, Sessions: process.sessions, Identity: person, IdentityCache: process.cache,
		SignIn: flow, SignInRule: rule, Store: recorded, Docs: documentsFor(t, recorded, broker, person), Events: broker,
		InsecureCookie: true, Lifetime: t.Context(),
	})
	if err != nil {
		t.Fatalf("build the router: %v", err)
	}
	handler, background := routes.New(appCtx, app.MountAPI, roles.All)
	testcleanup.Add(t, background.Wait)
	process.handler = handler
	return &revocationProcess{cacheProcess: process, issuer: issuer, membership: membership}
}

func (p *revocationProcess) signIn(t *testing.T, subject string) *http.Cookie {
	t.Helper()
	p.issuer.SignInAs(map[string]any{"sub": subject, "email": revokedPerson, "email_verified": true, "hd": "example.com"})
	started := p.serve(httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/start", nil))
	if started.Code != http.StatusFound {
		t.Fatalf("GET /auth/start: status=%d body=%s, want a redirect to the issuer", started.Code, started.Body.String())
	}
	code, state := p.issuer.Authorize(t, started.Header().Get("Location"))
	callback := httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(state), nil)
	for _, cookie := range started.Result().Cookies() {
		callback.AddCookie(cookie)
	}
	signedIn := p.serve(callback)
	for _, cookie := range signedIn.Result().Cookies() {
		if cookie.Name == "dsession" && cookie.Value != "" {
			return cookie
		}
	}
	t.Fatalf("the sign-in callback set no session cookie: status=%d body=%s", signedIn.Code, signedIn.Body.String())
	return nil
}

func write(cookie *http.Cookie, method, target string, body any) *http.Request {
	var payload string
	if body != nil {
		encoded, _ := json.Marshal(body)
		payload = string(encoded)
	}
	request := httptest.NewRequest(method, "http://dispatch.test"+target, strings.NewReader(payload))
	request.Header.Set("Origin", "http://dispatch.test")
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(cookie)
	return request
}

func (p *revocationProcess) keptOnce(t *testing.T, request func() *http.Request) {
	t.Helper()
	if response := p.serve(request()); response.Code != http.StatusOK {
		t.Fatalf("the credential before its end: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	p.counter.take(t)
	if response := p.serve(request()); response.Code != http.StatusOK {
		t.Fatalf("the credential's second request before its end: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	if got := p.counter.take(t); got.total() != 0 {
		t.Fatalf("the credential's second request ran %s, want none: the process keeps no entry for it, so the row proves no drop", got)
	}
}

func refused(t *testing.T, what string, response *httptest.ResponseRecorder, code string) {
	t.Helper()
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	if response.Code != http.StatusUnauthorized || refusal.Code != code {
		t.Errorf("%s: status=%d body=%s, want 401 %s", what, response.Code, response.Body.String(), code)
	}
}

// The process that writes a revocation drops its own kept answer for that credential at once. This
// is the state table of the drops: one row for each writer that ends a credential on the
// census (credentialWriters in internal/dispatch/identity, endsACredential), run on one process
// through the routes a person and the sign-in issuer reach. In each row the credential resolves,
// and a second request runs no identity statement, so the process holds an entry for it on a
// clock that never moves; the writer then runs on the same process; and the next request on the
// credential is refused, or acts under the scopes the write left, which only the writer's drop of
// that entry allows.
//
//   - A sign-out (POST /auth/logout: PgSessionStore.RevokeSessions, PgPeopleStore.End).
//   - A sign-in that Membership ends (Membership.end: PgPeopleStore.EndJudged). Another process
//     signed the person out and in again, and their new sign-in's confirmation has lapsed; the new
//     cookie, of a newer generation than the old cookie's entry, reads through, and the issuer
//     refuses its refresh, which ends the sign-in. The old cookie is then refused here, where its
//     entry would otherwise have served it.
//   - A sign-in under another Google account (GET /auth/callback: PgPeopleStore.signIn),
//     which ends every session of the address.
//   - A retirement of a refresh token an earlier release stored in plain text
//     (PgPeopleStore.RetirePlainRefreshTokens: PgPeopleStore.retire), as the leased boot repair
//     runs it on a process that serves, beside a confirmation of that release within the hour.
//   - The same retirement while a refresh of the cookie's lapsed confirmation is held after its
//     write (PeopleStore.ConfirmJudged) and before it returns. This row keeps no entry: the request
//     after the retirement reads through, finds the refresh token gone, and is refused, rather
//     than joining the held refresh and taking the answer from before the retirement
//     (Membership.Confirm). The row lets the refresh return once that request is answered or
//     waits on it (waitsOnARefresh).
//   - The same retirement and held refresh, for an address that also holds a passkey account whose
//     confirmation has lapsed. The request after the retirement finds no refresh token, so it rechecks
//     the passkey's invitation, which no longer stands, rather than joining the held Google refresh
//     of the same address.
//   - A revoke of a personal token that writes, and of a read-only one (DELETE
//     /api/v1/me/agent-tokens/{id}: revokeAgentTokenOf), each then 401 TOKEN_REVOKED. The path
//     spells the id in upper case, which the route and Postgres read as the token's id, and the
//     drop still finds the entry the lower-case id::text keyed.
//   - A change of a token's scopes (PATCH /api/v1/me/agent-tokens/{id}: updateAgentTokenScopesFrom)
//     from person and approve to person alone, which the next request acts under.
func TestARevocationOnTheSameProcessIsRefusedAtTheNextRequest(t *testing.T) {
	t.Parallel()
	asPerson := func(cookie *http.Cookie) func(*http.Request) *http.Request {
		return func(request *http.Request) *http.Request {
			request.Header.Set("Origin", "http://dispatch.test")
			request.AddCookie(cookie)
			return request
		}
	}
	tokenRevoke := func(scopes []string) func(t *testing.T, p *revocationProcess) {
		return func(t *testing.T, p *revocationProcess) {
			cookie := p.signIn(t, "google-subject-a")
			id, secret := p.mintToken(t, asPerson(cookie), "the revoked token", scopes)
			p.keptOnce(t, func() *http.Request { return bearer(secret) })
			if response := p.serve(write(cookie, http.MethodDelete, "/api/v1/me/agent-tokens/"+strings.ToUpper(id), nil)); response.Code != http.StatusNoContent {
				t.Fatalf("revoke the token: status=%d body=%s, want 204", response.Code, response.Body.String())
			}
			refused(t, "the token's next request after its revoke", p.serve(bearer(secret)), "TOKEN_REVOKED")
		}
	}
	heldRefresh := func(path string, lapsedPasskey bool) func(t *testing.T, p *revocationProcess) {
		request := func(cookie *http.Cookie) *http.Request {
			request := httptest.NewRequest(http.MethodGet, "http://dispatch.test"+path, nil)
			request.AddCookie(cookie)
			return request
		}
		return func(t *testing.T, p *revocationProcess) {
			cookie := p.signIn(t, "google-subject-a")
			if _, err := p.raw.Pool.Exec(t.Context(), `update people set confirmed_at = now() - interval '2 hours' where email = $1`, revokedPerson); err != nil {
				t.Fatalf("date the confirmation two hours back: %v", err)
			}
			var passkeyChecks atomic.Int32
			if lapsedPasskey {
				p.holdALapsedPasskey(t, &passkeyChecks)
			}
			held := &heldConfirmation{PeopleStore: p.membership.People, wrote: make(chan struct{}), letGo: make(chan struct{})}
			p.membership.People = held
			release := sync.OnceFunc(func() { close(held.letGo) })
			testcleanup.Add(t, release)
			confirmed := make(chan *httptest.ResponseRecorder, 1)
			go func() { confirmed <- p.serve(request(cookie)) }()
			testwait.UntilBeforeAnswer(t, "the cookie's refresh to write its confirmation", "the cookie's request", confirmed, func() (struct{}, bool) {
				select {
				case <-held.wrote:
					return struct{}{}, true
				default:
					return struct{}{}, false
				}
			})
			p.retireAnEarlierReleasesToken(t)
			ids, answered := make(chan uint64, 1), make(chan *httptest.ResponseRecorder, 1)
			go func() {
				ids <- goroutinetest.ID()
				answered <- p.serve(request(cookie))
			}()
			after := testwait.Receive(t, "the request after the retirement to start", ids)
			testwait.Eventually(t, "the request after the retirement to be answered or to wait on the held refresh", func() bool {
				return len(answered) > 0 || waitsOnARefresh(after)
			})
			release()
			refused(t, "the cookie's request that began after the retirement", testwait.Receive(t, "the request after the retirement to be answered", answered), "NO_IDENTITY")
			want := int32(0)
			if lapsedPasskey {
				want = 1
			}
			if checks := passkeyChecks.Load(); checks != want {
				t.Errorf("the passkey's invitation was rechecked %d times, want %d", checks, want)
			}
			if response := testwait.Receive(t, "the held request to be answered", confirmed); response.Code != http.StatusOK {
				t.Errorf("the request whose refresh was held: status=%d body=%s, want 200: its refresh confirmed the person before the retirement", response.Code, response.Body.String())
			}
		}
	}
	for _, row := range []struct {
		name string
		run  func(t *testing.T, p *revocationProcess)
	}{
		{"a sign-out", func(t *testing.T, p *revocationProcess) {
			cookie := p.signIn(t, "google-subject-a")
			p.keptOnce(t, func() *http.Request { return withCookie(cookie) })
			if response := p.serve(write(cookie, http.MethodPost, "/auth/logout", nil)); response.Code != http.StatusOK {
				t.Fatalf("sign out: status=%d body=%s, want 200", response.Code, response.Body.String())
			}
			refused(t, "the cookie's next request after the sign-out", p.serve(withCookie(cookie)), "NO_IDENTITY")
		}},
		{"a sign-in that Membership ends", func(t *testing.T, p *revocationProcess) {
			old := p.signIn(t, "google-subject-a")
			p.keptOnce(t, func() *http.Request { return withCookie(old) })
			sessions := peoplestore.NewPgSessionStore(p.raw.Pool)
			if err := sessions.RevokeSessions(t.Context(), revokedPerson); err != nil {
				t.Fatalf("sign out on another process: %v", err)
			}
			generation, _, err := sessions.CurrentSessionGeneration(t.Context(), revokedPerson)
			if err != nil {
				t.Fatalf("read the session generation: %v", err)
			}
			newer, err := http.ParseSetCookie(auth.IssueSessionCookie(revokedPerson, generation, cacheSigningKey, false))
			if err != nil {
				t.Fatalf("parse the newer cookie: %v", err)
			}
			if _, err := p.raw.Pool.Exec(t.Context(), `update people set confirmed_at = now() - interval '2 hours' where email = $1`, revokedPerson); err != nil {
				t.Fatalf("date the confirmation two hours back: %v", err)
			}
			p.issuer.RevokeGrants()
			refused(t, "the newer cookie, whose refresh the issuer refuses", p.serve(withCookie(newer)), "NO_IDENTITY")
			if ended, _, err := sessions.CurrentSessionGeneration(t.Context(), revokedPerson); err != nil || ended != generation+1 {
				t.Fatalf("the session generation after Membership's end = %d (%v), want %d: Membership ended no sign-in", ended, err, generation+1)
			}
			refused(t, "the old cookie's next request after Membership's end", p.serve(withCookie(old)), "NO_IDENTITY")
		}},
		{"a sign-in under another Google account", func(t *testing.T, p *revocationProcess) {
			old := p.signIn(t, "google-subject-a")
			p.keptOnce(t, func() *http.Request { return withCookie(old) })
			taken := p.signIn(t, "google-subject-b")
			refused(t, "the first account's cookie after another account signed in to the address", p.serve(withCookie(old)), "NO_IDENTITY")
			if response := p.serve(withCookie(taken)); response.Code != http.StatusOK {
				t.Errorf("the second account's own cookie: status=%d body=%s, want 200", response.Code, response.Body.String())
			}
		}},
		{"a retirement of a refresh token stored in plain text", func(t *testing.T, p *revocationProcess) {
			cookie := p.signIn(t, "google-subject-a")
			p.keptOnce(t, func() *http.Request { return withCookie(cookie) })
			p.retireAnEarlierReleasesToken(t)
			refused(t, "the cookie's next request after the retirement", p.serve(withCookie(cookie)), "NO_IDENTITY")
		}},
		{"a retirement while a refresh of the cookie's confirmation is held", heldRefresh("/api/v1/whoami", false)},
		{"a retirement while a refresh of the cookie's confirmation is held, on GET /api/v2/me", heldRefresh("/api/v2/me", false)},
		{"a retirement while a refresh is held, of an address whose passkey confirmation has lapsed", heldRefresh("/api/v1/whoami", true)},
		{"a revoke of a personal token that writes", tokenRevoke([]string{model.ScopePerson})},
		{"a revoke of a read-only personal token", tokenRevoke([]string{model.ScopeRead, model.ScopePerson})},
		{"a change of a personal token's scopes", func(t *testing.T, p *revocationProcess) {
			cookie := p.signIn(t, "google-subject-a")
			id, secret := p.mintToken(t, asPerson(cookie), "the narrowed token", []string{model.ScopePerson, model.ScopeApprove})
			scopes := func() []string {
				t.Helper()
				response := p.serve(bearer(secret))
				if response.Code != http.StatusOK {
					t.Fatalf("whoami with the token: status=%d body=%s", response.Code, response.Body.String())
				}
				var answer struct {
					Scopes []string `json:"scopes"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
					t.Fatalf("read whoami's answer: %v", err)
				}
				slices.Sort(answer.Scopes)
				return answer.Scopes
			}
			if before := scopes(); !slices.Equal(before, []string{model.ScopeApprove, model.ScopePerson}) {
				t.Fatalf("the token acts under %q before the change, want approve and person", before)
			}
			p.keptOnce(t, func() *http.Request { return bearer(secret) })
			if response := p.serve(write(cookie, http.MethodPatch, "/api/v1/me/agent-tokens/"+id, map[string]any{"scopes": []string{model.ScopePerson}})); response.Code != http.StatusOK {
				t.Fatalf("change the token's scopes: status=%d body=%s, want 200", response.Code, response.Body.String())
			}
			if after := scopes(); !slices.Equal(after, []string{model.ScopePerson}) {
				t.Errorf("the token's next request after its scopes changed acts under %q, want person alone", after)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newRevocationProcess(t))
		})
	}
}

func (p *revocationProcess) retireAnEarlierReleasesToken(t *testing.T) {
	t.Helper()
	if _, err := p.raw.Pool.Exec(t.Context(), `update people set refresh_token = $2, confirmed_at = now() where email = $1`, revokedPerson, "an earlier release's token"); err != nil {
		t.Fatalf("store the refresh token in plain text: %v", err)
	}
	people := peoplestore.NewPgPeopleStore(p.raw.Pool, cacheSigningKey, revokesEveryToken{})
	if retired, failed, err := people.RetirePlainRefreshTokens(t.Context(), p.cache.ForgetLogin); err != nil || retired != 1 || failed != 0 {
		t.Fatalf("RetirePlainRefreshTokens = %d retired, %d failed, %v; want 1, 0", retired, failed, err)
	}
}

// holdALapsedPasskey gives the address a passkey account confirmed two hours back, and a confirmer
// that counts its checks and answers that the address's invitation no longer stands.
func (p *revocationProcess) holdALapsedPasskey(t *testing.T, checks *atomic.Int32) {
	t.Helper()
	if _, err := p.raw.Pool.Exec(t.Context(), `insert into passkey_accounts (email, user_handle, signed_in_at, confirmed_at)
		values ($1, decode(repeat('ab', 16), 'hex'), now() - interval '2 hours', now() - interval '2 hours')`, revokedPerson); err != nil {
		t.Fatalf("give the address a passkey account confirmed two hours back: %v", err)
	}
	p.membership.Passkeys = passkeyCheck(func(context.Context, string) error {
		checks.Add(1)
		return identity.ErrNoIdentity
	})
}

type passkeyCheck func(ctx context.Context, email string) error

func (f passkeyCheck) Confirm(ctx context.Context, email string) error { return f(ctx, email) }

type revokesEveryToken struct{}

func (revokesEveryToken) Revoke(context.Context, string) error { return nil }

type heldConfirmation struct {
	auth.PeopleStore
	once         sync.Once
	wrote, letGo chan struct{}
}

func (s *heldConfirmation) ConfirmJudged(ctx context.Context, email string, judged auth.PersonMembership, refreshToken string) (bool, error) {
	confirmed, err := s.PeopleStore.ConfirmJudged(ctx, email, judged, refreshToken)
	s.once.Do(func() {
		close(s.wrote)
		<-s.letGo
	})
	return confirmed, err
}

var refreshWait = []string{
	"sync.(*WaitGroup).Wait",
	"golang.org/x/sync/singleflight.(*Group).Do",
	"github.com/sjawhar/envoy/internal/dispatch/identity.(*Membership).confirm",
}

func waitsOnARefresh(parent uint64) bool {
	createdIn := fmt.Sprintf(" in goroutine %d\n", parent)
	for _, trace := range goroutinetest.Traces() {
		var functions []string
		startedByParent := false
		for line := range strings.Lines(trace) {
			if strings.HasPrefix(line, "created by ") {
				startedByParent = strings.HasSuffix(line, createdIn)
			} else if open := strings.LastIndex(line, "("); open > 0 && !strings.HasPrefix(line, "\t") {
				functions = append(functions, line[:open])
			}
		}
		if !startedByParent {
			continue
		}
		for i := 0; i+len(refreshWait) <= len(functions); i++ {
			if slices.Equal(functions[i:i+len(refreshWait)], refreshWait) {
				return true
			}
		}
	}
	return false
}
