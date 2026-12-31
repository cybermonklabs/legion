//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const sightAgentReader = "agent"

func (p sightPlanter) signed(method, path string, body any) *httptest.ResponseRecorder {
	p.t.Helper()
	return p.f.ServeAgent(p.t, p.f.HiddenAgent, method, path, body, uuid.NewString())
}

func (p sightPlanter) plantMembersAgents() {
	p.t.Helper()
	for _, agent := range []struct {
		session, project string
		into             *testserver.TourCaller
	}{
		{testserver.SightHiddenAgentSession, apitest.SightHidden, &p.f.HiddenAgent},
		{testserver.SightSeenAgentSession, apitest.SightSeen, &p.f.SeenAgent},
	} {
		caller := testserver.NewBrokerCaller(p.t)
		answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
		answer.Person, answer.Session, answer.Projects = apitest.SightControl, agent.session, []string{agent.project}
		p.tour.BrokerSays(agent.session, answer)
		*agent.into = testserver.TourCaller{Token: agent.session, Broker: caller}
	}
	session := testserver.SightHiddenAgentSession
	p.tour.Listener.Mu.Lock()
	p.tour.Listener.Sessions = append(p.tour.Listener.Sessions, map[string]any{
		"session_id": session, "title": testserver.SightHiddenAgentTitle, "dir": "/w/hidden", "machine_id": "m3", "roles": []string{},
		"capabilities": []string{"aside", "btw", "steer"}, "state": "live", "last_seen": time.Now().UnixMilli(),
	})
	p.tour.Listener.Mu.Unlock()
	p.f.Plant("planted90sessiontitle", "the title of the session of the member's agent in HIDDEN", "the listener's session list")
	p.keep("session", session)

	issue := p.inHidden("planted90issue", "the hidden issue the member's agent works on", map[string]any{})
	if issue.Key != "" {
		p.plantAgentsWork(session, issue)
	}
	p.plantSearches()
	p.plantCommandBar(issue)
}

func (p sightPlanter) plantAgentsWork(session string, issue sightSeeded) {
	p.t.Helper()
	on := "/api/v1/issues/" + issue.Key
	comment, _ := p.wrote("the agent's comment", p.signed(http.MethodPost, on+"/comments", map[string]any{
		"body": "A remark." + p.f.Plant("planted90comment", "a comment by the member's agent in HIDDEN", issue.Key)}), http.StatusCreated, "planted90comment")
	message, _ := p.wrote("the agent's message", p.signed(http.MethodPost, on+"/messages", map[string]any{
		"body": "A note." + p.f.Plant("planted90message", "a message by the member's agent in HIDDEN", issue.Key)}), http.StatusCreated, "planted90message")
	ask, asked := p.wrote("the agent's question", p.signed(http.MethodPost, on+"/asks", map[string]any{
		"question": "Which way?" + p.f.Plant("planted90question", "a question by the member's agent in HIDDEN", issue.Key), "asked_of": apitest.SightControl}), http.StatusCreated, "planted90question")
	open, _ := p.wrote("the agent's open question", p.signed(http.MethodPost, on+"/asks", map[string]any{
		"question": "Which way next?" + p.f.Plant("planted90openquestion", "an open question by that agent", issue.Key), "asked_of": apitest.SightControl}), http.StatusCreated, "planted90openquestion")
	if asked {
		p.wrote("the member's answer", p.as(apitest.SightControl, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
			"text": "That way." + p.f.Plant("planted90answer", "the member's answer to that agent", issue.Key)}), http.StatusOK, "planted90answer")
	}
	if comment.ID != "" {
		reply, _ := p.wrote("the member's reply", p.as(apitest.SightControl, http.MethodPost, on+"/comments", map[string]any{
			"body": "Yes." + p.f.Plant("planted90reply", "the member's reply to that agent's comment", issue.Key), "reply_to": comment.ID}), http.StatusCreated, "planted90reply")
		p.keep("comment", comment.ID, reply.ID)
	}
	p.keep("ask", ask.ID, open.ID)
	p.keep("message", message.ID)

	direct, sent := p.wrote("the member's direct message to its agent", p.as(apitest.SightControl, http.MethodPost, "/api/v1/agents/"+session+"/messages", map[string]any{
		"body": "To my agent." + p.f.Plant("planted90direct", "a direct message by the member to that agent", "messages, session "+session), "delivery": "btw",
	}), http.StatusCreated, "planted90direct")
	if sent {
		answer, _ := p.wrote("the agent's reply to it", p.signed(http.MethodPost, "/api/v1/messages/"+direct.ID+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1,
			"body": "From your agent." + p.f.Plant("planted90directreply", "that agent's reply", "messages, session "+session),
		}), http.StatusCreated, "planted90directreply")
		p.keep("message", direct.ID, answer.ID)
	}

	handoff, _ := p.wrote("the agent's handoff", p.signed(http.MethodPost, on+"/handoffs/"+apitest.SightHandoffPhase, map[string]any{
		"actor": map[string]any{"kind": "session", "id": session},
		"body":  `{"plan":"A plan.` + p.f.Plant("planted90handoff", "a handoff by that agent", issue.Key) + `"}`,
	}), http.StatusCreated, "planted90handoff")
	p.callHandoff(issue.Key, handoff.ID)
	document, _ := p.wrote("the agent's document", p.signed(http.MethodPost, on+"/artifacts", map[string]any{
		"name": "planted90document.md", "content": "# Draft\n\nA draft." + p.f.Plant("planted90draft", "the text of a document by that agent", issue.Key) + "\n",
	}), http.StatusCreated, "planted90draft")
	p.f.Plant("planted90document", "the name of that document", issue.Key)
	p.keep("artifact", document.Artifact.ID)

	for path, word := range map[string]string{on + "/artifacts": "planted90upload", "/api/v1/agents/" + session + "/artifacts": "planted90sessionfile"} {
		p.f.Plant(word, "the name of a file that agent uploaded", path)
		response := httptest.NewRecorder()
		p.f.Rig.Handler.ServeHTTP(response, p.f.HiddenAgent.Broker.PresentingUpload(p.t, path, p.f.HiddenAgent.Token, word+".txt", "text/plain", []byte("A file.\n")))
		file, _ := p.wrote("the agent's upload to "+path, response, http.StatusCreated, word)
		p.keep("artifact", file.Artifact.ID)
	}
}

func (p sightPlanter) plantSearches() {
	p.t.Helper()
	p.f.Plant("planted91agentsearch", "the words of a search by the member's agent in HIDDEN", "search_records")
	p.wrote("a search by the agent", p.signed(http.MethodGet, "/api/v2/search-results?q=planted91agentsearch", nil), http.StatusOK, "planted91agentsearch")
	p.f.Plant("planted91personsearch", "the words of a search by the member at the browser", "search_records")
	p.wrote("a search by the member", p.as(apitest.SightControl, http.MethodGet, "/api/v2/search-results?q=planted91personsearch", nil), http.StatusOK, "planted91personsearch")
}

func (p sightPlanter) plantCommandBar(issue sightSeeded) {
	p.t.Helper()
	token := testserver.PersonalTokenOwnedBy(p.t, p.tour.Database, apitest.SightControl, model.ScopePerson)
	bearer := func(method, path string, body any) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		p.f.Rig.Handler.ServeHTTP(response, apitest.BrokerRequest(p.t, method, path, body, "Bearer "+token, ""))
		return response
	}
	run, started := p.wrote("a run of the command bar", bearer(http.MethodPost, "/api/v2/going-runs", map[string]any{
		"words": "Rename it." + p.f.Plant("planted92run", "the words of the member's run of the command bar", "going_runs")}), http.StatusCreated, "planted92run")
	if started {
		p.f.DriveValues["goingRun"] = run.ID
		p.wrote("the end of that run", bearer(http.MethodPut, "/api/v2/going-runs/"+run.ID+"/state", map[string]any{"state": "stopped"}), http.StatusOK)
		change, err := json.Marshal(map[string]any{"tool": "dispatch_issue_update", "class": "field",
			"arguments": map[string]any{"issue": issue.Key, "title": "Hidden words planted92planrow"}})
		if err != nil {
			p.t.Errorf("seed the run's plan: %v", err)
			return
		}
		shown := `{"item":"` + issue.Key + `","issue":"` + issue.Key + `","fields":["title"],"before":{"title":"A HIDDEN issue."},"after":{"title":"Hidden words planted92planrow"}}`
		if p.exec("the run's plan", `insert into going_plans (run_id, plan, step, state, summary, version, proposal)
				values ($1::uuid, 1, 1, 'waiting', 'Hidden words planted92plan', 'v1', '{}')`, run.ID) &&
			p.exec("the plan's row", `insert into going_plan_rows (run_id, plan, row, change, needs, state, shown)
				values ($1::uuid, 1, 0, $2::json, '{}', 'waiting', $3::json)`, run.ID, string(change), shown) {
			p.f.Plant("planted92plan", "the summary of that run's plan", "going_plans")
			p.f.Plant("planted92planrow", "the title that the plan proposes for a hidden issue", "going_plan_rows")
		}
		for _, path := range []string{"", "/plan", "/events"} {
			p.call("GET /api/v2/going-runs/{id}"+path, "/api/v2/going-runs/"+run.ID+path, nil)
		}
	}
	request, asked := p.wrote("a question to the command bar", p.as(apitest.SightControl, http.MethodPost, "/api/v2/going-requests", map[string]any{
		"words": "What stands there?" + p.f.Plant("planted92request", "the words of the member's question to the command bar", "going_runs")}), http.StatusCreated, "planted92request")
	if asked {
		testserver.AwaitBackgroundWrites(p.t, p.tour.Served)
		p.call("GET /api/v2/going-requests/{id}/stream", "/api/v2/going-requests/"+request.ID+"/stream", nil)
		p.call("GET /api/v2/going-runs/{id}", "/api/v2/going-runs/"+request.ID, nil)
	}
}

func sightEntry(visible []apitest.ProjectFixture, call apitest.SightCall, onVisible bool, body string) string {
	markers := []string{`SEEN-`, "Seen work", "A visible issue among hidden ones"}
	for _, of := range visible {
		for _, id := range []string{of.Issue, of.Document, of.Ask, of.Comment, of.Message, of.Result} {
			if id != "" && !slices.Contains(markers, id) {
				markers = append(markers, id)
			}
		}
	}
	if onVisible {
		markers = append(markers, "A passage.", "A project document.", "Which way for SEEN?", "A remark on SEEN.", "A note on SEEN.")
	}
	for _, leak := range apitest.SightLeaks(body, markers, call) {
		return leak.Marker + " at " + leak.Field
	}
	for _, leak := range apitest.SightLeaks(body, markers, apitest.SightCall{}) {
		last := leak.Field[strings.LastIndex(leak.Field, ".")+1:]
		if last == "key" || last == "id" {
			return leak.Marker + " at " + leak.Field + ", the row asked for"
		}
	}
	return ""
}

func walkSightAgent(t *testing.T, f *testserver.SightFixture, route core.ApiRouteForTest, visible []apitest.ProjectFixture, planted, markers []string,
	person *sightSightings, checkLeaks func(core.ApiRouteForTest, apitest.SightCall, string, *httptest.ResponseRecorder),
) {
	t.Helper()
	if _, bearer := f.WalkReadAs[route.Method+" "+route.Pattern]; bearer {
		return
	}
	var reader, member sightSightings
	entry, answered, last := "", 0, ""
	reads := func(caller testserver.TourCaller) func(apitest.SightCall) *httptest.ResponseRecorder {
		return func(call apitest.SightCall) *httptest.ResponseRecorder {
			return f.ServeAgent(t, caller, route.Method, call.Target, nil, "")
		}
	}
	asSeen, asHidden := reads(f.SeenAgent), reads(f.HiddenAgent)
	refusal := core.CallerRuleRefusalCodeForTest(route.Caller)
	asked, refused := map[string]bool{}, 0
	for at, of := range append([]apitest.ProjectFixture{f.Hidden}, visible...) {
		for _, call := range f.Calls(route, of) {
			if asked[call.Target] {
				continue
			}
			asked[call.Target] = true
			response := asSeen(call)
			if response.Code == http.StatusForbidden && apitest.AnswersCode(apitest.GateRefusalOf(response).Code, refusal) {
				if refused++; refused == len(asked) && refused >= 3 {
					fmt.Printf("NOT_FOR_AGENT %s %s | %d %.160s\n", route.Method, route.Pattern, response.Code, strings.TrimSpace(response.Body.String()))
					return
				}
			}
			checkLeaks(route, call, sightAgentReader, response)
			if response.Code == http.StatusOK {
				answered++
				if found := sightEntry(visible, call, at > 0, response.Body.String()); entry == "" && found != "" {
					entry = found + " in " + call.Target
				}
			} else {
				last = fmt.Sprintf("%s answers %d %.160s", call.Target, response.Code, strings.TrimSpace(strings.ReplaceAll(response.Body.String(), "\n", " ")))
			}
			if at == 0 {
				reader.hear(sightAgentReader, asSeen, f, route, call, response)
			}
			member.add(planted, markers, call, asHidden(call))
		}
	}
	if refused == len(asked) {
		fmt.Printf("NOT_FOR_AGENT %s %s | its caller rule refuses each of %d calls\n", route.Method, route.Pattern, refused)
		return
	}
	member.print("agent-of-HIDDEN ", route)
	private := slices.Sorted(maps.Keys(person.words))
	if len(private) == 0 {
		private = slices.Sorted(maps.Keys(person.ids))
	}
	switch name := route.Method + " " + route.Pattern; {
	case answered == 0:
		fmt.Printf("NO_ENTRY agent %s | none of %d calls answers 200: %s\n", name, len(asked), last)
	case entry == "":
		fmt.Printf("NO_ENTRY agent %s | %d of %d calls answer 200, none with an entry of SEEN\n", name, answered, len(asked))
	case len(private) == 0:
		fmt.Printf("NO_PRIVATE agent %s | it gets %s, but the member gets nothing of HIDDEN here either\n", name, entry)
	default:
		fmt.Printf("COUNTS agent %s | it gets %s | the member gets %s\n", name, entry, private[0])
	}
}

func repeatSightWrites(t *testing.T, f *testserver.SightFixture, routes map[string]core.ApiRouteForTest, hub apitest.ProjectFixture, markers []string) {
	t.Helper()
	hidden := f.Hidden.Issue
	if issues := f.PlantedIDs["issue"]; len(issues) > 0 {
		hidden = issues[0]
	}
	near := map[string]any{"project": apitest.SightSeen, "title": "Astrolabe calibration drifts after a reseat", "spec": apitest.DuplicateSpecAstrolabe}
	for _, write := range []struct {
		pattern, path string
		body          map[string]any
	}{
		{"/api/v1/issues/{key}/comments", "/api/v1/issues/" + hub.Issue + "/comments", map[string]any{"body": "It rests on dispatch://" + hidden + "."}},
		{"/api/v2/issues/{key}/comments", "/api/v2/issues/" + hub.Issue + "/comments", map[string]any{"body": "It also rests on dispatch://" + hidden + "."}},
		{"/api/v1/issues/{key}/asks", "/api/v1/issues/" + hub.Issue + "/asks", map[string]any{"question": "Does the astrolabe's calibration drift after a reseat?"}},
		{"/api/v1/issues", "/api/v1/issues", near},
		{"/api/v2/issues", "/api/v2/issues", map[string]any{"project": apitest.SightSeen, "title": near["title"].(string) + " again", "spec": near["spec"], "force": true}},
		{"/api/v1/issues/{key}/comments", "/api/v1/issues/" + hidden + "/comments", map[string]any{"body": "A word on the hidden issue itself."}},
		{"/api/v1/issues/{key}/asks", "/api/v1/issues/" + hidden + "/asks", map[string]any{"question": "A question on the hidden issue itself?"}},
	} {
		key := uuid.NewString()
		call := apitest.SightCall{Target: write.path + " (a repeat under the key of the agent of HIDDEN)", Sent: []string{hub.Issue}}
		for _, value := range write.body {
			if text, worded := value.(string); worded {
				call.Sent = append(call.Sent, text)
			}
		}
		at := "SEEN"
		if strings.Contains(write.path, hidden) {
			at = "HIDDEN"
			call.Sent = append(call.Sent, hidden)
		}
		first := f.ServeAgent(t, f.HiddenAgent, http.MethodPost, write.path, write.body, key)
		second := f.ServeAgent(t, f.SeenAgent, http.MethodPost, write.path, write.body, key)
		f.NoteWrite(routes["POST "+write.pattern], sightAgentReader, at, second.Code)
		told := apitest.HeldMarkers(markers, call, first.Body.String())
		slices.Sort(told)
		fmt.Printf("REPEAT POST %s | the agent of HIDDEN: %d, holding %q | the reader with the same key: %d %.240s\n", write.path, first.Code, strings.Join(told, " "),
			second.Code, strings.TrimSpace(strings.ReplaceAll(second.Body.String(), "\n", " ")))
		leaks := apitest.SightLeaks(second.Body.String(), markers, call)
		for _, leak := range leaks {
			fmt.Printf("FIND %s POST %s | %s | %s | %s\n", sightAgentReader, write.pattern, call.Target, leak.Field, leak.Marker)
			t.Errorf("a repeat of POST %s by the reader answers %q of HIDDEN in %s: %d %.600s", write.path, leak.Marker, leak.Field, second.Code, second.Body.String())
		}
	}
}
