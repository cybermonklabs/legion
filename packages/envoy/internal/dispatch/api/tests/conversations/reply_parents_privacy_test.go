//go:build testhooks

package conversations_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The person who wrote the first message leaves its project: their unread mark and their Inbox start
// from the messages they wrote, so only their counts can show that a hidden first message leaves them.
func TestAnAnswerIsReadWithoutItsHiddenFirstMessage(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	statements := &apitest.StatementCounter{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Tracer: statements})
	const writer, bystander = "writer@example.com", "bob"
	const firstWords, answerWords = "The private launch password is violet.", "The launch moved to Friday."

	testserver.SeedMember(t, rig.Database, rig.Deps, writer, "restricted", apitest.PrivateTestProject)
	minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "private writer", "scopes": []string{model.ScopePerson}, "projects": []string{apitest.PrivateTestProject},
	}, writer)
	apitest.RequireTaken(t, "mint the private credential", minted, http.StatusCreated)
	first := testserver.CreatedID(t, apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/agents/s1/messages", map[string]any{
		"body": firstWords, "delivery": "btw",
	}, apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token))
	answer := testserver.CreatedID(t, apitest.ReplyTo(t, rig.Handler, first, answerWords))
	for _, login := range []string{writer, bystander} {
		testserver.SeedMember(t, rig.Database, rig.Deps, login, "full", "")
	}

	read := func(t *testing.T, login, path string, lookups int) string {
		t.Helper()
		since := statements.Mark()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		apitest.RequireTaken(t, login+" reading "+path, response, http.StatusOK)
		if asked := statements.Containing(since, core.ReadablePostsStatementForTest); asked != lookups {
			t.Errorf("%s as %s sent %d lookups of the posts it names, want %d", path, login, asked, lookups)
		}
		return response.Body.String()
	}
	pages := []string{"/api/v1/messages/" + answer, "/api/v2/messages/" + answer, "/api/v1/events/log", "/api/v2/events"}
	requireWhole := func(t *testing.T, login string, lookups int) {
		t.Helper()
		for _, path := range pages {
			body := read(t, login, path, lookups)
			for _, want := range []string{`"in_reply_to":"` + first + `"`, firstWords, answerWords} {
				if !strings.Contains(body, want) {
					t.Errorf("%s as %s lacks %s: %s", path, login, want, body)
				}
			}
		}
		assertAgentMessageList(t, rig.Handler, login, []string{first})
		assertAgentMessagePage(t, rig.Handler, login, "", 1, []string{first})
	}
	requireAnswerAlone := func(t *testing.T, login string) {
		t.Helper()
		for _, path := range pages {
			body := read(t, login, path, 1)
			for _, want := range []string{`"id":"` + answer + `"`, `"in_reply_to":null`, answerWords} {
				if !strings.Contains(body, want) {
					t.Errorf("%s as %s lacks %s: %s", path, login, want, body)
				}
			}
			for _, secret := range []string{first, "violet"} {
				if strings.Contains(body, secret) {
					t.Errorf("%s as %s discloses %q of the hidden first message: %s", path, login, secret, body)
				}
			}
		}
		for _, path := range []string{
			"/api/v1/messages/" + answer + "/blocks", "/api/v1/messages/" + answer + "/history", "/api/v2/messages/" + answer + "/corrections",
		} {
			if body := read(t, login, path, 0); strings.Contains(body, first) || strings.Contains(body, "violet") {
				t.Errorf("%s as %s discloses the hidden first message: %s", path, login, body)
			}
		}
		assertAgentMessageList(t, rig.Handler, login, []string{})
		assertAgentMessagePage(t, rig.Handler, login, "", 0, []string{})
	}
	requireWaiting := func(t *testing.T, want int) {
		t.Helper()
		assertAgentUnreadCount(t, rig.Handler, writer, want)
		inbox := apitest.DecodeBody[struct {
			Items  []struct{} `json:"items"`
			Counts struct {
				ThreadsUnread int `json:"threads_unread"`
			} `json:"counts"`
		}](t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/me/inbox", nil, writer))
		if len(inbox.Items) != want || inbox.Counts.ThreadsUnread != want {
			t.Errorf("the writer's Inbox holds %d items and counts %d unread threads, want %d of each",
				len(inbox.Items), inbox.Counts.ThreadsUnread, want)
		}
	}

	requireWhole(t, writer, 0)
	requireWhole(t, bystander, 0)
	requireWaiting(t, 1)

	rig.MakePrivate(t)
	requireWhole(t, writer, 1)
	requireWaiting(t, 1)
	requireAnswerAlone(t, bystander)

	apitest.AccessWrite(t, rig.Database, "take the writer off the private project", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, writer,
			model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
		return err
	})
	requireAnswerAlone(t, writer)
	requireWaiting(t, 0)

	for _, version := range []string{"v1", "v2"} {
		for _, write := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPatch, "", map[string]any{"body": "Changed."}},
			{http.MethodDelete, "", nil},
			{http.MethodPost, "/deliveries", map[string]any{"delivery": "btw"}},
		} {
			target := "/api/" + version + "/messages/"
			hidden := apitest.DispatchRequest(t, rig.Handler, write.method, target+first+write.path, write.body, writer)
			missing := apitest.DispatchRequest(t, rig.Handler, write.method, target+apitest.MissingResult+write.path, write.body, writer)
			if hidden.Code != http.StatusNotFound || missing.Code != http.StatusNotFound ||
				hidden.Body.String() != strings.ReplaceAll(missing.Body.String(), apitest.MissingResult, first) {
				t.Errorf("%s %s of the hidden first message = %d %s; of a missing one = %d %s",
					version, write.method+write.path, hidden.Code, hidden.Body, missing.Code, missing.Body)
			}
		}
	}
}

func TestNamedPostsAreFoundOnlyInTheirMembers(t *testing.T) {
	t.Parallel()
	const quoted = `"` + apitest.MissingResult + `"`
	for name, row := range map[string]struct {
		encoded string
		want    int
	}{
		"at any depth":     {`[{"in_reply_to":` + quoted + `},{"message":{"in_reply_to" : ` + quoted + `}}]`, 2},
		"a broadcast":      {`{"message":{"broadcast_id":` + quoted + `}}`, 1},
		"a side question":  {`{"rewrite":{"question_message":` + quoted + `}}`, 1},
		"both members":     {`{"deliveries":[{"reply_id":` + quoted + `}],"in_reply_to":` + quoted + `,"replies":[{"reply_id":` + quoted + `}]}`, 3},
		"null":             {`{"in_reply_to":null,"reply_id":null}`, 0},
		"no post id":       {`{"in_reply_to":"b1","reply_id":""}`, 0},
		"a longer member":  {`{"in_reply_to_block":` + quoted + `,"last_reply_id":` + quoted + `}`, 0},
		"inside a text":    {`{"body":"\"in_reply_to\":\"` + apitest.MissingResult + `\""}`, 0},
		"a value, no name": {`{"body":"in_reply_to","id":` + quoted + `}`, 0},
		"cut short":        {`{"in_reply_to":"5d4a`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			named := core.NamedPostsForTest([]byte(row.encoded))
			if len(named) != row.want {
				t.Fatalf("found %d posts, want %d", len(named), row.want)
			}
			from := 0
			for _, post := range named {
				if post.Id != apitest.MissingResult || post.Start < from || row.encoded[post.Start:post.End] != quoted {
					t.Errorf("found %s at %d, %q, after %d; want %s at %s, in the order they stand",
						post.Id, post.Start, row.encoded[post.Start:post.End], from, apitest.MissingResult, quoted)
				}
				from = post.End
			}
		})
	}
}
