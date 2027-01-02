//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func asOfNotServedMessage(name string) string {
	return "as_of: " + name + " holds no history; it answers the present only"
}

// TestEveryGETRowNamesItsAsOfKind takes the as_of kind away from one route's declaration and holds
// register to refuse the table, naming that route, as it refuses a GET route stating no class.
// Register also refuses asOfCaller outside the two caller rows and asOfMemberReads outside the
// two mounts of the read of several records, which would otherwise answer a token's cut with the
// present; it refuses a route of kind answers whose class says nothing of what it answers at a
// cut (AtACut), and a route of another kind whose class says it, naming the route each time.
// Each refused table is installed through fresh registries (withRouteRegistry).
func TestEveryGETRowNamesItsAsOfKind(t *testing.T) {
	t.Parallel()
	t.Run("register refuses a GET row whose AsOf is unset, naming the row", func(t *testing.T) {
		if refusal := registerRefusal(t); refusal != "" {
			t.Fatalf("api.Register refused the read class as it stands: %s", refusal)
		}
		for _, row := range []string{"GET /api/v1/issues/{key}", "GET /api/v1/limits"} {
			t.Run(row, func(t *testing.T) {
				refusal := plantedRefusal(t, routeChange{row, func(route *core.RouteDeclForTest) {
					route.Read.AsOf = requestkit.AsOfUnsetForTest
					route.Read.AtACut = ""
				}})
				if !strings.Contains(refusal, "read class") || !strings.Contains(refusal, row+": ") || !strings.Contains(refusal, "AsOf") {
					t.Errorf("with %s's AsOf unset, api.Register refused %q, want a refusal of the read class naming the row and its AsOf", row, refusal)
				}
			})
		}
	})

	t.Run("register refuses a restricted kind on another row, an AtACut on a row of the wrong kind, and an answers row that states no absent fields", func(t *testing.T) {
		for _, row := range []struct {
			name   string
			row    string
			change func(*core.RouteDeclForTest)
			want   string
		}{
			{name: "asOfCaller on a row but whoami", row: "GET /api/v1/limits", change: func(route *core.RouteDeclForTest) { route.Read.AsOf = core.AsOfCallerForTest }, want: "asOfCaller"},
			{name: "asOfMemberReads on a row but reference-reads", row: "GET /api/v1/limits", change: func(route *core.RouteDeclForTest) { route.Read.AsOf = core.AsOfMemberReadsForTest }, want: "asOfMemberReads"},
			{name: "an answers row with no AtACut", row: "GET /api/v1/issues/{key}", change: func(route *core.RouteDeclForTest) { route.Read.AtACut = "" }, want: "AtACut"},
			{name: "an answers row with no AbsentFields", row: "GET /api/v1/issues/{key}", change: func(route *core.RouteDeclForTest) { route.AbsentFields = nil }, want: "AbsentFields"},
			{name: "a no-history row with an AtACut", row: "GET /api/v1/limits", change: func(route *core.RouteDeclForTest) { route.Read.AtACut = "At a cut the route answers the present." }, want: "AtACut"},
			{name: "the caller row with an AtACut", row: access.AsOfCallerRowForTest, change: func(route *core.RouteDeclForTest) { route.Read.AtACut = "At a cut the route answers the present." }, want: "AtACut"},
		} {
			t.Run(row.name, func(t *testing.T) {
				refusal := plantedRefusal(t, routeChange{row.row, row.change})
				if !strings.Contains(refusal, "read class") || !strings.Contains(refusal, row.row+": ") || !strings.Contains(refusal, row.want) {
					t.Errorf("with %s (%s), api.Register refused %q, want a refusal of the read class naming the row and %s", row.name, row.row, refusal, row.want)
				}
			})
		}
	})
}

// A read of several records keeps its kind in /api/v2, so only each member's own route decides
// whether it answers a read-only token's cut.
// If this test fails because it is brittle, delete it.
func TestV2AsOfPreservesMemberReads(t *testing.T) {
	t.Parallel()
	entry := core.ReadEntryForTest{Writes: core.ReadWritesNothingForTest, AsOf: core.AsOfMemberReadsForTest, WriteNote: "Each member runs its own route."}
	if got := core.V2AsOfForTest(entry); got != entry {
		t.Errorf("v2AsOf(%+v) = %+v, want the member-reads class unchanged", entry, got)
	}
	for _, name := range []string{requestkit.AsOfMemberReadsRowForTest, requestkit.AsOfMemberReadsV2RowForTest} {
		route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: strings.TrimPrefix(name, "GET "), Read: entry}})
		if refusals := api.ReadClassRefusalsForTest([]core.ApiRouteForTest{route}); len(refusals) != 0 {
			t.Fatalf("%s without an AtACut was refused: %v", name, refusals)
		}
		route.Read.AtACut = "At a cut the route answers the present."
		refusals := api.ReadClassRefusalsForTest([]core.ApiRouteForTest{route})
		if len(refusals) != 1 || !strings.Contains(refusals[0], name+": ") || !strings.Contains(refusals[0], "AtACut") {
			t.Errorf("%s with an AtACut was refused %v, want one refusal naming the row and AtACut", name, refusals)
		}
	}
}

func humaAsOfFaults(server http.Handler, probe func(query string) *http.Request, asOf string, malformed []string) []string {
	var faults []string
	for _, query := range append([]string{asOf}, malformed...) {
		want := apicode.InvalidInput
		if query == asOf {
			want = apicode.QueryKeyUnknown
		}
		request := probe(query)
		request.Header.Del(contracts.IdempotencyKeyHeader)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if refusal := apitest.GateRefusalOf(response); response.Code != http.StatusBadRequest || refusal.Code != want.Name() {
			faults = append(faults, fmt.Sprintf("the query %q answered %d %s, want 400 %s", query, response.Code, strings.TrimSpace(response.Body.String()), want.Name()))
		}
	}
	return faults
}

func TestARouteOfHumaThatTakesAsOfIsAFault(t *testing.T) {
	t.Parallel()
	refusals := []apicode.Refusal{
		{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
		{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
	}
	policy := routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightOwn, Kind: routing.KindReport,
		Versions: routing.OnlyV2, Refusals: refusals,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	}
	takes := policy
	takes.Read.AsOf, takes.Read.AtACut = routing.AsOfAnswers, "At a cut the read answers what it answers now."
	takes.AbsentFields = []absent.Field{}
	type answer struct{ Body struct{ Colour string } }
	set := routing.NewSet("scratch", routing.Policy{})
	refusing := routing.Declare(set, routing.Operation[struct{}, answer]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch-present", Description: "Read a colour."}, Policy: policy,
	})
	taking := routing.Declare(set, routing.Operation[struct{ routing.PastTime }, answer]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch-past", Description: "Read a colour at a past time."}, Policy: takes,
	})
	server := apptest.New(t, apptest.WithDatabase(storetest.Open(t)), apptest.WithSet(set), apptest.WithModule(apptest.Serving("scratch",
		routing.Bind(refusing, func(context.Context, *struct{}) (*answer, error) { return &answer{}, nil }, routing.Hooks{}),
		routing.Bind(taking, func(context.Context, *struct{ routing.PastTime }) (*answer, error) { return &answer{}, nil }, routing.Hooks{}),
	)))
	for path, want := range map[string][]string{"/scratch-present": nil, "/scratch-past": {" answered 200 ", `"code":"INVALID_AS_OF"`}} {
		faults := humaAsOfFaults(server.Mux, func(query string) *http.Request {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v2"+path+"?"+query, nil)
			request.Header.Set(identity.UserHeader, "alice")
			return request
		}, core.AsOfParameterForTest+"=2026-01-02T03:04:05Z", []string{core.AsOfParameterForTest + "=%zz"})
		if !slices.EqualFunc(faults, want, strings.Contains) {
			t.Errorf("%s: the faults are %q, want one for each of %q", path, faults, want)
		}
	}
}

// TestEveryRowThatDoesNotAnswerAsOfRefusesIt builds every row's own chain as register does
// (routeHandler), test hooks in, with the row's handler replaced by a recorder, and sends each a
// request with as_of, its probe body and a valid Idempotency-Key from a caller the row's own caller
// rule admits (asOfProbe; a rule that takes a proven daemon alone gets that daemon's own signed
// request). Every row that does not answer as_of, every method, answers 400
// AS_OF_NOT_SERVED naming the row, and its handler never runs. So does each request whose as_of
// pair does not decode (a % that escapes nothing, an escape that is no hex, a semicolon), which
// url.ParseQuery drops: such a row refuses every as_of, whatever its value. A row whose query the
// decoder reads (apiRoute.decoded) and that answers no past time declares no as_of: it answers as_of
// 400 QUERY_KEY_UNKNOWN, as it answers every key it does not declare, and a query that does not
// decode 400 INVALID_QUERY, and its handler never runs. Huma reads the query of some of these rows in
// the handler itself, so humaAsOfFaults asks the mounted server for them, without an Idempotency-Key,
// since two different queries under one key are refused for the key. Every row of kind answers runs its handler
// once, with the cut on its context, rounded down to the microsecond; sent again with no as_of, it
// runs its handler with no cut. The test identity records the person it resolves, a write, and the
// cut decorator refuses every write under a cut, so a row whose caller rule implies a scope
// (GET /api/v1/inbox) runs its handler only when the caller gate resolved the caller before the
// as_of gate put the cut on the context. Each row is counted once its assertions have run, and the
// count is held to the rows the registered server mounts at both versions, so a walk that skipped a
// row fails.
func TestEveryRowThatDoesNotAnswerAsOfRefusesIt(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	const daemonToken = "notice-daemon"
	broker, daemon := ciphertokentest.NewStubBroker(t), testserver.NewBrokerCaller(t)
	broker.Says(daemonToken, testserver.LiveDaemonTokenOf(daemon.Jkt, "TEST"))
	server, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Register:  apptest.RegisterModules,
		TestHooks: true, Oidc: issuer.Verifier(t), ProjectRepositoryReaders: []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}},
		ExclusionRosterReaders: map[string]string{"x": apitest.ExclusionRosterService},
		BrokerTokens:           apitest.StubBrokerTokens(t, broker),
	})
	reader := issuer.MintAs(t, apitest.ProjectRepositoryReader)
	apitest.CreateTestProject(t, server, "TEST")
	issue := apitest.CreateIssue(t, server, map[string]any{"project": "TEST", "title": "The issue of the daemon's probes"}, "alice").Key
	probeOf := func(route core.ApiRouteForTest, query string) *http.Request {
		if route.Caller.Kind != core.CallerNoticeDaemonForTest && route.Caller.Kind != core.CallerIssuePlanForTest {
			return testserver.AsOfProbe(route, query, reader)
		}
		body := testserver.RouteProbeBodyValue(route)
		if route.Caller.Kind == core.CallerIssuePlanForTest {
			body = json.RawMessage(testserver.RouteProbeBodyAs(route, "legion-daemon:TEST"))
		}
		request := daemon.Presenting(t, route.Method, testserver.ReadOnlyProbePath(route.Pattern), daemonToken, body)
		request.URL.RawQuery = query
		request.SetPathValue("key", issue)
		request.Header.Set(contracts.IdempotencyKeyHeader, apitest.ReadOnlyProbeKey)
		return request
	}
	mounted := api.ServerMountedRoutesForTest(served)
	const (
		asOf    = "2026-01-02T03:04:05.123456789Z"
		wantCut = "2026-01-02T03:04:05.123456Z"
	)
	query := url.Values{core.AsOfParameterForTest: {asOf}}.Encode()
	malformed := []string{core.AsOfParameterForTest + "=" + asOf + "%", core.AsOfParameterForTest + "=%zz", core.AsOfParameterForTest + "=" + asOf + ";x"}

	walked, refused, undeclared, answered := 0, 0, 0, 0
	table := apptest.ReadOnlyTable()
	rows := core.RoutesAndEntries(table)
	visits := apptest.VisitsOfEntries(t, true, apptest.EveryRoute)
	for _, route := range rows {
		name := route.Method + " " + route.Pattern
		if route.HumaReads && !testserver.RowAnswersAsOf(route) {
			for _, fault := range humaAsOfFaults(server, func(query string) *http.Request { return probeOf(route, query) }, query, malformed) {
				t.Errorf("%s declares no as_of, and %s", name, fault)
			}
			undeclared++
			visits.Add(route)
			walked++
			continue
		}
		recorder := &apitest.CutRecorder{}
		route.Handler = recorder.Handler
		chain := api.ServerRouteHandlerForTest(served, route)

		response := httptest.NewRecorder()
		chain.ServeHTTP(response, probeOf(route, query))
		if core.ApiRouteDecodedForTest(route) && !testserver.RowAnswersAsOf(route) {
			unknownKey, _, _, _ := apirefusal.RenderCode(core.ApiRouteRefusalFormForTest(route), apicode.QueryKeyUnknown, 0)
			invalidQuery, _, _, _ := apirefusal.RenderCode(core.ApiRouteRefusalFormForTest(route), apicode.InvalidQuery, 0)
			if refusal := apitest.GateRefusalOf(response); len(recorder.Runs) != 0 || response.Code != http.StatusBadRequest || refusal.Code != unknownKey {
				t.Errorf("%s declares no as_of, and a request with as_of answered %d %s with %d handler runs, want 400 %s and none",
					name, response.Code, strings.TrimSpace(response.Body.String()), len(recorder.Runs), unknownKey)
			}
			for _, raw := range malformed {
				refusedRaw := httptest.NewRecorder()
				chain.ServeHTTP(refusedRaw, probeOf(route, raw))
				if refusal := apitest.GateRefusalOf(refusedRaw); len(recorder.Runs) != 0 || refusedRaw.Code != http.StatusBadRequest || refusal.Code != invalidQuery {
					t.Errorf("%s declares no as_of, and the query %q answered %d %s with %d handler runs, want 400 %s and none",
						name, raw, refusedRaw.Code, strings.TrimSpace(refusedRaw.Body.String()), len(recorder.Runs), invalidQuery)
				}
			}
			undeclared++
			visits.Add(route)
			walked++
			continue
		}
		if !testserver.RowAnswersAsOf(route) {
			refusal := apitest.GateRefusalOf(response)
			if len(recorder.Runs) != 0 {
				t.Errorf("%s holds no history, and its handler ran %d times for a request with as_of, want none", name, len(recorder.Runs))
			}
			if response.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || refusal.Error != asOfNotServedMessage(name) {
				t.Errorf("%s answered a request with as_of %d %s, want 400 %s %q",
					name, response.Code, strings.TrimSpace(response.Body.String()), contracts.DispatchAsOfNotServed, asOfNotServedMessage(name))
			}
			for _, raw := range malformed {
				refusedRaw := httptest.NewRecorder()
				chain.ServeHTTP(refusedRaw, probeOf(route, raw))
				refusal := apitest.GateRefusalOf(refusedRaw)
				if len(recorder.Runs) != 0 || refusedRaw.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || refusal.Error != asOfNotServedMessage(name) {
					t.Errorf("%s holds no history, and the query %q answered %d %s with %d handler runs, want 400 %s %q and none",
						name, raw, refusedRaw.Code, strings.TrimSpace(refusedRaw.Body.String()), len(recorder.Runs), contracts.DispatchAsOfNotServed, asOfNotServedMessage(name))
				}
			}
			refused++
			visits.Add(route)
			walked++
			continue
		}
		if response.Code != http.StatusNoContent || !slices.Equal(recorder.Runs, []string{wantCut}) {
			t.Errorf("%s answers as_of, and a request with as_of=%s answered %d %s with its handler's runs seeing the cuts %q, want one run under the cut %s",
				name, asOf, response.Code, strings.TrimSpace(response.Body.String()), recorder.Runs, wantCut)
		}
		recorder.Runs = nil
		present := httptest.NewRecorder()
		chain.ServeHTTP(present, probeOf(route, ""))
		if present.Code != http.StatusNoContent || !slices.Equal(recorder.Runs, []string{""}) {
			t.Errorf("%s answers as_of, and a request with none answered %d %s with its handler's runs seeing the cuts %q, want one run with no cut",
				name, present.Code, strings.TrimSpace(present.Body.String()), recorder.Runs)
		}
		answered++
		visits.Add(route)
		walked++
	}
	if walked == 0 || walked != len(rows) || len(table) != mounted {
		t.Fatalf("walked %d of %d rows of %d routes, want every one of the %d routes the server mounts", walked, len(rows), len(table), mounted)
	}
	t.Logf("walked the table's %d rows (test hooks in): %d refused as_of %s, %d refused it as a key they do not declare, %d ran their handler under the cut",
		walked, refused, contracts.DispatchAsOfNotServed, undeclared, answered)
}

// TestAnAnswersRowRefusesAMalformedOrFutureAsOf sends an answers row's own chain (routeHandler),
// its handler replaced by a recorder, each as_of below. A value that is not a time, a date alone,
// a comma before the fraction of a second, a time before the year 1 in UTC, an as_of given twice
// (the same time both times) and a time one second after the database's now() each answer 400
// INVALID_AS_OF naming as_of, and the handler never runs. So does a query whose as_of pair does
// not decode, which url.ParseQuery drops: a % that escapes nothing, an escape that is no hex and
// a semicolon. A time with nine fractional digits is taken rounded down to the microsecond, never
// up into the next second, and the handler runs under that cut.
func TestAnAnswersRowRefusesAMalformedOrFutureAsOf(t *testing.T) {
	t.Parallel()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	const name = "GET /api/v1/issues/{key}"
	var route core.ApiRouteForTest
	for _, row := range apptest.ReadOnlyTable() {
		if row.Method+" "+row.Pattern == name {
			route = row
		}
	}
	if route.Handler == nil {
		t.Fatalf("the table mounts no row %s", name)
	}
	past := testserver.DatabaseNow(t, database.Pool).Add(-time.Hour).UTC().Truncate(time.Second)
	pastText := past.Format(time.RFC3339)
	send := func(query string) (*httptest.ResponseRecorder, *apitest.CutRecorder) {
		recorder := &apitest.CutRecorder{}
		route.Handler = recorder.Handler
		response := httptest.NewRecorder()
		api.ServerRouteHandlerForTest(served, route).ServeHTTP(response, testserver.AsOfProbe(route, query, ""))
		return response, recorder
	}
	requireRefused := func(t *testing.T, query string, response *httptest.ResponseRecorder, recorder *apitest.CutRecorder) {
		t.Helper()
		refusal := apitest.GateRefusalOf(response)
		if len(recorder.Runs) != 0 {
			t.Errorf("the query %q ran the handler %d times, want none", query, len(recorder.Runs))
		}
		if response.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchInvalidAsOf || !strings.Contains(refusal.Error, core.AsOfParameterForTest) {
			t.Errorf("the query %q answered %d %s, want 400 %s naming as_of",
				query, response.Code, strings.TrimSpace(response.Body.String()), contracts.DispatchInvalidAsOf)
		}
	}
	for _, row := range []struct {
		name    string
		values  []string
		query   string
		wantCut string
	}{
		{name: "not a time", values: []string{"yesterday"}},
		{name: "a date alone", values: []string{past.Format(time.DateOnly)}},
		{name: "two values", values: []string{pastText, pastText}},
		{name: "a comma before the fraction of a second", values: []string{past.Format("2006-01-02T15:04:05") + ",5Z"}},
		{name: "the year 0", values: []string{"0000-06-01T00:00:00Z"}},
		{name: "an offset that puts the time in the year 0 in UTC", values: []string{"0001-01-01T00:00:00+01:00"}},
		{name: "a percent sign that escapes nothing", query: core.AsOfParameterForTest + "=" + pastText + "%"},
		{name: "an escape that is no hex", query: core.AsOfParameterForTest + "=%zz"},
		{name: "a semicolon", query: core.AsOfParameterForTest + "=" + pastText + ";x"},
		{
			name:    "nine fractional digits, taken rounded down",
			values:  []string{past.Format("2006-01-02T15:04:05") + ".999999999Z"},
			wantCut: past.Format("2006-01-02T15:04:05") + ".999999Z",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			query := row.query
			if query == "" {
				query = url.Values{core.AsOfParameterForTest: row.values}.Encode()
			}
			response, recorder := send(query)
			if row.wantCut != "" {
				if response.Code != http.StatusNoContent || !slices.Equal(recorder.Runs, []string{row.wantCut}) {
					t.Fatalf("the query %q answered %d %s with its handler's runs seeing the cuts %q, want one run under the cut %s",
						query, response.Code, strings.TrimSpace(response.Body.String()), recorder.Runs, row.wantCut)
				}
				return
			}
			requireRefused(t, query, response, recorder)
		})
	}
	t.Run("one second after the database's now", func(t *testing.T) {
		testwait.Until(t, "the gate to read an as_of one second after the database's now() while it is still later "+
			"than its own now() (the last attempt)", func() (string, bool) {
			sent := testserver.DatabaseNow(t, database.Pool).Add(time.Second)
			query := url.Values{core.AsOfParameterForTest: {sent.UTC().Format(time.RFC3339Nano)}}.Encode()
			response, recorder := send(query)
			if len(recorder.Runs) != 0 {
				if now := testserver.DatabaseNow(t, database.Pool); !now.Before(sent) {
					late := fmt.Sprintf("the query %q ran the handler, and the database's now() read after it, %s, is at or past the as_of sent",
						query, now.UTC().Format(time.RFC3339Nano))
					t.Logf("%s: the attempt proves nothing; sending again", late)
					return late, false
				}
			}
			requireRefused(t, query, response, recorder)
			return query, true
		})
	})
}
