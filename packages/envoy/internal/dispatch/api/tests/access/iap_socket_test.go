//go:build testhooks

package access_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestALiveSocketBehindIAPRotatesWhenItsUpgradesAssertionExpires(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	judged := clocktest.New(time.Now())
	iap := apitest.NewIAPSocketKeys(t, database, judged)
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Store: database, CredentialCheck: check, Identity: iap.Identity, Clock: fake, LiveSocketClock: clocktest.Held(),
	}, nil)

	const lifetime = 2 * time.Second
	expiring := iap.Expiring(t, lifetime)
	short := rig.DialBuild(t, "dev", expiring)
	long := rig.DialBuild(t, "dev", iap.Assertion(t, judged.Now().Add(9*time.Minute)))

	judged.Set(iap.PastExpiry(t, expiring))
	first := opened.Add(check)
	apitest.AwaitArmedCountAt(t, fake, "both sockets' first check", first, 2)
	next := apitest.DriveHeartbeats(t, fake, first, 1, check, 1)
	closed := short.CloseError(t)
	if closed.Code != contracts.LiveSocketMaxAgeClose || closed.Text != core.LiveSocketCredentialExpiredReasonForTest {
		t.Fatalf("the socket whose upgrade's assertion expired closed with %d %q, want %d %q, which a page answers by reopening at once",
			closed.Code, closed.Text, contracts.LiveSocketMaxAgeClose, core.LiveSocketCredentialExpiredReasonForTest)
	}
	apitest.DriveHeartbeats(t, fake, next, 3, check, 1)
	select {
	case <-long.Ended:
		t.Fatalf("control: the socket on a nine-minute assertion ended: %v", long.Err)
	default:
	}
	if status := rig.RefusedBuild(t, "dev", expiring); status != http.StatusUnauthorized {
		t.Fatalf("a reopen that carried the expired assertion again was refused %d, want 401", status)
	}
	reopened := rig.DialBuild(t, "dev", iap.Assertion(t, judged.Now().Add(9*time.Minute)))
	reopened.Send(t, access.LiveUnsubscribe{Type: "unsubscribe"})
	reopened.Refusal(t, "", "INVALID_FRAME")
}

type switchedIdentity struct {
	current atomic.Pointer[identity.IAPIdentity]
}

func newSwitchedIdentity(initial identity.IAPIdentity) *switchedIdentity {
	switched := &switchedIdentity{}
	switched.swap(initial)
	return switched
}

func (s *switchedIdentity) Login(r *http.Request) (string, error) { return s.current.Load().Login(r) }

func (s *switchedIdentity) swap(next identity.IAPIdentity) { s.current.Store(&next) }

type iapChange struct {
	name  string
	apply func(t *testing.T, iap apitest.IapSocketKeys) identity.IAPIdentity
}

var iapChanges = []iapChange{
	{"IAP's key withdrawn", func(t *testing.T, iap apitest.IapSocketKeys) identity.IAPIdentity {
		rotated := oidctest.New(t)
		rotated.Publish(oidctest.NewES256Key(t, iap.Signing.KeyID()))
		changed := iap.Identity
		changed.Verifier = oidc.NewIAPVerifierOn(apitest.IapSocketAudience, oidc.NewKeysAt(rotated.URL()+"/keys", oidc.WithWaitArm(testwait.BoundArm(t))), iap.Clock)
		return changed
	}},
	{"the person no longer admitted", func(t *testing.T, iap apitest.IapSocketKeys) identity.IAPIdentity {
		changed := iap.Identity
		changed.Rule = identity.DomainRule{Domain: "other.example"}
		return changed
	}},
}

func TestALiveSocketBehindIAPClosesWhenItsExpiredAssertionIsAlsoWrong(t *testing.T) {
	t.Parallel()
	for _, change := range iapChanges {
		t.Run(change.name, func(t *testing.T) {
			database := storetest.Open(t)
			judged := clocktest.New(time.Now())
			iap := apitest.NewIAPSocketKeys(t, database, judged)
			switched := newSwitchedIdentity(iap.Identity)
			const check = time.Second
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
				Store: database, CredentialCheck: check, Identity: switched, Clock: fake, LiveSocketClock: clocktest.Held(),
			}, nil)
			(*api.ServerSocketCheckBoundForTest(rig.Served)) = apitest.RunLeft(t)
			expiring := iap.Expiring(t, time.Second)
			socket := rig.DialBuild(t, "dev", expiring)
			judged.Set(iap.PastExpiry(t, expiring))
			switched.swap(change.apply(t, iap))
			first := opened.Add(check)
			fake.AwaitArmedAt(t, "the socket's first check", first)
			fake.Set(first)
			if closed := socket.CloseError(t); closed.Code != gws.ClosePolicyViolation {
				t.Fatalf("the socket whose upgrade's assertion expired, %s, closed with %d %q, want %d: it is refused, not rotated",
					change.name, closed.Code, closed.Text, gws.ClosePolicyViolation)
			}
			if status := rig.RefusedBuild(t, "dev", iap.Assertion(t, judged.Now().Add(9*time.Minute))); status != http.StatusUnauthorized {
				t.Fatalf("%s: a reopen with a fresh assertion was answered %d, want 401", change.name, status)
			}
		})
	}
}

type iapDocumentRig struct {
	iap        apitest.IapSocketKeys
	switched   *switchedIdentity
	server     *httptest.Server
	sockets    *apitest.ServedSockets
	documents  *servedDocuments
	database   *store.Store
	artifactID string
	check      time.Duration
	served     *api.ServerForTest
}

type servedDocuments struct {
	*docs.Service
	mu    sync.Mutex
	first context.Context
	count int
}

func (d *servedDocuments) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.Record(r)
	d.Service.ServeHTTP(w, r)
}

func (d *servedDocuments) Record(r *http.Request) {
	d.mu.Lock()
	if d.first == nil {
		d.first = r.Context()
	}
	d.count++
	d.mu.Unlock()
}

func (d *servedDocuments) served(t *testing.T) context.Context {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.first == nil {
		t.Fatal("the document service has served no socket")
	}
	return d.first
}

func (d *servedDocuments) handed() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.count
}

func newIAPDocumentRig(t *testing.T, check time.Duration, clk, judged clock.Clock) *iapDocumentRig {
	t.Helper()
	database := storetest.Open(t)
	rig := &iapDocumentRig{iap: apitest.NewIAPSocketKeys(t, database, judged), check: check, database: database}
	rig.switched = newSwitchedIdentity(rig.iap.Identity)
	broker := events.NewBroker()
	giveUp := clock.DeadlineAt(testwait.GiveUpAt(t))
	documents := docs.New(docs.Deps{
		Store: database, Events: broker, Identity: rig.switched, Clock: clocktest.New(time.Now()),
		PeerWriteDeadline: giveUp, CloseFrameDeadline: giveUp,
	})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	rig.documents = &servedDocuments{Service: documents}
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: rig.switched, AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL: apitest.TestServerURL, Docs: rig.documents, Events: broker, CredentialCheck: check, Clock: clk,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	rig.served = api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, rig.served) })
	rig.sockets = &apitest.ServedSockets{Finished: make(map[string]chan struct{})}
	rig.server = httptest.NewServer(rig.sockets.Serve(mux.ServeHTTP))
	testcleanup.Add(t, rig.server.Close)

	viaIAP := func(method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode request: %v", err)
		}
		request := httptest.NewRequest(method, target, bytes.NewReader(encoded))
		for name, values := range rig.iap.Assertion(t, rig.iap.Clock.Now().Add(9*time.Minute)) {
			request.Header[name] = values
		}
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		return response
	}
	if response := viaIAP(http.MethodPost, "/api/v2/projects", map[string]string{"key": "TEST", "name": "Test"}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := viaIAP(http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "Live document", "spec": "The spec."})
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	rig.artifactID = apitest.DecodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created).PrimaryArtifactID
	return rig
}

func (rig *iapDocumentRig) OpenDocument(t *testing.T, headers http.Header) *apitest.SyncedPeer {
	t.Helper()
	peer := &apitest.SyncedPeer{
		WsURL: "ws" + strings.TrimPrefix(rig.server.URL, "http") + "/ws/doc/" + rig.artifactID, Sockets: rig.sockets,
		Headers: headers, ArtifactID: rig.artifactID, Doc: crdt.New(),
	}
	peer.Connect(t)
	testcleanup.Add(t, peer.Close)
	return peer
}

func TestADocumentSocketBehindIAPReopensWhenItsUpgradesAssertionExpires(t *testing.T) {
	t.Parallel()
	ended := iapDocumentEnd(t)
	short, long, rig := ended.short, ended.long, ended.rig
	awaitDocumentSocketEnded(t, short)
	apitest.DriveHeartbeats(t, ended.fake, ended.next, 3, rig.check, 1)
	select {
	case <-long.Connection().Ended:
		t.Fatalf("control: the document socket on a nine-minute assertion ended with %d", long.Connection().CloseCode())
	default:
	}
	long.Barrier(t)
	rig.OpenDocument(t, rig.iap.Assertion(t, rig.iap.Clock.Now().Add(9*time.Minute))).Barrier(t)
}

func TestADocumentSocketBehindIAPClosesWhenItsExpiredAssertionIsAlsoWrong(t *testing.T) {
	t.Parallel()
	for _, change := range iapChanges {
		t.Run(change.name, func(t *testing.T) {
			const check = time.Second
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			judged := clocktest.New(time.Now())
			rig := newIAPDocumentRig(t, check, fake, judged)
			(*api.ServerSocketCheckBoundForTest(rig.served)) = apitest.RunLeft(t)
			expiring := rig.iap.Expiring(t, 2*time.Second)
			peer := rig.OpenDocument(t, expiring)
			judged.Set(rig.iap.PastExpiry(t, expiring))
			rig.switched.swap(change.apply(t, rig.iap))
			first := opened.Add(check)
			fake.AwaitArmedAt(t, "the document socket's first check", first)
			fake.Set(first)
			testwait.Receive(t, fmt.Sprintf("the document socket whose upgrade's assertion expired, %s, to close", change.name), peer.Connection().Ended)
			connection := peer.Connection()
			dropped, err := connection.DroppedWithoutCloseFrame()
			if code := connection.CloseFrame(); code != 0 {
				t.Fatalf("the document socket whose upgrade's assertion expired, %s, closed with a close frame of %d (its last read: %v), want none: it is refused, not rotated",
					change.name, code, err)
			}
			if !dropped {
				t.Fatalf("the document socket whose upgrade's assertion expired, %s, did not end in a transport disconnect: last read: %v",
					change.name, err)
			}
		})
	}
}

func TestOnlyAnExpiredCredentialRotatesASocket(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"an expired IAP assertion", identity.ErrCredentialExpired, core.ErrCredentialExpiredForTest},
		{"no identity", identity.ErrNoIdentity, context.Canceled},
		{"the sign-in issuer down", identity.ErrSignInUnavailable, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			_, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
			served := testserver.DirectServer(deps)
			cause := make(chan error, 1)
			handler := api.ServerWhileCallerResolvesForTest(served, func(*http.Request) error { return tc.err }, nil, func(w http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
				cause <- context.Cause(r.Context())
			})
			go handler(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ws/live", nil))
			first := opened.Add(deps.CredentialCheck)
			fake.AwaitArmedAt(t, "the socket's first check", first)
			fake.Set(first)
			if got := testwait.Receive(t, "the check's refusal to end the socket's request, with its cause", cause); !errors.Is(got, tc.want) {
				t.Fatalf("the check's refusal %v cancelled the socket with %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

const poolMarkSocketPath = "/ws/doc/1d1d1d1d-0000-4000-8000-000000000001"

// If this test fails because it is brittle, delete it.
func TestASocketHeartbeatTakesAPoolMarkOfItsOwn(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	_, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
	served := testserver.DirectServer(deps)
	held, release := poolguard.HoldsConnection(t.Context())
	defer release()
	requestContext, cancel := context.WithCancel(held)
	testcleanup.Add(t, cancel)
	checked := make(chan error, 1)
	handler := api.ServerWhileCallerResolvesForTest(served, func(check *http.Request) error {
		select {
		case checked <- poolguard.Check(check.Context()):
		default:
		}
		return nil
	}, nil, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	go handler(httptest.NewRecorder(), httptest.NewRequestWithContext(requestContext, http.MethodGet, poolMarkSocketPath, nil))
	first := opened.Add(deps.CredentialCheck)
	fake.AwaitArmedAt(t, "the socket's first check", first)
	fake.Set(first)
	if err := testwait.Receive(t, "the check to read its own pool mark", checked); err != nil {
		t.Fatalf("the check found its pool mark holding a connection (%v) while the request's mark held one: it shares the request's mark", err)
	}
}

type iapDocumentEnded struct {
	short, long *apitest.SyncedPeer
	rig         *iapDocumentRig
	fake        *clocktest.Fake
	next        time.Time
}

func iapDocumentEnd(t *testing.T) iapDocumentEnded {
	t.Helper()
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	judged := clocktest.New(time.Now())
	rig := newIAPDocumentRig(t, time.Second, fake, judged)
	expiring := rig.iap.Expiring(t, 3*time.Second)
	short := rig.OpenDocument(t, expiring)
	ended := rig.documents.served(t)
	long := rig.OpenDocument(t, rig.iap.Assertion(t, judged.Now().Add(9*time.Minute)))
	judged.Set(rig.iap.PastExpiry(t, expiring))
	first := opened.Add(rig.check)
	apitest.AwaitArmedCountAt(t, fake, "both document sockets' first check", first, 2)
	next := apitest.DriveHeartbeats(t, fake, first, 1, rig.check, 1)
	testwait.Receive(t, "the API's end of the request of the document socket whose upgrade's assertion expired", ended.Done())
	if cause := context.Cause(ended); !errors.Is(cause, core.ErrCredentialExpiredForTest) {
		t.Fatalf("the request of the document socket whose upgrade's assertion expired ended with %v, want the API's %v", cause, core.ErrCredentialExpiredForTest)
	}
	return iapDocumentEnded{short: short, long: long, rig: rig, fake: fake, next: next}
}

func awaitDocumentSocketEnded(t *testing.T, peer *apitest.SyncedPeer) {
	t.Helper()
	testwait.Receive(t, "the end of the document socket whose upgrade's assertion expired", peer.Connection().Ended)
	if code := peer.Connection().CloseFrame(); code != contracts.DocumentAdmissionRevokedCloseCode {
		t.Fatalf("the document socket whose upgrade's assertion expired ended with close frame %d (0 for none), want %d, on which the provider reconnects",
			code, contracts.DocumentAdmissionRevokedCloseCode)
	}
}

func TestADocumentSocketWhoseAssertionExpiredGetsNoRoomUpdateAfterItsEnd(t *testing.T) {
	t.Parallel()
	ended := iapDocumentEnd(t)
	short, long := ended.short, ended.long
	mark := "afterend" + uuid.NewString()
	long.AppendParagraph(t, mark)
	long.Barrier(t)
	awaitDocumentSocketEnded(t, short)
	short.AssertTextLacks(t, mark)
}
