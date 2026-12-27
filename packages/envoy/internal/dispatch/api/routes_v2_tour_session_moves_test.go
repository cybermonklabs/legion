package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

func init() { addTourSteps("session-moves", sessionMoveTourSteps) }

func sessionMoveTourSteps() []tourStep {
	const reserve = "/session-moves"
	const consume = reserve + "/consume"
	const assign = reserve + "/assign"
	step := func(pattern string, status int) tourStep {
		return tourStep{
			Method: http.MethodPost, Pattern: pattern, Status: status,
			SetupIsolated: func(t *testing.T) (*routeTour, tourRequest) {
				tour, box, proof := sessionMoveTour(t)
				sandbox := uuid.NewString()
				reservation := tourRequest{
					As:   box,
					Body: map[string]string{"sandbox_uid": sandbox, "registration_proof": proof},
				}
				if pattern == reserve {
					return tour, reservation
				}
				body := map[string]string{"sandbox_uid": sandbox, "session_id": brokerTestSession, "person": brokerTestPerson}
				if pattern == consume {
					route := tour.requireMounted(t, http.MethodPost, reserve)
					requireTaken(t, "reserve the move before consuming it", tour.send(t, route, reservation, ""), http.StatusCreated)
				} else {
					body["generation"] = time.Now().UTC().Format(time.RFC3339Nano)
				}
				watch := tourBearer(tour.serviceTokens.mintAs(t, sessionMoveWatch))
				return tour, tourRequest{As: watch, Body: body}
			},
		}
	}
	return []tourStep{step(reserve, http.StatusCreated), step(consume, http.StatusOK), step(assign, http.StatusOK)}
}

func sessionMoveTour(t *testing.T) (*routeTour, tourCaller, string) {
	t.Helper()
	box := newBrokerCaller(t)
	proof := uuid.NewString()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+brokerTestSession || r.URL.Query().Get("view") != "live-move-registration" {
			http.NotFound(w, r)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]string{
			"session_id": brokerTestSession, "registration_principal": "person:" + brokerTestPerson,
			"key_thumbprint": box.jkt, "proof_hash": moveProofHash(proof),
		})
	}))
	testcleanup.Add(t, listener.Close)
	issuer := newServiceTokenIssuer(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		envoyURL: listener.URL, oidc: issuer.verifier(t), sessionMoveConsumers: []ServiceSubject{{Subject: sessionMoveWatch}},
	})
	tour := &routeTour{
		handler: rig.handler, database: rig.database, served: rig.served, routes: tourRouteIndex(rig.served),
		brokerTokens: rig.broker, serviceTokens: issuer,
	}
	caller := tourCaller{Token: "tour-box", Broker: box}
	answer := personScopedTokenAnswer(box.jkt)
	answer.Machine = "box@project.iam.gserviceaccount.com"
	tour.brokerSays(caller.Token, answer)
	return tour, caller, proof
}
