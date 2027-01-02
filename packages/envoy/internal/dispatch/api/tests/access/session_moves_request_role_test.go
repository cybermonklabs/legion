//go:build testhooks

package access_test

import (
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	requestedSandbox = "019a0000-1234-7000-8000-0000000000d1"
	otherSandbox     = "019a0000-1234-7000-8000-0000000000d2"
)

func TestARequestManagesASessionMoveAsTheOwner(t *testing.T) {
	t.Parallel()
	atEachMoveAddress(t, func(t *testing.T, calls moveCalls) { aSessionIsReservedConsumedAndAssigned(t, calls, calls) })
}

// TestAMoveSentAtBothAddressesIsDecidedByItsState sends each call of a move at the address of one API and
// again at that of the other: what stands in the record of the moves decides the second.
func TestAMoveSentAtBothAddressesIsDecidedByItsState(t *testing.T) {
	t.Parallel()
	for name, order := range map[string][2]moveCalls{"api v2 first": {postedMoves, internalMoves}, "api internal first": {internalMoves, postedMoves}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first, again := order[0], order[1]
			first.onRequests = nil
			aSessionIsReservedConsumedAndAssigned(t, first, again)
		})
	}
}

func aSessionIsReservedConsumedAndAssigned(t *testing.T, first, again moveCalls) {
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
	handler := rig.Handler
	if first.onRequests != nil {
		handler = testserver.RoutesOnRequests(t, rig.Database, rig.Served, first.onRequests...)
	}
	reserve := func(calls moveCalls, sandbox string) *httptest.ResponseRecorder {
		method, path, body := calls.reserve(map[string]string{"session_id": apitest.BrokerTestSession, "sandbox_uid": sandbox, "registration_proof": proof})
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, box.Presenting(t, method, path, "box", body))
		return answer
	}
	watch := issuer.MintAs(t, apitest.SessionMoveWatch)
	fields := func(sandbox string) map[string]string {
		return map[string]string{"sandbox_uid": sandbox, "session_id": apitest.BrokerTestSession, "person": apitest.BrokerTestPerson}
	}
	recorded := func() string {
		t.Helper()
		var rows string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select jsonb_agg(to_jsonb(move) order by move.sandbox_uid)::text from session_moves move`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	changesNothing := func(what string, send func() *httptest.ResponseRecorder, want func(*httptest.ResponseRecorder)) {
		t.Helper()
		before := recorded()
		want(send())
		if after := recorded(); after != before {
			t.Errorf("%s changed the moves from %s to %s", what, before, after)
		}
	}

	apitest.RequireTaken(t, "reserve the move", reserve(first, requestedSandbox), http.StatusCreated)
	for _, sandbox := range []string{requestedSandbox, otherSandbox} {
		changesNothing("a second reservation", func() *httptest.ResponseRecorder { return reserve(again, sandbox) },
			func(refused *httptest.ResponseRecorder) {
				apitest.RequireRefused(t, refused, http.StatusForbidden, "NOT_AUTHOR")
			})
	}
	consumed := first.consume.by(t, handler, watch, fields(requestedSandbox))
	apitest.RequireTaken(t, "consume the move", consumed, http.StatusOK)
	changesNothing("consuming the move again", func() *httptest.ResponseRecorder {
		return again.consume.by(t, handler, watch, fields(requestedSandbox))
	},
		func(answer *httptest.ResponseRecorder) {
			if apitest.RequireTaken(t, "consume the move again", answer, http.StatusOK); answer.Body.String() != consumed.Body.String() {
				t.Errorf("the second consume answers %s, want the first answer %s", answer.Body, consumed.Body)
			}
		})
	assignment := fields(otherSandbox)
	assignment["generation"] = time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano)
	assigned := first.assign.by(t, handler, watch, assignment)
	apitest.RequireTaken(t, "assign the next Sandbox", assigned, http.StatusOK)
	if got := apitest.DecodeBody[access.SessionMoveConsumedForTest](t, assigned); got.SessionID != apitest.BrokerTestSession || got.Person != apitest.BrokerTestPerson {
		t.Errorf("the assignment names %+v, want the session and its person", got)
	}
	changesNothing("the same assignment again", func() *httptest.ResponseRecorder { return again.assign.by(t, handler, watch, assignment) },
		func(answer *httptest.ResponseRecorder) {
			if apitest.RequireTaken(t, "assign the next Sandbox again", answer, http.StatusOK); answer.Body.String() != assigned.Body.String() {
				t.Errorf("the second assignment answers %s, want the first answer %s", answer.Body, assigned.Body)
			}
		})
	for what, answer := range map[string]*httptest.ResponseRecorder{"the consumed move": consumed, "the assignment": assigned} {
		if got := answer.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s answers with Cache-Control %q, want no-store", what, got)
		}
	}
	later := maps.Clone(assignment)
	later["generation"] = time.Now().UTC().Add(2 * time.Minute).Format(time.RFC3339Nano)
	for what, send := range map[string]func() *httptest.ResponseRecorder{
		"the same Sandbox with another generation": func() *httptest.ResponseRecorder { return again.assign.by(t, handler, watch, later) },
		"consuming the move that is over": func() *httptest.ResponseRecorder {
			return again.consume.by(t, handler, watch, fields(requestedSandbox))
		},
	} {
		changesNothing(what, send, func(refused *httptest.ResponseRecorder) {
			apitest.RequireRefused(t, refused, http.StatusConflict, "ALREADY_ACTIONED")
		})
	}
}

func TestARequestAssignsALegacyMoveAsTheOwner(t *testing.T) {
	t.Parallel()
	atEachMoveAddress(t, aRequestAssignsALegacyMoveAsTheOwner)
}

func aRequestAssignsALegacyMoveAsTheOwner(t *testing.T, calls moveCalls) {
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
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL:             listener.URL,
		Oidc:                 oidc.NewVerifierSet([]oidc.NamedIssuer{{Name: "central", URL: issuer.URL()}}, apitest.ServiceTokenAudience),
		SessionMoveConsumers: []core.ServiceSubject{watch},
		SessionMoveLegacy:    core.SessionMoveLegacy{Watch: watch, Account: account},
	})
	if calls.onRequests != nil {
		handler = testserver.RoutesOnRequests(t, database, served, calls.onRequests...)
	}
	token := issuer.MintAs(t, apitest.SessionMoveWatch)
	assign := func() *httptest.ResponseRecorder {
		return calls.assign.by(t, handler, token, map[string]string{
			"session_id": apitest.BrokerTestSession, "sandbox_uid": requestedSandbox, "person": "alice@example.com",
			"generation": "2026-12-21T14:25:00.123456789Z", "legacy_source_sandbox_uid": otherSandbox,
		})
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

// TestASessionMoveAnswersTheSameInEachStateOfRowSecurity sends each call at the address of API internal to a server that has a
// request pool beside its store. The record of the moves is closed to requests, so the handlers read and change it under their
// owner rule: with its rows hidden from the role of requests, the assignment that stands is still found.
func TestASessionMoveAnswersTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const proof, account = "the-box-registration-proof", "system:serviceaccount:agent-sessions:agent-session"
	const legacySession = "019a0000-1234-7000-8000-0000000000d3"
	box := testserver.NewBrokerCaller(t)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path + "?" + r.URL.RawQuery {
		case "/v1/registry/" + apitest.BrokerTestSession + "?view=" + listenerwire.LiveMoveRegistrationView:
			core.WriteJSON(w, http.StatusOK, map[string]string{
				"session_id": apitest.BrokerTestSession, "registration_principal": "person:" + apitest.BrokerTestPerson,
				"key_thumbprint": box.Jkt, "proof_hash": apitest.MoveProofHash(proof),
			})
		case "/v1/registry/" + legacySession + "?view=" + listenerwire.StoppedMoveRegistrationView:
			core.WriteJSON(w, http.StatusOK, listenerwire.StoppedMoveRegistration{
				SessionID: legacySession, Principal: "service:" + account, KeyThumbprint: "old-key",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	testcleanup.Add(t, listener.Close)
	issuer := apitest.NewServiceTokenIssuer(t)
	watch := core.ServiceSubject{Issuer: "central", Subject: apitest.SessionMoveWatch}
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		EnvoyURL:             listener.URL,
		Oidc:                 oidc.NewVerifierSet([]oidc.NamedIssuer{{Name: "central", URL: issuer.URL()}}, apitest.ServiceTokenAudience),
		SessionMoveConsumers: []core.ServiceSubject{watch},
		SessionMoveLegacy:    core.SessionMoveLegacy{Watch: watch, Account: account},
		Register:             testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	token := apitest.PersonScopedTokenAnswer(box.Jkt)
	token.Machine = "box@project.iam.gserviceaccount.com"
	rig.Broker.Says("box", token)
	watching := issuer.MintAs(t, apitest.SessionMoveWatch)
	generation := time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano)
	reserve := func() *httptest.ResponseRecorder {
		method, path, body := internalMoves.reserve(map[string]string{
			"session_id": apitest.BrokerTestSession, "sandbox_uid": requestedSandbox, "registration_proof": proof,
		})
		return rig.Serve(box.Presenting(t, method, path, "box", body))
	}
	change := func(call moveCall, fields map[string]string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder { return call.by(t, rig.Handler, watching, fields) }
	}
	assign := change(internalMoves.assign, map[string]string{
		"session_id": apitest.BrokerTestSession, "sandbox_uid": otherSandbox, "person": apitest.BrokerTestPerson, "generation": generation,
	})
	limit := func() { testserver.SeedMember(t, rig.Database, rig.Deps, "carol@example.com", "restricted", "") }

	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		apitest.SeedExec(t, rig.Database, "no moves", `delete from session_moves`)
		for _, call := range []struct {
			name   string
			send   func() *httptest.ResponseRecorder
			status int
		}{
			{"reserve a move", reserve, http.StatusCreated},
			{"consume it", change(internalMoves.consume, map[string]string{
				"session_id": apitest.BrokerTestSession, "sandbox_uid": requestedSandbox, "person": apitest.BrokerTestPerson,
			}), http.StatusOK},
			{"assign the next Sandbox", assign, http.StatusOK},
			{"assign a legacy move", change(internalMoves.assign, map[string]string{
				"session_id": legacySession, "sandbox_uid": "019a0000-1234-7000-8000-0000000000d4", "person": "alice@example.com",
				"generation": generation, "legacy_source_sandbox_uid": "019a0000-1234-7000-8000-0000000000d5",
			}), http.StatusOK},
		} {
			state.RequireRole(t, call.name, func() {
				apitest.RequireTaken(t, call.name+" while "+state.Name, call.send(), call.status)
			})
		}
	})
	storetest.HideFromRequests(t, rig.Database, "session_moves", "true")
	apitest.RequireTaken(t, "the same assignment again with the moves hidden from requests", assign(), http.StatusOK)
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
