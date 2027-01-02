//go:build testhooks

package access_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The routes must neither replay answers from the person-wide cache nor accept a session selector in
// the query, and Huma reads the requests of those of /api/internal.
func TestSessionMoveRoutesKeepOutOfTheResponseCache(t *testing.T) {
	for name, byHuma := range map[string]bool{
		"POST /api/v2/session-moves":                     false,
		"POST /api/v2/session-moves/consume":             false,
		"POST /api/v2/session-moves/assign":              false,
		"PUT /api/internal/session-moves/{session_id}":   true,
		"PATCH /api/internal/session-moves/{session_id}": true,
	} {
		route := apptest.TableRoute(t, name)
		if usecases.KeyedMethodForTest(route) {
			t.Errorf("%s would use the person-wide request key cache", name)
		}
		if !route.NoSession {
			t.Errorf("%s would accept a session selector", name)
		}
		if route.HumaReads != byHuma {
			t.Errorf("Huma reads the requests of %s: %t, want %t", name, route.HumaReads, byHuma)
		}
	}
}

func TestTheAddressOfASessionsMoveNamesTheSessionThatMoves(t *testing.T) {
	t.Parallel()
	const proof, other = "the-box-registration-proof", "019a0000-1234-7000-8000-000000000001"
	box := testserver.NewBrokerCaller(t)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]string{
			"session_id": r.URL.Path[len("/v1/registry/"):], "registration_principal": "person:" + apitest.BrokerTestPerson,
			"key_thumbprint": box.Jkt, "proof_hash": apitest.MoveProofHash(proof),
		})
	}))
	testcleanup.Add(t, listener.Close)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Oidc: apitest.NewServiceTokenIssuer(t).Verifier(t), SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
	})
	token := apitest.PersonScopedTokenAnswer(box.Jkt)
	token.Machine = "box@project.iam.gserviceaccount.com"
	rig.Broker.Says("box", token)
	reserve := func(session string) *httptest.ResponseRecorder {
		method, path, body := internalMoves.reserve(map[string]string{"session_id": session, "sandbox_uid": requestedSandbox, "registration_proof": proof})
		return rig.Serve(box.Presenting(t, method, path, "box", body))
	}
	apitest.RequireRefused(t, reserve(other), http.StatusForbidden, "NOT_AUTHOR")
	apitest.RequireTaken(t, "the box reserves the move of its own session", reserve(apitest.BrokerTestSession), http.StatusCreated)
}

func TestTheRecordOfAMoveTakesTheMembersOfItsState(t *testing.T) {
	t.Parallel()
	const session, generation = "ses_moved", "2026-12-21T14:25:00.123456789Z"
	issuer := apitest.NewServiceTokenIssuer(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Oidc: issuer.Verifier(t), SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
	})
	apitest.SeedExec(t, database, "a box session's reservation", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
		values ($1, 'alice@example.com', 'box', $2::uuid, clock_timestamp() + interval '15 minutes')`, session, requestedSandbox)
	token := issuer.MintAs(t, apitest.SessionMoveWatch)
	record := func(body map[string]string) *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, handler, http.MethodPatch, "/api/internal/session-moves/"+session, body, token)
	}
	consumed := map[string]string{"state": "consumed", "sandbox_uid": requestedSandbox, "person": "alice"}
	assigned := map[string]string{"state": "assigned", "sandbox_uid": otherSandbox, "person": "alice", "generation": generation}
	with := func(body map[string]string, member, value string) map[string]string {
		changed := maps.Clone(body)
		if changed[member] = value; value == "" {
			delete(changed, member)
		}
		return changed
	}
	for name, body := range map[string]map[string]string{
		"no state":                         with(consumed, "state", ""),
		"a state that no move has":         with(consumed, "state", "reserved"),
		"no Sandbox":                       with(consumed, "sandbox_uid", ""),
		"no person":                        with(consumed, "person", ""),
		"a blank person":                   with(consumed, "person", " "),
		"a person of a no-break space":     with(consumed, "person", "\u00a0"),
		"a generation of a reserved move":  with(consumed, "generation", generation),
		"a source of a reserved move":      with(consumed, "legacy_source_sandbox_uid", otherSandbox),
		"an assignment with no generation": with(assigned, "generation", ""),
		"a generation in another zone":     with(assigned, "generation", "2026-12-21T16:25:00+02:00"),
		"a generation of ten digits":       with(assigned, "generation", "2026-12-21T14:25:00.1234567891Z"),
		"a generation that is no time":     with(assigned, "generation", "2026-13-41T14:25:00Z"),
	} {
		t.Run(name, func(t *testing.T) {
			apitest.RequireRefused(t, record(body), http.StatusBadRequest, "INVALID_INPUT")
		})
	}
	apitest.RequireRefused(t, apitest.AgentRequest(t, handler, http.MethodPatch, "/api/internal/session-moves/"+session+"%20", consumed, token),
		http.StatusBadRequest, "INVALID_INPUT")
	apitest.RequireTaken(t, "the reservation is still there to consume", record(consumed), http.StatusOK)
	var moves int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from session_moves`).Scan(&moves); err != nil || moves != 1 {
		t.Errorf("the refused records left %d moves (%v), want the one reservation", moves, err)
	}
}
