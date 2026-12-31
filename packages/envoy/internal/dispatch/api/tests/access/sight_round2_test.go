//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type sightPlanter struct {
	t    *testing.T
	tour *testserver.RouteTour
	f    *testserver.SightFixture
}

func (p sightPlanter) as(login, method, path string, body any) *httptest.ResponseRecorder {
	p.t.Helper()
	return apitest.DispatchRequest(p.t, p.tour.Handler, method, path, body, login)
}

func (p sightPlanter) agent(method, path string, body map[string]any) *httptest.ResponseRecorder {
	p.t.Helper()
	if _, named := body["actor"]; !named {
		body["actor"] = map[string]any{"kind": "session", "id": p.f.HiddenSession}
	}
	return apitest.BearerRequest(p.t, p.tour.Handler, method, path, body)
}

type sightSeeded struct {
	ID       string `json:"id"`
	Key      string `json:"key"`
	Document string `json:"primary_artifact_id"`
	Address  string `json:"address"`
	Artifact struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
	} `json:"artifact"`
	Recipients []struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	} `json:"recipients"`
}

func (p sightPlanter) wrote(what string, response *httptest.ResponseRecorder, status int, words ...string) (sightSeeded, bool) {
	p.t.Helper()
	var seeded sightSeeded
	if response.Code != status {
		p.t.Errorf("seed %s: %d %.600s, want %d", what, response.Code, response.Body.String(), status)
		p.f.Unplant(words...)
		return seeded, false
	}
	if status == http.StatusNoContent {
		return seeded, true
	}
	if err := json.Unmarshal(response.Body.Bytes(), &seeded); err != nil {
		p.t.Errorf("seed %s: decode %.600s: %v", what, response.Body.String(), err)
		return seeded, false
	}
	return seeded, true
}

func (p sightPlanter) exec(what, query string, args ...any) bool {
	p.t.Helper()
	if _, err := p.tour.Database.Pool.Exec(context.Background(), query, args...); err != nil {
		p.t.Errorf("seed %s: %v", what, err)
		return false
	}
	return true
}

func (p sightPlanter) keep(kind string, ids ...string) {
	for _, id := range ids {
		if id != "" {
			p.f.PlantedIDs[kind] = append(p.f.PlantedIDs[kind], id)
		}
	}
}

func (p sightPlanter) issue(what string, words []string, body map[string]any) sightSeeded {
	p.t.Helper()
	body["force"] = true
	issue, _ := p.wrote(what, p.as("alice", http.MethodPost, "/api/v1/issues", body), http.StatusCreated, words...)
	if body["project"] == apitest.SightHidden {
		p.keep("issue", issue.Key)
	}
	return issue
}

func (p sightPlanter) inHidden(word, what string, body map[string]any) sightSeeded {
	p.t.Helper()
	body["project"] = apitest.SightHidden
	body["title"] = "A HIDDEN issue." + p.f.Plant(word, "the title of "+what, "an issue of HIDDEN")
	return p.issue(what, []string{word}, body)
}

func plantSightRound2(t *testing.T, tour *testserver.RouteTour, f *testserver.SightFixture) (hub apitest.ProjectFixture, routed sightRouted) {
	t.Helper()
	nameSightRecipients(tour, f)
	p := sightPlanter{t: t, tour: tour, f: f}
	p.plantConversation()
	p.plantHandoff()
	p.plantNearCopy()
	p.plantPriority()
	p.plantDefinitions()
	p.plantPast(apitest.SightOutsider, "outsider", 40)
	p.plantPast(apitest.SightControl, "control", 60)
	hub = p.plantTouching()
	p.plantRound3(hub)
	p.plantMembersAgents()
	acted, undone := p.plantPublicActs()
	routed = p.plantRouted()
	p.askByMeaning()
	p.plantBoard()
	f.SeenMore = []apitest.ProjectFixture{acted, undone, p.plantCI()}
	if routed.visible.Key != "" {
		moved := f.Seen
		moved.Issue, moved.Document = routed.visible.Key, routed.visible.Document
		f.SeenMore = append(f.SeenMore, moved)
	}
	testserver.AwaitBackgroundWrites(t, tour.Served)
	return hub, routed
}

func (p sightPlanter) plantConversation() {
	p.t.Helper()
	session := p.f.HiddenSession
	p.tour.Listener.Mu.Lock()
	p.tour.Listener.Sessions = append(p.tour.Listener.Sessions, map[string]any{
		"session_id": session, "title": testserver.SightHiddenSessionTitle, "dir": "/w/hidden", "machine_id": "m2", "roles": []string{},
		"capabilities": []string{"aside", "btw", "steer"}, "state": "live", "last_seen": time.Now().UnixMilli(),
	})
	p.tour.Listener.Mu.Unlock()
	p.f.Plant("planted05sessiontitle", "the title of the hidden agent's session", "the listener's session list (route_roster)")

	message, sent := p.wrote("alice's message to the hidden agent", p.as("alice", http.MethodPost, "/api/v1/agents/"+session+"/messages", map[string]any{
		"body": "To the agent." + p.f.Plant("planted01message", "a direct message by alice to the hidden agent", "messages, session "+session), "delivery": "btw",
	}), http.StatusCreated, "planted01message")
	if sent {
		p.keep("message", message.ID)
		reply, _ := p.wrote("the hidden agent's reply", p.agent(http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
			"attempt": 1, "body": "From the agent." + p.f.Plant("planted01reply", "the hidden agent's reply to it", "messages, session "+session),
		}), http.StatusCreated, "planted01reply")
		p.keep("message", reply.ID)
	}
	broadcast, sent := p.wrote("a broadcast to the hidden agent", p.as("alice", http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body": "To every agent." + p.f.Plant("planted02broadcast", "a broadcast by alice whose one recipient is the hidden agent", "broadcasts"), "delivery": "btw", "session_ids": []string{session},
	}), http.StatusCreated, "planted02broadcast")
	if sent {
		p.f.DriveValues["broadcast"] = broadcast.ID
		testserver.AwaitBackgroundWrites(p.t, p.tour.Served)
		if len(broadcast.Recipients) != 1 {
			p.t.Errorf("seed a broadcast to the hidden agent: %d recipients, want one", len(broadcast.Recipients))
		} else {
			p.keep("message", broadcast.Recipients[0].Message.ID)
			p.wrote("the hidden agent's reply to the broadcast", p.agent(http.MethodPost, "/api/v1/messages/"+broadcast.Recipients[0].Message.ID+"/reply", map[string]any{
				"attempt": 1, "body": "To the broadcast." + p.f.Plant("planted02broadcastreply", "the hidden agent's reply to the broadcast", "messages, session "+session),
			}), http.StatusCreated, "planted02broadcastreply")
		}
	}

	p.f.Plant("planted04upload", "the name of an uploaded file of the hidden agent's conversation", "artifacts, session "+session)
	file, sent := p.wrote("a file of the hidden agent's conversation", apitest.MultipartRequest(p.t, p.tour.Handler, "/api/v1/agents/"+session+"/artifacts",
		map[string]string{"name": "planted04upload.txt"}, "planted04upload.txt", "text/plain",
		[]byte("A file."+p.f.Plant("planted04filetext", "the text of that uploaded file", "artifacts, session "+session)+"\n"), "alice"),
		http.StatusCreated, "planted04upload", "planted04filetext")
	if sent {
		p.f.DriveValues["fileSlug"] = file.Artifact.Slug
		p.keep("artifact", file.Artifact.ID)
	}

	p.f.Plant("planted05history", "a line of the hidden agent's live conversation", "the agent stream's history page")
	p.tour.AgentStream.SetHistory(session, "probe", agentstream.Frame(
		`{"v":1,"kind":"history","session_id":"`+session+`","frames":[{"v":1,"kind":"message","text":"Hidden words planted05history"}]}`))
}

func (p sightPlanter) plantHandoff() {
	p.t.Helper()
	handoff, wrote := p.wrote("the hidden agent's handoff", p.agent(http.MethodPost, "/api/v1/issues/"+p.f.Hidden.Issue+"/handoffs/"+apitest.SightHandoffPhase, map[string]any{
		"body": `{"plan":"The plan.` + p.f.Plant("planted03handoff", "the body of a handoff by the hidden agent", p.f.Hidden.Issue+", phase plan") + `"}`,
	}), http.StatusCreated, "planted03handoff")
	if wrote {
		p.f.HiddenHandoff = handoff.ID
	}
}

func (p sightPlanter) plantNearCopy() {
	p.t.Helper()
	title := "Astrolabe calibration drifts after a reseat in HIDDEN" +
		p.f.Plant("planted06neartitle", "the title of a refused near copy, and the first title of the issue it repeats", "near_copy_checks")
	spec := apitest.DuplicateSpecAstrolabe +
		p.f.Plant("planted06nearspec", "the spec of a refused near copy, and of the issue it repeats", "near_copy_checks")
	words := []string{"planted06neartitle", "planted06nearspec"}
	original := p.issue("the issue a near copy repeats", words, map[string]any{"project": apitest.SightHidden, "title": title, "spec": spec})
	if original.Key == "" {
		return
	}
	testserver.AwaitSettled(p.t, p.tour.Database, original.Document)
	refused := p.as("alice", http.MethodPost, "/api/v1/issues", map[string]any{"project": apitest.SightHidden, "title": title, "spec": spec})
	if _, wrote := p.wrote("a refused near copy", refused, http.StatusConflict, words...); !wrote {
		return
	}
	p.wrote("a new title of the issue a near copy repeats", p.as("alice", http.MethodPatch, "/api/v1/issues/"+original.Key, map[string]any{
		"title": "The astrolabe of HIDDEN." + p.f.Plant("planted06original", "the present title of the issue that a refused near copy repeats", "an issue of HIDDEN"),
	}), http.StatusOK, "planted06original")
	id := p.f.Lookup(`select id::text from near_copy_checks where title like '%' || $1 || '%' order by created_at desc limit 1`, "planted06neartitle")
	if id == "x" {
		p.t.Errorf("seed a refused near copy: near_copy_checks holds no row of it")
		return
	}
	p.f.DriveValues["nearCopy"] = id
}

func (p sightPlanter) plantPriority() {
	p.t.Helper()
	const id = "a-visible-priority"
	if _, wrote := p.wrote("a priority", p.as("alice", http.MethodPost, "/api/v1/priorities", map[string]any{"id": id, "title": "A priority every member may read"}), http.StatusCreated); !wrote {
		return
	}
	p.f.DriveValues["priority"] = id
	advancing := p.inHidden("planted07advancing", "an open issue in progress that advances the priority", map[string]any{"advances": []string{id}})
	parked := p.inHidden("planted07parked", "an issue in the backlog that names the priority itself (the fault of parked work)", map[string]any{"advances": []string{id}})
	unplaced := p.inHidden("planted07unplaced", "an issue in progress that advances no priority (the fault of unplaced work)", map[string]any{})
	for key, status := range map[string]string{advancing.Key: "in_progress", parked.Key: "backlog", unplaced.Key: "in_progress"} {
		if key != "" {
			p.wrote("the status of "+key, p.as("alice", http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}), http.StatusOK)
		}
	}
	p.wrote("the priority's reference to a hidden issue", p.as("alice", http.MethodPatch, "/api/v1/priorities/"+id,
		map[string]any{"description": "See dispatch://" + advancing.Key + "."}), http.StatusOK)
}

func (p sightPlanter) plantDefinitions() {
	p.t.Helper()
	for login, word := range map[string]string{apitest.SightOutsider: "planted46outsiderword", apitest.SightControl: "planted66controlword"} {
		p.f.Plant(word, "a word "+login+" asked the meaning of in a hidden question", "definitions and word_questions of HIDDEN")
		var definition string
		if err := p.tour.Database.Pool.QueryRow(context.Background(), `
			insert into definitions (id, person, ask_id, project, words, inputs, definitions, calls)
			values (gen_random_uuid(), $1, $2::uuid, $3, $4, '{text}', '[]', '[]') returning id::text`,
			login, p.f.Hidden.Ask, apitest.SightHidden, []string{word}).Scan(&definition); err != nil {
			p.t.Errorf("seed %s's definition: %v", login, err)
			p.f.Unplant(word)
			continue
		}
		if err := p.tour.Database.RecordDefineUse(context.Background(), p.tour.Database.Pool, store.DefineUse{
			DefinitionID: definition, Person: login, Project: apitest.SightHidden, Words: []string{word}, Answers: "ask:" + p.f.Hidden.Ask,
		}); err != nil {
			p.t.Errorf("seed %s's Define use: %v", login, err)
		}
		if login == apitest.SightControl {
			p.f.DriveValues["definition"] = definition
		}
		for _, version := range []string{"v1", "v2"} {
			p.f.WalkCalls["GET /api/"+version+"/words"] = append(p.f.WalkCalls["GET /api/"+version+"/words"],
				apitest.SightCall{Target: "/api/" + version + "/words?reader=" + login, Sent: []string{login}})
		}
	}
}

func (p sightPlanter) plantPast(login, who string, base int) {
	p.t.Helper()
	word := func(place int, short, what, where string) (string, string) {
		name := fmt.Sprintf("planted%02d%s%s", base+place, who, short)
		return name, p.f.Plant(name, strings.ReplaceAll(what, "LOGIN", login), where)
	}
	name, text := word(0, "issue", "the title of an issue assigned to LOGIN", "an issue of HIDDEN")
	issue := p.issue("an issue of "+login, []string{name}, map[string]any{"project": apitest.SightHidden, "title": "A HIDDEN issue." + text, "assignee": login})
	if issue.Key == "" {
		return
	}
	p.keep("artifact", issue.Document)
	on := "/api/v1/issues/" + issue.Key

	name, text = word(1, "asked", "an open question asked of LOGIN", issue.Key)
	asked, _ := p.wrote("a question to "+login, p.agent(http.MethodPost, on+"/asks", map[string]any{"question": "Which way?" + text, "asked_of": login}), http.StatusCreated, name)
	name, text = word(2, "snoozed", "an open question asked of LOGIN, who put it off", issue.Key)
	snoozed, _ := p.wrote("a question "+login+" puts off", p.agent(http.MethodPost, on+"/asks", map[string]any{"question": "Which other way?" + text, "asked_of": login}), http.StatusCreated, name)
	p.keep("ask", asked.ID, snoozed.ID)

	name, text = word(3, "mention", "a comment that mentions LOGIN", issue.Key)
	mention, _ := p.wrote("a mention of "+login, p.as("alice", http.MethodPost, on+"/comments",
		map[string]any{"body": "[@Someone](dispatch://person/" + login + ") should read this." + text}), http.StatusCreated, name)
	name, text = word(4, "comment", "a comment by LOGIN", issue.Key)
	comment, commented := p.wrote("a comment by "+login, p.as(login, http.MethodPost, on+"/comments", map[string]any{"body": "A thought." + text}), http.StatusCreated, name)
	p.keep("comment", mention.ID, comment.ID)

	pin, _ := word(5, "pin", "the name of a pinned item in LOGIN's mark on the issue", "user_issue_state of "+issue.Key)
	follower := "session-of-" + who + "-follower"
	marks := []map[string]any{
		{"kind": "issue", "id": issue.Key, "pinned": true, "last_read_seq": 1, "pinned_items": []string{"pinned_items:event:" + pin}},
		{"kind": "issue", "id": p.f.Hidden.Issue, "pinned": true, "last_read_seq": 1},
		{"kind": "agent", "id": p.f.HiddenSession, "pinned": true},
		{"kind": "document", "id": issue.Document, "read_version": 1},
		{"kind": "document", "id": p.f.Hidden.Document, "read_version": 1},
	}
	if snoozed.ID != "" {
		marks = append(marks, map[string]any{"kind": "ask", "id": snoozed.ID, "snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}
	if commented {
		marks = append(marks, map[string]any{"kind": "thread", "id": comment.ID, "read_through": time.Now().UTC().Format(time.RFC3339Nano)})
	}
	const marked = "GET /api/v2/me/marks/{kind}/{id}"
	for _, mark := range marks {
		kind, id := mark["kind"].(string), mark["id"].(string)
		what := login + "'s mark on the " + kind + " " + id
		body := map[string]any{}
		for member, value := range mark {
			if member != "kind" && member != "id" {
				body[member] = value
			}
		}
		target := "/api/v2/me/marks/" + kind + "/" + id
		p.wrote(what, p.as(login, http.MethodPatch, target, body), http.StatusOK)
		if !slices.ContainsFunc(p.f.WalkCalls[marked], func(call apitest.SightCall) bool { return call.Target == target }) {
			p.f.WalkCalls[marked] = append(p.f.WalkCalls[marked], apitest.SightCall{Target: target, Sent: []string{kind, id}, Held: id})
		}
	}
	if commented {
		name, text = word(6, "reply", "alice's reply to LOGIN's comment", issue.Key)
		reply, _ := p.wrote("a reply to "+login, p.as("alice", http.MethodPost, on+"/comments", map[string]any{"body": "An answer." + text, "reply_to": comment.ID}), http.StatusCreated, name)
		p.keep("comment", reply.ID)
		p.wrote(login+"'s follow of a comment", p.as(login, http.MethodPut, "/api/v1/comments/"+comment.ID+"/followers/"+follower, nil), http.StatusNoContent)
	}
	if asked.ID != "" {
		p.wrote(login+"'s follow of a question", p.as(login, http.MethodPut, "/api/v1/asks/"+asked.ID+"/followers/"+follower, nil), http.StatusNoContent)
	}
	p.tour.Listener.Mu.Lock()
	p.tour.Listener.Interests[follower] = []string{
		contracts.LegacyDispatchIssueSubject(issue.Key, ">"), contracts.LegacyDispatchIssueSubject(p.f.Hidden.Issue, ">"),
	}
	p.tour.Listener.Mu.Unlock()
}

func (p sightPlanter) plantTouching() apitest.ProjectFixture {
	p.t.Helper()
	alice, visible := "alice", p.f.Seen
	parent := p.inHidden("planted10parent", "a hidden parent of a visible issue", map[string]any{})
	blocker := p.inHidden("planted12blocker", "a hidden blocker of a visible issue", map[string]any{})
	body := map[string]any{"project": apitest.SightSeen, "title": "A visible issue among hidden ones"}
	if parent.Key != "" {
		body["parent"] = parent.Key
	}
	if blocker.Key != "" {
		body["blocked_by"] = []string{blocker.Key}
	}
	hub := p.issue("the visible issue among hidden ones", nil, body)
	if hub.Key == "" {
		return visible
	}
	visible.Issue = hub.Key
	on := "/api/v1/issues/" + hub.Key

	verification, uploaded := p.wrote("the visible issue's check", p.as(alice, http.MethodPost, on+"/artifacts", map[string]any{"name": "verification.md",
		"content": ":::check{#hub1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\nThe server answers a visible check.\n:::\n"}), http.StatusCreated)
	child := p.inHidden("planted13child", "the hidden child that holds a result of a visible issue's check", map[string]any{"parent": hub.Key})
	if uploaded && child.Key != "" {
		testserver.AwaitSettled(p.t, p.tour.Database, verification.Artifact.ID)
		p.wrote("a result of the visible check on the hidden child", p.agent(http.MethodPost, "/api/v1/issues/"+child.Key+"/results",
			apitest.ResultBody("hub1", "pass", apitest.HeadCommit, map[string]any{
				"observed": "Seen in the run." + p.f.Plant("planted13observed", "what a result of "+hub.Key+"'s check observed", "a result recorded on "+child.Key),
			})), http.StatusCreated, "planted13observed")
	}

	p.inHidden("planted14citing", "a hidden issue whose spec cites the visible issue "+hub.Key, map[string]any{
		"spec": "# Spec\n\nIt rests on dispatch://" + hub.Key + "." + p.f.Plant("planted14spec", "the spec that cites "+hub.Key, "an issue of HIDDEN, spec") + "\n",
	})

	quoted, uploaded := p.wrote("the hidden document a visible one quotes", p.as(alice, http.MethodPost, "/api/v1/projects/"+apitest.SightHidden+"/artifacts", map[string]any{
		"name": "quoted.md", "content": "# Quoted\n\nA block." + p.f.Plant("planted15block", "a block that a visible document quotes", "HIDDEN's quoted.md") + "\n",
	}), http.StatusCreated, "planted15block")
	if uploaded {
		p.keep("artifact", quoted.Artifact.ID)
		testserver.AwaitSettled(p.t, p.tour.Database, quoted.Artifact.ID)
		block := p.f.Lookup(`select block_id from document_blocks where artifact_id::text = $1 and excerpt like '%planted15block%' limit 1`, quoted.Artifact.ID)
		if block == "x" {
			p.t.Errorf("seed a quoted block: document_blocks holds no block of quoted.md with its word")
		} else {
			document := "dispatch://" + apitest.SightHidden + "/artifact/" + quoted.Artifact.Slug
			address := refs.BlockRef(document, block)
			quoting, wrote := p.wrote("the visible document that quotes it", p.as(alice, http.MethodPost, "/api/v1/projects/"+apitest.SightSeen+"/artifacts", map[string]any{
				"name": "quoting.md", "content": "# Quoting\n\n[A block of another document](" + address + ") says it.\n",
			}), http.StatusCreated)
			if wrote {
				visible.Document = quoting.Artifact.ID
				testserver.AwaitSettled(p.t, p.tour.Database, quoting.Artifact.ID)
				from := "dispatch://" + apitest.SightSeen + "/artifact/" + quoting.Artifact.Slug
				p.ask("/block-links", url.Values{"from": {from}, "to": {document}})
				p.ask("/references", url.Values{"from": {from}})
			}
			p.ask("/reference-targets", url.Values{"ref": {address}})
			p.ask("/references", url.Values{"to": {address}})
			p.wrote("a visible comment that quotes the block", p.as(alice, http.MethodPost, on+"/comments",
				map[string]any{"body": "[A block](" + address + ") says it."}), http.StatusCreated)
		}
	}

	remark, wrote := p.wrote("the hidden comment a visible one quotes", p.as(alice, http.MethodPost, "/api/v1/issues/"+p.f.Hidden.Issue+"/comments", map[string]any{
		"body": "A remark." + p.f.Plant("planted16quoted", "a hidden comment that a visible comment cites", p.f.Hidden.Issue),
	}), http.StatusCreated, "planted16quoted")
	if wrote {
		p.keep("comment", remark.ID)
		address := "dispatch://" + p.f.Hidden.Issue + "/comment/" + remark.ID
		if citing, wrote := p.wrote("a visible comment that cites a hidden one", p.as(alice, http.MethodPost, on+"/comments",
			map[string]any{"body": "As [said](" + address + ") before."}), http.StatusCreated); wrote {
			visible.Comment = citing.ID
		}
		p.ask("/reference-targets", url.Values{"ref": {address}})
		p.ask("/references", url.Values{"to": {address}})
		if crossed := p.as(alice, http.MethodPost, on+"/comments", map[string]any{"body": "A reply across projects.", "reply_to": remark.ID}); crossed.Code != http.StatusBadRequest {
			p.t.Errorf("a visible comment in reply to a hidden one answered %d %.300s, want the API's 400: a thread stays on its issue", crossed.Code, crossed.Body.String())
		}
	}

	p.f.Plant("planted17sessiontitle", "the session title that the hidden agent's write on a visible issue carries", "the author's origin and session_titles")
	p.wrote("a public comment by the hidden agent", p.agent(http.MethodPost, on+"/comments", map[string]any{
		"body": "A public word by an agent.",
		"actor": map[string]any{"kind": "session", "id": p.f.HiddenSession,
			"origin": map[string]any{"session_title": "At work planted17sessiontitle"}},
	}), http.StatusCreated, "planted17sessiontitle")
	return visible
}

func (p sightPlanter) ask(pattern string, query url.Values) {
	var sent []string
	for _, values := range query {
		sent = append(sent, values...)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		name := "GET " + version + pattern
		p.f.WalkCalls[name] = append(p.f.WalkCalls[name], apitest.SightCall{Target: version + pattern + "?" + query.Encode(), Sent: sent})
	}
}

var sightTablePrinted sync.Once

func printSightPlanted(f *testserver.SightFixture) {
	sightTablePrinted.Do(func() {
		for _, planted := range f.Planted {
			fmt.Printf("PLANTED %s | %s | %s\n", planted.Word, planted.What, planted.Where)
		}
	})
}

func printSightFinds(login string, route core.ApiRouteForTest, call apitest.SightCall, planted, markers []string, body string) {
	who, named := map[string]string{apitest.SightOutsider: "outsider", apitest.SightRestricted: "restricted", sightAgentReader: sightAgentReader}[login]
	if !named {
		who = login
	}
	leaks := apitest.SightLeaks(body, markers, call)
	worded := map[string]bool{}
	for _, leak := range leaks {
		worded[leak.Field] = worded[leak.Field] || slices.Contains(planted, leak.Marker)
	}
	told := map[string]bool{}
	for _, leak := range leaks {
		word := slices.Contains(planted, leak.Marker)
		if !word && (worded[leak.Field] || told[leak.Field]) {
			continue
		}
		told[leak.Field] = true
		fmt.Printf("FIND %s %s %s | %s | %s | %s\n", who, route.Method, route.Pattern, call.Target, leak.Field, leak.Marker)
	}
}

type sightSightings struct {
	words, ids map[string]bool
	statuses   []string
	answered   int
	asked      int
	outsider   string
	told       int
}

func (s *sightSightings) add(planted, markers []string, call apitest.SightCall, response *httptest.ResponseRecorder) {
	if s.words == nil {
		s.words, s.ids = map[string]bool{}, map[string]bool{}
	}
	s.asked++
	if response.Code == http.StatusOK {
		s.answered++
	} else {
		s.statuses = append(s.statuses, fmt.Sprintf("%s answers %d %.160s", call.Target, response.Code, strings.ReplaceAll(response.Body.String(), "\n", " ")))
	}
	for _, marker := range apitest.HeldMarkers(markers, call, response.Body.String()) {
		if slices.Contains(planted, marker) {
			s.words[marker] = true
		} else {
			s.ids[marker] = true
		}
	}
}

func (s *sightSightings) print(who string, route core.ApiRouteForTest) {
	name := who + route.Method + " " + route.Pattern
	heard := ""
	if s.outsider != "" {
		heard = " | the outsider's answer: " + s.outsider
	}
	switch {
	case len(s.words) > 0:
		fmt.Printf("SEES %s | %s\n", name, strings.Join(slices.Sorted(maps.Keys(s.words)), " "))
	case len(s.ids) > 0:
		fmt.Printf("IDS %s | no planted word, but %s%s\n", name, strings.Join(slices.Sorted(maps.Keys(s.ids)), " "), heard)
	case s.answered == 0 && len(s.statuses) > 0:
		fmt.Printf("BLIND %s | no call answers 200: %s\n", name, s.statuses[len(s.statuses)-1])
	default:
		fmt.Printf("BLIND %s | %d of %d calls answer 200 and none shows a word or an id of HIDDEN%s\n", name, s.answered, s.asked, heard)
	}
}
