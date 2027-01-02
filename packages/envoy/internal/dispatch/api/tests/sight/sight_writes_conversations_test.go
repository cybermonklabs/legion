//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const (
	sightActorTitle   = "planted120actor"
	sightDirectAnswer = "planted123answer"
)

func (w *sightWalk) hidden(what, method, path string, body map[string]any) string {
	w.t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": w.f.HiddenSession, "origin": map[string]any{"session_title": "An agent at work " + sightActorTitle}}
	response := apitest.BearerRequest(w.t, w.f.Rig.Handler, method, path, body)
	if response.Code < 200 || response.Code >= 300 {
		w.t.Errorf("seed %s by the hidden agent: %d %.400s", what, response.Code, response.Body.String())
		return ""
	}
	return sightMadeID(response)
}

func sightMadeID(response *httptest.ResponseRecorder) string {
	var made struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &made)
	return made.ID
}

func (w *sightWalk) cited() string {
	issues := w.f.PlantedIDs["issue"]
	for _, issue := range slices.Backward(issues) {
		if issue != w.routed.above.Key && issue != w.routed.below.Key && issue != w.routed.waiting.Key && len(issue) >= len(w.routed.above.Key) {
			return issue
		}
	}
	return w.f.Hidden.Issue
}

func (w *sightWalk) answers(writer sightCaller) {
	w.t.Helper()
	visible, document, hidden, cited := w.routed.visible.Key, w.routed.visible.Document, w.f.HiddenSession, w.cited()
	cite := " It rests on dispatch://" + cited + "."
	own := "session-of-" + writer.who
	if writer.agent != nil {
		own = writer.agent.Token
	}
	trees := map[string]string{texttrees.Header: "1"}
	ask := func(step, method, pattern, path string, body map[string]any) *httptest.ResponseRecorder {
		w.t.Helper()
		return w.try(writer, "", sightWrite{step: step, method: method, pattern: pattern, path: path, body: body, headers: trees, sent: []string{cited, hidden}})
	}
	pair := func(step, method, pattern, path string, body map[string]any) *httptest.ResponseRecorder {
		w.t.Helper()
		return w.try(writer, "", sightWrite{step: step, method: method, pattern: pattern, path: path, body: body, headers: trees, sent: []string{cited, hidden, w.routed.above.Key}, pair: true})
	}
	now := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }
	const post, put, patch, remove = http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete
	on1 := "/api/v1/issues/" + visible

	w.reset()
	for _, v := range []string{"/api/v1", "/api/v2"} {
		first := v == "/api/v1"
		on := v + "/issues/" + visible
		theirs := w.hidden("a comment", post, on1+"/comments", map[string]any{"body": "A word by an agent." + cite})
		mine := ""
		if theirs != "" {
			w.alice("a hidden session's follow of the comment", put, "/api/v1/comments/"+theirs+"/followers/"+sightVisibleQuestionFollower, nil)
			mine = sightMadeID(ask("a reply to the hidden agent, which cites a hidden issue", post, v+"/issues/{key}/comments", on+"/comments", map[string]any{"body": "Agreed." + cite, "reply_to": theirs}))
			ask("a follow of the hidden agent's comment", put, v+"/comments/{id}/followers/{session_id}", v+"/comments/"+theirs+"/followers/"+own, nil)
			ask("the end of that follow", remove, v+"/comments/{id}/followers/{session_id}", v+"/comments/"+theirs+"/followers/"+own, nil)
			if first {
				ask("the hidden agent's comment resolved", post, v+"/comments/{id}/resolve", v+"/comments/"+theirs+"/resolve", nil)
				ask("the hidden agent's comment opened again", post, v+"/comments/{id}/reopen", v+"/comments/"+theirs+"/reopen", nil)
				ask("the thread read", put, v+"/me/threads/{id}/read", v+"/me/threads/"+theirs+"/read", map[string]any{"read_through": now()})
			} else {
				ask("the hidden agent's comment resolved", put, v+"/comments/{id}/state", v+"/comments/"+theirs+"/state", map[string]any{"state": "resolved"})
				ask("the hidden agent's comment opened again", put, v+"/comments/{id}/state", v+"/comments/"+theirs+"/state", map[string]any{"state": "open"})
				ask("the thread read", patch, v+"/me/marks/{kind}/{id}", v+"/me/marks/thread/"+theirs, map[string]any{"read_through": now()})
				ask("a reply by its issue to the hidden agent, which cites a hidden issue", post, v+"/comments", v+"/comments", map[string]any{"issue": visible, "body": "Agreed." + cite, "reply_to": theirs})
			}
		}
		if mine != "" {
			ask("the reply corrected", patch, v+"/comments/{id}", v+"/comments/"+mine, map[string]any{"body": "Agreed, corrected." + cite})
			if !first {
				read := w.send(writer, sightWrite{step: "the body to save over", method: http.MethodGet, path: v + "/comments/" + mine + "/body"})
				w.try(writer, "", sightWrite{step: "the reply's body saved", method: put, pattern: v + "/comments/{id}/body", path: v + "/comments/" + mine + "/body",
					body: map[string]any{"body": "Agreed, saved." + cite}, headers: map[string]string{texttrees.Header: "1", "If-Match": read.Header().Get("ETag")}, sent: []string{cited}})
			}
		}
		if !first {
			pair("a comment by its issue that mentions the hidden agent", post, v+"/comments", v+"/comments",
				map[string]any{"issue": visible, "body": "Look here.", "mentions": []map[string]any{{"target": "session:" + hidden}}, "delivery": "btw"})
			ask("a comment by its document, which cites a hidden issue", post, v+"/comments", v+"/comments", map[string]any{"artifact": w.f.Seen.Document, "body": "A remark." + cite})
		}
		mention := sightMadeID(pair("a comment that mentions the hidden agent", post, v+"/issues/{key}/comments", on+"/comments",
			map[string]any{"body": "Look here.", "mentions": []map[string]any{{"target": "session:" + hidden}}, "delivery": "btw"}))
		if mention != "" {
			testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
			ask("a second delivery of that mention", post, v+"/comments/{id}/deliveries", v+"/comments/"+mention+"/deliveries", map[string]any{"delivery": "btw"})
		}
		for _, end := range []string{"accepted", "rejected"} {
			testserver.AwaitSettled(w.t, w.tour.Database, document)
			suggestion := w.hidden("a suggestion", post, on1+"/comments", map[string]any{"body": "Say it plainer." + cite,
				"anchor": map[string]any{"artifact": "spec", "quote": "A visible passage"}, "suggestion": map[string]any{"replace_with": "A visible passage, kept"}})
			switch {
			case suggestion == "":
			case first:
				verb := map[string]string{"accepted": "accept", "rejected": "reject"}[end]
				ask("the hidden agent's suggestion "+end, post, v+"/comments/{id}/"+verb, v+"/comments/"+suggestion+"/"+verb, nil)
			default:
				ask("the hidden agent's suggestion "+end, put, v+"/comments/{id}/state", v+"/comments/"+suggestion+"/state", map[string]any{"state": end})
			}
		}

		question := func(what string) string {
			id := w.hidden(what, post, on1+"/asks", map[string]any{"question": "Which way, given dispatch://" + cited + "?", "options": []map[string]any{{"label": "Left"}, {"label": "Right"}}})
			if id != "" {
				w.alice("a hidden session's follow of the question", put, "/api/v1/asks/"+id+"/followers/"+sightVisibleQuestionFollower, nil)
			}
			return id
		}
		if asked := question("a question"); asked != "" {
			at := v + "/asks/" + asked
			ask("a follow of the hidden agent's question", put, v+"/asks/{id}/followers/{session_id}", at+"/followers/"+own, nil)
			ask("the end of that follow", remove, v+"/asks/{id}/followers/{session_id}", at+"/followers/"+own, nil)
			if !first {
				ask("a word of the question looked up", post, v+"/definitions", v+"/definitions", map[string]any{"ask_id": asked, "words": []string{"way"}})
				ask("the question reworded by the model", post, v+"/asks/{id}/rewrites", at+"/rewrites", nil)
				testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
				ask("the question's rewrite put", put, v+"/asks/{id}/rewrite", at+"/rewrite", nil)
				testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
				ask("the question reworded as told", post, v+"/asks/{id}/instructed-rewrites", at+"/instructed-rewrites", map[string]any{"instructions": "Make it shorter."})
				testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
			}
			later := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
			if first {
				ask("the question passed on", put, v+"/asks/{id}/asked-of", at+"/asked-of", map[string]any{"asked_of": apitest.SightControl})
				w.alice("an answer to agree to", post, "/api/v1/asks/"+asked+"/answer", map[string]any{"text": "That way." + cite, "expected_edited_at": nil})
				event, err := strconv.ParseInt(w.f.Lookup(`select id::text from events where type = 'ask.answered' and payload::text like '%' || $1 || '%' order by id desc limit 1`, asked), 10, 64)
				if err != nil {
					w.t.Errorf("seed the event of the answer to agree to: %v", err)
				} else {
					ask("the answer agreed to", put, v+"/asks/{id}/agreement", at+"/agreement", map[string]any{"answer_event_id": event, "agreed": true})
				}
			} else {
				ask("the question put off", patch, v+"/me/marks/{kind}/{id}", v+"/me/marks/ask/"+asked, map[string]any{"snoozed_until": later})
				ask("the hidden agent's question answered", put, v+"/asks/{id}/state", at+"/state", map[string]any{"state": "answered", "text": "That way." + cite, "expected_edited_at": nil})
			}
		}
		if asked := question("a question to decline"); asked != "" {
			if first {
				ask("the hidden agent's question declined", post, v+"/asks/{id}/decline", v+"/asks/"+asked+"/decline", map[string]any{"note": "Decide it yourself." + cite})
			} else {
				ask("the hidden agent's question declined", put, v+"/asks/{id}/state", v+"/asks/"+asked+"/state", map[string]any{"state": "declined", "reason": "Decide it yourself." + cite})
			}
		}
		if asked := question("a question to close"); asked != "" {
			if first {
				ask("the hidden agent's question closed", post, v+"/asks/{id}/resolve", v+"/asks/"+asked+"/resolve", map[string]any{"kind": "resolved", "reason": "Settled." + cite})
			} else {
				ask("the hidden agent's question closed", put, v+"/asks/{id}/state", v+"/asks/"+asked+"/state", map[string]any{"state": "resolved", "reason": "Settled." + cite})
			}
		}
		if asked := sightMadeID(ask("a question that cites a hidden issue", post, v+"/issues/{key}/asks", on+"/asks", map[string]any{"question": "Which way for " + writer.who + ", given dispatch://" + cited + "?"})); asked != "" {
			ask("the own question reworded", patch, v+"/asks/{id}", v+"/asks/"+asked, map[string]any{"question": "Which way now, given dispatch://" + cited + "?"})
		}

		if message := sightMadeID(pair("a message to the hidden agent", post, v+"/issues/{key}/messages", on+"/messages",
			map[string]any{"body": "A word to you.", "target": "session:" + hidden, "delivery": "btw"})); message != "" {
			testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
			ask("the message to the hidden agent corrected", patch, v+"/messages/{id}", v+"/messages/"+message, map[string]any{"body": "A word to you, corrected." + cite})
			ask("a second delivery of the message", post, v+"/messages/{id}/deliveries", v+"/messages/"+message+"/deliveries", map[string]any{"delivery": "btw"})
			ask("the message taken back", remove, v+"/messages/{id}", v+"/messages/"+message, nil)
		}
		w.hidden("a claim", post, on1+"/claim", map[string]any{})
		claim := map[bool]string{true: post, false: put}[first]
		ask("a claim of what the hidden agent holds", claim, v+"/issues/{key}/claim", on+"/claim", map[string]any{})
		ask("the claim taken from the hidden agent", claim, v+"/issues/{key}/claim", on+"/claim", map[string]any{"force": true})
		ask("the claim given up", remove, v+"/issues/{key}/claim", on+"/claim", nil)
		if first {
			ask("the visible issue pinned", put, v+"/me/issues/{key}/state", v+"/me/issues/"+visible+"/state", map[string]any{"pinned": true})
			pair("the hidden issue pinned", put, v+"/me/issues/{key}/state", v+"/me/issues/"+w.routed.above.Key+"/state", map[string]any{"pinned": true})
			ask("the visible document read", put, v+"/me/documents/{id}/read", v+"/me/documents/"+document+"/read", map[string]any{"version": 1})
			pair("the hidden agent pinned", put, v+"/me/agents/{session_id}/state", v+"/me/agents/"+hidden+"/state", map[string]any{"pinned": true})
		} else {
			ask("the visible issue pinned", patch, v+"/me/marks/{kind}/{id}", v+"/me/marks/issue/"+visible, map[string]any{"pinned": true})
			pair("the hidden issue pinned", patch, v+"/me/marks/{kind}/{id}", v+"/me/marks/issue/"+w.routed.above.Key, map[string]any{"pinned": true})
			pair("the hidden agent pinned", patch, v+"/me/marks/{kind}/{id}", v+"/me/marks/agent/"+hidden, map[string]any{"pinned": true})
			pair("marks on hidden and visible things at once", patch, v+"/me/marks", v+"/me/marks", map[string]any{"items": []map[string]any{
				{"kind": "issue", "id": visible, "pinned": false}, {"kind": "issue", "id": w.routed.above.Key, "pinned": false}, {"kind": "agent", "id": hidden, "pinned": false}}})
		}

		priority := "p-" + writer.who + "-" + v[len("/api/"):]
		ask("a priority that cites a hidden issue, for "+v+"'s writes", post, "/api/v2/priorities", "/api/v2/priorities", map[string]any{"id": priority, "title": "A priority by " + writer.who, "description": "See dispatch://" + cited + "."})
		ask("that priority reworded", patch, v+"/priorities/{id}", v+"/priorities/"+priority, map[string]any{"description": "Look at dispatch://" + cited + "."})
		if !first {
			ask("that priority removed", remove, v+"/priorities/{id}", v+"/priorities/"+priority, nil)
		}
		key := fmt.Sprintf("NEW%d", w.tour.Keys.Add(1))
		ask("a new project", post, v+"/projects", v+"/projects", map[string]any{"key": key, "name": "A project by " + writer.who})
		if !first {
			pair("a broadcast to the hidden agent", post, v+"/broadcasts", v+"/broadcasts", map[string]any{"body": "To all.", "delivery": "btw", "session_ids": []string{hidden}})
		}
		pair("the hidden agent interrupted", post, v+"/agents/{session_id}/interrupts", v+"/agents/"+sightUUIDSession+"/interrupts", map[string]any{"turn_id": "turn-1"})
		conversation := own
		if writer.agent == nil {
			conversation = sightOpenUUIDSession
		}
		w.try(writer, "", sightWrite{step: "a file for a visible conversation", method: post, pattern: v + "/agents/{session_id}/artifacts", path: v + "/agents/" + conversation + "/artifacts",
			file: "note-" + writer.who + "-" + v[len("/api/"):] + ".txt"})
	}
	kinds := []string{"question", "decision", "approval", "comment", "message", "agent"}
	for route, body := range map[string]map[string]any{
		"/me/inbox/read": {"read_through": now()}, "/me/inbox/read-by-type": {"read_through": now(), "type": kinds},
		"/me/inbox/dismiss": {"dismiss_through": now()}, "/me/inbox/dismiss-by-type": {"dismiss_through": now(), "type": kinds},
	} {
		ask("the whole inbox", post, "/api/v1"+route, "/api/v1"+route, body)
	}
	w.reset()
}

func (w *sightWalk) asAgent(writer sightCaller) {
	w.t.Helper()
	visible, hidden, cited := w.routed.visible.Key, w.f.HiddenSession, w.cited()
	cite := " It rests on dispatch://" + cited + "."
	own := "session-of-" + writer.who
	if writer.agent != nil {
		own = writer.agent.Token
	}
	trees := map[string]string{texttrees.Header: "1"}
	ask := func(step, method, pattern, path string, body map[string]any) *httptest.ResponseRecorder {
		w.t.Helper()
		return w.try(writer, "", sightWrite{step: step, method: method, pattern: pattern, path: path, body: body, headers: trees, sent: []string{cited, hidden}})
	}
	const post, put = http.MethodPost, http.MethodPut
	on1 := "/api/v1/issues/" + visible
	for _, v := range []string{"/api/v1", "/api/v2"} {
		first := v == "/api/v1"
		on := v + "/issues/" + visible
		self := map[string]any{"kind": "session", "id": own}
		const aside = "a direct message for the caller's agent to accept"
		if direct := w.alice(aside, post, "/api/v1/agents/"+own+"/messages", map[string]any{"body": "Is it ready?" + cite, "delivery": "aside"}); direct != "" {
			testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
			if first {
				ask("the delivery of a message accepted", post, v+"/messages/{id}/deliveries/{attempt}/accept", v+"/messages/"+direct+"/deliveries/1/accept", map[string]any{"actor": self})
			} else {
				ask("the delivery of a message accepted", put, v+"/messages/{id}/deliveries/{attempt}/state", v+"/messages/"+direct+"/deliveries/1/state", map[string]any{"state": "accepted", "actor": self})
			}
		}
		if !first {
			if direct := w.alice(aside, post, "/api/v1/agents/"+own+"/messages", map[string]any{"body": "Is it ready now?" + cite, "delivery": "aside"}); direct != "" {
				testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
				ask("the delivery of a direct post accepted", put, v+"/comments/{id}/deliveries/{attempt}/state", v+"/comments/"+direct+"/deliveries/1/state", map[string]any{"state": "accepted", "actor": self})
			}
		}
		if direct := w.alice("a direct post for the caller's agent to answer", post, "/api/v1/agents/"+own+"/messages", map[string]any{"body": "Is it done?" + cite, "delivery": "btw"}); direct != "" {
			testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
			ask("an agent's answer to a direct post", post, v+"/comments/{id}/direct-replies", v+"/comments/"+direct+"/direct-replies", map[string]any{"actor": self, "attempt": 1, "body": "It is." + cite})
		}
		if to := w.alice("a message for the caller's agent to answer", post, on1+"/messages", map[string]any{"body": "What of it?" + cite, "target": "session:" + own, "delivery": "btw"}); to != "" {
			testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
			verb := map[bool]string{true: "reply", false: "replies"}[first]
			ask("an agent's reply to a message", post, v+"/messages/{id}/"+verb, v+"/messages/"+to+"/"+verb, map[string]any{"actor": self, "attempt": 1, "body": "It stands." + cite})
			if of := w.alice("a comment that mentions the caller's agent", post, on1+"/comments", map[string]any{"body": "What of this?" + cite, "mentions": []map[string]any{{"target": "session:" + own}}, "delivery": "btw"}); of != "" {
				testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
				ask("an agent's reply to a comment", post, v+"/comments/{id}/"+verb, v+"/comments/"+of+"/"+verb, map[string]any{"actor": self, "attempt": 1, "body": "It stands." + cite})
			}
		}
		handoff := map[string]any{"actor": map[string]any{"kind": "session", "id": own}, "body": `{"plan":"A plan.` + cite + `"}`}
		if first {
			ask("a handoff that cites a hidden issue", post, v+"/issues/{key}/handoffs/{phase}", on+"/handoffs/"+apitest.SightHandoffPhase, handoff)
		} else {
			handoff["phase"] = apitest.SightHandoffPhase
			ask("a handoff that cites a hidden issue", post, v+"/issues/{key}/handoffs", on+"/handoffs", handoff)
		}
	}
}

func (w *sightWalk) posts(writer sightCaller) {
	w.t.Helper()
	visible := w.routed.visible.Key
	one, two := "/api/v1/issues/"+visible, "/api/v2/issues/"+visible
	const key1 = "/api/v1/issues/{key}"
	w.reset()
	ask := w.alice("a question on the visible issue", http.MethodPost, one+"/asks", map[string]any{"question": "Which way for " + writer.who + "?"})
	if ask != "" {
		w.alice("a hidden session's follow of it", http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+sightVisibleQuestionFollower, nil)
		w.try(writer, "", sightWrite{step: "a remark on a question that a hidden session follows", method: http.MethodPost, pattern: key1 + "/comments", path: one + "/comments",
			body: map[string]any{"body": "Let me think.", "ask_id": ask}})
		w.try(writer, "", sightWrite{step: "an answer that a hidden session follows", method: http.MethodPost, pattern: "/api/v1/asks/{id}/answer", path: "/api/v1/asks/" + ask + "/answer",
			body: map[string]any{"text": "That way.", "expected_edited_at": nil}})
	}
	for version, on := range map[string]string{"/api/v1": one, "/api/v2": two} {
		comment := ""
		w.try(writer, "", sightWrite{step: "a comment", method: http.MethodPost, pattern: version + "/issues/{key}/comments", path: on + "/comments",
			body: map[string]any{"body": "A public word."}, keep: func(response *httptest.ResponseRecorder) {
				var made struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(response.Body.Bytes(), &made)
				comment = made.ID
			}})
		if comment != "" {
			w.try(writer, "", sightWrite{step: "its removal", method: http.MethodDelete, pattern: version + "/comments/{id}", path: version + "/comments/" + comment})
		}
		w.try(writer, "", sightWrite{step: "a message", method: http.MethodPost, pattern: version + "/issues/{key}/messages", path: on + "/messages",
			body: map[string]any{"body": "A public note."}})
		for step, body := range map[string]map[string]any{
			"a reply to a hidden comment":    {"body": "Yes.", "reply_to": w.f.Hidden.Comment},
			"a remark on a hidden question":  {"body": "Yes.", "ask_id": w.f.Hidden.Ask},
			"a comment on a hidden document": {"body": "Yes.", "anchor": map[string]any{"artifact": w.f.Hidden.Document, "quote": "A project document."}},
		} {
			w.try(writer, "", sightWrite{step: step, method: http.MethodPost, pattern: version + "/issues/{key}/comments", path: on + "/comments", body: body,
				sent: []string{w.f.Hidden.Comment, w.f.Hidden.Ask, w.f.Hidden.Document}, pair: true})
		}
		w.try(writer, "", sightWrite{step: "a reply to a hidden message", method: http.MethodPost, pattern: version + "/issues/{key}/messages", path: on + "/messages",
			body: map[string]any{"body": "Yes.", "in_reply_to": w.f.Hidden.Message}, sent: []string{w.f.Hidden.Message}, pair: true})
		w.try(writer, "", sightWrite{step: "a new issue below a hidden one", method: http.MethodPost, pattern: version + "/issues", path: version + "/issues",
			body: map[string]any{"project": apitest.SightSeen, "title": "A step of a hidden one by " + writer.who, "parent": w.routed.above.Key, "force": true}, sent: []string{w.routed.above.Key}, pair: true})
		w.try(writer, "", sightWrite{step: "a new issue below it", method: http.MethodPost, pattern: version + "/issues", path: version + "/issues",
			body: map[string]any{"project": apitest.SightSeen, "title": "A step of it by " + writer.who, "parent": visible, "force": true}})
	}
	const comments = "/api/v2/comments"
	for step, body := range map[string]map[string]any{
		"a reply to a hidden comment":    {"issue": visible, "body": "Yes.", "reply_to": w.f.Hidden.Comment},
		"a remark on a hidden question":  {"issue": visible, "body": "Yes.", "ask_id": w.f.Hidden.Ask},
		"a comment on a hidden document": {"issue": visible, "body": "Yes.", "anchor": map[string]any{"artifact": w.f.Hidden.Document, "quote": "A project document."}},
	} {
		w.try(writer, "", sightWrite{step: step, method: http.MethodPost, pattern: comments, path: comments, body: body,
			sent: []string{w.f.Hidden.Comment, w.f.Hidden.Ask, w.f.Hidden.Document}, pair: true})
	}
	w.meaning(writer)
}

func (w *sightWalk) walkConversations() {
	w.t.Helper()
	for _, writer := range w.some(w.member, w.outsider, w.restricted, w.agent) {
		w.posts(writer)
		w.answers(writer)
	}
	for _, writer := range w.some(w.member, w.hiddenAgent, w.outsider, w.restricted, w.agent) {
		w.asAgent(writer)
	}
}
