//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type relayOriginQuestions struct {
	fail  bool
	asked atomic.Int32
}

func (q *relayOriginQuestions) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "with ordinality as named (id, viewer, place)") {
		return ctx
	}
	q.asked.Add(1)
	if !q.fail {
		return ctx
	}
	ended, end := context.WithCancel(ctx)
	end()
	return ended
}

func (*relayOriginQuestions) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestADeliveryLeavesWithoutTheOriginOfAnAgentOfAPrivateProject(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, visibility string
		ownPrivate       bool
		fail             bool
		hidden           []string
	}{
		{name: "while a project is private", visibility: "private", hidden: []string{"placed"}},
		{name: "while the question fails", visibility: "private", fail: true, hidden: []string{"placed", "elsewhere"}},
		{name: "while only the project of the posts is private", visibility: "public", ownPrivate: true},
		{name: "while no project is private", visibility: "public"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.StoppedAndLive(t)
			questions := &relayOriginQuestions{fail: test.fail}
			handler, database, deps := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url, Tracer: questions})
			issue := "/api/v1/issues/" + testserver.CreateTestIssue(t, handler, "OPEN", "Rebuild the quay")
			for _, statement := range []string{
				`insert into projects (key, name, default_assignee, visibility) values ('OTHER', 'Other', 'alice', '` + test.visibility + `')`,
				`insert into session_projects (session_id, project_key) values ('placed', 'OTHER')`,
			} {
				apitest.SeedExec(t, database, "place an agent in the other project", statement)
			}
			token := "agent-token"
			if test.ownPrivate {
				minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens",
					map[string]any{"name": "a token for OPEN", "projects": []string{"OPEN"}}, "alice")
				token = apitest.DecodeBody[apitest.AgentTokenResponse](t, apitest.WantStatus(t, "mint a token for OPEN", minted, http.StatusCreated)).Token
				apitest.SeedExec(t, database, "make the project of the posts private", `update projects set visibility = 'private', owner = 'alice' where key = 'OPEN'`)
			}
			post := func(author, path string, body map[string]any) string {
				t.Helper()
				body["actor"] = map[string]any{"kind": "session", "id": author, "origin": map[string]any{
					"session_title": "title of " + author, "cwd": "/folder/" + author, "machine": "machine-" + author,
				}}
				response := apitest.AgentRequest(t, handler, http.MethodPost, path, body, token)
				if response.Code != http.StatusCreated {
					t.Fatalf("%s posts to %s: status=%d body=%s", author, path, response.Code, response.Body.String())
				}
				return apitest.DecodeBody[struct {
					ID string `json:"id"`
				}](t, response).ID
			}
			check := func(way, author, frame string) {
				t.Helper()
				if !strings.Contains(frame, `"id":"`+author+`"`) {
					t.Errorf("%s does not name %s: %s", way, author, frame)
				}
				hidden := slices.Contains(test.hidden, author)
				for _, place := range []string{"title of " + author, "/folder/" + author, "machine-" + author} {
					if strings.Contains(frame, place) == hidden {
						t.Errorf("%s holds %q = %t, want %t: %s", way, place, !hidden, hidden, frame)
					}
				}
			}
			for turn, author := range []string{"placed", "elsewhere"} {
				before, ways := len(listener.SentTo("s2")), []string{"the mention", "the message"}
				comment := post(author, issue+"/comments", map[string]any{
					"body": "Please look.", "mentions": []map[string]any{{"target": "session:s2", "delivery": "steer"}},
				})
				testserver.AwaitIntentsSettled(t, database, comment)
				message := post(author, issue+"/messages", map[string]any{"body": "Please answer.", "target": "session:s2", "delivery": "steer"})
				testserver.AwaitIntentsSettled(t, database, message)
				if !test.ownPrivate {
					direct := post(author, "/api/v2/agents/s2/comments", map[string]any{"body": "Please answer me.", "delivery": "steer"})
					testserver.AwaitIntentsSettled(t, database, direct)
					ways = append(ways, "the direct post")
				}
				sent := listener.SentTo("s2")[before:]
				if len(sent) != len(ways) {
					t.Fatalf("the listener took %d sends for s2 after %s's posts, want %d", len(sent), author, len(ways))
				}
				for index, way := range ways {
					frame, _ := sent[index]["payload"].(string)
					check(way, author, frame)
				}

				queued := post(author, issue+"/messages", map[string]any{"body": "Anyone there?", "target": "session:ghost", "delivery": "steer"})
				if settled := testserver.QueuedAttempt(t, database, queued); settled.State != model.DeliveryStateQueued {
					t.Fatalf("the message to an unknown agent settled as %#v, want queued", settled)
				}
				published := publishedBy(t, deps)
				if len(published) != turn+1 {
					t.Fatalf("Dispatch queued %d messages after %s's, want %d", len(published), author, turn+1)
				}
				check("the queued message", author, published[turn].Payload)
			}
			if asked := questions.asked.Load(); (asked > 0) != (test.visibility == "private" || test.ownPrivate) {
				t.Errorf("the relay asked %d times which agents work in a private project", asked)
			}
		})
	}
}
