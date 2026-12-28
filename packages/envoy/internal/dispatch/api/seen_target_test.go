package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
)

// If this test fails because it is brittle, delete it.
func TestAHiddenAskWhoseIDPostgresDoesNotReadAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	s := &server{}
	walked := 0
	for _, route := range s.routes() {
		ran := 0
		resolve, hidden := s.seenTargetOf(route, func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusTeapot)
		})
		if resolve == nil || !strings.Contains(route.Pattern, "{id}") {
			continue
		}
		want := http.StatusNotFound
		if route.IDs != nil && route.IDs.NoNotFound || holdsSegments(route.Pattern, "/me/threads/{id}") {
			want = http.StatusNoContent
		}
		kinds := []string{""}
		if holdsSegments(route.Pattern, "/marks/{kind}/{id}") {
			kinds = []string{"ask", "thread"}
		}
		for _, kind := range kinds {
			walked++
			ran = 0
			request := httptest.NewRequest(route.Method, "/", nil)
			request.SetPathValue("id", "no-ask-id")
			request.SetPathValue("kind", kind)
			response := httptest.NewRecorder()
			withMountedRoute(route, loneCRWarner{}, hidden)(response, request)
			if ran != 0 || response.Code != want {
				t.Errorf("%s %s (kind %q): an {id} Postgres reads as no uuid ran the handler %d times and answered %d %s, want no run and %d",
					route.Method, route.Pattern, kind, ran, response.Code, strings.TrimSpace(response.Body.String()), want)
			}
		}
	}
	if walked == 0 {
		t.Fatal("walked no route the hidden-target layer holds by an ask's id")
	}
	t.Logf("sent %d requests of routes the hidden-target layer holds by an ask's id an {id} Postgres reads as no uuid", walked)
}

type issueCheckKey struct{}

type afterTheIssueCheck struct {
	act atomic.Pointer[func()]
}

func (h *afterTheIssueCheck) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == seenIssueStatement {
		return context.WithValue(ctx, issueCheckKey{}, true)
	}
	return ctx
}

func (h *afterTheIssueCheck) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if checked, _ := ctx.Value(issueCheckKey{}).(bool); !checked {
		return
	}
	if act := h.act.Swap(nil); act != nil {
		(*act)()
	}
}

func TestACommentOnAnIssueMadeAfterItsCheckAnswersAsForAMissingOne(t *testing.T) {
	t.Parallel()
	hook := &afterTheIssueCheck{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
	rig.makePrivate(t)
	body := map[string]any{"body": "a guess"}
	issues := 0
	for _, caller := range []struct {
		name   string
		status int
		send   func(t *testing.T, path string) *httptest.ResponseRecorder
	}{
		{"a person who does not see the project", http.StatusNotFound, func(t *testing.T, path string) *httptest.ResponseRecorder {
			return rig.serve(withPerson(brokerRequest(t, http.MethodPost, path, body, "", ""), "outsider@example.com"))
		}},
		{"a credential naming the project, of a person who does not see it", http.StatusForbidden, func(t *testing.T, path string) *httptest.ResponseRecorder {
			return rig.send(t, namingToken, http.MethodPost, path, body)
		}},
	} {
		for _, version := range []string{"v1", "v2"} {
			t.Run(caller.name+", "+version, func(t *testing.T) {
				issues++
				key := fmt.Sprintf("%s-%d", privateTestProject, issues)
				path := "/api/" + version + "/issues/" + key + "/comments"
				missing := caller.send(t, path)
				requireTaken(t, "a comment on an issue that does not exist", missing, caller.status)
				made := ""
				act := func() { made = rig.issue(t, privateTestProject, "Made after the check of "+key, nil) }
				hook.act.Store(&act)
				raced := caller.send(t, path)
				if made != key {
					t.Fatalf("the check of the issue was followed by the creation of %q, want %q", made, key)
				}
				if raced.Code != missing.Code || raced.Body.String() != missing.Body.String() {
					t.Errorf("a comment on an issue made after its check answers %d %s, and one on a missing issue %d %s, want one answer",
						raced.Code, raced.Body.String(), missing.Code, missing.Body.String())
				}
				var comments int
				if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key = $1`, key).Scan(&comments); err != nil {
					t.Fatalf("count the comments of %s: %v", key, err)
				}
				if comments != 0 {
					t.Errorf("%s holds %d comments of a caller who does not see it, want none", key, comments)
				}
				requireTaken(t, "a comment of a person who sees the issue", rig.asPerson(t, http.MethodPost, path, body), http.StatusCreated)
			})
		}
	}
}
