//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	formerRouteSession = "ses_former_route"
	formerRouteFirst   = "Which queue holds the post?"
	formerRouteText    = "Which queue holds the post now?"
	formerRouteDirect  = "Take this as your turn."
)

type formerRoutePost struct {
	ID              any               `json:"id"`
	Body            string            `json:"body"`
	ReplyTo         string            `json:"reply_to"`
	DirectSessionID string            `json:"direct_session_id"`
	DeletedAt       string            `json:"deleted_at"`
	CommentID       string            `json:"comment_id"`
	Attempt         int               `json:"attempt"`
	Target          string            `json:"target"`
	AcceptedAt      string            `json:"accepted_at"`
	Deliveries      []formerRoutePost `json:"deliveries"`
	Items           []formerRoutePost `json:"items"`
}

func (p formerRoutePost) lists(id string) bool {
	return slices.ContainsFunc(p.Items, func(item formerRoutePost) bool { return item.ID == id })
}

func (p formerRoutePost) wentTo(target string) bool {
	return slices.ContainsFunc(p.Deliveries, func(attempt formerRoutePost) bool { return attempt.Target == target })
}

type formerMessageRoute struct {
	former, serves string
	direct         bool
	asSession      bool
	body           map[string]any
	status         int
	did            func(answer formerRoutePost, post string) bool
}

var formerMessageRoutes = []formerMessageRoute{
	{
		former: "GET /api/v2/agents/{session_id}/messages", serves: "GET /api/v2/agents/{session_id}/comments",
		direct: true, status: http.StatusOK,
		did: func(answer formerRoutePost, post string) bool { return answer.lists(post) },
	},
	{
		former: "POST /api/v2/agents/{session_id}/messages", serves: "POST /api/v2/agents/{session_id}/comments",
		body: map[string]any{"body": "A second direct post.", "delivery": "btw"}, status: http.StatusCreated,
		did: func(answer formerRoutePost, _ string) bool {
			return answer.Body == "A second direct post." && answer.DirectSessionID == formerRouteSession && answer.wentTo("session:"+formerRouteSession)
		},
	},
	{
		former: "GET /api/v2/issues/{key}/messages", serves: "GET /api/v2/issues/{key}/comments",
		status: http.StatusOK,
		did:    func(answer formerRoutePost, post string) bool { return answer.lists(post) },
	},
	{
		former: "POST /api/v2/issues/{key}/messages", serves: "POST /api/v2/issues/{key}/comments",
		body: formerRouteMention("A second post on the issue."), status: http.StatusCreated,
		did: func(answer formerRoutePost, _ string) bool {
			return answer.Body == "A second post on the issue." && answer.wentTo("session:"+formerRouteSession)
		},
	},
	{
		former: "GET /api/v2/issues/{key}/message-threads", serves: "GET /api/v2/issues/{key}/comment-threads",
		status: http.StatusOK,
		did:    func(answer formerRoutePost, post string) bool { return answer.lists(post) },
	},
	{
		former: "GET /api/v2/messages/{id}", serves: "GET /api/v2/comments/{id}",
		status: http.StatusOK,
		did: func(answer formerRoutePost, post string) bool {
			return answer.ID == post && answer.Body == formerRouteText
		},
	},
	{
		former: "PATCH /api/v2/messages/{id}", serves: "PATCH /api/v2/comments/{id}",
		body: map[string]any{"body": "Which queue held the post?"}, status: http.StatusOK,
		did: func(answer formerRoutePost, post string) bool {
			return answer.ID == post && answer.Body == "Which queue held the post?"
		},
	},
	{
		former: "DELETE /api/v2/messages/{id}", serves: "DELETE /api/v2/comments/{id}",
		status: http.StatusOK,
		did: func(answer formerRoutePost, post string) bool {
			return answer.ID == post && answer.DeletedAt != "" && answer.Body == ""
		},
	},
	{
		former: "GET /api/v2/messages/{id}/corrections", serves: "GET /api/v2/comments/{id}/corrections",
		status: http.StatusOK,
		did: func(answer formerRoutePost, _ string) bool {
			return len(answer.Items) == 1 && answer.Items[0].Body == formerRouteFirst
		},
	},
	{
		former: "POST /api/v2/messages/{id}/deliveries", serves: "POST /api/v2/comments/{id}/deliveries",
		body: map[string]any{"target": "session:" + formerRouteSession, "delivery": "steer"}, status: http.StatusCreated,
		did: func(answer formerRoutePost, post string) bool { return answer.CommentID == post && answer.Attempt == 2 },
	},
	{
		former: "PUT /api/v2/messages/{id}/deliveries/{attempt}/state", serves: "PUT /api/v2/comments/{id}/deliveries/{attempt}/state",
		direct: true, asSession: true, body: map[string]any{"state": "accepted"}, status: http.StatusOK,
		did: func(answer formerRoutePost, post string) bool {
			return answer.CommentID == post && answer.Attempt == 1 && answer.AcceptedAt != "" && answer.Body == formerRouteDirect
		},
	},
	{
		former: "POST /api/v2/messages/{id}/replies", serves: "POST /api/v2/comments/{id}/replies",
		asSession: true, body: map[string]any{"target": "session:" + formerRouteSession, "attempt": 1, "body": "The second one."}, status: http.StatusCreated,
		did: func(answer formerRoutePost, post string) bool {
			return answer.ReplyTo == post && answer.Body == "The second one."
		},
	},
}

func formerRouteMention(body string) map[string]any {
	return map[string]any{"body": body, "delivery": "btw", "mentions": []map[string]any{{"target": "session:" + formerRouteSession}}}
}

func formerRouteCall(t *testing.T, handler http.Handler, route, issue, post string, asSession bool, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	method, path, _ := strings.Cut(route, " ")
	path = strings.NewReplacer("{session_id}", formerRouteSession, "{key}", issue, "{id}", post, "{attempt}", "1").Replace(path)
	if !asSession {
		var sent any
		if body != nil {
			sent = body
		}
		return apitest.DispatchRequest(t, handler, method, path, sent, "alice")
	}
	sent := map[string]any{"actor": apitest.SessionActorOf(formerRouteSession)}
	for member, value := range body {
		sent[member] = value
	}
	return apitest.BearerRequest(t, handler, method, path, sent)
}

// TestEachFormerMessageRouteNamesTheRouteThatServes: the act of each former message route of
// /api/v2 is done at the address that its row names in its place.
func TestEachFormerMessageRouteNamesTheRouteThatServes(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	issue := testserver.CreateTestIssue(t, handler, "FORMER", "Former routes")
	posted := func(route string, body map[string]any) string {
		created := formerRouteCall(t, handler, route, issue, "", false, body)
		if created.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s, want 201", route, created.Code, created.Body.String())
		}
		return apitest.DecodeBody[struct{ ID string }](t, created).ID
	}
	for _, route := range formerMessageRoutes {
		t.Run(route.former, func(t *testing.T) {
			var post string
			if route.direct {
				post = posted("POST /api/v2/agents/{session_id}/comments", map[string]any{"body": formerRouteDirect, "delivery": "steer"})
			} else {
				post = posted("POST /api/v2/issues/{key}/comments", formerRouteMention(formerRouteFirst))
				if edited := formerRouteCall(t, handler, "PATCH /api/v2/comments/{id}", issue, post, false, map[string]any{"body": formerRouteText}); edited.Code != http.StatusOK {
					t.Fatalf("edit the post: status=%d body=%s, want 200", edited.Code, edited.Body.String())
				}
			}
			answer := formerRouteCall(t, handler, route.serves, issue, post, route.asSession, route.body)
			if answer.Code != route.status || !route.did(apitest.DecodeBody[formerRoutePost](t, answer), post) {
				t.Errorf("%s on the post %s: status=%d body=%s, want %d and the act of %s", route.serves, post, answer.Code, answer.Body.String(), route.status, route.former)
			}
		})
	}
}

func formerRouteRouter(t *testing.T) http.Handler {
	t.Helper()
	database, broker := storetest.Open(t), events.NewBroker()
	caller := apitest.HeaderIdentity(database)
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: caller})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), documents); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	appCtx, err := routes.BuildAppContext(routes.AppContextOptions{
		SigningKey: apitest.TestSigningKey, People: peoplestore.NewPgPeopleStore(database.Pool, apitest.TestSigningKey, nil),
		Identity: caller, Store: database, Docs: documents, Events: broker, Lifetime: t.Context(),
	})
	if err != nil {
		t.Fatalf("build the router: %v", err)
	}
	handler, background := routes.New(appCtx, app.MountAPI, roles.All)
	testcleanup.Add(t, background.Wait)
	return handler
}

// TestEachFormerMessageRouteAnswersThatItEnded: Dispatch answers the call of each former message
// route of /api/v2 with 410 and the address that its row names, and each message route that
// routes/v2/ended names has a row.
func TestEachFormerMessageRouteAnswersThatItEnded(t *testing.T) {
	t.Parallel()
	handler, post := formerRouteRouter(t), uuid.NewString()
	successors := map[string]string{}
	for _, route := range formerMessageRoutes {
		successors[route.former] = route.serves
		answer := formerRouteCall(t, handler, route.former, "FORMER-1", post, route.asSession, route.body)
		refused := apitest.DecodeBody[struct{ Code, Error, Hint string }](t, answer)
		if answer.Code != http.StatusGone || refused.Code != apicode.APIRouteEnded.Name() || refused.Hint != route.serves ||
			!strings.HasPrefix(refused.Error, "Dispatch no longer serves ") || !strings.Contains(refused.Error, ". Use "+route.serves+" in its place. ") {
			t.Errorf("%s: status=%d body=%s, want 410 %s that names %s", route.former, answer.Code, answer.Body.String(), apicode.APIRouteEnded.Name(), route.serves)
		}
	}
	for ended, successor := range routes.EndedV2Routes {
		if strings.Contains(ended, "/message") && successors[ended] != successor {
			t.Errorf("routes/v2/ended says %q for %s, want a row of formerMessageRoutes that says the same (it says %q)", successor, ended, successors[ended])
		}
	}
}
