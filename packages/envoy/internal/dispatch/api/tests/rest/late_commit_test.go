//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const lockedText = "Sent before the credential ended."

const keysClaimed = `select count(*) from request_keys`

type lockedWrite struct {
	name, method, path, body, stored string
	status                           int
}

func (w lockedWrite) request(credential http.Header) *http.Request {
	request := httptest.NewRequest(w.method, w.path, strings.NewReader(w.body))
	request.Header = credential.Clone()
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(contracts.IdempotencyKeyHeader, "a-write-behind-a-lock")
	return request
}

var lockedComment = lockedWrite{
	name: "a comment", method: http.MethodPost, path: "/api/v2/issues/TEST-1/comments", status: http.StatusCreated,
	body: `{"body":"` + lockedText + `"}`, stored: `select count(*) from comments where body = '` + lockedText + `'`,
}

var lockedTitle = lockedWrite{
	name: "a new title", method: http.MethodPatch, path: "/api/v2/issues/TEST-1", status: http.StatusOK,
	body: `{"title":"` + lockedText + `"}`, stored: `select count(*) from issues where title = '` + lockedText + `'`,
}

func holdIssueInItsProcess(t *testing.T, pair *testserver.CheckPair) func() {
	t.Helper()
	return holdIssueInTheProcessOf(t, pair.B.Database.Pool, "TEST-1")
}

func holdIssueInTheProcessOf(t *testing.T, pool *store.Pool, issue string) func() {
	t.Helper()
	tx, err := pool.BeginInTurn(testwait.Context(t), func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(issue))
	})
	if err != nil {
		t.Fatalf("hold the issue in the write's own process: %v", err)
	}
	release := sync.OnceFunc(func() { _ = tx.Rollback(context.Background()) })
	testcleanup.Add(t, release)
	return release
}

func holdIssueInAnotherProcess(t *testing.T, pair *testserver.CheckPair) func() {
	t.Helper()
	return apitest.HoldIssueElsewhere(t, pair.Database, "TEST-1").Release
}

func answeredBehindItsProcess(t *testing.T, pair *testserver.CheckPair, request *http.Request, meanwhile func(*testing.T)) *httptest.ResponseRecorder {
	t.Helper()
	pool := pair.B.Database.Pool
	before := pool.WritersInMemoryForTest()
	return answeredOnceItWaits(t, pair, holdIssueInItsProcess, func() bool {
		return pool.WritersInMemoryForTest() > before || apitest.LockWaiters(t, pair.Database) > 0
	}, request, meanwhile)
}

func answeredBehindAnotherProcess(t *testing.T, pair *testserver.CheckPair, request *http.Request, meanwhile func(*testing.T)) *httptest.ResponseRecorder {
	t.Helper()
	return answeredBehindALock(t, pair, holdIssueInAnotherProcess, request, meanwhile)
}

func answeredBehindALock(t *testing.T, pair *testserver.CheckPair, hold func(*testing.T, *testserver.CheckPair) func(), request *http.Request, meanwhile func(*testing.T)) *httptest.ResponseRecorder {
	t.Helper()
	return answeredOnceItWaits(t, pair, hold, func() bool { return apitest.LockWaiters(t, pair.Database) > 0 }, request, meanwhile)
}

func answeredOnceItWaits(t *testing.T, pair *testserver.CheckPair, hold func(*testing.T, *testserver.CheckPair) func(), waits func() bool, request *http.Request, meanwhile func(*testing.T)) *httptest.ResponseRecorder {
	t.Helper()
	release := hold(t, pair)
	answer := apitest.StartResultRequest(pair.B.Handler, request)
	testwait.Eventually(t, "the write to wait for the lock", waits)
	meanwhile(t)
	pair.B.Clock.Advance(apitest.RevokedWithin)
	release()
	return testwait.Receive(t, "the write to be answered", answer)
}

// TestAWriteWhoseSignInEndsWhileItWaitsForALockStoresNothing catches a write that is stored with
// the sign-in it came with, however long it waited for its issue: in memory behind a writer of its
// own process, or in Postgres, where its transaction is already open. A document edit waits in both
// places as a comment does. A title takes its lock in an open transaction in both places. The
// refused write leaves its key free, and a live one is stored once, also when its membership
// confirmation lapsed meanwhile, which its next request renews.
//
// Control: without the question before the commit, each ended write is stored, in both places.
func TestAWriteWhoseSignInEndsWhileItWaitsForALockStoresNothing(t *testing.T) {
	t.Parallel()
	question := lockedWrite{
		name: "a question", method: http.MethodPost, path: "/api/v2/issues/TEST-1/asks", status: http.StatusCreated,
		body: `{"question":"` + lockedText + `"}`, stored: `select count(*) from asks where question = '` + lockedText + `'`,
	}
	edit := lockedWrite{
		name: "a document edit", method: http.MethodPost, path: "/api/v2/artifacts/{document}/edits", status: http.StatusOK,
		body:   `{"ops":[{"op":"insert","after":"end","markdown":"` + lockedText + `"}]}`,
		stored: `select count(*) from artifact_versions where markdown like '%` + lockedText + `%'`,
	}
	membership := func(set string) func(*testing.T, *testserver.CheckPair) {
		return func(t *testing.T, pair *testserver.CheckPair) {
			t.Helper()
			if _, err := pair.Database.Pool.Exec(t.Context(), `update people set `+set+` where email = $1`, apitest.CheckPerson); err != nil {
				t.Fatalf("change the person's membership: %v", err)
			}
		}
	}
	type end struct {
		name            string
		end             func(*testing.T, *testserver.CheckPair)
		refused, lapses bool
	}
	signsOut := end{name: "the person signs out", end: func(t *testing.T, pair *testserver.CheckPair) { pair.A.SignOut(t) }, refused: true}
	lives := end{name: "the sign-in lives", end: func(*testing.T, *testserver.CheckPair) {}}
	inItsProcess, elsewhere := answeredBehindItsProcess, answeredBehindAnotherProcess
	type row struct {
		write    lockedWrite
		place    string
		answered func(*testing.T, *testserver.CheckPair, *http.Request, func(*testing.T)) *httptest.ResponseRecorder
		end      end
	}
	rows := []row{
		{lockedTitle, "another process", elsewhere, end{name: "its membership ends", end: membership(`refresh_token = null, confirmed_at = null`), refused: true}},
		{lockedTitle, "another process", elsewhere, end{name: "its membership's confirmation lapses", end: membership(`confirmed_at = now() - interval '2 hours'`), lapses: true}},
	}
	for _, write := range []lockedWrite{lockedComment, question, lockedTitle, edit} {
		for _, ended := range []end{signsOut, lives} {
			rows = append(rows, row{write, "its own process", inItsProcess, ended}, row{write, "another process", elsewhere, ended})
		}
	}
	for _, row := range rows {
		t.Run(fmt.Sprintf("%s behind %s, %s", row.write.name, row.place, row.end.name), func(t *testing.T) {
			t.Parallel()
			pair := testserver.NewCheckPair(t, 0)
			write := row.write
			write.path = strings.ReplaceAll(write.path, "{document}", pair.CreateSpec(t))
			claimed := apitest.CountRows(t, pair.Database, keysClaimed)
			late := row.answered(t, pair, write.request(pair.Cookie), func(t *testing.T) { row.end.end(t, pair) })
			var want int64
			switch {
			case row.end.refused:
				requireAnsweredAsANewRequest(t, late, apitest.ServedBy(pair.B.Handler, write.request(pair.Cookie)), http.StatusUnauthorized, "NO_IDENTITY")
				if after := apitest.CountRows(t, pair.Database, keysClaimed); after != claimed {
					t.Errorf("the refused write left %d keys claimed, want none", after-claimed)
				}
			case row.end.lapses:
				want = 1
				if late.Code != write.status {
					t.Errorf("the write was answered %d %s, want %d", late.Code, late.Body, write.status)
				}
			default:
				want = 1
				again := apitest.ServedBy(pair.B.Handler, write.request(pair.Cookie))
				if late.Code != write.status || again.Code != write.status {
					t.Errorf("the write was answered %d %s and its repeat %d %s, want %d for both", late.Code, late.Body, again.Code, again.Body, write.status)
				}
			}
			if stored := apitest.CountRows(t, pair.Database, write.stored); stored != want {
				t.Errorf("the write is stored %d times, want %d", stored, want)
			}
		})
	}
}

func TestTheNewAccountsCookieWritesWhileAnEarlierAccountIsHeld(t *testing.T) {
	t.Parallel()
	pair := testserver.NewCheckPair(t, 0)
	pair.CreateSpec(t)
	deps := api.ServerDepsForTest(pair.B.Served)
	membership := deps.Identity.(identity.CookieIdentity).Membership
	membership.Rule = identity.DomainRule{Domain: "d.example"}
	deps.Standing = membership

	ctx := t.Context()
	person := apitest.CheckPerson
	people := peoplestore.NewPgPeopleStore(pair.Database.Pool, apitest.TestSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(pair.Database.Pool)
	signIn := func(subject string, wantHeld bool) http.Header {
		t.Helper()
		principal := auth.Principal{Issuer: "https://accounts.google.com", Subject: subject}
		_, held, err := people.SignInSubjectPrincipal(ctx, person, subject, "refresh-"+subject, "", "d.example", api.SignInOutlivingAsk(deps), principal)
		if err != nil || held != wantHeld {
			t.Fatalf("sign in %s: held %t, %v; want held %t", subject, held, err, wantHeld)
		}
		generation, err := sessions.EnsureSession(ctx, person)
		if err != nil {
			t.Fatalf("establish %s's browser session: %v", subject, err)
		}
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, generation, apitest.TestSigningKey, false))
		if err != nil {
			t.Fatalf("parse %s's browser cookie: %v", subject, err)
		}
		return http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}}
	}
	const earlier, newer = "earlier-account", "new-account"
	pair.Cookie = signIn(earlier, false)
	pair.Mint(t, map[string]any{"name": "earlier account's retained token"})
	cookie := signIn(newer, true)
	if row, found, err := people.Membership(ctx, person); err != nil || !found || !row.Held || row.HeldEarlierSub != earlier || row.Subject != newer {
		t.Fatalf("the new account's sign-in: found %t, held %t for %q, subject %q, %v", found, row.Held, row.HeldEarlierSub, row.Subject, err)
	}

	late := answeredBehindALock(t, pair, holdIssueInAnotherProcess, lockedTitle.request(cookie), func(*testing.T) {})
	if stored := apitest.CountRows(t, pair.Database, lockedTitle.stored); stored != 1 {
		t.Errorf("the delayed ordinary write stored its title %d times, want one", stored)
	}
	freshWrite := lockedTitle.request(cookie)
	freshWrite.Header.Set(contracts.IdempotencyKeyHeader, "a-new-write-under-the-earlier-account-hold")
	fresh := apitest.ServedBy(pair.B.Handler, freshWrite)
	if late.Code != http.StatusOK || fresh.Code != http.StatusOK {
		t.Errorf("the delayed ordinary write was answered %d %s and the new request %d %s, want 200 for both", late.Code, late.Body, fresh.Code, fresh.Body)
	}

	mint := func() *http.Request {
		request := httptest.NewRequest(http.MethodPost, "/api/v2/me/agent-tokens", strings.NewReader(`{"name":"new account's token"}`))
		request.Header = cookie.Clone()
		request.Header.Set("Content-Type", "application/json")
		return request
	}
	holdPerson := func(t *testing.T, pair *testserver.CheckPair) func() {
		t.Helper()
		return lockstep.HoldRow(t, pair.Database, &lockstep.Hold{Name: "the token's owner", Step: "people"},
			`select 1 from people where email = $1 for update`, person).Release
	}
	const countTokens = `select (select count(*) from agent_tokens) + (select count(*) from agent_read_tokens)`
	before := apitest.CountRows(t, pair.Database, countTokens)
	lateMint := answeredBehindALock(t, pair, holdPerson, mint(), func(*testing.T) {})
	freshMint := apitest.ServedBy(pair.B.Handler, mint())
	requireAnsweredAsANewRequest(t, lateMint, freshMint, http.StatusUnauthorized, "MEMBERSHIP_HELD")
	if after := apitest.CountRows(t, pair.Database, countTokens); after != before {
		t.Errorf("the two refused mints stored %d tokens, want none", after-before)
	}
}

// TestAReadMarkWhoseSignInEndsWhileItsDocumentIsHeldStoresNothing catches a request's write that the
// pool commits by itself, which no credential check covers.
func TestAReadMarkWhoseSignInEndsWhileItsDocumentIsHeldStoresNothing(t *testing.T) {
	t.Parallel()
	for _, signsOut := range []bool{true, false} {
		t.Run(fmt.Sprintf("signs out: %t", signsOut), func(t *testing.T) {
			t.Parallel()
			pair := testserver.NewCheckPair(t, 0)
			document := pair.CreateSpec(t)
			mark := lockedWrite{method: http.MethodPut, path: "/api/v1/me/documents/" + document + "/read", body: `{"version":1}`}
			holdDocument := func(t *testing.T, pair *testserver.CheckPair) func() {
				return lockstep.HoldRow(t, pair.Database, &lockstep.Hold{Name: "the document", Step: "document"},
					`select 1 from artifacts where id = $1 for update`, document).Release
			}
			late := answeredBehindALock(t, pair, holdDocument, mark.request(pair.Cookie), func(t *testing.T) {
				if signsOut {
					pair.A.SignOut(t)
				}
			})
			stored := apitest.CountRows(t, pair.Database, `select count(*) from user_document_reads`)
			if !signsOut {
				if late.Code != http.StatusOK || stored != 1 {
					t.Errorf("the live sign-in's mark was answered %d %s with %d stored, want 200 and one", late.Code, late.Body, stored)
				}
				return
			}
			requireAnsweredAsANewRequest(t, late, apitest.ServedBy(pair.B.Handler, mark.request(pair.Cookie)), http.StatusUnauthorized, "NO_IDENTITY")
			if stored != 0 {
				t.Errorf("the ended sign-in's mark is stored %d times, want none", stored)
			}
		})
	}
}

// TestAWriteWhoseTokenEndsWhileItWaitsForALockStoresNothing catches a personal token's write that is
// stored after the token's revoke or its expiry.
func TestAWriteWhoseTokenEndsWhileItWaitsForALockStoresNothing(t *testing.T) {
	t.Parallel()
	comment := lockedComment
	comment.body = `{"body":"` + lockedText + `","actor":{"kind":"session","id":"session-behind-a-lock"}}`
	for _, row := range []struct {
		name string
		end  func(t *testing.T, pair *testserver.CheckPair, id string)
		code string
	}{
		{name: "revoked", code: "TOKEN_REVOKED", end: func(t *testing.T, pair *testserver.CheckPair, id string) {
			if revoked := pair.A.Serve(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+id, nil, pair.Cookie); revoked.Code != http.StatusNoContent {
				t.Fatalf("revoke the token on A: %d %s", revoked.Code, revoked.Body)
			}
		}},
		{name: "expired", code: "TOKEN_EXPIRED", end: func(t *testing.T, pair *testserver.CheckPair, id string) {
			if _, err := pair.Database.Pool.Exec(t.Context(), `update agent_tokens set expires_at = created_at + interval '1 microsecond' where id = $1`, id); err != nil {
				t.Fatalf("let the token expire: %v", err)
			}
		}},
		{name: "live", end: func(*testing.T, *testserver.CheckPair, string) {}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := testserver.NewCheckPair(t, 0)
			pair.CreateSpec(t)
			id, secret := pair.Mint(t, map[string]any{"name": "behind a lock"})
			late := answeredBehindAnotherProcess(t, pair, comment.request(apitest.WithBearer(secret)), func(t *testing.T) { row.end(t, pair, id) })
			stored := apitest.CountRows(t, pair.Database, comment.stored)
			if row.code == "" {
				if late.Code != http.StatusCreated || stored != 1 {
					t.Errorf("the live token's comment was answered %d %s with %d stored, want 201 and one", late.Code, late.Body, stored)
				}
				return
			}
			requireAnsweredAsANewRequest(t, late, apitest.ServedBy(pair.B.Handler, comment.request(apitest.WithBearer(secret))), http.StatusUnauthorized, row.code)
			if stored != 0 {
				t.Errorf("the ended token's comment is stored %d times, want none", stored)
			}
		})
	}
}

// TestATokenThatRevokesItselfBehindALockIsRevoked catches a revoke that its own transaction's
// question undoes, which would leave the token live and its holder refused.
func TestATokenThatRevokesItselfBehindALockIsRevoked(t *testing.T) {
	t.Parallel()
	pair := testserver.NewCheckPair(t, 0)
	pair.CreateSpec(t)
	id, secret := pair.Mint(t, map[string]any{"name": "revokes itself", "scopes": []string{model.ScopePerson, model.ScopeApprove}})
	if warm := pair.B.Serve(t, http.MethodGet, "/api/v1/whoami", nil, apitest.WithBearer(secret)); warm.Code != http.StatusOK {
		t.Fatalf("use the token before its row is held: %d %s", warm.Code, warm.Body)
	}
	holdToken := func(t *testing.T, pair *testserver.CheckPair) func() {
		return lockstep.HoldRow(t, pair.Database, &lockstep.Hold{Name: "the token", Step: "token"}, `select 1 from agent_tokens where id = $1 for update`, id).Release
	}
	revoke := lockedWrite{method: http.MethodDelete, path: "/api/v2/me/agent-tokens/" + id}
	late := answeredBehindALock(t, pair, holdToken, revoke.request(apitest.WithBearer(secret)), func(*testing.T) {})
	if revoked := apitest.CountRows(t, pair.Database, `select count(*) from agent_tokens where id = $1 and revoked_at is not null`, id); late.Code != http.StatusNoContent || revoked != 1 {
		t.Errorf("the token's own revoke was answered %d %s and %d tokens are revoked, want 204 and one", late.Code, late.Body, revoked)
	}
	if next := pair.B.Serve(t, http.MethodGet, "/api/v1/whoami", nil, apitest.WithBearer(secret)); next.Code != http.StatusUnauthorized {
		t.Errorf("the revoked token's next request was answered %d %s, want 401", next.Code, next.Body)
	}
}

type brokerLine struct {
	silent  atomic.Bool
	down    atomic.Bool
	asked   chan struct{}
	hangsUp chan struct{}
}

func (l *brokerLine) RoundTrip(r *http.Request) (*http.Response, error) {
	if l.down.Load() {
		return nil, errors.New("the broker is down")
	}
	if l.silent.CompareAndSwap(true, false) {
		close(l.asked)
		select {
		case <-l.hangsUp:
			return nil, errors.New("the broker hung up")
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	return http.DefaultTransport.RoundTrip(r)
}

// TestAWriteWhoseBrokerTokenEndsWhileItWaitsForALockStoresNothing catches a broker token's write that
// is stored after its token ended or its session moved, that goes on longer than one second past the
// broker's kept answer, or that holds its issue for as long as a broker says nothing. An outage is no
// end: it is answered 503 and stores nothing, and the same keyed request is stored once the broker
// answers again.
//
// Each row goes on once its write waits: in memory, or on a connection of the request itself behind
// the held lock, since the server's own work and the request's admission wait for locks too.
//
// Control: without the question before the commit, each write whose token ended or whose session
// moved is stored, also the one that waited in memory.
func TestAWriteWhoseBrokerTokenEndsWhileItWaitsForALockStoresNothing(t *testing.T) {
	t.Parallel()
	const token, keptFor = "a-token-behind-a-lock", oauthwire.MaxValidFor - time.Second
	const sandbox, movedTo = "019a0000-1234-7000-8000-000000000003", "019a0000-1234-7000-8000-000000000004"
	const stored = `select count(*) from comments where body = '` + lockedText + `'`
	revoke := func(_ *testing.T, rig *testserver.BrokerTokenRig, _ *brokerLine) {
		rig.Broker.Says(token, ciphertoken.Introspection{Active: false})
	}
	for _, row := range []struct {
		name     string
		inMemory bool
		admitted time.Duration
		waits    time.Duration
		end      func(*testing.T, *testserver.BrokerTokenRig, *brokerLine)
		silent   bool
		status   int
		code     string
	}{
		{name: "revoked", waits: apitest.RevokedWithin, end: revoke, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_ACTIVE"},
		{name: "revoked while the write waits in memory", inMemory: true, waits: oauthwire.MaxValidFor + access.DefaultCredentialCheckForTest, end: revoke,
			status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_ACTIVE"},
		{name: "revoked before the write came, which a kept answer admitted", admitted: keptFor, waits: apitest.RevokedWithin + 500*time.Millisecond - keptFor, end: revoke,
			status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_ACTIVE"},
		{name: "revoked before a write that is open for longer than the broker token's limit", admitted: oauthwire.MaxValidFor - 500*time.Millisecond,
			waits: access.DefaultCredentialCheckForTest + 500*time.Millisecond, end: revoke, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_ACTIVE"},
		{name: "its session moved to another Sandbox", waits: apitest.RevokedWithin, end: func(t *testing.T, rig *testserver.BrokerTokenRig, _ *brokerLine) {
			apitest.SeedExec(t, rig.Database, "the session's move", `
				insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at, consumed_at, generation)
				values ($1, $2, 'box', $3, now(), now(), now())`, apitest.BrokerTestSession, apitest.BrokerTestPerson, movedTo)
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_A_SESSION"},
		{name: "the broker is down", waits: apitest.RevokedWithin, end: func(_ *testing.T, _ *testserver.BrokerTokenRig, line *brokerLine) { line.down.Store(true) },
			status: http.StatusServiceUnavailable, code: "BROKER_UNAVAILABLE"},
		{name: "the broker says nothing", waits: apitest.RevokedWithin, silent: true, end: func(_ *testing.T, _ *testserver.BrokerTokenRig, line *brokerLine) { line.silent.Store(true) },
			status: http.StatusServiceUnavailable, code: "BROKER_UNAVAILABLE"},
		{name: "live", waits: apitest.RevokedWithin, end: func(*testing.T, *testserver.BrokerTokenRig, *brokerLine) {}, status: http.StatusCreated},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			line := &brokerLine{asked: make(chan struct{}), hangsUp: make(chan struct{})}
			hangUp := sync.OnceFunc(func() { close(line.hangsUp) })
			testcleanup.Add(t, hangUp)
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: fake, Tracer: apitest.RequestTracer{}}, func(options *ciphertoken.Options) {
				options.Now, options.HTTP = fake.Now, &http.Client{Transport: line}
			})
			caller := testserver.NewBrokerCaller(t)
			pod := apitest.PersonScopedTokenAnswer(caller.Jkt)
			pod.PersonPod, pod.SandboxUID = true, sandbox
			rig.Broker.Says(token, pod)
			issue := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Behind a lock").Issue
			write := func() *http.Request {
				request := caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", token, map[string]any{"body": lockedText})
				request.Header.Set(contracts.IdempotencyKeyHeader, "a-write-behind-a-lock")
				return request
			}
			if row.admitted > 0 {
				if warm := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)); warm.Code != http.StatusOK {
					t.Fatalf("let the verifier keep the broker's answer: %d %s", warm.Code, warm.Body)
				}
				row.end(t, rig, line)
				fake.Advance(row.admitted)
			}
			var release func()
			var answer <-chan *httptest.ResponseRecorder
			if row.inMemory {
				pool := rig.Database.Pool
				release = holdIssueInTheProcessOf(t, pool, issue)
				before := pool.WritersInMemoryForTest()
				answer = apitest.StartResultRequest(rig.Handler, write())
				testwait.Eventually(t, "the comment to wait in memory", func() bool { return pool.WritersInMemoryForTest() > before })
			} else {
				hold := apitest.HoldIssueElsewhere(t, rig.Database, issue)
				release = hold.Release
				answer = apitest.StartBehind(t, rig.Handler, write(), hold)
			}
			if row.admitted == 0 {
				row.end(t, rig, line)
			}
			fake.Advance(row.waits)
			release()
			if row.silent {
				testwait.Receive(t, "the broker to be asked", line.asked)
				fake.Advance(time.Second)
			}
			late := testwait.Receive(t, "the comment to be answered", answer)
			comments := apitest.CountRows(t, rig.Database, stored)
			switch row.status {
			case http.StatusCreated:
				if late.Code != http.StatusCreated || comments != 1 {
					t.Errorf("the live token's comment was answered %d %s with %d stored, want 201 and one", late.Code, late.Body, comments)
				}
				return
			case http.StatusServiceUnavailable:
				if late.Code != row.status || apitest.ResponseCode(t, late) != row.code {
					t.Errorf("the comment was answered %d %s, want %d %s", late.Code, late.Body, row.status, row.code)
				}
				line.down.Store(false)
				hangUp()
				var again *httptest.ResponseRecorder
				testwait.Eventually(t, "the same request to be stored once the broker answers", func() bool {
					again = rig.Serve(write())
					return again.Code != http.StatusServiceUnavailable
				})
				if now := apitest.CountRows(t, rig.Database, stored); again.Code != http.StatusCreated || now != 1 {
					t.Errorf("the repeat was answered %d %s with %d comments stored, want 201 and one", again.Code, again.Body, now)
				}
			default:
				requireAnsweredAsANewRequest(t, late, rig.Serve(write()), row.status, row.code)
			}
			if comments != 0 {
				t.Errorf("the refused comment is stored %d times, want none", comments)
			}
		})
	}
}

// TestAControllersWriteWhoseTokenEndsWhileItsBindingIsHeldStoresNothing catches a settings write of a
// project's controller that asks about its token first and then waits for the row that binds the
// controller, which the write reads again just before it commits.
//
// Control: with that read after the question, the ended token's write is stored.
func TestAControllersWriteWhoseTokenEndsWhileItsBindingIsHeldStoresNothing(t *testing.T) {
	t.Parallel()
	const token, project, assignee = "a-controller-behind-a-lock", apitest.BrokerTestProject, "bob"
	for _, revoked := range []bool{true, false} {
		t.Run(fmt.Sprintf("revoked: %t", revoked), func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{Clock: fake, Tracer: apitest.RequestTracer{}}, func(options *ciphertoken.Options) { options.Now = fake.Now })
			rig.SaySession(token, project, apitest.BrokerTestSession)
			rig.PublishRevision(t, project, new(apitest.BrokerTestSession), 1)
			write := func() *http.Request {
				request := rig.Caller.Presenting(t, http.MethodPatch, "/api/v2/projects/"+project, token, map[string]any{"default_assignee": assignee})
				request.Header.Set(contracts.IdempotencyKeyHeader, "a-setting-behind-a-lock")
				return request
			}
			settings := func() int64 {
				return apitest.CountRows(t, rig.Database, `select count(*) from projects where key = $1 and default_assignee = $2`, project, assignee)
			}
			if already := settings(); already != 0 {
				t.Fatalf("the project names %s before the write, so its count proves nothing", assignee)
			}
			binding := lockstep.HoldRow(t, rig.Database, &lockstep.Hold{Name: "the controller's binding", Step: "binding"},
				`select 1 from project_controllers where project_key = $1 for update`, project)
			answer := apitest.StartBehind(t, rig.Handler, write(), binding)
			if revoked {
				rig.Broker.Says(token, ciphertoken.Introspection{Active: false})
			}
			fake.Advance(apitest.RevokedWithin)
			binding.Release()
			late := testwait.Receive(t, "the setting to be answered", answer)
			stored := settings()
			if !revoked {
				if late.Code != http.StatusOK || stored != 1 {
					t.Errorf("the live controller's setting was answered %d %s with %d stored, want 200 and one", late.Code, late.Body, stored)
				}
				return
			}
			requireAnsweredAsANewRequest(t, late, rig.Serve(write()), http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE")
			if stored != 0 {
				t.Errorf("the ended token's setting is stored %d times, want none", stored)
			}
		})
	}
}

// TestAWriteThatCommitsInTimeAsksNothing holds the cost: a write open for four seconds sends BEGIN,
// its own statement and COMMIT, as it did before. One open for longer asks on its own connection:
// under the pool's guard, a question on a second one fails the write.
func TestAWriteThatCommitsInTimeAsksNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		open       time.Duration
		statements int64
	}{
		{open: usecases.SignInCommitAgeForTest, statements: 3},
		{open: usecases.SignInCommitAgeForTest + time.Nanosecond, statements: 5},
	} {
		t.Run(row.open.String(), func(t *testing.T) {
			t.Parallel()
			pair := testserver.NewCheckPair(t, 0)
			served := testserver.DirectServer((*api.ServerDepsForTest(pair.B.Served)))
			fake := clocktest.New(time.Now())
			api.ServerDepsForTest(served).Clock = fake
			request := httptest.NewRequest(http.MethodPost, "/", nil)
			request.Header = maps.Clone(pair.Cookie)
			handler := api.ServerTrackWriteCredentialForTest(served, func(w http.ResponseWriter, r *http.Request) {
				r = api.ServerWithResolvedCallerForTest(served, r)
				api.ServerWithWriteCredentialCheckForTest(served, func(w http.ResponseWriter, r *http.Request) {
					var statements atomic.Int64
					ctx := context.WithValue(poolguard.WithTransactionTracking(r.Context()), apitest.StatementCounterHookKey{}, func(pgx.TraceQueryStartData) {
						statements.Add(1)
					})
					if err := pgx.BeginFunc(ctx, pair.B.Database.Pool, func(tx pgx.Tx) error {
						fake.Advance(row.open)
						_, err := tx.Exec(ctx, `update people set email = email where email = $1`, apitest.CheckPerson)
						return err
					}); err != nil {
						t.Fatalf("commit after %s: %v", row.open, err)
					}
					if got := statements.Load(); got != row.statements {
						t.Errorf("the write open for %s sent %d statements, want %d", row.open, got, row.statements)
					}
					core.WriteJSON(w, http.StatusOK, true)
				})(w, r)
			})
			if response := apitest.ServedBy(handler, request); response.Code != http.StatusOK {
				t.Fatalf("the write: %d %s", response.Code, response.Body)
			}
		})
	}
}

// A process can admit a write on an answer about its credential that is as old as the process keeps
// one, and the write then commits without a question while that admission is young enough.
func TestAWriteThatAsksNothingCommitsWithinARevocationsTime(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ latest, within time.Duration }{
		"a sign-in or a personal token": {identity.IdentityCacheTTL + usecases.SignInCommitAgeForTest, apitest.RevokedWithin},
		"a broker token":                {oauthwire.MaxValidFor + access.DefaultCredentialCheckForTest, 7 * time.Second},
	} {
		if row.latest > row.within || row.latest >= apitest.RevokedWithin {
			t.Errorf("a write on %s can commit %s after its end with no question, want at most %s and less than %s", name, row.latest, row.within, apitest.RevokedWithin)
		}
	}
}
