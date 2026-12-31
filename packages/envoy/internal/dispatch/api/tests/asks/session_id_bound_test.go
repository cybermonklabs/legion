//go:build testhooks

package asks_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
	follower := func(method, version, session string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, method, "/api/"+version+"/asks/"+ask+"/followers/"+session, map[string]any{}, "alice")
	}
	refused := func(what string, response *httptest.ResponseRecorder, code string) {
		t.Helper()
		words := response.Body.String()
		if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != code ||
			!strings.Contains(words, "1025 bytes") || !strings.Contains(words, "1024 bytes") {
			t.Errorf("%s: status=%d body=%.400s, want 400 %s with 1025 bytes and 1024 bytes", what, response.Code, words, code)
		}
	}

	for _, version := range []string{"v1", "v2"} {
		if written := comment(version, atBound); written.Code != http.StatusCreated {
			t.Errorf("a %s comment of a session of 1024 bytes: status=%d body=%.400s, want 201", version, written.Code, written.Body.String())
		}
		if followed := follower(http.MethodPut, version, atBound); followed.Code/100 != 2 {
			t.Errorf("a %s follow of a session of 1024 bytes: status=%d body=%.400s, want success", version, followed.Code, followed.Body.String())
		}
		refused("a "+version+" comment of a session of 1025 bytes", comment(version, past), "ACTOR_KIND")
		refused("a "+version+" follow of a session of 1025 bytes", follower(http.MethodPut, version, past), "FOLLOWER_INPUT")

		apitest.SeedExec(t, database, "a stored follower past the bound", `insert into ask_followers (ask_id, session_id) values ($1, $2) on conflict do nothing`, ask, past)
		if left := follower(http.MethodDelete, version, past); left.Code != http.StatusNoContent {
			t.Errorf("a %s unfollow of a stored session of 1025 bytes: status=%d body=%.400s, want 204", version, left.Code, left.Body.String())
		}
	}
	if rows := apitest.CountRows(t, database, `
		select (select count(*) from comments where author->>'id' = $1) + (select count(*) from ask_followers where session_id = $1)
	`, past); rows != 0 {
		t.Errorf("the refused requests left %d rows, want none", rows)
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
