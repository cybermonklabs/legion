//go:build testhooks

package routes_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/horizontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const lookupCheck = time.Second

func serveLiveSockets(t *testing.T, deps core.Deps) *httptest.Server {
	t.Helper()
	deps.LiveSocketClock = clocktest.Held()
	deps.LiveSocketPingClock = clocktest.Held()
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
	server := httptest.NewServer(mux)
	testcleanup.Add(t, server.Close)
	return server
}

func TestTheEventFeedClosesOnceItsPersonNoLongerResolves(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	person := &apitest.EndableIdentity{}
	logins := &apitest.CountedLogins{Identity: person}
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: logins, AgentTokens: apitest.SharedAgentTokens(t, "agent-token"), Docs: documents, Events: broker,
		CredentialCheck: lookupCheck, Clock: fake,
		HorizonStallAfter: horizontest.StallWarning, HorizonWarnEvery: horizontest.StallWarning,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	server := serveLiveSockets(t, deps)

	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", nil).ServedBy(database).Read()
	testserver.SubscribeEvents(t, client, "events", nil)
	next := apitest.ResolvedThrough(t, fake, opened.Add(lookupCheck), 1, lookupCheck, logins)

	person.Ended.Store(true)
	apitest.ClosesAtTheNextLookup(t, fake, next, logins, "the event feed's socket", testserver.LiveSocketOpen(client), func() {
		if closed := client.CloseError(t); closed.Code != gws.ClosePolicyViolation {
			t.Fatalf("the event feed's socket closed with %d %q once its person stopped resolving, want 1008", closed.Code, closed.Text)
		}
	})
}

func TestDocumentSocketClosesOnceItsPersonNoLongerResolves(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*testing.T, *apitest.DocumentSocketRig){
		"the sign-in pool drops them from the group": func(t *testing.T, rig *apitest.DocumentSocketRig) {
			rig.Pool.UpdateGrants(func(claims map[string]any) { claims["cognito:groups"] = []string{"other-group"} })
			if _, found, err := rig.People.Membership(context.Background(), rig.Email); err != nil || !found {
				t.Fatalf("the member's membership: found %t, %v", found, err)
			}
			if _, err := rig.Database.Pool.Exec(context.Background(), `update people set confirmed_at = now() - interval '2 hours' where email = $1`, rig.Email); err != nil {
				t.Fatalf("date the confirmation two hours back: %v", err)
			}
		},
		"they sign out": func(t *testing.T, rig *apitest.DocumentSocketRig) {
			if err := rig.Sessions.RevokeSessions(context.Background(), rig.Email); err != nil {
				t.Fatalf("sign out: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			rig := testserver.NewDocumentSocketRig(t, lookupCheck, fake)
			peer := &apitest.SyncedPeer{
				WsURL: "ws" + strings.TrimPrefix(rig.Server.URL, "http") + "/ws/doc/" + rig.ArtifactID, Sockets: rig.Sockets,
				Headers: http.Header{"Cookie": []string{rig.Cookie.Name + "=" + rig.Cookie.Value}}, ArtifactID: rig.ArtifactID, Doc: crdt.New(),
			}
			peer.Connect(t)
			testcleanup.Add(t, peer.Close)

			next := apitest.ResolvedThrough(t, fake, opened.Add(lookupCheck), 3, lookupCheck, rig.Logins)
			peer.AppendParagraph(t, "typed while a member")
			peer.Barrier(t)
			if refreshes := rig.Pool.Refreshes(); refreshes != 0 {
				t.Fatalf("the sign-in pool was asked %d times within the hour, want 0", refreshes)
			}

			end(t, rig)
			apitest.ClosesAtTheNextLookup(t, fake, next, rig.Logins, "the document socket", apitest.DocumentSocketOpen(peer), func() {
				testwait.Receive(t, "the document socket's close at the first check after its person's session ended", peer.Connection().Ended)
			})
			if generation, _, err := rig.Sessions.CurrentSessionGeneration(context.Background(), rig.Email); err != nil || generation != rig.Generation+1 {
				t.Fatalf("session generation after the session ended = %d (%v), want %d", generation, err, rig.Generation+1)
			}

			if _, err := apitest.ReplaceDocumentText(rig.Database, rig.Documents, rig.ArtifactID, "written after the session ended", model.Actor{Kind: "user", ID: "bob@d.example"}); err != nil {
				t.Fatalf("edit the document after the close: %v", err)
			}
			if text, err := rig.Documents.Text(context.Background(), rig.ArtifactID); err != nil || !strings.Contains(text, "written after the session ended") {
				t.Fatalf("room text after the edit = %q (%v)", text, err)
			}
			peer.AssertTextLacks(t, "written after the session ended")
			connection, response, err := apitest.DialLive(t, gws.DefaultDialer, peer.WsURL, peer.Headers)
			if connection != nil {
				_ = connection.Close()
			}
			if err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
				t.Fatalf("reconnect after the session ended: response=%#v err=%v, want a 401 handshake", response, err)
			}
		})
	}
}

func TestASignInIssuerOutageAnswersTheAPIAndTheDocumentSocket503AndKeepsTheSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDocumentSocketRig(t, time.Hour, clocktest.New(time.Now()))
	ctx := context.Background()
	signedIn, found, err := rig.People.Membership(ctx, rig.Email)
	if err != nil || !found {
		t.Fatalf("the member's membership: found %t, %v", found, err)
	}
	if _, err := rig.Database.Pool.Exec(ctx, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, rig.Email); err != nil {
		t.Fatalf("date the confirmation two hours back: %v", err)
	}
	rig.Pool.FailToken(http.StatusServiceUnavailable, "")

	whoami := func() (int, string) {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, rig.Server.URL+"/api/v1/whoami", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.AddCookie(rig.Cookie)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("GET /api/v1/whoami: %v", err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(body)
	}
	socket := func() (int, string) {
		t.Helper()
		header := http.Header{"Cookie": []string{rig.Cookie.Name + "=" + rig.Cookie.Value}}
		connection, response, err := apitest.DialLive(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+"/ws/doc/"+rig.ArtifactID, header)
		if connection != nil {
			_ = connection.Close()
		}
		if response == nil {
			t.Fatalf("the document socket's handshake got no answer: %v", err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(body)
	}
	if status, body := whoami(); status != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"SIGNIN_UNAVAILABLE"`) {
		t.Fatalf("GET /api/v1/whoami while the issuer answers 503: %d %s, want 503 SIGNIN_UNAVAILABLE", status, body)
	}
	if status, body := socket(); status != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"SIGNIN_UNAVAILABLE"`) {
		t.Fatalf("the document socket's handshake while the issuer answers 503: %d %s, want 503 SIGNIN_UNAVAILABLE", status, body)
	}
	if generation, _, err := rig.Sessions.CurrentSessionGeneration(ctx, rig.Email); err != nil || generation != rig.Generation {
		t.Fatalf("session generation during the outage = %d (%v), want %d", generation, err, rig.Generation)
	}
	if kept, _, err := rig.People.Membership(ctx, rig.Email); err != nil || kept.RefreshToken != signedIn.RefreshToken {
		t.Fatalf("the membership during the outage kept its refresh token: %t (%v), want true", kept.RefreshToken == signedIn.RefreshToken, err)
	}

	rig.Pool.FailToken(0, "")
	if status, body := whoami(); status != http.StatusOK || !strings.Contains(body, rig.Email) {
		t.Fatalf("GET /api/v1/whoami once the issuer answers: %d %s, want 200 naming %s", status, body, rig.Email)
	}
	if status, body := socket(); status != http.StatusSwitchingProtocols {
		t.Fatalf("the document socket's handshake once the issuer answers: %d %s, want 101", status, body)
	}
}

func TestAgentStreamClosesOnceItsViewerNoLongerResolves(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	person := &apitest.EndableIdentity{}
	logins := &apitest.CountedLogins{Identity: person}
	source := agentstream.NewMemory()
	source.SetResponder(apitest.PlannerSessionID, true)
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: logins, AgentTokens: apitest.SharedAgentTokens(t, "agent-token"), Docs: documents, Events: broker,
		AgentStream: source, CredentialCheck: lookupCheck, Clock: fake,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	server := serveLiveSockets(t, deps)

	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", nil).Read()
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	if data := client.AgentFrame(t, "agent", "responder"); data != `{"v":1,"responding":true}` {
		t.Fatalf("the agent view's first frame has data %s, want the session responding", data)
	}
	next := apitest.ResolvedThrough(t, fake, opened.Add(lookupCheck), 1, lookupCheck, logins)

	person.Ended.Store(true)
	apitest.ClosesAtTheNextLookup(t, fake, next, logins, "the agent view's socket", testserver.LiveSocketOpen(client), func() {
		if closed := client.CloseError(t); closed.Code != gws.ClosePolicyViolation {
			t.Fatalf("the agent view's socket closed with %d %q once its viewer stopped resolving, want 1008", closed.Code, closed.Text)
		}
	})
	apitest.WaitUntil(t, "the closed socket's view leaves the session's frames", func() bool { return source.Viewers(apitest.PlannerSessionID) == 0 })
}
