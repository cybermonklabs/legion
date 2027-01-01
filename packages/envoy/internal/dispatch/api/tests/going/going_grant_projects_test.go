//go:build testhooks

package going_test

import (
	"errors"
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
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestARunOnAPersonalTokenReadsWhatTheTokenReads(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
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

func TestAWriteItsTokenMayNotMakeStopsTheRunWithTheRowApprovedAndAContinueWithTheRightMakesItOnce(t *testing.T) {
	t.Parallel()
	w, _ := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes", "row_1": "yes"})
	urgent := apitest.CreatedIssue(t, "Ferry lights", apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.CommandWitnessProject, "title": "Ferry lights", "priority": 2}, "")).Key
	timetable := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
	token := apitest.MintPersonalToken(t, w.Alice, "", "a token without p0", []string{model.ScopePerson}).Token
	const words = "make the ferry lights urgent and call the timetable the winter one"
	r := w.ProposeReviewedByToken(t, token, words, apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+urgent, map[string]any{"priority": 0}),
		apitest.AutoReviewRename(t, timetable, "Ferry timetable for the winter"))
	if released := r.Released(); !slices.Equal(released, []int{0, 1}) {
		t.Fatalf("Auto-review released rows %v, want both", released)
	}
	var stopped *agentwire.Error
	if err := r.Write(t, 0); !errors.As(err, &stopped) || stopped.Code != apicode.AgentGrantEnded.FrameName() || stopped.Reason != "SCOPE_MISSING:p0" {
		t.Fatalf("the write of P0 by a token without p0 answers %v, want the run stopped for SCOPE_MISSING:p0", err)
	}
	landings, read := goingplan.Landings(t.Context(), w.Db.Pool, r.Request.Run)
	if row := w.ReadPlan(t, r.Path).Rows[0]; read != nil || len(landings) != 0 || row.State != "approved" {
		t.Fatalf("the write refused for its scope keeps %d landings (%v) and reads its row %s (%q), want no landing and the row approved, as before its call",
			len(landings), read, row.State, row.Reason)
	}
	if err := r.Client.End(t.Context(), agentwire.EndRequest{Run: r.Request.Run, LeaseToken: r.Request.LeaseToken,
		State: agentwire.StateStopped, Reason: stopped.Reason}); err != nil {
		t.Fatal(err)
	}
	said, _ := apiMoveGoing.GoingEndReason(stopped.Reason, "")
	if !strings.Contains(said, "does not hold the scope p0; give the token that scope") {
		t.Fatalf("the run's end reads %q, want the scope and what to do named", said)
	}
	made := func(what, path, state string) {
		t.Helper()
		var priority int
		if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(priority, -1) from issues where key = $1`, urgent).Scan(&priority); err != nil {
			t.Fatal(err)
		}
		ended, reason := w.StoredEnd(t, path)
		title, done := w.IssueTitle(t, timetable), state == "done"
		if ended != state || !done && reason != said || (priority == 0) != done || (title == "Ferry timetable for the winter") != done {
			t.Fatalf("%s ends %s %q and leaves the priority %d and the title %q, want it %s, in the words %q when it stops, and both changes made only when it is done",
				what, ended, reason, priority, title, state, said)
		}
	}
	made("the run whose write the token may not make", r.Path, "stopped")

	again := apitest.AgentRequest(t, w.Handler, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: words, Continues: r.Request.Run}, token)
	second := apitest.CommandBarRuns + "/" + apitest.DecodeBody[struct{ ID string }](t, apitest.RequireCreated(t, again)).ID
	w.PlannerCarriesOut(t, time.Hour)
	made("a Continue with the same token", second, "stopped")

	signedIn := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns,
		apiMoveGoing.GoingRunInputForTest{Words: words, Continues: apitest.RunIDOf(second)}, "")
	third := apitest.CommandBarRuns + "/" + apitest.DecodeBody[struct{ ID string }](t, apitest.RequireCreated(t, signedIn)).ID
	w.PlannerCarriesOut(t, time.Hour)
	made("a Continue with the sign-in, which holds p0", third, "done")
	for path, want := range map[string]int{r.Path: 0, second: 0, third: 2} {
		if kept, err := goingplan.Landings(t.Context(), w.Db.Pool, apitest.RunIDOf(path)); err != nil || len(kept) != want {
			t.Errorf("run %s keeps %d landings (%v), want %d: each change made once, by the Continue with the sign-in", path, len(kept), err, want)
		}
	}
}

func TestAReadItsTokenMayNoLongerMakeStopsTheRunAndNamesTheScope(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	minted := apitest.MintPersonalToken(t, w.Alice, "", "a token that reads", []string{model.ScopePerson})
	const words = "what is the ferry timetable about"
	started := apitest.AgentRequest(t, w.Handler, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: words}, minted.Token)
	run := apitest.DecodeBody[struct{ ID string }](t, apitest.RequireCreated(t, started)).ID
	client, lease := testserver.E4Lease(t, w.Server, run)
	read := agentwire.CallRequest{Run: run, LeaseToken: lease.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch,
		Arguments: apitest.ReadCall(t, "/api/v2/issues/"+issue)}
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
	if state, reason := w.StoredEnd(t, path); state != "stopped" || reason != said || !strings.Contains(reason, "the scope person; give the token that scope") {
		t.Fatalf("the run ends %s %q, want stopped %q, which names the scope and what to do", state, reason, said)
	}
	apitest.RequireCommandStatus(t, "Continue with the sign-in", apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns,
		apiMoveGoing.GoingRunInputForTest{Words: words, Continues: run}, ""), http.StatusCreated)
}
