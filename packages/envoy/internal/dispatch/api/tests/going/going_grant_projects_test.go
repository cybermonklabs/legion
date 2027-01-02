//go:build testhooks

package going_test

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestARunOnAPersonalTokenReadsWhatTheTokenReads(t *testing.T) {
	t.Parallel()
	const admin = "grace@example.com"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Admins: []string{admin}})
	const other = "OTHER"
	if made := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": other, "name": other}); made.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", other, made.Code, made.Body)
	}
	issues := map[string]string{}
	for _, project := range []string{apitest.BrokerTestProject, other, apitest.PrivateTestProject} {
		issues[project] = rig.Issue(t, project, "An issue of "+project, nil)
	}
	const restricted, full, unlisting = "dave@example.com", "erin@example.com", "frank@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, restricted, "restricted", apitest.BrokerTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, restricted, "restricted", other)
	testserver.SeedMember(t, rig.Database, rig.Deps, full, "full", apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, unlisting, "full", apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, admin, "full", apitest.BrokerTestProject)
	rig.MakePrivate(t)
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(rig.Served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}

	for _, of := range []struct {
		name, login string
		lists       []string
		reads       map[string]int
	}{
		{"a restricted member's token that lists one project", restricted, []string{apitest.BrokerTestProject},
			map[string]int{apitest.BrokerTestProject: http.StatusOK, other: http.StatusNotFound}},
		{"a full member's token that lists a private project", full, []string{apitest.PrivateTestProject},
			map[string]int{apitest.PrivateTestProject: http.StatusOK, apitest.BrokerTestProject: http.StatusOK}},
		{"a full member's token that lists none", unlisting, nil,
			map[string]int{apitest.PrivateTestProject: http.StatusNotFound, apitest.BrokerTestProject: http.StatusOK}},
	} {
		minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens",
			map[string]any{"name": of.name, "scopes": []string{model.ScopePerson}, "projects": of.lists}, of.login)
		apitest.RequireTaken(t, "mint "+of.name, minted, http.StatusCreated)
		token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
		started := apitest.AgentRequest(t, rig.Handler, http.MethodPost, apitest.CommandBarRuns, map[string]string{"words": "What changed?"}, token)
		apitest.RequireTaken(t, "start a run with "+of.name, started, http.StatusCreated)
		run := apitest.DecodeBody[struct{ ID string }](t, started).ID
		claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "token-projects"})
		if err != nil || claim.Run == nil || claim.Run.ID != run {
			t.Fatalf("claim the run of %s: %+v, %v", of.name, claim.Run, err)
		}
		for project, want := range of.reads {
			direct := apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+issues[project], nil, token)
			answer, err := client.Call(t.Context(), agentwire.CallRequest{
				Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch,
				Arguments: apitest.ReadCall(t, "/api/v2/issues/"+issues[project]),
			})
			if err != nil {
				t.Fatalf("%s reads %s in its run: %v", of.name, project, err)
			}
			if answer.Status != want || direct.Code != want {
				t.Errorf("%s reads %s: %d in its run and %d by itself, want %d", of.name, project, answer.Status, direct.Code, want)
			}
		}
	}
	minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "an administrator's token", "scopes": []string{model.ScopePerson}, "projects": []string{apitest.BrokerTestProject}}, admin)
	apitest.RequireTaken(t, "mint an administrator's token", minted, http.StatusCreated)
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	started := apitest.AgentRequest(t, rig.Handler, http.MethodPost, apitest.CommandBarRuns, map[string]string{"words": "Who may see what?"}, token)
	apitest.RequireTaken(t, "start a run with an administrator's token", started, http.StatusCreated)
	run := apitest.DecodeBody[struct{ ID string }](t, started).ID
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "token-projects"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("claim the run of an administrator's token: %+v, %v", claim.Run, err)
	}
	for _, path := range []string{"/api/v2/members", "/api/v2/projects/" + apitest.PrivateTestProject + "/access"} {
		direct := apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, token)
		answer, err := client.Call(t.Context(), agentwire.CallRequest{
			Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch,
			Arguments: apitest.ReadCall(t, path),
		})
		if err != nil {
			t.Fatalf("an administrator's token reads %s in its run: %v", path, err)
		}
		if direct.Code == http.StatusOK || answer.Status != direct.Code {
			t.Errorf("an administrator's token reads %s: %d in its run and %d by itself, want the same refusal", path, answer.Status, direct.Code)
		}
	}
}

func TestAPlanThatClearsAPriorityIsJudgedWithTheParentThatStays(t *testing.T) {
	t.Parallel()
	w, _ := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
	hidden := testserver.CreateTestIssue(t, w.Alice, "VAULT", "At once, in a private project")
	seen := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "At once, in a public project")
	apitest.SeedExec(t, w.Db, "give both issues the priority zero", `update issues set priority = 0`)
	apitest.SeedExec(t, w.Db, "make VAULT private", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, apitest.CommandWitnessAlice)
	w.SaveMode(t, w.Bob, goingrun.ModeAutoReview)
	token := apitest.MintPersonalToken(t, w.Bob, "", "a token without p0", []string{model.ScopePerson}).Token
	for _, row := range []struct {
		title   string
		parent  *string
		fields  map[string]any
		refused bool
	}{
		{"below a hidden parent, the priority alone", &hidden, map[string]any{"priority": nil}, true},
		{"below a hidden parent, the parent too", &hidden, map[string]any{"priority": nil, "parent": nil}, true},
		{"below a seen parent, the priority alone", &seen, map[string]any{"priority": nil}, true},
		{"below a seen parent, the parent too", &seen, map[string]any{"priority": nil, "parent": nil}, false},
		{"with no parent, the priority alone", nil, map[string]any{"priority": nil}, false},
		{"with no parent, the parent too", nil, map[string]any{"priority": nil, "parent": nil}, false},
	} {
		issue := apitest.CreatedIssue(t, row.title, apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": apitest.CommandWitnessProject, "title": row.title, "parent": row.parent, "priority": 2, "force": true}, "")).Key
		r := w.ProposeReviewedByToken(t, token, "clear the priority of "+issue,
			apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, row.fields))
		if released := r.Released(); !slices.Equal(released, []int{0}) {
			t.Fatalf("%s: Auto-review released rows %v, want the change, which the token's own credential writes", row.title, released)
		}
		write := r.Answer.Run[0]
		answer, err := r.Client.Call(t.Context(), agentwire.CallRequest{Run: r.Request.Run, LeaseToken: r.Request.LeaseToken,
			Step: 2, Call: 1, Kind: agentwire.KindRoute, Row: &write.PlanRow, Tool: write.Tool, Arguments: write.Arguments})
		landings, read := goingplan.Landings(t.Context(), w.Db.Pool, r.Request.Run)
		var stopped *agentwire.Error
		refused := errors.As(err, &stopped) && stopped.Reason == "SCOPE_MISSING:p0" && len(landings) == 0
		if read != nil || refused != row.refused || !row.refused && (err != nil || answer.Status < 200 || answer.Status >= 300) {
			t.Errorf("%s: the released row answers %d %s (%v) and keeps %d landings, want it refused for the p0 scope, which stops the run and keeps no landing: %t",
				row.title, answer.Status, answer.Body, err, len(landings), row.refused)
		}
		apitest.RequireTaken(t, "stop the run", apitest.DispatchRequest(t, w.Bob, http.MethodPut, r.Path+"/state",
			map[string]string{"state": "stopped"}, ""), http.StatusOK)
	}
}

func TestAFieldRowItsTokenMayNotMakeStopsTheRunThereAndAContinueWithTheRightMakesItOnce(t *testing.T) {
	t.Parallel()
	w, _ := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes", "row_1": "yes", "row_2": "yes"})
	safety := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry safety")
	apitest.SeedExec(t, w.Db, "give the parent the priority zero", `update issues set priority = 0 where key = $1`, safety)
	lights := apitest.CreatedIssue(t, "Ferry lights", apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.CommandWitnessProject, "title": "Ferry lights", "parent": safety, "priority": 2, "force": true}, "")).Key
	timetable := w.FileIssue(t, "Ferry timetable")
	moorings := w.FileIssue(t, "Ferry moorings")
	w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
	token := apitest.MintPersonalToken(t, w.Alice, "", "a token without p0", []string{model.ScopePerson}).Token
	const words = "call the timetable the winter one, let the ferry lights take their parent's priority and call the moorings the winter ones"
	r := w.ProposeReviewedByToken(t, token, words, apitest.AutoReviewRename(t, timetable, "Ferry timetable for the winter"),
		apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+lights, map[string]any{"priority": nil}),
		apitest.AutoReviewRename(t, moorings, "Ferry moorings for the winter"))
	if released := r.Released(); !slices.Equal(released, []int{0, 1, 2}) {
		t.Fatalf("Auto-review released rows %v, want all three", released)
	}
	if err := r.Write(t, 0); err != nil {
		t.Fatalf("the rename the token may make answers %v", err)
	}
	var stopped *agentwire.Error
	if err := r.Write(t, 1); !errors.As(err, &stopped) || stopped.Code != apicode.AgentGrantEnded.FrameName() || stopped.Reason != "SCOPE_MISSING:p0" {
		t.Fatalf("the field row that leaves the lights at P0, by a token without p0, answers %v, want the run stopped for SCOPE_MISSING:p0", err)
	}
	if err := r.Client.End(t.Context(), agentwire.EndRequest{Run: r.Request.Run, LeaseToken: r.Request.LeaseToken,
		State: agentwire.StateStopped, Reason: stopped.Reason}); err != nil {
		t.Fatal(err)
	}
	said, _ := apiMoveGoing.GoingEndReason(stopped.Reason, "")
	if !strings.Contains(said, "does not hold the scope p0; give the token that scope, or Continue with your sign-in to go on") {
		t.Fatalf("the run's end reads %q, want the scope and what to do named", said)
	}
	ran := func(what, path, state string, states []string, tries []int, landed int) {
		t.Helper()
		ended, reason := w.StoredEnd(t, path)
		var stored []string
		var tried []int
		if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(array_agg(state order by row), '{}'), coalesce(array_agg(tries order by row), '{}')
			from going_plan_rows where run_id = $1::uuid`, apitest.RunIDOf(path)).Scan(&stored, &tried); err != nil {
			t.Fatal(err)
		}
		landings, err := goingplan.Landings(t.Context(), w.Db.Pool, apitest.RunIDOf(path))
		if ended != state || state == "stopped" && reason != said || !slices.Equal(stored, states) || !slices.Equal(tried, tries) || err != nil || len(landings) != landed {
			t.Fatalf("%s ends %s %q with its rows %v tried %v and %d landings (%v), want it %s, in the words %q when it stops, with its rows %v tried %v and %d landings",
				what, ended, reason, stored, tried, len(landings), err, state, said, states, tries, landed)
		}
		var priority int
		if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(priority, -1) from issues where key = $1`, lights).Scan(&priority); err != nil {
			t.Fatal(err)
		}
		made, title := state == "done", w.IssueTitle(t, moorings)
		if (priority == -1) != made || (title == "Ferry moorings for the winter") != made || w.IssueTitle(t, timetable) != "Ferry timetable for the winter" {
			t.Fatalf("after %s the lights' priority is %d and the moorings are called %q, want the two changes after the rename made only when a run is done", what, priority, title)
		}
	}
	ran("the run whose token may not make its second row", r.Path, "stopped", []string{"done", "approved", "approved"}, []int{1, 1, 0}, 1)
	path := r.Path
	for n := range 2 {
		again := apitest.AgentRequest(t, w.Handler, http.MethodPost, apitest.CommandBarRuns,
			apiMoveGoing.GoingRunInputForTest{Words: words, Continues: apitest.RunIDOf(path)}, token)
		path = apitest.CommandBarRuns + "/" + apitest.DecodeBody[struct{ ID string }](t, apitest.RequireCreated(t, again)).ID
		w.PlannerCarriesOut(t, time.Hour)
		ran(fmt.Sprintf("Continue %d with the same token", n+1), path, "stopped", []string{"approved", "approved"}, []int{1, 0}, 0)
	}
	signedIn := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns,
		apiMoveGoing.GoingRunInputForTest{Words: words, Continues: apitest.RunIDOf(path)}, "")
	path = apitest.CommandBarRuns + "/" + apitest.DecodeBody[struct{ ID string }](t, apitest.RequireCreated(t, signedIn)).ID
	w.PlannerCarriesOut(t, time.Hour)
	ran("a Continue with the sign-in, which holds p0", path, "done", []string{"done", "done"}, []int{1, 1}, 2)
}

func TestACallRowItsTokenMayNotMakeStopsTheRunWithTheRowApprovedAndNamesTheScope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reason, says string
		refuse             func(testserver.CommandCallRun)
	}{
		{"a challenge that names the scope", "SCOPE_MISSING:person", "does not hold the scope person; give the token that scope, or Continue with your sign-in to go on",
			func(c testserver.CommandCallRun) {
				routes, refusing := testserver.GoingWritesOf(c.W.Server).Handler(), http.NewServeMux()
				refusing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost && r.URL.Path == "/api/v2/issues/"+c.Issue+"/comments" {
						core.RefuseMissingScope(out, r, model.ScopePerson, "a comment needs the person scope")
						return
					}
					routes.ServeHTTP(out, r)
				})
				testserver.GoingWritesOf(c.W.Server).Put(refusing)
			}},
		{"no challenge", "SCOPE_MISSING", "does not hold a scope this needs; give the token that scope, or Continue with your sign-in to go on",
			func(c testserver.CommandCallRun) {
				c.W.AnswerFirstWrites(1, apicode.OAuthScopeRequired, "a comment needs a scope")
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const words = "The winter timetable starts on Monday."
			c := startCommandCall(t, words)
			tc.refuse(c)
			row := c.Run.Rows[0]
			var stopped *agentwire.Error
			if _, err := c.Client.Call(t.Context(), agentwire.CallRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken, Step: c.Step, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}); !errors.As(err, &stopped) ||
				stopped.Code != apicode.AgentGrantEnded.FrameName() || stopped.Reason != tc.reason {
				t.Fatalf("the comment refused for its scope answers %v, want the run stopped for %s", err, tc.reason)
			}
			landings, read := goingplan.Landings(t.Context(), c.W.Db.Pool, c.Id)
			if row := c.W.ReadPlan(t, c.Path).Rows[0]; read != nil || len(landings) != 0 || row.State != "approved" || c.Comments(t, words) != 0 {
				t.Fatalf("the call row refused for its scope keeps %d landings (%v), %d comments and reads %s (%q), want no landing, no comment and the row approved, as before its call",
					len(landings), read, c.Comments(t, words), row.State, row.Reason)
			}
			if err := c.Client.End(t.Context(), agentwire.EndRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken, State: agentwire.StateStopped, Reason: stopped.Reason}); err != nil {
				t.Fatal(err)
			}
			if state, reason := c.W.StoredEnd(t, c.Path); state != "stopped" || !strings.Contains(reason, tc.says) {
				t.Fatalf("the run ends %s %q, want it stopped in words that hold %q", state, reason, tc.says)
			}
		})
	}
}

func TestAReadItsTokenMayNoLongerMakeStopsTheRunAndNamesTheScope(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"ask", "do"} {
		t.Run(line, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			minted := apitest.MintPersonalToken(t, w.Alice, "", "a token that reads", []string{model.ScopePerson})
			const words = "what is the ferry timetable about"
			started := apitest.AgentRequest(t, w.Handler, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: words, Line: line}, minted.Token)
			run := apitest.DecodeBody[struct{ ID string }](t, apitest.RequireCreated(t, started)).ID
			client, lease := testserver.E4Lease(t, w.Server, run)
			read := agentwire.CallRequest{Run: run, LeaseToken: lease.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch,
				Arguments: apitest.ReadCall(t, "/api/v2/projects?include=default_assignee")}
			if answer, err := client.Call(t.Context(), read); err != nil || answer.Status != http.StatusOK {
				t.Fatalf("control: the token's read answers %d %s, %v, want 200", answer.Status, answer.Body, err)
			}
			apitest.RequireTaken(t, "leave the token the scope issue-create alone", apitest.DispatchRequest(t, w.Alice, http.MethodPatch,
				"/api/v1/me/agent-tokens/"+minted.ID, map[string]any{"scopes": []string{model.ScopeIssueCreate}}, ""), http.StatusOK)
			var stopped *agentwire.Error
			if answer, err := client.Call(t.Context(), read); !errors.As(err, &stopped) || stopped.Code != apicode.AgentGrantEnded.FrameName() || stopped.Reason != "SCOPE_MISSING:person" {
				t.Fatalf("the read by a token without the scope person answers %d %s, %v, want the run stopped for SCOPE_MISSING:person", answer.Status, answer.Body, err)
			}
			if err := client.End(t.Context(), agentwire.EndRequest{Run: run, LeaseToken: lease.LeaseToken, State: agentwire.StateStopped, Reason: stopped.Reason}); err != nil {
				t.Fatal(err)
			}
			path := apitest.CommandBarRuns + "/" + run
			said, _ := apiMoveGoing.GoingEndReason(stopped.Reason, "")
			if state, reason := w.StoredEnd(t, path); state != "stopped" || reason != said || !strings.Contains(reason, "the scope person; give the token that scope, or Continue with your sign-in to go on") {
				t.Fatalf("the run ends %s %q, want stopped %q, which names the scope and what to do", state, reason, said)
			}
			apitest.RequireCommandStatus(t, "Continue with the sign-in", apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns,
				apiMoveGoing.GoingRunInputForTest{Words: words, Line: line, Continues: run}, ""), http.StatusCreated)
		})
	}
}
