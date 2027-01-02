//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// cutTokenRoutes are one route of each API version and one case of a route with cases. What a cut
// token's as_of does is decided once, before any route's handler.
var cutTokenRoutes = []string{"GET /api/v1/issues/{key}/comments", "GET /api/v2/me/inbox", testserver.MadeUpReadingOfAnIssue}

// aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends sends a cut token with seven forms of as_of to
// cutTokenRoutes, a case at the address of its route. It holds every other route of kind answers to
// a read in the harness, whose test reads each with a cut token.
func aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t *testing.T, routes []core.ApiRouteForTest) {
	rig := testserver.NewTracedAsOfRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	world := testserver.SeedAsOfWorld(t, rig.Handler, rig.Database)
	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	world.WriteAfterTheCut(t, rig.Database, rig.Handler)
	rig.Settle(t)
	apitest.FillTextVersionsPast(t, rig.Database, cut)
	later := rig.Cut(t)
	earlier := asof.CutAt(cut.Time().Add(-time.Hour))

	callers := rig.Callers(t)
	token := rig.CutCaller(t, cut)
	held := slices.IndexFunc(callers, func(caller apitest.AsOfReader) bool { return caller.Login == token.Login })
	if held < 0 {
		t.Fatalf("no caller of the harness names %s, the person the cut token names", token.Login)
	}
	reference := callers[held]
	t.Logf("the cut is %s; the token's as_of is none, %s, %s and %q", cut, earlier, later, apitest.MalformedAsOf)

	rows := map[string]testserver.AsOfRow{}
	for _, row := range append(slices.Clone(testserver.AsOfEqualityRows), testserver.MadeUpAsOfRow) {
		rows[row.Route] = row
	}
	sent := 0
	visits := apptest.VisitsOfEntries(t, true, testserver.RowAnswersAsOf)
	for _, route := range core.RoutesAndEntries(routes) {
		if !testserver.RowAnswersAsOf(route) {
			continue
		}
		name := apptest.RouteName(route)
		visits.Add(route)
		row, held := rows[name]
		if !held {
			t.Errorf("%s answers as_of, and the harness holds no read of it", name)
			continue
		}
		if !slices.Contains(cutTokenRoutes, name) {
			continue
		}
		sent++
		t.Run(name, func(t *testing.T) {
			reads := row.ReadsAt(t, routes, world)
			if len(reads) == 0 {
				t.Fatal("the harness's row holds no read")
			}
			for _, read := range reads {
				want := rig.Read(t, reference, testserver.WithAsOf(t, read.Target, cut), false)
				if problem := answeredAsOfTheCut(read, want, cut); problem != "" {
					t.Fatalf("%s as %s, %s with as_of at the cut: %s", name, reference.Name, read.Target, problem)
				}
				for _, form := range []struct{ name, target string }{
					{"no as_of", read.Target},
					{"an as_of before the cut", testserver.WithAsOf(t, read.Target, earlier)},
					{"an as_of after the cut", testserver.WithAsOf(t, read.Target, later)},
					{"an as_of that is no time", testserver.WithAsOfValue(t, read.Target, apitest.MalformedAsOf)},
					{"an as_of sent twice", withRawPair(read.Target, "as_of=now&as%5Fof=then")},
					{"an as_of that does not decode", withRawPair(read.Target, "as_of=%zz")},
					{"an as_of that holds a semicolon", withRawPair(read.Target, "as_of="+later.String()+";x")},
				} {
					got := rig.Read(t, token, form.target, false)
					if difference := cutTokenAnswerDifference(want, got); difference != "" {
						t.Errorf("%s as %s with %s (%s): %s", name, token.Name, form.name, form.target, difference)
					}
				}
			}
		})
	}
	if sent != len(cutTokenRoutes) {
		t.Fatalf("the token was sent to %d routes of kind asOfAnswers, want each of %v", sent, cutTokenRoutes)
	}
}

func withRawPair(target, pair string) string {
	if strings.Contains(target, "?") {
		return target + "&" + pair
	}
	return target + "?" + pair
}

func answeredAsOfTheCut(read apitest.AsOfRead, want apitest.AsOfAnswer, cut asof.Cut) string {
	switch {
	case read.Removed || read.Missing:
		if want.Status != http.StatusNotFound {
			return fmt.Sprintf("answered %d %s, want 404", want.Status, apitest.AbbreviateAnswer(want.Body))
		}
	case want.Status != http.StatusOK:
		return fmt.Sprintf("answered %d %s, want 200", want.Status, apitest.AbbreviateAnswer(want.Body))
	case want.Header.Get(contracts.DispatchAsOfHeader) != cut.String():
		return fmt.Sprintf("its %s header is %q, want the cut %s", contracts.DispatchAsOfHeader, want.Header.Get(contracts.DispatchAsOfHeader), cut)
	}
	return ""
}

func cutTokenAnswerDifference(want, got apitest.AsOfAnswer) string {
	if got.Status != want.Status {
		return fmt.Sprintf("answered %d %s, and as_of at the cut answered %d", got.Status, apitest.AbbreviateAnswer(got.Body), want.Status)
	}
	for _, header := range []string{contracts.DispatchAsOfHeader, contracts.DispatchAsOfAbsentHeader} {
		if gotValue, wantValue := got.Header.Get(header), want.Header.Get(header); gotValue != wantValue {
			return fmt.Sprintf("its %s header is %q, and as_of at the cut's is %q", header, gotValue, wantValue)
		}
	}
	wantDoc, wantErr := apitest.DecodeAsOfBody(want.Body)
	gotDoc, gotErr := apitest.DecodeAsOfBody(got.Body)
	if wantErr != nil || gotErr != nil {
		if string(got.Body) != string(want.Body) {
			return fmt.Sprintf("its body is %s, and as_of at the cut's is %s", apitest.AbbreviateAnswer(got.Body), apitest.AbbreviateAnswer(want.Body))
		}
		return ""
	}
	apitest.DropFreshSearchMembers(wantDoc, gotDoc)
	if difference, found := apitest.FirstDifference("", wantDoc, gotDoc); found {
		return difference
	}
	return ""
}

const (
	cutHostedCI          = "a hosted CI route"
	cutNoRead            = "no read"
	cutLacksAScope       = "answers as_of, and the token lacks a scope"
	cutAnswersAsOf       = "answers as_of"
	cutAnswersThePresent = "answers the present"
	cutReadsOfAMember    = "the reads of a member"
	cutNamesTheCaller    = "names the caller"
	cutHoldsNoPast       = "holds no past answer"
)

func cutClassOf(credential *model.Credential, route core.ApiRouteForTest) string {
	name, entry := route.Method+" "+route.Pattern, route.Read
	switch {
	case route.Caller.Kind == core.CallerHostedCI:
		return cutHostedCI
	case !route.CallerIntrospection && (route.Method != http.MethodGet || entry.Writes != core.ReadWritesNothingForTest):
		return cutNoRead
	case entry.AsOf == core.AsOfAnswersForTest && missingCallerScope(credential, route) != "":
		return cutLacksAScope
	case entry.AsOf == core.AsOfAnswersForTest:
		return cutAnswersAsOf
	case name == requestkit.AsOfMemberReadsRowForTest || name == requestkit.AsOfMemberReadsV2RowForTest:
		return cutReadsOfAMember
	case route.CallerIntrospection:
		return cutAnswersThePresent
	case name == access.AsOfCallerRowForTest || name == requestkit.AsOfCallerV2RowForTest:
		return cutNamesTheCaller
	default:
		return cutHoldsNoPast
	}
}

func missingCallerScope(credential *model.Credential, route core.ApiRouteForTest) string {
	for _, scope := range requestkit.CallerRuleScopesForTest(route.Caller) {
		if !credential.Holds(scope) {
			return scope
		}
	}
	return ""
}

func TestEveryReadRowThatHoldsNoPastAnswerRefusesACutToken(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, Register: apptest.RegisterModules})
	caller := testserver.NewBrokerCaller(t)
	clock := apitest.DatabaseClock(t, rig.Database)
	cut := asof.CutAt(clock.Add(-time.Hour))
	const token = "a-cut-token-walking-the-table"
	credential := testserver.SayCutToken(t, rig, caller, token, cut)
	table := apptest.ReadOnlyTable()
	if mounted := api.ServerMountedRoutesForTest(rig.Served); len(table) != mounted {
		t.Fatalf("the table holds %d routes, want every one of the %d the server mounts", len(table), mounted)
	}
	table = core.RoutesAndEntries(table)
	// The chain that every row shares answers a cut token, so one row of each class and API version
	// stands for its class under each as_of that the token may send.
	samples := map[string]core.ApiRouteForTest{}
	for _, route := range table {
		class := fmt.Sprintf("%s on /api/v%d", cutClassOf(credential, route), route.Version)
		if _, held := samples[class]; !held {
			samples[class] = route
		}
	}

	for _, pass := range []struct{ name, asOf string }{
		{name: "no as_of"},
		{name: "an as_of after the cut", asOf: cut.Time().Add(30 * time.Minute).Format(time.RFC3339Nano)},
		{name: "an as_of after the database's now", asOf: clock.Add(time.Hour).Format(time.RFC3339Nano)},
		{name: "an as_of that is no time", asOf: apitest.MalformedAsOf},
	} {
		t.Run(pass.name, func(t *testing.T) {
			query, rows, want := "", table, len(table)
			if pass.asOf != "" {
				query = "?" + url.Values{core.AsOfParameterForTest: {pass.asOf}}.Encode()
				rows, want = slices.Collect(maps.Values(samples)), len(samples)
			}
			walked, answered, present, refused, readOnly, scopes, undeclared, hosted := 0, 0, 0, 0, 0, 0, 0, 0
			for _, route := range rows {
				name := route.Method + " " + route.Pattern
				recorder := &apitest.CutRecorder{}
				route.Handler = recorder.Handler
				if name == access.AsOfCallerRowForTest || name == requestkit.AsOfCallerV2RowForTest {
					own := api.ServerWhoamiFuncForTest(rig.Served)
					if name == requestkit.AsOfCallerV2RowForTest {
						own = api.ServerGetMeV2FuncForTest(rig.Served)
					}
					route.Handler = func(w http.ResponseWriter, r *http.Request) {
						recorder.Runs = append(recorder.Runs, "")
						if seen, carried := asof.CutFrom(r.Context()); carried {
							recorder.Runs[len(recorder.Runs)-1] = seen.String()
						}
						own(w, r)
					}
				}
				request := caller.Presenting(t, route.Method, testserver.ReadOnlyProbePath(route.Pattern)+query, token, testserver.RouteProbePayload(route))
				request.Header.Set(contracts.IdempotencyKeyHeader, apitest.ReadOnlyProbeKey)
				response := httptest.NewRecorder()
				api.ServerRouteHandlerForTest(rig.Served, route).ServeHTTP(response, request)

				switch class := cutClassOf(credential, route); {
				case class == cutHostedCI:
					if len(recorder.Runs) != 0 {
						t.Errorf("%s is a hosted CI route, and its handler ran %d times, want none", name, len(recorder.Runs))
					}
					if why := apitest.NotTheHostedCIResolversRefusal(response); why != "" {
						t.Errorf("%s %s, want the hosted CI resolver's refusal, since a hosted CI route reads a GitHub-hosted job's Actions OIDC token alone", name, why)
					}
					hosted++
				case class == cutNoRead:
					if len(recorder.Runs) != 0 {
						t.Errorf("%s is no read, and its handler ran %d times, want none", name, len(recorder.Runs))
					}
					if why := apitest.NotTheGatesRefusal(response, contracts.DispatchReadOnlyToken, ""); why != "" {
						t.Errorf("%s %s, want 403 %s", name, why, contracts.DispatchReadOnlyToken)
					}
					readOnly++
				case class == cutLacksAScope:
					if refusal := apitest.GateRefusalOf(response); len(recorder.Runs) != 0 || response.Code != http.StatusForbidden || refusal.Code != apitest.ReadWalkScopeCode {
						t.Errorf("%s ran its handler %d times and answered %d %s, want its scopes' 403 %s (%s) and no handler",
							name, len(recorder.Runs), response.Code, strings.TrimSpace(response.Body.String()), apitest.ReadWalkScopeCode, missingCallerScope(credential, route))
					}
					scopes++
				case class == cutAnswersAsOf:
					if response.Code != http.StatusNoContent || !slices.Equal(recorder.Runs, []string{cut.String()}) {
						t.Errorf("%s answers as_of, and answered %d %s with its handler's runs seeing the cuts %q, want one run under the token's cut %s",
							name, response.Code, strings.TrimSpace(response.Body.String()), recorder.Runs, cut)
					}
					if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
						t.Errorf("%s answers as_of, and its %s header is %q, want the token's cut %s", name, contracts.DispatchAsOfHeader, named, cut)
					}
					answered++
				case pass.asOf != "" && (class == cutAnswersThePresent || class == cutReadsOfAMember || name == requestkit.AsOfCallerV2RowForTest):
					unknownKey := apicode.QueryKeyUnknown.Name()
					if refusal := apitest.GateRefusalOf(response); len(recorder.Runs) != 0 || response.Code != http.StatusBadRequest || refusal.Code != unknownKey {
						t.Errorf("%s declares no as_of, and answered %d %s with %d handler runs, want 400 %s and none",
							name, response.Code, strings.TrimSpace(response.Body.String()), len(recorder.Runs), unknownKey)
					}
					undeclared++
				case class == cutAnswersThePresent || class == cutReadsOfAMember:
					if response.Code != http.StatusNoContent || !slices.Equal(recorder.Runs, []string{""}) ||
						response.Header().Get(contracts.DispatchAsOfHeader) != "" {
						t.Errorf("%s answered %d %s with its handler's runs seeing the cuts %q and %s header %q, want one run with no cut or header and 204",
							name, response.Code, strings.TrimSpace(response.Body.String()), recorder.Runs,
							contracts.DispatchAsOfHeader, response.Header().Get(contracts.DispatchAsOfHeader))
					}
					present++
				case class == cutNamesTheCaller:
					var answer struct {
						Cut *string `json:"cut"`
					}
					if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK ||
						answer.Cut == nil || *answer.Cut != core.CutTextForTest(cut.Time()) || !slices.Equal(recorder.Runs, []string{""}) {
						t.Errorf("%s answered %d %s with its handler's runs seeing the cuts %q, want one run with no cut and 200 naming the cut %s",
							name, response.Code, strings.TrimSpace(response.Body.String()), recorder.Runs, core.CutTextForTest(cut.Time()))
					}
					answered++
				default:
					if len(recorder.Runs) != 0 {
						t.Errorf("%s holds no past answer, and its handler ran %d times, want none", name, len(recorder.Runs))
					}
					method, pattern := route.CalledAddress()
					called := method + " " + pattern
					if why := testserver.CutTokenRefusalDifference(response, cut, called); why != "" {
						t.Errorf("%s %s, want 403 %s %q", name, why, contracts.DispatchAsOfTokenNotServed, testserver.CutTokenRefusal(cut, called))
					}
					refused++
				}
				walked++
			}
			if walked == 0 || walked != want {
				t.Fatalf("walked %d rows, want %d: every row of the table, or one of each class", walked, want)
			}
			t.Logf("walked %d of the table's rows (test hooks in): %d answered at the token's cut %s or named it, %d answered with no cut, %d refused %s, %d refused %s, %d refused by their scopes, %d refused as_of as a key they do not declare, %d hosted CI rows refused by the hosted CI resolver",
				walked, answered, cut, present, refused, contracts.DispatchAsOfTokenNotServed, readOnly, contracts.DispatchReadOnlyToken, scopes, undeclared, hosted)
		})
	}
}

// TestTheLiveSocketRefusesACutTokenNamingTheCut: GET /ws/live and GET /ws/doc/{room} under a
// read-only token that carries a cut are each 403 AS_OF_TOKEN_NOT_SERVED naming the cut and the
// socket, and no socket opens: a socket delivers the present as it changes, so it holds no past
// answer. The token is sent through each socket's own chain (liveSocketHandler,
// DocumentSocketHandler), with the socket replaced by a counter, which shows the socket never
// opens, and through the mounted server, which shows the refusal is what a client is answered. The
// control is the same broker-issued token with no cut: both sockets then answer 403
// READ_ONLY_TOKEN instead, so the cut decides which refusal the caller receives.
func TestTheLiveSocketRefusesACutTokenNamingTheCut(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	cut := asof.CutAt(apitest.DatabaseClock(t, rig.Database).Add(-time.Hour))
	const token = "a-cut-token-at-the-live-socket"
	testserver.SayCutToken(t, rig, caller, token, cut)
	opened := 0
	live := api.ServerLiveSocketHandlerForTest(rig.Served, func(w http.ResponseWriter, _ *http.Request) {
		opened++
		w.WriteHeader(http.StatusNoContent)
	})
	name := http.MethodGet + " " + core.LiveSocketPatternForTest

	response := httptest.NewRecorder()
	live.ServeHTTP(response, caller.Presenting(t, http.MethodGet, core.LiveSocketPatternForTest, token, nil))
	if opened != 0 {
		t.Fatalf("GET %s under a token cut at %s opened the socket %d times, want none", core.LiveSocketPatternForTest, cut, opened)
	}
	if why := testserver.CutTokenRefusalDifference(response, cut, name); why != "" {
		t.Errorf("GET %s under a token cut at %s %s, want 403 %s %q", core.LiveSocketPatternForTest, cut, why, contracts.DispatchAsOfTokenNotServed, testserver.CutTokenRefusal(cut, name))
	}
	if why := testserver.CutTokenRefusalDifference(rig.Serve(caller.Presenting(t, http.MethodGet, core.LiveSocketPatternForTest, token, nil)), cut, name); why != "" {
		t.Errorf("GET %s on the mounted server under a token cut at %s %s, want 403 %s %q", core.LiveSocketPatternForTest, cut, why, contracts.DispatchAsOfTokenNotServed, testserver.CutTokenRefusal(cut, name))
	}
	documentOpened := 0
	document := api.ServerDocumentSocketHandlerForTest(rig.Served, apitest.SocketStandIn(func(w http.ResponseWriter, _ *http.Request) {
		documentOpened++
		w.WriteHeader(http.StatusNoContent)
	}))
	room := "/ws/doc/00000000-0000-0000-0000-000000000001"
	documentName := http.MethodGet + " " + core.DocumentSocketPatternForTest
	response = httptest.NewRecorder()
	document.ServeHTTP(response, caller.Presenting(t, http.MethodGet, room, token, nil))
	if documentOpened != 0 {
		t.Fatalf("GET %s under a token cut at %s opened the socket %d times, want none", room, cut, documentOpened)
	}
	if why := testserver.CutTokenRefusalDifference(response, cut, documentName); why != "" {
		t.Errorf("GET %s under a token cut at %s %s, want 403 %s %q", room, cut, why, contracts.DispatchAsOfTokenNotServed, testserver.CutTokenRefusal(cut, documentName))
	}
	if why := testserver.CutTokenRefusalDifference(rig.Serve(caller.Presenting(t, http.MethodGet, room, token, nil)), cut, documentName); why != "" {
		t.Errorf("GET %s on the mounted server under a token cut at %s %s, want 403 %s %q", room, cut, why, contracts.DispatchAsOfTokenNotServed, testserver.CutTokenRefusal(cut, documentName))
	}

	const uncut = "the-same-token-with-no-cut-at-the-live-socket"
	control := ciphertokentest.NarrowedAnswers(t, caller.Jkt, apitest.BrokerTestSession, time.Now().Add(time.Hour).Unix())["machine-login"]
	control.Person = apitest.BrokerTestPerson
	if control.AsOf != "" {
		t.Fatalf("the golden machine-login answer names the cut %q, want none", control.AsOf)
	}
	rig.Broker.Says(uncut, control)
	response = httptest.NewRecorder()
	live.ServeHTTP(response, caller.Presenting(t, http.MethodGet, core.LiveSocketPatternForTest, uncut, nil))
	if opened != 0 {
		t.Fatalf("GET %s under the token with no cut opened the socket %d times, want none", core.LiveSocketPatternForTest, opened)
	}
	if why := apitest.NotTheGatesRefusal(response, contracts.DispatchReadOnlyToken, ""); why != "" {
		t.Errorf("GET %s under the token with no cut %s, want 403 %s", core.LiveSocketPatternForTest, why, contracts.DispatchReadOnlyToken)
	}
	response = httptest.NewRecorder()
	document.ServeHTTP(response, caller.Presenting(t, http.MethodGet, room, uncut, nil))
	if documentOpened != 0 {
		t.Fatalf("GET %s under the read-only broker token opened a socket, want none", room)
	}
	if why := apitest.NotTheGatesRefusal(response, contracts.DispatchReadOnlyToken, ""); why != "" {
		t.Errorf("GET %s under the token with no cut %s, want 403 %s", room, why, contracts.DispatchReadOnlyToken)
	}
}
