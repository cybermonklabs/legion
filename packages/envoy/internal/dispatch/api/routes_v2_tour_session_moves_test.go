package api

import (
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/listenerwire"
)

func init() { addTourSteps("session-moves", sessionMovesTourSteps) }

const tourSessionMoveWatch = "system:serviceaccount:agent-sessions:tour-session-watch"

// The reservation is proven by the live registration the tour's listener answers for the
// session (tourMoveRegistrations), and consumed or assigned by the watch's listed service token;
// each step's session and Sandbox are its own, so one tour holds a step's reservation beside
// another's.
func sessionMovesTourSteps() []tourStep {
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/session-moves", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				const proof = "a-tour-sessions-registration-proof"
				caller := newBrokerCaller(t)
				session := uuid.NewString()
				tour.moves.register(listenerwire.LiveMoveRegistration{
					SessionID: session, KeyThumbprint: caller.jkt, ProofHash: moveProofHash(proof),
					RegistrationPrincipal: "person:" + brokerTestPerson,
				})
				answer := personScopedTokenAnswer(caller.jkt)
				answer.Session, answer.Machine = session, "box@tour.iam.gserviceaccount.com"
				token := "a-tour-box-token-" + session
				tour.brokerSays(token, answer)
				return tourRequest{
					Body: map[string]any{"sandbox_uid": uuid.NewString(), "registration_proof": proof},
					As:   tourCaller{Token: token, Broker: caller},
				}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/session-moves/consume", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				session, sandbox := tourSessionMoveReserved(t, tour)
				return tourRequest{
					Body: map[string]any{"sandbox_uid": sandbox, "session_id": session, "person": brokerTestPerson},
					As:   tourBearer(tour.serviceTokens.mintAs(t, tourSessionMoveWatch)),
				}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/session-moves/assign", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				session, _ := tourSessionMoveReserved(t, tour)
				return tourRequest{
					Body: map[string]any{
						"sandbox_uid": uuid.NewString(), "session_id": session, "person": brokerTestPerson,
						"generation": "2026-12-21T14:25:00.123456789Z",
					},
					As: tourBearer(tour.serviceTokens.mintAs(t, tourSessionMoveWatch)),
				}
			},
		},
	}
}

func tourSessionMoveReserved(t *testing.T, tour *routeTour) (session, sandbox string) {
	t.Helper()
	session, sandbox = uuid.NewString(), uuid.NewString()
	seedExec(t, tour.database, "a box session's reservation", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
		values ($1, $2, 'box@tour.iam.gserviceaccount.com', $3::uuid, clock_timestamp() + interval '15 minutes')`,
		session, brokerTestPerson, sandbox)
	return session, sandbox
}

type tourMoveRegistrations struct {
	mu   sync.Mutex
	live map[string]listenerwire.LiveMoveRegistration
}

func (moves *tourMoveRegistrations) register(registration listenerwire.LiveMoveRegistration) {
	moves.mu.Lock()
	defer moves.mu.Unlock()
	moves.live[registration.SessionID] = registration
}

func (moves *tourMoveRegistrations) answer(w http.ResponseWriter, session string) {
	moves.mu.Lock()
	registration, live := moves.live[session]
	moves.mu.Unlock()
	if !live {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	WriteJSON(w, http.StatusOK, registration)
}
