//go:build testhooks

package going_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// TestTheV2ClaimFollowAndResolveCallsRunAgainstV2: a call of the /api/v2 catalogue's
// claim action, at both its rows, of its follow and unfollow of an ask, and of the ask resolve
// with its fixed state, made against /api/v2 of a running server, sends the row's method to the
// path its arguments fill, is answered the status the route answers, and sends no body member its
// route does not declare: the argument that picks the row stays out, and the state is the row's own.
func TestTheV2ClaimFollowAndResolveCallsRunAgainstV2(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	contract := testserver.NewTourContract(t)
	issue := tour.Issue(t)
	ask := tour.Ask(t, issue)
	comment := tour.Comment(t, issue)
	for _, call := range []struct {
		action    string
		arguments map[string]any
		route     string
		path      string
		status    int
	}{
		{"dispatch_claim", map[string]any{"issue": issue.Key, "release": false}, "PUT /api/v2/issues/{key}/claim", "/api/v2/issues/" + issue.Key + "/claim", http.StatusOK},
		{"dispatch_claim", map[string]any{"issue": issue.Key, "release": true}, "DELETE /api/v2/issues/{key}/claim", "/api/v2/issues/" + issue.Key + "/claim", http.StatusOK},
		{"dispatch_follow", map[string]any{"ask": ask}, "PUT /api/v2/asks/{id}/followers/{session_id}",
			"/api/v2/asks/" + ask + "/followers/" + apitest.TourRecipient, http.StatusOK},
		{"dispatch_unfollow", map[string]any{"ask": ask}, "DELETE /api/v2/asks/{id}/followers/{session_id}",
			"/api/v2/asks/" + ask + "/followers/" + apitest.TourRecipient, http.StatusNoContent},
		{"dispatch_follow", map[string]any{"comment": comment}, "PUT /api/v2/comments/{id}/followers/{session_id}",
			"/api/v2/comments/" + comment + "/followers/" + apitest.TourRecipient, http.StatusOK},
		{"dispatch_unfollow", map[string]any{"comment": comment}, "DELETE /api/v2/comments/{id}/followers/{session_id}",
			"/api/v2/comments/" + comment + "/followers/" + apitest.TourRecipient, http.StatusNoContent},
		{"dispatch_resolve_ask", map[string]any{"ask": ask, "kind": "retracted", "reason": "The tour has its answer elsewhere."},
			"PUT /api/v2/asks/{id}/state", "/api/v2/asks/" + ask + "/state", http.StatusOK},
	} {
		method, pattern, _ := strings.Cut(call.route, " ")
		route := tour.RequireMounted(t, method, strings.TrimPrefix(pattern, "/api/v2"))
		sent, err := testserver.GoingCallOf(api.ServerGoingV2ForTest(tour.Served), call.action, call.arguments, apitest.TourRecipient)
		if err != nil {
			t.Fatalf("%s %v: %v", call.action, call.arguments, err)
		}
		response := apitest.DispatchRequest(t, tour.Handler, sent.Route.Method, sent.Path, sent.Body, "alice")
		if response.Code != call.status || sent.Route.Method != route.Method || sent.Path != call.path {
			t.Fatalf("%s %v: %s %s answered %d %s, want %s %s answered %d", call.action, call.arguments, sent.Route.Method, sent.Path,
				response.Code, response.Body.String(), route.Method, call.path, call.status)
		}
		contract.Hold(t, route, response)
		declared := jsonMembersOf(route.Body)
		for member := range sent.Body {
			if !declared[member] {
				t.Errorf("%s %v sent the member %q, which %s does not declare", call.action, call.arguments, member, call.route)
			}
		}
	}
	var kind string
	if err := tour.Database.Pool.QueryRow(t.Context(), `select resolution->>'kind' from asks where id = $1`, ask).Scan(&kind); err != nil {
		t.Fatalf("read the ask: %v", err)
	}
	if kind != "retracted" {
		t.Fatalf("the ask's resolution is %q, want retracted by the resolve sent with kind retracted", kind)
	}
}

func jsonMembersOf(body core.RequestBodyForTest) map[string]bool {
	members := map[string]bool{}
	for _, typ := range access.BodyTypesForTest(body) {
		for name := range core.MembersDeclaredByForTest(typ) {
			members[name] = true
		}
	}
	return members
}

func TestAGoingCallWritesWhatItsArgumentsName(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	contract := testserver.NewTourContract(t)
	toured := tour.Issue(t)
	issue, ask := toured.Key, tour.Ask(t, toured)
	project, _, _ := strings.Cut(issue, "-")
	filed := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "Another issue of the board", "force": true}, "alice")
	apitest.RequireTaken(t, "file another issue", filed, http.StatusCreated)
	other := apitest.DecodeBody[model.Issue](t, filed).Key
	perform := func(t *testing.T, catalogue core.GoingCatalogue, status int, action string, arguments map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		sent, err := testserver.GoingCallOf(catalogue, action, arguments, "")
		if err != nil {
			t.Fatal(err)
		}
		response := apitest.DispatchRequest(t, tour.Handler, sent.Route.Method, sent.Path, sent.Body, "alice")
		if response.Code != status {
			t.Fatalf("%s %v answered %d %s, want %d", action, arguments, response.Code, response.Body.String(), status)
		}
		if pattern, v2 := strings.CutPrefix(sent.Route.Pattern, "/api/v2"); v2 {
			contract.Hold(t, tour.RequireMounted(t, sent.Route.Method, pattern), response)
		}
		return response
	}
	for name, catalogue := range map[string]core.GoingCatalogue{"v1": api.ServerGoingForTest(tour.Served), "v2": api.ServerGoingV2ForTest(tour.Served)} {
		t.Run(name+" board move", func(t *testing.T) {
			for _, move := range [][2]string{{issue, other}, {other, issue}} {
				perform(t, catalogue, http.StatusOK, "dispatch_issue_update", map[string]any{"issue": move[0], "before": move[1]})
				var above bool
				if err := tour.Database.Pool.QueryRow(t.Context(), `select moved.rank collate "C" < stays.rank collate "C"
					from issues moved, issues stays where moved.key = $1 and stays.key = $2`, move[0], move[1]).Scan(&above); err != nil {
					t.Fatal(err)
				}
				if !above {
					t.Errorf("%s stands below %s after a move above it", move[0], move[1])
				}
			}
		})
	}
	for _, call := range []struct {
		name, action string
		arguments    map[string]any
		stored       func(conversationkit.CommentWriteResponseForTest) *string
		want         string
	}{
		{"a comment's quote", "dispatch_comment", map[string]any{"body": "On these words.", "artifact": "spec", "quote": "the tour reads"},
			func(written conversationkit.CommentWriteResponseForTest) *string {
				if written.Anchor == nil {
					return nil
				}
				return &written.Anchor.Quote
			}, "the tour reads"},
		{"a suggestion's replacement", "dispatch_suggest", map[string]any{"artifact": "spec", "quote": "A passage", "replace_with": "Some words"},
			func(written conversationkit.CommentWriteResponseForTest) *string {
				if written.Suggestion == nil {
					return nil
				}
				return &written.Suggestion.ReplaceWith
			}, "Some words"},
		{"a reply to an ask", "dispatch_comment", map[string]any{"body": "It goes west.", "reply_to_ask": ask},
			func(written conversationkit.CommentWriteResponseForTest) *string { return written.AskID }, ask},
	} {
		t.Run("v2 "+call.name, func(t *testing.T) {
			call.arguments["issue"] = issue
			response := perform(t, api.ServerGoingV2ForTest(tour.Served), http.StatusCreated, call.action, call.arguments)
			if stored := call.stored(apitest.DecodeBody[conversationkit.CommentWriteResponseForTest](t, response)); stored == nil || *stored != call.want {
				t.Errorf("the stored comment holds no %q; the call answered %s", call.want, response.Body.String())
			}
		})
	}
}
