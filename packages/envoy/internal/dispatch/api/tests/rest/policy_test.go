//go:build testhooks

package rest_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestAModuleDefaultSetsNoFactOnlyADeclarationStates: Register refuses a table whose module's
// default policy decides who its routes admit, or whether register keys them, naming the module
// and each such field; a default that sets only facts a default may fill mounts. Each table is
// the package's own declarations in fresh registries, with v1legacy's defaults set.
func TestAModuleDefaultSetsNoFactOnlyADeclarationStates(t *testing.T) {
	t.Parallel()
	withDefaults := func(defaults core.Policy) core.RouteRegistriesForTest {
		registries := testserver.WithRouteRegistry(core.RouteRegistriesDeclarationsForTest(core.PackageRegistriesForTest()))
		(*core.RouteRegistryDefaultsForTest(core.RouteRegistriesV1LegacyForTest(&registries))) = defaults
		return registries
	}
	refusal := testserver.RegisterRefusalOf(t, withDefaults(core.Policy{
		Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Sight: core.SightOpenOnlyForTest, OwnerRules: []store.OwnerRule{store.OwnerWalksIssueTree},
		NoRequestKey: true, VariesOnAsks: true, Freshness: 1,
		Delegation: core.DelegationResolveForTest, DelegationState: "resolved", DelegationRead: true, HidesRow: core.MissingRowV1ForTest,
	}))
	for _, field := range []string{"Caller", "Sight", "OwnerRules", "NoRequestKey", "Delegation", "DelegationState", "DelegationRead", "HidesRow"} {
		if want := "module v1legacy: its default policy sets " + field + ", which only a route's own declaration states"; !strings.Contains(refusal, want) {
			t.Errorf("Register refused a default setting operation-only fields with %q, want it to name %q", refusal, want)
		}
	}
	for _, field := range []string{"VariesOnAsks", "Freshness"} {
		if strings.Contains(refusal, "sets "+field) {
			t.Errorf("Register refused %s, a fact a default may fill: %q", field, refusal)
		}
	}
	if refusal := testserver.RegisterRefusalOf(t, withDefaults(core.Policy{VariesOnAsks: true, Freshness: 1})); refusal != "" {
		t.Errorf("Register refused a default setting only VariesOnAsks and Freshness: %q", refusal)
	}
}

// TestTheStatusChangeAndAnswersLatencyComeFromPolicy: the chain adds the status-change refusal
// form and times the answers read by the route's policy, whatever the route is named. A made-up
// row that states StatusChangeForm answers its handler's refusal with changed:[] as its last
// member, and the same row without it answers the refusal as written; a made-up row that states
// AnswersLatency is timed into the server's Latency, and the same row without it is not. The
// status change states its form, both answers reads state their timing, and no other route of the
// table states either.
func TestTheStatusChangeAndAnswersLatencyComeFromPolicy(t *testing.T) {
	t.Parallel()
	_, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.New(time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC))})
	var timed atomic.Int32
	deps.AnswersLatency = sessionanswers.NewLatency(func() time.Time {
		timed.Add(1)
		return time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	})
	served := api.RegisterForTest(http.NewServeMux(), t.Context(), deps)
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })

	refusingRow := func(statusChangeForm, answersLatency bool) core.ApiRouteForTest {
		row := testserver.MadeUpRow()
		row.Caller = core.CallerRuleForTest{Kind: core.CallerNoneForTest}
		row.Read = core.ReadEntryForTest{Writes: core.ReadWritesNothingForTest, AsOf: core.AsOfNoHistoryForTest}
		row.StatusChangeForm, row.AnswersLatency = statusChangeForm, answersLatency
		row.Handler = func(w http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(w, http.StatusBadRequest, map[string]string{"code": "WIDGET_INPUT", "error": "the widget is not one"})
		}
		return api.MountRowForTest(row)[1]
	}
	answer := func(route core.ApiRouteForTest) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		api.ServerRouteHandlerForTest(served, route).ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), route.Method, route.Pattern, nil))
		return response
	}
	for _, form := range []bool{true, false} {
		response := answer(refusingRow(form, false))
		if carries := strings.HasSuffix(strings.TrimSpace(response.Body.String()), `"changed":[]}`); response.Code != http.StatusBadRequest || carries != form {
			t.Errorf("a made-up row stating StatusChangeForm %v answered %d %s, want 400 with changed:[] %v",
				form, response.Code, response.Body.String(), form)
		}
	}
	for _, latency := range []bool{true, false} {
		before := timed.Load()
		answer(refusingRow(false, latency))
		if read := timed.Load() != before; read != latency {
			t.Errorf("a made-up row stating AnswersLatency %v was timed %v, want %v", latency, read, latency)
		}
	}

	var forms, timedRoutes []string
	for _, route := range api.ServerRoutesForTest(served) {
		name := route.Method + " " + route.Pattern
		if route.StatusChangeForm {
			forms = append(forms, name)
		}
		if route.AnswersLatency {
			timedRoutes = append(timedRoutes, name)
		}
	}
	if want := []string{"POST /api/v1/issues/{key}/status-change"}; !slices.Equal(forms, want) {
		t.Errorf("the routes stating StatusChangeForm are %q, want %q", forms, want)
	}
	slices.Sort(timedRoutes)
	if want := []string{"GET /api/v1/agents/{session_id}/answers", "GET /api/v2/agents/{session_id}/answers"}; !slices.Equal(timedRoutes, want) {
		t.Errorf("the routes stating AnswersLatency are %q, want %q", timedRoutes, want)
	}
}

// TestTheLiveSocketRefusesACutByItsPolicy: the limited-token gate refuses a credential that carries
// a cut on a route whose policy refuses one (RefusesCut), whatever the route is named, and the live
// socket's route states it. A made-up read of kind answers that states RefusesCut answers a token
// cut an hour ago 403 AS_OF_TOKEN_NOT_SERVED, naming the cut, and runs nothing; the same read
// without it runs its handler at the cut.
func TestTheLiveSocketRefusesACutByItsPolicy(t *testing.T) {
	t.Parallel()
	if socket := core.SocketRouteForTest(core.LiveSocketPatternForTest); !socket.RefusesCut || socket.Method+" "+socket.Pattern != "GET /ws/live" {
		t.Fatalf("the live socket passes the gate %s %s refusing a cut %v, want GET /ws/live refusing it", socket.Method, socket.Pattern, socket.RefusesCut)
	}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	caller := testserver.NewBrokerCaller(t)
	cut := asof.CutAt(apitest.DatabaseClock(t, rig.Database).Add(-time.Hour))
	const token = "a-cut-token-on-a-route-that-refuses-cuts"
	testserver.SayCutToken(t, rig, caller, token, cut)
	for _, refuses := range []bool{true, false} {
		row := testserver.MadeUpRow()
		row.Read = core.ReadEntryForTest{Writes: core.ReadWritesNothingForTest, AsOf: core.AsOfAnswersForTest, AtACut: "At a cut the widgets answer what they were then."}
		row.RefusesCut = refuses
		route := api.MountRowForTest(row)[1]
		recorder := &apitest.CutRecorder{}
		route.Handler = recorder.Handler
		response := httptest.NewRecorder()
		api.ServerRouteHandlerForTest(rig.Served, route).ServeHTTP(response, caller.Presenting(t, route.Method, route.Pattern, token, nil))
		if refuses {
			if why := apitest.NotTheGatesRefusal(response, contracts.DispatchAsOfTokenNotServed, core.CutTextForTest(cut.Time())); why != "" || len(recorder.Runs) != 0 {
				t.Errorf("a read stating RefusesCut %s and ran its handler %d times, want the gate's 403 and no run", why, len(recorder.Runs))
			}
			continue
		}
		if response.Code != http.StatusNoContent || !slices.Equal(recorder.Runs, []string{cut.String()}) {
			t.Errorf("a read stating no RefusesCut answered %d %s with its handler's cuts %q, want 204 and one run at %s",
				response.Code, response.Body.String(), recorder.Runs, cut)
		}
	}
}
