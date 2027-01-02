//go:build testhooks

package legion_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/listenerwire"
)

type eventfulListener struct {
	envoy.Directory
	lock                  sync.Mutex
	atFollowers, atAnswer func()
}

func (listener *eventfulListener) run(event *func()) {
	listener.lock.Lock()
	defer listener.lock.Unlock()
	runOnce(event)
}

func (listener *eventfulListener) ListInterests(ctx context.Context, subject string) ([]listenerwire.InterestRow, error) {
	rows, err := listener.Directory.ListInterests(ctx, subject)
	listener.run(&listener.atFollowers)
	return rows, err
}

func (listener *eventfulListener) Interest(_ context.Context, _, subject string) (listenerwire.InterestRow, error) {
	listener.run(&listener.atAnswer)
	return listenerwire.InterestRow{Topics: []string{subject[:strings.LastIndex(subject, ".")+1] + ">"}}, nil
}

func (*eventfulListener) Unsubscribe(_ context.Context, _ string, topics []string, _ envoy.Asker) ([]string, error) {
	return topics, nil
}

func listenTo(f *testserver.SightFixture) *eventfulListener {
	deps := api.ServerDepsForTest(f.Rig.Served)
	listener := &eventfulListener{Directory: deps.Envoy}
	deps.Envoy = listener
	return listener
}

func moveToHidden(t *testing.T, f *testserver.SightFixture, session string) {
	t.Helper()
	apitest.SeedExec(t, f.Rig.Database, "leave the session no other project", `delete from session_projects where session_id = $1`, session)
	apitest.SeedExec(t, f.Rig.Database, "move the session", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, apitest.SightHidden)
}

func TestTheEndOfASubscriptionAsksAgainAfterAWaitAllThatItAskedBeforeIt(t *testing.T) {
	t.Parallel()
	const issue, document = "/api/v2/issues/{key}/subscribers/", "/api/v2/artifacts/{id}/subscribers/"
	const atBindings, atListener = "the bindings", "the answer of the listener"
	const project, oneProject = "the project", "the project, with a token for it alone"
	const session, person = "the session", "the person of the session"
	const ofBody, ofToken, ofBodyAndSession = "the person of the session in the body", "the person of the session that the token names", "the person of the session in the body, and the session"
	const named = "session-that-the-request-names"
	type removal struct{ owner, change, during string }
	var removals []removal
	for _, owner := range []string{issue, document} {
		for _, change := range []string{project, oneProject, session, person, ofBody, ofToken, ofBodyAndSession} {
			removals = append(removals, removal{owner, change, atListener})
		}
		removals = append(removals, removal{owner, project, atBindings}, removal{owner, session, atBindings})
	}
	for _, asked := range removals {
		t.Run(asked.owner+", "+asked.change+", "+asked.during, func(t *testing.T) {
			t.Parallel()
			reader := &eventfulPodReader{}
			f, _, turn := newAgainRig(t, reader, nil)
			listener := listenTo(f)
			subscriber := againStays
			if asked.during == atBindings {
				subscriber = againUnplaced
				reader.BindingsField[againUnplaced] = podview.Binding{Pod: "example-pod-d", Owner: apitest.SightOutsider}
			}
			target := ofSeen(f, asked.owner) + subscriber
			remove := func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodDelete, target, nil, apitest.SightOutsider)
			}
			change := turn
			switch asked.change {
			case session:
				change = func() { moveToHidden(t, f, subscriber) }
			case person, ofBody, ofToken, ofBodyAndSession:
				tied, body := named, map[string]any{}
				switch asked.change {
				case person:
					tied = subscriber
				case ofToken:
					target += "?session=" + named
				default:
					body["actor"] = map[string]string{"kind": "session", "id": named}
				}
				token := apitest.MintPersonalToken(t, f.Rig.Handler, apitest.SightOutsider, "a token of the outsider", []string{model.ScopePerson}).Token
				remove = func() *httptest.ResponseRecorder {
					return apitest.AgentRequest(t, f.Rig.Handler, http.MethodDelete, target, body, token)
				}
				change = func() {
					apitest.SeedExec(t, f.Rig.Database, "tie the session to another person", `insert into session_owners (session_id, login) values ($1, 'alice')`, tied)
					if asked.change == ofBodyAndSession {
						moveToHidden(t, f, subscriber)
					}
				}
			case oneProject:
				const token = "a token for one project"
				agent := testserver.NewBrokerCaller(t)
				answer := apitest.LiveNamedToken(agent.Jkt)
				answer.Session, answer.Person, answer.Projects = subscriber, apitest.SightOutsider, []string{apitest.SightSeen}
				f.Rig.Broker.Says(token, answer)
				remove = func() *httptest.ResponseRecorder {
					return f.Rig.Serve(agent.Presenting(t, http.MethodDelete, target, token, nil))
				}
			}
			requested := func() (count int) {
				if err := f.Rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events where type = 'subscription.remove_requested'`).Scan(&count); err != nil {
					t.Fatalf("count the requests: %v", err)
				}
				return count
			}
			apitest.WantStatus(t, "a removal before the change", remove(), http.StatusAccepted)
			before := requested()
			if before != 1 {
				t.Fatalf("UNKNOWN: before the change a removal stores %d requests, want 1", before)
			}
			happened := false
			event := func() {
				change()
				happened = true
			}
			if asked.during == atBindings {
				reader.atBindings = event
			} else {
				listener.atAnswer = event
			}
			answer := remove()
			if !happened {
				t.Fatalf("UNKNOWN: DELETE %s did not make the wait that the change happens in", target)
			}
			next := remove()
			if next.Code < http.StatusBadRequest {
				t.Fatalf("UNKNOWN: DELETE %s answers %d %s after the change, want a refusal", target, next.Code, next.Body)
			}
			if answer.Code != next.Code || answer.Body.String() != next.Body.String() || requested() != before {
				t.Errorf("DELETE %s answers %d %s after the wait and %d requests are stored, want what the next one answers and %d: %d %s",
					target, answer.Code, answer.Body, requested(), before, next.Code, next.Body)
			}
		})
	}
}
