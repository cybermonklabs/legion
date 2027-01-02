//go:build testhooks

package asks_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func refusedFor1025Bytes(t *testing.T, what string, response *httptest.ResponseRecorder, code string) {
	t.Helper()
	words := response.Body.String()
	if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != code ||
		!strings.Contains(words, "1025 bytes") || !strings.Contains(words, "1024 bytes") {
		t.Errorf("%s: status=%d body=%.400s, want 400 %s with 1025 bytes and 1024 bytes", what, response.Code, words, code)
	}
}

func TestASessionThatWritesOrFollowsHasAnIDOfAtMost1024Bytes(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "Long session ids", "# Spec")
	ask := testserver.OpenAskAs(t, handler, issue.Key, "session-asker", "Ship it?")
	atBound := strings.Repeat("a", 1024)
	past := atBound + "a"

	comment := func(version, session string) *httptest.ResponseRecorder {
		return apitest.SessionRequest(t, handler, http.MethodPost, "/api/"+version+"/issues/"+issue.Key+"/comments", map[string]any{
			"body": "A remark.", "actor": apitest.NamedSession(session),
		})
	}
	opened := comment("v2", "session-asker")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open a comment thread: status=%d body=%.400s", opened.Code, opened.Body.String())
	}
	thread := apitest.DecodeBody[model.Comment](t, opened).ID
	follower := func(method, version, followed, session string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, method, "/api/"+version+"/"+followed+"/followers/"+session, map[string]any{}, "alice")
	}

	for _, version := range []string{"v1", "v2"} {
		if written := comment(version, atBound); written.Code != http.StatusCreated {
			t.Errorf("a %s comment of a session of 1024 bytes: status=%d body=%.400s, want 201", version, written.Code, written.Body.String())
		}
		for _, followed := range []string{"asks/" + ask, "comments/" + thread} {
			if stored := follower(http.MethodPut, version, followed, atBound); stored.Code/100 != 2 {
				t.Errorf("a %s follow of %s by a session of 1024 bytes: status=%d body=%.400s, want success", version, followed, stored.Code, stored.Body.String())
			}
			refusedFor1025Bytes(t, "a "+version+" follow of "+followed+" by a session of 1025 bytes", follower(http.MethodPut, version, followed, past), "FOLLOWER_INPUT")
		}
		refusedFor1025Bytes(t, "a "+version+" comment of a session of 1025 bytes", comment(version, past), "ACTOR_KIND")

		if rows := apitest.CountRows(t, database, `
			select (select count(*) from comments where author->>'id' = $1) + (select count(*) from ask_followers where session_id = $1)
				+ (select count(*) from graph_tuples where kind = 'followed_by' and to_id = $1)
		`, past); rows != 0 {
			t.Errorf("the refused %s requests left %d rows, want none", version, rows)
		}

		apitest.SeedExec(t, database, "a stored follower past the bound", `insert into ask_followers (ask_id, session_id) values ($1, $2) on conflict do nothing`, ask, past)
		if left := follower(http.MethodDelete, version, "asks/"+ask, past); left.Code != http.StatusNoContent {
			t.Errorf("a %s unfollow of a stored session of 1025 bytes: status=%d body=%.400s, want 204", version, left.Code, left.Body.String())
		}
	}

	var long string
	for part := 0; len(long) < 3000; part++ {
		long += fmt.Sprintf("%x", sha256.Sum256([]byte{byte(part)}))
	}
	events := apitest.CountRows(t, database, `select count(*) from events`)
	for _, version := range []string{"v1", "v2"} {
		for followed, want := range map[string]int{"asks/" + ask: http.StatusNotFound, "comments/" + thread: http.StatusNoContent} {
			if answer := follower(http.MethodDelete, version, followed, long); answer.Code != want {
				t.Errorf("a %s leave of %s by a session of %d bytes that does not follow: status=%d body=%.400s, want %d", version, followed, len(long), answer.Code, answer.Body.String(), want)
			}
		}
	}
	if after := apitest.CountRows(t, database, `select count(*) from events`); after != events {
		t.Errorf("four leaves that changed nothing stored %d events, want none", after-events)
	}

	apitest.SeedExec(t, database, "a spec whose stored author is past the bound", `update artifacts set created_by = jsonb_build_object('kind', 'session', 'id', $2::text) where id = $1`, issue.PrimaryArtifactID, past)
	reached := func() bool {
		return strings.Contains(apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+thread+"/followers", nil, "alice").Body.String(), `"`+past+`"`)
	}
	if !reached() {
		t.Error("the thread does not reach the stored author of the spec, want it among the followers")
	}
	if left := follower(http.MethodDelete, "v1", "comments/"+thread, past); left.Code != http.StatusNoContent || reached() {
		t.Errorf("a leave by the spec's author of 1025 bytes: status=%d, still reached %t; want 204 and no longer reached", left.Code, reached())
	}

	person := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil).Token
	if answered := apitest.AnswerAsToken(t, handler, ask, person, past, map[string]any{"text": "Ship it."}); answered.Code != http.StatusOK {
		t.Fatalf("a person's answer through a session of 1025 bytes: status=%d body=%.400s, want 200", answered.Code, answered.Body.String())
	}
	held := map[string]string{}
	for _, fact := range []string{"answer_state", "answered_by", "answer_act"} {
		var value string
		if err := database.Pool.QueryRow(t.Context(), `
			select to_id from graph_tuples where from_kind = 'ask' and from_id = $1 and kind = $2 order by seq desc limit 1
		`, ask, fact).Scan(&value); err != nil {
			t.Fatalf("read %s of the question's node: %v", fact, err)
		}
		held[fact] = value
	}
	var act model.ActorAct
	if err := json.Unmarshal([]byte(held["answer_act"]), &act); err != nil {
		t.Fatalf("answer_act holds %.400s: %v", held["answer_act"], err)
	}
	if held["answer_state"] != "answered" || held["answered_by"] != "alice" || act.Session != past {
		t.Errorf("the question's node holds state %q, answered by %q, through a session of %d bytes; want answered, alice and the whole id of 1025 bytes",
			held["answer_state"], held["answered_by"], len(act.Session))
	}

	reads := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v2/agents/"+past+"/unsubscribe-requests", nil)
	if reads.Code != http.StatusOK {
		t.Errorf("a read of a session of 1025 bytes: status=%d body=%.400s, want 200", reads.Code, reads.Body.String())
	}
}

func TestOnlyTheWriterOfAQuestionsNewWordsOrCloseHasASessionIDOfAtMost1024Bytes(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "Long session ids", "# Spec")
	person := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil).Token
	past := strings.Repeat("a", 1025)
	named := map[string]any{"kind": "session", "id": past}

	for _, write := range []struct {
		name, method, path string
		body               map[string]any
		event              string
	}{
		{"a v1 reword", http.MethodPatch, "/api/v1/asks/%s", map[string]any{"question": "Ship it today?"},
			"ask.edited"},
		{"a v2 reword", http.MethodPatch, "/api/v2/asks/%s", map[string]any{"question": "Ship it today?"},
			"ask.edited"},
		{"a v1 resolve", http.MethodPost, "/api/v1/asks/%s/resolve", map[string]any{"kind": "resolved", "reason": "Shipped."},
			"ask.resolved"},
		{"a v2 resolve", http.MethodPut, "/api/v2/asks/%s/state", map[string]any{"state": "resolved", "reason": "Shipped."},
			"ask.resolved"},
		{"a v1 retract", http.MethodPost, "/api/v1/asks/%s/resolve", map[string]any{"kind": "retracted", "reason": "Asked in error."},
			"ask.resolved"},
		{"a v2 retract", http.MethodPut, "/api/v2/asks/%s/state", map[string]any{"state": "retracted", "reason": "Asked in error."},
			"ask.resolved"},
	} {
		write.body["actor"] = named
		send := func(ask string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, handler, write.method, fmt.Sprintf(write.path, ask), write.body, person)
		}

		another := testserver.OpenAskAs(t, handler, issue.Key, "session-asker", "Ship it?")
		if written := send(another); written.Code != http.StatusOK {
			t.Errorf("%s of another session's question by a person through 1025 bytes: status=%d body=%.400s, want 200", write.name, written.Code, written.Body.String())
		} else if actor := apitest.LatestAskEventActor(t, database, another, write.event); actor.Kind != "user" || actor.ID != "alice" || actor.Act == nil || actor.Act.Session != past {
			t.Errorf("%s of another session's question: %s names %s %.40s, act %.80s; want the person alice, through the whole id of 1025 bytes",
				write.name, write.event, actor.Kind, actor.ID, fmt.Sprintf("%+v", actor.Act))
		}

		own := testserver.OpenAskAs(t, handler, issue.Key, "session-asker", "Ship it?")
		facts.SetAuthor(t, database.Pool, "ask", own, named)
		refusedFor1025Bytes(t, write.name+" of the session's own question", send(own), "ACTOR_KIND")
	}
}
