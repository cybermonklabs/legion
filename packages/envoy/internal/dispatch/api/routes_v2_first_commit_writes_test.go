//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

func firstCommitsBesideTheTour() map[string]prepareFirstCommit {
	return map[string]prepareFirstCommit{
		"POST /api/v2/issues/{key}/notice-comments": func(t *testing.T, _ *routeTour) (*routeTour, firstCommitWrite) {
			rig := newNoticeReceiverRig(t)
			return tourOnBroker(rig.brokerTokenRig), firstCommitSend(callerSend{method: http.MethodPost,
				target: "/api/v2/issues/" + rig.issue + "/notice-comments", body: rig.input("A notice.\n\n<!-- legion-outbox:7 -->")},
				tourCaller{Token: "notice-daemon", Broker: rig.caller})
		},
		"PUT /api/v2/issues/{key}/workflow/import": func(t *testing.T, _ *routeTour) (*routeTour, firstCommitWrite) {
			rig := newTaskWorkflowRig(t)
			return rig.routeTour, firstCommitSend(callerSend{method: http.MethodPut,
				target: "/api/v2/issues/" + rig.issue.Key + "/workflow/import", body: taskImportBody()}, rig.daemon)
		},
		"PUT /api/v2/issues/{key}/workflow/import/continuation": func(t *testing.T, _ *routeTour) (*routeTour, firstCommitWrite) {
			rig := newTaskWorkflowRig(t)
			return rig.routeTour, firstCommitSend(callerSend{method: http.MethodPut,
				target: "/api/v2/issues/" + rig.issue.Key + "/workflow/import/continuation", body: taskImportContinuationBody(t, rig)}, rig.daemon)
		},
		"PUT /api/v2/issues/{key}/workflow/waits/{id}": func(t *testing.T, _ *routeTour) (*routeTour, firstCommitWrite) {
			f := newPeopleReviewFixture(t)
			ask := f.open(t)
			opened := peopleAskEvent(t, f.tour, f.issue.Key, ask.ID, "ask.opened")
			return f.tour, firstCommitSend(callerSend{method: http.MethodPut, target: f.path + "/workflow/waits/" + uuid.NewString(),
				body: map[string]any{"ask_id": ask.ID, "ask_revision": opened.Seq}}, f.architect)
		},
		"PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement": func(t *testing.T, _ *routeTour) (*routeTour, firstCommitWrite) {
			f := newPeopleReviewFixture(t)
			ask, wait := f.wait(t)
			f.answer(t, ask, f.person, "Ship the release branch.", nil)
			answered := peopleAskEvent(t, f.tour, f.issue.Key, ask.ID, "ask.answered")
			return f.tour, firstCommitSend(callerSend{method: http.MethodPut, target: f.path + "/workflow/waits/" + wait + "/acknowledgement",
				body: workflowWaitAcknowledgement{AnswerEvent: answered.ID, Disposition: "received"}}, f.architect)
		},
		"POST /api/v2/session-moves": func(t *testing.T, _ *routeTour) (*routeTour, firstCommitWrite) {
			move := newSessionMoveRig(t)
			return tourOnBroker(move.brokerTokenRig), firstCommitSend(callerSend{method: http.MethodPost, target: "/api/v2/session-moves",
				body: map[string]string{"sandbox_uid": movedSandbox, "registration_proof": movedRegistrationProof}}, move.box)
		},
		"POST /api/v2/session-moves/assign": func(t *testing.T, _ *routeTour) (*routeTour, firstCommitWrite) {
			move := newSessionMoveRig(t)
			return tourOnBroker(move.brokerTokenRig), firstCommitSend(callerSend{method: http.MethodPost, target: "/api/v2/session-moves/assign",
				body: map[string]string{"session_id": brokerTestSession, "sandbox_uid": movedSandbox, "person": brokerTestPerson,
					"generation": "2026-12-21T14:25:00.123456789Z"}}, move.watch)
		},
		"POST /api/v2/session-moves/consume": func(t *testing.T, _ *routeTour) (*routeTour, firstCommitWrite) {
			move := newSessionMoveRig(t)
			seedExec(t, move.database, "a pending reservation", `
				insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
				values ($1, $2, 'box', $3::uuid, clock_timestamp() + interval '15 minutes')`, brokerTestSession, brokerTestPerson, movedSandbox)
			return tourOnBroker(move.brokerTokenRig), firstCommitSend(callerSend{method: http.MethodPost, target: "/api/v2/session-moves/consume",
				body: map[string]string{"session_id": brokerTestSession, "sandbox_uid": movedSandbox, "person": brokerTestPerson}}, move.watch)
		},
	}
}

func tourOnBroker(rig *brokerTokenRig) *routeTour {
	return &routeTour{handler: rig.handler, database: rig.database, served: rig.served}
}

const (
	movedSandbox           = "019a0000-1234-7000-8000-000000000003"
	movedRegistrationProof = "the-moving-sessions-proof"
)

type sessionMoveRig struct {
	*brokerTokenRig
	box, watch tourCaller
}

func newSessionMoveRig(t *testing.T) sessionMoveRig {
	t.Helper()
	box := newBrokerCaller(t)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/registry/"+brokerTestSession || r.URL.Query().Get("view") != "live-move-registration" {
			http.NotFound(w, r)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]string{"session_id": brokerTestSession, "registration_principal": "person:" + brokerTestPerson,
			"proof_hash": moveProofHash(movedRegistrationProof), "key_thumbprint": box.jkt})
	}))
	testcleanup.Add(t, listener.Close)
	issuer := newServiceTokenIssuer(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true,
		envoyURL: listener.URL, oidc: issuer.verifier(t), sessionMoveConsumers: []ServiceSubject{{Subject: sessionMoveWatch}},
	})
	const token = "box-token-of-the-source"
	answer := personScopedTokenAnswer(box.jkt)
	answer.Machine = "box@project.iam.gserviceaccount.com"
	rig.broker.Says(token, answer)
	return sessionMoveRig{brokerTokenRig: rig, box: tourCaller{Token: token, Broker: box}, watch: tourBearer(issuer.mintAs(t, sessionMoveWatch))}
}
