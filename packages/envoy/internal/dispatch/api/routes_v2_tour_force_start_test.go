package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func init() { addTourSteps("force-start", forceStartTourSteps) }

// configureForceStartDaemon gives project a Legion daemon, which a Force start request needs.
func configureForceStartDaemon(t *testing.T, tour *routeTour, project string) {
	t.Helper()
	if _, err := legion.PutSettings(t.Context(), tour.database.Pool, project, "https://daemon.example", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
}

func forceStartTourRequest(t *testing.T, tour *routeTour) model.ForceStartRequest {
	t.Helper()
	issue := tour.issue(t)
	configureForceStartDaemon(t, tour, tour.projectOf(t, issue))
	caller := model.Actor{Kind: "user", ID: "alice", Proven: true, Credential: &model.Credential{Scopes: []string{model.ScopeForceStart}}}
	request, err := tour.served.recordForceStart(t.Context(), issue.Key, caller, caller.Recorded(), "cookie")
	if err != nil {
		t.Fatal(err)
	}
	return request
}

// refuseForceStartsOf stands in for the daemon of the issue's project: it publishes a refusal for
// each Force start request of the issue as the request's event commits. The POST then answers its
// terminal state at once, as it does once a daemon has decided, and not after the request window.
// It subscribes before it returns, so no request made after it is missed.
func refuseForceStartsOf(t *testing.T, tour *routeTour, key, project string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	feed, err := tour.served.eventRelay.subscribe(ctx, liveEventsBuffer)
	if err != nil {
		cancel()
		t.Fatalf("subscribe to the event relay: %v", err)
	}
	session := legionDaemonSessionPrefix + project
	daemon := issueWriter{
		actor:         model.Actor{Kind: "session", ID: session, Proven: true},
		credential:    &model.Credential{Session: session, Scopes: []string{model.ScopeLegionStatus}},
		callerProject: project,
	}
	done := make(chan struct{})
	testcleanup.Add(t, func() {
		cancel()
		<-done
	})
	go func() {
		defer close(done)
		defer feed.cancel()
		for {
			var wake relayedEvent
			select {
			case <-ctx.Done():
				return
			case got, open := <-feed.events:
				if !open {
					return
				}
				wake = got
			}
			if wake.Event.Type != model.ForceStartRequested || wake.Event.IssueKey == nil || *wake.Event.IssueKey != key {
				continue
			}
			encoded, err := json.Marshal(wake.Event.Payload)
			var request model.ForceStartRequest
			if err == nil {
				err = json.Unmarshal(encoded, &request)
			}
			if err != nil {
				t.Errorf("read the Force start request event of %s: %v", key, err)
				return
			}
			if _, err := tour.served.storeForceStartDecision(ctx, key, request.RequestID, daemon, forceStartDecisionInput{
				State: "refused", Code: "DESIGN_GATE_CLOSED", Message: "design approval is required",
			}); err != nil && ctx.Err() == nil {
				t.Errorf("publish the stand-in daemon's refusal of %s: %v", request.RequestID, err)
			}
		}
	}()
}

func forceStartTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/force-start-requests", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				if _, err := tour.database.SeedForceStartOwner(t.Context(), "alice"); err != nil {
					t.Fatal(err)
				}
				issue := tour.issue(t)
				project := tour.projectOf(t, issue)
				configureForceStartDaemon(t, tour, project)
				refuseForceStartsOf(t, tour, issue.Key, project)
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: tourPerson("alice")}
			},
			Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/force-start-grants", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				if _, err := tour.database.SeedForceStartOwner(t.Context(), forceStartOwner); err != nil {
					t.Fatal(err)
				}
				return tourRequest{As: tourPerson("alice")}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/force-start-requests/{request_id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				request := forceStartTourRequest(t, tour)
				return tourRequest{Path: map[string]string{"key": request.Issue, "request_id": request.RequestID}, As: tourPerson("alice")}
			},
			Missing: []tourMissing{
				{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound},
				{Param: "request_id", Value: uuid.NewString(), Code: apicode.ForceStartRequestNotFound},
			},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/force-start-requests/{request_id}/state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				request := forceStartTourRequest(t, tour)
				caller := newBrokerCaller(t)
				answer := liveDaemonToken(caller.jkt)
				answer.Session, answer.Projects = legionDaemonSessionPrefix+request.Project, []string{request.Project}
				token := "tour-force-daemon-" + uuid.NewString()
				tour.brokerSays(token, answer)
				return tourRequest{
					Path: map[string]string{"key": request.Issue, "request_id": request.RequestID},
					As:   tourCaller{Token: token, Broker: caller},
					Body: map[string]any{"state": "refused", "generation": 1, "code": "DESIGN_GATE_CLOSED", "message": "design approval is required"},
				}
			},
			Missing: []tourMissing{
				{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound, As: &alice},
				{Param: "request_id", Value: uuid.NewString(), Code: apicode.ForceStartRequestNotFound},
			},
		},
	}
}
