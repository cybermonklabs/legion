//go:build testhooks

package access_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const (
	requestedSandbox = "019a0000-1234-7000-8000-0000000000d1"
	otherSandbox     = "019a0000-1234-7000-8000-0000000000d2"
)

func TestARequestManagesASessionMoveAsTheOwner(t *testing.T) {
	t.Parallel()
	const proof = "the-box-registration-proof"
	box := testserver.NewBrokerCaller(t)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/registry/"+apitest.BrokerTestSession || r.URL.Query().Get("view") != "live-move-registration" {
			http.NotFound(w, r)
			return
		}
		core.WriteJSON(w, http.StatusOK, map[string]string{
			"session_id": apitest.BrokerTestSession, "registration_principal": "person:" + apitest.BrokerTestPerson,
			"key_thumbprint": box.Jkt, "proof_hash": apitest.MoveProofHash(proof),
		})
	}))
	testcleanup.Add(t, listener.Close)
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Oidc: issuer.Verifier(t), SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
	})
	token := apitest.PersonScopedTokenAnswer(box.Jkt)
	token.Machine = "box@project.iam.gserviceaccount.com"
	rig.Broker.Says("box", token)
	handler := testserver.RoutesOnRequests(t, rig.Database, rig.Served,
		"POST /api/v2/session-moves", "POST /api/v2/session-moves/consume", "POST /api/v2/session-moves/assign")
	reserve := func(sandbox string) *httptest.ResponseRecorder {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, box.Presenting(t, http.MethodPost, "/api/v2/session-moves", "box",
			map[string]string{"sandbox_uid": sandbox, "registration_proof": proof}))
		return answer
	}
	watch := issuer.MintAs(t, apitest.SessionMoveWatch)
	asWatch := func(action, sandbox, generation string) *httptest.ResponseRecorder {
		body := map[string]string{"sandbox_uid": sandbox, "session_id": apitest.BrokerTestSession, "person": apitest.BrokerTestPerson}
		if generation != "" {
			body["generation"] = generation
		}
		return apitest.AgentRequest(t, handler, http.MethodPost, "/api/v2/session-moves/"+action, body, watch)
	}

	apitest.RequireTaken(t, "reserve the move", reserve(requestedSandbox), http.StatusCreated)
	apitest.RequireRefused(t, reserve(otherSandbox), http.StatusForbidden, "NOT_AUTHOR")
	apitest.RequireTaken(t, "consume the move", asWatch("consume", requestedSandbox, ""), http.StatusOK)
	next := time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano)
	assigned := asWatch("assign", otherSandbox, next)
	apitest.RequireTaken(t, "assign the next Sandbox", assigned, http.StatusOK)
	if got := apitest.DecodeBody[access.SessionMoveConsumedForTest](t, assigned); got.SessionID != apitest.BrokerTestSession || got.Person != apitest.BrokerTestPerson {
		t.Errorf("the assignment names %+v, want the session and its person", got)
	}
	apitest.RequireRefused(t, asWatch("consume", requestedSandbox, ""), http.StatusConflict, "ALREADY_ACTIONED")
}

func TestARequestAssignsALegacyMoveAsTheOwner(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:agent-sessions:agent-session"
	var reads atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/registry/"+apitest.BrokerTestSession || r.URL.Query().Get("view") != listenerwire.StoppedMoveRegistrationView {
			http.NotFound(w, r)
			return
		}
		reads.Add(1)
		core.WriteJSON(w, http.StatusOK, listenerwire.StoppedMoveRegistration{
			SessionID: apitest.BrokerTestSession, Principal: "service:" + account, KeyThumbprint: "old-key",
		})
	}))
	testcleanup.Add(t, listener.Close)
	issuer := apitest.NewServiceTokenIssuer(t)
	watch := core.ServiceSubject{Issuer: "central", Subject: apitest.SessionMoveWatch}
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL:             listener.URL,
		Oidc:                 oidc.NewVerifierSet([]oidc.NamedIssuer{{Name: "central", URL: issuer.URL()}}, apitest.ServiceTokenAudience),
		SessionMoveConsumers: []core.ServiceSubject{watch},
		SessionMoveLegacy:    core.SessionMoveLegacy{Watch: watch, Account: account},
	})
	handler := testserver.RoutesOnRequests(t, database, served, "POST /api/v2/session-moves/assign")
	token := issuer.MintAs(t, apitest.SessionMoveWatch)
	assign := func() *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, handler, http.MethodPost, "/api/v2/session-moves/assign", map[string]string{
			"session_id": apitest.BrokerTestSession, "sandbox_uid": requestedSandbox, "person": "alice@example.com",
			"generation": "2026-12-21T14:25:00.123456789Z", "legacy_source_sandbox_uid": otherSandbox,
		}, token)
	}

	first := assign()
	apitest.RequireTaken(t, "assign the legacy session", first, http.StatusOK)
	got := apitest.DecodeBody[access.SessionMoveAssignedForTest](t, first)
	if got.SandboxUID != requestedSandbox || got.PriorRegistration == nil || got.PriorRegistration.KeyThumbprint != "old-key" {
		t.Errorf("the assignment answers %+v, want the next Sandbox and the key of the stopped registration", got)
	}
	again := assign()
	apitest.RequireTaken(t, "assign the legacy session again", again, http.StatusOK)
	if again.Body.String() != first.Body.String() || reads.Load() != 1 {
		t.Errorf("the second assignment answers %s after %d reads of the registration, want the first answer %s from the stored move", again.Body, reads.Load(), first.Body)
	}
}

func TestAPodsTokenIsHeldToItsSandboxOnRequests(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	apitest.SeedExec(t, rig.Database, "the session's assignment", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at, consumed_at, generation)
		values ($1, $2, 'watch', $3::uuid, now(), now(), now())`, apitest.BrokerTestSession, apitest.BrokerTestPerson, requestedSandbox)
	deps := rig.Served.Deps
	deps.Store = storetest.Request(t, rig.Database)
	requests := testserver.DirectServer(deps)
	caller := testserver.NewBrokerCaller(t)
	inAWrite := func(sandbox string) error {
		ctx := store.WithViewer(t.Context(), store.Viewer{Person: apitest.BrokerTestPerson, Session: apitest.BrokerTestSession, Open: true})
		return pgx.BeginFunc(ctx, deps.Store.Pool, func(tx pgx.Tx) error {
			return core.CheckBrokerSessionAssignment(ctx, tx, ciphertoken.Caller{
				PersonPod: true, Session: apitest.BrokerTestSession, Person: apitest.BrokerTestPerson, SandboxUID: sandbox,
			})
		})
	}
	presenting := func(sandbox string) *http.Request {
		token := apitest.PersonScopedTokenAnswer(caller.Jkt)
		token.PersonPod, token.SandboxUID = true, sandbox
		rig.Broker.Says(sandbox, token)
		return caller.Presenting(t, http.MethodGet, "/api/v1/whoami", sandbox, nil)
	}
	requireFormerPod := func(when string, err error) {
		t.Helper()
		var refused *apicode.Refused
		if !errors.As(err, &refused) || refused.Code != apicode.BrokerTokenNotASession {
			t.Errorf("%s, the token of the former Sandbox's pod answers %v, want %s", when, err, apicode.BrokerTokenNotASession.Name())
		}
	}

	if err := inAWrite(requestedSandbox); err != nil {
		t.Errorf("in a write, the token of the current Sandbox's pod answers %v", err)
	}
	requireFormerPod("in a write", inAWrite(otherSandbox))
	if err := requests.CallerResolvesAgain(presenting(requestedSandbox)); err != nil {
		t.Errorf("asked again, the token of the current Sandbox's pod answers %v", err)
	}
	requireFormerPod("asked again", requests.CallerResolvesAgain(presenting(otherSandbox)))
	_, _, err := api.ServerBrokerTokenActorForTest(requests, presenting(otherSandbox))
	requireFormerPod("on its request", err)
}
