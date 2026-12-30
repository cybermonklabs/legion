//go:build testhooks

package conversations_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAHiddenAgentIsRefusedAsAFollowerInTheWordsOfAnUnknownOne(t *testing.T) {
	t.Parallel()
	const (
		outsider = "outsider@example.com"
		hidden   = "session-in-private"
		unknown  = "session-never-seen"
		seen     = "session-in-public"
	)
	listener, _ := apitest.NewBroadcastListener(t, `[]`)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	apitest.PlaceSession(t, rig.Database, hidden, apitest.PrivateTestProject, "")
	apitest.PlaceSession(t, rig.Database, seen, apitest.BrokerTestProject, "")
	issue := "/api/v1/issues/" + rig.Issue(t, apitest.BrokerTestProject, "Whose followers are these?", nil)
	ask := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, issue+"/asks", map[string]any{"question": "Who follows this?"}))
	comment := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, issue+"/comments", map[string]any{"body": "Who follows this thread?"}))

	routes := []struct {
		name, path, followers, post string
		added                       int
	}{
		{"an ask on v1", "/api/v1/asks/" + ask + "/followers/", "ask_followers where ask_id = $1", ask, http.StatusNoContent},
		{"an ask on v2", "/api/v2/asks/" + ask + "/followers/", "ask_followers where ask_id = $1", ask, http.StatusOK},
		{"a comment's thread", "/api/v1/comments/" + comment + "/followers/", "comment_thread_follows where follows and comment_id = $1", comment, http.StatusNoContent},
	}
	send := func(method, path, session, login string) (int, string) {
		answer := apitest.DispatchRequest(t, rig.Handler, method, path+session, nil, login)
		return answer.Code, strings.ReplaceAll(answer.Body.String(), session, "{session}")
	}
	stored := func(followers, post, session string) bool {
		t.Helper()
		var kept bool
		if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select from `+followers+` and session_id = $2)`, post, session).Scan(&kept); err != nil {
			t.Fatal(err)
		}
		return kept
	}

	for _, route := range routes {
		if code, body := send(http.MethodPut, route.path, hidden, outsider); code != route.added {
			t.Errorf("control, while every project is public: %s takes the agent with %d %s, want %d", route.name, code, body, route.added)
		}
		if code, body := send(http.MethodDelete, route.path, hidden, outsider); code != http.StatusNoContent {
			t.Errorf("control, while every project is public: %s lets the agent go with %d %s, want 204", route.name, code, body)
		}
	}
	rig.MakePrivate(t)
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			if code, body := send(http.MethodPut, route.path, seen, outsider); code != route.added {
				t.Fatalf("an agent that the outsider sees is answered %d %s, want %d", code, body, route.added)
			}
			if code, body := send(http.MethodPut, route.path, hidden, apitest.BrokerTestPerson); code != route.added {
				t.Fatalf("a person inside adds the agent with %d %s, want %d", code, body, route.added)
			}
			missing, words := send(http.MethodDelete, route.path, unknown, outsider)
			if missing != http.StatusNotFound {
				t.Errorf("the removal of an unknown agent is answered %d %s, want 404", missing, words)
			}
			if code, body := send(http.MethodDelete, route.path, hidden, outsider); code != missing || body != words {
				t.Errorf("the removal of a hidden follower is answered %d %s, and of an unknown one %d %s: want one answer", code, body, missing, words)
			}
			if !stored(route.followers, route.post, hidden) {
				t.Error("the outsider removed a follower that they cannot see")
			}
			if code, body := send(http.MethodDelete, route.path, hidden, apitest.BrokerTestPerson); code != http.StatusNoContent {
				t.Fatalf("a person inside removes the agent with %d %s, want 204", code, body)
			}
			refused, words := send(http.MethodPut, route.path, unknown, outsider)
			if refused < 400 || refused >= 500 {
				t.Errorf("an unknown agent is answered %d %s, want a refusal", refused, words)
			}
			if code, body := send(http.MethodPut, route.path, hidden, outsider); code != refused || body != words {
				t.Errorf("a hidden agent is answered %d %s, and an unknown one %d %s: want one answer", code, body, refused, words)
			}
			if stored(route.followers, route.post, hidden) {
				t.Error("the refused agent follows")
			}
			if code, body := send(http.MethodDelete, route.path, seen, outsider); code != http.StatusNoContent {
				t.Errorf("the outsider removes the agent that they see with %d %s, want 204", code, body)
			}
		})
	}
}
