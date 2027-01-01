//go:build testhooks

package going_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/testwait"
)

const hiddenTitle = "An issue of the private project"

type toldWay struct {
	name, says string
	tell       func(t *testing.T, run *agentwire.ClaimedRun) (string, error)
}

func (w goingWorld) claim(t *testing.T, run string) *agentwire.ClaimedRun {
	t.Helper()
	claim, err := w.client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "sources"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("claim run %s: %+v, %v", run, claim.Run, err)
	}
	return claim.Run
}

func (w goingWorld) call(t *testing.T, run *agentwire.ClaimedRun, request agentwire.CallRequest) (string, error) {
	t.Helper()
	request.Run, request.LeaseToken, request.Step, request.Call = run.ID, run.LeaseToken, 2, 1
	answer, err := w.client.Call(t.Context(), request)
	return string(answer.Body), err
}

func (w goingWorld) read(t *testing.T, run *agentwire.ClaimedRun, path string) (string, error) {
	t.Helper()
	return w.call(t, run, agentwire.CallRequest{Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch, Arguments: apitest.ReadCall(t, path)})
}

func (w goingWorld) propose(t *testing.T, run *agentwire.ClaimedRun, change agentwire.PlanChange) (string, error) {
	t.Helper()
	return w.call(t, run, agentwire.CallRequest{Kind: agentwire.KindPlan, Proposal: &agentwire.PlanProposal{Summary: planWords, Changes: []agentwire.PlanChange{change}}})
}

func (w goingWorld) step(t *testing.T, run *agentwire.ClaimedRun, kind string, body any, frames ...agentwire.Frame) error {
	t.Helper()
	_, err := w.client.Step(t.Context(), agentwire.StepRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: 1, Kind: kind, Body: apitest.CommandJSON(t, body), Frames: frames})
	return err
}

func (w goingWorld) say(t *testing.T, run *agentwire.ClaimedRun, frame, text string) {
	t.Helper()
	if _, err := goingrun.Append(t.Context(), w.rig.Database.Pool, run.ID, run.LeaseToken,
		[]goingrun.Frame{{Name: frame, Data: apitest.CommandJSON(t, map[string]string{"text": text})}}); err != nil {
		t.Fatalf("store the frame %q of run %s: %v", text, run.ID, err)
	}
	api.ServerGoingRunEventsForTest(w.rig.Served).NotifyRunChanged(run.ID)
}

func refusalOfPlan(proposed string, err error) (string, error) {
	var refused *agentwire.Error
	if errors.As(err, &refused) && refused.Code == apicode.AgentCallRefused.FrameName() {
		return refused.Message, nil
	}
	return proposed, err
}

func (w goingWorld) waysToTellOfTheHiddenProject() []toldWay {
	return []toldWay{
		{"a read of an issue", hiddenTitle, func(t *testing.T, run *agentwire.ClaimedRun) (string, error) {
			return w.read(t, run, "/api/v2/issues/"+w.hiddenIssue)
		}},
		{"the title of an agent that holds an issue of the public project", "At work in the vault", func(t *testing.T, run *agentwire.ClaimedRun) (string, error) {
			const agent = "ses-in-the-vault"
			held := w.rig.Issue(t, apitest.BrokerTestProject, "An issue that an agent holds", nil)
			apitest.SeedSession(t, w.rig.Database, agent, apitest.PrivateTestProject)
			apitest.SeedExec(t, w.rig.Database, "the agent holds "+held, `update issues set claimed_by = $2, claimed_at = now() where key = $1`,
				held, `{"kind":"session","id":"`+agent+`","origin":{"session_title":"At work in the vault"}}`)
			return w.read(t, run, "/api/v2/issues/"+held)
		}},
		{"the roster", `"items"`, func(t *testing.T, run *agentwire.ClaimedRun) (string, error) {
			return w.read(t, run, "/api/v2/agents")
		}},
		{"the priorities", "", func(t *testing.T, run *agentwire.ClaimedRun) (string, error) {
			return w.read(t, run, "/api/v2/priorities")
		}},
		{"the rows of a plan", hiddenTitle, func(t *testing.T, run *agentwire.ClaimedRun) (string, error) {
			return w.propose(t, run, apitest.E4Rename(t, w.hiddenIssue, planWords))
		}},
		{"the refusal of a plan", going.PlanTargetRefusal().Reason, func(t *testing.T, run *agentwire.ClaimedRun) (string, error) {
			const nowhere = "NONE-404"
			proposed, err := w.propose(t, run, apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+w.hiddenIssue, map[string]any{"parent": nowhere}))
			if err == nil {
				t.Fatalf("a move of %s under %s, which no issue is, is proposed: %s", w.hiddenIssue, nowhere, proposed)
			}
			return refusalOfPlan(proposed, err)
		}},
		{"the refusal of an approved row that quotes a document", "The chart hangs in the north room.", func(t *testing.T, run *agentwire.ClaimedRun) (string, error) {
			document := testserver.CreateIssueDocument(t, w.rig.Handler, w.hiddenIssue, "chart.md", "The chart hangs in the north room.\n")
			if proposed, err := w.propose(t, run, apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+w.hiddenIssue+"/comments", map[string]any{
				"body":       "Say where the chart is.",
				"anchor":     map[string]string{"artifact": document.ID, "quote": "The chart is lost."},
				"suggestion": map[string]string{"replace_with": "The chart is found."},
			})); err != nil {
				t.Fatalf("propose a suggestion whose quote the document does not hold: %s, %v", proposed, err)
			}
			read := w.member.send(t, w.rig.Handler, http.MethodGet, runPath(run.ID)+"/plan", nil)
			apitest.RequireTaken(t, "the member reads the plan of the suggestion", read, http.StatusOK)
			plan := apitest.DecodeBody[goingplan.Plan](t, read)
			apitest.RequireTaken(t, "the member approves the suggestion", w.member.send(t, w.rig.Handler, http.MethodPut, runPath(run.ID)+"/plan-review", map[string]any{
				"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []apitest.CommandTick{{Row: 0, Tick: true}},
			}), http.StatusOK)
			*run = *w.claim(t, run.ID)
			if len(run.Rows) != 1 {
				t.Fatalf("the approval gives the run the rows %+v, want the one suggestion", run.Rows)
			}
			row := run.Rows[0]
			return w.call(t, run, agentwire.CallRequest{Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		}},
		{"the rows of a block", w.hiddenIssue, func(t *testing.T, run *agentwire.ClaimedRun) (string, error) {
			issues := w.member.send(t, w.rig.Handler, http.MethodGet, "/api/v2/projects/"+apitest.PrivateTestProject+"/issues", nil)
			apitest.RequireTaken(t, "the member lists the private project's issues", issues, http.StatusOK)
			if err := w.step(t, run, agentwire.StepTool, map[string]any{
				"call":   map[string]any{"tool": agentwire.ToolDispatch, "arguments": map[string]string{"method": http.MethodGet, "path": "/api/v2/projects/" + apitest.PrivateTestProject + "/issues"}},
				"result": "step 1, call 1: status 200\n" + issues.Body.String(),
			}); err != nil {
				t.Fatalf("save the list as a step of run %s: %v", run.ID, err)
			}
			return w.call(t, run, agentwire.CallRequest{Kind: agentwire.KindBlock, Block: json.RawMessage(`{"kind":"table","title":"Open issues",
				"steps":[{"step":1,"call":1}],"chain":[{"op":"filter","field":"status","is_not":"done"}],"columns":["key"]}`)})
		}},
		{"the words of a link in its reply", hiddenTitle, func(t *testing.T, run *agentwire.ClaimedRun) (string, error) {
			err := w.step(t, run, agentwire.StepModel, map[string]string{}, agentwire.Frame{Name: going.GoingReplyFrameForTest,
				Data: apitest.CommandJSON(t, map[string]string{"text": "[" + hiddenTitle + "](dispatch://" + w.hiddenIssue + ")"})})
			var stored string
			if unread := w.rig.Database.Pool.QueryRow(t.Context(), `select coalesce((select data->>'text' from going_run_events
				where run_id = $1::uuid and name = $2), '')`, run.ID, going.GoingReplyFrameForTest).Scan(&stored); unread != nil {
				t.Fatal(unread)
			}
			return stored, err
		}},
	}
}

func TestARunGoesToNobodyWhoLostAProjectThatItWasToldOf(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{EnvoyURL: testserver.RosterListenerURL(t, &apitest.FakeRoster{})})
	handler := w.rig.Handler
	w.rig.MakePrivate(t)
	type toldRun struct{ id, what, key string }
	const ofStop = "-stop"
	refusedWhileItRuns := []struct {
		sub  string
		body any
	}{
		{"plan-review", map[string]any{"decision": "reject", "plan": 9, "version": "9"}},
		{"reversal", nil},
	}
	events := func(id string) *httptest.ResponseRecorder {
		return w.member.send(t, handler, http.MethodGet, runPath(id)+"/events", nil)
	}
	ran := func(way toldWay) toldRun {
		t.Helper()
		told := toldRun{what: "a run told by " + way.name, key: uuid.NewString()}
		started := w.keyed(t, w.member, http.MethodPost, apitest.CommandBarRuns, told.key, runInput(nil, ""))
		apitest.RequireTaken(t, "start "+told.what, started, http.StatusCreated)
		told.id = apitest.DecodeBody[struct{ ID string }](t, started).ID
		run := w.claim(t, told.id)
		if given, err := way.tell(t, run); err != nil || given == "" || !strings.Contains(given, way.says) {
			t.Fatalf("%s is given %q, %v; want %q", told.what, given, err, way.says)
		}
		w.say(t, run, going.GoingReplyFrameForTest, privateWords)
		for _, change := range refusedWhileItRuns {
			ask := func() *httptest.ResponseRecorder {
				return w.keyed(t, w.member, http.MethodPut, runPath(told.id)+"/"+change.sub, told.key+"-"+change.sub, change.body)
			}
			refused, again := ask(), ask()
			if refused.Code < http.StatusBadRequest || refused.Code >= http.StatusInternalServerError ||
				!apitest.Replayed(again) || again.Code != refused.Code || again.Body.String() != refused.Body.String() {
				t.Fatalf("%s of %s while it runs: %d %s, then %d (replayed %t) %s; want a refusal, and the same one again",
					change.sub, told.what, refused.Code, refused.Body, again.Code, apitest.Replayed(again), again.Body)
			}
		}
		apitest.RequireTaken(t, "stop "+told.what, w.keyed(t, w.member, http.MethodPut, runPath(told.id)+"/state", told.key+ofStop, stopRun), http.StatusOK)
		requireSaying(t, "the member, who sees each project, reads the events of "+told.what, privateWords, events(told.id))
		return told
	}
	public := ran(toldWay{"a read of an issue of the public project", "Open chart", func(t *testing.T, run *agentwire.ClaimedRun) (string, error) {
		return w.read(t, run, "/api/v2/issues/"+w.openIssue)
	}})
	var hidden []toldRun
	for _, way := range w.waysToTellOfTheHiddenProject() {
		hidden = append(hidden, ran(way))
	}
	followUp := toldRun{id: w.start(t, w.member, nil, hidden[0].id), what: "a run that was told nothing and continues " + hidden[0].what}
	w.stop(t, followUp.id)
	apitest.SeedExec(t, w.rig.Database, "the follow-up notes no project of its own", `update going_runs set copied_project_keys = '{}' where id = $1::uuid`, followUp.id)
	hidden = append(hidden, followUp)

	live := w.claim(t, w.start(t, w.member, nil, ""))
	if given, err := w.read(t, live, "/api/v2/issues/"+w.hiddenIssue); err != nil || !strings.Contains(given, hiddenTitle) {
		t.Fatalf("the open run is given %q, %v; want the private issue", given, err)
	}
	stream, ended := w.stream(t, w.member, runPath(live.ID)+"/events")
	w.say(t, live, "text", "while the member is on the list")
	apitest.WaitUntil(t, "the first frame", func() bool { return strings.Contains(stream.Text(), "while the member is on the list") })
	w.takeTheMemberOff(t)
	w.say(t, live, "text", privateWords)

	for _, run := range hidden {
		for _, route := range []struct {
			method, path string
			body         any
		}{
			{http.MethodGet, "", nil},
			{http.MethodGet, "/plan", nil},
			{http.MethodGet, "/events", nil},
			{http.MethodPut, "/state", stopRun},
			{http.MethodPut, "/reversal", nil},
			{http.MethodPut, "/plan-review", map[string]any{"decision": "reject", "plan": 1, "version": "1"}},
		} {
			w.requireAsMissing(t, w.member, route.method+" "+route.path, run.what, run.id, "GOING_RUN_NOT_FOUND", func(id string) *httptest.ResponseRecorder {
				return w.member.send(t, handler, route.method, runPath(id)+route.path, route.body)
			})
		}
		w.requireAsMissing(t, w.member, "continues", run.what, run.id, "GOING_RUN_NOT_FOUND", func(id string) *httptest.ResponseRecorder {
			return w.member.send(t, handler, http.MethodPost, apitest.CommandBarRuns, runInput(nil, id))
		})
		if run.key == "" {
			continue
		}
		read := w.member.send(t, handler, http.MethodGet, runPath(run.id), nil)
		for what, again := range map[string]*httptest.ResponseRecorder{
			"start": w.keyed(t, w.member, http.MethodPost, apitest.CommandBarRuns, run.key, runInput(nil, "")),
			"stop":  w.keyed(t, w.member, http.MethodPut, runPath(run.id)+"/state", run.key+ofStop, stopRun),
		} {
			if again.Code != read.Code || !apitest.Replayed(again) || again.Body.String() != read.Body.String() {
				t.Errorf("a repeated %s of %s: %d (replayed %t) %s, want what a read of the run answers: %d %s",
					what, run.what, again.Code, apitest.Replayed(again), again.Body, read.Code, read.Body)
			}
		}
		for _, change := range refusedWhileItRuns {
			again := w.keyed(t, w.member, http.MethodPut, runPath(run.id)+"/"+change.sub, run.key+"-"+change.sub, change.body)
			if again.Code != read.Code || again.Body.String() != read.Body.String() {
				t.Errorf("a repeated %s of %s, which was refused: %d %s, want what a read of the run answers: %d %s",
					change.sub, run.what, again.Code, again.Body, read.Code, read.Body)
			}
		}
	}

	requireSaying(t, "who left the private project reads "+public.what, "What is due?", w.member.send(t, handler, http.MethodGet, runPath(public.id), nil))
	requireSaying(t, "who left the private project reads the events of "+public.what, privateWords, events(public.id))
	apitest.RequireTaken(t, "who left the private project goes on with "+public.what,
		w.member.send(t, handler, http.MethodPost, apitest.CommandBarRuns, runInput(nil, public.id)), http.StatusCreated)

	testwait.Receive(t, "the end of the stream of a member who left", ended)
	if sent := stream.Text(); strings.Contains(sent, privateWords) || strings.Contains(sent, "event: end") {
		t.Errorf("a member who left is sent %q, want nothing more", sent)
	}
}

func (w goingWorld) toldOf(t *testing.T, asker goingCaller, issue string) string {
	t.Helper()
	id := w.start(t, asker, nil, "")
	run := w.claim(t, id)
	if given, err := w.read(t, run, "/api/v2/issues/"+issue); err != nil || !strings.Contains(given, issue) {
		t.Fatalf("the run of %s is given %q, %v; want %s", asker.name, given, err, issue)
	}
	w.say(t, run, going.GoingReplyFrameForTest, privateWords)
	apitest.RequireTaken(t, asker.name+" stops run "+id, asker.send(t, w.rig.Handler, http.MethodPut, runPath(id)+"/state", stopRun), http.StatusOK)
	return id
}

func TestAProjectTurnedPrivateHoldsTheRunsThatWereToldOfItBefore(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{})
	events := func(reader goingCaller) func(id string) *httptest.ResponseRecorder {
		return func(id string) *httptest.ResponseRecorder {
			return reader.send(t, w.rig.Handler, http.MethodGet, runPath(id)+"/events", nil)
		}
	}
	lost, kept, members := w.toldOf(t, w.outsider, w.hiddenIssue), w.toldOf(t, w.outsider, w.openIssue), w.toldOf(t, w.member, w.hiddenIssue)
	requireSaying(t, "an outsider reads the run before its project turned private", privateWords, events(w.outsider)(lost))
	w.rig.MakePrivate(t)
	w.requireAsMissing(t, w.outsider, "the events", "a run told of a project that turned private", lost, "GOING_RUN_NOT_FOUND", events(w.outsider))
	requireSaying(t, "an outsider reads the run that was told of the public project", privateWords, events(w.outsider)(kept))
	requireSaying(t, "the member reads the run that was told of their project", privateWords, events(w.member)(members))
}

func TestALimitedMemberIsHeldToTheirProjectsWhileEveryProjectIsPublic(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{Answerer: &fakeAnswerer{frames: answerOfTheVault()}})
	testserver.SeedMember(t, w.rig.Database, w.rig.Deps, apitest.ListedPerson, "restricted", apitest.BrokerTestProject)
	send := func(method, path string, body any) *httptest.ResponseRecorder {
		return w.member.send(t, w.rig.Handler, method, path, body)
	}
	lostRun, keptRun := w.toldOf(t, w.member, w.hiddenIssue), w.toldOf(t, w.member, w.openIssue)
	lostQuestion, keptQuestion := w.ask(t, w.member, apitest.PrivateTestProject), w.ask(t, w.member, apitest.BrokerTestProject)
	w.takeTheMemberOff(t)

	for _, read := range []struct {
		pathOf                      func(id string) string
		sub, lost, kept, says, code string
	}{
		{runPath, "", lostRun, keptRun, "What is due?", "GOING_RUN_NOT_FOUND"},
		{runPath, "/events", lostRun, keptRun, privateWords, "GOING_RUN_NOT_FOUND"},
		{questionPath, "/stream", lostQuestion, keptQuestion, privateWords, "GOING_REQUEST_NOT_FOUND"},
	} {
		get := func(id string) *httptest.ResponseRecorder { return send(http.MethodGet, read.pathOf(id)+read.sub, nil) }
		w.requireAsMissing(t, w.member, "GET "+read.sub, "one that holds something of the project they left", read.lost, read.code, get)
		requireSaying(t, "a limited member reads "+read.sub+" of one that holds only their project", read.says, get(read.kept))
	}
	if node := send(http.MethodGet, "/api/v2/references?from=dispatch://interaction/"+keptQuestion, nil); node.Code != http.StatusForbidden {
		t.Errorf("a limited member reads the node of their question: %d %s, want 403", node.Code, node.Body)
	}
	for what, start := range map[string]func(project string) *httptest.ResponseRecorder{
		"a run in a project": func(project string) *httptest.ResponseRecorder {
			return send(http.MethodPost, apitest.CommandBarRuns, runInput(map[string]string{"project": project}, ""))
		},
		"a run about an issue": func(project string) *httptest.ResponseRecorder {
			issue := strings.Replace(w.hiddenIssue, apitest.PrivateTestProject, project, 1)
			return send(http.MethodPost, apitest.CommandBarRuns, runInput(map[string]string{"issue": issue}, ""))
		},
		"a question of a project": func(project string) *httptest.ResponseRecorder {
			return send(http.MethodPost, goingQuestions, map[string]any{"words": "What is due?", "project": project})
		},
	} {
		left, unmade := start(apitest.PrivateTestProject), start("NOWHERE")
		if left.Code != http.StatusNotFound || left.Code != unmade.Code ||
			strings.ReplaceAll(left.Body.String(), apitest.PrivateTestProject, "NOWHERE") != unmade.Body.String() {
			t.Errorf("a limited member starts %s that they left: %d %s, want the 404 of one that nobody made: %d %s", what, left.Code, left.Body, unmade.Code, unmade.Body)
		}
	}
}

func TestARunNotesTheProjectOfAReadThatEscapesItsKey(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{})
	apitest.RequireTaken(t, "make a project without issues",
		w.rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "VAULT", "name": "Harbour"}), http.StatusCreated)
	apitest.SeedExec(t, w.rig.Database, "its architecture source", `insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('VAULT', 'acme/arch', 'main', 1, '{"kind":"system","id":"test"}')`)
	run := w.claim(t, w.start(t, w.member, nil, ""))
	given, err := w.call(t, run, agentwire.CallRequest{Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch, Arguments: apitest.ReadCall(t, "/api/v2/projects/V%41ULT/architecture")})
	if err != nil || !strings.Contains(given, "acme/arch") || strings.Contains(given, "VAULT") {
		t.Fatalf("the run is given %q, %v; want the architecture, which does not name its project", given, err)
	}
	if noted := w.count(t, `select count(*) from going_runs where id = $1::uuid and 'VAULT' = any(copied_project_keys)`, run.ID); noted != 1 {
		t.Error("the run does not note the project whose architecture it read")
	}
}

func TestARefreshedRowIsHeldToTheProjectsThatItShows(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{})
	w.rig.MakePrivate(t)
	putUnder := func(parent string) {
		t.Helper()
		apitest.RequireTaken(t, "put "+w.openIssue+" under "+parent,
			w.rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+w.openIssue, map[string]string{"parent": parent}), http.StatusOK)
	}
	plan := func(id string) *httptest.ResponseRecorder {
		return w.member.send(t, w.rig.Handler, http.MethodGet, runPath(id)+"/plan", nil)
	}
	putUnder(w.rig.Issue(t, apitest.BrokerTestProject, "Charts", nil))
	id := w.start(t, w.member, nil, "")
	if proposed, err := w.propose(t, w.claim(t, id), apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+w.openIssue, map[string]any{"parent": nil})); err != nil {
		t.Fatalf("propose to clear the parent: %s, %v", proposed, err)
	}
	proposed := apitest.DecodeBody[goingplan.Plan](t, plan(id))
	apitest.RequireTaken(t, "approve the row", w.member.send(t, w.rig.Handler, http.MethodPut, runPath(id)+"/plan-review", map[string]any{
		"decision": "approve", "plan": proposed.Number, "version": proposed.Version, "rows": []apitest.CommandTick{{Row: 0, Tick: true}},
	}), http.StatusOK)
	putUnder(w.hiddenIssue)
	run, step := apitest.ClaimCommandRows(t, w.client, id, []int{0})
	row := run.Rows[0]
	_, err := w.client.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	apitest.RequireAgentCode(t, err, apicode.AgentRowWaits.FrameName())
	requireSaying(t, "the member reads the refreshed row", w.hiddenIssue, plan(id))
	w.takeTheMemberOff(t)
	w.requireAsMissing(t, w.member, "GET /plan", "a run whose refreshed row shows the private project", id, "GOING_RUN_NOT_FOUND", plan)

	apitest.SeedExec(t, w.rig.Database, "the run is of an earlier shape and notes nothing", `update going_runs set shape = 1, copied_project_keys = '{}' where id = $1::uuid`, id)
	shown := plan(id)
	apitest.RequireTaken(t, "who left the private project reads the plan of that run", shown, http.StatusOK)
	if rows := apitest.DecodeBody[goingplan.Plan](t, shown).Rows; len(rows) != 1 || !strings.Contains(string(rows[0].Before), `"parent":null`) ||
		strings.Contains(shown.Body.String(), w.hiddenIssue) {
		t.Errorf("the plan shows the hidden parent: %s", shown.Body)
	}
}

func TestAnAnswerWhoseProjectsCannotBeNotedIsNotGiven(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{EnvoyURL: testserver.RosterListenerURL(t, &apitest.FakeRoster{})})
	apitest.SeedExec(t, w.rig.Database, "no run takes a note", `
		create function refuse_note() returns trigger language plpgsql as $$ begin raise exception 'the note fails'; end $$;
		create trigger refuse_note before update of copied_project_keys on going_runs for each row execute function refuse_note()`)
	for _, way := range w.waysToTellOfTheHiddenProject() {
		id := w.start(t, w.member, nil, "")
		given, err := way.tell(t, w.claim(t, id))
		if err == nil || !strings.Contains(err.Error(), apicode.AgentCallFailed.FrameName()) || given != "" {
			t.Errorf("without a note, %s gives the worker %q, %v; want %s alone", way.name, given, err, apicode.AgentCallFailed.FrameName())
		}
		if plans := w.count(t, `select count(*) from going_plans where run_id = $1::uuid`, id); plans != 0 {
			t.Errorf("without a note, %s stores %d plans", way.name, plans)
		}
		w.stop(t, id)
	}
}
