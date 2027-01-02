//go:build testhooks

package access_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

type moveCall func(fields map[string]string) (method, path string, body map[string]string)

func (call moveCall) by(t *testing.T, handler http.Handler, token string, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	method, path, body := call(fields)
	return apitest.AgentRequest(t, handler, method, path, body, token)
}

type moveCalls struct {
	reserve, consume, assign moveCall
	noProof, noSandbox       string
	unfit, unfitWords        string
	onRequests               []string
}

func posted(path string) moveCall {
	return func(fields map[string]string) (string, string, map[string]string) {
		return http.MethodPost, "/api/v2/session-moves" + path, fields
	}
}

func atTheSession(method, state string) moveCall {
	return func(fields map[string]string) (string, string, map[string]string) {
		body := maps.Clone(fields)
		delete(body, "session_id")
		if state != "" {
			body["state"] = state
		}
		return method, "/api/internal/session-moves/" + url.PathEscape(fields["session_id"]), body
	}
}

var (
	postedMoves = moveCalls{
		reserve: func(fields map[string]string) (string, string, map[string]string) {
			body := maps.Clone(fields)
			delete(body, "session_id")
			return posted("")(body)
		},
		consume: posted("/consume"), assign: posted("/assign"), noProof: "NOT_AUTHOR", noSandbox: "INVALID_ASK",
		onRequests: []string{"POST /api/v2/session-moves", "POST /api/v2/session-moves/consume", "POST /api/v2/session-moves/assign"},
		unfit:      "INVALID_JSON", unfitWords: "invalid session move reservation body",
	}
	internalMoves = moveCalls{
		reserve: atTheSession(http.MethodPut, ""), consume: atTheSession(http.MethodPatch, "consumed"), assign: atTheSession(http.MethodPatch, "assigned"),
		noProof: "INVALID_INPUT", noSandbox: "INVALID_INPUT", unfit: "INVALID_INPUT",
		unfitWords: "body: it does not fit what this operation takes, and it can hold a secret, so this refusal quotes nothing of it",
	}
)

func atEachMoveAddress(t *testing.T, test func(t *testing.T, calls moveCalls)) {
	t.Helper()
	for name, calls := range map[string]moveCalls{"api v2": postedMoves, "api internal": internalMoves} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, calls)
		})
	}
}

const (
	boxMoveProof      = "the-box-registration-proof"
	legacyMoveAccount = "system:serviceaccount:agent-sessions:agent-session"
)

type moveListener struct {
	URL   string
	reads atomic.Int32
}

func listenerWithMoves(t *testing.T, registrations map[[2]string]any) *moveListener {
	t.Helper()
	listener := &moveListener{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		registration, held := registrations[[2]string{strings.TrimPrefix(r.URL.Path, "/v1/registry/"), r.URL.Query().Get("view")}]
		if !held {
			http.NotFound(w, r)
			return
		}
		listener.reads.Add(1)
		core.WriteJSON(w, http.StatusOK, registration)
	}))
	testcleanup.Add(t, server.Close)
	listener.URL = server.URL
	return listener
}

func liveBoxRegistration(box *testserver.BrokerCaller) map[string]string {
	return map[string]string{
		"session_id": apitest.BrokerTestSession, "registration_principal": "person:" + apitest.BrokerTestPerson,
		"key_thumbprint": box.Jkt, "proof_hash": apitest.MoveProofHash(boxMoveProof),
	}
}

func stoppedLegacyRegistration(session string) listenerwire.StoppedMoveRegistration {
	return listenerwire.StoppedMoveRegistration{SessionID: session, Principal: "service:" + legacyMoveAccount, KeyThumbprint: "old-key"}
}

func legacyWatchServer(listener *moveListener, issuer *apitest.ServiceTokenIssuer) testserver.TestServerOptions {
	watch := core.ServiceSubject{Issuer: "central", Subject: apitest.SessionMoveWatch}
	return testserver.TestServerOptions{
		EnvoyURL:             listener.URL,
		Oidc:                 oidc.NewVerifierSet([]oidc.NamedIssuer{{Name: "central", URL: issuer.URL()}}, apitest.ServiceTokenAudience),
		SessionMoveConsumers: []core.ServiceSubject{watch},
		SessionMoveLegacy:    core.SessionMoveLegacy{Watch: watch, Account: legacyMoveAccount},
	}
}

func signInOnABox(rig *testserver.BrokerTokenRig, box *testserver.BrokerCaller) {
	token := apitest.PersonScopedTokenAnswer(box.Jkt)
	token.Machine = "box@project.iam.gserviceaccount.com"
	rig.Broker.Says("box", token)
}
