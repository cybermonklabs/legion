//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestLiveSocketCookieBuildCutover(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Store: database, Identity: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions},
	}, nil)
	apitest.OneSettledBuild(t, database)
	generation, err := sessions.EnsureSession(t.Context(), "alice")
	if err != nil {
		t.Fatalf("establish alice's session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice", generation, apitest.TestSigningKey, true))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	signedIn := http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}}
	invalidCookie := http.Header{"Cookie": {cookie.Name + "=not-a-session"}}
	invalidBearer := signedIn.Clone()
	invalidBearer.Set("Authorization", "Bearer not-a-token")

	for _, row := range []struct {
		name       string
		query      string
		header     http.Header
		wantStatus int
		wantCode   string
	}{
		{"cookie without build", "", signedIn, http.StatusBadRequest, "WEB_BUILD_REQUIRED"},
		{"cookie with explicit empty build", "?" + contracts.LiveSocketWebBuildParam + "=", signedIn, http.StatusBadRequest, "WEB_BUILD_REQUIRED"},
		{"cookie with dev build", "?" + url.Values{contracts.LiveSocketWebBuildParam: {"dev"}}.Encode(), signedIn, http.StatusSwitchingProtocols, ""},
		{"cookie with current build", "?" + url.Values{contracts.LiveSocketWebBuildParam: {"/assets/index-new.js"}}.Encode(), signedIn, http.StatusSwitchingProtocols, ""},
		{"no credential without build", "", nil, http.StatusUnauthorized, "NO_IDENTITY"},
		{"invalid cookie without build", "", invalidCookie, http.StatusUnauthorized, "NO_IDENTITY"},
		{"invalid bearer with valid cookie without build", "", invalidBearer, http.StatusUnauthorized, "UNAUTHORIZED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := rig.Url + row.query
			if row.wantStatus == http.StatusSwitchingProtocols {
				client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, target, row.header).
					ServedBy(database).Read()
				client.SendText(t, []byte(`{"type":"unsubscribe"}`))
				client.Refusal(t, "", "INVALID_FRAME")
				if !client.Open() {
					t.Fatal("the socket ended, want it served")
				}
				return
			}

			conn, response, err := apitest.DialLive(t, gws.DefaultDialer, target, row.header)
			if conn != nil {
				_ = conn.Close()
			}
			if err == nil {
				t.Fatalf("the upgrade succeeded, want HTTP %d %s before upgrade", row.wantStatus, row.wantCode)
			}
			if response == nil {
				t.Fatalf("dial: %v, with no HTTP response", err)
			}
			defer response.Body.Close()
			if response.StatusCode != row.wantStatus {
				t.Fatalf("the upgrade answered HTTP %d, want %d %s", response.StatusCode, row.wantStatus, row.wantCode)
			}
			var refusal core.ErrorBodyForTest
			if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil {
				t.Fatalf("decode the upgrade's HTTP refusal: %v", err)
			}
			if refusal.Code != row.wantCode {
				t.Fatalf("the upgrade answered HTTP %d %+v, want code %s", response.StatusCode, refusal, row.wantCode)
			}
			rig.Sockets(t, 0)
		})
	}
}

func TestLiveSocketCallersWithoutBuildRemainServed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		arrange func(*testing.T) (*testserver.LiveSocketRig, http.Header)
		refused bool
	}{
		{"shared bearer", func(t *testing.T) (*testserver.LiveSocketRig, http.Header) {
			return testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil), apitest.WithBearer("agent-token")
		}, false},
		{"personal token", func(t *testing.T) (*testserver.LiveSocketRig, http.Header) {
			rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
			return rig, apitest.WithBearer(testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson))
		}, false},
		{"broker session", func(t *testing.T) (*testserver.LiveSocketRig, http.Header) {
			broker := ciphertokentest.NewStubBroker(t)
			caller := testserver.NewBrokerCaller(t)
			const token = "a-live-socket-session-token"
			broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
			rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{BrokerTokens: apitest.StubBrokerTokens(t, broker)}, nil)
			return rig, caller.Presenting(t, http.MethodGet, "/ws/live", token, nil).Header
		}, false},
		{"service token", func(t *testing.T) (*testserver.LiveSocketRig, http.Header) {
			issuer := apitest.NewServiceTokenIssuer(t)
			rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)}, nil)
			return rig, apitest.WithBearer(issuer.MintMethod(t, apitest.ServiceTokenAudience))
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, header := row.arrange(t)
			apitest.OneSettledBuild(t, rig.Database)
			if row.refused {
				conn, response, err := gws.DefaultDialer.Dial(rig.Url, header)
				if conn != nil {
					_ = conn.Close()
				}
				if err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
					t.Fatalf("service-account WebSocket upgrade: response %v, error %v, want HTTP 401", response, err)
				}
				_ = response.Body.Close()
				return
			}
			client := rig.Open(t, gws.DefaultDialer, header).Read()
			client.SendText(t, []byte(`{"type":"unsubscribe"}`))
			client.Refusal(t, "", "INVALID_FRAME")
			if !client.Open() {
				t.Fatal("the socket ended, want the caller served without a build")
			}
		})
	}
}
