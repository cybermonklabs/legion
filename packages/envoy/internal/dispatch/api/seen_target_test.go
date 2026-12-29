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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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
	const outsider, unlistedDaemon, listedDaemon = "outsider@example.com", "a-daemon-of-an-outsider", "a-daemon-of-the-owner"
	hook := &afterTheIssueCheck{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	rig.makePrivate(t)
	rig.broker.Says(listedDaemon, liveDaemonTokenOf(rig.caller.jkt, privateTestProject))
	unlisted := liveDaemonTokenOf(rig.caller.jkt, privateTestProject)
	unlisted.Person, unlisted.Scope = outsider, ""
	rig.broker.Says(unlistedDaemon, unlisted)
	comment := map[string]any{"body": "a guess"}
	notice := map[string]any{"body": "A notice.\n\n<!-- legion-outbox:7 -->", "actor": model.Actor{Kind: "session", ID: "legion-daemon:" + privateTestProject}}
	comments := []string{"/api/v1/issues/%s/comments", "/api/v2/issues/%s/comments"}
	type sender func(t *testing.T, path string) *httptest.ResponseRecorder
	with := func(token string, body any) sender {
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			return rig.send(t, token, http.MethodPost, path, body)
		}
	}
	owner := func(t *testing.T, path string) *httptest.ResponseRecorder {
		return rig.asPerson(t, http.MethodPost, path, comment)
	}
	issues := 0
	for _, caller := range []struct {
		name       string
		paths      []string
		status     int
		send, sees sender
	}{
		{"a person who does not see the project", comments, http.StatusNotFound, func(t *testing.T, path string) *httptest.ResponseRecorder {
			return rig.serve(withPerson(brokerRequest(t, http.MethodPost, path, comment, "", ""), outsider))
		}, owner},
		{"a credential naming the project, of a person who does not see it", comments, http.StatusForbidden, with(namingToken, comment), owner},
		{"the project's daemon, of a person who does not see it", []string{"/api/v2/issues/%s/notice-comments"}, http.StatusForbidden,
			with(unlistedDaemon, notice), with(listedDaemon, notice)},
	} {
		for _, route := range caller.paths {
			t.Run(caller.name+", "+strings.ReplaceAll(route, "%s", "{key}"), func(t *testing.T) {
				issues++
				key := fmt.Sprintf("%s-%d", privateTestProject, issues)
				path := fmt.Sprintf(route, key)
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
				var held int
				if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key = $1`, key).Scan(&held); err != nil {
					t.Fatalf("count the comments of %s: %v", key, err)
				}
				if held != 0 {
					t.Errorf("%s holds %d comments of a caller who does not see it, want none", key, held)
				}
				requireTaken(t, "a comment of a caller who sees the issue", caller.sees(t, path), http.StatusCreated)
			})
		}
	}
}

func TestEveryRouteThatCreatesACommentOnAnIssueChecksWhoSeesIt(t *testing.T) {
	t.Parallel()
	s := &server{}
	walked := 0
	for _, route := range s.routes() {
		if route.Method != http.MethodPost || !strings.Contains(route.Pattern, "/issues/{key}/") {
			continue
		}
		if _, comment := route.Shape.Response.(commentWriteResponse); !comment {
			continue
		}
		walked++
		if !s.heldByTheHiddenTargetCheck(route) {
			t.Errorf("%s %s creates an issue comment without the hidden-target check", route.Method, route.Pattern)
		}
	}
	if walked < 3 {
		t.Fatalf("walked %d issue comment create routes, want at least the three existing routes", walked)
	}
	t.Logf("checked the hidden-target gate of %d issue comment create routes", walked)
}
