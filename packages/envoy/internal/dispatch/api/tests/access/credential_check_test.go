//go:build testhooks

package access_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/callerheadertest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const tokenRead = "from agent_tokens"

func brokerChecksWhileOpen(t *testing.T, fake *clocktest.Fake, rig *testserver.DocumentSocketTokenRig, socket *core.LiveSocketForTest, first, kept time.Time, n int, check time.Duration, open func() bool, what string) {
	t.Helper()
	at := first
	for range n + 1 {
		armed := testwait.Until(t, what+": its check armed for "+at.Format(time.RFC3339Nano)+", or its end (the deadlines armed)", func() ([]time.Time, bool) {
			armed := fake.Armed()
			return armed, !open() || slices.ContainsFunc(armed, at.Equal)
		})
		if !open() {
			t.Fatalf("%s ended with its check at %s not yet taken (deadlines armed: %v), want it open: an earlier check refused its caller", what, at.Format(time.RFC3339Nano), armed)
		}
		if at.Equal(first.Add(time.Duration(n) * check)) {
			return
		}
		beforeReads := rig.VerifierClock.Reads.Load()
		fake.Set(at)
		if at.Before(kept) {
			apitest.WaitUntil(t, fmt.Sprintf("%s: the check at %s to read its caller's entry", what, at.Format(time.RFC3339Nano)), func() bool {
				return !open() || rig.VerifierClock.Reads.Load() > beforeReads
			})
		} else {
			kept = at.Add(apitest.BrokerAnswerHolds())
			awaitSocketKeptEnd(t, socket, kept, fmt.Sprintf("%s: the check at %s to take its fresh kept answer", what, at.Format(time.RFC3339Nano)))
		}
		at = at.Add(check)
	}
}

func registeredLiveSocket(t *testing.T, rig *testserver.DocumentSocketTokenRig) *core.LiveSocketForTest {
	t.Helper()
	var socket *core.LiveSocketForTest
	apitest.WaitUntil(t, "the live socket to register", func() bool {
		all := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(rig.Served))
		if len(all) == 1 {
			socket = all[0]
			return true
		}
		return false
	})
	return socket
}

func awaitSocketKeptEnd(t *testing.T, socket *core.LiveSocketForTest, until time.Time, what string) {
	t.Helper()
	kept, ok := core.LiveSocketCtxForTest(socket).Value(core.BrokerSocketKeptKeyForTest{}).(*core.BrokerSocketKeptForTest)
	if !ok {
		t.Fatalf("%s: the socket's context carries no brokerSocketKept", what)
	}
	apitest.WaitUntil(t, what, func() bool {
		return apitest.Ended(core.LiveSocketCtxForTest(socket).Done()) || core.BrokerSocketKeptGetForTest(kept).Equal(until)
	})
}

func keptAnswers(n int, entry, check time.Duration) (least, most int) {
	checks := int(entry / check)
	return (n-checks)/(checks+2) + 1, (n + 1) / checks
}

func requireKept(t *testing.T, what string, got, n int, entry, check time.Duration) {
	t.Helper()
	least, most := keptAnswers(n, entry, check)
	if got < least || got > most {
		t.Fatalf("%s %d times, want %d to %d: once at the end of each %s entry", what, got, least, most, entry)
	}
	t.Logf("%s %d times, once at the end of each %s entry (%d to %d)", what, got, entry, least, most)
}

// TestASocketWhoseCredentialIsRevokedClosesWithinTenSeconds: a token is revoked on another process while an
// open live socket's next check meets a stall. With every connection of a request held, the check reads on
// the live pages' own connections, finds the revocation and closes the socket for good. With theirs held
// too, or the token's rows locked, it gets no answer, and the socket closes with 1013, on which a page waits
// a random time before it opens the next one.
func TestASocketWhoseCredentialIsRevokedClosesWithinTenSeconds(t *testing.T) {
	t.Parallel()
	const check = access.DefaultCredentialCheckForTest
	if latest := identity.IdentityCacheTTL + check + requestkit.DefaultSocketCheckBoundForTest; latest >= 10*time.Second {
		t.Errorf("a check that gets no answer closes its socket up to %s after the revocation, want less than 10s", latest)
	}
	unanswered := gws.CloseError{Code: gws.CloseTryAgainLater, Text: core.LiveSocketCheckUnansweredReasonForTest}
	for name, row := range map[string]struct {
		hold  func(t *testing.T, pair *testserver.CheckPair) (release func())
		bound time.Duration
		want  gws.CloseError
	}{
		"the token's rows are locked": {func(t *testing.T, pair *testserver.CheckPair) func() {
			lock, err := pair.Database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatalf("begin the lock: %v", err)
			}
			release := func() { _ = lock.Rollback(context.Background()) }
			testcleanup.Add(t, release)
			if _, err := lock.Exec(context.Background(), `lock table agent_tokens, agent_read_tokens in access exclusive mode`); err != nil {
				t.Fatalf("lock the token tables: %v", err)
			}
			return release
		}, 200 * time.Millisecond, unanswered},
		"every connection is held": {func(t *testing.T, pair *testserver.CheckPair) func() {
			requests, live := storetest.HoldRequestConnections(t, pair.B.Database.Pool), holdLiveConnections(t, pair.B.Database.Pool)
			return func() { requests(); live() }
		}, 200 * time.Millisecond, unanswered},
		"every connection of a request is held": {func(t *testing.T, pair *testserver.CheckPair) func() {
			return storetest.HoldRequestConnections(t, pair.B.Database.Pool)
		}, requestkit.DefaultSocketCheckBoundForTest, gws.CloseError{Code: gws.ClosePolicyViolation}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pair := testserver.NewCheckPair(t, check)
			(*api.ServerSocketCheckBoundForTest(pair.B.Served)) = row.bound
			id, secret := pair.Mint(t, map[string]any{"name": "a token checked in a stall", "scopes": []string{model.ScopePerson}})
			presented := apitest.WithBearer(secret)
			opened := pair.B.Clock.Now()
			client := pair.B.OpenLive(t, presented)
			if response := pair.A.Serve(t, http.MethodDelete, "/api/v2/me/agent-tokens/"+id, nil, pair.Cookie); response.Code != http.StatusNoContent {
				t.Fatalf("revoke the token on A: status=%d body=%s", response.Code, response.Body.String())
			}
			release := row.hold(t, pair)
			next := opened.Add(check)
			for next.Before(opened.Add(identity.IdentityCacheTTL)) {
				next = testserver.CheckedThrough(t, pair.B.Served, pair.B.Clock, next, 1, check, 1)
			}
			apitest.AwaitArmedAt(t, pair.B.Clock, "B's check at the end of its entry for the token", next)
			pair.B.Clock.Set(next)
			if closed := client.CloseError(t); *closed != row.want {
				t.Fatalf("the revoked token's live socket closed with %d %q, want %d %q", closed.Code, closed.Text, row.want.Code, row.want.Text)
			}
			release()
			if response := pair.B.Serve(t, http.MethodGet, "/api/v2/me", nil, presented); response.Code != http.StatusUnauthorized || apitest.ResponseCode(t, response) != "TOKEN_REVOKED" {
				t.Errorf("a request with the revoked token once its rows can be read: status=%d body=%s, want 401 TOKEN_REVOKED", response.Code, response.Body.String())
			}
		})
	}
}

func TestALiveSocketWhoseUpgradeReadOutlastsACheckStillOpens(t *testing.T) {
	t.Parallel()
	const check = time.Second
	const bound = 100 * time.Millisecond
	pair := testserver.NewCheckPair(t, check)
	(*api.ServerSocketCheckBoundForTest(pair.B.Served)) = bound
	arrived := pair.B.Clock.Now()
	lock, err := pair.Database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(context.Background(), `lock table user_sessions in access exclusive mode`); err != nil {
		t.Fatalf("lock the sessions: %v", err)
	}
	awaiting := api.ServerLiveChecksAwaitingUpgradeForTest(pair.B.Served).Load()
	upgrade := dialHeld(t, pair.B.WsURL("/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev"), pair.Cookie)
	apitest.WaitUntil(t, "the upgrade's read of the sign-in to wait on the lock", func() bool { return apitest.LockWaiters(t, pair.Database) > 0 })
	first := arrived.Add(check)
	apitest.WaitUntil(t, "the socket's checks to wait for the upgrade's resolution, or its first check armed for "+first.Format(time.RFC3339Nano), func() bool {
		return api.ServerLiveChecksAwaitingUpgradeForTest(pair.B.Served).Load() > awaiting || slices.ContainsFunc(pair.B.Clock.Armed(), first.Equal)
	})
	if armed, moved := pair.B.Clock.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
		return first, !slices.ContainsFunc(armed, first.Equal)
	}); !moved {
		t.Fatalf("a check of the socket is armed (%v) while its upgrade's read of the sign-in waits on the lock: past its bound it cancels the upgrade it is there to keep", armed)
	}
	if waiting := apitest.LockWaiters(t, pair.Database); waiting == 0 {
		t.Fatal("the upgrade's read of the sign-in left the lock's queue before the lock went")
	}
	select {
	case <-upgrade.answered:
		t.Fatalf("the upgrade answered %s (%v) while its read of the sign-in still waited on the lock: a check cancelled the upgrade it was there to keep", upgrade.Answer(), upgrade.err)
	default:
	}
	if err := lock.Rollback(context.Background()); err != nil {
		t.Fatalf("let the lock go: %v", err)
	}
	testwait.Receive(t, "the upgrade's answer once its read of the sign-in went on", upgrade.answered)
	if upgrade.err != nil {
		t.Fatalf("the live socket whose upgrade's read outlasted a check and its bound was answered %s (%v), want 101", upgrade.Answer(), upgrade.err)
	}
	client := testserver.NewSocketClient(upgrade.conn).Read()
	testserver.SocketChecksResolve(t, pair.B.Served, pair.B.Clock, pair.B.Reads, first.Add(check), first.Add(3*check), check, testserver.LiveSocketOpen(client), "the live socket whose upgrade's read outlasted a check")
}

func TestADelayedLiveUpgradeNamesTheAdmittedScopesNotABackgroundCheck(t *testing.T) {
	t.Parallel()
	const check = time.Second
	pair := testserver.NewCheckPair(t, check)
	id, secret := pair.Mint(t, map[string]any{
		"name": "the delayed upgrade's token", "scopes": []string{model.ScopePerson, model.ScopeApprove},
	})
	lock, err := pair.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(t.Context(), `lock table server_processes in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	start := pair.B.Clock.Now()
	upgrade := dialHeld(t, pair.B.WsURL("/ws/live?"+contracts.LiveSocketWebBuildParam+"=/assets/index-held.js"), apitest.WithBearer(secret))
	apitest.WaitUntil(t, "the admitted upgrade to wait on the build-registry gate", func() bool { return apitest.LockWaiters(t, pair.Database) > 0 })
	if response := pair.A.Serve(t, http.MethodPatch, "/api/v2/me/agent-tokens/"+id,
		map[string]any{"scopes": []string{model.ScopePerson}}, pair.Cookie); response.Code != http.StatusOK {
		t.Fatalf("edit the token's scopes: %d %s", response.Code, response.Body.String())
	}
	pair.B.Cache.ForgetToken(id)
	testserver.CheckedThrough(t, pair.B.Served, pair.B.Clock, start.Add(check), 2, check, 1)
	select {
	case <-upgrade.answered:
		t.Fatal("the upgrade answered before the build-registry gate opened")
	default:
	}
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the delayed upgrade's 101", upgrade.answered)
	if upgrade.err != nil || upgrade.response == nil || upgrade.response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("the delayed upgrade answered %v (%v), want 101", upgrade.response, upgrade.err)
	}
	testcleanup.Add(t, func() { _ = upgrade.conn.Close() })
	want := map[string]any{
		"kind": "agent", "person": apitest.CheckPerson, "scopes": []any{"person", "approve"}, "sign_in_required": false,
	}
	if problem := callerheadertest.Difference(upgrade.response.Header.Values(callerheadertest.Header), want); problem != "" {
		t.Error(problem)
	}
	var admitted *core.LiveSocketForTest
	apitest.WaitUntil(t, "the admitted socket to register", func() bool {
		all := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(pair.B.Served))
		if len(all) != 1 {
			return false
		}
		admitted = all[0]
		return true
	})
	if !slices.Equal(admitted.Caller.Credential.Scopes, []string{model.ScopePerson, model.ScopeApprove}) {
		t.Errorf("the socket was admitted under %v, want person and approve", admitted.Caller.Credential.Scopes)
	}
	client := testserver.NewSocketClient(upgrade.conn).Read()
	if response := pair.A.Serve(t, http.MethodDelete, "/api/v2/me/agent-tokens/"+id, nil, pair.Cookie); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the admitted token: %d %s", response.Code, response.Body.String())
	}
	pair.B.Cache.ForgetToken(id)
	next := pair.B.Clock.Now().Add(check)
	apitest.AwaitArmedAt(t, pair.B.Clock, "the revoked socket's next check", next)
	pair.B.Clock.Set(next)
	if closed := client.CloseError(t); closed.Code != gws.ClosePolicyViolation {
		t.Errorf("the later revoked token closed with %d, want 1008", closed.Code)
	}
}

// socket (403 READ_ONLY_TOKEN, refuseLimitedToken), so its row is its requests on B.
func TestARevokedCredentialClosesItsSocketAtTheNextCheckAfterItsEntryEnds(t *testing.T) {
	t.Parallel()
	const check = time.Second

	liveRow := func(t *testing.T, pair *testserver.CheckPair, credential func(*testserver.CheckPair) http.Header, revoke func(*testing.T, *testserver.CheckPair), entry time.Duration, refusedCode string) {
		t.Helper()
		presented := credential(pair)
		opened := pair.B.Clock.Now()
		client := pair.B.OpenLive(t, presented)
		revoke(t, pair)
		next := opened.Add(entry)
		testserver.SocketChecksResolve(t, pair.B.Served, pair.B.Clock, pair.B.Reads, opened.Add(check), next, check, testserver.LiveSocketOpen(client), "the live socket")
		apitest.SocketClosesAtNext(t, pair.B.Reads, next, "the live socket", testserver.LiveSocketOpen(client))
		if closed := client.CloseError(t); closed.Code != gws.ClosePolicyViolation {
			t.Fatalf("the live socket closed with %d %q at the first check after its caller's entry ended, want 1008", closed.Code, closed.Text)
		}
		response := pair.B.Serve(t, http.MethodGet, "/api/v2/me", nil, presented)
		if response.Code != http.StatusUnauthorized || (refusedCode != "" && apitest.ResponseCode(t, response) != refusedCode) {
			t.Fatalf("a request on B after the close: status=%d body=%s, want 401 %s", response.Code, response.Body.String(), refusedCode)
		}
	}
	documentRow := func(t *testing.T, end func(*testing.T, *testserver.CheckPair)) {
		t.Helper()
		pair := testserver.NewCheckPair(t, check)
		artifactID := pair.CreateSpec(t)
		opened := pair.B.Clock.Now()
		peer := pair.B.OpenDocument(t, artifactID, pair.Cookie)
		end(t, pair)
		next := opened.Add(identity.IdentityCacheTTL)
		open := apitest.DocumentSocketOpen(peer)
		testserver.SocketChecksResolve(t, pair.B.Served, pair.B.Clock, pair.B.Reads, opened.Add(check), next, check, open, "the document socket")
		apitest.SocketClosesAtNext(t, pair.B.Reads, next, "the document socket", open)
		testwait.Receive(t, "the document socket's close at the first check after its cookie's entry ended", peer.Connection().Ended)
		if _, err := apitest.ReplaceDocumentText(pair.B.Database, pair.B.Documents, artifactID, "written after the close", model.Actor{Kind: "user", ID: "another@d.example"}); err != nil {
			t.Fatalf("edit the document after the close: %v", err)
		}
		text, _, err := pair.B.Documents.TextWithToken(context.Background(), artifactID)
		if err != nil || !strings.Contains(text, "written after the close") {
			t.Fatalf("read the document after the close: text=%q err=%v, want the edit in the room", text, err)
		}
		if response := pair.B.Serve(t, http.MethodGet, "/api/v2/me", nil, pair.Cookie); response.Code != http.StatusUnauthorized {
			t.Fatalf("a request on B after the close: status=%d body=%s, want 401", response.Code, response.Body.String())
		}
	}
	cookie := func(pair *testserver.CheckPair) http.Header { return pair.Cookie }
	signOut := func(t *testing.T, pair *testserver.CheckPair) { pair.A.SignOut(t) }
	membershipEnds := func(t *testing.T, pair *testserver.CheckPair) { pair.EndSignInAsMembershipDoes(t) }
	revokeToken := func(id *string) func(*testing.T, *testserver.CheckPair) {
		return func(t *testing.T, pair *testserver.CheckPair) {
			if response := pair.A.Serve(t, http.MethodDelete, "/api/v2/me/agent-tokens/"+*id, nil, pair.Cookie); response.Code != http.StatusNoContent {
				t.Fatalf("revoke the token on A: status=%d body=%s", response.Code, response.Body.String())
			}
		}
	}

	t.Run("1 a sign-out closes the cookie's live socket", func(t *testing.T) {
		t.Parallel()
		liveRow(t, testserver.NewCheckPair(t, check), cookie, signOut, identity.IdentityCacheTTL, "")
	})
	t.Run("2 a sign-out closes the cookie's document socket", func(t *testing.T) {
		t.Parallel()
		documentRow(t, signOut)
	})
	t.Run("3 a sign-in Membership ends closes the cookie's live socket", func(t *testing.T) {
		t.Parallel()
		liveRow(t, testserver.NewCheckPair(t, check), cookie, membershipEnds, identity.IdentityCacheTTL, "")
	})
	t.Run("4 a sign-in Membership ends closes the cookie's document socket", func(t *testing.T) {
		t.Parallel()
		documentRow(t, membershipEnds)
	})
	t.Run("5 a revoke closes a writing personal token's live socket", func(t *testing.T) {
		t.Parallel()
		var id string
		liveRow(t, testserver.NewCheckPair(t, check), func(pair *testserver.CheckPair) http.Header {
			var secret string
			id, secret = pair.Mint(t, map[string]any{"name": "the socket's token", "scopes": []string{model.ScopePerson}})
			return apitest.WithBearer(secret)
		}, revokeToken(&id), identity.IdentityCacheTTL, "TOKEN_REVOKED")
	})
	t.Run("6 a revoke refuses a read-only personal token on B at the first request after its entry", func(t *testing.T) {
		t.Parallel()
		pair := testserver.NewCheckPair(t, check)
		id, secret := pair.Mint(t, map[string]any{"name": "the read-only token", "scopes": []string{model.ScopeRead, model.ScopePerson}})
		presented := apitest.WithBearer(secret)
		conn, response, err := apitest.DialLive(t, gws.DefaultDialer, pair.B.WsURL("/ws/live"), presented)
		if err == nil {
			_ = conn.Close()
			t.Fatal("a read-only token opened a live socket on B, want it refused 403 READ_ONLY_TOKEN before the upgrade")
		}
		if response == nil {
			t.Fatalf("a read-only token's upgrade on B: %v (no response), want 403 READ_ONLY_TOKEN", err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusForbidden || apitest.ResponseCode(t, &httptest.ResponseRecorder{Body: bytes.NewBuffer(body)}) != "READ_ONLY_TOKEN" {
			t.Fatalf("a read-only token's upgrade on B: status=%d body=%s (%v), want 403 READ_ONLY_TOKEN", response.StatusCode, body, err)
		}
		opened := pair.B.Clock.Now()
		if read := pair.B.Serve(t, http.MethodGet, "/api/v2/me", nil, presented); read.Code != http.StatusOK {
			t.Fatalf("a read on B with the read-only token: status=%d body=%s, want 200", read.Code, read.Body.String())
		}
		revokeToken(&id)(t, pair)
		pair.B.Clock.Set(opened.Add(identity.IdentityCacheTTL - time.Millisecond))
		if read := pair.B.Serve(t, http.MethodGet, "/api/v2/me", nil, presented); read.Code != http.StatusOK {
			t.Fatalf("a read on B inside its entry after the revoke on A: status=%d body=%s, want 200 from the entry", read.Code, read.Body.String())
		}
		pair.B.Clock.Set(opened.Add(identity.IdentityCacheTTL))
		if read := pair.B.Serve(t, http.MethodGet, "/api/v2/me", nil, presented); read.Code != http.StatusUnauthorized || apitest.ResponseCode(t, read) != "TOKEN_REVOKED" {
			t.Fatalf("a read on B once its entry ended: status=%d body=%s, want 401 TOKEN_REVOKED", read.Code, read.Body.String())
		}
	})
	t.Run("7 a personal token's expiry closes its live socket at the first check after it", func(t *testing.T) {
		t.Parallel()
		const life = 4 * time.Second
		database := storetest.Open(t)
		at := testserver.DatabaseNow(t, database.Pool).Add(time.Minute)
		pair := testserver.NewCheckPairOn(t, database, databaseClockAt(t, database, at), check)
		var id string
		liveRow(t, pair, func(pair *testserver.CheckPair) http.Header {
			var secret string
			id, secret = pair.Mint(t, map[string]any{"name": "the expiring token", "scopes": []string{model.ScopePerson}, "expires_at": at.Add(life).Format(time.RFC3339Nano)})
			return apitest.WithBearer(secret)
		}, func(t *testing.T, pair *testserver.CheckPair) {
			setTokenExpiry(t, pair.Database, tokenKinds[0], id, at)
		}, life, "TOKEN_EXPIRED")
	})
	t.Run("8 a broker token the broker stops holding live closes its live socket", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		rig := testserver.NewDocumentSocketTokenRig(t, check, fake)
		caller := testserver.NewBrokerCaller(t)
		const token = "a-token-the-broker-stops-holding-live"
		rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
		client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+"/ws/live",
			apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, "/ws/live", token, nil))).Read()
		rig.Broker.Says(token, ciphertoken.Introspection{Active: false})

		hold := apitest.BrokerAnswerHolds()
		next := opened.Add(hold)
		testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, opened.Add(check), next, check, testserver.LiveSocketOpen(client), "the broker token's live socket")
		apitest.SocketClosesAtNext(t, rig.VerifierClock, next, "the broker token's live socket", testserver.LiveSocketOpen(client))
		if closed := client.CloseError(t); closed.Code != gws.ClosePolicyViolation {
			t.Fatalf("the broker token's live socket closed with %d %q, want 1008", closed.Code, closed.Text)
		}
		response := httptest.NewRecorder()
		rig.Api.ServeHTTP(response, caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
		if response.Code != http.StatusUnauthorized || apitest.ResponseCode(t, response) != "BROKER_TOKEN_NOT_ACTIVE" {
			t.Fatalf("a request after the close: status=%d body=%s, want 401 BROKER_TOKEN_NOT_ACTIVE", response.Code, response.Body.String())
		}
	})
	t.Run("9 a cookie's live socket stays open across 20 checks reading its entry", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		personCookie := apitest.SeedCheckCookie(t, database)
		process := testserver.NewCheckProcess(t, database, check)
		opened := process.Clock.Now()
		client := process.OpenLive(t, personCookie)
		since := process.Counter.Mark()
		testserver.SocketChecksResolve(t, process.Served, process.Clock, process.Reads, opened.Add(check), opened.Add(22*check), check, testserver.LiveSocketOpen(client), "the cookie's live socket")
		requireKept(t, "20 checks of the cookie's live socket read its session", process.Counter.Count(since, apitest.ActorReadText, apitest.CheckPerson), 20, identity.IdentityCacheTTL, check)
		client.SentNothingUnread(t, "the cookie's live socket across its checks")
	})
	t.Run("9a a personal token's live socket stays open across 20 checks reading its entry", func(t *testing.T) {
		t.Parallel()
		pair := testserver.NewCheckPair(t, check)
		_, secret := pair.Mint(t, map[string]any{"name": "the socket's token", "scopes": []string{model.ScopePerson}})
		hash := sha256.Sum256([]byte(secret))
		opened := pair.B.Clock.Now()
		client := pair.B.OpenLive(t, apitest.WithBearer(secret))
		since := pair.B.Counter.Mark()
		testserver.SocketChecksResolve(t, pair.B.Served, pair.B.Clock, pair.B.Reads, opened.Add(check), opened.Add(22*check), check, testserver.LiveSocketOpen(client), "the personal token's live socket")
		requireKept(t, "20 checks of the personal token's live socket looked the token up", pair.B.Counter.Count(since, tokenRead, fmt.Sprint(hash[:])), 20, identity.IdentityCacheTTL, check)
		client.SentNothingUnread(t, "the personal token's live socket across its checks")
	})
	t.Run("9b a broker token's live socket stays open across 20 checks reading its kept answer", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		rig := testserver.NewDocumentSocketTokenRig(t, check, fake)
		caller := testserver.NewBrokerCaller(t)
		const token = "a-token-the-broker-holds-live"
		rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
		client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+"/ws/live",
			apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, "/ws/live", token, nil))).Read()
		socket := registeredLiveSocket(t, rig)
		asked := rig.Broker.Count()
		brokerChecksWhileOpen(t, fake, rig, socket, opened.Add(check), opened.Add(apitest.BrokerAnswerHolds()), 21, check, client.Open, "the broker token's live socket")
		requireKept(t, "20 checks of the broker token's live socket asked the broker", int(rig.Broker.Count()-asked), 20, apitest.BrokerAnswerHolds(), check)
		client.SentNothingUnread(t, "the broker token's live socket across its checks")
	})
	t.Run("10 a sign-out leaves the cookie's live socket open 10 seconds under a 15-second check", func(t *testing.T) {
		t.Parallel()
		const long = 15 * time.Second
		pair := testserver.NewCheckPair(t, long)
		opened := pair.B.Clock.Now()
		client := pair.B.OpenLive(t, pair.Cookie)
		pair.A.SignOut(t)
		apitest.AwaitArmedAt(t, pair.B.Clock, "the socket's first check", opened.Add(long))
		pair.B.Clock.Set(opened.Add(10 * time.Second))
		client.SentNothingUnread(t, "the cookie's live socket 10 seconds after the sign-out under a 15-second check")
		pair.B.Clock.Set(opened.Add(long))
		if closed := client.CloseError(t); closed.Code != gws.ClosePolicyViolation {
			t.Fatalf("the live socket closed with %d %q at its 15-second check, want 1008", closed.Code, closed.Text)
		}
	})
}

func strangerAtTheSocketsAddress(t *testing.T, rig *testserver.DocumentSocketTokenRig) func(token string) *httptest.ResponseRecorder {
	t.Helper()
	stranger := testserver.NewBrokerCaller(t)
	return func(token string) *httptest.ResponseRecorder {
		request := stranger.Presenting(t, http.MethodGet, "/api/v2/me", token, nil)
		request.RemoteAddr = "127.0.0.1:40001"
		response := httptest.NewRecorder()
		rig.Api.ServeHTTP(response, request)
		return response
	}
}

func TestTheSocketCheckSpendsNoAddressBucket(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(options *ciphertoken.Options) {
		options.AddressLimit = ratelimit.Limit{Every: time.Hour, Burst: 1}
	}))
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-socket-outlives-an-empty-bucket"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+"/ws/live",
		apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, "/ws/live", token, nil))).Read()

	stranger := strangerAtTheSocketsAddress(t, rig)
	if response := stranger("a-stranger's-token-1"); response.Code != http.StatusUnauthorized || apitest.ResponseCode(t, response) != "BROKER_TOKEN_NOT_ACTIVE" {
		t.Fatalf("the stranger's first token: status=%d body=%s, want 401 BROKER_TOKEN_NOT_ACTIVE, asked of the broker", response.Code, response.Body.String())
	}
	if response := stranger("a-stranger's-token-2"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("the stranger's second token: status=%d body=%s, want 429: the bucket is empty", response.Code, response.Body.String())
	}
	socket := registeredLiveSocket(t, rig)
	asked := rig.Broker.Count()
	brokerChecksWhileOpen(t, fake, rig, socket, opened.Add(check), opened.Add(apitest.BrokerAnswerHolds()), 101, check, client.Open, "the broker token's live socket beside an empty bucket")
	requireKept(t, "100 checks asked the broker", int(rig.Broker.Count()-asked), 100, apitest.BrokerAnswerHolds(), check)
	if response := stranger("a-stranger's-token-3"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("the stranger's third token after 100 checks: status=%d body=%s, want 429: the checks took nothing from the bucket and gave nothing back", response.Code, response.Body.String())
	}
}

func socketCheckWaitsOnAFlight() bool {
	return len(goroutinetest.ParkedIn("select", "ciphertoken.(*Verifier).LiveKeptUntil(", "core.(*Server).CallerStillResolves(")) > 0
}

//nolint:paralleltest // the row reads every goroutine of the process (socketCheckWaitsOnAFlight), and another test's socket check waiting on a flight would read as this one's.
func TestASocketCheckJoinedToARateLimitedRequestGetsTheBrokersAnswer(t *testing.T) {
	const check = time.Second
	fake := clocktest.New(time.Now())
	cacheClock := &apitest.VerifierClock{Fake: clocktest.New(fake.Now())}
	opened := fake.Now()
	var holdNext atomic.Bool
	atAddress, letGo := make(chan struct{}, 1), make(chan struct{})
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
		o.AddressLimit = ratelimit.Limit{Every: time.Hour, Burst: 1}
		o.Now = cacheClock.Now
		address := o.Address
		o.Address = func(r *http.Request) string {
			if holdNext.CompareAndSwap(true, false) {
				atAddress <- struct{}{}
				<-letGo
			}
			return address(r)
		}
	}))
	release := sync.OnceFunc(func() { close(letGo) })
	testcleanup.Add(t, release)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-check-joins-a-refused-request"
	rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, opened))
	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+"/ws/live",
		apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, "/ws/live", token, nil))).Read()
	socket := registeredLiveSocket(t, rig)
	stranger := strangerAtTheSocketsAddress(t, rig)
	if response := stranger("a-stranger's-token-1"); response.Code != http.StatusUnauthorized || apitest.ResponseCode(t, response) != "BROKER_TOKEN_NOT_ACTIVE" {
		t.Fatalf("the stranger's first token: status=%d body=%s, want 401 BROKER_TOKEN_NOT_ACTIVE, asked of the broker", response.Code, response.Body.String())
	}
	if response := stranger("a-stranger's-token-2"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("the stranger's second token: status=%d body=%s, want 429: the bucket is empty", response.Code, response.Body.String())
	}

	keptEnd := opened.Add(apitest.BrokerAnswerHolds())
	for at := opened.Add(check); at.Before(keptEnd); at = at.Add(check) {
		apitest.AwaitArmedAt(t, fake, "the socket's check that reads the kept answer", at)
		checked := api.ServerHeartbeatChecksForTest(rig.Served).Load()
		cacheClock.Fake.Set(at)
		fake.Set(at)
		apitest.WaitUntil(t, "the socket's check that reads the kept answer to return", func() bool {
			return api.ServerHeartbeatChecksForTest(rig.Served).Load() > checked
		})
	}
	asked := rig.Broker.Count()

	cacheClock.Fake.Set(keptEnd)
	holdNext.Store(true)
	request := caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil)
	request.RemoteAddr = "127.0.0.1:40001"
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.Api.ServeHTTP(response, request)
		answered <- response
	}()
	testwait.Receive(t, "the request to open the token's flight and reach the address bucket", atAddress)

	apitest.AwaitArmedAt(t, fake, "the socket's check at the kept answer's end", keptEnd)
	fake.Set(keptEnd)
	apitest.WaitUntil(t, "the socket's check at the kept answer's end to wait on the request's flight", socketCheckWaitsOnAFlight)
	release()

	if response := testwait.Receive(t, "the request to be answered once let go", answered); response.Code != http.StatusTooManyRequests || apitest.ResponseCode(t, response) != "BROKER_TOKEN_RATE_LIMITED" {
		t.Fatalf("the request from the emptied address: status=%d body=%s, want 429 BROKER_TOKEN_RATE_LIMITED", response.Code, response.Body.String())
	}
	awaitSocketKeptEnd(t, socket, keptEnd.Add(apitest.BrokerAnswerHolds()), "the socket's check to take the broker's answer once the flight it joined was refused at the bucket")
	if apitest.Ended(core.LiveSocketCtxForTest(socket).Done()) {
		code, _ := client.CloseCode(t)
		t.Fatalf("the socket closed with %d once the request's flight its check joined was refused at the bucket, want it open with the broker's answer", code)
	}
	if got := rig.Broker.Count() - asked; got != 1 {
		t.Fatalf("the refused request and the socket's check brought the broker %d introspections, want 1: the check's own", got)
	}
}

func TestTheStreamHeartbeatStaysFifteenSecondsBesideAOneSecondCheck(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	checks, pings := clocktest.New(start), clocktest.New(start)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Clock: checks, LiveSocketClock: clocktest.Held(), LiveSocketPingClock: pings}, nil)
	check := api.ServerDepsForTest(rig.Served).CredentialCheck
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	firstPing := start.Add(core.DefaultStreamHeartbeatForTest)
	pings.AwaitArmedAt(t, "the socket's first ping", firstPing)
	testserver.SocketChecksResolve(t, rig.Served, checks, nil, start.Add(check), start.Add(16*check), check, testserver.LiveSocketOpen(client), "the socket")
	client.SentNothingUnread(t, "the socket across fifteen checks inside its first heartbeat")
	if armed := pings.Armed(); !slices.ContainsFunc(armed, firstPing.Equal) {
		t.Fatalf("after fifteen checks the ping clock holds %v, want the first ping still armed at %s", armed, firstPing)
	}
	pings.Set(firstPing)
	if data := client.Take(t, "the heartbeat at fifteen seconds"); string(data) != `{"type":"heartbeat"}` {
		t.Fatalf("the socket's first frame = %s, want its heartbeat", data)
	}
}

type pickState int

const (
	pickIdle pickState = iota
	pickTaken
)

type pickHold struct {
	armed  atomic.Bool
	held   chan pickState
	resume chan struct{}
	done   chan struct{}
}

func newPickHold(t *testing.T) *pickHold {
	hold := &pickHold{held: make(chan pickState), resume: make(chan struct{}), done: make(chan struct{})}
	testcleanup.Add(t, func() { close(hold.done) })
	return hold
}

func (h *pickHold) beforePick(socket *core.LiveSocketForTest, takesStream bool) {
	var state pickState
	switch {
	case takesStream && len((*core.LiveSocketStreamForTest(socket))) == 0 && len(core.LiveSocketQueueForTest(socket)) == 0:
		state = pickIdle
	case !takesStream && len((*core.LiveSocketStreamForTest(socket))) == 0 && len(core.LiveSocketQueueForTest(socket)) > 0:
		state = pickTaken
	default:
		return
	}
	if !h.armed.CompareAndSwap(true, false) {
		return
	}
	select {
	case h.held <- state:
	case <-h.done:
		return
	}
	select {
	case <-h.resume:
	case <-h.done:
	}
}

func (h *pickHold) holdNext() { h.armed.Store(true) }

func (h *pickHold) WaitHeld(t *testing.T) pickState {
	t.Helper()
	return testwait.Receive(t, "the writer held at its pick", h.held)
}

func (h *pickHold) Release() { h.resume <- struct{}{} }

type slowIntrospectTransport struct {
	asked   atomic.Int64
	mu      sync.Mutex
	holding bool
	started chan struct{}
	release chan struct{}
	failErr error
}

func (tr *slowIntrospectTransport) Hold(t *testing.T) (started <-chan struct{}, release func()) {
	t.Helper()
	ch := make(chan struct{}, 8)
	rel := make(chan struct{})
	tr.mu.Lock()
	tr.holding = true
	tr.started = ch
	tr.release = rel
	tr.mu.Unlock()
	release = sync.OnceFunc(func() {
		tr.mu.Lock()
		tr.holding = false
		tr.mu.Unlock()
		close(rel)
	})
	testcleanup.Add(t, release)
	return ch, release
}

func (tr *slowIntrospectTransport) FailWith(err error) {
	tr.mu.Lock()
	tr.failErr = err
	tr.mu.Unlock()
}

func (tr *slowIntrospectTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	tr.asked.Add(1)
	tr.mu.Lock()
	holding, started, release := tr.holding, tr.started, tr.release
	tr.mu.Unlock()
	if holding {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	tr.mu.Lock()
	failErr := tr.failErr
	tr.mu.Unlock()
	if failErr != nil {
		return nil, failErr
	}
	return http.DefaultTransport.RoundTrip(r)
}

type heldUpgrade struct {
	answered chan struct{}
	conn     *gws.Conn
	response *http.Response
	err      error
}

func dialHeld(t *testing.T, url string, header http.Header) *heldUpgrade {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	dialer := *gws.DefaultDialer
	dialer.HandshakeTimeout = 0
	dialer.NetDialContext = func(dialCtx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(dialCtx, network, address)
		if err == nil {
			context.AfterFunc(ctx, func() { _ = conn.Close() })
		}
		return conn, err
	}
	upgrade := &heldUpgrade{answered: make(chan struct{})}
	go func() {
		defer close(upgrade.answered)
		upgrade.conn, upgrade.response, upgrade.err = dialer.DialContext(ctx, url, header)
	}()
	testcleanup.Add(t, func() {
		stop()
		testwait.Receive(t, "the held upgrade's dial to return once the test ended", upgrade.answered)
	})
	return upgrade
}

func (u *heldUpgrade) Answer() string {
	if u.response == nil {
		return "no response"
	}
	body, _ := io.ReadAll(u.response.Body)
	return u.response.Status + " " + strings.TrimSpace(string(body))
}

func TestABrokerTokensLiveSocketCheckIsBoundedAfterItsKeptAnswerEnds(t *testing.T) {
	t.Parallel()
	const check = time.Second

	openSocket := func(t *testing.T, rig *testserver.DocumentSocketTokenRig, caller *testserver.BrokerCaller, token string) (*testserver.SocketClient, *core.LiveSocketForTest) {
		t.Helper()
		presented := caller.Presenting(t, http.MethodGet, "/ws/live", token, nil)
		client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+"/ws/live",
			apitest.PresentedHeaders(presented)).Read()
		var socket *core.LiveSocketForTest
		apitest.WaitUntil(t, "the live socket to register", func() bool {
			all := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(rig.Served))
			if len(all) == 1 {
				socket = all[0]
				return true
			}
			return false
		})
		return client, socket
	}

	t.Run("slow broker past 1 s after kept end delivers no frame after the deadline and closes with reopen", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		transport := &slowIntrospectTransport{}
		rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
			o.HTTP = &http.Client{Transport: transport}
		}))
		writer := newPickHold(t)
		(*api.ServerLiveWriterBeforePickForTest(rig.Served)) = writer.beforePick
		caller := testserver.NewBrokerCaller(t)
		const token = "a-token-whose-broker-stalls-past-the-deadline"
		rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, opened))
		client, socket := openSocket(t, rig, caller, token)
		askedAtOpen := rig.Broker.Count()
		keptEnd := opened.Add(apitest.BrokerAnswerHolds())
		testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, opened.Add(check), keptEnd, check, testserver.LiveSocketOpen(client), "the broker token's live socket")
		started, release := transport.Hold(t)
		fake.Set(keptEnd)
		testwait.Receive(t, "the broker introspection to enter the slow broker stand-in", started)

		fake.Set(keptEnd.Add(500 * time.Millisecond))
		writer.holdNext()
		if !socket.Send(core.LiveRefusalForTest("inside", apicode.InvalidFrame, "inside the grace second")) {
			t.Fatal("the socket refused a frame inside the second after the kept answer ended")
		}
		if state := writer.WaitHeld(t); state == pickTaken || len(core.LiveSocketQueueForTest(socket)) > 0 {
			t.Logf("the writer was held at %d before it took \"inside\", and is held again at the pick after it", state)
			writer.holdNext()
			writer.Release()
			if after := writer.WaitHeld(t); after != pickIdle || len(core.LiveSocketQueueForTest(socket)) != 0 {
				t.Fatalf("the writer was held at %d with %d frames queued, want its idle pick after \"inside\" with none queued",
					after, len(core.LiveSocketQueueForTest(socket)))
			}
		}
		client.Refusal(t, "inside", "INVALID_FRAME")

		writer.holdNext()
		if !socket.Send(core.LiveRefusalForTest("wake", apicode.InvalidFrame, "wake before deadline")) {
			t.Fatal("the socket refused the wake frame")
		}
		writer.Release()
		client.Refusal(t, "wake", "INVALID_FRAME")
		if state := writer.WaitHeld(t); state != pickIdle || len(core.LiveSocketQueueForTest(socket)) != 0 {
			t.Fatalf("after \"wake\" the writer was held at %d with %d frames queued, want its idle pick with none queued",
				state, len(core.LiveSocketQueueForTest(socket)))
		}
		fake.Set(keptEnd.Add(check))
		testwait.Receive(t, "the socket's context to end at keptEnd + 1 s while the broker is held", core.LiveSocketCtxForTest(socket).Done())
		if got := rig.Broker.Count() - askedAtOpen; got != 0 {
			t.Fatalf("the slow broker stand-in had already answered %d times before the close, want 0 (still held)", got)
		}
		socket.Send(core.LiveRefusalForTest("late", apicode.InvalidFrame, "queued after keptEnd + 1 s"))
		writer.Release()
		if code, messages := client.CloseCode(t); code != gws.CloseTryAgainLater || messages != 0 {
			t.Fatalf("slow broker past 1 s closed with %d after %d frames, want %d after 0 frames",
				code, messages, gws.CloseTryAgainLater)
		}

		release()
		asked := askedAtOpen + 1
		apitest.WaitUntil(t, "the socket check's introspection to reach the broker once released", func() bool {
			return rig.Broker.Count() == asked
		})
		rec := httptest.NewRecorder()
		rig.Api.ServeHTTP(rec, caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("the next request on the token: status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
		if got := rig.Broker.Count(); got != asked {
			t.Fatalf("the next request on the token brought the broker to %d introspections, want %d: it reads the answer the check's flight kept",
				got, asked)
		}
	})

	t.Run("slow broker in another request's singleflight closes at kept end + 1 s without waiting", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		cacheClock := &apitest.VerifierClock{Fake: clocktest.New(fake.Now())}
		opened := fake.Now()
		transport := &slowIntrospectTransport{}
		rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
			o.HTTP = &http.Client{Transport: transport}
			o.Now = cacheClock.Now
		}))
		caller := testserver.NewBrokerCaller(t)
		const token = "a-token-whose-flight-belongs-to-another-request"
		rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, opened))
		client, socket := openSocket(t, rig, caller, token)
		askedBefore := rig.Broker.Count()
		keptEnd := opened.Add(apitest.BrokerAnswerHolds())

		for at := opened.Add(check); at.Before(keptEnd); at = at.Add(check) {
			apitest.AwaitArmedAt(t, fake, "the socket's cache-hit check", at)
			checked := api.ServerHeartbeatChecksForTest(rig.Served).Load()
			cacheClock.Fake.Set(at)
			fake.Set(at)
			apitest.WaitUntil(t, "the socket's cache-hit check to return", func() bool {
				return api.ServerHeartbeatChecksForTest(rig.Served).Load() > checked
			})
		}

		started, release := transport.Hold(t)
		cacheClock.Fake.Set(keptEnd)
		whoamiDone := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			rec := httptest.NewRecorder()
			rig.Api.ServeHTTP(rec, caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
			whoamiDone <- rec
		}()
		testwait.Receive(t, "the other request's introspection to enter the slow broker stand-in", started)

		apitest.AwaitArmedAt(t, fake, "the socket's check at keptEnd", keptEnd)
		beforeReads := cacheClock.Reads.Load()
		fake.Set(keptEnd)
		apitest.WaitUntil(t, "the socket's check at keptEnd to miss the cache and join the flight", func() bool {
			return cacheClock.Reads.Load() > beforeReads
		})

		fake.Set(keptEnd.Add(check))
		testwait.Receive(t, "the socket's context to end at keptEnd + 1 s while the other request's flight is held", core.LiveSocketCtxForTest(socket).Done())
		if code, messages := client.CloseCode(t); code != gws.CloseTryAgainLater || messages != 0 {
			t.Fatalf("joined slow flight closed with %d after %d frames, want %d after 0 frames",
				code, messages, gws.CloseTryAgainLater)
		}
		select {
		case rec := <-whoamiDone:
			t.Fatalf("the other request returned early (%d) while the broker stand-in was still held", rec.Code)
		default:
		}
		release()
		rec := testwait.Receive(t, "the other request to finish once the broker answers", whoamiDone)
		if rec.Code != http.StatusOK {
			t.Fatalf("the other request after release: status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
		if got := rig.Broker.Count() - askedBefore; got != 1 {
			t.Fatalf("joined flight sent %d introspections to the broker, want 1", got)
		}
	})

	t.Run("not-live inside the second closes as a revoke (1008)", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		transport := &slowIntrospectTransport{}
		rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
			o.HTTP = &http.Client{Transport: transport}
		}))
		caller := testserver.NewBrokerCaller(t)
		const token = "a-token-revoked-inside-the-second"
		rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, opened))
		client, _ := openSocket(t, rig, caller, token)
		keptEnd := opened.Add(apitest.BrokerAnswerHolds())

		testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, opened.Add(check), keptEnd, check, testserver.LiveSocketOpen(client), "the broker token's live socket")
		rig.Broker.Says(token, ciphertoken.Introspection{Active: false})
		started, release := transport.Hold(t)
		fake.Set(keptEnd)
		testwait.Receive(t, "the introspection to reach the broker stand-in", started)

		fake.Set(keptEnd.Add(500 * time.Millisecond))
		release()
		if closed := client.CloseError(t); closed.Code != gws.ClosePolicyViolation {
			t.Fatalf("not-live inside the second closed with %d %q, want 1008", closed.Code, closed.Text)
		}
	})

	t.Run("live inside the second keeps the socket open and starts the next deadline from the new kept end", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		transport := &slowIntrospectTransport{}
		rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
			o.HTTP = &http.Client{Transport: transport}
		}))
		caller := testserver.NewBrokerCaller(t)
		const token = "a-token-renewed-inside-the-second"
		rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, opened))
		client, socket := openSocket(t, rig, caller, token)
		keptEnd := opened.Add(apitest.BrokerAnswerHolds())

		testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, opened.Add(check), keptEnd, check, testserver.LiveSocketOpen(client), "the broker token's live socket")
		started, release := transport.Hold(t)
		fake.Set(keptEnd)
		testwait.Receive(t, "the first renewal introspection to reach the broker stand-in", started)

		renewedAt := keptEnd.Add(500 * time.Millisecond)
		nextKeptEnd := keptEnd.Add(apitest.BrokerAnswerHolds())
		fake.Set(renewedAt)
		release()
		awaitSocketKeptEnd(t, socket, nextKeptEnd, "the renewed live answer to reach the socket's check")
		if !socket.Send(core.LiveRefusalForTest("still-open", apicode.InvalidFrame, "after live renewal")) {
			t.Fatal("the socket closed after a live answer arrived inside the second")
		}
		client.Refusal(t, "still-open", "INVALID_FRAME")

		lastHit := nextKeptEnd.Add(-check)
		testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, keptEnd.Add(check), lastHit, check, testserver.LiveSocketOpen(client), "the broker token's live socket")
		beforeReads := rig.VerifierClock.Reads.Load()
		fake.Set(lastHit)
		apitest.WaitUntil(t, "the check before the renewed kept answer's end to read the renewed cache entry", func() bool {
			return rig.VerifierClock.Reads.Load() > beforeReads
		})
		started2, _ := transport.Hold(t)
		apitest.AwaitArmedAt(t, fake, "the check at the renewed kept answer's end", nextKeptEnd)
		fake.Set(nextKeptEnd)
		testwait.Receive(t, "the second renewal introspection to reach the slow broker stand-in", started2)
		fake.Set(nextKeptEnd.Add(check))
		testwait.Receive(t, "the socket's context to end at the renewed kept end + 1 s while the broker is held", core.LiveSocketCtxForTest(socket).Done())
		if code, messages := client.CloseCode(t); code != gws.CloseTryAgainLater || messages != 0 {
			t.Fatalf("second slow introspection closed with %d after %d frames, want %d after 0 frames",
				code, messages, gws.CloseTryAgainLater)
		}
	})

	t.Run("unreachable broker closes with reopen", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		transport := &slowIntrospectTransport{}
		rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
			o.HTTP = &http.Client{Transport: transport}
		}))
		caller := testserver.NewBrokerCaller(t)
		const token = "a-token-whose-broker-is-unreachable"
		rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, opened))
		client, _ := openSocket(t, rig, caller, token)
		keptEnd := opened.Add(apitest.BrokerAnswerHolds())

		testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, opened.Add(check), keptEnd, check, testserver.LiveSocketOpen(client), "the broker token's live socket")
		transport.FailWith(io.ErrUnexpectedEOF)
		fake.Set(keptEnd)
		if closed := client.CloseError(t); closed.Code != gws.CloseTryAgainLater {
			t.Fatalf("unreachable broker closed with %d %q, want %d", closed.Code, closed.Text, gws.CloseTryAgainLater)
		}
	})

	t.Run("slow broker past 2 s at the upgrade admits it and its first check falls one check after", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		transport := &slowIntrospectTransport{}
		rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
			o.HTTP = &http.Client{Transport: transport}
		}))
		caller := testserver.NewBrokerCaller(t)
		const token = "a-token-whose-broker-stalls-at-the-upgrade"
		rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, opened))

		started, release := transport.Hold(t)
		upgrade := dialHeld(t, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+"/ws/live",
			apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, "/ws/live", token, nil)))
		testwait.Receive(t, "the upgrade's introspection to enter the slow broker stand-in", started)

		answeredAt := opened.Add(2*check + check/2)
		dueByThen := func(at time.Time) bool { return !at.After(answeredAt) }
		apitest.WaitUntil(t, "the socket's checks to wait for the upgrade's resolution, or a check armed before it", func() bool {
			return api.ServerLiveChecksAwaitingUpgradeForTest(rig.Served).Load() > 0 || slices.ContainsFunc(fake.Armed(), dueByThen)
		})
		if armed, moved := fake.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
			return answeredAt, !slices.ContainsFunc(armed, dueByThen)
		}); !moved {
			t.Fatalf("a check of the socket is armed (%v) while its upgrade's verification still waits for the broker, want none before the upgrade is answered", armed)
		}

		release()
		testwait.Receive(t, "the server's answer to the upgrade once the broker answers", upgrade.answered)
		if upgrade.err != nil {
			t.Fatalf("the upgrade the broker held past 2 s was answered %s (%v), want 101: no check of its socket may end it while its verification waits for the broker", upgrade.Answer(), upgrade.err)
		}
		client := testserver.NewSocketClient(upgrade.conn).Read()
		socket := registeredLiveSocket(t, rig)
		if !socket.Send(core.LiveRefusalForTest("admitted", apicode.InvalidFrame, "after the held upgrade")) {
			t.Fatal("the socket admitted after the held upgrade refused a frame")
		}
		client.Refusal(t, "admitted", "INVALID_FRAME")

		keptEnd := opened.Add(apitest.BrokerAnswerHolds())
		awaitSocketKeptEnd(t, socket, keptEnd, "the kept answer the upgrade's verification left")

		first := answeredAt.Add(check)
		aged := answeredAt.Add(contracts.LiveSocketMinAge)
		armed := testwait.Until(t, "the socket's first check armed, before its age at "+aged.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
			armed := fake.Armed()
			return armed, len(armed) > 0 && armed[0].Before(aged)
		})
		if !armed[0].Equal(first) {
			t.Fatalf("the socket's first check is armed for %s, want %s, one check after the upgrade's verification returned (deadlines armed: %v)",
				armed[0].Format(time.RFC3339Nano), first.Format(time.RFC3339Nano), armed)
		}
		asked := rig.Broker.Count()
		testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, first, first.Add(check), check, testserver.LiveSocketOpen(client), "the broker token's live socket")
		if got := rig.Broker.Count(); got != asked {
			t.Fatalf("the socket's first check brought the broker to %d introspections, want %d: it reads the answer the upgrade left", got, asked)
		}

		lastBefore := first
		for lastBefore.Add(check).Before(keptEnd) {
			lastBefore = lastBefore.Add(check)
		}
		testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, first.Add(check), lastBefore, check, testserver.LiveSocketOpen(client), "the broker token's live socket")
		beforeReads := rig.VerifierClock.Reads.Load()
		fake.Set(lastBefore)
		apitest.WaitUntil(t, "the check before the kept answer's end to read the kept answer", func() bool {
			return rig.VerifierClock.Reads.Load() > beforeReads
		})
		apitest.AwaitArmedAt(t, fake, "the socket's check at its kept answer's end, between two checks", keptEnd)
	})
}

func TestARequestJoinedToASocketChecksIntrospectionGetsTheBrokersAnswer(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	transport := &slowIntrospectTransport{}
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: transport}
	}))
	(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-socket-check-opens-the-flight"
	rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, opened))
	presented := caller.Presenting(t, http.MethodGet, "/ws/live", token, nil)
	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+"/ws/live",
		apitest.PresentedHeaders(presented)).Read()
	var socket *core.LiveSocketForTest
	apitest.WaitUntil(t, "the live socket to register", func() bool {
		all := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(rig.Served))
		if len(all) == 1 {
			socket = all[0]
			return true
		}
		return false
	})
	askedBefore := rig.Broker.Count()
	keptEnd := opened.Add(apitest.BrokerAnswerHolds())
	testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, opened.Add(check), keptEnd, check, testserver.LiveSocketOpen(client), "the broker token's live socket")

	started, release := transport.Hold(t)
	fake.Set(keptEnd)
	testwait.Receive(t, "the socket check's introspection to enter the slow broker stand-in", started)

	whoami := caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil)
	beforeReads := rig.VerifierClock.Reads.Load()
	whoamiDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		rig.Api.ServeHTTP(rec, whoami)
		whoamiDone <- rec
	}()
	apitest.WaitUntil(t, "the request to miss the verifier's cache and join the socket check's flight", func() bool {
		return rig.VerifierClock.Reads.Load() > beforeReads
	})

	fake.Set(keptEnd.Add(check))
	testwait.Receive(t, "the socket's context to end at the kept answer's end + 1 s while the broker is held", core.LiveSocketCtxForTest(socket).Done())
	if code, messages := client.CloseCode(t); code != gws.CloseTryAgainLater || messages != 0 {
		t.Fatalf("the socket closed with %d after %d frames, want %d after 0 frames", code, messages, gws.CloseTryAgainLater)
	}
	select {
	case rec := <-whoamiDone:
		t.Fatalf("the request joined to the socket check's introspection was answered %d %s when the check's deadline passed, want it to wait for the broker's answer", rec.Code, rec.Body.String())
	default:
	}

	release()
	rec := testwait.Receive(t, "the joined request to be answered once the broker answers", whoamiDone)
	if rec.Code != http.StatusOK {
		t.Fatalf("the request joined to the socket check's introspection: status=%d body=%s, want 200, the broker's live answer", rec.Code, rec.Body.String())
	}
	if got := rig.Broker.Count() - askedBefore; got != 1 {
		t.Fatalf("the socket check and the joined request sent %d introspections to the broker, want 1", got)
	}
}

// A broker token's live socket whose check reads the verifier's kept answer before that answer's
// end U and returns after it checks once more at once: the end it took has passed when it
// returns, and the next check on the interval would find the answer gone with almost none of its
// deadline (brokerTokenStillLive: U plus CredentialCheck) left for the broker. The checks fall
// half a second off U's whole seconds: a request on the token half a second before the open
// leaves the answer the upgrade reads, kept until U, so the checks fall at U - 0.5 s and
// U + 0.5 s. The check at U - 0.5 s reads the kept answer and is held before it returns (a
// stand-in for the check that waits once brokerTokenStillLive has answered), while the fake moves
// to U. With the clock still at U, that check and one more return, the second having asked the
// broker, whose fresh answer moves the socket's kept end to U plus that answer's validity, and the
// check after is armed at U + 1 s.
//
// Control: a wake at the kept end only while that end is still to come (until.After(now)) arms
// the next check at U + 0.5 s, and the row gives up waiting for the fresh kept end.
func TestABrokerSocketWhoseKeptAnswerEndsDuringACheckIsCheckedAtOnceOnce(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	warmed := fake.Now()
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake)
	entered, letGo := make(chan struct{}), make(chan struct{})
	var holdNext atomic.Bool
	(*api.ServerBrokerTokenCheckForTest(rig.Served)) = func(r *http.Request) error {
		err := api.ServerBrokerTokenStillLiveForTest(rig.Served, r)
		if holdNext.CompareAndSwap(true, false) {
			close(entered)
			<-letGo
		}
		return err
	}
	release := sync.OnceFunc(func() { close(letGo) })
	testcleanup.Add(t, release)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-kept-answer-ends-during-a-check"
	rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, warmed))
	rig.LeaveAnswerKept(t, caller, token)
	kept := warmed.Add(apitest.BrokerAnswerHolds())
	opened := warmed.Add(check / 2)
	fake.Set(opened)
	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+"/ws/live",
		apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, "/ws/live", token, nil))).Read()
	socket := registeredLiveSocket(t, rig)
	awaitSocketKeptEnd(t, socket, kept, "the kept end the upgrade read")
	held := kept.Add(-check / 2)
	testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, opened.Add(check), held, check, testserver.LiveSocketOpen(client), "the broker token's live socket")

	checked, asked := api.ServerHeartbeatChecksForTest(rig.Served).Load(), rig.Broker.Count()
	holdNext.Store(true)
	fake.Set(held)
	testwait.Receive(t, "the check half a check before the kept end to read the kept answer", entered)
	fake.Set(kept)
	release()
	awaitSocketKeptEnd(t, socket, kept.Add(apitest.BrokerAnswerHolds()), "the check at the kept end to take the broker's fresh answer")
	if apitest.Ended(core.LiveSocketCtxForTest(socket).Done()) {
		t.Fatalf("the live socket ended (%v) at its kept end, want it open on the broker's fresh answer", context.Cause(core.LiveSocketCtxForTest(socket)))
	}
	testserver.ChecksReturnAlone(t, rig.Served, "the held check and the one at the kept end to return", checked, 2)
	apitest.AwaitArmedAt(t, fake, "the check one check after the kept end", kept.Add(check))
	if got := api.ServerHeartbeatChecksForTest(rig.Served).Load() - checked; got != 2 {
		t.Fatalf("%d checks returned with the clock at the kept end, want 2: the held one and one at once after it", got)
	}
	if got := rig.Broker.Count() - asked; got != 1 {
		t.Fatalf("the checks around the kept end sent %d introspections to the broker, want 1", got)
	}
	if !client.Open() {
		t.Fatalf("the page's live socket closed at its kept end: %v", client.Err)
	}
}

// A broker token's live socket whose kept end no check refreshes checks once at that end,
// then one CredentialCheck after the server's observed start, without an immediate wake loop.
// A request warms the kept answer before the socket opens three quarters of a check before
// that end, so the initial timer differs from the kept-end wake the row awaits.
// serverReadsAhead puts the observed start a quarter check later.
// Control: an unconditional wake at a past kept end arms at that observed start, not an interval
// after it, and fails the exact timer assertion.
func TestABrokerSocketWhoseKeptEndNoCheckRefreshesIsCheckedOnceNotInASpin(t *testing.T) {
	t.Parallel()
	const check = time.Second
	const ahead = check / 4
	fake := clocktest.New(time.Now())
	warmed := fake.Now()
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake, serverReadsAhead(ahead))
	var asked atomic.Int64
	(*api.ServerBrokerTokenCheckForTest(rig.Served)) = func(*http.Request) error {
		asked.Add(1)
		return nil
	}
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-kept-end-no-check-refreshes"
	rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, warmed))
	rig.LeaveAnswerKept(t, caller, token)
	kept := warmed.Add(apitest.BrokerAnswerHolds())
	fake.Set(kept.Add(-3 * check / 4))
	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+"/ws/live",
		apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, "/ws/live", token, nil))).Read()
	socket := registeredLiveSocket(t, rig)
	awaitSocketKeptEnd(t, socket, kept, "the kept end the upgrade's verification left")
	apitest.AwaitArmedAt(t, fake, "the socket's first check at its kept end", kept)
	checkAt := func(at time.Time) time.Time {
		t.Helper()
		checked := api.ServerHeartbeatChecksForTest(rig.Served).Load()
		fake.Set(at)
		testserver.ChecksReturn(t, rig.Served, "the socket's check at "+at.Format(time.RFC3339Nano)+" to return", checked, 1, nil)
		after := at.Add(ahead + check)
		if armed := fake.Armed(); !slices.ContainsFunc(armed, after.Equal) {
			t.Fatalf("once the socket's check at %s returned the server's clock has timers armed for %v, want one at %s: the check after it a whole check later, not at once",
				at.Format(time.RFC3339Nano), armed, after.Format(time.RFC3339Nano))
		}
		return after
	}
	before := asked.Load()
	next := checkAt(kept)
	if got := asked.Load() - before; got != 1 {
		t.Fatalf("the socket's check was asked %d times with the clock at its kept end, want once", got)
	}
	checkAt(next)
	if got := asked.Load() - before; got != 2 {
		t.Fatalf("the socket's check was asked %d times over its first two scheduled checks past the kept end, want twice: once at each", got)
	}
	if !client.Open() {
		t.Fatalf("the page's live socket closed past its kept end: %v", client.Err)
	}
}

func holdViewerGate(t *testing.T, database *store.Store, upgrade func() *heldUpgrade) (*heldUpgrade, func()) {
	t.Helper()
	return holdLiveUpgradeRead(t, database, "project_access", "viewer read", upgrade)
}

func holdLiveUpgradeRead(t *testing.T, database *store.Store, table, read string, upgrade func() *heldUpgrade) (*heldUpgrade, func()) {
	t.Helper()
	release := apitest.HoldLock(t, database, "lock table "+table+" in access exclusive mode")
	held := upgrade()
	apitest.WaitUntil(t, "the upgrade's "+read+" to wait on the lock of "+table, func() bool {
		return apitest.Ended(held.answered) || apitest.LockWaiters(t, database) > 0
	})
	if apitest.Ended(held.answered) {
		t.Fatalf("the upgrade was answered (%v) before its %s waited on the lock", held.err, read)
	}
	return held, release
}

func requireUpgradeRefused(t *testing.T, served *api.ServerForTest, upgrade *heldUpgrade, status int, code, what string) {
	t.Helper()
	if upgrade.err == nil {
		_ = upgrade.conn.Close()
		t.Fatalf("%s was answered 101, want %d %s", what, status, code)
	}
	if upgrade.response == nil {
		t.Fatalf("%s: %v with no response, want %d %s", what, upgrade.err, status, code)
	}
	body, _ := io.ReadAll(upgrade.response.Body)
	if got := apitest.ResponseCode(t, &httptest.ResponseRecorder{Body: bytes.NewBuffer(body)}); upgrade.response.StatusCode != status || got != code {
		t.Fatalf("%s was answered %d %s, want %d %s", what, upgrade.response.StatusCode, body, status, code)
	}
	if named := upgrade.response.Header.Values(core.TokenExpiresHeaderForTest); status == http.StatusUnauthorized && len(named) != 0 {
		t.Errorf("%s was refused %s and still named its token's expiry %v, want none", what, code, named)
	}
	if named := upgrade.response.Header.Values("Dispatch-Caller"); status == http.StatusUnauthorized && len(named) != 0 {
		t.Errorf("%s was refused %s and still named its caller %v, want none", what, code, named)
	}
	if open := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(served)); len(open) != 0 {
		t.Fatalf("%s was refused with %d live sockets registered, want none", what, len(open))
	}
}

func liveUpgradeHeld(t *testing.T, rig *testserver.DocumentSocketTokenRig, caller *testserver.BrokerCaller, token string) (*heldUpgrade, func()) {
	t.Helper()
	return holdViewerGate(t, rig.Database, func() *heldUpgrade {
		return dialHeld(t, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+"/ws/live",
			apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, "/ws/live", token, nil)))
	})
}

// A sign-in's live socket is checked from its caller gate's resolution on, beside the upgrade's
// read of what the caller may see (liveSocketViewer), so a sign-out while that read waits refuses the
// upgrade by the socket's own bound. On B, checkPerson's cookie dials the live socket while the read
// waits (holdViewerGate); the first check is armed one check after the open, the sign-out commits
// through A, and B's clock moves a check at a time to the end of B's entry for the sign-in, whose
// check refuses it. The upgrade is then refused 401 NO_IDENTITY, what a request with the cookie is
// answered, while the read still waits.
//
// Control: the resolution signalled after the viewer read arms no check while it waits, and the
// row gives up waiting for the first; the read's own error answered in place of the check's
// refusal answers 500 INTERNAL.
func TestASignInsLiveUpgradeIsCheckedWhileItsViewerGateWaits(t *testing.T) {
	t.Parallel()
	const check = time.Second
	pair := testserver.NewCheckPair(t, check)
	opened := pair.B.Clock.Now()
	upgrade, release := holdViewerGate(t, pair.Database, func() *heldUpgrade {
		return dialHeld(t, pair.B.WsURL("/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev"), pair.Cookie)
	})
	apitest.AwaitArmedAt(t, pair.B.Clock, "the upgrade's first check while its viewer read waits", opened.Add(check))
	pair.A.SignOut(t)
	next := opened.Add(identity.IdentityCacheTTL)
	testserver.SocketChecksResolve(t, pair.B.Served, pair.B.Clock, pair.B.Reads, opened.Add(check), next, check, nil, "the signed-out cookie's live upgrade")
	pair.B.Clock.Set(next)
	testwait.Receive(t, "the upgrade's answer while its viewer read waits on the lock", upgrade.answered)
	requireUpgradeRefused(t, pair.B.Served, upgrade, http.StatusUnauthorized, "NO_IDENTITY", "the signed-out cookie's live upgrade")
	release()
}

// A personal token's live upgrade is checked while its viewer read waits, as a sign-in's
// is: the token's row is revoked, B's clock moves a check at a time to the end of B's entry for
// the token, whose check refuses it, and the upgrade is refused 401 TOKEN_REVOKED, what a request
// with the token is answered. The row is revoked in the database, since a revoke through A reads
// what its caller may see too, and would wait on the same lock.
//
// Control: socketCheckRefusal answering every end but a sign-in's (ErrNoIdentity) as
// errCheckPastBound, planted after its brokerTokenRefusal case and before its last return, answers
// 500 INTERNAL, which the sign-in and broker-token rows do not see.
func TestAPersonalTokensLiveUpgradeIsCheckedWhileItsViewerGateWaits(t *testing.T) {
	t.Parallel()
	const check = time.Second
	pair := testserver.NewCheckPair(t, check)
	id, secret := pair.Mint(t, map[string]any{"name": "the gate's token", "scopes": []string{model.ScopePerson}})
	opened := pair.B.Clock.Now()
	upgrade, release := holdViewerGate(t, pair.Database, func() *heldUpgrade {
		return dialHeld(t, pair.B.WsURL("/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev"), apitest.WithBearer(secret))
	})
	apitest.AwaitArmedAt(t, pair.B.Clock, "the upgrade's first check while its viewer read waits", opened.Add(check))
	apitest.SeedExec(t, pair.Database, "revoke the token's row in the database, not through a route", `update agent_tokens set revoked_at = now(), revoked_by = owner where id = $1`, id)
	next := opened.Add(identity.IdentityCacheTTL)
	testserver.SocketChecksResolve(t, pair.B.Served, pair.B.Clock, pair.B.Reads, opened.Add(check), next, check, nil, "the revoked token's live upgrade")
	pair.B.Clock.Set(next)
	testwait.Receive(t, "the upgrade's answer while its viewer read waits on the lock", upgrade.answered)
	requireUpgradeRefused(t, pair.B.Served, upgrade, http.StatusUnauthorized, "TOKEN_REVOKED", "the revoked personal token's live upgrade")
	release()
}

// A personal token's document upgrade is checked from its caller's resolution, beside the
// upgrade's read of what the caller may see (documentSocketViewer), as a live upgrade is, so a token that
// expires while that read waits is refused before any 101. B's store reads its clock at at, the
// token is minted to live 4 s past it and dials B's document socket while the read waits on
// project_access, as holdViewerGate holds it; the first check is armed one check after the open,
// the token's expiry moves to at, and B's clock moves a check at a time to the end of B's entry for
// the token, which its 4 s of life end, and whose check refuses it. The upgrade is then refused 401
// TOKEN_EXPIRED, what a request with the token is answered, while the read still waits.
//
// Controls, each a planted edit: CarryViewer wrapping the checks' loop (DocumentSocketHandler
// handing it WhileCallerResolves over seenDocumentSocket), so the checks start after
// the viewer read, arms no check while the read waits, and the row gives up waiting for the first;
// the upgrade refused with the read's own error (WriteSocketRefusal without the check's end) answers 500
// INTERNAL.
func TestAPersonalTokensDocumentUpgradeIsRefusedAtItsExpiryWhileItsViewerGateWaits(t *testing.T) {
	t.Parallel()
	documentUpgradeRefusedAtExpiry(t, "project_access", "viewer read")
}

// A personal token's document upgrade is checked too while its admission reads the room's
// document's project (seenDocumentSocket's RoomReadBy), after the viewer read: the row holds that
// read on artifacts, which callerReadsRoom's artifactProject reads and neither the caller's
// resolution nor the viewer read does, and the token expires while it waits. The check at the end of
// B's entry for the token refuses it and cancels the read, and the upgrade is refused 401
// TOKEN_EXPIRED before any 101, never the 404 of a room the caller cannot read.
//
// Control, a planted edit: seenDocumentSocket answering a room read that failed with
// RefuseHiddenDocument whatever a check found answers 404, and the row fails at its refusal, which
// shows that the read the row holds is the room read.
func TestAPersonalTokensDocumentUpgradeIsRefusedAtItsExpiryWhileItsRoomReadWaits(t *testing.T) {
	t.Parallel()
	documentUpgradeRefusedAtExpiry(t, "artifacts", "room read")
}

// TestAPersonalTokensDocumentUpgradeIsRefusedAtItsExpiryWhileItsPlanReadWaits holds only
// managedPlanRoom after the viewer and room reads. Removing the socket check after that read
// loses the expired credential's 401.
func TestAPersonalTokensDocumentUpgradeIsRefusedAtItsExpiryWhileItsPlanReadWaits(t *testing.T) {
	t.Parallel()
	const check, life = time.Second, 4 * time.Second
	database := storetest.Open(t)
	at := testserver.DatabaseNow(t, database.Pool).Add(time.Minute)
	held := apitest.NewHeldStatement(t, "\n\t\tselect "+docs.ArtifactColumns+" from artifacts"+docs.ArtifactDeletionJoin+" where id = $1\n\t")
	var reading context.Context
	var captured atomic.Bool
	held.When = func(ctx context.Context, _ *pgx.Conn) bool {
		if !held.Armed.Load() || !captured.CompareAndSwap(false, true) {
			return false
		}
		reading = ctx
		return true
	}
	pinned := databaseClockAt(t, database, at)
	pair := testserver.NewCheckPairOn(t, database, pinned, check, held)
	artifact := pair.CreateSpec(t)
	id, secret := pair.Mint(t, map[string]any{
		"name": "the plan admission token", "scopes": []string{model.ScopePerson},
		"expires_at": at.Add(life).Format(time.RFC3339Nano),
	})
	held.Armed.Store(true)
	opened := pair.B.Clock.Now()
	upgrade := dialHeld(t, pair.B.WsURL("/ws/doc/"+artifact+"?schema_version="+strconv.Itoa(pmdoc.SchemaVersion())), apitest.WithBearer(secret))
	testwait.Receive(t, "the managed-plan admission read", held.Reached)
	setTokenExpiry(t, pair.Database, tokenKinds[0], id, at)
	next := opened.Add(life)
	testserver.SocketChecksResolve(t, pair.B.Served, pair.B.Clock, pair.B.Reads, opened.Add(check), next, check, nil, "the expired token's plan admission")
	pair.B.Clock.Set(next)
	testwait.Receive(t, "the plan admission's cancellation by its credential check", reading.Done())
	held.Let()
	testwait.Receive(t, "the plan admission's refusal", upgrade.answered)
	requireUpgradeRefused(t, pair.B.Served, upgrade, http.StatusUnauthorized, "TOKEN_EXPIRED", "the expired token's plan admission")
}

func documentUpgradeRefusedAtExpiry(t *testing.T, table, read string) {
	t.Helper()
	const check = time.Second
	const life = 4 * time.Second
	database := storetest.Open(t)
	at := testserver.DatabaseNow(t, database.Pool).Add(time.Minute)
	pair := testserver.NewCheckPairOn(t, database, databaseClockAt(t, database, at), check)
	artifact := pair.CreateSpec(t)
	id, secret := pair.Mint(t, map[string]any{"name": "the expiring document token", "scopes": []string{model.ScopePerson}, "expires_at": at.Add(life).Format(time.RFC3339Nano)})
	opened := pair.B.Clock.Now()
	upgrade, release := holdLiveUpgradeRead(t, pair.Database, table, read, func() *heldUpgrade {
		return dialHeld(t, pair.B.WsURL("/ws/doc/"+artifact+"?schema_version="+strconv.Itoa(pmdoc.SchemaVersion())), apitest.WithBearer(secret))
	})
	apitest.AwaitArmedAt(t, pair.B.Clock, "the document upgrade's first check while its "+read+" waits", opened.Add(check))
	setTokenExpiry(t, pair.Database, tokenKinds[0], id, at)
	next := opened.Add(life)
	testserver.SocketChecksResolve(t, pair.B.Served, pair.B.Clock, pair.B.Reads, opened.Add(check), next, check, nil, "the expiring token's document upgrade")
	pair.B.Clock.Set(next)
	testwait.Receive(t, "the document upgrade's answer while its "+read+" waits on the lock", upgrade.answered)
	requireUpgradeRefused(t, pair.B.Served, upgrade, http.StatusUnauthorized, "TOKEN_EXPIRED", "the expired personal token's document upgrade")
	release()
}

// A personal token's live upgrade is checked while it waits in its read of whether its page's
// build is retired (serveLiveSocket's retiredBuild), as while its viewer read waits. The
// fleet serves one dashboard build, whose entry chunk the page names, so the read reaches
// dashboard_builds, which nothing else reads or writes while the row holds it, and waits there
// (holdLiveUpgradeRead). The token is revoked through A, B's clock moves a check at a time to the
// end of B's entry for the token, whose check refuses it and cancels the read, and the upgrade is
// refused 401 TOKEN_REVOKED, what a request with the token is answered, never 101.
//
// Control: serveLiveSocket upgrading whatever ended the read, without asking refusedBySocketCheck,
// answers 101, and the row fails at its refusal.
func TestAPersonalTokensLiveUpgradeIsCheckedWhileItsBuildReadWaits(t *testing.T) {
	t.Parallel()
	const check = time.Second
	pair := testserver.NewCheckPair(t, check)
	id, secret := pair.Mint(t, map[string]any{"name": "the build read's token", "scopes": []string{model.ScopePerson}})
	const entry = "/assets/index-live.js"
	apitest.PublishBuild(t, pair.Database, "build-live", entry)
	apitest.RegisterProcess(t, pair.Database, "build-live", 0)
	opened := pair.B.Clock.Now()
	upgrade, release := holdLiveUpgradeRead(t, pair.Database, "dashboard_builds", "read of its page's build", func() *heldUpgrade {
		return dialHeld(t, pair.B.WsURL("/ws/live?"+contracts.LiveSocketWebBuildParam+"="+entry), apitest.WithBearer(secret))
	})
	apitest.AwaitArmedAt(t, pair.B.Clock, "the upgrade's first check while its build read waits", opened.Add(check))
	if response := pair.A.Serve(t, http.MethodDelete, "/api/v2/me/agent-tokens/"+id, nil, pair.Cookie); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the token on A: status=%d body=%s", response.Code, response.Body.String())
	}
	next := opened.Add(identity.IdentityCacheTTL)
	testserver.SocketChecksResolve(t, pair.B.Served, pair.B.Clock, pair.B.Reads, opened.Add(check), next, check, nil, "the revoked token's live upgrade")
	pair.B.Clock.Set(next)
	testwait.Receive(t, "the upgrade's answer while its build read waits on the lock", upgrade.answered)
	requireUpgradeRefused(t, pair.B.Served, upgrade, http.StatusUnauthorized, "TOKEN_REVOKED", "the revoked personal token's live upgrade")
	release()
}

// A broker token's live socket is checked from its caller gate's resolution on, beside the read of
// its viewer, waking at the kept end U as an open socket does, so a revoke at the broker while that read
// waits refuses the upgrade 401 BROKER_TOKEN_NOT_ACTIVE, what a request with the token is answered
// (brokerTokenRefusal). The read waits (holdViewerGate) while the server's clock moves a check at a
// time to U, where the check asks the broker, which answers that it no longer holds the token live.
//
// Control: the resolution signalled after the viewer read gives up waiting for the first check;
// the read's own error, or the check's raw ciphertoken.ErrNotActive, answers 500 INTERNAL.
func TestABrokerTokensLiveUpgradeIsCheckedAtItsKeptEndWhileItsViewerGateWaits(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-revoked-while-its-viewer-gate-waits"
	rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, opened))
	upgrade, release := liveUpgradeHeld(t, rig, caller, token)
	kept := opened.Add(apitest.BrokerAnswerHolds())
	testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, opened.Add(check), kept, check, nil, "the broker token's live upgrade")
	rig.Broker.Says(token, ciphertoken.Introspection{Active: false})
	fake.Set(kept)
	testwait.Receive(t, "the upgrade's answer while its viewer read waits on the lock", upgrade.answered)
	requireUpgradeRefused(t, rig.Served, upgrade, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE", "the revoked broker token's live upgrade")
	release()
}

// A broker token's check that has no answer from the broker by its deadline (the kept end U plus
// CredentialCheck, brokerTokenStillLive) while the viewer read waits refuses the upgrade
// 500 INTERNAL, a fault of the server's, because no broker answer arrived before the check's
// own deadline. The bound on a check (socketCheckBound) is an hour, so only that deadline ends
// the check while the server's clock moves past it.
func TestALiveUpgradeWhoseBrokerCheckHasNoAnswerWhileItsViewerGateWaitsIsRefused500(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	transport := &slowIntrospectTransport{}
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: transport}
	}))
	(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-broker-stalls-while-its-viewer-gate-waits"
	rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, opened))
	upgrade, release := liveUpgradeHeld(t, rig, caller, token)
	kept := opened.Add(apitest.BrokerAnswerHolds())
	testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, opened.Add(check), kept, check, nil, "the broker token's live upgrade")
	started, answer := transport.Hold(t)
	fake.Set(kept)
	testwait.Receive(t, "the check's introspection to reach the held broker", started)
	fake.Set(kept.Add(check))
	testwait.Receive(t, "the upgrade's answer once its check's deadline passed", upgrade.answered)
	requireUpgradeRefused(t, rig.Served, upgrade, http.StatusInternalServerError, "INTERNAL", "the live upgrade whose check had no answer")
	answer()
	release()
}

// A check that passes its bound (socketCheckBound, short here) unanswered while the viewer
// read waits refuses the upgrade 500 INTERNAL, as a request whose read had no answer in time
// is answered. The row stands in a check, set before the socket opens, that waits for its context.
//
// Control: the resolution signalled after the viewer read gives up waiting for the first check.
func TestALiveUpgradeWhoseCheckPassesItsBoundWhileItsViewerGateWaitsIsRefused500(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake)
	(*api.ServerSocketCheckBoundForTest(rig.Served)) = 200 * time.Millisecond
	(*api.ServerBrokerTokenCheckForTest(rig.Served)) = func(r *http.Request) error {
		<-r.Context().Done()
		return r.Context().Err()
	}
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-check-passes-its-bound-while-its-viewer-gate-waits"
	rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, opened))
	upgrade, release := liveUpgradeHeld(t, rig, caller, token)
	apitest.AwaitArmedAt(t, fake, "the upgrade's first check while its viewer read waits", opened.Add(check))
	fake.Set(opened.Add(check))
	testwait.Receive(t, "the upgrade's answer once its check passed its bound", upgrade.answered)
	requireUpgradeRefused(t, rig.Served, upgrade, http.StatusInternalServerError, "INTERNAL", "the live upgrade whose check passed its bound")
	release()
}

// A check beside the viewer read that finds the caller still resolving costs a sound upgrade
// nothing. As in TestABrokerTokensLiveUpgradeIsCheckedAtItsKeptEndWhileItsViewerGateWaits, the
// checks run to the kept end U with the read held, but there the broker answers live, keeping the
// answer until U', U plus the answer's validity; the lock then goes, the upgrade answers 101, the
// socket registers with U' as its kept end, and its check at U + 1 s finds the caller still
// resolving.
func TestALiveUpgradeCheckedWhileItsViewerGateWaitsOpensOnTheChecksAnswer(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-renewed-while-its-viewer-gate-waits"
	rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, opened))
	upgrade, release := liveUpgradeHeld(t, rig, caller, token)
	kept := opened.Add(apitest.BrokerAnswerHolds())
	testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, opened.Add(check), kept, check, nil, "the broker token's live upgrade")
	checked, asked := api.ServerHeartbeatChecksForTest(rig.Served).Load(), rig.Broker.Count()
	fake.Set(kept)
	testserver.ChecksReturn(t, rig.Served, "the check at the kept end to return", checked, 1, nil)
	if got := rig.Broker.Count() - asked; got != 1 {
		t.Fatalf("the check at the kept end sent %d introspections to the broker, want 1", got)
	}
	apitest.AwaitArmedAt(t, fake, "the check one check after the kept end", kept.Add(check))
	if apitest.Ended(upgrade.answered) {
		t.Fatalf("the upgrade was answered (%v) while its viewer read waited on the lock", upgrade.err)
	}
	release()
	testwait.Receive(t, "the upgrade's answer once its viewer read went on", upgrade.answered)
	if upgrade.err != nil {
		t.Fatalf("the live upgrade whose check found its caller live beside the gate was answered %s (%v), want 101", upgrade.Answer(), upgrade.err)
	}
	client := testserver.NewSocketClient(upgrade.conn).Read()
	socket := registeredLiveSocket(t, rig)
	awaitSocketKeptEnd(t, socket, kept.Add(apitest.BrokerAnswerHolds()), "the kept end the check at U took from the broker")
	testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, kept.Add(check), kept.Add(2*check), check, testserver.LiveSocketOpen(client), "the live socket opened beside its checks")
	if !client.Open() {
		t.Fatalf("the live socket opened beside its checks closed at its next check: %v", client.Err)
	}
}

type heldProofStore struct {
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func newHeldProofStore() *heldProofStore {
	return &heldProofStore{entered: make(chan struct{}, 1), release: make(chan struct{})}
}

func (s *heldProofStore) CheckAndSetDPoPProofUsed(context.Context, string, string, string, string, string, time.Time) (bool, error) {
	if s.armed.CompareAndSwap(true, false) {
		s.entered <- struct{}{}
		<-s.release
	}
	return false, nil
}

func (s *heldProofStore) holdNext(t *testing.T) (release func()) {
	t.Helper()
	s.armed.Store(true)
	release = sync.OnceFunc(func() { close(s.release) })
	testcleanup.Add(t, release)
	return release
}

// A broker token's live upgrade whose kept answer ends while it spends its proof is checked at once,
// by the broker's fresh answer before the 101, and admitted on that answer; its socket's first check
// falls one check after the upgrade. The upgrade's verification read the answer the broker gave it,
// kept until U, which has passed by the time the proof's spend returns, so the verification asks
// the broker again before it admits the caller (ciphertoken.Verifier.VerifyHeld), however long
// before then U passed. The verifier's clock moves to U, or to two checks past it,
// while the proof store holds the upgrade's spend (upgradeAskingAfresh); the broker holds that
// second ask, and the upgrade waits for it. Answered live, the upgrade is answered 101 after one
// introspection since the spend, the socket opens with its kept end at the end of the broker's
// fresh answer, the answer's validity past the moment the spend returned, and its first check is
// armed one check after that moment.
//
// Control: the verification admitting the answer that ended during the spend without asking again
// (VerifyHeld and Recheck taking that answer's check as passed) answers both upgrades 101. The
// first subtest fails at its wait for the park, while the broker holds the socket's first check;
// the second, whose first check has no time left before its deadline to ask the broker, gives up
// waiting for the ask.
func TestABrokerSocketWhoseKeptAnswerEndsDuringItsUpgradesSpendIsCheckedAtOnce(t *testing.T) {
	t.Parallel()
	const check = time.Second
	for _, row := range []struct {
		name string
		past time.Duration
	}{
		{"the kept answer ends as the spend returns", 0},
		{"the kept answer ended two checks before the spend returns", 2 * check},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			held := upgradeAskingAfresh(t, check, false, row.past)
			asked := held.rig.Broker.Count()
			held.answer()
			testwait.Receive(t, "the upgrade's answer once the broker answered its second ask", held.upgrade.answered)
			if held.upgrade.err != nil {
				t.Fatalf("the upgrade whose kept answer ended %s before its spend returned was answered %s (%v), want 101", row.past, held.upgrade.Answer(), held.upgrade.err)
			}
			if got := held.rig.Broker.Count() - asked; got != 1 {
				t.Fatalf("the upgrade whose kept answer ended %s before its spend returned was answered 101 after %d introspections since the spend, want 1: the broker's fresh answer before the 101", row.past, got)
			}
			client := testserver.NewSocketClient(held.upgrade.conn).Read()
			socket := registeredLiveSocket(t, held.rig)
			kept, ok := core.LiveSocketCtxForTest(socket).Value(core.BrokerSocketKeptKeyForTest{}).(*core.BrokerSocketKeptForTest)
			if !ok {
				t.Fatal("the live socket's context carries no brokerSocketKept")
			}
			if got, fresh := core.BrokerSocketKeptGetForTest(kept), held.resolved.Add(apitest.BrokerAnswerHolds()); !got.Equal(fresh) {
				t.Fatalf("the live socket opened with its kept end at %s, want %s, the end of the broker's fresh answer at the upgrade", got.Format(time.RFC3339Nano), fresh.Format(time.RFC3339Nano))
			}
			apitest.AwaitArmedAt(t, held.fake, "the socket's first check, one check after the upgrade", held.resolved.Add(check))
			if !client.Open() {
				t.Fatalf("the page's live socket closed before its first check: %v", client.Err)
			}
		})
	}
}

type pastKeptEndUpgrade struct {
	rig       *testserver.DocumentSocketTokenRig
	fake      *clocktest.Fake
	caller    *testserver.BrokerCaller
	transport *slowIntrospectTransport
	token     string
	upgrade   *heldUpgrade
	resolved  time.Time
	answer    func()
}

func upgradeAskingAfresh(t *testing.T, check time.Duration, document bool, past time.Duration) *pastKeptEndUpgrade {
	t.Helper()
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	spends, transport := newHeldProofStore(), &slowIntrospectTransport{}
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
		o.Replay = spends
		o.HTTP = &http.Client{Transport: transport}
	}))
	(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
	path := core.LiveSocketPatternForTest
	if document {
		rig.CreateSpec(t)
		path = "/ws/doc/" + rig.ArtifactID
	}
	goroutines := make(chan uint64, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goroutines <- goroutinetest.ID()
		rig.Api.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-kept-answer-ends-before-its-upgrade-resolves-its-caller"
	rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, opened))
	releaseSpend := spends.holdNext(t)
	upgrade := dialHeld(t, "ws"+strings.TrimPrefix(server.URL, "http")+path,
		apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, path, token, nil)))
	served := testwait.Receive(t, "the upgrade's goroutine to start", goroutines)
	testwait.Receive(t, "the upgrade's spend of its proof", spends.entered)
	resolved := opened.Add(apitest.BrokerAnswerHolds() + past)
	fake.Set(resolved)
	started, answer := transport.Hold(t)
	releaseSpend()
	testwait.Receive(t, "an ask of the broker once the upgrade's spend returned", started)
	apitest.AwaitParked(t, "the upgrade's goroutine", served, "select", "ciphertoken.(*Verifier).join", func() string {
		if apitest.Ended(upgrade.answered) {
			return fmt.Sprintf("the upgrade whose kept answer ended before its spend returned was answered %s (%v) while the broker held an ask, want it held for the broker's fresh answer", upgrade.Answer(), upgrade.err)
		}
		return ""
	})
	return &pastKeptEndUpgrade{rig: rig, fake: fake, caller: caller, transport: transport, token: token, upgrade: upgrade, resolved: resolved, answer: answer}
}

// A broker token's upgrade whose kept answer U ended while it spent its proof is refused 401
// BROKER_TOKEN_NOT_ACTIVE, the refusal a request with the token gets, once the broker's fresh
// answer says the token is no longer live: the verification waits for that answer before it
// admits the caller (ciphertoken.Verifier.VerifyHeld), so no 101 and no frame goes out on the
// answer that ended. Each socket's upgrade is held in that second ask (upgradeAskingAfresh), and
// the broker then answers that it no longer holds the token live, the one introspection since the
// spend.
//
// Control: the verification admitting the answer that ended during the spend without asking again
// (VerifyHeld and Recheck taking that answer's check as passed) answers both upgrades 101 while
// the broker holds the socket's first check, and both subtests fail at their wait for the park.
func TestABrokerUpgradeWhoseKeptAnswerEndedBeforeItsCallerResolvedIsRefusedOnTheBrokersRevoke(t *testing.T) {
	t.Parallel()
	const check = time.Second
	for _, socket := range []struct {
		name     string
		document bool
	}{{"the live socket", false}, {"the document socket", true}} {
		t.Run(socket.name, func(t *testing.T) {
			t.Parallel()
			held := upgradeAskingAfresh(t, check, socket.document, check/2)
			asked := held.rig.Broker.Count()
			held.rig.Broker.Says(held.token, ciphertoken.Introspection{Active: false})
			held.answer()
			testwait.Receive(t, "the upgrade's answer once the broker answered its fresh ask", held.upgrade.answered)
			if got := held.rig.Broker.Count() - asked; got != 1 {
				t.Fatalf("the upgrade on a token the broker revoked sent %d introspections to the broker once its spend returned, want 1, its fresh ask", got)
			}
			requireUpgradeRefused(t, held.rig.Served, held.upgrade, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE", "the upgrade on a token the broker revoked")
		})
	}
}

// A late broker check still ends at the kept end plus one check, not its own start plus one.
// A request warms the kept answer before the socket opens three quarters of a check before
// that end, so the initial timer differs from the kept-end wake the row awaits.
// serverReadsAhead makes the check observe a start half a second later while the broker holds its answer.
// Control: a deadline from that late start leaves the socket open at kept end plus one second,
// with its deadline armed half a second later.
func TestABrokerSocketsCheckThatFiresLateClosesItOneCheckPastItsKeptEnd(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	warmed := fake.Now()
	transport := &slowIntrospectTransport{}
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake, serverReadsAhead(check/2), apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: transport}
	}))
	(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-check-at-its-kept-end-fires-late"
	rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, warmed))
	rig.LeaveAnswerKept(t, caller, token)
	kept := warmed.Add(apitest.BrokerAnswerHolds())
	fake.Set(kept.Add(-3 * check / 4))
	client := rig.OpenLiveSocket(t, caller, token)
	socket := registeredLiveSocket(t, rig)
	awaitSocketKeptEnd(t, socket, kept, "the kept end the upgrade's verification left")
	apitest.AwaitArmedAt(t, fake, "the socket's first check at its kept end", kept)
	started, _ := transport.Hold(t)
	fake.Set(kept)
	testwait.Receive(t, "the late check's introspection to reach the held broker", started)
	deadline := kept.Add(check)
	fake.Set(deadline)
	armed := testwait.Until(t, "the socket's end at its kept end plus one check, or its check's deadline armed past it (the deadlines armed)", func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, apitest.Ended(core.LiveSocketCtxForTest(socket).Done()) || slices.ContainsFunc(armed, func(at time.Time) bool { return at.After(deadline) && at.Before(deadline.Add(check)) })
	})
	if !apitest.Ended(core.LiveSocketCtxForTest(socket).Done()) {
		t.Fatalf("the live socket is open at its kept end plus one check, %s, with its late check still waiting for the broker (deadlines armed: %v), want it closed there",
			deadline.Format(time.RFC3339Nano), armed)
	}
	if code, messages := client.CloseCode(t); code != gws.CloseTryAgainLater || messages != 0 {
		t.Fatalf("the live socket whose late check had no answer closed with %d after %d frames, want %d after 0 frames", code, messages, gws.CloseTryAgainLater)
	}
}

// A broker token's open socket whose check begins before its kept end U and finds the verifier's
// answer already gone waits for the broker until U plus one check, not one check from its own
// start: a check's wait ends one check past the kept end however the check began
// (brokerTokenStillLive). The verifier reads a clock of its own, kept half a check ahead of the
// server's, as the row of the slow broker in another request's flight does
// (TestABrokerTokensLiveSocketCheckIsBoundedAfterItsKeptAnswerEnds), so the answer the upgrade's
// verification read ends at U on it while the server's check falls at U - 0.5 s. That check
// misses the verifier's cache and asks the broker, which holds it while the server's clock moves
// to U + 0.75 s, past the check's start plus one check, and then answers that the token is live:
// the socket stays open, completes one overdue follow-up, and serves the next scheduled check.
//
// Control: the check's wait ending one check from its own start whatever its kept end
// (brokerTokenStillLive asking from now) closes the socket at U + 0.5 s, and the row fails there.
// Control: omitting a successful rearm when its next time is overdue leaves only the held
// check completed, and fails the wait for its immediate follow-up.
func TestABrokerSocketsCheckThatMissesTheCacheBeforeItsKeptEndWaitsUntilOneCheckPastIt(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	cacheClock := &apitest.VerifierClock{Fake: clocktest.New(opened.Add(check / 2))}
	transport := &slowIntrospectTransport{}
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: transport}
		o.Now = cacheClock.Now
	}))
	(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-check-misses-the-cache-before-its-kept-end"
	rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, cacheClock.Fake.Now()))
	client := rig.OpenLiveSocket(t, caller, token)
	socket := registeredLiveSocket(t, rig)
	kept := cacheClock.Fake.Now().Add(apitest.BrokerAnswerHolds())
	awaitSocketKeptEnd(t, socket, kept, "the kept end the upgrade's verification read")
	began := kept.Add(-check / 2)
	for at := opened.Add(check); at.Before(began); at = at.Add(check) {
		apitest.AwaitArmedAt(t, fake, "the socket's check that reads the kept answer", at)
		checked := api.ServerHeartbeatChecksForTest(rig.Served).Load()
		cacheClock.Fake.Set(at.Add(check / 2))
		fake.Set(at)
		testserver.ChecksReturn(t, rig.Served, "the socket's check at "+at.Format(time.RFC3339Nano)+" to return", checked, 1, nil)
	}
	apitest.AwaitArmedAt(t, fake, "the socket's check half a check before its kept end", began)
	cacheClock.Fake.Set(kept)
	started, release := transport.Hold(t)
	checked := api.ServerHeartbeatChecksForTest(rig.Served).Load()
	fake.Set(began)
	testwait.Receive(t, "the check's introspection to reach the held broker", started)
	answered, deadline := kept.Add(check*3/4), kept.Add(check)
	fake.Set(answered)
	armed := testwait.Until(t, "the check's deadline armed for its kept end plus one check, or the socket's end (the deadlines armed)", func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, apitest.Ended(core.LiveSocketCtxForTest(socket).Done()) || slices.ContainsFunc(armed, deadline.Equal)
	})
	if apitest.Ended(core.LiveSocketCtxForTest(socket).Done()) {
		t.Fatalf("the live socket closed (%v) at %s with its check, begun at %s, still waiting for the broker (deadlines armed: %v), want it open until its kept end plus one check, %s",
			context.Cause(core.LiveSocketCtxForTest(socket)), answered.Format(time.RFC3339Nano), began.Format(time.RFC3339Nano), armed, deadline.Format(time.RFC3339Nano))
	}
	release()
	awaitSocketKeptEnd(t, socket, kept.Add(apitest.BrokerAnswerHolds()), "the check to take the broker's answer before its kept end plus one check")
	testserver.ChecksReturnAlone(t, rig.Served, "the late successful check and its overdue follow-up to return", checked, 2)
	next := answered.Add(check)
	apitest.AwaitArmedAt(t, fake, "the check after the late success and its overdue follow-up", next)
	if returned := api.ServerHeartbeatChecksForTest(rig.Served).Load() - checked; returned != 2 {
		t.Fatalf("%d checks returned after the late success, want that check and one overdue follow-up", returned)
	}
	checked = api.ServerHeartbeatChecksForTest(rig.Served).Load()
	fake.Set(next)
	testserver.ChecksReturnAlone(t, rig.Served, "the next scheduled check after the late success to return", checked, 1)
	apitest.AwaitArmedAt(t, fake, "the check after the next scheduled check", next.Add(check))
	if apitest.Ended(core.LiveSocketCtxForTest(socket).Done()) {
		t.Fatalf("the live socket closed (%v) once the broker answered its check before its kept end plus one check, want it open", context.Cause(core.LiveSocketCtxForTest(socket)))
	}
	if !client.Open() {
		t.Fatalf("the page's live socket closed once the broker answered its check before its kept end plus one check: %v", client.Err)
	}
}
