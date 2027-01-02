//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
		return "only the session itself reads its unsubscribe requests and its check-ins, and reports its unsubscribe requests and the messages it holds"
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
				row.Scope, row.SessionPath, row.Caller = core.ScopeSessionForTest, "session_id", core.CallerRuleForTest{Kind: core.CallerOwnSessionForTest}
			}, writesInto},
		{"the gate of the sessions that a body names", "/nodes", "/priorities",
			core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: noteForASession{}}, func(row *core.RouteRowForTest) { row.Scope = core.ScopeSessionForTest }, writesInto},
		{"the gate of a route for the named session alone", "/agents/{session_id}", "/agents/{session_id}/interrupts",
			core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: refusedWrite{}}, func(row *core.RouteRowForTest) {
				row.Caller = core.CallerRuleForTest{Kind: core.CallerNamedSessionForTest}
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
