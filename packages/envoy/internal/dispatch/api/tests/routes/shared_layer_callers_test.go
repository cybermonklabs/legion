//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type noteForASession struct {
	Session string `json:"session"`
}

func (note *noteForASession) SessionsAddressed(*http.Request) []string { return []string{note.Session} }

var _ routing.SessionAddressing = (*noteForASession)(nil)

func madeUpWrite(pattern string, body core.RequestBodyForTest, change func(*core.RouteRowForTest)) core.ApiRouteForTest {
	row := testserver.MadeUpRow()
	row.Method, row.Pattern, row.Kind, row.List, row.Body = http.MethodPost, pattern, core.KindComputationForTest, core.ListBoundsForTest{}, body
	change(&row)
	return testserver.MadeUpV2Route(row)
}

// TestACallerForAnotherSessionIsRefusedInTheCodeOfTheAddressCalled sends the three gates that hold a
// credential to its own session a write for another one, at a made-up address and at that of an old
// route. The code alone differs.
func TestACallerForAnotherSessionIsRefusedInTheCodeOfTheAddressCalled(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-for-one-session"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))

	const another = "session-someone-else"
	writesInto := func(route core.ApiRouteForTest) string {
		return fmt.Sprintf("this request's credential acts for a session of its own. %s %s writes into session %s. GET /api/v1/whoami names the credential's session", route.Method, route.Pattern, another)
	}
	onlyItself := func(core.ApiRouteForTest) string {
		return "only the session itself reads its unsubscribe requests and its check-ins and reports its unsubscribe requests"
	}
	for _, gate := range []struct {
		name         string
		follows, old string
		body         core.RequestBodyForTest
		change       func(*core.RouteRowForTest)
		message      func(route core.ApiRouteForTest) string
	}{
		{"the gate of a route in one session", "/agents/{session_id}", "/agents/{session_id}/artifacts",
			core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: refusedWrite{}}, func(row *core.RouteRowForTest) {
				row.Method, row.Scope, row.SessionPath, row.Caller = http.MethodPatch, core.ScopeSessionForTest, "session_id", core.CallerRuleForTest{Kind: core.CallerOwnSessionForTest}
			}, writesInto},
		{"the gate of the sessions that a body names", "/nodes", "/priorities",
			core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: noteForASession{}}, func(row *core.RouteRowForTest) { row.Scope = core.ScopeSessionForTest }, writesInto},
		{"the gate of a route for the named session alone", "/agents/{session_id}", "/agents/{session_id}/interrupts",
			core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: refusedWrite{}}, func(row *core.RouteRowForTest) {
				row.Method, row.Caller = http.MethodPatch, core.CallerRuleForTest{Kind: core.CallerNamedSessionForTest}
				row.Refusals = []apicode.Refusal{core.ActingSessionMismatchRefusal, {Condition: apicode.UnsubscribeRequestNotTheSession, Code: apicode.SessionScope}}
			}, onlyItself},
	} {
		t.Run(gate.name, func(t *testing.T) {
			t.Parallel()
			for _, called := range []struct {
				pattern string
				code    apicode.Code
			}{{gate.follows, apicode.ActorSessionMismatch}, {gate.old, apicode.SessionScope}} {
				route := madeUpWrite(called.pattern, gate.body, gate.change)
				mux := http.NewServeMux()
				mux.Handle(apptest.RouteName(route), api.ServerRouteHandlerForTest(rig.Served, route))
				target := strings.ReplaceAll(route.Pattern, "{session_id}", another)
				body := map[string]string{}
				if gate.body.Type == (noteForASession{}) {
					body["session"] = another
				}
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, caller.Presenting(t, route.Method, target, token, body))
				if want := problemText(t, called.code, gate.message(route)); response.Code != http.StatusForbidden || response.Body.String() != want {
					t.Errorf("%s %s answered %d %s, want 403 %s", route.Method, target, response.Code, response.Body, want)
				}
			}
		})
	}
}

// TestACommentThatNoRouteAnswersIsRefusedInTheCodeOfTheAddressCalled reads and writes a comment that a
// later release left with no issue and no document. A made-up address answers that the comment is not
// there, and one of an old route answers its code and status of before.
func TestACommentThatNoRouteAnswersIsRefusedInTheCodeOfTheAddressCalled(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	comment := apitest.CreateThreadComment(t, tour.Handler, tour.Issue(t).Key, map[string]any{"body": "Left with no issue."}, "alice").ID
	apitest.SeedExec(t, tour.Database, "the drop of comments_one_owner_or_session", `alter table comments drop constraint comments_one_owner_or_session`)
	apitest.SeedExec(t, tour.Database, "the comment with no owner", `update comments set issue_key = null, artifact_id = null where id = $1`, comment)
	testserver.AwaitBackgroundWrites(t, tour.Served)

	message := fmt.Sprintf("comment %s has no issue and no document, and no route of this server answers such a comment", comment)
	type answer struct {
		pattern string
		code    apicode.Code
	}
	both := func(follows, old string) []answer {
		return []answer{{follows, apicode.CommentNotFound}, {old, apicode.ThreadForbidden}}
	}
	require := func(t *testing.T, name string, response *httptest.ResponseRecorder, code apicode.Code) {
		t.Helper()
		if want := problemText(t, code, message); response.Code != code.Status() || response.Body.String() != want {
			t.Errorf("%s answered %d %s, want %d %s", name, response.Code, response.Body, code.Status(), want)
		}
	}
	ofAComment := func(row *core.RouteRowForTest) { row.Method, row.IDs = http.MethodPatch, conversations.V2CommentIDs() }
	read := func(row *core.RouteRowForTest) {
		ofAComment(row)
		row.Method, row.Kind, row.List = http.MethodGet, core.KindCollectionForTest, core.ListBoundsForTest{Default: 50, Max: 200}
	}
	writes := core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: refusedWrite{}}
	for _, call := range []struct {
		name   string
		at     []answer
		body   core.RequestBodyForTest
		change func(*core.RouteRowForTest)
		keyed  bool
	}{
		{"a read", both("/comments/{id}", "/comments/{id}/followers"), core.RequestBodyForTest{}, read, false},
		{"a write", both("/results/{id}", "/comments/{id}/replies"), writes, ofAComment, false},
		{"a write under a key", both("/results/{id}", "/comments/{id}/replies"), writes, ofAComment, true},
		{"a write with no body", both("/results/{id}", "/comments/{id}/deliveries"), core.RequestBodyForTest{}, ofAComment, false},
	} {
		t.Run(call.name, func(t *testing.T) {
			for _, called := range call.at {
				route := madeUpWrite(called.pattern, call.body, call.change)
				mux := http.NewServeMux()
				mux.Handle(apptest.RouteName(route), api.ServerRouteHandlerForTest(tour.Served, route))
				request := httptest.NewRequest(route.Method, strings.ReplaceAll(route.Pattern, "{id}", comment), strings.NewReader(`{}`))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("X-Dispatch-User", "alice")
				if call.keyed {
					request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
				}
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, request)
				require(t, apptest.RouteName(route), response, called.code)
			}
		})
	}

	t.Run("a comment that lost its issue after the gates", func(t *testing.T) {
		for _, called := range both("/results/{id}", "/comments/{id}/replies") {
			route := madeUpWrite(called.pattern, writes, ofAComment)
			gate := api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, requestkit.Of(tour.Served.Server).AnswerMessageIDAsMissing(route, func(http.ResponseWriter, *http.Request) {
				t.Errorf("the handler of %s ran", route.Pattern)
			}))
			request := httptest.NewRequest(route.Method, strings.ReplaceAll(route.Pattern, "{id}", comment), nil)
			request.SetPathValue("id", comment)
			response := httptest.NewRecorder()
			gate(response, request)
			require(t, apptest.RouteName(route), response, called.code)
		}
	})
}
