//go:build testhooks

package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

func init() { addTourSteps("session-moves", sessionMoveTourSteps) }

func sessionMoveTourSteps() []tourStep {
	const person = "alice"
	reserved := func(t *testing.T, tour *routeTour, body map[string]any) tourRequest {
		t.Helper()
		session, sandbox := uuid.NewString(), uuid.NewString()
		seedExec(t, tour.database, "a box session's reservation", `
			insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
			values ($1, $2, 'box@project.iam.gserviceaccount.com', $3::uuid, clock_timestamp() + interval '15 minutes')`,
			session, person, sandbox)
		body["session_id"], body["sandbox_uid"], body["person"] = session, sandbox, person
		return tourRequest{Body: body, As: tourBearer(tour.serviceTokens.mintAs(t, sessionMoveWatch))}
	}
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/session-moves", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				const proof = "the tour's registration proof"
				box, session := newBrokerCaller(t), uuid.NewString()
				token := "a-tour-box-token-" + uuid.NewString()
				answer := personScopedTokenAnswer(box.jkt)
				answer.Session, answer.Machine = session, "box@project.iam.gserviceaccount.com"
				tour.brokerSays(token, answer)
				tour.moveRegistrations.Store(session, map[string]string{
					"session_id": session, "registration_principal": "person:" + brokerTestPerson,
					"key_thumbprint": box.jkt, "proof_hash": moveProofHash(proof),
				})
				return tourRequest{
					Body: map[string]any{"sandbox_uid": uuid.NewString(), "registration_proof": proof},
					As:   tourCaller{Token: token, Broker: box},
				}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/session-moves/assign", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				request := reserved(t, tour, map[string]any{"generation": time.Now().UTC().Format(time.RFC3339Nano)})
				request.Body.(map[string]any)["sandbox_uid"] = uuid.NewString()
				return request
			},
		},
		{
			Method: http.MethodPost, Pattern: "/session-moves/consume", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return reserved(t, tour, map[string]any{})
			},
		},
	}
}
