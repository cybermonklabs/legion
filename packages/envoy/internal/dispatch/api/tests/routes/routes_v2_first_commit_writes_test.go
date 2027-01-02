//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchops/sessionmoves"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apilegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func firstCommitsBesideTheTour() map[string]prepareFirstCommit {
	return map[string]prepareFirstCommit{
		"POST /api/v2/issues/{key}/notice-comments": func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			rig := testserver.NewNoticeReceiverRig(t)
			return tourOnBroker(rig.BrokerTokenRig), firstCommitSend(callerfixture.CallerSend{Method: http.MethodPost,
				Target: "/api/v2/issues/" + rig.Issue + "/notice-comments", Body: rig.Input("A notice.\n\n<!-- legion-outbox:7 -->")},
				testserver.TourCaller{Token: "notice-daemon", Broker: rig.Caller})
		},
		"PUT /api/v2/issues/{key}/workflow/import": func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			rig := testserver.NewTaskWorkflowRig(t)
			return rig.RouteTour, firstCommitSend(callerfixture.CallerSend{Method: http.MethodPut,
				Target: "/api/v2/issues/" + rig.Issue.Key + "/workflow/import", Body: callerfixture.TaskImportBody()}, rig.Daemon)
		},
		"PUT /api/v2/issues/{key}/workflow/import/continuation": func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			rig := testserver.NewTaskWorkflowRig(t)
			return rig.RouteTour, firstCommitSend(callerfixture.CallerSend{Method: http.MethodPut,
				Target: "/api/v2/issues/" + rig.Issue.Key + "/workflow/import/continuation", Body: callerfixture.TaskImportContinuationBody(t, rig)}, rig.Daemon)
		},
		"PUT /api/v2/issues/{key}/workflow/waits/{id}": func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			f := testserver.NewPeopleReviewFixture(t)
			ask := f.Open(t)
			opened := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.opened")
			return f.Tour, firstCommitSend(callerfixture.CallerSend{Method: http.MethodPut, Target: f.Path + "/workflow/waits/" + uuid.NewString(),
				Body: map[string]any{"ask_id": ask.ID, "ask_revision": opened.Seq}}, f.Architect)
		},
		"PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement": func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			f := testserver.NewPeopleReviewFixture(t)
			ask, wait := f.Wait(t)
			f.Answer(t, ask, f.Person, "Ship the release branch.", nil)
			answered := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.answered")
			return f.Tour, firstCommitSend(callerfixture.CallerSend{Method: http.MethodPut, Target: f.Path + "/workflow/waits/" + wait + "/acknowledgement",
				Body: apilegion.WorkflowWaitAcknowledgementForTest{AnswerEvent: answered.ID, Disposition: "received"}}, f.Architect)
		},
		"PUT /api/internal/session-moves/{session_id}": func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			move := newSessionMoveRig(t)
			return tourOnBroker(move.BrokerTokenRig), firstCommitSend(callerfixture.CallerSend{Method: http.MethodPut, Target: "/api/internal/session-moves/" + apitest.BrokerTestSession,
				Body: map[string]string{"sandbox_uid": movedSandbox, "registration_proof": movedRegistrationProof}}, move.box)
		},
		"PATCH /api/internal/session-moves/{session_id}": func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			move := newSessionMoveRig(t)
			return tourOnBroker(move.BrokerTokenRig), firstCommitSend(callerfixture.CallerSend{Method: http.MethodPatch, Target: "/api/internal/session-moves/" + apitest.BrokerTestSession,
				Body: map[string]string{"state": sessionmoves.Assigned, "sandbox_uid": movedSandbox, "person": apitest.BrokerTestPerson,
					"generation": "2026-12-21T14:25:00.123456789Z"}}, move.watch)
		},
		"POST /api/v2/session-moves": func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			move := newSessionMoveRig(t)
			return tourOnBroker(move.BrokerTokenRig), firstCommitSend(callerfixture.CallerSend{Method: http.MethodPost, Target: "/api/v2/session-moves",
				Body: map[string]string{"sandbox_uid": movedSandbox, "registration_proof": movedRegistrationProof}}, move.box)
		},
		"POST /api/v2/session-moves/assign": func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			move := newSessionMoveRig(t)
			return tourOnBroker(move.BrokerTokenRig), firstCommitSend(callerfixture.CallerSend{Method: http.MethodPost, Target: "/api/v2/session-moves/assign",
				Body: map[string]string{"session_id": apitest.BrokerTestSession, "sandbox_uid": movedSandbox, "person": apitest.BrokerTestPerson,
					"generation": "2026-12-21T14:25:00.123456789Z"}}, move.watch)
		},
		"POST /api/v2/session-moves/consume": func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			move := newSessionMoveRig(t)
			apitest.SeedExec(t, move.Database, "a pending reservation", `
				insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
				values ($1, $2, 'box', $3::uuid, clock_timestamp() + interval '15 minutes')`, apitest.BrokerTestSession, apitest.BrokerTestPerson, movedSandbox)
			return tourOnBroker(move.BrokerTokenRig), firstCommitSend(callerfixture.CallerSend{Method: http.MethodPost, Target: "/api/v2/session-moves/consume",
				Body: map[string]string{"session_id": apitest.BrokerTestSession, "sandbox_uid": movedSandbox, "person": apitest.BrokerTestPerson}}, move.watch)
		},
	}
}

func tourOnBroker(rig *testserver.BrokerTokenRig) *testserver.RouteTour {
	return &testserver.RouteTour{Handler: rig.Handler, Database: rig.Database, Served: rig.Served}
}

const (
	movedSandbox           = "019a0000-1234-7000-8000-000000000003"
	movedRegistrationProof = "the-moving-sessions-proof"
)

type sessionMoveRig struct {
	*testserver.BrokerTokenRig
	box, watch testserver.TourCaller
}

func newSessionMoveRig(t *testing.T) sessionMoveRig {
	t.Helper()
	box := testserver.NewBrokerCaller(t)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/registry/"+apitest.BrokerTestSession || r.URL.Query().Get("view") != "live-move-registration" {
			http.NotFound(w, r)
			return
		}
		routing.WriteJSON(w, http.StatusOK, map[string]string{"session_id": apitest.BrokerTestSession, "registration_principal": "person:" + apitest.BrokerTestPerson,
			"proof_hash": apitest.MoveProofHash(movedRegistrationProof), "key_thumbprint": box.Jkt})
	}))
	testcleanup.Add(t, listener.Close)
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true,
		EnvoyURL: listener.URL, Oidc: issuer.Verifier(t), SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
	})
	const token = "box-token-of-the-source"
	answer := apitest.PersonScopedTokenAnswer(box.Jkt)
	answer.Machine = "box@project.iam.gserviceaccount.com"
	rig.Broker.Says(token, answer)
	return sessionMoveRig{BrokerTokenRig: rig, box: testserver.TourCaller{Token: token, Broker: box}, watch: testserver.TourBearer(issuer.MintAs(t, apitest.SessionMoveWatch))}
}
