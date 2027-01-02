//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const limitedLogin = "dave@example.com"

// namedIssueAnswerer reads the issue that the question ends with before it answers, as a model is given one, and cites nothing.
type namedIssueAnswerer struct{}

func (namedIssueAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	issue := request.Words[strings.LastIndex(request.Words, " ")+1:]
	return (&givenAnswerer{issue: issue}).Run(ctx, request, emit)
}

// routesOffTheRequestPool serves the named routes with the declaration that they had before they moved, for what they answered then.
func routesOffTheRequestPool(t *testing.T, w goingWorld, names ...string) http.Handler {
	t.Helper()
	mux, mounted := http.NewServeMux(), 0
	for _, route := range api.ServerRoutesForTest(w.rig.Served) {
		name := route.Method + " " + route.Pattern
		if !slices.Contains(names, name) {
			continue
		}
		if !route.OnRequestPool {
			t.Errorf("%s has not moved to the request pool", name)
		}
		route.OnRequestPool = false
		mux.HandleFunc(name, api.ServerRouteHandlerForTest(w.rig.Served, route))
		mounted++
	}
	if mounted != len(names) {
		t.Fatalf("mounted %d of the routes %v", mounted, names)
	}
	return mux
}

// inEachState is testserver.InEachRowSecurityState, and runs check a last time with every row of the graph, the references and the other
// relationships hidden from the role of requests. So a route reads as the tables' owner whatever it says or decides by one of them.
func inEachState(t *testing.T, w goingWorld, roles *atomic.Pointer[storetest.RequestRoles], limit func(), check func(testserver.RowSecurityState)) {
	t.Helper()
	var last testserver.RowSecurityState
	testserver.InEachRowSecurityState(t, w.rig.Database, roles, limit, func(state testserver.RowSecurityState) {
		last = state
		check(state)
	})
	hidden := 0
	for name, table := range store.RowSecurityClasses {
		if table.Surface == "relationships" && !table.View {
			storetest.HideFromRequests(t, w.rig.Database, name, "true")
			hidden++
		}
	}
	if hidden == 0 {
		t.Fatal("no table holds relationships")
	}
	last.Name += " and hides every relationship"
	check(last)
}

// TestAnswersAndRunsStreamTheSameOnTheRequestPool gives each reader, in each state of row security, the same stream of their answer and
// of their run as the tables' owner gives, and of what they may not see the answer of a missing one or the notice of a withdrawn answer.
func TestAnswersAndRunsStreamTheSameOnTheRequestPool(t *testing.T) {
	t.Parallel()
	const public, private = apitest.BrokerTestProject, apitest.PrivateTestProject
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	tracer := &testserver.PoolTracer{}
	w := newGoingWorld(t, testserver.TestServerOptions{
		Answerer: namedIssueAnswerer{}, Tracer: tracer,
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	limited := atSignIn("who becomes a limited member", limitedLogin)
	testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, "full", "")

	type stream struct{ name, path, says string }
	type asked struct {
		asker                            goingCaller
		seesPrivate, startsRuns          bool
		ofPublic, ofPrivate, givenHidden stream
		runOfPublic, runOfPrivate        stream
	}
	all := []asked{
		{asker: w.member, seesPrivate: true, startsRuns: true},
		{asker: w.outsider, startsRuns: true},
		{asker: limited, startsRuns: true},
		{asker: w.hidden, seesPrivate: true, startsRuns: true},
		{asker: w.agents[0], seesPrivate: true},
	}
	for at := range all {
		of := &all[at]
		question := func(name, project, issue string) stream {
			t.Helper()
			sent := of.asker.send(t, w.rig.Handler, http.MethodPost, goingQuestions, map[string]any{"words": "What is due on " + issue, "project": project})
			apitest.RequireTaken(t, of.asker.name+" asks", sent, http.StatusCreated)
			return stream{name, questionPath(w.answered(t, sent)) + "/stream", privateWords}
		}
		of.ofPublic = question("an answer of the public project", public, w.openIssue)
		of.ofPrivate = question("an answer of the private project", private, w.openIssue)
		of.givenHidden = question("an answer of no project that was given the private issue", "", w.hiddenIssue)
		if !of.startsRuns {
			continue
		}
		run := func(name, project string) stream {
			t.Helper()
			id := w.start(t, of.asker, map[string]string{"project": project}, "")
			w.answer(t, id)
			apitest.RequireTaken(t, of.asker.name+" stops the run", of.asker.send(t, w.rig.Handler, http.MethodPut, runPath(id)+"/state", stopRun), http.StatusOK)
			return stream{name, runPath(id) + "/events", privateWords}
		}
		of.runOfPublic = run("a run of the public project", public)
		of.runOfPrivate = run("a run of the private project", private)
	}
	w.rig.MakePrivate(t)

	streams := []string{"GET " + goingQuestions + "/{id}/stream", "GET " + apitest.CommandBarRuns + "/{id}/events"}
	asOwner, onRequests := routesOffTheRequestPool(t, w, streams...), tracer.HandlersOf(t, w.rig.Served, roles.Load, streams...)
	read := func(caller goingCaller, path string) *httptest.ResponseRecorder {
		return caller.send(t, onRequests, http.MethodGet, path, nil)
	}
	requireAsOwner := func(when string, caller goingCaller, of stream) string {
		t.Helper()
		answer := read(caller, of.path)
		requireSaying(t, when+", "+caller.name+" streams "+of.name, of.says, answer)
		body := answer.Body.String()
		if want := caller.send(t, asOwner, http.MethodGet, of.path, nil).Body.String(); body != want {
			t.Errorf("%s, %s streams %s:\n%s\nwant what the tables' owner gives:\n%s", when, caller.name, of.name, body, want)
		}
		return body
	}
	limit := func() { testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, "restricted", public) }
	inEachState(t, w, &roles, limit, func(state testserver.RowSecurityState) {
		when := "while " + state.Name
		tracer.Take()
		for _, of := range all {
			requireMissing := func(hidden stream, prefix, suffix, code string) {
				t.Helper()
				id := strings.TrimSuffix(strings.TrimPrefix(hidden.path, prefix), suffix)
				w.requireAsMissing(t, of.asker, hidden.name, hidden.name+" "+when, id, code, func(id string) *httptest.ResponseRecorder {
					return read(of.asker, prefix+id+suffix)
				})
			}
			state.RequireRole(t, "the stream of an answer", func() {
				requireAsOwner(when, of.asker, of.ofPublic)
				if of.seesPrivate {
					requireAsOwner(when, of.asker, of.ofPrivate)
					requireAsOwner(when, of.asker, of.givenHidden)
					return
				}
				requireMissing(of.ofPrivate, goingQuestions+"/", "/stream", "GOING_REQUEST_NOT_FOUND")
				withdrawn := of.givenHidden
				withdrawn.says = contracts.GoingErrorAnswerWithdrawn
				if body := requireAsOwner(when, of.asker, withdrawn); strings.Contains(body, privateWords) {
					t.Errorf("%s, %s streams %s: %s", when, of.asker.name, withdrawn.name, body)
				}
			})
			if !of.startsRuns {
				continue
			}
			state.RequireRole(t, "the stream of a run", func() {
				requireAsOwner(when, of.asker, of.runOfPublic)
				if of.seesPrivate {
					requireAsOwner(when, of.asker, of.runOfPrivate)
				} else {
					requireMissing(of.runOfPrivate, apitest.CommandBarRuns+"/", "/events", "GOING_RUN_NOT_FOUND")
				}
			})
		}
		for _, statement := range tracer.Take() {
			if statement.InHandler && !statement.OnRequests && strings.Contains(statement.SQL, "going_") {
				t.Errorf("%s, a stream reads answers or runs on the server's own pool: %.200s", when, statement.SQL)
			}
		}
	})

	own := all[2]
	storetest.HideFromRequests(t, w.rig.Database, "people", `email <> '`+limitedLogin+`'`)
	for _, table := range []string{"going_requests", "going_events", "going_request_sources"} {
		storetest.HideFromRequests(t, w.rig.Database, table, "true")
	}
	for _, of := range []stream{own.ofPublic, own.runOfPublic} {
		requireAsOwner("with the questions and everybody else hidden from the role of requests", own.asker, of)
	}
	storetest.HideFromRequests(t, w.rig.Database, "issues", `key = '`+w.openIssue+`'`)
	requireSaying(t, "with the issue that the answer was given hidden from the role of requests, "+own.ofPublic.name,
		contracts.GoingErrorAnswerWithdrawn, read(own.asker, own.ofPublic.path))
	storetest.HideFromRequests(t, w.rig.Database, "going_run_events", "true")
	if bare := read(own.asker, own.runOfPublic.path); bare.Code != http.StatusOK || strings.Contains(bare.Body.String(), privateWords) {
		t.Errorf("with its frames hidden from the role of requests, a run streams %d %s, want none of them", bare.Code, bare.Body)
	}
	storetest.HideFromRequests(t, w.rig.Database, "going_runs", "true")
	apitest.RequireRefused(t, read(own.asker, own.runOfPublic.path), http.StatusNotFound, "GOING_RUN_NOT_FOUND")
}

// pausedIssueAnswerer says one text, and answers from given's issue once goOn is closed.
type pausedIssueAnswerer struct {
	goOn  chan struct{}
	given *givenAnswerer
}

func (p pausedIssueAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	if err := emit(going.Text(beforeTheProject)); err != nil {
		return err
	}
	select {
	case <-p.goOn:
	case <-ctx.Done():
		return ctx.Err()
	}
	return p.given.Run(ctx, request, emit)
}

const beforeTheProject = "Before the reader has the project."

// TestAnOpenStreamGoesOnWithWhatItsReaderCameToSee gives a limited member the private project while the streams of their answer and of
// their run are open. Each then holds something of that project, so a row policy that judged by what the reader saw at the start
// would end it.
func TestAnOpenStreamGoesOnWithWhatItsReaderCameToSee(t *testing.T) {
	t.Parallel()
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	answerer := pausedIssueAnswerer{goOn: make(chan struct{}), given: &givenAnswerer{}}
	w := newGoingWorld(t, testserver.TestServerOptions{
		Answerer: answerer,
		Register: testserver.BesideRequests(t, roles.Load, storetest.Request, api.RegisterForTest),
	})
	answerer.given.issue = w.hiddenIssue
	limited := atSignIn("a limited member", limitedLogin)
	testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, "restricted", apitest.BrokerTestProject)
	w.rig.MakePrivate(t)

	asked := limited.send(t, w.rig.Handler, http.MethodPost, goingQuestions, map[string]any{"words": "What is due?"})
	apitest.RequireTaken(t, "ask", asked, http.StatusCreated)
	answer, answerEnded := w.stream(t, limited, questionPath(apitest.DecodeBody[struct{ ID string }](t, asked).ID)+"/stream")
	id := w.start(t, limited, map[string]string{"project": apitest.BrokerTestProject}, "")
	run := w.claim(t, id)
	events, eventsEnded := w.stream(t, limited, runPath(id)+"/events")
	w.say(t, run, "reply", beforeTheProject)
	for _, stream := range []*apitest.GoingStreamSink{answer, events} {
		apitest.WaitUntil(t, "the first frame", func() bool { return strings.Contains(stream.Text(), beforeTheProject) })
	}

	testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, "restricted", apitest.PrivateTestProject)
	close(answerer.goOn)
	if given, err := w.read(t, run, agentwire.ReadProgress, map[string]string{"issue": w.hiddenIssue}); err != nil || !strings.Contains(given, w.hiddenIssue) {
		t.Fatalf("the run is given %q, %v; want %s", given, err, w.hiddenIssue)
	}
	w.say(t, run, "reply", privateWords)
	apitest.RequireTaken(t, "stop the run", limited.send(t, w.rig.Handler, http.MethodPut, runPath(id)+"/state", stopRun), http.StatusOK)
	testwait.Receive(t, "the end of the answer's stream", answerEnded)
	testwait.Receive(t, "the end of the run's stream", eventsEnded)
	for name, stream := range map[string]*apitest.GoingStreamSink{"answer": answer, "run": events} {
		if sent := stream.Text(); !strings.Contains(sent, privateWords) || !strings.Contains(sent, "event: end") {
			t.Errorf("the stream of the %s, whose reader was given the project meanwhile, sent %q, want all of it", name, sent)
		}
	}
}

// TestAStreamEndsAnAnswerWhoseReaderLostASource streams two answers without an ending to an asker who no longer sees one of their
// sources: one is overdue and one holds a text. That source hides the rows of both from them, and the server ends both all the same.
func TestAStreamEndsAnAnswerWhoseReaderLostASource(t *testing.T) {
	t.Parallel()
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	w := newGoingWorld(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.Request, api.RegisterForTest),
	})
	limited := atSignIn("a limited member", limitedLogin)
	testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, "restricted", apitest.BrokerTestProject)
	for _, answer := range []struct {
		name, ending string
		prepare      func(id string)
	}{
		{"an overdue answer", contracts.GoingErrorAnswerDidNotArrive, func(id string) {
			facts.Exec(t, w.rig.Database.Pool, `update going_requests set ends_at = now() - interval '2 seconds' where id = $1::uuid`, id)
		}},
		{"an answer that holds a text", contracts.GoingErrorAnswerWithdrawn, func(id string) {
			if _, err := apigoing.AppendGoingEventForTest(t.Context(), w.rig.Database.Pool, id, going.Text(privateWords)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		question, err := api.ServerRecordGoingRequestForTest(w.rig.Served, t.Context(), model.Actor{Kind: "user", ID: limitedLogin}, "", "What is due?")
		if err != nil {
			t.Fatal(err)
		}
		if err := api.ServerRecordGoingSourcesForTest(w.rig.Served, t.Context(), question.ID, []going.Hit{{Kind: "issue", ID: w.hiddenIssue}}, nil, nil); err != nil {
			t.Fatal(err)
		}
		answer.prepare(question.ID)
		streamed := limited.send(t, w.rig.Handler, http.MethodGet, questionPath(question.ID)+"/stream", nil)
		requireSaying(t, "the stream of "+answer.name, contracts.GoingErrorAnswerWithdrawn, streamed)
		if strings.Contains(streamed.Body.String(), privateWords) {
			t.Errorf("the stream of %s gives its words: %s", answer.name, streamed.Body)
		}
		if ended := w.count(t, `select count(*) from going_request_parts where request_id = $1 and data->>'code' = $2`, question.ID, answer.ending); ended != 1 {
			t.Errorf("%s stores %d endings %s, want one", answer.name, ended, answer.ending)
		}
	}
}
