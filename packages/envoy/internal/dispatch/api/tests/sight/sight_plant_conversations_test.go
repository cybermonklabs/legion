//go:build testhooks

package sight_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (p sightPlanter) plantSession() {
	p.t.Helper()
	session := p.f.HiddenSession
	p.tour.Listener.Mu.Lock()
	p.tour.Listener.Sessions = append(p.tour.Listener.Sessions, map[string]any{
		"session_id": session, "title": testserver.SightHiddenSessionTitle,
		"dir": testserver.SightHiddenSessionFolder, "machine_id": testserver.SightHiddenSessionMachine, "roles": []string{},
		"capabilities": []string{"aside", "btw", "steer"}, "state": "live", "last_seen": time.Now().UnixMilli(),
	})
	p.tour.Listener.Mu.Unlock()
	p.exec("the tie of the hidden agent to the member", `insert into session_owners (session_id, login) values ($1, $2)`, session, apitest.SightControl)
	p.f.Plant("planted05sessiontitle", "the title of the hidden agent's session", "the listener's session list (route_roster)")
	p.f.Plant("planted05sessionfolder", "the folder that the hidden agent works in", "the listener's session list (route_roster)")
	p.f.Plant("planted05sessionmachine", "the machine that the hidden agent works on", "the listener's session list (route_roster)")
}

func (p sightPlanter) plantConversation() {
	p.t.Helper()
	session := p.f.HiddenSession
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
	broadcast, sent := p.wrote("a broadcast to the hidden agent", p.as("alice", http.MethodPost, "/api/v2/broadcasts", map[string]any{
		"body": "To every agent." + p.f.Plant("planted02broadcast", "a broadcast by alice whose one recipient is the hidden agent", "broadcasts"), "delivery": "btw", "session_ids": []string{session},
	}), http.StatusCreated, "planted02broadcast")
	if sent {
		p.f.DriveValues["broadcast"] = broadcast.ID
		p.delivered()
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

	upload, sent := p.wrote("a file of HIDDEN's first issue", apitest.MultipartRequest(p.t, p.tour.Handler, "/api/v1/issues/"+p.f.Hidden.Issue+"/artifacts",
		map[string]string{"name": "log.txt"}, "log.txt", "text/plain", []byte("A log."+p.f.Plant("planted38filetext", "the text of a file of an issue", p.f.Hidden.Issue+", log.txt")+"\n"), "alice"),
		http.StatusCreated, "planted38filetext")
	if sent {
		p.keep("artifact", upload.Artifact.ID)
	}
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
		if _, wrote := p.wrote(what, p.as(login, http.MethodPatch, target, body), http.StatusOK); wrote && kind == "agent" {
			p.pins[login] = append(p.pins[login], id)
		}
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
	p.plantVerdicts(login, on, issue, word)
	if asked.ID != "" {
		p.wrote(login+"'s follow of a question", p.as(login, http.MethodPut, "/api/v1/asks/"+asked.ID+"/followers/"+follower, nil), http.StatusNoContent)
	}
	p.tour.Listener.Mu.Lock()
	p.tour.Listener.Interests[follower] = []string{
		contracts.LegacyDispatchIssueSubject(issue.Key, ">"), contracts.LegacyDispatchIssueSubject(p.f.Hidden.Issue, ">"),
	}
	p.tour.Listener.Mu.Unlock()
}

func (p sightPlanter) plantVerdicts(login, on string, issue sightSeeded, word func(place int, short, what, where string) (string, string)) {
	p.t.Helper()
	answer := func(what string, ask sightSeeded, as, name, text string) bool {
		_, wrote := p.wrote(what, p.as(as, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{"text": "That way." + text, "expected_edited_at": nil}), http.StatusOK, name)
		return wrote
	}
	name, text := word(7, "answered", "a question that LOGIN answered", issue.Key)
	if ask, wrote := p.wrote("a question for "+login+" to answer", p.agent(http.MethodPost, on+"/asks", map[string]any{"question": "Which way then?" + text, "asked_of": login}), http.StatusCreated, name); wrote {
		p.keep("ask", ask.ID)
		name, text = word(7, "answer", "LOGIN's answer to it", issue.Key)
		answer(login+"'s answer", ask, login, name, text)
	}
	name, text = word(8, "agreed", "a question whose answer LOGIN agreed with", issue.Key)
	if ask, wrote := p.wrote("a question for "+login+" to agree on", p.agent(http.MethodPost, on+"/asks", map[string]any{"question": "Which way in the end?" + text}), http.StatusCreated, name); wrote {
		p.keep("ask", ask.ID)
		name, text = word(8, "agreedanswer", "the answer that LOGIN agreed with", issue.Key)
		if answer("the answer for "+login+" to agree with", ask, "alice", name, text) {
			event, err := strconv.ParseInt(p.f.Lookup(`select id::text from events where type = 'ask.answered' and payload::text like '%' || $1 || '%' order by id desc limit 1`, ask.ID), 10, 64)
			if err != nil {
				p.t.Errorf("seed the event of the answer for %s to agree with: %v", login, err)
			} else {
				p.wrote(login+"'s agreement", p.as(login, http.MethodPut, "/api/v1/asks/"+ask.ID+"/agreement", map[string]any{"answer_event_id": event, "agreed": true}), http.StatusOK)
			}
		}
	}
	name, text = word(9, "review", "the reason of a review by LOGIN", issue.Key+"/spec")
	p.settled(issue.Document)
	p.wrote(login+"'s review", p.as(login, http.MethodPost, "/api/v1/artifacts/"+issue.Document+"/reviews", map[string]any{"state": "changes_requested", "reason": "More of it." + text}), http.StatusCreated, name)
}

func (p sightPlanter) plantTouching() apitest.ProjectFixture {
	p.t.Helper()
	alice, visible := "alice", p.f.Seen
	apitest.SeedExec(p.t, p.tour.Database, "a component of SEEN's architecture", `
		with source as (
			insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ($1, 'acme/visible', 'main', 7, '{"kind":"user","id":"alice"}') returning id
		), snapshot as (
			insert into architecture_snapshots (project_key, commit, files) values ($1, 'c1', '{}') returning id
		)
		insert into components (project_key, id, title, prose, snapshot_id, source_id)
		select $1, 'visible-part', 'A visible part', '', snapshot.id, source.id from source, snapshot`, apitest.SightSeen)
	parent := p.inHidden("planted10parent", "a hidden parent of a visible issue", map[string]any{"priority": 1})
	blocker := p.inHidden("planted12blocker", "a hidden blocker of a visible issue", map[string]any{})
	body := map[string]any{"project": apitest.SightSeen, "title": "A visible issue among hidden ones",
		"components": map[string]any{"mode": "explicit", "ids": []string{"visible-part"}}}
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
		p.settled(verification.Artifact.ID)
		p.wrote("a result of the visible check on the hidden child", p.agent(http.MethodPost, "/api/v1/issues/"+child.Key+"/results",
			apitest.ResultBody("hub1", "pass", apitest.HeadCommit, map[string]any{
				"observed": "Seen in the run." + p.f.Plant("planted13observed", "what a result of "+hub.Key+"'s check observed", "a result recorded on "+child.Key),
			})), http.StatusCreated, "planted13observed")
	}

	p.inHidden("planted14citing", "a hidden issue whose spec cites the visible issue "+hub.Key, map[string]any{
		"spec": "# Spec\n\nIt rests on dispatch://" + hub.Key + " and on dispatch://" + sightNobodysKey + "." + p.f.Plant("planted14spec", "the spec that cites "+hub.Key, "an issue of HIDDEN, spec") + "\n",
	})

	quoted, uploaded := p.wrote("the hidden document a visible one quotes", p.as(alice, http.MethodPost, "/api/v1/projects/"+apitest.SightHidden+"/artifacts", map[string]any{
		"name": "quoted.md", "content": "# Quoted\n\nA block." + p.f.Plant("planted15block", "a block that a visible document quotes", "HIDDEN's quoted.md") + "\n",
	}), http.StatusCreated, "planted15block")
	if uploaded {
		p.keep("artifact", quoted.Artifact.ID)
		p.settled(quoted.Artifact.ID)
		block := p.f.Lookup(`select block_id from document_blocks where artifact_id::text = $1 and excerpt like '%planted15block%' limit 1`, quoted.Artifact.ID)
		if block == "x" {
			p.t.Errorf("seed a quoted block: document_blocks holds no block of quoted.md with its word")
		} else {
			document := "dispatch://" + apitest.SightHidden + "/artifact/" + quoted.Artifact.Slug
			address := refs.BlockRef(document, block)
			p.f.Typed = append(p.f.Typed, address, document)
			quoting, wrote := p.wrote("the visible document that quotes it", p.as(alice, http.MethodPost, "/api/v1/projects/"+apitest.SightSeen+"/artifacts", map[string]any{
				"name": "quoting.md", "content": "# Quoting\n\n[A block of another document](" + address + ") says it.\n",
			}), http.StatusCreated)
			if wrote {
				visible.Document = quoting.Artifact.ID
				p.settled(quoting.Artifact.ID)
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
		p.f.Typed = append(p.f.Typed, address)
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
	p.f.Plant("planted17sessionfolder", "the folder that the same write carries", "the author's origin")
	p.f.Plant("planted17sessionmachine", "the machine that the same write carries", "the author's origin")
	p.wrote("a public comment by the hidden agent", p.agent(http.MethodPost, on+"/comments", map[string]any{
		"body": "A public word by an agent.",
		"actor": map[string]any{"kind": "session", "id": p.f.HiddenSession,
			"origin": map[string]any{"session_title": "At work planted17sessiontitle", "cwd": "/w/planted17sessionfolder", "machine": "planted17sessionmachine"}},
	}), http.StatusCreated, "planted17sessiontitle", "planted17sessionfolder", "planted17sessionmachine")
	return visible
}

func (p sightPlanter) plantPublicActs() (acted, undone, replied apitest.ProjectFixture) {
	p.t.Helper()
	acted, undone, replied = p.f.Seen, p.f.Seen, p.f.Seen
	issue := p.issue("the visible issue a hidden agent acts on", nil, map[string]any{"project": apitest.SightSeen, "title": "A visible issue that an agent works on",
		"spec": "# Spec\n\nAn opening passage.\n\nA closing passage.\n"})
	if issue.Key == "" {
		return acted, undone, replied
	}
	p.settled(issue.Document)
	acted.Issue, undone.Issue, replied.Issue, acted.Document = issue.Key, issue.Key, issue.Key, issue.Document
	on, session := "/api/v1/issues/"+issue.Key, p.f.HiddenSession
	p.f.Plant("planted70folder", "the folder that a hidden agent's acts on a visible issue carry", issue.Key)
	p.f.Plant("planted70machine", "the machine that a hidden agent's acts on a visible issue carry", issue.Key)
	act := func(word, what, method, path string, body map[string]any, status int) sightSeeded {
		p.t.Helper()
		if body == nil {
			body = map[string]any{}
		}
		body["actor"] = map[string]any{"kind": "session", "id": session,
			"origin": map[string]any{"session_title": "An agent at work " + word, "cwd": "/w/planted70folder", "machine": "planted70machine"}}
		p.f.Plant(word, "the session title a hidden agent carried when it "+what+" on a visible issue", issue.Key)
		seeded, _ := p.wrote("a hidden agent that "+what, p.agent(method, path, body), status, word)
		return seeded
	}
	alice := func(what, path string, body map[string]any) sightSeeded {
		p.t.Helper()
		seeded, _ := p.wrote(what, p.as("alice", http.MethodPost, path, body), http.StatusCreated)
		return seeded
	}
	created := http.StatusCreated

	comment := act("planted70commented", "wrote a comment", http.MethodPost, on+"/comments", map[string]any{"body": "A first word."}, created)
	if comment.ID != "" {
		act("planted71corrected", "corrected its comment", http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]any{"body": "A first word, corrected."}, http.StatusOK)
	}
	if of := alice("alice's comment for the agent to answer", on+"/comments", map[string]any{"body": "What of this?"}); of.ID != "" {
		act("planted72replied", "answered a comment", http.MethodPost, on+"/comments", map[string]any{"body": "It stands.", "reply_to": of.ID}, created)
		act("planted73resolvedcomment", "resolved a comment", http.MethodPost, "/api/v1/comments/"+of.ID+"/resolve", nil, http.StatusOK)
		acted.Comment = of.ID
	}
	if gone := act("planted74wrotethedeleted", "wrote a comment it later deleted", http.MethodPost, on+"/comments", map[string]any{"body": "A word too many."}, created); gone.ID != "" {
		act("planted75deletedcomment", "deleted a comment", http.MethodDelete, "/api/v1/comments/"+gone.ID, nil, http.StatusOK)
		undone.Comment = gone.ID
	}

	if ask := act("planted76asked", "asked a question", http.MethodPost, on+"/asks", map[string]any{"question": "Shall it go on?"}, created); ask.ID != "" {
		act("planted77reworded", "reworded its question", http.MethodPatch, "/api/v1/asks/"+ask.ID, map[string]any{"question": "Shall it go on now?"}, http.StatusOK)
		act("planted78resolvedquestion", "closed its question", http.MethodPost, "/api/v1/asks/"+ask.ID+"/resolve", map[string]any{"kind": "resolved", "reason": "It is settled."}, http.StatusOK)
		acted.Ask = ask.ID
	}
	if of := alice("alice's question for the agent to answer", on+"/asks", map[string]any{"question": "Which of the two?"}); of.ID != "" {
		act("planted79answered", "answered a question in its thread", http.MethodPost, on+"/comments", map[string]any{"body": "The first.", "ask_id": of.ID}, created)
		replied.Ask = of.ID
	}
	if of := alice("alice's question for a person's agent to answer", on+"/asks", map[string]any{"question": "Who signs it?"}); of.ID != "" {
		token := testserver.PersonalTokenOwnedBy(p.t, p.tour.Database, apitest.SightControl, model.ScopePerson)
		p.wrote("a person's answer that their hidden agent gives for them", apitest.AnswerAsToken(p.t, p.tour.Handler, of.ID, token, testserver.SightHiddenAgentSession, map[string]any{"text": "I sign it."}), http.StatusOK)
		undone.Ask = of.ID
	}

	if message := act("planted80messaged", "posted a message", http.MethodPost, on+"/messages", map[string]any{"body": "A note."}, created); message.ID != "" {
		act("planted81correctedmessage", "corrected its message", http.MethodPatch, "/api/v1/messages/"+message.ID, map[string]any{"body": "A note, corrected."}, http.StatusOK)
		acted.Message = message.ID
	}
	if gone := act("planted82wrotethedeletedmessage", "posted a message it later deleted", http.MethodPost, on+"/messages", map[string]any{"body": "A note too many."}, created); gone.ID != "" {
		act("planted83deletedmessage", "deleted a message", http.MethodDelete, "/api/v1/messages/"+gone.ID, nil, http.StatusOK)
		undone.Message = gone.ID
	}
	if of := alice("alice's message to the agent on the visible issue", on+"/messages", map[string]any{
		"body": "Is it ready?", "target": "session:" + session, "delivery": "btw"}); of.ID != "" {
		act("planted84repliedmessage", "replied to a message", http.MethodPost, "/api/v1/messages/"+of.ID+"/reply", map[string]any{"attempt": 1, "body": "It is."}, created)
	}

	act("planted85edited", "edited the document", http.MethodPost, "/api/v1/artifacts/"+issue.Document+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "A closing passage.", "with": "A closing passage, edited."}}, "summary": "An edit."}, http.StatusOK)
	act("planted86version", "named a version of the document", http.MethodPost, "/api/v1/artifacts/"+issue.Document+"/versions", map[string]any{"summary": "A version."}, created)
	p.settled(issue.Document)
	act("planted87handoff", "recorded a handoff", http.MethodPost, on+"/handoffs/"+apitest.SightHandoffPhase, map[string]any{"body": `{"plan":"A visible plan."}`}, created)
	act("planted88moved", "moved the issue", http.MethodPatch, on, map[string]any{"status": "in_progress"}, http.StatusOK)
	act("planted89claimed", "claimed the issue", http.MethodPost, on+"/claim", nil, http.StatusOK)
	for _, claim := range []sightKept{
		{method: http.MethodPost, pattern: "/api/v1/issues/{key}/claim", path: on + "/claim"},
		{method: http.MethodPut, pattern: "/api/v2/issues/{key}/claim", path: strings.Replace(on, "/api/v1/", "/api/v2/", 1) + "/claim"},
	} {
		p.keepRefusal("a claim of the visible issue that a hidden agent holds", "planted89claimed", claim)
	}
	return acted, undone, replied
}

func (p sightPlanter) plantExternalLinks(hub apitest.ProjectFixture) {
	p.t.Helper()
	planted := p.f.PlantedIDs["issue"]
	if len(planted) < 4 {
		p.t.Errorf("seed GitHub links: HIDDEN holds %d planted issues, want 4", len(planted))
		return
	}
	for link, issue := range map[string]string{
		"issues/41": planted[0], "issues/42": planted[1], "pull/42": planted[2], "issues/43": hub.Issue, "pull/43": planted[3],
	} {
		p.exec("the GitHub link "+link, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			issue, "https://github.com/"+sightWindowRepo+"/"+link)
	}
	p.f.HiddenLinks = []string{sightWindowRepo + "#41", sightWindowRepo + "#42"}
	for _, number := range []string{"41", "42", "43"} {
		p.call("GET /api/v1/issues/resolve", "/api/v1/issues/resolve", url.Values{"ref": {sightWindowRepo + "#" + number}})
	}
}

type sightReasoned struct {
	issue, spec, verification string
	document                  string
}

func (p sightPlanter) plantReasoned() sightReasoned {
	p.t.Helper()
	issue := p.inHidden("planted50reasoned", "a hidden issue with a requirement, a question block and checks", map[string]any{
		"spec": "An opening.\n\n:::requirement{#planted51requirement}\nA rule." + p.f.Plant("planted51rule", "the text of a requirement", "a HIDDEN spec") +
			"\n:::\n\n:::ask{#planted53question urgency=\"med\" multiple=\"false\"}\nWhich one?" + p.f.Plant("planted53asking", "the text of a question block", "a HIDDEN spec") + "\n:::\n",
	})
	if issue.Key == "" {
		return sightReasoned{}
	}
	p.f.Plant("planted51requirement", "the block id of a requirement", issue.Key+"/spec")
	p.f.Plant("planted53question", "the block id of a question block", issue.Key+"/spec")
	p.settled(issue.Document)
	reasoned := sightReasoned{issue: issue.Key, spec: "dispatch://" + issue.Key + "/spec", document: issue.Document}
	requirement, question := refs.BlockRef(reasoned.spec, "planted51requirement"), refs.BlockRef(reasoned.spec, "planted53question")
	for name, content := range map[string]string{
		"verification.md": apitest.CheckServing("planted51check", requirement) +
			"\n:::callout{#planted51callout kind=\"note\" title=\"\"}\n[The rule](" + requirement + ") and [the question](" + question + ").\n:::\n",
		"plan.md": apitest.PlanTaskServing("planted51task", requirement),
	} {
		written, wrote := p.wrote(name+" of "+issue.Key, p.as("alice", http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
			map[string]any{"name": name, "content": content}), http.StatusCreated)
		if !wrote {
			continue
		}
		p.settled(written.Artifact.ID)
		document := "dispatch://" + issue.Key + "/artifact/" + written.Artifact.Slug
		if name == "verification.md" {
			reasoned.verification = document
			for _, version := range []string{"/api/v1", "/api/v2"} {
				block := "/artifacts/" + written.Artifact.ID + "/blocks/planted51callout"
				p.f.WalkCalls["GET "+version+"/artifacts/{id}/blocks/{block_id}"] = append(p.f.WalkCalls["GET "+version+"/artifacts/{id}/blocks/{block_id}"],
					apitest.SightCall{Target: version + block, Sent: []string{written.Artifact.ID, "planted51callout"}, Held: written.Artifact.ID})
			}
		}
		p.ask("/block-links", url.Values{"from": {document}, "to": {reasoned.spec}})
	}
	p.f.Plant("planted51check", "the block id of a check that serves the requirement", issue.Key+", verification.md")
	p.f.Plant("planted51callout", "the block id of a note that cites the requirement and the question", issue.Key+", verification.md")
	p.f.Plant("planted51task", "the block id of a plan task that serves the requirement", issue.Key+", plan.md")
	return reasoned
}

func (p sightPlanter) plantLenses(hub apitest.ProjectFixture, reasoned sightReasoned) {
	p.t.Helper()
	if reasoned.issue == "" {
		return
	}
	on, lenses := "/api/v1/issues/"+reasoned.issue, "/api/v2/issues/"+reasoned.issue+"/lenses"
	first, wrote := p.wrote("a lens in HIDDEN", p.as("alice", http.MethodPost, lenses, map[string]any{
		"on": reasoned.spec, "kind": graphstore.LensKindPreMortem,
		"verdict":  "It holds." + p.f.Plant("planted52verdict", "the verdict of a lens", reasoned.issue),
		"findings": []string{"It takes an hour." + p.f.Plant("planted52finding", "a finding of that lens", reasoned.issue)},
	}), http.StatusCreated, "planted52verdict", "planted52finding")
	if !wrote {
		return
	}
	p.keep("lens", strings.TrimPrefix(first.Address, "dispatch://lens/"))
	risk := map[string]any{
		"lens": first.Address, "heading": "It locks." + p.f.Plant("planted52riskheading", "the heading of a risk of that lens", reasoned.issue),
		"early_warning": "Writes queue." + p.f.Plant("planted52riskwarning", "the early warning of that risk", reasoned.issue),
		"prevention":    "Build it first." + p.f.Plant("planted52riskprevention", "the prevention of that risk", reasoned.issue),
	}
	if reasoned.verification != "" {
		risk["prevented_by"] = refs.BlockRef(reasoned.verification, "planted51check")
	}
	p.wrote("a risk of that lens", p.as("alice", http.MethodPost, on+"/risks", risk), http.StatusCreated,
		"planted52riskheading", "planted52riskwarning", "planted52riskprevention")
	second, _ := p.wrote("a lens that the first one led to", p.as("alice", http.MethodPost, lenses, map[string]any{
		"on": reasoned.spec, "kind": "trade-off", "triggered_by": first.Address,
		"verdict": "It fits." + p.f.Plant("planted52chained", "the verdict of a lens that the first one led to", reasoned.issue),
	}), http.StatusCreated, "planted52chained")
	p.keep("lens", strings.TrimPrefix(second.Address, "dispatch://lens/"))
	for _, address := range []string{first.Address, second.Address} {
		if address != "" {
			p.ask("/lenses", url.Values{"chain": {address}})
			p.ask("/lenses", url.Values{"on": {address}})
		}
	}
	p.ask("/lenses", url.Values{"on": {reasoned.spec}})
	if crossed := p.as("alice", http.MethodPost, "/api/v2/issues/"+hub.Issue+"/lenses", map[string]any{
		"on": "dispatch://" + hub.Issue + "/spec", "kind": "botec", "triggered_by": first.Address, "verdict": "A visible verdict.",
	}); crossed.Code < http.StatusBadRequest || crossed.Code >= http.StatusInternalServerError {
		p.t.Errorf("a visible lens that a hidden one led to answered %d %.300s, want the API's refusal: a lens and its trigger stand under one issue", crossed.Code, crossed.Body.String())
	}
}

func (p sightPlanter) asQuestionSource(kind, id string) {
	const pattern = "/references/questions"
	if id != "" {
		p.keep("named", id)
		p.call("GET /api/v1"+pattern, "/api/v1"+pattern, url.Values{"kind": {kind}, "id": {id}})
	}
}

func (p sightPlanter) plantAsking() {
	p.t.Helper()
	asking, wrote := p.wrote("a hidden document with a question block", p.as("alice", http.MethodPost, "/api/v1/projects/"+apitest.SightHidden+"/artifacts", map[string]any{
		"name": "asking.md", "content": "# Asking\n\n:::ask{#planted53docquestion urgency=\"med\" multiple=\"false\"}\nWhich other one?\n:::\n",
	}), http.StatusCreated)
	if !wrote {
		return
	}
	p.f.Plant("planted53docquestion", "the block id of a question block of a project document", "HIDDEN's asking.md")
	p.settled(asking.Artifact.ID)
	on := "/api/v1/artifacts/" + asking.Artifact.ID
	ask, _ := p.wrote("a question on that document", p.as("alice", http.MethodPost, on+"/asks",
		map[string]any{"question": "What of #planted53docquestion?"}), http.StatusCreated)
	comment, _ := p.wrote("a comment on that document", p.as("alice", http.MethodPost, on+"/comments",
		map[string]any{"body": "See #planted53docquestion."}), http.StatusCreated)
	p.asQuestionSource("artifact", asking.Artifact.ID)
	p.asQuestionSource("ask", ask.ID)
	p.asQuestionSource("comment", comment.ID)
}

func (p sightPlanter) plantQuestions(reasoned sightReasoned) {
	p.t.Helper()
	if reasoned.issue == "" {
		return
	}
	message, _ := p.wrote("a message on the issue with a question block", p.as("alice", http.MethodPost, "/api/v1/issues/"+reasoned.issue+"/messages",
		map[string]any{"body": "See #planted53question."}), http.StatusCreated)
	comment, _ := p.wrote("a comment on the issue with a question block", p.as("alice", http.MethodPost, "/api/v1/issues/"+reasoned.issue+"/comments",
		map[string]any{"body": "See #planted53question."}), http.StatusCreated)
	p.asQuestionSource("artifact", reasoned.document)
	p.asQuestionSource("message", message.ID)
	p.asQuestionSource("comment", comment.ID)
}
