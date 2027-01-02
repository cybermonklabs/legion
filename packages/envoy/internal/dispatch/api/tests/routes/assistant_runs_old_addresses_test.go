//go:build testhooks

package routes_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	oldQuestions     = "/api/v2/going-requests"
	oldRuns          = "/api/v2/going-runs"
	assistantRuns    = "/api/v2/assistant-runs"
	assistantProject = "ASSIST"
)

type assistantCallers struct {
	*callerfixture.CallerWorld
	target  callerfixture.CallerTarget
	callers []callerfixture.CapturedCaller
}

// newAssistantCallers has each captured caller, and two that none of them is: a session with the scope person
// that is bound to one project, and a personal token that reads alone.
func newAssistantCallers(t *testing.T) assistantCallers {
	t.Helper()
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	apitest.RequireTaken(t, "create the project of the callers", apitest.DispatchRequest(t, world.Handler, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": assistantProject, "name": "The project of the callers"}, "alice"), http.StatusCreated)
	world.Privatize(t)
	w := assistantCallers{CallerWorld: world, target: callerfixture.CallerTarget{Project: assistantProject, Projects: []string{assistantProject}, Person: true}}
	w.callers = slices.DeleteFunc(slices.Clone(callerfixture.CapturedCallers()), func(kind callerfixture.CapturedCaller) bool { return kind.Only != nil })
	reads := apitest.MintPersonalToken(t, w.Handler, "alice", "reads", []string{model.ScopePerson, model.ScopeRead}).Token
	w.callers = append(w.callers,
		callerfixture.CapturedCaller{Id: "personal-read-only", Present: callerfixture.CallerPresentsBearer(
			func(*testing.T, *callerfixture.CallerWorld, callerfixture.CallerTarget) string { return reads })},
		callerfixture.CapturedCaller{Id: "session-tied-with-person", Present: callerfixture.CallerBrokered(
			func(_ *testing.T, w *callerfixture.CallerWorld, target callerfixture.CallerTarget) string {
				return w.SessionToken("ses_caller_tied001", model.ScopePerson, []string{target.Project})
			})})
	return w
}

type assistantReply struct {
	status            int
	code, whole, made string
}

func (reply assistantReply) short() string {
	return strings.TrimSpace(fmt.Sprint(reply.status, " ", reply.code))
}

func (w assistantCallers) ask(t *testing.T, kind callerfixture.CapturedCaller, send callerfixture.CallerSend) assistantReply {
	t.Helper()
	if send.Method != http.MethodGet {
		send.Header = http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}
	}
	request := kind.Present(t, w.CallerWorld, send, w.target)
	response := httptest.NewRecorder()
	w.Handler.ServeHTTP(response, request)
	reply := callerfixture.CallerReplyOf(t, send.Method+" "+send.Target, response.Code, response.Result().Header,
		bytes.NewReader(response.Body.Bytes()), request.Header.Get(contracts.IdempotencyKeyHeader))
	answer := assistantReply{status: response.Code, code: reply.Code, whole: callerReplyWithCaller(reply)}
	if response.Code == http.StatusCreated {
		answer.made = apitest.DecodeBody[struct{ ID string }](t, response).ID
	}
	return answer
}

// TestEachCallerAsksEndsAndReadsTheAssistantAsAtTheOldAddresses sends one request as each caller to the old address and
// to its successor. moved holds the answers of the old address that the successor gives in another form, to every caller
// or to the one that it names first.
func TestEachCallerAsksEndsAndReadsTheAssistantAsAtTheOldAddresses(t *testing.T) {
	t.Parallel()
	w := newAssistantCallers(t)
	type sends func(t *testing.T, kind callerfixture.CapturedCaller, final bool) (callerfixture.CallerSend, bool)
	caller := func(id string) callerfixture.CapturedCaller {
		return w.callers[slices.IndexFunc(w.callers, func(kind callerfixture.CapturedCaller) bool { return kind.Id == id })]
	}
	browser := caller("cookie")
	asker := map[string]callerfixture.CapturedCaller{oldQuestions: browser, oldRuns: caller("personal-person")}
	var started []string
	question := map[string]any{"words": "Which way does it go?"}
	creates := func(old, kind string, body map[string]any) sends {
		return func(_ *testing.T, _ callerfixture.CapturedCaller, final bool) (callerfixture.CallerSend, bool) {
			if !final {
				return callerfixture.CallerSend{Method: http.MethodPost, Target: old, Body: body}, true
			}
			asked := maps.Clone(body)
			asked["kind"] = kind
			return callerfixture.CallerSend{Method: http.MethodPost, Target: assistantRuns, Body: asked}, true
		}
	}
	// of sends a request about what is made at old, by the caller itself where own is set and by one asker for every caller otherwise.
	of := func(old string, own bool, was, is func(id string) callerfixture.CallerSend) sends {
		return func(t *testing.T, kind callerfixture.CapturedCaller, final bool) (callerfixture.CallerSend, bool) {
			by := asker[old]
			if own {
				by = kind
			}
			made := w.ask(t, by, callerfixture.CallerSend{Method: http.MethodPost, Target: old, Body: question}).made
			if old == oldRuns && made != "" {
				started = append(started, made)
			}
			if final {
				return is(made), made != ""
			}
			return was(made), made != ""
		}
	}
	withdrawal := func(own bool) sends {
		return of(oldQuestions, own, func(id string) callerfixture.CallerSend {
			return callerfixture.CallerSend{Method: http.MethodPut, Target: oldQuestions + "/" + id + "/cancellation", Body: map[string]string{"reason": "superseded"}}
		}, func(id string) callerfixture.CallerSend {
			return callerfixture.CallerSend{Method: http.MethodPatch, Target: assistantRuns + "/" + id, Body: map[string]string{"state": "withdrawn", "reason": "superseded"}}
		})
	}
	stop := func(own bool) sends {
		return of(oldRuns, own, func(id string) callerfixture.CallerSend {
			return callerfixture.CallerSend{Method: http.MethodPut, Target: oldRuns + "/" + id + "/state", Body: map[string]string{"state": "stopped"}}
		}, func(id string) callerfixture.CallerSend {
			return callerfixture.CallerSend{Method: http.MethodPatch, Target: assistantRuns + "/" + id, Body: map[string]string{"state": "stopped"}}
		})
	}
	read := func(own bool) sends {
		return of(oldRuns, own, func(id string) callerfixture.CallerSend {
			return callerfixture.CallerSend{Method: http.MethodGet, Target: oldRuns + "/" + id}
		}, func(id string) callerfixture.CallerSend {
			return callerfixture.CallerSend{Method: http.MethodGet, Target: assistantRuns + "/" + id}
		})
	}
	const noRun, noScope = "404 GOING_RUN_NOT_FOUND", "403 OAUTH_SCOPE_REQUIRED"
	for _, c := range []struct {
		name           string
		done           int
		send           sends
		moved          map[string]string
		taken, refused []string
	}{
		{name: "a question", done: http.StatusCreated, send: creates(oldQuestions, "question", question),
			taken: []string{"cookie", "session-own", "personal-noscope"}, refused: []string{"none", "read-only"}},
		{name: "a question of a project that some do not see", done: http.StatusCreated,
			send:  creates(oldQuestions, "question", map[string]any{"words": "What stands there?", "project": assistantProject}),
			taken: []string{"cookie"}, refused: []string{"none", "outsider"}},
		{name: "a run", done: http.StatusCreated, send: creates(oldRuns, "run", question),
			moved: map[string]string{"shared 403 RUN_NEEDS_PERSON_CREDENTIAL": "403 GOING_ASKER_NAMES_NOBODY"},
			taken: []string{"personal-person"}, refused: []string{"session-own", "personal-noscope", "session-tied-with-person"}},
		{name: "the withdrawal of an own question", done: http.StatusOK, send: withdrawal(true),
			taken: []string{"cookie", "session-own", "personal-noscope"}},
		{name: "the withdrawal of a question that a browser asked", done: http.StatusOK, send: withdrawal(false),
			moved: map[string]string{"404 GOING_REQUEST_NOT_FOUND": noRun},
			taken: []string{"cookie"}, refused: []string{"none", "session-own", "personal-person", "outsider"}},
		{name: "the stop of an own run", done: http.StatusOK, send: stop(true), taken: []string{"personal-person"}},
		{name: "the stop of a run that a personal token started", done: http.StatusOK, send: stop(false),
			moved: map[string]string{"service-only " + noScope: "403 SIGN_IN_REQUIRED", "service-only-login " + noScope: "409 LOGIN_CHANGED"},
			taken: []string{"cookie", "personal-person"}, refused: []string{"none", "personal-noscope", "session-tied-with-person", "outsider"}},
		{name: "a read of an own run", done: http.StatusOK, send: read(true), taken: []string{"personal-person"}},
		{name: "a read of a run that a personal token started", done: http.StatusOK, send: read(false), moved: map[string]string{noScope: noRun},
			taken: []string{"cookie", "personal-person"}, refused: []string{"none", "personal-noscope", "outsider"}},
	} {
		got := map[string]string{}
		for _, kind := range w.callers {
			old, sent := c.send(t, kind, false)
			if !sent {
				continue
			}
			final, _ := c.send(t, kind, true)
			was, is := w.ask(t, kind, old), w.ask(t, kind, final)
			got[kind.Id] = is.short()
			moved, moves := c.moved[kind.Id+" "+was.short()]
			if !moves {
				moved, moves = c.moved[was.short()]
			}
			switch {
			case moves:
				if is.short() != moved {
					t.Errorf("%s, as %s: the old address answered %s and the final one %s, want %s", c.name, kind.Id, was.whole, is.whole, moved)
				}
			case was.whole != is.whole:
				t.Errorf("%s, as %s:\n\tthe old address answered %s\n\tthe final one answered %s", c.name, kind.Id, was.whole, is.whole)
			}
			for _, id := range started {
				w.ask(t, browser, callerfixture.CallerSend{Method: http.MethodPut, Target: oldRuns + "/" + id + "/state", Body: map[string]string{"state": "stopped"}})
			}
			started = nil
		}
		for _, id := range c.taken {
			if got[id] != fmt.Sprint(c.done) {
				t.Errorf("%s, as %s: %q, want %d", c.name, id, got[id], c.done)
			}
		}
		for _, id := range c.refused {
			if !strings.HasPrefix(got[id], "4") {
				t.Errorf("%s, as %s: %q, want a refusal", c.name, id, got[id])
			}
		}
	}
}

// membersOf leaves out whom a write told, which the answer of a read does not have.
func membersOf(t *testing.T, what string, response *httptest.ResponseRecorder, status int) map[string]any {
	t.Helper()
	members := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, what, response, status))
	delete(members, "write_recipients")
	return members
}

// asTheOldRun is a run of the final address in the form of the old one.
func asTheOldRun(t *testing.T, answer map[string]any) map[string]any {
	t.Helper()
	run, held := answer["run"].(map[string]any)
	if !held || answer["question"] != nil || answer["kind"] != "run" {
		t.Fatalf("the answer of a run is %v", answer)
	}
	old := maps.Clone(run)
	for _, name := range []string{"id", "words", "created_at", "words_tree"} {
		if value, set := answer[name]; set {
			old[name] = value
		}
	}
	if old["plan"] == nil {
		delete(old, "plan")
	}
	return old
}

func requireSameMembers(t *testing.T, what string, is, was any) {
	t.Helper()
	if !reflect.DeepEqual(is, was) {
		t.Errorf("%s answers %s, want what the old address holds: %s", what, apitest.MustEncode(t, is), apitest.MustEncode(t, was))
	}
}

func TestAQuestionAtItsOwnAddressHoldsWhatTheOldOneDoes(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	asked := membersOf(t, "ask a question", apitest.DispatchRequest(t, handler, http.MethodPost, assistantRuns, map[string]any{"kind": "question", "words": " pelicans "}, "alice"), http.StatusCreated)
	id, _ := asked["id"].(string)
	question, _ := asked["question"].(map[string]any)
	if asked["kind"] != "question" || asked["run"] != nil || asked["words"] != "pelicans" || question == nil || question["withdrawn_at"] != nil || asked["words_tree"] != nil {
		t.Fatalf("a question answers %v", asked)
	}
	rig := testserver.GoingRoutesRig{Handler: handler, Server: served, Database: database}
	rig.AwaitTerminal(t, id)
	at := assistantRuns + "/" + id
	requireSameMembers(t, "a read of the question", membersOf(t, "read the question", apitest.DispatchRequest(t, handler, http.MethodGet, at, nil, "alice"), http.StatusOK), asked)

	for _, after := range []string{"", "1"} {
		stream := func(target string) string {
			request := apitest.Accepting(apitest.EventStream, apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice"))
			if after != "" {
				request.Header.Set("Last-Event-ID", after)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return apitest.WantStatus(t, "the stream "+target, response, http.StatusOK).Body.String()
		}
		if was, is := stream(oldQuestions+"/"+id+"/stream"), stream(at); is != was || (is == "") != (after != "") {
			t.Errorf("after frame %q the stream of the question is %q, want that of the old address: %q", after, is, was)
		}
	}
	var tag string
	for _, c := range []struct {
		accept  string
		streams bool
	}{{"*/*", false}, {"text/event-stream;q=0", false}, {"application/json, text/event-stream;q=0.5", true}, {"TEXT/Event-Stream; charset=utf-8", true}} {
		request, form := apitest.Accepting(c.accept, apitest.NewDispatchRequest(t, http.MethodGet, at, nil, "alice")), "application/json"
		if c.streams {
			form = apitest.EventStream
			request.Header.Set("If-None-Match", tag)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		held := response.Header().Get("ETag")
		if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), form) || (held == "") != c.streams {
			t.Errorf("a read that accepts %q answers %d %v, want the form %s, and a tag on JSON alone", c.accept, response.Code, response.Header(), form)
		}
		tag = cmp.Or(tag, held)
	}

	withdrawn := membersOf(t, "withdraw the question", apitest.DispatchRequest(t, handler, http.MethodPatch, at, map[string]string{"state": "withdrawn"}, "alice"), http.StatusOK)
	if part, _ := withdrawn["question"].(map[string]any); part == nil || part["withdrawn_at"] == nil {
		t.Errorf("a question that was withdrawn answers %v, want its time", withdrawn)
	}
	requireSameMembers(t, "a read of the withdrawn question", membersOf(t, "read it", apitest.DispatchRequest(t, handler, http.MethodGet, at, nil, "alice"), http.StatusOK), withdrawn)
}

func TestARunAtItsOwnAddressHoldsWhatTheOldOneDoes(t *testing.T) {
	t.Parallel()
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Tide table")
	path, client := w.Propose(t, "Rename the table", apitest.E4Rename(t, issue, "Tides of the north"))
	plan := w.ReadPlan(t, path)
	at := assistantRuns + "/" + plan.Run
	same := func(when string) map[string]any {
		t.Helper()
		is := asTheOldRun(t, membersOf(t, "read the run "+when, apitest.DispatchRequest(t, w.Alice, http.MethodGet, at, nil, ""), http.StatusOK))
		requireSameMembers(t, "a read of the run "+when, is, membersOf(t, "read it at the old address", apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, ""), http.StatusOK))
		return is
	}
	waiting := same("that waits for its review")
	requireSameMembers(t, "the plan of the run", waiting["plan"], membersOf(t, "read the plan", apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, ""), http.StatusOK))

	approval := map[string]any{"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []map[string]any{{"row": 0, "tick": true}}}
	token := apitest.MintPersonalToken(t, w.Alice, "", "of the person", []string{model.ScopePerson, model.ScopeApprove}).Token
	apitest.WantAccess(t, "a personal token approves the plan", apitest.AgentRequest(t, w.Handler, http.MethodPut, at+"/plan-review", approval, token), http.StatusForbidden, apicode.OAuthScopeRequired)
	if apitest.DispatchRequest(t, w.Bob, http.MethodPut, at+"/plan-review", approval, "").Code != http.StatusNotFound {
		t.Error("another person's review of the plan is not told that there is no such run")
	}
	requireSameMembers(t, "the run after the refused reviews", same("after the refused reviews"), waiting)

	reviewed := membersOf(t, "approve the plan", apitest.KeyedRequest(t, w.Alice, http.MethodPut, at+"/plan-review", approval, "", "review"), http.StatusOK)
	requireSameMembers(t, "the review", reviewed, membersOf(t, "read the approved plan", apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, ""), http.StatusOK))
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Tides of the north")
	if ended := same("that carried out its plan"); ended["undoable"] != true {
		t.Errorf("the run that changed an issue answers %v, want that it can be undone", ended)
	}
	if was, is := apitest.StreamRequest(t, w.Alice, path+"/events", ""), apitest.StreamRequest(t, w.Alice, at, ""); is.Code != http.StatusOK || is.Body.String() == "" || is.Body.String() != was.Body.String() {
		t.Errorf("the stream of the run answers %d %q, want that of the old address: %q", is.Code, is.Body, was.Body)
	}

	for body, code := range map[string]apicode.Code{`{}`: apicode.GoingPlanReviewInput, `{"rows":[0]}`: apicode.GoingPlanReviewInput, `[0]`: apicode.InvalidInput} {
		request := apitest.NewDispatchRequest(t, http.MethodPut, at+"/reversal", json.RawMessage(body), "")
		request.Header.Set(contracts.IdempotencyKeyHeader, "reversal")
		response := httptest.NewRecorder()
		w.Alice.ServeHTTP(response, request)
		apitest.WantAccess(t, "a reversal with the body "+body, response, http.StatusBadRequest, code)
	}
	undone := membersOf(t, "undo the run under the key of the refused reversal", apitest.KeyedRequest(t, w.Alice, http.MethodPut, at+"/reversal", nil, "", "reversal"), http.StatusOK)
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Tide table")
	again := httptest.NewRecorder()
	w.Alice.ServeHTTP(again, httptest.NewRequest(http.MethodPut, path+"/reversal", nil))
	requireSameMembers(t, "the reversal", undone, membersOf(t, "undo the run at the old address", again, http.StatusOK))
}

func TestARequestOfTheAssistantThatFitsTheOtherKindIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	made := func(body map[string]any) string {
		id, _ := membersOf(t, "ask", apitest.DispatchRequest(t, handler, http.MethodPost, assistantRuns, body, "alice"), http.StatusCreated)["id"].(string)
		return assistantRuns + "/" + id
	}
	question, run := made(map[string]any{"kind": "question", "words": "Why?"}), made(map[string]any{"kind": "run", "words": "Look."})
	before := countAssistantRows(t, database)
	for _, c := range []struct {
		name, method, target string
		body                 any
		status               int
		code                 apicode.Code
	}{
		{"a question stopped", http.MethodPatch, question, map[string]any{"state": "stopped"}, 404, apicode.GoingRunNotFound},
		{"a run withdrawn", http.MethodPatch, run, map[string]any{"state": "withdrawn"}, 404, apicode.GoingRunNotFound},
		{"a run stopped for a reason", http.MethodPatch, run, map[string]any{"state": "stopped", "reason": "stopped"}, 400, apicode.InvalidBody},
		{"a run put to work", http.MethodPatch, run, map[string]any{"state": "working"}, 400, apicode.InvalidInput},
		{"a change that names no state", http.MethodPatch, run, map[string]any{}, 400, apicode.InvalidInput},
		{"a change that names two states", http.MethodPatch, run, json.RawMessage(`{"state":"withdrawn","state":"stopped"}`), 400, apicode.InvalidInput},
		{"a question at a level", http.MethodPost, assistantRuns, map[string]any{"kind": "question", "words": "Why?", "level": "deep"}, 400, apicode.GoingInput},
		{"a question that goes on with a run", http.MethodPost, assistantRuns, map[string]any{"kind": "question", "words": "Why?", "continues": uuid.NewString()}, 400, apicode.GoingInput},
		{"a question that files an issue", http.MethodPost, assistantRuns, map[string]any{"kind": "question", "words": "Why?", "new_issue": true}, 400, apicode.GoingInput},
		{"a run of a project", http.MethodPost, assistantRuns, map[string]any{"kind": "run", "words": "Look.", "project": "ANY"}, 400, apicode.GoingInput},
		{"a run of another mode", http.MethodPost, assistantRuns, map[string]any{"kind": "run", "words": "Look.", "mode": "never"}, 400, apicode.InvalidInput},
		{"what is of no kind", http.MethodPost, assistantRuns, map[string]any{"words": "Look."}, 400, apicode.InvalidInput},
		{"words of space alone", http.MethodPost, assistantRuns, map[string]any{"kind": "run", "words": " "}, 400, apicode.GoingInput},
	} {
		apitest.WantAccess(t, c.name, apitest.DispatchRequest(t, handler, c.method, c.target, c.body, "alice"), c.status, c.code)
	}
	if after := countAssistantRows(t, database); after != before {
		t.Errorf("the refused requests left %d questions and runs, want %d", after, before)
	}
	if state := asTheOldRun(t, membersOf(t, "read the run", apitest.DispatchRequest(t, handler, http.MethodGet, run, nil, "alice"), http.StatusOK))["state"]; state == "stopped" {
		t.Error("a refused change stopped the run")
	}
}

func countAssistantRows(t *testing.T, database *store.Store) int64 {
	t.Helper()
	return apitest.CountRows(t, database, `select (select count(*) from going_requests) + (select count(*) from going_runs)`)
}

// TestAWriteOfTheAssistantIsMadeOnceUnderItsKey repeats each write under its key, and once more after the kept answer is
// lost: a repeat then says that the write was made, but for the reversal, which goes on and answers.
func TestAWriteOfTheAssistantIsMadeOnceUnderItsKey(t *testing.T) {
	t.Parallel()
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false)
	made := func(body map[string]any) string {
		id, _ := membersOf(t, "ask", apitest.DispatchRequest(t, w.Alice, http.MethodPost, assistantRuns, body, ""), http.StatusCreated)["id"].(string)
		return assistantRuns + "/" + id
	}
	question, run := map[string]any{"kind": "question", "words": "Why?"}, map[string]any{"kind": "run", "words": "Look."}
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Log of the dock")
	review := func(rows bool) (string, any) {
		path, client := w.Propose(t, "Rename the log", apitest.E4Rename(t, issue, "Log of the harbor"))
		plan := w.ReadPlan(t, path)
		at := assistantRuns + "/" + plan.Run
		if !rows {
			return at + "/plan-review", map[string]any{"decision": "reject", "plan": plan.Number, "version": plan.Version}
		}
		apitest.RequireCommandStatus(t, "approve the plan", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
		apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
		return at + "/reversal", nil
	}
	reviewed, rejection := review(false)
	reversed, _ := review(true)
	for _, write := range []struct {
		name, method, target string
		body                 any
		status, lost         int
	}{
		{"a question", http.MethodPost, assistantRuns, question, 201, 409},
		{"a run", http.MethodPost, assistantRuns, run, 201, 409},
		{"a withdrawal", http.MethodPatch, made(question), map[string]any{"state": "withdrawn"}, 200, 409},
		{"a stop", http.MethodPatch, made(run), map[string]any{"state": "stopped"}, 200, 409},
		{"a review", http.MethodPut, reviewed, rejection, 200, 409},
		{"a reversal", http.MethodPut, reversed, nil, 200, 200},
	} {
		key := strings.ReplaceAll(write.name, " ", "-")
		send := func() *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, w.Alice, write.method, write.target, write.body, "", key)
		}
		first := apitest.WantStatus(t, write.name, send(), write.status)
		rows := countAssistantRows(t, w.Db)
		again := apitest.WantStatus(t, write.name+" sent again", send(), write.status)
		if again.Header().Get(contracts.IdempotencyReplayedHeader) == "" || again.Body.String() != first.Body.String() {
			t.Errorf("%s sent again answers %v %s, want the first answer, replayed: %s", write.name, again.Header(), again.Body, first.Body)
		}
		apitest.LoseAnswer(t, w.Db, key)
		lost := send()
		if code := apitest.DecodeBody[struct{ Code string }](t, lost).Code; lost.Code != write.lost || (lost.Code == http.StatusConflict) != (code == contracts.IdempotencyKeyCommitted) {
			t.Errorf("%s whose first answer was lost, sent again: %d %s, want %d", write.name, lost.Code, lost.Body, write.lost)
		}
		if after := countAssistantRows(t, w.Db); after != rows {
			t.Errorf("%s sent three times under one key left %d questions and runs, want %d", write.name, after, rows)
		}
	}
}

type assistantSender struct {
	name string
	send func(t *testing.T, method, path string, body any, key string) *httptest.ResponseRecorder
}

func assistantPerson(rig *testserver.BrokerTokenRig) assistantSender {
	return assistantSender{"its person at the sign-in", func(t *testing.T, method, path string, body any, key string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedRequest(t, rig.Handler, method, path, body, apitest.BrokerTestPerson, key)
	}}
}

func assistantSession(t *testing.T, rig *testserver.BrokerTokenRig, name string) assistantSender {
	t.Helper()
	caller, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	says := apitest.PersonScopedTokenAnswer(caller.Jkt)
	says.Session = "ses-" + uuid.NewString()
	rig.Broker.Says(token, says)
	return assistantSender{name, func(t *testing.T, method, path string, body any, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := caller.Presenting(t, method, path, token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}}
}

func assistantToken(t *testing.T, rig *testserver.BrokerTokenRig) assistantSender {
	t.Helper()
	token := testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.BrokerTestPerson, model.ScopePerson)
	return assistantSender{"a personal token of the person", func(t *testing.T, method, path string, body any, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.NewDispatchRequest(t, method, path, body, "")
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}}
}

// TestARepeatOfTheAssistantGoesToWhomTheOldAddressGivesIt repeats the question of a session, and its withdrawal, as
// each caller that shares the keys of the session's person, where every project is public and where one is private.
// Both addresses give a repeat to the same callers, but for the withdrawal of a question whose project its person no
// longer sees: the old answer holds its time alone, and the final one the words, which then stay back.
func TestARepeatOfTheAssistantGoesToWhomTheOldAddressGivesIt(t *testing.T) {
	t.Parallel()
	const (
		words, seen, lost            = "Which way does the dock go?", "SEEN", "LOST"
		kept, notKept, noProjectSeen = "the first answer", "ANSWER_NOT_KEPT", "404 PROJECT_NOT_FOUND"
	)
	// The callers of each row are the session that asked, its person, another session of theirs and a token of theirs.
	type row struct {
		project                 string
		asked, withdrawn, final []string
	}
	everybody, writers := []string{kept, kept, kept, kept}, []string{kept, kept, notKept, notKept}
	nobody := []string{noProjectSeen, noProjectSeen, noProjectSeen, noProjectSeen}
	for world, rows := range map[string][]row{
		"every project is public": {{"", everybody, everybody, everybody}, {seen, everybody, everybody, everybody}},
		"a project is private": {{"", writers, writers, writers}, {seen, everybody, writers, writers},
			{lost, nobody, writers, []string{notKept, notKept, notKept, notKept}}},
	} {
		t.Run(world, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
			for _, login := range []string{apitest.BrokerTestPerson, "carol"} {
				testserver.SeedMember(t, rig.Database, rig.Deps, login, "full", "")
			}
			testserver.SeedProject(t, rig, seen, "Seen")
			testserver.SeedProject(t, rig, lost, "Lost")
			asker := assistantSession(t, rig, "the session that asked")
			callers := []assistantSender{asker, assistantPerson(rig), assistantSession(t, rig, "another session of the person"), assistantToken(t, rig)}
			type write struct {
				name, method, path string
				body               map[string]any
				status             int
				want               []string
				key, first         string
			}
			var writes []*write
			for _, of := range rows {
				question := map[string]any{"words": words}
				if of.project != "" {
					question["project"] = of.project
				}
				asked := maps.Clone(question)
				asked["kind"] = "question"
				name := "of the project " + cmp.Or(of.project, "that it does not name")
				for _, address := range []struct {
					name, path, method, withdrawal string
					body, withdraws                map[string]any
					want                           []string
				}{
					{"old", oldQuestions, http.MethodPut, "/cancellation", question, map[string]any{"reason": "superseded"}, of.withdrawn},
					{"final", assistantRuns, http.MethodPatch, "", asked, map[string]any{"state": "withdrawn", "reason": "superseded"}, of.final},
				} {
					ask := &write{"a question " + name + " at the " + address.name + " address", http.MethodPost, address.path, address.body, http.StatusCreated, of.asked, uuid.NewString(), ""}
					answer := asker.send(t, ask.method, ask.path, ask.body, ask.key)
					requireWritten(t, ask.name, answer, ask.status)
					ask.first = answer.Body.String()
					id, _ := membersOf(t, ask.name, answer, ask.status)["id"].(string)
					end := &write{"the withdrawal of " + ask.name, address.method, address.path + "/" + id + address.withdrawal, address.withdraws, http.StatusOK, address.want, uuid.NewString(), ""}
					answer = asker.send(t, end.method, end.path, end.body, end.key)
					requireWritten(t, end.name, answer, end.status)
					end.first = answer.Body.String()
					writes = append(writes, ask, end)
				}
			}
			start := func(by assistantSender, body map[string]any) string {
				id, _ := membersOf(t, by.name+" starts one of "+lost, by.send(t, http.MethodPost, assistantRuns, body, uuid.NewString()), http.StatusCreated)["id"].(string)
				return assistantRuns + "/" + id
			}
			standing := start(asker, map[string]any{"kind": "question", "words": words, "project": lost})
			run := start(callers[3], map[string]any{"kind": "run", "words": words, "context": map[string]any{"path": "/", "project": lost}})
			if world == "a project is private" {
				testserver.MakeProjectPrivateFor(t, rig.Database, rig.Deps, lost, "carol")
				for _, first := range []struct {
					by           assistantSender
					method, path string
					body         any
				}{
					{asker, http.MethodPatch, standing, map[string]any{"state": "withdrawn"}},
					{asker, http.MethodGet, standing, nil},
					{callers[3], http.MethodGet, run, nil},
					{callers[1], http.MethodGet, run, nil},
				} {
					answer := first.by.send(t, first.method, first.path, first.body, uuid.NewString())
					if code := apitest.DecodeBody[struct{ Code string }](t, answer).Code; answer.Code != http.StatusNotFound || code != apicode.GoingRunNotFound.Name() ||
						strings.Contains(answer.Body.String(), words) || strings.Contains(answer.Body.String(), lost) {
						t.Errorf("%s sends %s %s once the project is hidden: %d %s, want that there is none", first.by.name, first.method, first.path, answer.Code, answer.Body)
					}
				}
			}
			before := countAssistantRows(t, rig.Database)
			for _, w := range writes {
				for at, caller := range callers {
					again := caller.send(t, w.method, w.path, w.body, w.key)
					body, got := again.Body.String(), ""
					switch code := apitest.DecodeBody[struct{ Code string }](t, again).Code; {
					case again.Code == w.status && code == "" && apitest.Replayed(again) && body == w.first:
						got = kept
					case again.Code == w.status && code == notKept && apitest.Replayed(again):
						got = notKept
					default:
						got = fmt.Sprintf("%d %s", again.Code, code)
					}
					tells := strings.Contains(body, words)
					t.Logf("%s, sent again by %s: %s; its words are told: %t", w.name, caller.name, got, tells)
					if got != w.want[at] || got != kept && (tells || strings.Contains(body, lost)) {
						t.Errorf("%s, sent again by %s: %d %v %s, want %s", w.name, caller.name, again.Code, again.Header(), body, w.want[at])
					}
				}
			}
			for _, end := range []*write{writes[1], writes[3]} {
				gone := strings.Replace(end.path, strings.Split(strings.TrimPrefix(end.path, "/api/v2/"), "/")[1], uuid.NewString(), 1)
				key := uuid.NewString()
				refused := asker.send(t, end.method, gone, end.body, key)
				again := asker.send(t, end.method, gone, end.body, key)
				if refused.Code != http.StatusNotFound || again.Code != http.StatusNotFound || !apitest.Replayed(again) || again.Body.String() != refused.Body.String() {
					t.Errorf("a refused withdrawal at %s, sent again: %d %v %s, want the refusal that is kept: %d %s", gone, again.Code, again.Header(), again.Body, refused.Code, refused.Body)
				}
			}
			if after := countAssistantRows(t, rig.Database); after != before {
				t.Errorf("the repeats left %d questions and runs, want %d", after, before)
			}
		})
	}
}

// cacheFacts is what a browser's cache goes by in an answer. Accept is no part of it, since the final address alone has
// two forms.
func cacheFacts(response *httptest.ResponseRecorder) string {
	header, varies := response.Header(), map[string]bool{}
	for name := range strings.SplitSeq(strings.Join(header.Values("Vary"), ","), ",") {
		varies[http.CanonicalHeaderKey(strings.TrimSpace(name))] = true
	}
	delete(varies, "Accept")
	return fmt.Sprintf("Cache-Control %q, Expires %q, a tag %t, Vary %q",
		header.Values("Cache-Control"), header.Values("Expires"), header.Get("ETag") != "", slices.Sorted(maps.Keys(varies)))
}

// TestAReadOfTheAssistantKeepsTheRightToItsKind reads a question and a run, both of one personal token, and ids that
// are neither, as JSON and as a stream, where every project is public and where one is private. Who reads one at its old
// address reads it at the final one, and everybody else is told one thing of every id.
func TestAReadOfTheAssistantKeepsTheRightToItsKind(t *testing.T) {
	t.Parallel()
	const words = "Where does the pelican rest?"
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("a project is private=%t", private), func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules}, apitest.ServeDelegationForTest)
			for _, login := range []string{apitest.BrokerTestPerson, "bob", "carol"} {
				testserver.SeedMember(t, rig.Database, rig.Deps, login, "full", "")
			}
			testserver.SeedProject(t, rig, "SHUT", "Shut")
			if private {
				testserver.MakeProjectPrivateFor(t, rig.Database, rig.Deps, "SHUT", "carol")
			}
			bearer := func(scopes ...string) func(*http.Request) *http.Request {
				token := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, strings.Join(scopes, " and "), scopes).Token
				return func(request *http.Request) *http.Request {
					request.Header.Set("Authorization", "Bearer "+token)
					return request
				}
			}
			send := func(as func(*http.Request) *http.Request, method, target, accept string, body any) *httptest.ResponseRecorder {
				request := as(apitest.NewDispatchRequest(t, method, target, body, ""))
				if accept != "" {
					request = apitest.Accepting(accept, request)
				}
				return rig.Serve(request)
			}
			asker := bearer(model.ScopePerson)
			made := func(path string) string {
				id, _ := membersOf(t, "start at "+path, send(asker, http.MethodPost, path, "", map[string]any{"words": words}), http.StatusCreated)["id"].(string)
				return id
			}
			question, run := made(oldQuestions), made(oldRuns)
			testserver.GoingRoutesRig{Handler: rig.Handler, Server: rig.Served, Database: rig.Database}.AwaitTerminal(t, question)
			apitest.WantStatus(t, "stop the run", send(asker, http.MethodPut, oldRuns+"/"+run+"/state", "", map[string]any{"state": "stopped"}), http.StatusOK)

			delegate, delegated := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
			rig.Broker.SaysRaw(delegated, apitest.DelegationWireAnswer(t, delegate.Jkt, "ses-"+uuid.NewString()))
			signedIn := func(login string) func(string, string) *httptest.ResponseRecorder {
				return func(target, accept string) *httptest.ResponseRecorder {
					return rig.Serve(apitest.Accepting(accept, apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)))
				}
			}
			reads := func(as func(*http.Request) *http.Request) func(string, string) *httptest.ResponseRecorder {
				return func(target, accept string) *httptest.ResponseRecorder {
					return send(as, http.MethodGet, target, accept, nil)
				}
			}
			for _, caller := range []struct {
				name          string
				read          func(target, accept string) *httptest.ResponseRecorder
				question, run bool
			}{
				{name: "the token that asked", read: reads(asker), question: true, run: true},
				{name: "a read-only token of its person", read: reads(bearer(model.ScopePerson, model.ScopeRead)), run: true},
				{name: "a delegated session", read: func(target, accept string) *httptest.ResponseRecorder {
					return rig.Serve(apitest.Accepting(accept, delegate.Presenting(t, http.MethodGet, target, delegated, nil)))
				}},
				{name: "its person at the sign-in", read: signedIn(apitest.BrokerTestPerson), run: true},
				{name: "another person", read: signedIn("bob")},
			} {
				refusals := map[string]bool{}
				for _, of := range []struct {
					name, id, oldJSON, oldStream string
					given                        bool
				}{
					{"the question", question, "", oldQuestions + "/" + question + "/stream", caller.question},
					{"the run", run, oldRuns + "/" + run, oldRuns + "/" + run + "/events", caller.run && (!private || caller.name != "a read-only token of its person")},
					{"an id that nothing has", uuid.NewString(), "", "", false},
					{"what is no id", "pelican", "", "", false},
				} {
					for accept, old := range map[string]string{"application/json": of.oldJSON, apitest.EventStream: of.oldStream} {
						what := fmt.Sprintf("%s as %s, read by %s", of.name, accept, caller.name)
						is := caller.read(assistantRuns+"/"+of.id, accept)
						var refusal struct{ Code, Error string }
						if is.Code != http.StatusOK {
							refusal = apitest.DecodeBody[struct{ Code, Error string }](t, is)
							refusals[fmt.Sprint(is.Code, refusal)] = true
						}
						t.Logf("%s: %d %s; its words are told: %t", what, is.Code, refusal.Code, strings.Contains(is.Body.String(), words))
						if (is.Code == http.StatusOK) != of.given || !of.given && (is.Code != http.StatusNotFound || refusal.Code != apicode.GoingRunNotFound.Name()) {
							t.Errorf("%s: %d %s, want it given: %t", what, is.Code, is.Body, of.given)
						}
						if header := is.Header(); of.given && (!slices.Contains(strings.Split(strings.ReplaceAll(strings.Join(header.Values("Vary"), ","), " ", ""), ","), "Accept") || accept == apitest.EventStream && header.Get("Cache-Control") != "no-store") {
							t.Errorf("%s: a cache can give it to who asks for the other form: %v", what, header)
						}
						if old == "" {
							continue
						}
						was := caller.read(old, accept)
						if (was.Code == http.StatusOK) != of.given {
							t.Errorf("%s: the old address answers %d %s, want it given: %t", what, was.Code, was.Body, of.given)
						}
						if kept, before := cacheFacts(is), cacheFacts(was); of.given && kept != before {
							t.Errorf("%s: a cache goes by %s, want what it goes by at the old address: %s", what, kept, before)
						}
						if of.given && accept == apitest.EventStream && is.Body.String() != was.Body.String() {
							t.Errorf("%s: the stream is %q, want that of the old address: %q", what, is.Body, was.Body)
						}
					}
				}
				if len(refusals) > 1 {
					t.Errorf("%s is told one id from another: %v", caller.name, slices.Sorted(maps.Keys(refusals)))
				}
			}
		})
	}
}

// TestAReadThatEndsAQuestionStoresItsEnding reads two questions that hold no ending, one past its deadline and one that
// was made from a comment that is deleted. The stream of their asker stores the ending at either address. A read as
// JSON and a credential that only reads store nothing.
func TestAReadThatEndsAQuestionStoresItsEnding(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	asked, _ := membersOf(t, "ask a question", apitest.DispatchRequest(t, handler, http.MethodPost, oldQuestions, map[string]any{"words": "What of the tide?"}, "alice"), http.StatusCreated)["id"].(string)
	issue := apitest.CreateInteractionIssue(t, handler, "TIDE", "Where the tide turns", "The issue of the comment.")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "It turns at noon."}, "alice")
	apitest.DeleteThreadComment(t, handler, comment.ID, "alice")
	reads := apitest.MintPersonalToken(t, handler, "alice", "reads", []string{model.ScopePerson, model.ScopeRead}).Token
	endings := func(id string) int64 {
		return apitest.CountRows(t, database, `select count(*) from going_events where request_id = $1::uuid`, id)
	}
	for _, ending := range []struct {
		name, window, code string
		withdrawn          bool
	}{
		{"past its deadline", "-90 seconds", contracts.GoingErrorAnswerDidNotArrive, false},
		{"made from a deleted comment", "1 hour", contracts.GoingErrorAnswerWithdrawn, true},
	} {
		for _, final := range []bool{false, true} {
			name := fmt.Sprintf("a question %s, at the final address: %t", ending.name, final)
			var id string
			facts.Row(t, database.Pool, &id, `insert into going_requests (author, project, words, created_at, ends_at)
				select author, project, words, now() - interval '2 minutes', now() + $2::text::interval from going_requests where id = $1::uuid
				returning id::text`, asked, ending.window)
			if ending.withdrawn {
				facts.Exec(t, database.Pool, `insert into going_request_posts (request_id, comment_id) values ($1::uuid, $2::uuid)`, id, comment.ID)
			}
			target := oldQuestions + "/" + id + "/stream"
			if final {
				target = assistantRuns + "/" + id
				apitest.WantAccess(t, "a read-only token reads "+name, apitest.AgentRequest(t, handler, http.MethodGet, target, nil, reads), http.StatusNotFound, apicode.GoingRunNotFound)
				apitest.WantStatus(t, "read "+name+" as JSON", apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK)
			}
			if stored := endings(id); stored != 0 {
				t.Fatalf("%s holds %d parts before its stream is read, want none", name, stored)
			}
			stream := apitest.WantStatus(t, "the stream of "+name, apitest.StreamRequest(t, handler, target, "alice"), http.StatusOK).Body.String()
			if stored := endings(id); stored != 1 || !strings.Contains(stream, ending.code) {
				t.Errorf("the stream of %s says %q and leaves %d parts, want its ending %s stored", name, stream, stored, ending.code)
			}
		}
	}
}

// TestARunThatFilesAnIssueIsStoredAsAtTheOldAddress starts a run with each form of a body at both addresses.
func TestARunThatFilesAnIssueIsStoredAsAtTheOldAddress(t *testing.T) {
	t.Parallel()
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false)
	stored := func(target string, body map[string]any) string {
		t.Helper()
		id := membersOf(t, "start a run", apitest.DispatchRequest(t, w.Alice, http.MethodPost, target, body, ""), http.StatusCreated)["id"]
		var row string
		if err := w.Db.Pool.QueryRow(t.Context(), `select (to_jsonb(r) - array['id', 'conversation_id', 'created_at'])::text from going_runs r where id = $1::uuid`, id).Scan(&row); err != nil {
			t.Fatalf("read the run that %s stored: %v", target, err)
		}
		return row
	}
	files := stored(oldRuns, map[string]any{"words": "The tide table is wrong.", "kind": "new_issue"})
	if !strings.Contains(files, `"kind": "new_issue"`) {
		t.Fatalf("the old address stores %s, want the kind new_issue", files)
	}
	if final := stored(assistantRuns, map[string]any{"words": "The tide table is wrong.", "kind": "run", "new_issue": true}); final != files {
		t.Errorf("the final address stores %s, want what the old one does: %s", final, files)
	}
	plain := stored(oldRuns, map[string]any{"words": "Look."})
	if final := stored(assistantRuns, map[string]any{"words": "Look.", "kind": "run"}); final != plain {
		t.Errorf("without new_issue the final address stores %s, want what the old one does: %s", final, plain)
	}
}
