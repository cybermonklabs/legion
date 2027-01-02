//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphertoken"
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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
// decode 400 INVALID_QUERY, and its handler never runs. Where Huma reads the query (HumaReads), it
// does so inside the handler, so those requests go to the server's own route, which answers a query
// that does not decode 400 INVALID_INPUT. Each request to a row that declares no as_of has an
// Idempotency-Key of its own: a write that demands a key refuses a request without one before Huma
// reads the query. A write to an issue's project refuses a daemon where the issue of the path stands
// in no project, before Huma reads the query too, so newAsOfRig stores the issue that each probe
// names, as a row: the server's work that follows an issue created by a request would write while the
// walk compares what is stored. It stores the person who asks too, since a person's first request
// records them. No recorder stands in for the handler of a write there, so the walk holds too that its
// requests stored nothing. Every row of kind answers runs its handler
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
	daemon, brokerTokens := asOfDaemon(t)
	server, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Register:  apptest.RegisterModules,
		TestHooks: true, Oidc: issuer.Verifier(t), ProjectRepositoryReaders: []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}},
		ExclusionRosterReaders: map[string]string{"x": apitest.ExclusionRosterService},
		BrokerTokens:           brokerTokens,
	})
	rig := newAsOfRig(t, database, daemon, issuer.MintAs(t, apitest.ProjectRepositoryReader))
	mounted := api.ServerMountedRoutesForTest(served)
	const (
		asOf    = "2026-01-02T03:04:05.123456789Z"
		wantCut = "2026-01-02T03:04:05.123456Z"
	)
	query := url.Values{core.AsOfParameterForTest: {asOf}}.Encode()
	malformed := []string{core.AsOfParameterForTest + "=" + asOf + "%", core.AsOfParameterForTest + "=%zz", core.AsOfParameterForTest + "=" + asOf + ";x"}

	walked, refused, undeclared, byHuma, answered := 0, 0, 0, 0, 0
	table := apptest.ReadOnlyTable()
	rows := core.RoutesAndEntries(table)
	visits := apptest.VisitsOfEntries(t, true, apptest.EveryRoute)
	for _, route := range rows {
		name := route.Method + " " + route.Pattern
		recorder := &apitest.CutRecorder{}
		route.Handler = recorder.Handler
		chain := api.ServerRouteHandlerForTest(served, route)

		if core.ApiRouteDecodedForTest(route) && !testserver.RowAnswersAsOf(route) {
			var reads http.Handler = chain
			if route.HumaReads {
				reads = server
				byHuma++
			}
			for _, fault := range rig.undeclaredFaults(reads, route, query, malformed, func() int { return len(recorder.Runs) }) {
				t.Error(fault)
			}
			undeclared++
			visits.Add(route)
			walked++
			continue
		}
		response := httptest.NewRecorder()
		chain.ServeHTTP(response, rig.probe(route, query))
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
				chain.ServeHTTP(refusedRaw, rig.probe(route, raw))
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
		chain.ServeHTTP(present, rig.probe(route, ""))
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
	t.Logf("walked the table's %d rows (test hooks in): %d refused as_of %s, %d refused it as a key they do not declare (%d of them read by Huma), %d ran their handler under the cut",
		walked, refused, contracts.DispatchAsOfNotServed, undeclared, byHuma, answered)
}

const asOfDaemonToken = "notice-daemon"

func asOfDaemon(t *testing.T) (*testserver.BrokerCaller, func(*store.Store) *ciphertoken.Verifier) {
	t.Helper()
	broker, daemon := ciphertokentest.NewStubBroker(t), testserver.NewBrokerCaller(t)
	broker.Says(asOfDaemonToken, testserver.LiveDaemonTokenOf(daemon.Jkt, "TEST"))
	return daemon, apitest.StubBrokerTokens(t, broker)
}

type asOfRig struct {
	t        *testing.T
	database *store.Store
	daemon   *testserver.BrokerCaller
	reader   string
}

func newAsOfRig(t *testing.T, database *store.Store, daemon *testserver.BrokerCaller, reader string) asOfRig {
	t.Helper()
	apitest.SeedPeople(t, database, "alice")
	issue := storetest.SeedIssues(t, database.Pool, "TEST", "example/test", 1)[0]
	if path := testserver.ReadOnlyProbePath("/issues/{key}"); path != "/issues/"+issue {
		t.Fatalf("a probe asks %s, and the issue stored for it is %s", path, issue)
	}
	return asOfRig{t, database, daemon, reader}
}

func (rig asOfRig) probe(route core.ApiRouteForTest, query string) *http.Request {
	if !probedAsDaemon(route) {
		return testserver.AsOfProbe(route, query, rig.reader)
	}
	request := rig.daemon.Presenting(rig.t, route.Method, testserver.ReadOnlyProbePath(route.Pattern), asOfDaemonToken, testserver.RouteProbeBodyValue(route))
	request.URL.RawQuery = query
	request.Header.Set(contracts.IdempotencyKeyHeader, apitest.ReadOnlyProbeKey)
	return request
}

func (rig asOfRig) stored() map[string]string {
	stored := apitest.DatabaseFingerprint(rig.t, rig.database)
	maps.DeleteFunc(stored, func(table, _ string) bool {
		return slices.Contains(besideKeyedWrites, table) || slices.Contains([]string{"agent_sessions", "text_trees", "route_roster", "event_horizon", "search_records"}, table)
	})
	return stored
}

func probedAsDaemon(route core.ApiRouteForTest) bool {
	switch route.Caller.Kind {
	case core.CallerNoticeDaemonForTest:
		return true
	case core.CallerReportSessionForTest, core.CallerReportDaemonForTest:
		return route.HumaReads
	}
	return false
}

func (rig asOfRig) undeclaredFaults(server http.Handler, route core.ApiRouteForTest, query string, malformed []string, runs func() int) []string {
	form, unread := core.ApiRouteRefusalFormForTest(route), apicode.InvalidQuery
	if route.HumaReads {
		unread = apicode.InvalidInput
	}
	want, _, _, _ := apirefusal.RenderCode(form, apicode.QueryKeyUnknown, 0)
	var faults []string
	var before map[string]string
	writes := route.HumaReads && route.Method != http.MethodGet
	if writes {
		before = rig.stored()
	}
	for index, sent := range append([]string{query}, malformed...) {
		if index == 1 {
			want, _, _, _ = apirefusal.RenderCode(form, unread, 0)
		}
		request, response := rig.probe(route, sent), httptest.NewRecorder()
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		server.ServeHTTP(response, request)
		if refusal := apitest.GateRefusalOf(response); runs() != 0 || response.Code != http.StatusBadRequest || refusal.Code != want {
			faults = append(faults, fmt.Sprintf("%s %s declares no as_of, and the query %q answered %d %s with %d handler runs, want 400 %s and none",
				route.Method, route.Pattern, sent, response.Code, strings.TrimSpace(response.Body.String()), runs(), want))
		}
	}
	if writes {
		after := rig.stored()
		for _, table := range slices.Sorted(maps.Keys(after)) {
			if after[table] != before[table] {
				faults = append(faults, fmt.Sprintf("%s %s declares no as_of, and the requests with one stored something in %s", route.Method, route.Pattern, table))
			}
		}
	}
	return faults
}

type scratchProbeBody struct {
	Actor struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
}

type scratchIssueWrite struct {
	Key  string `path:"key"`
	Body scratchProbeBody
}

type scratchWrite struct{ Body scratchProbeBody }

type scratchToday struct {
	Body struct {
		Day string `json:"day"`
	}
}

func scratchOperation[I any](method, path string, policy routing.Policy, hooks routing.Hooks, run func(context.Context) error) routing.Binding {
	today := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[I, scratchToday]{
		Huma: huma.Operation{Method: method, Path: path, Description: "Name the day."}, Policy: policy,
	})
	return routing.Bind(today, func(ctx context.Context, _ *I) (*scratchToday, error) { return &scratchToday{}, run(ctx) }, hooks)
}

// TestTheWalkFindsARouteThatPassesOverAsOf is the control of TestEveryRowThatDoesNotAnswerAsOfRefusesIt, with
// its probes: a route that refuses as_of has no fault, and one that answers as if the query held none has one
// for each request, and a write one more for what it stored. The decoder reads the query of the served read.
// Huma reads that of each new route: a read, three writes under an issue, which their daemon may send to its
// own project alone, of which one takes an Idempotency-Key, one demands it and one takes none, and a write
// whose body would name its project.
func TestTheWalkFindsARouteThatPassesOverAsOf(t *testing.T) {
	t.Parallel()
	const asOf = "as_of=2026-01-02T03:04:05Z"
	malformed := []string{asOf + "%", "as_of=%zz", asOf + ";x"}
	served := routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Kind: routing.KindSingleton,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	}
	read := served
	read.Versions, read.Refusals = routing.OnlyV2, []apicode.Refusal{
		{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
		{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
	}
	write := routing.Policy{
		Versions: read.Versions, Refusals: read.Refusals, Caller: routing.Caller{Kind: routing.CallerReportDaemon},
		Sight: routing.SightPath, Kind: routing.KindCollection, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
	}
	demandsKey, takesNoKey, namesProject := write, write, write
	demandsKey.RequiresRequestKey, takesNoKey.NoRequestKey = true, true
	namesProject.Caller, namesProject.Sight, namesProject.KeptAnswer = served.Caller, served.Sight, routing.KeptNoProject
	namesProject.Scope, namesProject.ProjectOf = routing.ScopeProjectInBody, routing.ProjectPathNone

	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `create table scratch_days (day text not null)`); err != nil {
		t.Fatal(err)
	}
	hooks := routing.Hooks{Project: func(ctx context.Context, path routing.PathValues) (project string, private bool, err error) {
		return core.IssueProject(ctx, database.Pool, path.PathValue("key"))
	}}
	var runs atomic.Int32
	reads := func(context.Context) error {
		runs.Add(1)
		return nil
	}
	stores := func(ctx context.Context) error {
		runs.Add(1)
		_, err := database.Pool.Exec(ctx, `insert into scratch_days values ('today')`)
		return err
	}
	planted := map[string]routing.Binding{
		"a served read":                 scratchOperation[struct{}](http.MethodGet, "/scratch/served", served, hooks, reads),
		"a new read":                    scratchOperation[struct{}](http.MethodGet, "/scratch/read", read, hooks, reads),
		"a new write that takes a key":  scratchOperation[scratchIssueWrite](http.MethodPost, "/issues/{key}/scratch-takes", write, hooks, stores),
		"a new write that demands one":  scratchOperation[scratchIssueWrite](http.MethodPost, "/issues/{key}/scratch-demands", demandsKey, hooks, stores),
		"a new write that takes no key": scratchOperation[scratchIssueWrite](http.MethodPost, "/issues/{key}/scratch-none", takesNoKey, hooks, stores),
		"a new write with its project":  scratchOperation[scratchWrite](http.MethodPost, "/scratch/written", namesProject, hooks, stores),
	}
	daemon, brokerTokens := asOfDaemon(t)
	server := apptest.New(t, apptest.WithDatabase(database), apptest.WithBrokerTokens(brokerTokens(database)),
		apptest.WithModule(apptest.Serving("scratch", slices.Collect(maps.Values(planted))...)))
	rig := newAsOfRig(t, database, daemon, "")
	passesOver := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.RawQuery = ""
		server.Mux.ServeHTTP(w, r)
	})
	for name, binding := range planted {
		t.Run(name, func(t *testing.T) {
			facts := binding.Facts()
			var route core.ApiRouteForTest
			for _, composed := range server.Composed {
				if composed.Key() == facts.Huma.Method+" /api/v2"+facts.Huma.Path {
					route = composed.Route.Route
				}
			}
			if byHuma := facts.Policy.Versions == routing.OnlyV2; route.HumaReads != byHuma || !core.ApiRouteDecodedForTest(route) {
				t.Fatalf("Huma reads the query of %q: %t, want %t, and a route that the walk sends an undeclared as_of", route.Pattern, route.HumaReads, byHuma)
			}
			runs.Store(0)
			if faults := rig.undeclaredFaults(server.Mux, route, asOf, malformed, func() int { return int(runs.Load()) }); len(faults) != 0 {
				t.Errorf("a route that refuses as_of has the faults %q", faults)
			}
			want := slices.Repeat([]string{" answered 200 "}, 1+len(malformed))
			if route.Method != http.MethodGet {
				want = append(want, " stored something in scratch_days")
			}
			faults := rig.undeclaredFaults(passesOver, route, asOf, malformed, func() int { return 0 })
			if !slices.EqualFunc(faults, want, strings.Contains) {
				t.Errorf("a route that passes over as_of has the faults %q, want one for each of %q", faults, want)
			}
		})
	}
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
