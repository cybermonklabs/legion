//go:build testhooks

package going_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// Whoever starts something about a name that they don't see learns no more from the start, from its repeat and from what it
// began, than about a name that nobody made.
func TestAStartAboutAHiddenNameAnswersAsAboutOneThatNobodyMade(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{Answerer: &fakeAnswerer{frames: answerOfTheVault()}})
	const (
		nobodys = "NOWHERE"
		taken   = "201, then 200"
	)
	outsiders := w.mintToken(t, w.outsider, "the outsider's token", apitest.BrokerTestProject)
	run := func(about string) func(name string) map[string]any {
		return func(name string) map[string]any { return runInput(map[string]string{about: name}, "") }
	}
	starts := []struct {
		name, path      string
		about           func(name string) map[string]any
		theirs, missing string
		public          string
		alsoHidden      string
		code            string
	}{
		{"a run in a project", apitest.CommandBarRuns, run("project"), apitest.PrivateTestProject, nobodys, apitest.BrokerTestProject, "", "PROJECT_NOT_FOUND"},
		{"a run about an issue", apitest.CommandBarRuns, run("issue"), w.hiddenIssue, nobodys + "-1", w.openIssue, apitest.PrivateTestProject + "-999", "ISSUE_NOT_FOUND"},
		{"a question of a project", goingQuestions, func(name string) map[string]any { return map[string]any{"words": "What is due?", "project": name} },
			apitest.PrivateTestProject, nobodys, apitest.BrokerTestProject, "", "PROJECT_NOT_FOUND"},
	}
	ask := func(caller goingCaller, at int, name string) string {
		t.Helper()
		start, key := starts[at], uuid.NewString()
		answer := w.keyed(t, caller, http.MethodPost, start.path, key, start.about(name))
		if answer.Code != http.StatusCreated {
			again := w.keyed(t, caller, http.MethodPost, start.path, key, start.about(name))
			return strings.NewReplacer(name, "<the name>", key, "<the key>").Replace(fmt.Sprintf("%d %s, repeated (%t) %d %s",
				answer.Code, answer.Body.String(), apitest.Replayed(again), again.Code, again.Body.String()))
		}
		began := start.path + "/" + apitest.DecodeBody[struct{ ID string }](t, answer).ID
		if start.path == goingQuestions {
			return fmt.Sprintf("201, then %d", caller.send(t, w.rig.Handler, http.MethodGet, began+"/stream", nil).Code)
		}
		return fmt.Sprintf("201, then %d", caller.send(t, w.rig.Handler, http.MethodPut, began+"/state", stopRun).Code)
	}
	recorded := func() int {
		return w.count(t, `select (select count(*) from going_runs) + (select count(*) from going_requests)
			+ (select count(*) from graph_nodes where kind = 'interaction')`)
	}
	requireStarts := func(when string, callers []goingCaller, nameOf func(at int) string) {
		t.Helper()
		for at, start := range starts {
			for _, caller := range callers {
				if got := ask(caller, at, nameOf(at)); got != taken {
					t.Errorf("%s, %s starts %s, %s: %s, want %s", when, caller.name, start.name, nameOf(at), got, taken)
				}
			}
		}
	}
	// requireAlike holds each start about a name that nobody made to its refusal, and one about each hidden name to the same.
	requireAlike := func(when string, callers []goingCaller, hiddenOf func(at int) []string) {
		t.Helper()
		before := recorded()
		for at, start := range starts {
			for _, caller := range callers {
				missing := ask(caller, at, start.missing)
				if !strings.HasPrefix(missing, "404 ") || strings.Count(missing, `"`+start.code+`"`) != 2 {
					t.Errorf("%s, %s starts %s that nobody made: %s, want 404 %s", when, caller.name, start.name, missing, start.code)
				}
				for _, name := range hiddenOf(at) {
					if hidden := ask(caller, at, name); hidden != missing {
						t.Errorf("%s, %s starts %s that is hidden, %s: %s, and one that nobody made: %s", when, caller.name, start.name, name, hidden, missing)
					}
				}
			}
		}
		if after := recorded(); after != before {
			t.Errorf("%s, the refused starts recorded %d rows, want none", when, after-before)
		}
	}
	missing, theirs := func(at int) string { return starts[at].missing }, func(at int) string { return starts[at].theirs }
	public, none := func(at int) string { return starts[at].public }, func(int) []string { return nil }
	hidden := func(at int) []string {
		return slices.DeleteFunc([]string{starts[at].theirs, starts[at].alsoHidden}, func(name string) bool { return name == "" })
	}
	sees, others := []goingCaller{w.member, w.hidden}, []goingCaller{w.open, w.unlisted, w.outsider, outsiders}

	requireStarts("while every project is public", slices.Concat(sees, others), missing)
	w.rig.MakePrivate(t)
	requireAlike("once a project is private", others, hidden)
	requireAlike("once a project is private", sees, none)
	requireStarts("once a project is private", sees, theirs)
	requireStarts("once a project is private", slices.Concat(sees, others), public)
	w.takeTheMemberOff(t)
	requireAlike("once the member left the project", sees, hidden)
	requireStarts("once the member left the project", append(slices.Clone(others), w.member), public)
	// The token that lists the project they left starts there too, and loses only its run's answer (MissesListedProjectClause).
	for at, start := range starts {
		want := taken
		if start.path == apitest.CommandBarRuns {
			want = "201, then 404"
		}
		if got := ask(w.hidden, at, start.public); got != want {
			t.Errorf("once the member left the project, %s starts %s, %s: %s, want %s", w.hidden.name, start.name, start.public, got, want)
		}
	}
}

// Every statement of the request counts, since what a start asks about its name isn't all about runs.
func TestAStartAboutANameAddsNoStatementWhileEveryProjectIsPublic(t *testing.T) {
	t.Parallel()
	trace := &apitest.ListReadStatements{}
	w := newGoingWorld(t, testserver.TestServerOptions{Tracer: trace})
	start := func(about map[string]string) int {
		t.Helper()
		request, answer := w.member.request(t, http.MethodPost, apitest.CommandBarRuns, runInput(about, "")), httptest.NewRecorder()
		trace.Take()
		w.rig.Handler.ServeHTTP(answer, request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
		apitest.RequireTaken(t, "start a run", answer, http.StatusCreated)
		return len(trace.Take())
	}
	start(nil)
	for _, state := range []struct {
		name           string
		project, issue int
	}{{"while every project is public", 0, 0}, {"once a project is private", 0, 1}} {
		if state.issue != 0 {
			w.rig.MakePrivate(t)
		}
		plain := start(nil)
		project, issue := start(map[string]string{"project": apitest.PrivateTestProject}), start(map[string]string{"issue": w.hiddenIssue})
		t.Logf("%s a start sends %d statements, %d about a project and %d about an issue", state.name, plain, project, issue)
		if project != plain+state.project || issue != plain+state.issue {
			t.Errorf("%s a start sends %d statements, %d about a project and %d about an issue, want %d and %d more",
				state.name, plain, project, issue, state.project, state.issue)
		}
	}
}
