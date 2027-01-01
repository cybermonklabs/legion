//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/workloadsession"
)

func verifyingServiceAccounts(config *apitest.DocumentSocketRigConfig) { config.ServiceAccounts = true }

func withBrokerTokenServer(config *apitest.DocumentSocketRigConfig) { config.BrokerTokenServer = true }

// The shared bearer is refused even beside a live cookie. A personal bearer gets its own
// socket, keeps it after the cookie ends, and loses it at the first check after local revocation.
// Control: reusing the admission instead of re-reading the bearer leaves the socket open.
func TestACookieDocumentSocketClosesThoughABearerRidesBesideIt(t *testing.T) {
	t.Parallel()
	const heartbeat = 250 * time.Millisecond
	fake := clocktest.New(time.Now())
	rig := testserver.NewDocumentSocketTokenRig(t, heartbeat, fake, withBrokerTokenServer)
	rig.CreateSpec(t)
	read := httptest.NewRequest(http.MethodGet, "/api/v2/artifacts/"+rig.ArtifactID+"?include=text", nil)
	read.AddCookie(rig.Cookie)
	response := httptest.NewRecorder()
	rig.Api.ServeHTTP(response, read)
	if response.Code != http.StatusOK {
		t.Fatalf("the cookie-only document read answered %d %s, want 200", response.Code, response.Body.String())
	}
	url := "ws" + strings.TrimPrefix(rig.Server.URL, "http") + "/ws/doc/" + rig.ArtifactID
	status, heard, code := apitest.DocumentSocketAnswer(t, url, http.Header{
		"Cookie": {rig.Cookie.Name + "=" + rig.Cookie.Value}, "Authorization": {"Bearer agent-token"},
	})
	if status != http.StatusUnauthorized || code != "DOC_SOCKET_CREDENTIAL_REFUSED" {
		t.Fatalf("shared bearer beside a valid cookie answered %d %s, want 401 DOC_SOCKET_CREDENTIAL_REFUSED", status, heard)
	}
	token := apitest.MintPersonalToken(t, rig.Tokens.Handler, apitest.BrokerTestPerson, "mixed upgrade", []string{model.ScopePerson})
	lookups := rig.Logins.Looked.Load()
	peer := rig.OpenDocument(t, rig.ArtifactID, true, http.Header{"Authorization": {"Bearer " + token.Token}})
	first := fake.Now().Add(heartbeat)
	if err := rig.Sessions.RevokeSessions(t.Context(), apitest.DocumentSocketPerson); err != nil {
		t.Fatal(err)
	}
	next := testserver.CheckedThrough(t, rig.Served, fake, first, 2, heartbeat, 1)
	peer.Barrier(t)
	if got := rig.Logins.Looked.Load() - lookups; got != 0 {
		t.Fatalf("the bearer socket read the cookie %d times during upgrade and heartbeat, want none", got)
	}
	if response := apitest.DispatchRequest(t, rig.Tokens.Handler, http.MethodDelete, "/api/v1/me/agent-tokens/"+token.ID, nil, apitest.BrokerTestPerson); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the bearer: %d %s", response.Code, response.Body.String())
	}
	fake.Set(next)
	bound, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	select {
	case <-peer.Connection().Ended:
	case <-bound.Done():
		t.Fatal("the bearer socket stayed open after the first credential check after revocation")
	}
}

// re-checks that cookie, and the broker is never asked about anything.
func TestADocumentSocketOutlivesItsHeartbeatsWhileItsCookieResolves(t *testing.T) {
	t.Parallel()
	const heartbeat = 250 * time.Millisecond
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewDocumentSocketTokenRig(t, heartbeat, fake)
	rig.CreateSpec(t)
	peer := rig.OpenDocument(t, rig.ArtifactID, true, nil)

	testserver.CheckedThrough(t, rig.Served, fake, opened.Add(heartbeat), 4, heartbeat, 1)
	peer.Barrier(t)
	if asked := rig.Broker.Count(); asked != 0 {
		t.Fatalf("the document socket's checks asked the broker %d times, want 0", asked)
	}
}

// A cookie-only socket stays open while its credential resolves and closes on the first
// credential check after sign-out. The rig has no cookie cache, so every check makes a lookup.
func TestADocumentSocketOpenedByItsCookieClosesOnceTheCookieEnds(t *testing.T) {
	t.Parallel()
	const check = 250 * time.Millisecond
	fake := clocktest.New(time.Now())
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake)
	rig.CreateSpec(t)
	peer := rig.OpenDocument(t, rig.ArtifactID, true, nil)
	next := apitest.ResolvedThrough(t, fake, fake.Now().Add(check), 4, check, rig.Logins)
	peer.Barrier(t)
	if err := rig.Sessions.RevokeSessions(t.Context(), apitest.DocumentSocketPerson); err != nil {
		t.Fatal(err)
	}
	apitest.ClosesAtTheNextLookup(t, fake, next, rig.Logins, "the cookie's document socket", apitest.DocumentSocketOpen(peer), func() {
		testwait.Receive(t, "the first credential check after sign-out to close the socket", peer.Connection().Ended)
	})
	if dropped, err := peer.Connection().DroppedWithoutCloseFrame(); !dropped {
		t.Fatalf("the revoked cookie's socket did not disconnect without a close frame: %v", err)
	}
}

// A broker-issued token's heartbeat on a document socket stands on the caller its upgrade decided
// (decideDocumentSocketCaller), since its proof is spent: on a request whose upgrade decided no
// caller, a token the broker still holds live is refused. The control asks the broker alone
// (callerStillResolves), which keeps the token. That check compares the broker's answer with the one
// the socket was opened with, so it refuses a request that kept none.
func TestADocumentSocketHeartbeatRefusesABrokerTokenWithNoDecidedCaller(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-the-broker-issued"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	request := caller.Presenting(t, http.MethodGet, "/ws/doc/0193b4c2-7d1e-7a00-8000-000000000001", token, nil)
	if err := api.ServerCallerStillResolvesForTest(rig.Served, request); !errors.Is(err, core.ErrNoAdmittedCaller) {
		t.Fatalf("the check of a token with no kept answer to compare answered %v, want ErrNoAdmittedCaller", err)
	}
	request = request.WithContext(context.WithValue(request.Context(), core.BrokerSocketKeptKeyForTest{}, &core.BrokerSocketKeptForTest{}))
	if _, _, err := api.ServerOptionalActorForTest(rig.Served, request); err != nil {
		t.Fatalf("resolve the token: %v", err)
	}
	if err := api.ServerCallerStillResolvesForTest(rig.Served, request); err != nil {
		t.Fatalf("the broker's answer for the token alone refused it (%v), want it live", err)
	}
	if err := api.ServerDocumentSocketStillResolvesForTest(rig.Served, request); !errors.Is(err, documents.ErrSocketNotAdmittedForTest) {
		t.Fatalf("a broker token's heartbeat with no caller decided answered %v, want errSocketNotAdmitted", err)
	}
}

// A document socket's heartbeat runs from its upgrade's decision of its caller
// (WhileCallerResolves), on what that decision admitted, and its read of the room's project only
// from the admission's hand-off (seenDocumentSocket), so an admission that takes longer than a
// heartbeat, or than the project read's interval, is checked while it waits and decided, not cut
// short. Here a broker token's upgrade waits in its sight gate's read of the caller's viewer
// (VisibleProjectsSQL) behind a lock the row holds on the projects table, while the server's clock
// moves a heartbeat at a time past roomReadInterval: each heartbeat finds the token live, and no
// project read starts. Let go, the admission admits the socket, which syncs its document, and the
// socket stays open through two heartbeats after that and still serves. Controls, each a planted
// edit: documentSocketStillResolves answering errSocketNotAdmitted for a broker token whatever its
// decided caller refuses the slow admission at its first heartbeat, which arms no heartbeat after
// it, and the row fails at its wait for the next; WhileCallerResolves arming the project read's
// timer at its loop's start, not at the hand-off, starts a read on the lock at roomReadInterval,
// and the row fails at its count of project reads.
func TestADocumentSocketWhoseAdmissionOutlastsAHeartbeatIsAdmitted(t *testing.T) {
	t.Parallel()
	const heartbeat = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewDocumentSocketTokenRig(t, heartbeat, fake)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-admission-waits"
	answer := apitest.LiveNamedTokenAt(caller.Jkt, opened)
	answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
	rig.Broker.Says(token, answer)
	rig.CreateSpec(t)
	if _, _, err := api.ServerBrokerTokenActorForTest(rig.Served, caller.Presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)); err != nil {
		t.Fatalf("record the session's first use, which needs the projects table too: %v", err)
	}

	lock, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the lock's transaction: %v", err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if _, err := lock.Exec(t.Context(), `lock table public.projects in access exclusive mode`); err != nil {
		t.Fatalf("lock the projects table: %v", err)
	}

	headers := apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, "/ws/doc/"+rig.ArtifactID, token, nil))
	socketID := strconv.FormatInt(rig.Sockets.Next.Add(1), 10)
	headers.Set(apitest.SocketHeader, socketID)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	peer := &apitest.SyncedPeer{
		WsURL: "ws" + strings.TrimPrefix(rig.Server.URL, "http") + "/ws/doc/" + rig.ArtifactID, Sockets: rig.Sockets,
		Headers: headers, ArtifactID: rig.ArtifactID, Doc: crdt.New(),
	}
	type dialed struct {
		conn *docspeer.Peer
		err  error
	}
	dialing, stop := context.WithCancel(context.Background())
	answered := make(chan dialed, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		conn, err := docspeer.DialContext(dialing, peer.WsURL+"?schema_version="+version, headers, rig.ArtifactID, peer.Doc)
		answered <- dialed{conn: conn, err: err}
	}()
	testcleanup.Add(t, func() {
		stop()
		<-returned
		select {
		case late := <-answered:
			if late.conn != nil {
				late.conn.Close()
			}
		default:
		}
	})
	const projectRead = "%/* project access: VisibleProjectsSQL */%"
	testwait.Until(t, "the upgrade's sight gate to wait on the projects lock", func() (int, bool) {
		select {
		case got := <-answered:
			t.Fatalf("the upgrade answered (%v) before its admission waited on the lock, so this row proves nothing", got.err)
		default:
		}
		waiting, err := storetest.CountLockWaits(context.Background(), rig.Database, projectRead)
		if err != nil {
			t.Fatalf("read the lock waits: %v", err)
		}
		return waiting, waiting > 0
	})

	at := opened
	for past := opened.Add(requestkit.RoomReadIntervalForTest + heartbeat); at.Before(past); {
		at = at.Add(heartbeat)
		apitest.AwaitArmedAt(t, fake, "the heartbeat while the admission waits", at)
		checked := api.ServerHeartbeatChecksForTest(rig.Served).Load()
		fake.Set(at)
		testserver.ChecksReturnAlone(t, rig.Served, "the heartbeat at "+at.Format(time.RFC3339Nano)+" while the admission waits to return", checked, 1)
	}
	if started := api.ServerRoomReadsStartedForTest(rig.Served).Load(); started != 0 {
		t.Fatalf("%d project reads started while the admission waited %s on the lock, want none before its hand-off", started, at.Sub(opened))
	}
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatalf("let the admission go on: %v", err)
	}
	got := testwait.Receive(t, "the upgrade to answer once its admission went on past the lock", answered)
	if got.err != nil {
		t.Fatalf("the upgrade whose admission outlasted a heartbeat was refused (%v), want it admitted", got.err)
	}
	testcleanup.Add(t, got.conn.Close)
	conn := &docstest.Peer{Peer: got.conn}
	if _, err := conn.AwaitAuthentication(t, version); err != nil {
		t.Fatalf("authenticate the socket whose admission outlasted a heartbeat: %v", err)
	}
	peer.Mu.Lock()
	peer.Conn, peer.SocketID = conn, socketID
	peer.Mu.Unlock()
	peer.Barrier(t)

	apitest.DriveHeartbeats(t, fake, at.Add(heartbeat), 2, heartbeat, 1)
	select {
	case <-conn.Ended:
		t.Fatalf("the socket whose admission outlasted a heartbeat ended after its first heartbeat, want it open")
	default:
	}
	peer.Barrier(t)
}

func TestASocketOpenedByABrokerTokenResolvesThatTokenOnEveryHeartbeat(t *testing.T) {
	t.Parallel()
	for _, socket := range []struct {
		name       string
		document   bool
		withCookie bool
		liveChecks int
	}{
		{"GET /ws/live", false, false, 3},
		{"GET /ws/doc/{room}, beside a cookie that ended before the upgrade", true, true, 3},
		{"GET /ws/doc/{room}, token alone", true, false, 0},
	} {
		t.Run(socket.name, func(t *testing.T) {
			t.Parallel()
			const heartbeat = time.Second
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			rig := testserver.NewDocumentSocketTokenRig(t, heartbeat, fake)
			caller := testserver.NewBrokerCaller(t)
			const token = "a-token-holding-the-socket-open"
			answer := apitest.LiveNamedTokenAt(caller.Jkt, opened)
			var open func() (bool, string)
			var serves, refused func(*testing.T)
			if socket.document {
				rig.CreateSpec(t)
				if socket.withCookie {
					answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
					if err := rig.Sessions.RevokeSessions(context.Background(), apitest.DocumentSocketPerson); err != nil {
						t.Fatalf("sign out: %v", err)
					}
				}
				rig.Broker.Says(token, answer)
				peer := rig.OpenDocument(t, rig.ArtifactID, socket.withCookie, testserver.PresentingAt(t, caller, rig.ArtifactID, token))
				open, serves = apitest.DocumentSocketOpen(peer), peer.Barrier
				refused = func(t *testing.T) {
					t.Helper()
					connection := peer.Connection()
					testwait.Receive(t, "the document socket to close once the broker stopped holding its token live", connection.Ended)
					dropped, err := connection.DroppedWithoutCloseFrame()
					if code := connection.CloseFrame(); code != 0 {
						t.Fatalf("the document socket whose token the broker revoked closed with a close frame of %d (its last read: %v), want none: the server dropping it", code, err)
					}
					if !dropped {
						t.Fatalf("the document socket whose token the broker revoked did not end in a transport disconnect: last read: %v", err)
					}
					if lookups := rig.Logins.Looked.Load(); lookups != 0 {
						t.Fatalf("the document socket's checks looked for a cookie %d times, want none: the token admitted it", lookups)
					}
				}
			} else {
				rig.Broker.Says(token, answer)
				client := rig.OpenLiveSocket(t, caller, token)
				open = testserver.LiveSocketOpen(client)
				serves = func(t *testing.T) { client.SentNothingUnread(t, "a live socket whose token the broker holds live") }
				refused = func(t *testing.T) {
					t.Helper()
					if closed := client.CloseError(t); closed.Code != gws.ClosePolicyViolation {
						t.Fatalf("the live socket closed with %d %q once the broker stopped holding its token live, want 1008", closed.Code, closed.Text)
					}
				}
			}
			asked := rig.Broker.Count()
			lapsed := opened.Add(time.Duration(*answer.ValidFor) * time.Second)
			rig.Logins.Looked.Store(0)

			next := opened.Add(time.Duration(socket.liveChecks+1) * heartbeat)
			testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, opened.Add(heartbeat), next, heartbeat, open, socket.name)
			serves(t)

			rig.Broker.Says(token, ciphertoken.Introspection{Active: false})
			testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, next, lapsed, heartbeat, open, socket.name)
			apitest.SocketClosesAtNext(t, rig.VerifierClock, lapsed, socket.name, open)
			refused(t)
			if introspections := rig.Broker.Count() - asked; introspections != 1 {
				t.Fatalf("the socket closed after %d introspections since its upgrade, want 1, the check's at the remembered answer's end: the checks before it are answered from that answer, "+
					"and one that kept it past the introspection that refused it asks again", introspections)
			}
		})
	}
}

func TestADocumentSocketsHeartbeatPresentsNoSpentProof(t *testing.T) {
	t.Parallel()
	const heartbeat = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewDocumentSocketTokenRig(t, heartbeat, fake)
	rig.CreateSpec(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-upgrade-spent-its-proof"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	peer := rig.OpenDocument(t, rig.ArtifactID, false, testserver.PresentingAt(t, caller, rig.ArtifactID, token))

	open := apitest.DocumentSocketOpen(peer)
	testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, opened.Add(heartbeat), opened.Add(5*heartbeat), heartbeat, open, "the document socket")
	peer.Barrier(t)
}

func TestATokenSocketOutlivesAnEmptiedAddressBucket(t *testing.T) {
	t.Parallel()
	const heartbeat = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	from := time.Now()
	rig := testserver.NewDocumentSocketTokenRig(t, heartbeat, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
		o.AddressLimit = ratelimit.Limit{Every: time.Hour, Burst: 1}
		o.Now = func() time.Time {
			beats := fake.Now().Sub(opened) / heartbeat
			return from.Add(beats * (oauthwire.MaxValidFor + time.Second))
		}
	}))
	rig.CreateSpec(t)
	door := doorTo(rig.Server, rig.ArtifactID)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-holding-both-sockets-open"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	live := rig.OpenLiveSocket(t, caller, token)
	document := rig.OpenDocument(t, rig.ArtifactID, false, testserver.PresentingAt(t, caller, rig.ArtifactID, token))

	emptying := door.knock(t, door.Presenting(t, caller, "a-token-that-empties-the-bucket"))
	if emptying.opened || emptying.status != http.StatusUnauthorized || apitest.RefusalCode([]byte(emptying.body)) != "BROKER_TOKEN_NOT_ACTIVE" {
		t.Fatalf("the token the broker does not hold live was answered %d %s, want 401 BROKER_TOKEN_NOT_ACTIVE", emptying.status, strings.TrimSpace(emptying.body))
	}
	asked := rig.Broker.Count()

	apitest.DriveHeartbeats(t, fake, opened.Add(heartbeat), 3, heartbeat, 2)
	if again := rig.Broker.Count() - asked; again < 3 {
		t.Fatalf("over three checks the sockets asked the broker %d times, want at least once a check: the row does not hold the bucket against the check's own introspections", again)
	}
	document.Barrier(t)
	if !live.Open() {
		t.Fatalf("the live socket ended (%v) with its token live and the address's bucket empty", live.Err)
	}

	const fresh = "a-fresh-token-from-the-same-address"
	rig.Broker.Says(fresh, apitest.LiveNamedToken(caller.Jkt))
	if answer := door.knock(t, door.Presenting(t, caller, fresh)); answer.opened || answer.status != http.StatusTooManyRequests || apitest.RefusalCode([]byte(answer.body)) != "BROKER_TOKEN_RATE_LIMITED" {
		t.Fatalf("a fresh live token from the same address was answered %d %s, want 429 BROKER_TOKEN_RATE_LIMITED: the bucket did not stay empty",
			answer.status, strings.TrimSpace(answer.body))
	}
}

func TestADocumentSocketClosesOnASchemaSwitchWhateverAdmittedIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDocumentSocketTokenRig(t, time.Hour, nil)
	rig.CreateSpec(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-the-schema-switch-closes"
	rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
	byToken := rig.OpenDocument(t, rig.ArtifactID, false, testserver.PresentingAt(t, caller, rig.ArtifactID, token))
	byCookie := rig.OpenDocument(t, rig.ArtifactID, true, nil)

	if closed := rig.Documents.CloseDocumentSockets(); closed != 2 {
		t.Fatalf("the schema switch closed %d document sockets, want both, the token's and the cookie's", closed)
	}
	for _, socket := range []struct {
		name string
		peer *apitest.SyncedPeer
	}{{"the token's socket", byToken}, {"the cookie's socket", byCookie}} {
		testwait.Receive(t, socket.name+" to close on the schema switch", socket.peer.Connection().Ended)
		if code := socket.peer.Connection().CloseCode(); code != contracts.DocumentSchemaCloseCode {
			t.Errorf("%s closed with %d on the schema switch, want %d", socket.name, code, contracts.DocumentSchemaCloseCode)
		}
	}
}

func TestADocumentSocketClosesAtItsFirstCheckAfterItsSessionMoves(t *testing.T) {
	t.Parallel()
	const sandbox, movedTo = "019a0000-1234-7000-8000-0000000000c1", "019a0000-1234-7000-8000-0000000000c2"
	for _, move := range []struct {
		name   string
		record func(t *testing.T, rig *testserver.DocumentSocketTokenRig, assignments *workloadsession.Store)
	}{
		{"a session move to another Sandbox", func(t *testing.T, rig *testserver.DocumentSocketTokenRig, _ *workloadsession.Store) {
			apitest.SeedExec(t, rig.Database, "the session's move", `
				insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at, consumed_at, generation)
				values ($1, $2, 'box', $3, now(), now(), now())`, apitest.BrokerTestSession, model.CanonicalLogin(apitest.BrokerTestPerson), movedTo)
		}},
		{"a registration of the session for an actor", func(t *testing.T, _ *testserver.DocumentSocketTokenRig, assignments *workloadsession.Store) {
			if _, _, err := assignments.Register(t.Context(), "system:serviceaccount:watch:watch", workloadsession.Assignment{
				Session: apitest.BrokerTestSession, Principal: workloadsession.PersonPrefix + apitest.BrokerTestPerson, Runtime: workloadsession.RuntimeActor,
				Issuer: "https://actors.example", Account: "atespace", WorkloadUID: "actor-1", Thumbprint: strings.Repeat("A", 43), Generation: 1,
			}); err != nil {
				t.Fatalf("register the actor: %v", err)
			}
		}},
	} {
		t.Run(move.name, func(t *testing.T) {
			t.Parallel()
			const heartbeat = time.Second
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			assignments := &workloadsession.Store{Table: "session_assignments", Hold: 10 * time.Second}
			rig := testserver.NewDocumentSocketTokenRig(t, heartbeat, fake, func(config *apitest.DocumentSocketRigConfig) {
				config.Verifier = append(config.Verifier, func(options *ciphertoken.Options) {
					options.Sessions = workloadsession.New(workloadsession.Config{}, assignments, nil, fake)
				})
			})
			assignments.DB = rig.Database.Pool
			rig.CreateSpec(t)
			caller := testserver.NewBrokerCaller(t)
			const token = "a-pods-token-holding-the-socket-open"
			answer := apitest.LiveNamedTokenAt(caller.Jkt, opened)
			answer.PersonPod, answer.SandboxUID = true, sandbox
			rig.Broker.Says(token, answer)
			peer := rig.OpenDocument(t, rig.ArtifactID, false, testserver.PresentingAt(t, caller, rig.ArtifactID, token))
			open := apitest.DocumentSocketOpen(peer)
			next := opened.Add(2 * heartbeat)
			testserver.SocketChecksResolve(t, rig.Served, fake, rig.VerifierClock, opened.Add(heartbeat), next, heartbeat, open, move.name)
			peer.Barrier(t)
			move.record(t, rig, assignments)
			apitest.SocketClosesAtNext(t, rig.VerifierClock, next, move.name, open)
			testwait.Receive(t, "the document socket to close at its first check after "+move.name, peer.Connection().Ended)
		})
	}
}
