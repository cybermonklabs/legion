//go:build testhooks

package legion_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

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
	lock                          sync.Mutex
	unrecorded                    []envoy.Session
	atList, atFollowers, atAnswer func()
}

func (listener *eventfulListener) run(event *func()) {
	listener.lock.Lock()
	defer listener.lock.Unlock()
	runOnce(event)
}

func (listener *eventfulListener) Sessions(ctx context.Context) ([]envoy.Session, error) {
	sessions, err := listener.Directory.Sessions(ctx)
	listener.run(&listener.atList)
	return append(sessions, listener.unrecorded...), err
}

func (listener *eventfulListener) ListInterests(ctx context.Context, subject string) ([]listenerwire.InterestRow, error) {
	rows, err := listener.Directory.ListInterests(ctx, subject)
	listener.run(&listener.atFollowers)
	return rows, err
}

func (listener *eventfulListener) SessionIncludingStopped(ctx context.Context, session string) (envoy.Session, error) {
	listener.run(&listener.atAnswer)
	return listener.Directory.SessionIncludingStopped(ctx, session)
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

const atBindings, atListener = "the bindings", "the answer of the listener"

func TestASendAsksAgainAfterAWaitAllThatItAskedBeforeIt(t *testing.T) {
	t.Parallel()
	const question = "Which of you holds the lock?"
	message := "/agents/" + againUnplaced + "/messages"
	for _, asked := range []struct{ target, during, goesTo string }{
		{"/api/v1/broadcasts", atBindings, againStays}, {"/api/v2/broadcasts", atBindings, againStays},
		{"/api/v1/broadcasts", atListener, againStays}, {"/api/v2/broadcasts", atListener, againStays},
		{"/api/v1" + message, atBindings, againUnplaced}, {"/api/v2" + message, atBindings, againUnplaced},
	} {
		t.Run(asked.target+", "+asked.during, func(t *testing.T) {
			t.Parallel()
			reader := &eventfulPodReader{}
			f, _, _ := newAgainRig(t, reader, nil)
			listener := listenTo(f)
			testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, apitest.SightOutsider, "full", apitest.SightSeen)
			input := map[string]any{"body": question, "delivery": "btw"}
			if strings.HasSuffix(asked.target, "/broadcasts") {
				input["session_ids"] = []string{againStays, againTwice, againUnplaced}
			}
			send := func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, asked.target, input, apitest.SightOutsider)
			}
			sent := func() (to []string) {
				rows, err := f.Rig.Database.Pool.Query(t.Context(), `select target from messages where body = $1 order by target`, question)
				if err == nil {
					to, err = pgx.CollectRows(rows, pgx.RowTo[string])
				}
				if err != nil {
					t.Fatalf("read what was sent: %v", err)
				}
				return to
			}
			apitest.WantStatus(t, "a send before the change", send(), http.StatusCreated)
			before := sent()
			if !slices.Equal(before, []string{"session:" + asked.goesTo}) {
				t.Fatalf("UNKNOWN: before the change the send goes to %v, want %s alone", before, asked.goesTo)
			}
			happened := false
			event := func() {
				memberOfAnotherKind(t, f)
				happened = true
			}
			if asked.during == atBindings {
				reader.atBindings = event
			} else {
				listener.atAnswer = event
			}
			answer := send()
			if !happened {
				t.Fatal("UNKNOWN: the send did not make the wait that the change happens in")
			}
			if next := send(); answer.Code != next.Code || answer.Body.String() != next.Body.String() || !slices.Equal(sent(), before) {
				t.Errorf("POST %s answers %d %s after the wait and what was sent went to %v, want what the next send answers and nothing sent: %d %s",
					asked.target, answer.Code, answer.Body, sent(), next.Code, next.Body)
			}
		})
	}
}

func TestARemovalOfASubscriberAsksAgainAfterAWaitAllThatItAskedBeforeIt(t *testing.T) {
	t.Parallel()
	const issue, document = "/api/v2/issues/{key}/subscribers/", "/api/v2/artifacts/{id}/subscribers/"
	const project, session, person, oneProject = "the project", "the session", "the person of the session", "the project, with a token for it alone"
	type removal struct{ owner, change, during string }
	var removals []removal
	for _, owner := range []string{issue, document} {
		removals = append(removals, removal{owner, project, atListener}, removal{owner, project, atBindings},
			removal{owner, session, atListener}, removal{owner, session, atBindings}, removal{owner, person, atListener}, removal{owner, oneProject, atListener})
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
			case person:
				token := apitest.MintPersonalToken(t, f.Rig.Handler, apitest.SightOutsider, "a token of the outsider", []string{model.ScopePerson}).Token
				remove = func() *httptest.ResponseRecorder {
					return apitest.AgentRequest(t, f.Rig.Handler, http.MethodDelete, target, nil, token)
				}
				change = func() {
					apitest.SeedExec(t, f.Rig.Database, "tie the session to another person", `insert into session_owners (session_id, login) values ($1, 'alice')`, subscriber)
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

func TestACheckInAsksAgainAfterTheAnswerOfTheListener(t *testing.T) {
	t.Parallel()
	const unrecorded = "session-without-a-record"
	for changed, project := range map[string]string{"the session": apitest.SightHidden, "the issue": apitest.SightSeen} {
		t.Run(changed, func(t *testing.T) {
			t.Parallel()
			f, _, _ := newAgainRig(t, &eventfulPodReader{}, nil)
			f.HiddenNoLonger(t)
			listener := listenTo(f)
			listener.unrecorded = []envoy.Session{{SessionID: unrecorded, State: envoy.StateLive}}
			target := "/api/v2/issues/" + f.Seen.Issue + "/check-in"
			turnOn := func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPut, target,
					map[string]any{"thread_id": f.Seen.Comment, "session_id": unrecorded}, apitest.SightOutsider)
			}
			happened := false
			listener.atList = func() {
				makePrivate(t, f, project)
				happened = true
			}
			answer := turnOn()
			if !happened {
				t.Fatalf("UNKNOWN: PUT %s did not ask the listener: %d %s", target, answer.Code, answer.Body)
			}
			next := turnOn()
			if next.Code < http.StatusBadRequest || answer.Code != next.Code || answer.Body.String() != next.Body.String() {
				t.Errorf("PUT %s answers %d %s after the wait, want the refusal that the next one gets: %d %s", target, answer.Code, answer.Body, next.Code, next.Body)
			}
			if project == apitest.SightHidden {
				f.HiddenNoLonger(t)
				apitest.WantStatus(t, "the check-in that the change alone refused", turnOn(), http.StatusCreated)
			}
		})
	}
}
