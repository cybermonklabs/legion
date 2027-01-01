//go:build testhooks

package asks_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestEachListOfFollowersReadsTheGraph(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{RecipientsAtCommit: true})
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "Who follows", "# Spec")
	const asker, reader, left = "session-asker", "session-reader", "session-left"
	ask := testserver.OpenAskAs(t, handler, issue.Key, asker, "Ship it?")
	follow := func(method, session string) int {
		t.Helper()
		return apitest.DispatchRequest(t, handler, method, "/api/v2/asks/"+ask+"/followers/"+session, nil, "alice").Code
	}
	if followed := follow(http.MethodPut, reader); followed != http.StatusOK {
		t.Fatalf("follow: status=%d, want 200", followed)
	}
	facts.LetRowsDiffer(t, database.Pool)
	apitest.SeedExec(t, database, "a follow without its row", `delete from ask_followers where ask_id = $1 and session_id = $2`, ask, reader)
	apitest.SeedExec(t, database, "a row without its follow",
		`insert into ask_followers (ask_id, session_id, node_kind, node_address) values ($1::text::uuid, $2, 'ask', $1::text)`, ask, left)

	want := []string{asker, reader}
	read := func(path string) []byte {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%.400s", path, response.Code, response.Body.String())
		}
		return response.Body.Bytes()
	}
	for _, path := range []string{
		"/api/v1/asks/" + ask, "/api/v1/asks/" + ask + "/followers", "/api/v2/asks/" + ask + "?include=thread",
		"/api/v1/issues/" + issue.Key + "/asks?thread=1", "/api/v1/inbox", "/api/v2/me/inbox",
	} {
		lists := followerLists(t, read(path))
		if len(lists) == 0 {
			t.Errorf("GET %s lists no followers of the question", path)
		}
		for _, listed := range lists {
			if !slices.Equal(listed, want) {
				t.Errorf("GET %s lists the followers %q, want %q", path, listed, want)
			}
		}
	}
	var known access.KnownSessionsForTest
	if err := json.Unmarshal(read("/api/v1/agents/known?id="+reader+"&id="+left), &known); err != nil {
		t.Fatal(err)
	}
	if len(known.Sessions) != 1 || known.Sessions[0].SessionID != reader {
		t.Errorf("the known sessions are %+v, want %s alone", known.Sessions, reader)
	}

	replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": "Which day?", "ask_id": ask}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("reply: status=%d body=%s", replied.Code, replied.Body.String())
	}
	reply := apitest.DecodeBody[model.Comment](t, replied).ID
	var owners, recipients []string
	if err := database.Pool.QueryRow(t.Context(), `
		select array(select jsonb_array_elements_text(e.payload->'ask_sessions')),
		       array(select r.addressee from event_recipients r where r.event_id = e.id and r.reason = $2 order by r.addressee)
		from events e where e.type = 'comment.created' and e.payload->>'id' = $1
	`, reply, model.RecipientReasonFollower).Scan(&owners, &recipients); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(owners, want) {
		t.Errorf("the reply's event names the sessions %q as the question's own, want %q", owners, want)
	}
	if !slices.Equal(recipients, want) {
		t.Errorf("the reply goes to the followers %q, want %q", recipients, want)
	}
	for session, relations := range map[string][]string{reader: {model.SessionAnswerRelationRepliedOnYourAsk}, left: {}} {
		var answers displaymodel.SessionAnswersResponse
		if err := json.Unmarshal(read("/api/v1/agents/"+session+"/answers"), &answers); err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, item := range answers.Items {
			got = append(got, item.Relation)
		}
		if !slices.Equal(got, relations) {
			t.Errorf("the answers of %s have the relations %q, want %q", session, got, relations)
		}
	}

	if unfollowed := follow(http.MethodDelete, left); unfollowed != http.StatusNotFound {
		t.Errorf("unfollow of a session that has only a row: status=%d, want 404", unfollowed)
	}
	if unfollowed := follow(http.MethodDelete, reader); unfollowed != http.StatusNoContent {
		t.Errorf("unfollow of a session whose row is gone: status=%d, want 204", unfollowed)
	}
}

func TestAFollowOfAFollowerWritesItsRowAgainAndNoEvent(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "Who follows", "# Spec")
	ask := testserver.OpenAskAs(t, handler, issue.Key, "session-asker", "Ship it?")
	const reader = "session-reader"
	follow := func(version, key string) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.KeyedRequest(t, handler, http.MethodPut, "/api/"+version+"/asks/"+ask+"/followers/"+reader, nil, "alice", key)
		if response.Code/100 != 2 {
			t.Fatalf("a %s follow: status=%d body=%s", version, response.Code, response.Body.String())
		}
		return response
	}
	follow("v2", "first")
	facts.LetRowsDiffer(t, database.Pool)
	since := func(relation string) string {
		t.Helper()
		var text string
		if err := database.Pool.QueryRow(t.Context(), `
			select coalesce((select since::text from `+relation+` where ask_id = $1 and session_id = $2), '')`, ask, reader).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	written := func() int64 {
		t.Helper()
		return apitest.CountRows(t, database, `
			select (select count(*) from events) + (select count(*) from graph_tuples where kind = 'followed_by')`)
	}
	held, before := since("ask_follows"), written()
	for _, version := range []string{"v1", "v2"} {
		apitest.SeedExec(t, database, "a follow without its row", `delete from ask_followers where ask_id = $1 and session_id = $2`, ask, reader)
		answered := follow(version, "again-"+version)
		if row := since("ask_followers"); row != held {
			t.Errorf("a %s follow of a follower whose row is gone left a row since %q, want %q", version, row, held)
		}
		if version == "v2" {
			if follower := apitest.DecodeBody[model.AskFollower](t, answered); follower.SessionID != reader || follower.Since.UTC().Format("2006-01-02 15:04:05.999999+00") != held {
				t.Errorf("the follow answers %+v, want %s since %s", follower, reader, held)
			}
		}
	}
	if now := since("ask_follows"); now != held {
		t.Errorf("the graph has the follow since %q, want %q", now, held)
	}
	if after := written(); after != before {
		t.Errorf("the follows of a follower wrote %d events and facts, want none", after-before)
	}
}

func TestFollowersAtAPastTime(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "Who followed", "# Spec")
	const asker, reader = "session-asker", "session-reader"
	ask := testserver.OpenAskAs(t, handler, issue.Key, asker, "Ship it?")
	change := func(method string) {
		t.Helper()
		if changed := apitest.DispatchRequest(t, handler, method, "/api/v2/asks/"+ask+"/followers/"+reader, nil, "alice"); changed.Code/100 != 2 {
			t.Fatalf("%s of a follow: status=%d body=%s", method, changed.Code, changed.Body.String())
		}
	}
	change(http.MethodPut)
	var cut time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&cut); err != nil {
		t.Fatal(err)
	}
	change(http.MethodDelete)
	apitest.SeedExec(t, database, "no follower row", `delete from ask_followers`)

	for _, path := range []string{
		"/api/v1/asks/" + ask + "?", "/api/v1/issues/" + issue.Key + "/asks?thread=1&",
		"/api/v1/inbox?", "/api/v2/me/inbox?",
	} {
		for query, want := range map[string][]string{
			"as_of=" + url.QueryEscape(cut.UTC().Format(time.RFC3339Nano)): {asker, reader}, "": {asker},
		} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, path+query, nil, "alice")
			if response.Code != http.StatusOK {
				t.Errorf("GET %s%s: status=%d body=%.400s", path, query, response.Code, response.Body.String())
				continue
			}
			lists := followerLists(t, response.Body.Bytes())
			if len(lists) != 1 || !slices.Equal(lists[0], want) {
				t.Errorf("GET %s%s lists the followers %q, want %q", path, query, lists, want)
			}
		}
	}
}

func followerLists(t *testing.T, body []byte) [][]string {
	t.Helper()
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatal(err)
	}
	lists := [][]string{}
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, one := range value {
				walk(one)
			}
		case map[string]any:
			for name, one := range value {
				followers, listed := one.([]any)
				if name != "followers" || !listed {
					walk(one)
					continue
				}
				sessions := []string{}
				for _, follower := range followers {
					sessions = append(sessions, follower.(map[string]any)["session_id"].(string))
				}
				lists = append(lists, sessions)
			}
		}
	}
	walk(answer)
	return lists
}
