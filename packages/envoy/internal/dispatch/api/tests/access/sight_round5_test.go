//go:build testhooks

package access_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func (p sightPlanter) plantPublicActs() (acted, undone apitest.ProjectFixture) {
	p.t.Helper()
	acted, undone = p.f.Seen, p.f.Seen
	issue := p.issue("the visible issue a hidden agent acts on", nil, map[string]any{"project": apitest.SightSeen, "title": "A visible issue that an agent works on",
		"spec": "# Spec\n\nAn opening passage.\n\nA closing passage.\n"})
	if issue.Key == "" {
		return acted, undone
	}
	testserver.AwaitSettled(p.t, p.tour.Database, issue.Document)
	acted.Issue, undone.Issue, acted.Document = issue.Key, issue.Key, issue.Document
	on, session := "/api/v1/issues/"+issue.Key, p.f.HiddenSession
	act := func(word, what, method, path string, body map[string]any, status int) sightSeeded {
		p.t.Helper()
		if body == nil {
			body = map[string]any{}
		}
		body["actor"] = map[string]any{"kind": "session", "id": session, "origin": map[string]any{"session_title": "An agent at work " + word}}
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
	testserver.AwaitSettled(p.t, p.tour.Database, issue.Document)
	act("planted87handoff", "recorded a handoff", http.MethodPost, on+"/handoffs/"+apitest.SightHandoffPhase, map[string]any{"body": `{"plan":"A visible plan."}`}, created)
	act("planted88moved", "moved the issue", http.MethodPatch, on, map[string]any{"status": "in_progress"}, http.StatusOK)
	act("planted89claimed", "claimed the issue", http.MethodPost, on+"/claim", nil, http.StatusOK)
	return acted, undone
}
