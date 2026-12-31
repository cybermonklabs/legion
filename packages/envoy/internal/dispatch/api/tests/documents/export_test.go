//go:build testhooks

package documents_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// BodyTypes is the types that route's body can have, one for each arm of a union.
func BodyTypes(route core.Route) []reflect.Type {
	return core.BodyTypesForTest(core.RouteRouteForTest(&route).Body)
}

// Errorf is a refusal of the server's own, as a body's check gives one.
func Errorf(code apicode.Code, format string, args ...any) error {
	return core.ErrorfForTest(code, format, args...)
}

// MadeUpWritesSession is the one session that the caller of MadeUpWrites proves.
const MadeUpWritesSession = apitest.BrokerTestSession

// MadeUpWrites serves a made-up /api/v2 write for each name of declared, which takes a body of that
// value's type, and sends each a body as a caller whose credential proves MadeUpWritesSession.
func MadeUpWrites(t *testing.T, declared map[string]any) (send func(name, body string) *httptest.ResponseRecorder) {
	t.Helper()
	rig, caller := testserver.NewBrokerTokenRig(t), testserver.NewBrokerCaller(t)
	const token = "a-token-for-one-session"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	var rows []core.RouteRowForTest
	for name, body := range declared {
		write := testserver.MadeUpRow()
		write.Versions, write.Method, write.Pattern, write.Kind = core.OnlyV2ForTest, http.MethodPatch, "/widget-"+name+"/{id}", core.KindItemForTest
		write.Scope, write.Body = core.ScopeSessionForTest, core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: body}
		rows = append(rows, write)
	}
	handler := testserver.MountMadeUpRows(rig.Served, new(atomic.Int32), rows...)
	return func(name, body string) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, caller.Presenting(t, http.MethodPatch, "/api/v2/widget-"+name+"/one", token, json.RawMessage(body)))
		return response
	}
}
