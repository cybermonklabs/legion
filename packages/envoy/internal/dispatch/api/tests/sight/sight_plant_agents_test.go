//go:build testhooks

package sight_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	sightSeenUUIDSession = "01a0e090-4848-7473-acc5-0000000d15eb"
	sightOpenUUIDSession = "01a0e090-4848-7473-acc5-0000000d15ec"
	sightBothUUIDSession = "01a0e090-4848-7473-acc5-0000000d15f1"
	sightListUUIDSession = "01a0e090-4848-7473-acc5-0000000d15f2"
	sightBareUUIDSession = "01a0e090-4848-7473-acc5-0000000d15f3"
	sightAnswersInSeen   = "session-that-answers-in-SEEN"
	sightAnswersAlone    = "session-that-answers-alone-in-SEEN"
	sightAskedByOutsider = "session-that-the-outsider-asked"
	sightAskedSigns      = "session-that-the-outsider-asked-and-that-signs"
)

func (p sightPlanter) plantAgents() {
	p.t.Helper()
	p.f.HiddenAgent = sightAgentOf(p.t, p.tour, testserver.SightHiddenAgentSession, apitest.SightControl, apitest.SightHidden)
	p.f.SeenAgent = sightAgentOf(p.t, p.tour, testserver.SightSeenAgentSession, apitest.SightControl, apitest.SightSeen)
	p.tour.Listener.Mu.Lock()
	p.tour.Listener.Sessions = append(p.tour.Listener.Sessions, map[string]any{
		"session_id": testserver.SightHiddenAgentSession, "title": testserver.SightHiddenAgentTitle,
		"dir": testserver.SightHiddenAgentFolder, "machine_id": testserver.SightHiddenAgentMachine, "roles": []string{},
		"capabilities": []string{"aside", "btw", "steer"}, "state": "live", "last_seen": time.Now().UnixMilli(),
	})
	p.tour.Listener.Mu.Unlock()
	p.f.Plant("planted90sessiontitle", "the title of the session of the member's agent in HIDDEN", "the listener's session list")
	p.f.Plant("planted90sessionfolder", "the folder of the member's agent in HIDDEN", "the listener's session list")
	p.f.Plant("planted90sessionmachine", "the machine of the member's agent in HIDDEN", "the listener's session list")
	p.keep("session", testserver.SightHiddenAgentSession)
}

func (p sightPlanter) plantMembersAgents() {
	p.t.Helper()
	session := testserver.SightHiddenAgentSession
	issue := p.inHidden("planted90issue", "the hidden issue the member's agent works on", map[string]any{})
	if issue.Key != "" {
		p.plantAgentsWork(session, issue)
	}
	p.plantSearches()
	p.plantCommandBar(issue)
	for sandbox, session := range map[string]string{sightMovedSandbox: sightUUIDSession, sightLeftSandbox: sightBothUUIDSession} {
		p.exec("a move of a session that worked on HIDDEN", `insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
			values ($1, $2, 'box@project.iam.gserviceaccount.com', $3::uuid, clock_timestamp() + interval '1 hour')`, session, apitest.SightControl, sandbox)
	}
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
		"body": "To my agent." + p.f.Plant("planted90direct", "a direct message by the member to that agent", "comments, session "+session), "delivery": "btw",
	}), http.StatusCreated, "planted90direct")
	if sent {
		answer, _ := p.wrote("the agent's reply to it", p.signed(http.MethodPost, "/api/v1/messages/"+direct.ID+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1,
			"body": "From your agent." + p.f.Plant("planted90directreply", "that agent's reply", "comments, session "+session),
		}), http.StatusCreated, "planted90directreply")
		p.keep("message", direct.ID, answer.ID)
	}
	other, _ := p.wrote("the agent's message to another agent of HIDDEN", p.signed(http.MethodPost, "/api/v1/agents/"+p.f.HiddenSession+"/messages", map[string]any{
		"body": "From one agent to another." + p.f.Plant("planted90crossmessage", "a direct message by that agent to another agent of HIDDEN", "comments, session "+p.f.HiddenSession), "delivery": "btw",
	}), http.StatusCreated, "planted90crossmessage")
	p.keep("message", other.ID)

	handoff, _ := p.wrote("the agent's handoff", p.signed(http.MethodPost, on+"/handoffs/"+apitest.SightHandoffPhase, map[string]any{
		"actor": map[string]any{"kind": "session", "id": session},
		"body":  `{"plan":"A plan.` + p.f.Plant("planted90handoff", "a handoff by that agent", issue.Key) + `"}`,
	}), http.StatusCreated, "planted90handoff")
	p.keep("handoff", handoff.ID)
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

func (p sightPlanter) reply(id string) {
	for route, target := range map[string]string{
		"GET /api/v1/messages/{id}":             "/api/v1/messages/" + id,
		"GET /api/v1/messages/{id}/blocks":      "/api/v1/messages/" + id + "/blocks",
		"GET /api/v1/messages/{id}/history":     "/api/v1/messages/" + id + "/history",
		"GET /api/v2/messages/{id}":             "/api/v2/messages/" + id + "?include=blocks",
		"GET /api/v2/messages/{id}/corrections": "/api/v2/messages/" + id + "/corrections",
	} {
		p.f.WalkCalls[route] = append(p.f.WalkCalls[route], apitest.SightCall{Target: target, Sent: []string{id}})
	}
}

func (p sightPlanter) placed(session, project string) {
	p.t.Helper()
	p.exec("the place of "+session, `insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
	p.exec("the tie of "+session+" to the member", `insert into session_owners (session_id, login) values ($1, $2)`, session, apitest.SightControl)
}

func (p sightPlanter) plantAnsweredByBoth(visible string) {
	p.t.Helper()
	remarks := "/api/v1/issues/" + visible + "/comments"
	remark, _ := p.wrote("the outsider's comment on a visible issue", p.as(apitest.SightOutsider, http.MethodPost, remarks, map[string]any{"body": "Which way here?"}), http.StatusCreated)
	p.wrote("a hidden agent's reply there, which everybody sees", p.signed(http.MethodPost, remarks, map[string]any{"body": "Or this way.", "reply_to": remark.ID}), http.StatusCreated)
	direct := func(session string) string { return "/api/v1/agents/" + session + "/messages" }
	p.placed(sightAnswersInSeen, apitest.SightSeen)
	p.placed(sightAnswersAlone, apitest.SightSeen)
	type conversation struct {
		word        string
		visibleToo  bool
		asked, like sightSeeded
	}
	conversations := []*conversation{{word: "planted124second", visibleToo: true}, {word: "planted124only"}}
	for _, one := range conversations {
		for session, asked := range map[string]*sightSeeded{sightAnswersInSeen: &one.asked, sightAnswersAlone: &one.like} {
			*asked, _ = p.wrote("the outsider's message to a visible agent", p.as(apitest.SightOutsider, http.MethodPost, direct(session),
				map[string]any{"body": "Which way?", "delivery": "btw"}), http.StatusCreated)
			if one.visibleToo {
				p.wrote("the visible agent's answer", p.agent(http.MethodPost, "/api/v1/messages/"+asked.ID+"/reply",
					map[string]any{"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, "body": "That way."}), http.StatusCreated)
			}
		}
		p.silent.pairs = append(p.silent.pairs, [2]string{one.asked.ID, one.like.ID})
	}
	for _, one := range conversations {
		said, _ := p.wrote("a hidden agent's answer in that conversation", p.signed(http.MethodPost, direct(sightAnswersInSeen), map[string]any{
			"body":     "Or this way." + p.f.Plant(one.word, "what a hidden agent says in the outsider's conversation with a visible one", "comments, session "+sightAnswersInSeen),
			"delivery": "btw", "in_reply_to": one.asked.ID}), http.StatusCreated, one.word)
		p.keep("named", said.ID)
		p.reply(said.ID)
		if p.silent.since == "" {
			p.silent.since = said.CreatedAt
		}
	}
	const threads = "?kind=reply,agent&limit=200"
	p.silent.reads = map[string][]string{
		"GET /api/v1/me/replies": {"/api/v1/me/replies" + threads, "/api/v1/me/replies" + threads + "&state=inbox", "/api/v1/me/replies" + threads + "&state=unread"},
		"GET /api/v2/me/threads": {"/api/v2/me/threads" + threads, "/api/v2/me/threads" + threads + "&state=inbox", "/api/v2/me/threads" + threads + "&state=unread"},
		"GET /api/v2/me/inbox":   {"/api/v2/me/inbox"},
	}
	for _, list := range []string{"/api/v1/agents/{session_id}/messages", "/api/v2/agents/{session_id}/messages", "/api/v2/agents/{session_id}/comments"} {
		route, path := "GET "+list, strings.Replace(list, "{session_id}", sightAnswersInSeen, 1)
		p.call(route, path, nil)
		p.silent.reads[route] = []string{path}
	}
}

func (p sightPlanter) plantDaemon(visible string) {
	p.t.Helper()
	daemon := testserver.NewBrokerCaller(p.t)
	p.tour.BrokerSays("the-daemon-of-HIDDEN", testserver.LiveDaemonTokenOf(daemon.Jkt, apitest.SightHidden))
	p.wrote("a visible comment by the hidden project's daemon", p.f.ServeAgent(p.t, testserver.TourCaller{Token: "the-daemon-of-HIDDEN", Broker: daemon},
		http.MethodPost, "/api/v1/issues/"+visible+"/comments", map[string]any{"body": "The work ended."}, uuid.NewString()), http.StatusCreated)
}

func (p sightPlanter) plantAskedOfHidden() {
	p.t.Helper()
	p.placed(sightAskedByOutsider, apitest.SightHidden)
	p.keep("session", sightAskedByOutsider, sightAskedSigns)
	signs := sightAgentOf(p.t, p.tour, sightAskedSigns, apitest.SightControl, apitest.SightHidden)
	p.wroteResponse("the first call of the asked agent that signs", p.f.ServeAgent(p.t, signs, http.MethodGet, "/api/v1/whoami", nil, ""), http.StatusOK)
	title := "An agent that was asked." + p.f.Plant("planted125title", "the title of the session of a hidden agent that the outsider asked", "the listener's session list")
	p.f.Plant("planted125folder", "the folder of a hidden agent that the outsider asked", "the listener's session list")
	p.f.Plant("planted125machine", "the machine of a hidden agent that the outsider asked", "the listener's session list")
	p.tour.Listener.Mu.Lock()
	for _, session := range []string{sightAskedByOutsider, sightAskedSigns} {
		p.tour.Listener.Sessions = append(p.tour.Listener.Sessions, map[string]any{
			"session_id": session, "title": title, "dir": "/w/planted125folder", "machine_id": "planted125machine", "roles": []string{},
			"capabilities": []string{"aside", "btw", "steer"}, "state": "live", "last_seen": time.Now().UnixMilli(),
		})
	}
	p.tour.Listener.Mu.Unlock()
	failure := "It does not take it." + p.f.Plant("planted125error", "why a question of the outsider's side did not reach a hidden agent", "comment_deliveries and events, comment.delivery")
	asker := sightAgentOf(p.t, p.tour, "session-of-outsider-that-asks", apitest.SightOutsider, apitest.SightHidden)
	p.silent.asker = &asker
	p.silent.asked = map[string][]string{
		"GET /api/v1/me/replies": {
			"/api/v1/me/replies?kind=reply,agent&limit=200", "/api/v1/me/replies?kind=reply,agent&limit=200&state=inbox",
			"/api/v1/me/replies?kind=reply,agent&limit=200&state=unread",
		},
		"GET /api/v2/me/threads": {
			"/api/v2/me/threads?kind=reply,agent&limit=200", "/api/v2/me/threads?kind=reply,agent&limit=200&state=inbox",
			"/api/v2/me/threads?kind=reply,agent&limit=200&state=unread",
		},
		"GET /api/v2/me/inbox": {"/api/v2/me/inbox"}, "GET /api/v1/events/log": {"/api/v1/events/log"}, "GET /api/v2/events": {"/api/v2/events"},
	}
	question := map[string]any{"body": "What do you know?", "delivery": "btw"}
	for _, side := range []struct {
		who string
		ask func(path string) *httptest.ResponseRecorder
	}{
		{"person", func(path string) *httptest.ResponseRecorder {
			return p.as(apitest.SightOutsider, http.MethodPost, path, question)
		}},
		{"agent", func(path string) *httptest.ResponseRecorder {
			return p.f.ServeAgent(p.t, asker, http.MethodPost, path, question, uuid.NewString())
		}},
	} {
		for session, hidden := range map[string]func(path string, body map[string]any) *httptest.ResponseRecorder{
			sightAskedByOutsider: func(path string, body map[string]any) *httptest.ResponseRecorder {
				return p.agent(http.MethodPost, path, body)
			},
			sightAskedSigns: func(path string, body map[string]any) *httptest.ResponseRecorder {
				return p.f.ServeAgent(p.t, signs, http.MethodPost, path, body, uuid.NewString())
			},
		} {
			message, sent := p.wrote("a question of the outsider's side to a hidden agent", side.ask("/api/v1/agents/"+session+"/messages"), http.StatusCreated)
			if !sent {
				continue
			}
			word := "planted125" + side.who
			if session == sightAskedSigns {
				word += "signed"
			}
			said, _ := p.wrote("the hidden agent's answer to it", hidden("/api/v1/messages/"+message.ID+"/reply", map[string]any{
				"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1,
				"body": "This." + p.f.Plant(word, "what a hidden agent answers somebody of the outsider's side", "comments, session "+session),
			}), http.StatusCreated, word)
			p.keep("named", said.ID)
			p.reply(said.ID)
			p.exec("the event of a failed delivery of that question", `insert into events (project_key, issue_key, artifact_id, seq, type, actor, payload, notify)
				select project_key, issue_key, artifact_id, seq, 'comment.delivery', actor, jsonb_build_object('comment_id', $1::text, 'direct_session_id', $2::text, 'attempt', 1, 'delivery', 'btw',
					'session_id', $2::text, 'target', 'session:' || $2::text, 'title', $3::text, 'state', 'failed', 'error', $4::text), false
				from events where type = 'comment.created' and payload->>'id' = $1`, message.ID, session, title, failure)
			p.exec("the failure of that attempt", `update comment_deliveries set state = 'failed', error = $2 where comment_id = $1`, message.ID, failure)
			for _, version := range []string{"/api/v1", "/api/v2"} {
				route, path := "GET "+version+"/messages/{id}", version+"/messages/"+message.ID
				p.call(route, path, nil)
				if side.who == "agent" {
					p.silent.asked[route] = append(p.silent.asked[route], path)
				}
			}
		}
	}
	for _, session := range []string{sightAskedByOutsider, sightAskedSigns} {
		for _, list := range []string{"/api/v1/agents/{session_id}/messages", "/api/v2/agents/{session_id}/messages", "/api/v2/agents/{session_id}/comments"} {
			route, path := "GET "+list, strings.Replace(list, "{session_id}", session, 1)
			p.call(route, path, nil)
			p.silent.asked[route] = append(p.silent.asked[route], path)
		}
	}
}

func (p sightPlanter) plantRefusedSends(visible string) {
	p.t.Helper()
	target := "session:" + p.f.HiddenSession
	refusal := "session " + p.f.HiddenSession + " (An agent." + p.f.Plant("planted126title", "the title of a hidden agent, in the reason why a mention of it and a message to it on a visible issue failed",
		"comment_deliveries of "+visible) + ") does not advertise btw"
	message, sent := p.wrote("a message on a visible issue to the hidden agent", p.as(apitest.SightControl, http.MethodPost, "/api/v1/issues/"+visible+"/messages",
		map[string]any{"body": "Is it ready?", "target": target, "delivery": "btw"}), http.StatusCreated)
	comment, mentioned := p.wrote("a comment on a visible issue that mentions the hidden agent", p.as(apitest.SightControl, http.MethodPost, "/api/v1/issues/"+visible+"/comments",
		map[string]any{"body": "Is this ready?", "mentions": []map[string]any{{"target": target}}, "delivery": "btw"}), http.StatusCreated)
	testserver.AwaitBackgroundWrites(p.t, p.tour.Served)
	if sent {
		p.change("why that message failed, as an earlier release wrote it", `update comment_deliveries set state = 'failed', error = $2 where comment_id = $1`, message.ID, refusal)
		p.reply(message.ID)
	}
	if mentioned {
		p.change("why that mention failed, as an earlier release wrote it", `update comment_deliveries set state = 'failed', error = $2, resolve_error = $2 where comment_id = $1`, comment.ID, refusal)
		p.call("GET /api/v1/comments/{id}", "/api/v1/comments/"+comment.ID, nil)
		p.call("GET /api/v2/comments/{id}", "/api/v2/comments/"+comment.ID, nil)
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
		p.keep("run", run.ID)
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
		p.say("going_run_events", "run_id", run.ID, "planted92event", "a word that the command bar said in that run")
		for _, path := range []string{"", "/plan", "/events"} {
			p.call("GET /api/v2/going-runs/{id}"+path, "/api/v2/going-runs/"+run.ID+path, nil)
		}
	}
	request, asked := p.wrote("a question to the command bar", p.as(apitest.SightControl, http.MethodPost, "/api/v2/going-requests", map[string]any{
		"words": "What stands there?" + p.f.Plant("planted92request", "the words of the member's question to the command bar", "going_runs")}), http.StatusCreated, "planted92request")
	if asked {
		p.keep("run", request.ID)
		p.delivered()
		p.exec("a word of the answer", `with moved as (delete from graph_tuples where from_kind = 'interaction' and from_id = $1 and kind = 'frame' returning *)
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select from_kind, from_id, kind, to_kind, jsonb_set(to_id::jsonb, '{sequence}', to_jsonb((to_id::jsonb->>'sequence')::int + 1000))::text, at, who, source_event from moved
			union all select 'interaction', $1, 'frame', 'value', jsonb_build_object('sequence', 1, 'name', 'text', 'data', jsonb_build_object('text', $2::text))::text,
				now(), '{"kind":"system","id":"going"}', 0`, request.ID, p.f.Plant("planted92answer", "a word of the answer to that question", "graph_tuples"))
		p.call("GET /api/v2/going-requests/{id}/stream", "/api/v2/going-requests/"+request.ID+"/stream", nil)
		p.call("GET /api/v2/going-runs/{id}", "/api/v2/going-runs/"+request.ID, nil)
	}
}

func (p sightPlanter) say(table, column, run, word, what string) {
	p.t.Helper()
	var err error
	p.turn.apart(func() {
		ctx := context.Background()
		err = pgx.BeginFunc(ctx, p.tour.Database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `with moved as (delete from `+table+` where `+column+` = $1::uuid returning *)
				insert into `+table+` (`+column+`, sequence, name, data)
				select `+column+`, sequence + 1000, name, data from moved union all select $1::uuid, 1, 'text', jsonb_build_object('text', $2::text)`, run, "Hidden words "+word); err != nil {
				return err
			}
			return facts.Follow(ctx, tx)
		})
	})
	if err != nil {
		p.t.Errorf("seed a text of a run: %v", err)
		return
	}
	p.f.Plant(word, what, table)
}

func (p sightPlanter) plantVisibleHistory() {
	p.t.Helper()
	for _, session := range []struct {
		id, person, line string
		projects         []string
	}{
		{sightSeenUUIDSession, apitest.SightControl, "A visible line.", []string{apitest.SightSeen}},
		{sightOpenUUIDSession, apitest.SightOutsider, "A visible line.", []string{apitest.SightSeen}},
		{sightBothUUIDSession, apitest.SightControl, "A line of a session that once worked on the hidden project.", []string{apitest.SightHidden, apitest.SightSeen}},
		{sightListUUIDSession, apitest.SightControl, "A line of a session whose credential listed the hidden project.", nil},
		{sightBareUUIDSession, "", "A line of a session without a record.", nil},
	} {
		for _, project := range session.projects {
			p.exec("the place of a session with a history", `insert into session_projects (session_id, project_key) values ($1, $2)`, session.id, project)
		}
		if session.person != "" {
			if _, err := access.TieSession(p.t.Context(), p.f.Rig.Database.Pool, session.id, session.person, access.ProofHeld); err != nil {
				p.t.Errorf("seed %s as the proven person of session %s: %v", session.person, session.id, err)
			}
		}
		p.tour.AgentStream.SetHistory(session.id, "probe", agentstream.Frame(
			`{"v":1,"kind":"history","session_id":"`+session.id+`","frames":[{"v":1,"kind":"message","text":"`+session.line+`"}]}`))
	}
	p.exec("the credential that listed the hidden project", `insert into agent_sessions (id, target_project_keys) values ($1, array[$2::text])
		on conflict (id) do update set target_project_keys = agent_sessions.target_project_keys || excluded.target_project_keys`, sightListUUIDSession, apitest.SightHidden)
}

func (p sightPlanter) plantStreamHistory() {
	p.t.Helper()
	p.plantVisibleHistory()
	if !p.exec("a hidden session whose id is a uuid", `insert into session_projects (session_id, project_key) values ($1, $2)`, sightUUIDSession, apitest.SightHidden) {
		return
	}
	if _, err := access.TieSession(p.t.Context(), p.f.Rig.Database.Pool, sightUUIDSession, apitest.SightControl, access.ProofHeld); err != nil {
		p.t.Errorf("seed the member as the proven person of the hidden session: %v", err)
		return
	}
	p.f.Plant("planted54history", "a line of the open conversation of a hidden session with a uuid", "the agent stream's history page of "+sightUUIDSession)
	p.tour.AgentStream.SetHistory(sightUUIDSession, "probe", agentstream.Frame(
		`{"v":1,"kind":"history","session_id":"`+sightUUIDSession+`","frames":[{"v":1,"kind":"message","text":"Hidden words planted54history"}]}`))
	for _, version := range []string{"/api/v1", "/api/v2"} {
		name := "GET " + version + "/agents/{session_id}/stream/history"
		p.f.WalkCalls[name] = append(p.f.WalkCalls[name], apitest.SightCall{
			Target: version + "/agents/" + sightUUIDSession + "/stream/history?before=probe", Sent: []string{sightUUIDSession}, Held: sightUUIDSession})
	}
	p.keep("session", sightUUIDSession)
	p.keep("unmet", sightUUIDSession)
}

func (p sightPlanter) plantGuest() {
	p.t.Helper()
	const email = "planted55guest@example.com"
	testserver.SeedMember(p.t, p.tour.Database, p.f.Rig.Deps, email, "restricted", apitest.SightHidden)
	p.f.PlantOf("person", "planted55guest", "the address of a limited member whose one project is HIDDEN", "people")
	if p.exec("the guest's name", `update people set name = $2 where email = $1`, email, "Hidden words planted55name") {
		p.f.PlantOf("person", "planted55name", "the name of that member", "people")
	}
}

func (p sightPlanter) plantPod() {
	p.t.Helper()
	pods, held := api.ServerDepsForTest(p.tour.Served).PodView.(*apitest.FakePodReader)
	if !held {
		p.t.Errorf("seed the hidden agent's pod: the tour's pod view is %T, want the fake one", api.ServerDepsForTest(p.tour.Served).PodView)
		return
	}
	pods.BindingsField = map[string]podview.Binding{p.f.HiddenSession: {Pod: "planted57pod", Owner: "alice"}}
	p.f.Plant("planted57pod", "the name of the pod the hidden agent runs in", "the pod view")
	p.ask("/agents/pods", url.Values{"id": {p.f.HiddenSession}})
}

type sightHit struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Rank int    `json:"-"`
}

type sightPast struct {
	words  string
	search string
	hit    sightHit
	tokens []string
	bearer string
	run    string
}

func sightHitOf(response *httptest.ResponseRecorder, wanted func(sightHit) bool) (string, sightHit) {
	var answer struct {
		SearchID string     `json:"search_id"`
		Items    []sightHit `json:"items"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &answer)
	for at, hit := range answer.Items {
		if wanted(hit) {
			hit.Rank = at + 1
			return answer.SearchID, hit
		}
	}
	return answer.SearchID, sightHit{}
}

func (p sightPlanter) plantOwnPast(above sightSeeded) map[string]*sightPast {
	p.t.Helper()
	past := map[string]*sightPast{}
	search := func(times int) (words, path string) {
		words = strings.TrimSpace(strings.Repeat("planted100title ", times))
		return words, "/api/v2/search-results?" + url.Values{"q": {words}}.Encode()
	}
	times := map[string]int{"member": 1, "outsider": 2, sightNoListReader: 3, sightAgentReader: 4}
	hidden := func(hit sightHit) bool { return hit.Kind == "issue" && hit.ID == above.Key }
	for who, login := range map[string]string{"member": apitest.SightControl, "outsider": apitest.SightOutsider, sightNoListReader: apitest.SightControl} {
		words, path := search(times[who])
		own := &sightPast{words: words}
		past[who] = own
		if found, wrote := p.wroteResponse("a search of "+who+" that finds a hidden issue", p.as(login, http.MethodGet, path, nil), http.StatusOK); wrote {
			own.search, own.hit = sightHitOf(found, hidden)
		}
		for range 3 {
			token, _ := p.wrote("a token of "+who+" that lists HIDDEN", p.as(login, http.MethodPost, "/api/v1/me/agent-tokens",
				map[string]any{"name": "a token of " + who, "scopes": []string{model.ScopePerson}, "projects": []string{apitest.SightHidden}}), http.StatusCreated)
			own.tokens, own.bearer = append(own.tokens, token.ID), token.Token
		}
		own.run = p.plantOwnRun(who, login, own.bearer, above.Key)
	}
	words, path := search(times[sightAgentReader])
	own := &sightPast{words: words}
	past[sightAgentReader] = own
	if found, wrote := p.wroteResponse("a search of the agent that finds a hidden issue", p.f.ServeAgent(p.t, p.f.SeenAgent, http.MethodGet, path, nil, ""), http.StatusOK); wrote {
		own.search, own.hit = sightHitOf(found, hidden)
	}
	for who, own := range past {
		if own.search == "" || own.hit.ID == "" {
			p.t.Errorf("seed a search of %s that finds %s: search %q, hit %+v", who, above.Key, own.search, own.hit)
		}
	}
	return past
}

func (p sightPlanter) plantOwnRun(who, login, token, issue string) string {
	p.t.Helper()
	bearer := func(method, path string, body any) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		p.f.Rig.Handler.ServeHTTP(response, apitest.BrokerRequest(p.t, method, path, body, "Bearer "+token, ""))
		return response
	}
	run, started := p.wrote("a run of "+who+" about a hidden issue", bearer(http.MethodPost, "/api/v2/going-runs", map[string]any{"words": "Rename it, for " + who + ".",
		"context": map[string]any{"path": "/issues/" + issue, "project": apitest.SightHidden, "issue": issue}}), http.StatusCreated)
	if !started {
		return ""
	}
	p.f.OwnRuns = append(p.f.OwnRuns, run.ID)
	p.wrote("the end of that run", bearer(http.MethodPut, "/api/v2/going-runs/"+run.ID+"/state", map[string]any{"state": "stopped"}), http.StatusOK)
	word := "planted122" + strings.ReplaceAll(who, "-", "") + "row"
	change, err := json.Marshal(map[string]any{"tool": "dispatch_issue_update", "class": "field", "arguments": map[string]any{"issue": issue, "title": "Hidden words " + word}})
	if err != nil {
		p.t.Errorf("seed the plan of that run: %v", err)
		return run.ID
	}
	shown := `{"item":"` + issue + `","issue":"` + issue + `","fields":["title"],"before":{"title":"A HIDDEN issue."},"after":{"title":"Hidden words ` + word + `"}}`
	if p.exec("the plan of that run", `insert into going_plans (run_id, plan, step, state, summary, version, proposal) values ($1::uuid, 1, 1, 'waiting', 'A plan', 'v1', '{}')`, run.ID) &&
		p.exec("the row of that plan", `insert into going_plan_rows (run_id, plan, row, change, needs, state, shown) values ($1::uuid, 1, 0, $2::json, '{}', 'waiting', $3::json)`, run.ID, string(change), shown) {
		p.f.Plant(word, "the title that the plan of an earlier run of "+who+" proposes for a hidden issue", "going_plan_rows")
		plan := "/api/v2/going-runs/" + run.ID + "/plan"
		if read := bearer(http.MethodGet, plan, nil); !strings.Contains(read.Body.String(), word) {
			p.t.Errorf("seed the plan of an earlier run of %s: while HIDDEN is public it shows them no %s: %d %.300s", who, word, read.Code, read.Body.String())
		}
		if login == apitest.SightControl {
			p.keep("run", run.ID)
			p.call("GET /api/v2/going-runs/{id}/plan", plan, nil)
		}
	}
	return run.ID
}
