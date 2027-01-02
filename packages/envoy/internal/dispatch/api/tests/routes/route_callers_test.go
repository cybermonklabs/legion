//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apidocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEveryRouteDeclaresWhoMayCallIt holds every mount of the API to a caller rule the router can
// enforce: every row of the route table, with the test hooks off and on, at each version it mounts
// at, a route with cases by the entries of its cases, and each socket of socketMounts, on a server whose document service serves the document
// socket. It fails for a row or a socket that states no rule or one register cannot mount
// (CallerRuleRefusals), for a mount register makes that no declaration names, and for a row or a
// socket nothing mounts. It logs each row and each socket with its rule, and how many routes state
// each kind of rule.
func TestEveryRouteDeclaresWhoMayCallIt(t *testing.T) {
	t.Parallel()
	for _, hooks := range []bool{false, true} {
		t.Run(fmt.Sprintf("test hooks %t", hooks), func(t *testing.T) {
			routes := apptest.Table(hooks)
			rows := core.RoutesAndEntries(routes)
			if refused := usecases.CallerRuleRefusalsForTest(rows, core.SocketMountsForTest); len(refused) > 0 {
				t.Fatalf("%d declarations state no caller rule the router can enforce:\n\t%s", len(refused), strings.Join(refused, "\n\t"))
			}
			declared := map[string]bool{}
			kinds := map[string]int{}
			for _, route := range routes {
				declared[route.Method+" "+route.Pattern] = true
			}
			for _, route := range rows {
				kinds[requestkit.CallerKindNameForTest(route.Caller.Kind)]++
				t.Logf("%s %s: %s", route.Method, route.Pattern, ruleText(route.Caller))
			}
			mux := &routing.RecordingMux{}
			apptest.RegisterModules(mux, t.Context(), core.Deps{TestHooks: core.TestHooks{Enabled: hooks}, Docs: callerfixture.CallerDocumentService{}})
			mounted := map[string]bool{}
			for _, mount := range mux.Mounts {
				mounted[mount.Pattern] = true
				socket := slices.ContainsFunc(core.SocketMountsForTest, func(s core.RouteDeclForTest) bool { return s.Method+" "+s.Pattern == mount.Pattern })
				if !declared[mount.Pattern] && !socket {
					t.Errorf("register mounts %s, which no row of the route table and no socket of socketMounts declares", mount.Pattern)
				}
			}
			for _, name := range slices.Sorted(maps.Keys(declared)) {
				if !mounted[name] {
					t.Errorf("%s is a row of the route table and register mounts nothing at it", name)
				}
			}
			for _, socket := range core.SocketMountsForTest {
				if !mounted[socket.Method+" "+socket.Pattern] {
					t.Errorf("the socket %s %s is declared in socketMounts and register mounts nothing at it", socket.Method, socket.Pattern)
				}
			}
			t.Logf("%d routes; by caller rule: %v", len(routes), kinds)
		})
	}
	for _, socket := range []string{core.LiveSocketPatternForTest, api.DocumentSocketPathForTest.Pattern()} {
		rule := core.DeclaredSocketForTest(socket).Caller
		t.Logf("the socket GET %s: %s", socket, ruleText(rule))
	}
}

func ruleText(rule routing.Caller) string {
	text := requestkit.CallerKindNameForTest(rule.Kind)
	if scopes := requestkit.CallerRuleScopesForTest(rule); len(scopes) > 0 {
		text += " (scopes " + strings.Join(scopes, ", ") + ")"
	}
	if code := core.CallerRuleRefusalCodeForTest(rule); !code.IsZero() {
		text += " (refuses " + strconv.Itoa(code.Status()) + " " + code.Name() + ")"
	}
	return text
}

// TestRegisterRefusesARouteWithNoCallerRule: register refuses a table that holds a route the
// router cannot hold to a caller rule, naming it (CallerRuleRefusals): a route file's declaration
// and a row file's row with no rule, a bearer rule naming no code or one no bearer route gives, a
// rule of any other kind naming a code of its own, which its kind fixes, a Legion daemon's rule
// naming no record, a rule that reads a path value its route's path does not hold, a write into
// the session its path names whose rule holds no session, a route that admits no credential and
// writes or resolves an id written short, a route whose rule is a socket's, whose gate no row
// mounts, and a read whose rule is the raise of the Legion fence, whose gate stands where a
// write's fence check does. The table as it stands is refused nothing.
func TestRegisterRefusesARouteWithNoCallerRule(t *testing.T) {
	if refusal := registerRefusal(t); refusal != "" {
		t.Fatalf("api.Register refused the table as it stands: %s", refusal)
	}
	refused := func(t *testing.T, refusal, route string) {
		t.Helper()
		if !strings.Contains(refusal, "caller rule cannot be mounted") || !strings.Contains(refusal, route+": ") {
			t.Fatalf("api.Register refused %q, want the refusal of the caller rules naming %s", refusal, route)
		}
	}
	plants := []struct {
		why, route string
		change     func(*core.RouteDeclForTest)
	}{
		{"a route file's declaration with no rule", "GET /api/v1/limits", func(route *core.RouteDeclForTest) { route.Caller = routing.Caller{} }},
		{"a bearer rule with no refusal", "POST /api/v1/comments/{id}/reply", func(route *core.RouteDeclForTest) { route.Caller.Refusal = apicode.Code{} }},
		{"a bearer rule naming a code no bearer route gives", "POST /api/v1/comments/{id}/reply", func(route *core.RouteDeclForTest) { route.Caller.Refusal = apicode.StepWriter }},
		{"a Legion daemon's rule naming a code", "PUT /api/v1/issues/{key}/steps/{id}", func(route *core.RouteDeclForTest) { route.Caller.Refusal = apicode.StepWriter }},
		{"a Legion daemon's rule with no record", "PUT /api/v1/issues/{key}/plans/{id}", func(route *core.RouteDeclForTest) { route.Caller.Record = "" }},
		{"a results token's rule naming another kind's code", "POST /api/v1/projects/{key}/results", func(route *core.RouteDeclForTest) { route.Caller.Refusal = apicode.FollowerForbidden }},
		{"a follower's rule naming a code", "PUT /api/v1/asks/{id}/followers/{session_id}", func(route *core.RouteDeclForTest) { route.Caller.Refusal = apicode.FollowerForbidden }},
		{"a follower's rule reading the session id as Envoy routes it", "PUT /api/v1/asks/{id}/followers/{session_id}", func(route *core.RouteDeclForTest) { route.Caller.NativeSessionID = true }},
		{"a bearer rule reading the session id as Envoy routes it", "POST /api/v1/comments/{id}/reply", func(route *core.RouteDeclForTest) { route.Caller.NativeSessionID = true }},
		{"a signed-in rule naming a code", "GET /api/v1/whoami", func(route *core.RouteDeclForTest) { route.Caller.Refusal = apicode.BrowserSignInRequired }},
		{"a write into the path's session that holds no session", "POST /api/v1/agents/{session_id}/artifacts", func(route *core.RouteDeclForTest) {
			route.Caller = routing.Caller{Kind: routing.CallerSignedIn}
		}},
		{"a Legion daemon's rule on a path that names no issue", "GET /api/v1/limits", func(route *core.RouteDeclForTest) {
			route.Caller = routing.Caller{Kind: routing.CallerLegionDaemon, Record: "a step record"}
		}},
		{"a project controller's rule on a path that names no project", "GET /api/v1/limits", func(route *core.RouteDeclForTest) {
			route.Caller = routing.Caller{Kind: routing.CallerProjectController}
		}},
		{"a follower's rule on a path that names no session", "GET /api/v1/limits", func(route *core.RouteDeclForTest) {
			route.Caller = routing.Caller{Kind: routing.CallerFollower}
		}},
		{"a subscription remover's rule on a path that names no session", "GET /api/v1/limits", func(route *core.RouteDeclForTest) {
			route.Caller = routing.Caller{Kind: routing.CallerSubscriptionRemover}
		}},
		{"a named session's rule on a path that names no session", "GET /api/v1/limits", func(route *core.RouteDeclForTest) {
			route.Caller = routing.Caller{Kind: routing.CallerNamedSession}
		}},
		{"an own-session rule on a route that writes into no session", "GET /api/v1/limits", func(route *core.RouteDeclForTest) {
			route.Caller = routing.Caller{Kind: routing.CallerOwnSession}
		}},
		{"an unkeyed write that admits no credential", "DELETE /api/v1/issues/{key}/claim", func(route *core.RouteDeclForTest) {
			route.Caller = routing.Caller{Kind: routing.CallerNone}
		}},
		{"a read that admits no credential and resolves an id written short", "GET /api/v1/asks/{id}", func(route *core.RouteDeclForTest) {
			route.Caller = routing.Caller{Kind: routing.CallerNone}
		}},
		{"an issue creator's rule naming a code", "POST /api/v1/issues", func(route *core.RouteDeclForTest) {
			route.Caller.Refusal = apicode.IssueCreateScopeRequired
		}},
		{"a socket's rule on a route", "GET /api/v1/limits", func(route *core.RouteDeclForTest) {
			route.Caller = routing.Caller{Kind: routing.CallerPageOrBrokerToken}
		}},
		{"the fence raiser's rule on a read", "GET /api/v1/issues/{key}", func(route *core.RouteDeclForTest) {
			route.Caller = routing.Caller{Kind: routing.CallerFenceRaiser}
		}},
	}
	for _, plant := range plants {
		t.Run(plant.why, func(t *testing.T) {
			refused(t, plantedRefusal(t, routeChange{plant.route, plant.change}), plant.route)
		})
	}
	rowPlants := []struct {
		why, row string
		versions []string
		change   func(*core.RouteRowForTest)
	}{
		{"a row file's row with no rule", "POST /delivery-rank", []string{"/api/v1", "/api/v2"}, func(row *core.RouteRowForTest) { row.Caller = routing.Caller{} }},
		{"a keyed write that admits no credential", "POST /going-requests", []string{"/api/v2"}, func(row *core.RouteRowForTest) {
			row.Caller = routing.Caller{Kind: routing.CallerNone}
		}},
		{"a row that admits no credential and states an authority rule", "PATCH /projects/{key}", []string{"/api/v2"}, func(row *core.RouteRowForTest) { row.Caller = routing.Caller{Kind: routing.CallerNone} }},
		{"a project repositories' reader's rule naming a code", "GET " + access.ProjectRepositoriesPatternForTest, []string{"/api/v2"}, func(row *core.RouteRowForTest) {
			row.Caller.Refusal = apicode.ProjectRepositoryReaderRequired
		}},
		{"a service caller's rule naming a code", "GET /covered-repositories", []string{"/api/v2"}, func(row *core.RouteRowForTest) {
			row.Caller.Refusal = apicode.ServiceCallerRequired
		}},
		{"an unscoped rule naming a code", "GET /legion/admission-blocks", []string{"/api/v2"}, func(row *core.RouteRowForTest) {
			row.Caller.Refusal = apicode.ProjectScope
		}},
	}
	for _, plant := range rowPlants {
		t.Run(plant.why, func(t *testing.T) {
			refusal := changedRowRefusal(t, plant.row, plant.change)
			method, pattern, _ := strings.Cut(plant.row, " ")
			for _, version := range plant.versions {
				refused(t, refusal, method+" "+version+pattern)
			}
		})
	}
}

// TestEveryKindStatesTheFactsTheRouterReadsOfIt holds each kind of caller rule route_callers.go
// declares to the facts the router reads of it (callerKindFacts.lacks), which register refuses a
// kind without (CallerRuleRefusals), and lacks to name each fact a kind's facts leave out: the auth
// the route indexes name, a code for a kind that refuses a caller, a part of the gate that gives a
// code the kind states, the message it is written with, the service list of a kind that refuses an
// account outside its list, and the part of the gate that holds a caller to a list the kind names.
// It holds lacks to refuse a kind that states two facts of which a part of the gate reads one alone
// too: an own session beside a service list, and a late refusal beside a late gate.
func TestEveryKindStatesTheFactsTheRouterReadsOfIt(t *testing.T) {
	t.Parallel()
	names := map[string]routing.CallerKind{}
	for value := range 256 {
		kind := routing.CallerKind(value)
		facts := core.CallerKindFactsOfForTest(kind)
		name := core.CallerKindFactsNameForTest(&facts)
		switch {
		case kind == routing.CallerUndeclared:
			continue
		case name == "":
			if core.CallerKindFactsAuthForTest(&facts) != "" {
				t.Errorf("kind %d states its facts and has no name of its own: callerKindName gives %q", value, requestkit.CallerKindNameForTest(kind))
			}
			continue
		}
		if lack := core.CallerKindFactsLacksForTest(facts); lack != "" {
			t.Errorf("%s %s", name, lack)
		}
		if other, taken := names[name]; taken {
			t.Errorf("kinds %d and %d share the name %s", int(other), value, name)
		}
		names[name] = kind
	}
	if len(names) == 0 {
		t.Fatal("route_callers.go declares no kind of caller rule past callerUndeclared")
	}
	if undeclared := requestkit.CallerKindNameForTest(250); undeclared != "callerKind(250)" {
		t.Errorf("an undeclared kind is named %q, want the numbered name callerKind(250)", undeclared)
	}
	refuses := func(*core.Server, *http.Request, model.Actor, bool) bool { return true }
	for _, partial := range []struct {
		why   string
		facts core.CallerKindFactsForTest
	}{
		{"no auth", *core.NewCallerKindFactsForTest(core.CallerKindFactsFieldsForTest{Name: "made-up", Code: apicode.ProjectScope, Message: "refused", Refuses: refuses})},
		{"a test of the caller and no code", *core.NewCallerKindFactsForTest(core.CallerKindFactsFieldsForTest{Name: "made-up", Auth: "any", Refuses: refuses})},
		{"a code and no part of the gate that gives it", *core.NewCallerKindFactsForTest(core.CallerKindFactsFieldsForTest{Name: "made-up", Auth: "any", Code: apicode.ProjectScope, Message: "refused"})},
		{"a code and no message", *core.NewCallerKindFactsForTest(core.CallerKindFactsFieldsForTest{Name: "made-up", Auth: "any", Code: apicode.ProjectScope, Refuses: refuses})},
		{"a refusal of every account outside its service list and no list", *core.NewCallerKindFactsForTest(core.CallerKindFactsFieldsForTest{Name: "made-up", Auth: "any", Code: apicode.ProjectScope, Message: "refused", RefusesUnlisted: true})},
		{"a late refusal of every account outside its service list and no list", *core.NewCallerKindFactsForTest(core.CallerKindFactsFieldsForTest{Name: "made-up", Auth: "any", Code: apicode.ProjectScope, Message: "refused", LateRefusesUnlisted: true})},
		{"a service list and no refusal of an account outside it", *core.NewCallerKindFactsForTest(core.CallerKindFactsFieldsForTest{Name: "made-up", Auth: "any", Code: apicode.ProjectScope, Message: "refused", Refuses: refuses, Services: core.ServiceListPrivacyStoresForTest})},
		{"an own session, whose early gate asks no service list", *core.NewCallerKindFactsForTest(core.CallerKindFactsFieldsForTest{Name: "made-up", Auth: "any", Code: apicode.ProjectScope, Message: "refused", OwnSession: true, Services: core.ServiceListPrivacyStoresForTest, RefusesUnlisted: true})},
		{"a late service list, whose gate asks no upload for its own session", *core.NewCallerKindFactsForTest(core.CallerKindFactsFieldsForTest{Name: "made-up", Auth: "any", Code: apicode.ProjectScope, Message: "refused", OwnSession: true, Services: core.ServiceListPrivacyStoresForTest, LateRefusesUnlisted: true})},
		{"a late refusal, beside which the late gate never runs", *core.NewCallerKindFactsForTest(core.CallerKindFactsFieldsForTest{Name: "made-up", Auth: "any", Code: apicode.ProjectScope, Message: "refused", LateRefuses: refuses, LateGate: core.ServerGateDaemonWriterForTest})},
		{"a late service list, beside which the late gate never runs", *core.NewCallerKindFactsForTest(core.CallerKindFactsFieldsForTest{Name: "made-up", Auth: "any", Code: apicode.ProjectScope, Message: "refused", Services: core.ServiceListPrivacyStoresForTest, LateRefusesUnlisted: true, LateGate: core.ServerGateDaemonWriterForTest})},
	} {
		if lack := core.CallerKindFactsLacksForTest(partial.facts); lack == "" {
			t.Errorf("facts with %s lack nothing, want the fact they leave out named", partial.why)
		}
	}
}

const callerCaseKey = "caller-gate-case-0001"

type callerCase struct {
	why       string
	caller    core.ResolvedCallerForTest
	dpop      bool
	path      map[string]string
	body      string
	length    int64
	decode    bool
	hidden    bool
	viewer    *model.Viewer
	admitted  bool
	refusal   apicode.Code
	challenge string
}

func TestTheCallerGateRefusesEveryCallerItsRuleDoesNotAdmit(t *testing.T) {
	t.Parallel()
	routes := map[string]core.ApiRouteForTest{}
	for _, route := range apptest.Table(false) {
		routes[route.Method+" "+route.Pattern] = route
	}
	unresolved := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Err: identity.ErrNoIdentity})
	person := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "user", ID: "alice@example.com", Credential: core.PersonCredentialForTest, Proven: true}, Human: true})
	personToken := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Owner: new("alice@example.com"), Credential: &model.Credential{Scopes: []string{model.ScopePerson}, TokenID: "t"}}})
	approveToken := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Owner: new("alice@example.com"), Credential: &model.Credential{Scopes: []string{model.ScopePerson, model.ScopeApprove}, TokenID: "t"}}})
	podToken := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "session", ID: "s-pod", Owner: new("alice@example.com"), Proven: true,
		Credential: &model.Credential{Session: "s-pod", Scopes: []string{model.ScopePerson}, PersonPod: true}}})
	shared := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Credential: core.ScopelessCredentialForTest}})
	session := func(id string) core.ResolvedCallerForTest {
		return *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "session", ID: id, Credential: &model.Credential{Session: id}, Proven: true}})
	}
	results := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Owner: new("alice@example.com"), Credential: &model.Credential{ResultsOnly: true, CI: &cipheroauth.Run{Repository: "example-org/example-repo", CheckRun: 1}}}})
	serviceAccountOf := func(subject string, owner *string) core.ResolvedCallerForTest {
		return *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Service: new(subject), Owner: owner, Credential: &model.Credential{ServiceAccount: true}}})
	}
	serviceAccount := func(subject string) core.ResolvedCallerForTest { return serviceAccountOf(subject, nil) }
	jobToken := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "session", ID: "s-job", Service: new("example/job"), Project: new("ACME"),
		Credential: &model.Credential{Session: "s-job", ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{"ACME"}}}})
	daemonToken := func(project string, holdsStatus bool) core.ResolvedCallerForTest {
		credential := &model.Credential{Session: core.LegionDaemonSessionPrefixForTest + project, ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{project}}
		if holdsStatus {
			credential.Scopes = []string{model.ScopeLegionStatus}
		}
		return *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "session", ID: core.LegionDaemonSessionPrefixForTest + project, Project: new(project), Proven: true, Credential: credential}})
	}
	delegatedTo := func(caller core.ResolvedCallerForTest) core.ResolvedCallerForTest {
		credential := *core.ResolvedCallerActorForTest(&caller).Credential
		credential.Delegated, credential.ActingSession = true, "legion-daemon:ACME"
		core.ResolvedCallerActorForTest(&caller).Credential = &credential
		return caller
	}
	daemonBody := `{"actor":{"kind":"session","id":"legion-daemon:ACME"}}`
	const listedReader = "system:serviceaccount:broker:broker"
	const listedAccessAccount = "system:serviceaccount:broker:access"
	const listedSessionMoveConsumer = "system:serviceaccount:sessions:watch"
	boxToken := func(actor, session string) core.ResolvedCallerForTest {
		return *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "session", ID: actor, Owner: new("alice@example.com"), Proven: true,
			Credential: &model.Credential{Session: session, Scopes: []string{model.ScopePerson}, BoxMachine: "box-1"}}})
	}
	strangerBody := `{"actor":{"kind":"session","id":"someone-else"}}`
	pathSessionBody := `{"actor":{"kind":"session","id":"s-1"}}`
	longStrangerUpload := `{"actor":{"kind":"session","id":"someone-else"},"name":"notes.md","content":"` +
		strings.Repeat("x", int(core.MaxJSONRequestBytesForTest)) + `"}`
	accountEntry := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "session", ID: "s-account", Service: new("example/account"),
		Credential: &model.Credential{Session: "s-account", ProjectScope: cipheroauth.ProjectScopeNamed}}})
	personChallenge := core.InsufficientScopeChallengeForTest(model.ScopePerson)
	issueCreateChallenge := core.InsufficientScopeChallengeForTest(model.ScopeIssueCreate)
	approveChallenge := core.InsufficientScopeChallengeForTest(model.ScopeApprove)
	settingsChallenge := core.InsufficientScopeChallengeForTest(model.ScopeSettings)
	outsider := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "user", ID: "outsider@example.com", Credential: core.PersonCredentialForTest, Proven: true}, Human: true})
	alice, restricted, outside := &model.Viewer{Person: "alice@example.com"}, &model.Viewer{Person: "alice@example.com", Restricted: true},
		&model.Viewer{Person: "outsider@example.com"}
	memberKind := `{"member_kind":"full"}`
	registration := `{"registration":"full"}`
	email := map[string]string{"email": "bob@example.com"}
	issueCreateToken := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Owner: new("alice@example.com"), Credential: &model.Credential{Scopes: []string{model.ScopeIssueCreate}, TokenID: "t"}}})
	controllerToken := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "session", ID: "s-controller", Owner: new("alice@example.com"), Project: new("ACME"), Proven: true,
		Credential: &model.Credential{Session: "s-controller", ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{"ACME"}, Scopes: []string{model.ScopeIssueCreate}}}})
	const (
		hiddenAsk             = "0f16f503-1cb8-4776-85ac-d20c96c54c95"
		followedDocument      = "00000000-0000-0000-0000-000000000001"
		controllerClear       = `{"session":null}`
		controllerPublication = `{"session":"s-new","revision":2}`
		listedRosterReader    = "roster-reader"
	)
	rosterReader := func(service string) core.ResolvedCallerForTest {
		return *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Service: new(service),
			Credential: &model.Credential{ReadOnly: true, ProjectScope: cipheroauth.ProjectScopeNone, Session: service}}})
	}

	reportCases := func(daemonAlone bool) []callerCase {
		issue := map[string]string{"key": "ACME-1"}
		otherSession := callerCase{why: "a session's broker token, which the handler holds to the launch's worker", caller: session("s-1"), dpop: true, path: issue, admitted: true}
		otherDaemon := callerCase{why: "another project's daemon, a proven session the handler holds to the launch's worker", caller: daemonToken("OTHER", true), dpop: true, path: issue, admitted: true}
		noStatus := callerCase{why: "the project's daemon session on a token without legion-status, a proven session", caller: daemonToken("ACME", false), dpop: true, path: issue, admitted: true}
		if daemonAlone {
			otherSession = callerCase{why: "a session's broker token", caller: session("s-1"), dpop: true, path: issue, refusal: apicode.RunReportForbidden}
			otherDaemon = callerCase{why: "another project's daemon", caller: daemonToken("OTHER", true), dpop: true, path: issue, refusal: apicode.RunReportForbidden}
			noStatus = callerCase{why: "the project's daemon session on a token without legion-status", caller: daemonToken("ACME", false), dpop: true, path: issue, refusal: apicode.RunReportForbidden}
		}
		return []callerCase{
			{why: "a caller that resolves to nobody", caller: unresolved, path: issue, refusal: apicode.Code{}},
			{why: "a person at a browser", caller: person, path: issue, refusal: apicode.RunReportForbidden},
			{why: "the shared token, which proves no session, told so before the rule judges it, as the handler did", caller: shared, path: issue, refusal: apicode.ActorKind},
			{why: "a personal token that holds person, which proves no session, told so first", caller: personToken, path: issue, refusal: apicode.ActorKind},
			{why: "a session the credential does not prove", caller: *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "session", ID: "s-1", Credential: &model.Credential{Session: "s-1"}}}),
				dpop: true, path: issue, refusal: apicode.RunReportForbidden},
			{why: "a credential of another session", caller: *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "session", ID: "s-1", Proven: true, Credential: &model.Credential{Session: "s-2"}}}),
				dpop: true, path: issue, refusal: apicode.RunReportForbidden},
			{why: "a delegated credential of the project's daemon session", caller: delegatedTo(daemonToken("ACME", true)), dpop: true, path: issue, refusal: apicode.RunReportForbidden},
			otherSession, otherDaemon, noStatus,
			{why: "the project's daemon on its own broker token", caller: daemonToken("ACME", true), dpop: true, path: issue, admitted: true},
		}
	}
	privacyAckCases := []callerCase{
		{why: "a caller that resolves to nobody", caller: unresolved, path: map[string]string{"store": "archive"}, refusal: apicode.Code{}},
		{why: "a person at a browser", caller: person, path: map[string]string{"store": "archive"}, refusal: apicode.PrivacyStoreRequired},
		{why: "a service account the stores do not list", caller: serviceAccount("system:serviceaccount:other:other"),
			path: map[string]string{"store": "archive"}, refusal: apicode.PrivacyStoreRequired},
		{why: "a listed store naming itself", caller: serviceAccount(listedReader), path: map[string]string{"store": "archive"}, admitted: true},
		{why: "a listed store naming another listed store", caller: serviceAccount(listedReader), path: map[string]string{"store": "transcripts"},
			refusal: apicode.PrivacyStoreRequired},
	}
	rules := []struct {
		route string
		cases []callerCase
	}{
		{"GET /api/v1", []callerCase{
			{why: "a caller that resolves to nobody", caller: unresolved, admitted: true},
		}},
		{"GET /api/v1/limits", []callerCase{
			{why: "a caller that resolves to nobody", caller: unresolved, refusal: apicode.Code{}},
			{why: "the shared token", caller: shared, admitted: true},
			{why: "a person at a browser", caller: person, admitted: true},
		}},
		{"POST /api/v1/comments/{id}/reply", []callerCase{
			{why: "a person at a browser", caller: person, refusal: apicode.ReplyForbidden},
			{why: "a caller that resolves to nobody", caller: unresolved, refusal: apicode.Code{}},
			{why: "a bearer", caller: shared, admitted: true},
		}},
		{"GET /api/v1/inbox", []callerCase{
			{why: "the shared token, which holds no scope", caller: shared, refusal: apicode.OAuthScopeRequired},
			{why: "a session's broker token, which holds no scope", caller: session("s-1"), refusal: apicode.OAuthScopeRequired},
			{why: "a personal token that holds person", caller: personToken, admitted: true},
			{why: "a person at a browser", caller: person, admitted: true},
		}},
		{"POST /api/v1/asks/{id}/answer", []callerCase{
			{why: "a person's pod's token, which holds person and is not the person", caller: podToken, dpop: true, refusal: apicode.PersonPodToken},
			{why: "the shared token, which holds no scope", caller: shared, refusal: apicode.OAuthScopeRequired},
			{why: "a personal token that holds person", caller: personToken, admitted: true},
			{why: "a person at a browser", caller: person, admitted: true},
		}},
		{"POST /api/v1/artifacts/{id}/reviews", []callerCase{
			{why: "a personal token that holds person alone", caller: personToken, refusal: apicode.OAuthScopeRequired},
			{why: "a personal token that holds person and approve", caller: approveToken, admitted: true},
			{why: "a person at a browser", caller: person, admitted: true},
		}},
		{"POST /api/v1/agents/{session_id}/artifacts", []callerCase{
			{why: "a broker token proving another session", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-2"}, refusal: apicode.SessionScope},
			{why: "a broker token proving the path's session", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-1"}, body: `{"name":"note.md","content":"prepared body","actor":{"kind":"session","id":"s-1"}}`, admitted: true},
			{why: "a broker token proving the path's session, whose body names another", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-1"}, body: strangerBody, refusal: apicode.ActorSessionMismatch},
			{why: "a broker token proving the path's session, whose upload past the bound names another", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-1"}, body: longStrangerUpload, refusal: apicode.ActorSessionMismatch},
			{why: "a broker token proving the path's session, whose upload declares a length past the bound and names another", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-1"}, body: strangerBody, length: core.MaxJSONRequestBytesForTest + 1, refusal: apicode.ActorSessionMismatch},
			{why: "the shared token, which proves no session", caller: shared, path: map[string]string{"session_id": "s-2"}, admitted: true},
		}},
		{"POST /api/v2/going-requests", []callerCase{
			{why: "the shared token, which names nobody", caller: shared, refusal: apicode.GoingAskerNamesNobody},
			{why: "a session", caller: session("s-1"), admitted: true},
			{why: "a person at a browser", caller: person, admitted: true},
		}},
		{"PUT /api/v1/issues/{key}/plans/{id}", []callerCase{
			{why: "a person at a browser", caller: person, path: map[string]string{"key": "ACME-1"}, body: daemonBody, refusal: apicode.StepWriter},
			{why: "a personal token that holds person", caller: personToken, path: map[string]string{"key": "ACME-1"}, body: daemonBody, refusal: apicode.StepWriter},
			{why: "the shared token naming another session", caller: shared, path: map[string]string{"key": "ACME-1"}, body: strangerBody, refusal: apicode.StepWriter},
			{why: "the shared token naming the project's daemon", caller: shared, path: map[string]string{"key": "ACME-1"}, body: daemonBody, admitted: true},
		}},
		{"PUT /api/v1/issues/{key}/steps/{id}", []callerCase{
			{why: "a caller that resolves to nobody", caller: unresolved, path: map[string]string{"key": "ACME-1"}, body: daemonBody, refusal: apicode.Code{}},
			{why: "a person at a browser, whose acceptance the transaction holds to the assignee", caller: person, path: map[string]string{"key": "ACME-1"}, body: daemonBody, admitted: true},
			{why: "a personal token that holds person, naming another session", caller: personToken, path: map[string]string{"key": "ACME-1"}, body: strangerBody, admitted: true},
			{why: "the shared token naming another session", caller: shared, path: map[string]string{"key": "ACME-1"}, body: strangerBody, refusal: apicode.StepWriter},
			{why: "the shared token naming the project's daemon", caller: shared, path: map[string]string{"key": "ACME-1"}, body: daemonBody, admitted: true},
			{why: "another project's daemon on its broker token naming the issue's daemon, a session its token does not prove", caller: daemonToken("OTHER", true), dpop: true, path: map[string]string{"key": "ACME-1"}, body: daemonBody, refusal: apicode.ActorSessionMismatch},
		}},
		{"POST /api/v2/projects/{key}/legion-outages", []callerCase{
			{why: "a caller that resolves to nobody", caller: unresolved, path: map[string]string{"key": "ACME"}, refusal: apicode.Code{}},
			{why: "the project's daemon on its own broker token", caller: daemonToken("ACME", true), dpop: true, path: map[string]string{"key": "ACME"}, admitted: true},
			{why: "the project's daemon session on a token without legion-status", caller: daemonToken("ACME", false), dpop: true, path: map[string]string{"key": "ACME"}, refusal: apicode.RoleHolderForbidden},
			{why: "another project's daemon, refused as a key of no project", caller: daemonToken("OTHER", true), dpop: true, path: map[string]string{"key": "ACME"}, refusal: apicode.ProjectScope},
			{why: "the shared token, whose body names no writer, told so before the rule judges it, as the handler did", caller: shared,
				path: map[string]string{"key": "ACME"}, refusal: apicode.ActorKind},
			{why: "a personal token that holds person, which proves no session, told so first", caller: personToken, path: map[string]string{"key": "ACME"}, refusal: apicode.ActorKind},
			{why: "a session's broker token", caller: session("s-1"), dpop: true, path: map[string]string{"key": "ACME"}, refusal: apicode.RoleHolderForbidden},
			{why: "a person at a browser", caller: person, path: map[string]string{"key": "ACME"}, refusal: apicode.RoleHolderForbidden},
		}},
		{"PUT /api/v2/projects/{key}/legion/fence", []callerCase{
			{why: "a caller that resolves to nobody", caller: unresolved, path: map[string]string{"key": "ACME"}, refusal: apicode.Code{}},
			{why: "the project's daemon on its own broker token", caller: daemonToken("ACME", true), dpop: true, path: map[string]string{"key": "ACME"}, body: `{"epoch":1}`, decode: true, admitted: true},
			{why: "the project's daemon raising to an epoch below 1", caller: daemonToken("ACME", true), dpop: true, path: map[string]string{"key": "ACME"}, body: `{"epoch":0}`, decode: true, refusal: apicode.FenceInput},
			{why: "the project's daemon session on a token without legion-status", caller: daemonToken("ACME", false), dpop: true, path: map[string]string{"key": "ACME"}, refusal: apicode.FenceWriter},
			{why: "another project's daemon", caller: daemonToken("OTHER", true), dpop: true, path: map[string]string{"key": "ACME"}, refusal: apicode.FenceWriter},
			{why: "the shared token naming the project's daemon", caller: shared, path: map[string]string{"key": "ACME"}, body: daemonBody, refusal: apicode.FenceWriter},
			{why: "a session's broker token", caller: session("s-1"), dpop: true, path: map[string]string{"key": "ACME"}, refusal: apicode.FenceWriter},
			{why: "a person at a browser", caller: person, path: map[string]string{"key": "ACME"}, refusal: apicode.FenceWriter},
		}},
		{"PUT /api/v2/issues/{key}/role-holder-set", []callerCase{
			{why: "the shared token naming another session", caller: shared, path: map[string]string{"key": "ACME-1"}, body: strangerBody, refusal: apicode.RoleHolderForbidden},
			{why: "the shared token naming the project's daemon", caller: shared, path: map[string]string{"key": "ACME-1"}, body: daemonBody, admitted: true},
		}},
		{"POST /api/v1/projects/{key}/results", []callerCase{
			{why: "a personal token that holds person", caller: personToken, refusal: apicode.ResultsScopeRequired},
			{why: "a person at a browser", caller: person, refusal: apicode.ResultsScopeRequired},
			{why: "a CI job's results token", caller: results, admitted: true},
		}},
		{"POST /api/v2/projects/{key}/spec-check-results", []callerCase{
			{why: "a personal token that holds person", caller: personToken, refusal: apicode.ResultsScopeRequired},
			{why: "a person at a browser", caller: person, refusal: apicode.ResultsScopeRequired},
			{why: "a CI job's results token", caller: results, admitted: true},
		}},
		{"PUT /api/v1/asks/{id}/followers/{session_id}", []callerCase{
			{why: "a broker token proving another session", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-2"}, body: "{}", refusal: apicode.FollowerForbidden},
			{why: "a broker token proving the path's session", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-1"}, body: "{}", admitted: true},
			{why: "an account entry's broker token proving another session, on an ask the hidden-target check marked, refused as on a missing ask",
				caller: accountEntry, dpop: true, path: map[string]string{"id": hiddenAsk, "session_id": "s-2"}, body: "{}", hidden: true, refusal: apicode.FollowerForbidden},
			{why: "a personal token that holds person, for another session", caller: personToken, path: map[string]string{"session_id": "s-2"}, body: "{}", admitted: true},
			{why: "a person at a browser", caller: person, path: map[string]string{"session_id": "s-2"}, admitted: true},
		}},
		{"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}", []callerCase{
			{why: "a broker token proving another session, with no body", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-2"}, decode: true, refusal: apicode.OAuthScopeRequired, challenge: personChallenge},
			{why: "a broker token proving the path's session, with no body", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-1"}, decode: true, admitted: true},
			{why: "the shared token naming another session", caller: shared, path: map[string]string{"session_id": "s-2"}, decode: true, body: pathSessionBody, refusal: apicode.OAuthScopeRequired, challenge: personChallenge},
			{why: "a broker token proving another session, whose body names the path's", caller: session("s-2"), dpop: true, path: map[string]string{"session_id": "s-1"}, decode: true, body: pathSessionBody, refusal: apicode.OAuthScopeRequired, challenge: personChallenge},
			{why: "the shared token naming the path's session", caller: shared, path: map[string]string{"session_id": "s-1"}, decode: true, body: pathSessionBody, refusal: apicode.OAuthScopeRequired, challenge: personChallenge},
			{why: "the shared token naming no session", caller: shared, path: map[string]string{"session_id": "s-1"}, decode: true, refusal: apicode.OAuthScopeRequired, challenge: personChallenge},
			{why: "a personal token that holds person, for another session", caller: personToken, path: map[string]string{"session_id": "s-2"}, decode: true, admitted: true},
			{why: "a person at a browser", caller: person, path: map[string]string{"session_id": "s-2"}, decode: true, admitted: true},
		}},
		{"PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report", []callerCase{
			{why: "a broker token proving another session", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-2"}, body: "{}", decode: true, refusal: apicode.SessionScope},
			{why: "a broker token proving the path's session", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-1"}, body: "{}", decode: true, admitted: true},
			{why: "the shared token naming another session", caller: shared, path: map[string]string{"session_id": "s-2"}, body: pathSessionBody, decode: true, refusal: apicode.SessionScope},
			{why: "the shared token naming the path's session", caller: shared, path: map[string]string{"session_id": "s-1"}, body: pathSessionBody, decode: true, admitted: true},
			{why: "the shared token naming no session, which the handler refuses", caller: shared, path: map[string]string{"session_id": "s-1"}, body: "{}", decode: true, admitted: true},
			{why: "a person at a browser", caller: person, path: map[string]string{"session_id": "s-1"}, body: "{}", decode: true, refusal: apicode.SessionScope},
		}},
		{"GET /api/v2/covered-repositories", []callerCase{
			{why: "a caller that resolves to nobody", caller: unresolved, refusal: apicode.Code{}},
			{why: "a person at a browser", caller: person, refusal: apicode.ServiceCallerRequired},
			{why: "a personal token that holds person", caller: personToken, refusal: apicode.ServiceCallerRequired},
			{why: "the shared token", caller: shared, refusal: apicode.ServiceCallerRequired},
			{why: "a session's broker token", caller: session("s-1"), dpop: true, refusal: apicode.ServiceCallerRequired},
			{why: "a verified service account", caller: serviceAccount("system:serviceaccount:other:other"), admitted: true},
			{why: "a verified service account the project repositories' readers list", caller: serviceAccount(listedReader), admitted: true},
			{why: "a service account that acts for a person", caller: serviceAccountOf("system:serviceaccount:other:other", new("alice@example.com")), refusal: apicode.ServiceCallerRequired},
			{why: "a service-account credential that names no service", caller: *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Credential: &model.Credential{ServiceAccount: true}}}), refusal: apicode.ServiceCallerRequired},
			{why: "a service named on a credential that is no service account's and names no project scope", caller: *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Service: new("example/job"), Credential: &model.Credential{}}}), dpop: true, refusal: apicode.ServiceCallerRequired},
			{why: "a job's broker token naming its one project", caller: jobToken, dpop: true, refusal: apicode.ServiceCallerRequired},
			{why: "an account entry's broker token naming no person and no project", caller: accountEntry, dpop: true, admitted: true},
		}},
		{"GET /api/v2/legion/admission-blocks", []callerCase{
			{why: "a caller that resolves to nobody", caller: unresolved, refusal: apicode.Code{}},
			{why: "a person at a browser", caller: person, admitted: true},
			{why: "a personal token that holds person", caller: personToken, admitted: true},
			{why: "the shared token", caller: shared, admitted: true},
			{why: "a session's broker token that names no project", caller: session("s-1"), dpop: true, admitted: true},
			{why: "a broker token that names one project", caller: jobToken, dpop: true, refusal: apicode.ProjectScope},
		}},
		{"PUT /api/v2/projects/{key}/controller", []callerCase{
			{why: "a caller that resolves to nobody", caller: unresolved, path: map[string]string{"key": "ACME"}, refusal: apicode.Code{}},
			{why: "a person at a browser", caller: person, path: map[string]string{"key": "ACME"}, body: controllerClear, decode: true, admitted: true},
			{why: "a personal token that holds person, whose body names no writer, told so before the rule judges it, as the handler did", caller: personToken,
				path: map[string]string{"key": "ACME"}, body: controllerClear, decode: true, refusal: apicode.ActorKind},
			{why: "the project's daemon on its own broker token", caller: daemonToken("ACME", true), dpop: true, path: map[string]string{"key": "ACME"},
				body: controllerPublication, decode: true, admitted: true},
			{why: "the shared token, whose body names no writer, told so before the rule judges it, as the handler did", caller: shared,
				path: map[string]string{"key": "ACME"}, body: controllerClear, decode: true, refusal: apicode.ActorKind},
			{why: "the shared token publishing a controller", caller: shared, path: map[string]string{"key": "ACME"},
				body: `{"actor":{"kind":"session","id":"someone-else"},"session":"s-new","revision":2}`, decode: true,
				refusal: apicode.RoleHolderForbidden},
			{why: "the shared token clearing the controller", caller: shared, path: map[string]string{"key": "ACME"},
				body: `{"actor":{"kind":"session","id":"someone-else"},"session":null}`, decode: true,
				refusal: apicode.RoleHolderForbidden},
			{why: "a session's broker token", caller: session("s-1"), dpop: true, path: map[string]string{"key": "ACME"}, body: controllerClear, decode: true,
				refusal: apicode.RoleHolderForbidden},
			{why: "another project's daemon", caller: daemonToken("OTHER", true), dpop: true, path: map[string]string{"key": "ACME"}, body: controllerPublication, decode: true,
				refusal: apicode.RoleHolderForbidden},
			{why: "the project's daemon session on a token without legion-status", caller: daemonToken("ACME", false), dpop: true, path: map[string]string{"key": "ACME"},
				body: controllerPublication, decode: true, refusal: apicode.RoleHolderForbidden},
		}},
		{"GET /api/v2/projects/{key}/exclusion-roster", []callerCase{
			{why: "a caller that resolves to nobody", caller: unresolved, path: map[string]string{"key": "ACME"}, refusal: apicode.Code{}},
			{why: "a person at a browser", caller: person, path: map[string]string{"key": "ACME"}, refusal: apicode.ServiceCallerRequired},
			{why: "the read-only broker token of a service the readers do not list", caller: rosterReader("another-reader"), dpop: true,
				path: map[string]string{"key": "ACME"}, refusal: apicode.ServiceCallerRequired},
			{why: "the read-only broker token of the service the readers list for the project", caller: rosterReader(listedRosterReader), dpop: true,
				path: map[string]string{"key": "ACME"}, admitted: true},
		}},
		{"GET /api/v2/me/github-account", []callerCase{
			{why: "a caller that resolves to nobody", caller: unresolved, refusal: apicode.Code{}},
			{why: "a personal token that holds person", caller: personToken, refusal: apicode.BrowserSignInRequired},
			{why: "the shared token", caller: shared, refusal: apicode.BrowserSignInRequired},
			{why: "a person at a browser", caller: person, admitted: true},
		}},
		{"GET /api/v2/me/push", []callerCase{
			{why: "a person at a browser", caller: person, admitted: true},
			{why: "a personal token that holds person", caller: personToken, refusal: apicode.BrowserSignInRequired},
			{why: "the shared token", caller: shared, refusal: apicode.BrowserSignInRequired},
		}},
		{"GET /api/v2" + access.ProjectRepositoriesPatternForTest, []callerCase{
			{why: "a person at a browser", caller: person, refusal: apicode.ProjectRepositoryReaderRequired},
			{why: "the shared token", caller: shared, refusal: apicode.ProjectRepositoryReaderRequired},
			{why: "a service account the readers do not list", caller: serviceAccount("system:serviceaccount:other:other"), refusal: apicode.ProjectRepositoryReaderRequired},
			{why: "a service account the readers list", caller: serviceAccount(listedReader), admitted: true},
		}},
		{"GET /api/v2" + access.ProjectPrivacyStatePatternForTest, []callerCase{
			{why: "a service account the stores do not list", caller: serviceAccount("system:serviceaccount:other:other"), refusal: apicode.PrivacyStoreRequired},
			{why: "a listed store", caller: serviceAccount(listedReader), admitted: true},
		}},
		{"PUT /api/v2" + access.ProjectPrivacyAckPatternForTest, privacyAckCases},
		{"GET /api/v2/access/person", []callerCase{
			{why: "a person at a browser", caller: person, refusal: apicode.AccessAccountRequired},
			{why: "the shared token", caller: shared, refusal: apicode.AccessAccountRequired},
			{why: "a personal token that holds person", caller: personToken, refusal: apicode.AccessAccountRequired},
			{why: "a service account the access accounts do not list", caller: serviceAccount("system:serviceaccount:other:other"), refusal: apicode.AccessAccountRequired},
			{why: "a service account the access accounts list", caller: serviceAccount(listedAccessAccount), admitted: true},
		}},
		{"POST /api/internal/access/logins", []callerCase{
			{why: "a person at a browser", caller: person, refusal: apicode.AccessAccountRequired},
			{why: "a session's own token", caller: session("s-1"), dpop: true, refusal: apicode.AccessAccountRequired},
			{why: "a service account the access accounts do not list", caller: serviceAccount("system:serviceaccount:other:other"), refusal: apicode.AccessAccountRequired},
			{why: "a service account the access accounts list", caller: serviceAccount(listedAccessAccount), admitted: true},
		}},
		{"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}", reportCases(true)},
		{"DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}", reportCases(true)},
		{"PUT /api/v2/issues/{key}/runs/{run}/report-returns/{receipt}", reportCases(true)},
		{"PUT /api/v2/issues/{key}/runs/{run}/report-applications/{receipt}", reportCases(true)},
		{callerfixture.ReportWriteRow, reportCases(false)},
		{apitest.LatestReportReadRow, reportCases(false)},
		{apitest.ReceiptReportReadRow, reportCases(false)},
		{apitest.InternalReportReadRow, reportCases(false)},
		{"POST /api/v2/session-moves", []callerCase{
			{why: "a person at a browser", caller: person, refusal: apicode.NotAuthor},
			{why: "a personal token that holds person", caller: personToken, refusal: apicode.NotAuthor},
			{why: "a person's pod's token", caller: podToken, dpop: true, refusal: apicode.NotAuthor},
			{why: "a broker token minted on a box for another session", caller: boxToken("s-box", "s-other"), dpop: true, refusal: apicode.NotAuthor},
			{why: "a session's own box sign-in token", caller: boxToken("s-box", "s-box"), dpop: true, admitted: true},
			{why: "a session's own box sign-in token whose owner folds to no login", caller: func() core.ResolvedCallerForTest {
				caller := boxToken("s-box", "s-box")
				core.ResolvedCallerActorForTest(&caller).Owner = new("  ")
				return caller
			}(), dpop: true, refusal: apicode.NotAuthor},
		}},
		{"POST /api/v2/session-moves/assign", []callerCase{
			{why: "a person at a browser", caller: person, refusal: apicode.SessionMoveConsumerRequired},
			{why: "the shared token", caller: shared, refusal: apicode.SessionMoveConsumerRequired},
			{why: "a service account the consumers do not list", caller: serviceAccount("system:serviceaccount:other:other"), refusal: apicode.SessionMoveConsumerRequired},
			{why: "a service account the consumers list", caller: serviceAccount(listedSessionMoveConsumer), admitted: true},
		}},
		{"POST /api/v2/session-moves/consume", []callerCase{
			{why: "a session's own box sign-in token", caller: boxToken("s-box", "s-box"), dpop: true, refusal: apicode.SessionMoveConsumerRequired},
			{why: "a service account the consumers list", caller: serviceAccount(listedSessionMoveConsumer), admitted: true},
		}},
		{"GET /api/v2/members", []callerCase{
			{why: "an administrator at a browser", caller: person, viewer: alice, admitted: true},
			{why: "an administrator at a browser whose viewer the sight gate did not carry", caller: person, refusal: apicode.AdminRequired},
			{why: "an administrator at a browser who is a restricted member", caller: person, viewer: restricted, refusal: apicode.AdminRequired},
			{why: "a full member at a browser whom the administrators do not list", caller: outsider, viewer: outside, refusal: apicode.AdminRequired},
			{why: "an administrator's personal token that holds person", caller: personToken, viewer: alice, refusal: apicode.AdminRequired},
			{why: "the shared token", caller: shared, refusal: apicode.OAuthScopeRequired, challenge: personChallenge},
		}},
		{"PUT /api/v2/settings/delivery", []callerCase{
			{why: "a person at a browser, which holds settings", caller: person, admitted: true},
			{why: "a personal token that holds person and approve", caller: approveToken, refusal: apicode.OAuthScopeRequired, challenge: settingsChallenge},
			{why: "a broker token that proves a session", caller: session("s-1"), dpop: true, refusal: apicode.OAuthScopeRequired, challenge: settingsChallenge},
		}},
		{"PATCH /api/v2/settings", []callerCase{
			{why: "a person at a browser, which holds settings", caller: person, admitted: true},
			{why: "a personal token that holds person and approve", caller: approveToken, refusal: apicode.OAuthScopeRequired, challenge: settingsChallenge},
			{why: "a broker token that proves a session", caller: session("s-1"), dpop: true, refusal: apicode.OAuthScopeRequired, challenge: settingsChallenge},
		}},
		{"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}", []callerCase{
			{why: "a person at a browser, which holds settings", caller: person, admitted: true},
			{why: "the shared token", caller: shared, refusal: apicode.OAuthScopeRequired, challenge: settingsChallenge},
			{why: "a personal token that holds person and approve", caller: approveToken, refusal: apicode.OAuthScopeRequired, challenge: settingsChallenge},
			{why: "a broker token that proves a session, for the controller gate to judge", caller: session("s-1"), dpop: true, admitted: true},
		}},
		{"PATCH /api/v2/people/{email}", []callerCase{
			{why: "an administrator at a browser", caller: person, viewer: alice, path: email, body: registration, admitted: true},
			{why: "a full member at a browser whom the administrators do not list", caller: outsider, viewer: outside, path: email, body: registration,
				refusal: apicode.AdminRequired},
			{why: "an administrator's personal token that holds person and approve", caller: approveToken, viewer: alice, path: email, body: registration,
				refusal: apicode.AdminRequired},
			{why: "an administrator's personal token that holds person alone", caller: personToken, viewer: alice, path: email, body: registration,
				refusal: apicode.OAuthScopeRequired, challenge: approveChallenge},
		}},
		{"PUT /api/v2/members/{email}", []callerCase{
			{why: "an administrator at a browser", caller: person, viewer: alice, path: email, body: memberKind, admitted: true},
			{why: "a full member at a browser whom the administrators do not list", caller: outsider, viewer: outside, path: email, body: memberKind,
				refusal: apicode.AdminRequired},
			{why: "an administrator's personal token that holds person and approve", caller: approveToken, viewer: alice, path: email, body: memberKind,
				refusal: apicode.AdminRequired},
			{why: "an administrator's personal token that holds person alone", caller: personToken, viewer: alice, path: email, body: memberKind,
				refusal: apicode.OAuthScopeRequired, challenge: approveChallenge},
		}},
	}
	issueCreatorRules := []struct {
		on    bool
		route string
		cases []callerCase
	}{
		{true, "POST /api/v1/issues", []callerCase{
			{why: "with the setting on, a caller that resolves to nobody", caller: unresolved, refusal: apicode.Code{}},
			{why: "with the setting on, the shared token, which holds neither scope", caller: shared, refusal: apicode.IssueCreateScopeRequired, challenge: issueCreateChallenge},
			{why: "with the setting on, a session's broker token, which holds neither scope", caller: session("s-1"), dpop: true, refusal: apicode.IssueCreateScopeRequired, challenge: issueCreateChallenge},
			{why: "with the setting on, a personal token that holds issue-create alone", caller: issueCreateToken, admitted: true},
			{why: "with the setting on, a personal token that holds person", caller: personToken, admitted: true},
			{why: "with the setting on, a person at a browser", caller: person, admitted: true},
			{why: "with the setting on, a controller's token that holds issue-create and names one project, whatever project its body names",
				caller: controllerToken, dpop: true, body: `{"project":"OTHER","title":"Another project's issue"}`, admitted: true},
			{why: "with the setting on, another project's Legion daemon on its broker token, which holds legion-status and neither scope",
				caller: daemonToken("OTHER", true), dpop: true, refusal: apicode.IssueCreateScopeRequired, challenge: issueCreateChallenge},
		}},
		{true, "POST /api/v2/issues", []callerCase{
			{why: "with the setting on, the shared token, which holds neither scope", caller: shared, refusal: apicode.IssueCreateScopeRequired, challenge: issueCreateChallenge},
			{why: "with the setting on, a personal token that holds issue-create alone", caller: issueCreateToken, admitted: true},
			{why: "with the setting on, a personal token that holds person", caller: personToken, admitted: true},
		}},
		{false, "POST /api/v1/issues", []callerCase{
			{why: "with the setting off, a caller that resolves to nobody", caller: unresolved, refusal: apicode.Code{}},
			{why: "with the setting off, the shared token", caller: shared, admitted: true},
			{why: "with the setting off, a session's broker token", caller: session("s-1"), dpop: true, admitted: true},
			{why: "with the setting off, another project's Legion daemon on its broker token", caller: daemonToken("OTHER", true), dpop: true, admitted: true},
		}},
		{false, "POST /api/v2/issues", []callerCase{
			{why: "with the setting off, the shared token", caller: shared, admitted: true},
		}},
	}
	type gatedRoute struct {
		served *api.ServerForTest
		route  string
		cases  []callerCase
	}
	readers := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{ProjectRepositoryReaders: []core.ServiceSubject{{Subject: listedReader}},
		PrivacyStores:          core.PrivacyStores{{Subject: listedReader}: "archive", {Subject: listedAccessAccount}: "transcripts"},
		AccessAccounts:         []core.ServiceSubject{{Subject: listedAccessAccount}},
		SessionMoveConsumers:   []core.ServiceSubject{{Subject: listedSessionMoveConsumer}},
		ExclusionRosterReaders: map[string]string{"ACME": listedRosterReader}, Admins: []string{"alice@example.com"}}})
	documents := storetest.Open(t)
	apitest.SeedExec(t, documents, "the document whose subscribers a session removes", `
		with project as (insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice') returning key)
		insert into artifacts (id, project_key, slug, name, kind, created_by)
		select '`+followedDocument+`', key, 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}' from project`)
	holder := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Store: documents}})
	var gated []gatedRoute
	for _, rule := range rules {
		served := readers
		if rule.route == "DELETE /api/v2/artifacts/{id}/subscribers/{session_id}" {
			served = holder
		}
		gated = append(gated, gatedRoute{served, rule.route, rule.cases})
	}
	gated = append(gated, gatedRoute{api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Store: storetest.Open(t)}}), "PUT /api/v2/projects/{key}/controller", []callerCase{
		{why: "a personal token that holds person, naming the session it writes as", caller: personToken, path: map[string]string{"key": "ACME"},
			body: `{"actor":{"kind":"session","id":"s-person"},"session":null}`, decode: true, admitted: true},
	}})
	for _, rule := range issueCreatorRules {
		gated = append(gated, gatedRoute{api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{IssueCreateScope: rule.on}}), rule.route, rule.cases})
	}
	scopelessToken := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Owner: new("alice@example.com"), Credential: &model.Credential{TokenID: "t"}}})
	runGrantRules := []struct {
		identity identity.Identity
		cases    []callerCase
	}{
		{identity.HeaderIdentity{}, []callerCase{
			{why: "a person at a browser whose sign-in a run's grant names", caller: person, admitted: true},
			{why: "a personal token that holds person", caller: personToken, admitted: true},
			{why: "a personal token that holds no scope", caller: scopelessToken, refusal: apicode.OAuthScopeRequired, challenge: personChallenge},
			{why: "a person's pod's token, which no run's grant names", caller: podToken, dpop: true, refusal: apicode.RunNeedsPersonCredential},
			{why: "the shared token, which no run's grant names", caller: shared, refusal: apicode.RunNeedsPersonCredential},
		}},
		{nil, []callerCase{
			{why: "a person at a browser whose sign-in no run's grant names", caller: person, refusal: apicode.RunNeedsPersonCredential},
		}},
	}
	for _, rule := range runGrantRules {
		gated = append(gated, gatedRoute{api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Identity: rule.identity}}), "POST /api/v2/going-runs", rule.cases})
	}
	for _, identity := range []identity.Identity{identity.HeaderIdentity{}, identity.IAPIdentity{}} {
		served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Identity: identity}})
		gated = append(gated,
			gatedRoute{served, "PUT /api/v2/going-runs/{id}/plan-review", []callerCase{
				{why: "the signed-in person reviewing a plan", caller: person, admitted: true},
				{why: "a personal token holding person and approve is no sign-in", caller: approveToken, refusal: apicode.OAuthScopeRequired},
				{why: "person alone cannot approve", caller: personToken, refusal: apicode.OAuthScopeRequired, challenge: approveChallenge},
				{why: "the shared token lacks person", caller: shared, refusal: apicode.OAuthScopeRequired, challenge: personChallenge},
			}},
			gatedRoute{served, "PUT /api/v2/going-runs/{id}/reversal", []callerCase{
				{why: "the signed-in person reversing a run", caller: person, admitted: true},
				{why: "a personal token holding person is no sign-in", caller: personToken, refusal: apicode.OAuthScopeRequired},
				{why: "a personal token holding approve is still no sign-in", caller: approveToken, refusal: apicode.OAuthScopeRequired},
				{why: "the shared token lacks person", caller: shared, refusal: apicode.OAuthScopeRequired, challenge: personChallenge},
			}},
		)
	}
	for _, rule := range gated {
		route, ok := routes[rule.route]
		if !ok {
			t.Fatalf("the route table holds no %s", rule.route)
		}
		served := rule.served
		for _, c := range rule.cases {
			t.Run(requestkit.CallerKindNameForTest(route.Caller.Kind)+"/"+rule.route+"/"+c.why, func(t *testing.T) {
				t.Parallel()
				reached := 0
				var received []byte
				var preparedUpload *documentkit.ArtifactUploadPreparationForTest
				late := api.ServerGateCallerRuleLateForTest(served, route, func(_ http.ResponseWriter, r *http.Request) {
					reached++
					preparedUpload = apidocuments.PreparedArtifactUploadForTest(r)
					if preparedUpload != nil {
						received = bytes.Clone(documentkit.ArtifactUploadInputContentForTest(documentkit.ArtifactUploadPreparationInputForTest(preparedUpload)))
					} else {
						received, _ = io.ReadAll(r.Body)
					}
				})
				if c.decode {
					late = api.ServerReadV2BodyForTest(served, usecases.MustV2DecoderForTest(route), late)
				}
				if core.CallerKindFactsOfForTest(route.Caller.Kind).FenceRefuses != nil {
					late = api.ServerFenceDaemonWritesForTest(served, route, late)
				}
				gate := api.ServerGateCallerScopesForTest(served, route, api.ServerGateCallerRuleForTest(served, route, late))
				build := func() *http.Request {
					request := httptest.NewRequest(route.Method, route.Pattern, strings.NewReader(c.body))
					request.Header.Set("Content-Type", "application/json")
					if c.length != 0 {
						request.ContentLength = c.length
					}
					if c.dpop {
						request.Header.Set("Authorization", "DPoP presented")
					}
					if usecases.KeyedMethodForTest(route) && !(core.CallerKindFactsOwnSessionOfForTest(core.CallerKindFactsOfForTest(route.Caller.Kind)) && !core.ApiRouteDecodedForTest(route)) {
						request.Header.Set(contracts.IdempotencyKeyHeader, callerCaseKey)
					}
					for name, value := range c.path {
						request.SetPathValue(name, value)
					}
					if c.hidden {
						request, _ = access.MarkPathIDHiddenForTest(request)
					}
					if c.viewer != nil {
						request = request.WithContext(core.WithHeldViewerForTest(request.Context(), *c.viewer))
					}
					if route.Caller.Kind == routing.CallerSubscriptionRemover && routing.PatternNames(route.Pattern, "id") {
						request.SetPathValue("id", followedDocument)
					}
					return request
				}
				request := build()
				request = request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, c.caller))
				response := httptest.NewRecorder()
				api.WithAPIVersionForTest(route.Version, gate)(response, request)
				scoped := core.ResolvedCallerErrForTest(&c.caller) == nil && !slices.ContainsFunc(requestkit.CallerRuleScopesForTest(route.Caller), func(scope string) bool {
					return !core.ResolvedCallerActorForTest(&c.caller).Credential.Holds(scope)
				})
				inHandlersPlace := scoped && !c.admitted && c.refusal != apicode.SessionScope
				if named := response.Header().Get(contracts.IdempotencyKeyHeader); named != "" {
					t.Fatalf("the answer %d %s names the request's Idempotency-Key %q back", response.Code, response.Body.String(), named)
				}
				wantCacheControl := ""
				if inHandlersPlace {
					wantCacheControl = route.CacheControl
				}
				if cacheControl := response.Header().Get("Cache-Control"); cacheControl != wantCacheControl {
					t.Fatalf("the answer %d %s carries Cache-Control %q, want %q", response.Code, response.Body.String(), cacheControl, wantCacheControl)
				}
				if scoped && !c.decode {
					admits, lateRefusal := callerRuleAdmits(served, route, build(), (*core.ResolvedCallerActorForTest(&c.caller)), core.ResolvedCallerHumanForTest(&c.caller))
					if admits != c.admitted {
						t.Errorf("callerRuleAdmits answers %t of a caller the gate answered %d %s", admits, response.Code, response.Body.String())
					}
					holdsPerson := core.ResolvedCallerActorForTest(&c.caller).Credential.Holds(model.ScopePerson)
					if own := core.CallerRuleRefusalCodeForTest(route.Caller); !admits && !own.IsZero() && c.refusal == own && lateRefusal != refusalIsLate(route.Caller, holdsPerson) {
						t.Errorf("callerRuleAdmits answers late %t of the rule's own refusal, and refusalIsLate(%t) answers %t", lateRefusal, holdsPerson, !lateRefusal)
					}
				}
				if c.admitted {
					if reached != 1 {
						t.Fatalf("the gate refused a caller the rule admits: %d %s", response.Code, response.Body.String())
					}
					if preparedUpload != nil {
						var sent documentkit.JsonArtifactUploadForTest
						if err := json.Unmarshal([]byte(c.body), &sent); err != nil {
							t.Fatal(err)
						}
						if documentkit.ArtifactUploadPreparationErrForTest(preparedUpload) != nil || !bytes.Equal(received, []byte(core.DerefForTest(sent.Content))) {
							t.Fatalf("the prepared upload: content=%q error=%v, want content=%q", received, documentkit.ArtifactUploadPreparationErrForTest(preparedUpload), core.DerefForTest(sent.Content))
						}
					} else if string(received) != c.body {
						t.Fatalf("the layer behind the gate read %d bytes of the body, want the %d sent", len(received), len(c.body))
					}
					return
				}
				if reached != 0 {
					t.Fatalf("the gate admitted a caller the rule refuses (%d %s)", response.Code, response.Body.String())
				}
				var body struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
					t.Fatalf("the refusal is no JSON error: %d %s", response.Code, response.Body.String())
				}
				code := c.refusal
				if code.IsZero() {
					code, _ = identity.Refusal(identity.ErrNoIdentity)
				}
				name, status, _, _ := apirefusal.RenderCode(core.ApiRouteRefusalFormForTest(route), code, 0)
				if body.Code != name || response.Code != status {
					t.Fatalf("the refusal is %d %s, want %d %s: %s", response.Code, body.Code, status, name, response.Body.String())
				}
				if challenge := response.Header().Get("WWW-Authenticate"); c.challenge != "" && challenge != c.challenge {
					t.Fatalf("the refusal's challenge is %q, want %q", challenge, c.challenge)
				}
			})
		}
	}
}

func callerRuleAdmits(s *api.ServerForTest, route core.ApiRouteForTest, r *http.Request, actor model.Actor, human bool) (admits, late bool) {
	admitted := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: actor, Human: human})
	r = r.WithContext(context.WithValue(context.WithValue(r.Context(), core.ResolvedCallerKeyForTest{}, admitted), core.AdmittedCallerKeyForTest{}, admitted))
	facts := core.CallerKindFactsOfForTest(route.Caller.Kind)
	if gate := core.CallerKindFactsSocketGateForTest(&facts); gate != nil {
		gate(s.Server, func(http.ResponseWriter, *http.Request) { admits = true })(httptest.NewRecorder(), r)
		return admits, false
	}
	if core.CallerKindFactsScopeRefusesForTest(&facts) != nil && core.CallerKindFactsScopeRefusesForTest(&facts)(s.Server, r, actor, human) {
		return false, false
	}
	early := false
	lateParts := api.ServerGateControllerRuleForTest(s, route, api.ServerGateCallerRuleLateForTest(s, route, func(http.ResponseWriter, *http.Request) { admits = true }))
	if facts.FenceRefuses != nil {
		lateParts = api.ServerFenceDaemonWritesForTest(s, route, lateParts)
	}
	api.ServerGateCallerRuleForTest(s, route, func(w http.ResponseWriter, r *http.Request) {
		early = true
		if _, read := core.ViewerFromForTest(r.Context()); !read && api.ServerDepsForTest(s).Store != nil {
			r = core.RequestWithViewerForTest(r, actor)
			_, _ = api.ServerRequestViewerForTest(s, r.Context())
		}
		lateParts(w, r)
	})(httptest.NewRecorder(), r)
	return admits, early && !admits
}

func refusalIsLate(rule routing.Caller, holdsPerson bool) bool {
	facts := core.CallerKindFactsOfForTest(rule.Kind)
	early, late := core.CallerKindFactsRefusesForTest(&facts) != nil || core.CallerKindFactsRefusesUnlistedForTest(&facts), core.CallerKindFactsLateRefusesForTest(&facts) != nil || core.CallerKindFactsLateRefusesUnlistedForTest(&facts) || core.CallerKindFactsLateGateForTest(&facts) != nil || facts.FenceRefuses != nil
	return late && (!early || !holdsPerson)
}
