//go:build testhooks

package access_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type sessionMoveStep struct {
	what, state, code string
	body              map[string]string
	status            int
	by                string
	session           string
}

func TestASessionMovesTheSameAtItsInternalAddress(t *testing.T) {
	t.Parallel()
	const (
		other   = "019a0000-1234-7000-8000-000000000009"
		first   = "019a0000-1234-7000-8000-000000000003"
		second  = "019a0000-1234-7000-8000-000000000004"
		proof   = "the-boxs-registration-proof"
		earlier = "2026-12-21T14:25:00Z"
		later   = "2096-12-21T14:25:00Z"
		person  = apitest.BrokerTestPerson
		box     = "box"
		watch   = apitest.SessionMoveWatch
		worker  = "system:serviceaccount:engineering:task-runner"
	)
	steps := []sessionMoveStep{
		{what: "a reservation without the proof", by: box, state: "reserved", body: map[string]string{"sandbox_uid": first}, status: 403, code: "NOT_AUTHOR"},
		{what: "a reservation of no Sandbox", by: box, state: "reserved", body: map[string]string{"sandbox_uid": "one", "registration_proof": proof}, status: 400, code: "INVALID_ASK"},
		{what: "the watch's reservation", by: watch, state: "reserved", body: map[string]string{"sandbox_uid": first, "registration_proof": proof}, status: 401},
		{what: "a reservation", by: box, state: "reserved", body: map[string]string{"sandbox_uid": first, "registration_proof": proof}, status: 200},
		{what: "a second reservation", by: box, state: "reserved", body: map[string]string{"sandbox_uid": second, "registration_proof": proof}, status: 403, code: "NOT_AUTHOR"},
		{what: "the box's consumption", by: box, state: "consumed", body: map[string]string{"sandbox_uid": first, "person": person}, status: 403, code: "SESSION_MOVE_CONSUMER_REQUIRED"},
		{what: "another account's consumption", by: worker, state: "consumed", body: map[string]string{"sandbox_uid": first, "person": person}, status: 401},
		{what: "a consumption under another owner", by: watch, state: "consumed", body: map[string]string{"sandbox_uid": first, "person": "robin"}, status: 403, code: "NOT_AUTHOR"},
		{what: "a consumption under another session", by: watch, session: other, state: "consumed", body: map[string]string{"sandbox_uid": first, "person": person}, status: 403, code: "NOT_AUTHOR"},
		{what: "a consumption of a Sandbox that no move names", by: watch, state: "consumed", body: map[string]string{"sandbox_uid": second, "person": person}, status: 404, code: "SESSION_MOVE_NOT_FOUND"},
		{what: "a consumption", by: watch, state: "consumed", body: map[string]string{"sandbox_uid": first, "person": person}, status: 200},
		{what: "the same consumption again", by: watch, state: "consumed", body: map[string]string{"sandbox_uid": first, "person": person}, status: 200},
		{what: "the box's assignment", by: box, state: "assigned", body: map[string]string{"sandbox_uid": second, "person": person, "generation": later}, status: 403, code: "SESSION_MOVE_CONSUMER_REQUIRED"},
		{what: "an assignment of an earlier generation", by: watch, state: "assigned", body: map[string]string{"sandbox_uid": second, "person": person, "generation": earlier}, status: 409, code: "ALREADY_ACTIONED"},
		{what: "an assignment", by: watch, state: "assigned", body: map[string]string{"sandbox_uid": second, "person": person, "generation": later}, status: 200},
		{what: "the same assignment again", by: watch, state: "assigned", body: map[string]string{"sandbox_uid": second, "person": person, "generation": later}, status: 200},
		{what: "a consumption of the Sandbox that it left", by: watch, state: "consumed", body: map[string]string{"sandbox_uid": first, "person": person}, status: 409, code: "ALREADY_ACTIONED"},
	}
	answers := map[bool][]string{}
	for _, internal := range []bool{false, true} {
		caller := testserver.NewBrokerCaller(t)
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/registry/"+apitest.BrokerTestSession || r.URL.Query().Get("view") != "live-move-registration" {
				http.NotFound(w, r)
				return
			}
			routing.WriteJSON(w, http.StatusOK, map[string]string{
				"session_id": apitest.BrokerTestSession, "registration_principal": "person:" + person,
				"proof_hash": apitest.MoveProofHash(proof), "key_thumbprint": caller.Jkt,
			})
		}))
		testcleanup.Add(t, listener.Close)
		issuer := apitest.NewServiceTokenIssuer(t)
		rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
			EnvoyURL: listener.URL, Oidc: issuer.Verifier(t), SessionMoveConsumers: []core.ServiceSubject{{Subject: watch}},
		})
		token := apitest.PersonScopedTokenAnswer(caller.Jkt)
		token.Machine = "box@project.iam.gserviceaccount.com"
		rig.Broker.Says("the-boxs-token", token)
		for _, step := range steps {
			session := apitest.BrokerTestSession
			if step.session != "" {
				session = step.session
			}
			method, path, body := sessionMoveRequest(step, session, internal)
			var answer *httptest.ResponseRecorder
			if step.by == box {
				answer = rig.Serve(caller.Presenting(t, method, path, "the-boxs-token", body))
			} else {
				answer = apitest.AgentRequest(t, rig.Handler, method, path, body, issuer.MintAs(t, step.by))
			}
			status := step.status
			if !internal && step.state == "reserved" && status == http.StatusOK {
				status = http.StatusCreated
			}
			if answer.Code != status {
				t.Fatalf("%s %s, %s: status %d %s, want %d", method, path, step.what, answer.Code, answer.Body.String(), status)
			}
			if step.code != "" {
				apitest.RequireRefused(t, answer, status, step.code)
			}
			answers[internal] = append(answers[internal], internalAnswerWithoutTimes(t, answer))
		}
		if internal {
			foreign := sessionMoveStep{state: "reserved", body: map[string]string{"sandbox_uid": other, "registration_proof": proof}}
			method, path, body := sessionMoveRequest(foreign, other, true)
			apitest.RequireRefused(t, rig.Serve(caller.Presenting(t, method, path, "the-boxs-token", body)), http.StatusForbidden, "NOT_AUTHOR")
		}
	}
	for i, step := range steps {
		if old, now := answers[false][i], answers[true][i]; old != now {
			t.Errorf("%s: the old address answers %s, and the internal one %s", step.what, old, now)
		}
	}
}

func sessionMoveRequest(step sessionMoveStep, session string, internal bool) (method, path string, body map[string]string) {
	body = maps.Clone(step.body)
	if internal {
		body["state"] = step.state
		return http.MethodPut, "/api/internal/session-moves/" + session, body
	}
	if step.state == "reserved" {
		return http.MethodPost, "/api/v2/session-moves", body
	}
	body["session_id"] = session
	return http.MethodPost, "/api/v2/session-moves/" + map[string]string{"assigned": "assign", "consumed": "consume"}[step.state], body
}

func internalAnswerWithoutTimes(t *testing.T, answer *httptest.ResponseRecorder) string {
	t.Helper()
	var members map[string]any
	if err := json.Unmarshal(answer.Body.Bytes(), &members); err != nil {
		t.Fatalf("read %s: %v", answer.Body.String(), err)
	}
	for _, own := range []string{"expires_at", "generation", "as_of", "instance", "request_id"} {
		delete(members, own)
	}
	kept, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	return string(kept)
}
