//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// namedIssueAnswerer reads the issue that the question ends with before it answers, as a model is given one, and cites nothing.
type namedIssueAnswerer struct{}

func (namedIssueAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	issue := request.Words[strings.LastIndex(request.Words, " ")+1:]
	return (&givenAnswerer{issue: issue}).Run(ctx, request, emit)
}

// TestAnswersAndRunsStreamTheSameOnTheRequestPool gives each reader, in each state of row security, the same stream of their answer and
// of their run as the served route, and of what they may not see the answer of a missing one or the notice of a withdrawn answer.
func TestAnswersAndRunsStreamTheSameOnTheRequestPool(t *testing.T) {
	t.Parallel()
	const public, private, limitedLogin = apitest.BrokerTestProject, apitest.PrivateTestProject, "dave@example.com"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	w := newGoingWorld(t, testserver.TestServerOptions{
		Answerer: namedIssueAnswerer{},
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	limited := atSignIn("who becomes a limited member", limitedLogin)
	testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, "full", "")

	type stream struct{ name, path, says string }
	type asked struct {
		asker                            goingCaller
		ofPublic, ofPrivate, givenHidden stream
		runOfPublic, runOfPrivate        stream
	}
	var all []asked
	for _, asker := range []goingCaller{w.member, w.outsider, limited} {
		question := func(name, project, issue string) stream {
			t.Helper()
			sent := asker.send(t, w.rig.Handler, http.MethodPost, goingQuestions, map[string]any{"words": "What is due on " + issue, "project": project})
			apitest.RequireTaken(t, asker.name+" asks", sent, http.StatusCreated)
			return stream{name, questionPath(w.answered(t, sent)) + "/stream", privateWords}
		}
		run := func(name, project string) stream {
			t.Helper()
			id := w.start(t, asker, map[string]string{"project": project}, "")
			w.answer(t, id)
			apitest.RequireTaken(t, asker.name+" stops the run", asker.send(t, w.rig.Handler, http.MethodPut, runPath(id)+"/state", stopRun), http.StatusOK)
			return stream{name, runPath(id) + "/events", privateWords}
		}
		all = append(all, asked{
			asker:        asker,
			ofPublic:     question("an answer of the public project", public, w.openIssue),
			ofPrivate:    question("an answer of the private project", private, w.openIssue),
			givenHidden:  question("an answer of no project that was given the private issue", "", w.hiddenIssue),
			runOfPublic:  run("a run of the public project", public),
			runOfPrivate: run("a run of the private project", private),
		})
	}
	w.rig.MakePrivate(t)

	onRequests := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(w.rig.Served) {
		name := route.Method + " " + route.Pattern
		if name != "GET "+goingQuestions+"/{id}/stream" && name != "GET "+apitest.CommandBarRuns+"/{id}/events" {
			continue
		}
		route.OnRequestPool = true
		handler := api.ServerRouteHandlerForTest(w.rig.Served, route)
		onRequests.HandleFunc(name, func(rw http.ResponseWriter, r *http.Request) {
			handler(rw, r.WithContext(roles.Load().Watch(r.Context(), name)))
		})
	}
	read := func(caller goingCaller, path string) *httptest.ResponseRecorder {
		return caller.send(t, onRequests, http.MethodGet, path, nil)
	}
	first := map[string]string{}
	requireAsFirst := func(when string, caller goingCaller, of stream) {
		t.Helper()
		answer := read(caller, of.path)
		requireSaying(t, when+", "+caller.name+" streams "+of.name, of.says, answer)
		body := answer.Body.String()
		if _, streamed := first[of.path]; !streamed {
			first[of.path] = caller.send(t, w.rig.Handler, http.MethodGet, of.path, nil).Body.String()
		}
		if body != first[of.path] {
			t.Errorf("%s, %s streams %s:\n%s\nwant what the served route gave first:\n%s", when, caller.name, of.name, body, first[of.path])
		}
	}
	limit := func() { testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, "restricted", public) }
	testserver.InEachRowSecurityState(t, w.rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		when := "while " + state.Name
		for _, of := range all {
			requireMissing := func(hidden stream, prefix, suffix, code string) {
				t.Helper()
				id := strings.TrimSuffix(strings.TrimPrefix(hidden.path, prefix), suffix)
				w.requireAsMissing(t, of.asker, hidden.name, hidden.name+" "+when, id, code, func(id string) *httptest.ResponseRecorder {
					return read(of.asker, prefix+id+suffix)
				})
			}
			seesPrivate := of.asker.name == w.member.name
			state.RequireRole(t, "the stream of an answer", func() {
				requireAsFirst(when, of.asker, of.ofPublic)
				if seesPrivate {
					requireAsFirst(when, of.asker, of.ofPrivate)
					requireAsFirst(when, of.asker, of.givenHidden)
					return
				}
				requireMissing(of.ofPrivate, goingQuestions+"/", "/stream", "GOING_REQUEST_NOT_FOUND")
				withdrawn := of.givenHidden
				withdrawn.says = contracts.GoingErrorAnswerWithdrawn
				requireAsFirst(when, of.asker, withdrawn)
				if strings.Contains(first[withdrawn.path], privateWords) {
					t.Errorf("%s, %s streams %s: %s", when, of.asker.name, withdrawn.name, first[withdrawn.path])
				}
			})
			state.RequireRole(t, "the stream of a run", func() {
				requireAsFirst(when, of.asker, of.runOfPublic)
				if seesPrivate {
					requireAsFirst(when, of.asker, of.runOfPrivate)
				} else {
					requireMissing(of.runOfPrivate, apitest.CommandBarRuns+"/", "/events", "GOING_RUN_NOT_FOUND")
				}
			})
		}
	})

	ofMember, ofLimited := all[0], all[2]
	storetest.HideFromRequests(t, w.rig.Database, "people", `email <> '`+limitedLogin+`'`)
	for _, table := range []string{"going_requests", "going_events", "going_request_sources"} {
		storetest.HideFromRequests(t, w.rig.Database, table, "true")
	}
	for _, own := range []stream{ofLimited.ofPublic, ofLimited.runOfPublic} {
		requireAsFirst("with the questions and everybody else hidden from the role of requests", ofLimited.asker, own)
	}
	storetest.HideFromRequests(t, w.rig.Database, "issues", `key = '`+w.openIssue+`'`)
	requireSaying(t, "with the issue that the answer was given hidden from the role of requests, "+ofMember.ofPublic.name,
		contracts.GoingErrorAnswerWithdrawn, read(ofMember.asker, ofMember.ofPublic.path))
	storetest.HideFromRequests(t, w.rig.Database, "going_runs", "true")
	apitest.RequireRefused(t, read(ofMember.asker, ofMember.runOfPublic.path), http.StatusNotFound, "GOING_RUN_NOT_FOUND")
}
