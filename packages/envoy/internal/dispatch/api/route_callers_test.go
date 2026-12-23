package api

import (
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

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestEveryRouteDeclaresWhoMayCallIt holds every mount of the API to a caller rule the router can
// enforce: every row of the route table, with the test hooks off and on, at each version it mounts
// at, and each socket of socketMounts, on a server whose document service serves the document
// socket. It fails for a row or a socket that states no rule or one register cannot mount
// (callerRuleRefusals), for a mount register makes that no declaration names, and for a row or a
// socket nothing mounts. It logs each row and each socket with its rule, and how many routes state
// each kind of rule.
func TestEveryRouteDeclaresWhoMayCallIt(t *testing.T) {
	t.Parallel()
	for _, hooks := range []bool{false, true} {
		t.Run(fmt.Sprintf("test hooks %t", hooks), func(t *testing.T) {
			routes := (&server{deps: Deps{TestHooksEnabled: hooks}}).routes()
			if refused := callerRuleRefusals(routes, socketMounts); len(refused) > 0 {
				t.Fatalf("%d declarations state no caller rule the router can enforce:\n\t%s", len(refused), strings.Join(refused, "\n\t"))
			}
			declared := map[string]bool{}
			kinds := map[string]int{}
			for _, route := range routes {
				declared[route.Method+" "+route.Pattern] = true
				kinds[route.Caller.Kind.String()]++
				t.Logf("%s %s: %s", route.Method, route.Pattern, ruleText(route.Caller))
			}
			mux := &routing.RecordingMux{}
			register(mux, t.Context(), Deps{TestHooksEnabled: hooks, Docs: callerDocumentService{}})
			mounted := map[string]bool{}
			for _, mount := range mux.Mounts {
				mounted[mount.Pattern] = true
				socket := slices.ContainsFunc(socketMounts, func(s routeDecl) bool { return s.Method+" "+s.Pattern == mount.Pattern })
				if !declared[mount.Pattern] && !socket {
					t.Errorf("register mounts %s, which no row of the route table and no socket of socketMounts declares", mount.Pattern)
				}
			}
			for _, name := range slices.Sorted(maps.Keys(declared)) {
				if !mounted[name] {
					t.Errorf("%s is a row of the route table and register mounts nothing at it", name)
				}
			}
			for _, socket := range socketMounts {
				if !mounted[socket.Method+" "+socket.Pattern] {
					t.Errorf("the socket %s %s is declared in socketMounts and register mounts nothing at it", socket.Method, socket.Pattern)
				}
			}
			t.Logf("%d routes; by caller rule: %v", len(routes), kinds)
		})
	}
	for _, socket := range []string{liveSocketPattern, documentSocketPath.Pattern()} {
		rule := declaredSocket(socket).Caller
		t.Logf("the socket GET %s: %s", socket, ruleText(rule))
	}
}

// ruleText is rule as TestEveryRouteDeclaresWhoMayCallIt logs it: its kind, the scopes it implies
// and the code it refuses a caller of a kind it does not admit with, where it names either.
func ruleText(rule callerRule) string {
	text := rule.Kind.String()
	if scopes := rule.scopes(); len(scopes) > 0 {
		text += " (scopes " + strings.Join(scopes, ", ") + ")"
	}
	if code := rule.refusalCode(); !code.IsZero() {
		text += " (refuses " + strconv.Itoa(code.Status()) + " " + code.Name() + ")"
	}
	return text
}

// TestRegisterRefusesARouteWithNoCallerRule: register refuses a table that holds a route the
// router cannot hold to a caller rule, naming it (callerRuleRefusals): a route file's declaration
// and a row file's row with no rule, a bearer rule naming no code or one no bearer route gives, a
// rule of any other kind naming a code of its own, which its kind fixes, a Legion daemon's rule
// naming no record, a rule that reads a path value its route's path does not hold, a write into
// the session its path names whose rule holds no session, a route that admits no credential and
// writes or resolves an id written short, and a route whose rule is a socket's, whose gate no row
// mounts. The table as it stands is refused nothing.
func TestRegisterRefusesARouteWithNoCallerRule(t *testing.T) {
	// Not parallel: it writes the package variables routeRegistry and rowRegistry, the
	// declarations every server of the package reads at register (plantedRefusal).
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
		change     func(*routeDecl)
	}{
		{"a route file's declaration with no rule", "GET /api/v1/limits", func(route *routeDecl) { route.Caller = callerRule{} }},
		{"a bearer rule with no refusal", "POST /api/v1/comments/{id}/reply", func(route *routeDecl) { route.Caller.Refusal = apicode.Code{} }},
		{"a bearer rule naming a code no bearer route gives", "POST /api/v1/comments/{id}/reply", func(route *routeDecl) { route.Caller.Refusal = apicode.StepWriter }},
		{"a Legion daemon's rule naming a code", "PUT /api/v1/issues/{key}/steps/{id}", func(route *routeDecl) { route.Caller.Refusal = apicode.StepWriter }},
		{"a Legion daemon's rule with no record", "PUT /api/v1/issues/{key}/plans/{id}", func(route *routeDecl) { route.Caller.Record = "" }},
		{"a results token's rule naming another kind's code", "POST /api/v1/projects/{key}/results", func(route *routeDecl) { route.Caller.Refusal = apicode.FollowerForbidden }},
		{"a follower's rule naming a code", "PUT /api/v1/asks/{id}/followers/{session_id}", func(route *routeDecl) { route.Caller.Refusal = apicode.FollowerForbidden }},
		{"a signed-in rule naming a code", "GET /api/v1/whoami", func(route *routeDecl) { route.Caller.Refusal = apicode.BrowserSignInRequired }},
		{"a write into the path's session that holds no session", "POST /api/v1/agents/{session_id}/artifacts", func(route *routeDecl) { route.Caller = callerRule{Kind: callerSignedIn} }},
		{"a Legion daemon's rule on a path that names no issue", "GET /api/v1/limits", func(route *routeDecl) {
			route.Caller = callerRule{Kind: callerLegionDaemon, Record: "a step record"}
		}},
		{"a project controller's rule on a path that names no project", "GET /api/v1/limits", func(route *routeDecl) {
			route.Caller = callerRule{Kind: callerProjectController}
		}},
		{"a follower's rule on a path that names no session", "GET /api/v1/limits", func(route *routeDecl) {
			route.Caller = callerRule{Kind: callerFollower}
		}},
		{"a subscription remover's rule on a path that names no session", "GET /api/v1/limits", func(route *routeDecl) {
			route.Caller = callerRule{Kind: callerSubscriptionRemover}
		}},
		{"an own-session rule on a route that writes into no session", "GET /api/v1/limits", func(route *routeDecl) {
			route.Caller = callerRule{Kind: callerOwnSession}
		}},
		{"a keyed write that admits no credential", "POST /api/v1/going/requests", func(route *routeDecl) {
			route.Caller = callerRule{Kind: callerNone}
		}},
		{"an unkeyed write that admits no credential", "DELETE /api/v1/issues/{key}/subscribers/{session_id}", func(route *routeDecl) {
			route.Caller = callerRule{Kind: callerNone}
		}},
		{"a read that admits no credential and resolves an id written short", "GET /api/v1/asks/{id}", func(route *routeDecl) {
			route.Caller = callerRule{Kind: callerNone}
		}},
		{"an issue creator's rule naming a code", "POST /api/v1/issues", func(route *routeDecl) {
			route.Caller.Refusal = apicode.IssueCreateScopeRequired
		}},
		{"a socket's rule on a route", "GET /api/v1/limits", func(route *routeDecl) {
			route.Caller = callerRule{Kind: callerSignInOrBrokerToken}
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
		change   func(*routeRow)
	}{
		{"a row file's row with no rule", "POST /search-records/{id}/opened-hits", []string{"/api/v1", "/api/v2"}, func(row *routeRow) { row.Caller = callerRule{} }},
		{"a row that admits no credential and states an authority rule", "PATCH /projects/{key}", []string{"/api/v2"}, func(row *routeRow) { row.Caller = callerRule{Kind: callerNone} }},
		{"a project repositories' reader's rule naming a code", "GET " + projectRepositoriesPattern, []string{"/api/v2"}, func(row *routeRow) {
			row.Caller.Refusal = apicode.ProjectRepositoryReaderRequired
		}},
		{"a service caller's rule naming a code", "GET /covered-repositories", []string{"/api/v1", "/api/v2"}, func(row *routeRow) {
			row.Caller.Refusal = apicode.ServiceCallerRequired
		}},
		{"an unscoped rule naming a code", "GET /legion/admission-blocks", []string{"/api/v2"}, func(row *routeRow) {
			row.Caller.Refusal = apicode.ProjectScope
		}},
	}
	for _, plant := range rowPlants {
		t.Run(plant.why, func(t *testing.T) {
			planted := slices.Clone(rowRegistry)
			index := slices.IndexFunc(planted, func(build func(*server) routeRow) bool {
				built := build(&server{})
				return built.Method+" "+built.Pattern == plant.row
			})
			if index < 0 {
				t.Fatalf("no row file declares %s", plant.row)
			}
			build := planted[index]
			planted[index] = func(s *server) routeRow {
				built := build(s)
				plant.change(&built)
				return built
			}
			kept := rowRegistry
			rowRegistry = planted
			testcleanup.Add(t, func() { rowRegistry = kept })
			refusal := registerRefusal(t)
			method, pattern, _ := strings.Cut(plant.row, " ")
			for _, version := range plant.versions {
				refused(t, refusal, method+" "+version+pattern)
			}
		})
	}
}

// TestEveryKindStatesTheFactsTheRouterReadsOfIt holds each kind of caller rule route_callers.go
// declares to the facts the router reads of it (callerKindFacts.lacks), which register refuses a
// kind without (callerRuleRefusals), and lacks to name each fact a kind's facts leave out: the auth
// the route indexes name, a code for a kind that refuses a caller, a part of the gate that gives a
// code the kind states, and the message it is written with.
func TestEveryKindStatesTheFactsTheRouterReadsOfIt(t *testing.T) {
	t.Parallel()
	declared := 0
	for kind := callerUndeclared + 1; kind.facts().name != ""; kind++ {
		declared++
		if lack := kind.facts().lacks(); lack != "" {
			t.Errorf("%s %s", kind, lack)
		}
	}
	if declared == 0 {
		t.Fatal("route_callers.go declares no kind of caller rule past callerUndeclared")
	}
	refuses := func(*server, *http.Request, model.Actor, bool) bool { return true }
	for _, partial := range []struct {
		why   string
		facts callerKindFacts
	}{
		{"no auth", callerKindFacts{name: "made-up", code: apicode.ProjectScope, message: "refused", refuses: refuses}},
		{"a test of the caller and no code", callerKindFacts{name: "made-up", auth: "any", refuses: refuses}},
		{"a code and no part of the gate that gives it", callerKindFacts{name: "made-up", auth: "any", code: apicode.ProjectScope, message: "refused"}},
		{"a code and no message", callerKindFacts{name: "made-up", auth: "any", code: apicode.ProjectScope, refuses: refuses}},
	} {
		if lack := partial.facts.lacks(); lack == "" {
			t.Errorf("facts with %s lack nothing, want the fact they leave out named", partial.why)
		}
	}
}

// callerCaseKey is the Idempotency-Key each case of a keyed write carries.
const callerCaseKey = "caller-gate-case-0001"

// callerCase is one request a caller gate judges: the caller the gate reads (on the request's
// context, as decideBrokerToken and the limited-token gate leave it), whether a DPoP-bound token
// presents it, which is what makes its session a proved one, the path values and body the request
// carries, the Content-Length it declares where that is not the body's (length), whether the
// route's decoder reads the body between the early and the late part, as routeHandler mounts it
// (decode), and the answer the gate gives: admitted to the layer behind it, or refused with code,
// under the challenge challenge and in the words message where it names either.
type callerCase struct {
	why    string
	caller resolvedCaller
	dpop   bool
	path   map[string]string
	body   string
	length int64
	decode bool
	// hidden marks the request's path {id} as the hidden-target check marks an object its
	// caller does not see (markPathIDHidden).
	hidden bool
	// viewer is the caller's viewer as the sight gate read it, carried on the request as that gate
	// carries it to the late part; nil carries none.
	viewer    *model.Viewer
	admitted  bool
	refusal   apicode.Code
	challenge string
	message   string
}

// TestTheCallerGateRefusesEveryCallerItsRuleDoesNotAdmit sends each kind of caller rule a caller it
// admits and each kind of caller it refuses, through the gate the router mounts for it: the early
// gate (gateCallerScopes, gateCallerRule) on every rule, and the late gate (gateCallerRuleLate)
// behind it on the rules whose refusal waits for the body, the sight gate or the project check.
// Each rule is read from a route of the table that states it, so the test holds the rule the routes
// declare, not a copy; the issue create's on a server with DISPATCH_ISSUE_CREATE_SCOPE off and on.
// A refused caller never reaches the layer behind the gate; an admitted one reaches it once, with
// the body it sent whole, a JSON upload longer than the bound of a JSON body among them, which the
// late part of the own-session rule leaves unread for the handler (uploadActor). Of each caller the
// scope part admits, the rule's own parts answer the test's question (callerRuleAdmits) as the
// whole gate answered it. Each request of a keyed write carries an Idempotency-Key, which no answer
// of the gate names back, since the keyed layer behind it never judged the key. A refusal the
// rule's early or late part writes, in the handler's place, carries the route's Cache-Control; the
// scope part's refusal and the session check's do not, and nor does a request the gate passes on
// (refusingGate, gateCallerRuleLate).
func TestTheCallerGateRefusesEveryCallerItsRuleDoesNotAdmit(t *testing.T) {
	t.Parallel()
	routes := map[string]apiRoute{}
	for _, route := range (&server{}).routes() {
		routes[route.Method+" "+route.Pattern] = route
	}
	unresolved := resolvedCaller{err: identity.ErrNoIdentity}
	person := resolvedCaller{actor: model.Actor{Kind: "user", ID: "alice@example.com", Credential: personCredential, Proven: true}, human: true}
	personToken := resolvedCaller{actor: model.Actor{Owner: new("alice@example.com"), Credential: &model.Credential{Scopes: []string{model.ScopePerson}, TokenID: "t"}}}
	approveToken := resolvedCaller{actor: model.Actor{Owner: new("alice@example.com"), Credential: &model.Credential{Scopes: []string{model.ScopePerson, model.ScopeApprove}, TokenID: "t"}}}
	podToken := resolvedCaller{actor: model.Actor{Kind: "session", ID: "s-pod", Owner: new("alice@example.com"), Proven: true,
		Credential: &model.Credential{Session: "s-pod", Scopes: []string{model.ScopePerson}, PersonPod: true}}}
	shared := resolvedCaller{actor: model.Actor{Credential: scopelessCredential}}
	session := func(id string) resolvedCaller {
		return resolvedCaller{actor: model.Actor{Kind: "session", ID: id, Credential: &model.Credential{Session: id}, Proven: true}}
	}
	results := resolvedCaller{actor: model.Actor{Owner: new("alice@example.com"), Credential: &model.Credential{ResultsOnly: true, CI: &oauthwire.Run{Repository: "example-org/example-repo", CheckRun: 1}}}}
	serviceAccountOf := func(subject string, owner *string) resolvedCaller {
		return resolvedCaller{actor: model.Actor{Service: new(subject), Owner: owner, Credential: &model.Credential{ServiceAccount: true}}}
	}
	serviceAccount := func(subject string) resolvedCaller { return serviceAccountOf(subject, nil) }
	jobToken := resolvedCaller{actor: model.Actor{Kind: "session", ID: "s-job", Service: new("example/job"), Project: new("ACME"),
		Credential: &model.Credential{Session: "s-job", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"ACME"}}}}
	daemonToken := func(project string, holdsStatus bool) resolvedCaller {
		credential := &model.Credential{Session: legionDaemonSessionPrefix + project, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{project}}
		if holdsStatus {
			credential.Scopes = []string{model.ScopeLegionStatus}
		}
		return resolvedCaller{actor: model.Actor{Kind: "session", ID: legionDaemonSessionPrefix + project, Project: new(project), Proven: true, Credential: credential}}
	}
	daemonBody := `{"actor":{"kind":"session","id":"legion-daemon:ACME"}}`
	const listedReader = "system:serviceaccount:broker:broker"
	const listedAccessAccount = "system:serviceaccount:broker:access"
	const listedSessionMoveConsumer = "system:serviceaccount:sessions:watch"
	boxToken := func(actor, session string) resolvedCaller {
		return resolvedCaller{actor: model.Actor{Kind: "session", ID: actor, Owner: new("alice@example.com"), Proven: true,
			Credential: &model.Credential{Session: session, Scopes: []string{model.ScopePerson}, BoxMachine: "box-1"}}}
	}
	strangerBody := `{"actor":{"kind":"session","id":"someone-else"}}`
	pathSessionBody := `{"actor":{"kind":"session","id":"s-1"}}`
	longStrangerUpload := `{"actor":{"kind":"session","id":"someone-else"},"name":"notes.md","content":"` +
		strings.Repeat("x", int(maxJSONRequestBytes)) + `"}`
	accountEntry := resolvedCaller{actor: model.Actor{Kind: "session", ID: "s-account", Service: new("example/account"),
		Credential: &model.Credential{Session: "s-account", ProjectScope: ciphertoken.ProjectScopeNamed}}}
	personChallenge := insufficientScopeChallenge(model.ScopePerson)
	issueCreateChallenge := insufficientScopeChallenge(model.ScopeIssueCreate)
	approveChallenge := insufficientScopeChallenge(model.ScopeApprove)
	settingsChallenge := insufficientScopeChallenge(model.ScopeSettings)
	outsider := resolvedCaller{actor: model.Actor{Kind: "user", ID: "outsider@example.com", Credential: personCredential, Proven: true}, human: true}
	alice, restricted, outside := &model.Viewer{Person: "alice@example.com"}, &model.Viewer{Person: "alice@example.com", Restricted: true},
		&model.Viewer{Person: "outsider@example.com"}
	memberKind := `{"member_kind":"full"}`
	email := map[string]string{"email": "bob@example.com"}
	issueCreateToken := resolvedCaller{actor: model.Actor{Owner: new("alice@example.com"), Credential: &model.Credential{Scopes: []string{model.ScopeIssueCreate}, TokenID: "t"}}}
	controllerToken := resolvedCaller{actor: model.Actor{Kind: "session", ID: "s-controller", Owner: new("alice@example.com"), Project: new("ACME"), Proven: true,
		Credential: &model.Credential{Session: "s-controller", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"ACME"}, Scopes: []string{model.ScopeIssueCreate}}}}
	const browserRefusal = "a GitHub account is linked to a person's verified browser sign-in, and this request's credential is no verified browser sign-in"
	const (
		hiddenAsk             = "0f16f503-1cb8-4776-85ac-d20c96c54c95"
		controllerClear       = `{"session":null}`
		controllerPublication = `{"session":"s-new","revision":2}`
		listedRosterReader    = "roster-reader"
	)
	rosterReader := func(service string) resolvedCaller {
		return resolvedCaller{actor: model.Actor{Service: new(service),
			Credential: &model.Credential{ReadOnly: true, ProjectScope: ciphertoken.ProjectScopeNone, Session: service}}}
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
			{why: "a broker token proving the path's session", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-1"}, body: "{}", admitted: true},
			{why: "a broker token proving the path's session, whose body names another", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-1"}, body: strangerBody, refusal: apicode.ActorSessionMismatch},
			{why: "a broker token proving the path's session, whose upload past the bound names another", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-1"}, body: longStrangerUpload, admitted: true},
			{why: "a broker token proving the path's session, whose upload declares a length past the bound and names another", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-1"}, body: strangerBody, length: maxJSONRequestBytes + 1, admitted: true},
			{why: "the shared token, which proves no session", caller: shared, path: map[string]string{"session_id": "s-2"}, admitted: true},
		}},
		{"POST /api/v1/going/requests", []callerCase{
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
			{why: "the shared token naming another session", caller: shared, path: map[string]string{"key": "ACME-1"}, body: strangerBody, refusal: apicode.StepWriter,
				message: "only a Legion daemon writes a step record of ACME-1: the session legion-daemon:ACME, on a credential that acts for no person or on the daemon's own broker token, which holds legion-status and proves that session, or the session legion-daemon:<P> of another project's daemon whose broker token holds legion-status, names P and proves that session; or, for a run of role acceptance alone, the issue's assignee, on a credential that holds the person scope"},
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
		{"PUT /api/v1/issues/{key}/role-holders", []callerCase{
			{why: "the shared token naming another session", caller: shared, path: map[string]string{"key": "ACME-1"}, body: strangerBody, refusal: apicode.RoleHolderForbidden},
			{why: "the shared token naming the project's daemon", caller: shared, path: map[string]string{"key": "ACME-1"}, body: daemonBody, admitted: true},
		}},
		{"POST /api/v1/projects/{key}/results", []callerCase{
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
		{"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}", []callerCase{
			{why: "a broker token proving another session, with no body", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-2"}, refusal: apicode.OAuthScopeRequired, challenge: personChallenge},
			{why: "a broker token proving the path's session, with no body", caller: session("s-1"), dpop: true, path: map[string]string{"session_id": "s-1"}, admitted: true},
			{why: "the shared token naming another session", caller: shared, path: map[string]string{"session_id": "s-2"}, body: pathSessionBody, refusal: apicode.OAuthScopeRequired, challenge: personChallenge},
			{why: "the shared token naming the path's session", caller: shared, path: map[string]string{"session_id": "s-1"}, body: pathSessionBody, admitted: true},
			{why: "the shared token naming no session, which the handler refuses", caller: shared, path: map[string]string{"session_id": "s-1"}, admitted: true},
			{why: "a personal token that holds person, for another session", caller: personToken, path: map[string]string{"session_id": "s-2"}, admitted: true},
			{why: "a person at a browser", caller: person, path: map[string]string{"session_id": "s-2"}, admitted: true},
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
			{why: "a service-account credential that names no service", caller: resolvedCaller{actor: model.Actor{Credential: &model.Credential{ServiceAccount: true}}}, refusal: apicode.ServiceCallerRequired},
			{why: "a service named on a credential that is no service account's and names no project scope", caller: resolvedCaller{actor: model.Actor{Service: new("example/job"), Credential: &model.Credential{}}}, dpop: true, refusal: apicode.ServiceCallerRequired},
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
			{why: "a personal token that holds person, naming the session it writes as", caller: personToken, path: map[string]string{"key": "ACME"},
				body: `{"actor":{"kind":"session","id":"s-person"},"session":null}`, decode: true, admitted: true},
			{why: "a personal token that holds person, whose body names no writer, told so before the rule judges it, as the handler did", caller: personToken,
				path: map[string]string{"key": "ACME"}, body: controllerClear, decode: true, refusal: apicode.ActorKind},
			{why: "the project's daemon on its own broker token", caller: daemonToken("ACME", true), dpop: true, path: map[string]string{"key": "ACME"},
				body: controllerPublication, decode: true, admitted: true},
			{why: "the shared token, whose body names no writer, told so before the rule judges it, as the handler did", caller: shared,
				path: map[string]string{"key": "ACME"}, body: controllerClear, decode: true, refusal: apicode.ActorKind},
			{why: "the shared token publishing a controller", caller: shared, path: map[string]string{"key": "ACME"},
				body: `{"actor":{"kind":"session","id":"someone-else"},"session":"s-new","revision":2}`, decode: true,
				refusal: apicode.RoleHolderForbidden, message: "only this project's Legion daemon can publish a controller, with its own broker credential holding legion-status"},
			{why: "the shared token clearing the controller", caller: shared, path: map[string]string{"key": "ACME"},
				body: `{"actor":{"kind":"session","id":"someone-else"},"session":null}`, decode: true,
				refusal: apicode.RoleHolderForbidden, message: "only this project's Legion daemon, with its own broker credential holding legion-status, or a person, with a credential holding the person scope, can clear its controller"},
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
			{why: "a personal token that holds person", caller: personToken, refusal: apicode.BrowserSignInRequired, message: browserRefusal},
			{why: "the shared token", caller: shared, refusal: apicode.BrowserSignInRequired, message: browserRefusal},
			{why: "a person at a browser", caller: person, admitted: true},
		}},
		{"GET /api/v2" + projectRepositoriesPattern, []callerCase{
			{why: "a person at a browser", caller: person, refusal: apicode.ProjectRepositoryReaderRequired},
			{why: "the shared token", caller: shared, refusal: apicode.ProjectRepositoryReaderRequired},
			{why: "a service account the readers do not list", caller: serviceAccount("system:serviceaccount:other:other"), refusal: apicode.ProjectRepositoryReaderRequired},
			{why: "a service account the readers list", caller: serviceAccount(listedReader), admitted: true},
		}},
		{"GET /api/v2/access/person", []callerCase{
			{why: "a person at a browser", caller: person, refusal: apicode.AccessAccountRequired},
			{why: "the shared token", caller: shared, refusal: apicode.AccessAccountRequired},
			{why: "a personal token that holds person", caller: personToken, refusal: apicode.AccessAccountRequired},
			{why: "a service account the access accounts do not list", caller: serviceAccount("system:serviceaccount:other:other"), refusal: apicode.AccessAccountRequired},
			{why: "a service account the access accounts list", caller: serviceAccount(listedAccessAccount), admitted: true},
		}},
		{"POST /api/v2/session-moves", []callerCase{
			{why: "a person at a browser", caller: person, refusal: apicode.NotAuthor},
			{why: "a personal token that holds person", caller: personToken, refusal: apicode.NotAuthor},
			{why: "a person's pod's token", caller: podToken, dpop: true, refusal: apicode.NotAuthor},
			{why: "a broker token minted on a box for another session", caller: boxToken("s-box", "s-other"), dpop: true, refusal: apicode.NotAuthor},
			{why: "a session's own box sign-in token", caller: boxToken("s-box", "s-box"), dpop: true, admitted: true},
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
		// A credential that proves a session passes the scope part of the controller rule's route:
		// the controller gate, once the project check has named the project, admits that project's
		// controller or refuses it (gateControllerRule, TestASettingsWriteRefusesAControllerReplacedAfterAdmission).
		{"PUT /api/v1/projects/{key}/proven-sessions", []callerCase{
			{why: "a person at a browser, which holds settings", caller: person, admitted: true},
			{why: "the shared token", caller: shared, refusal: apicode.OAuthScopeRequired, challenge: settingsChallenge},
			{why: "a personal token that holds person and approve", caller: approveToken, refusal: apicode.OAuthScopeRequired, challenge: settingsChallenge},
			{why: "a broker token that proves a session, for the controller gate to judge", caller: session("s-1"), dpop: true, admitted: true},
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
		// on is Deps.IssueCreateScope on the server the route's gate is mounted on.
		on    bool
		route string
		cases []callerCase
	}{
		{true, "POST /api/v1/issues", []callerCase{
			{why: "with the setting on, a caller that resolves to nobody", caller: unresolved, refusal: apicode.Code{}},
			{why: "with the setting on, the shared token, which holds neither scope", caller: shared, refusal: apicode.IssueCreateScopeRequired, challenge: issueCreateChallenge,
				message: "issue creation needs a credential that holds the person scope or the issue-create scope, and this request's holds neither"},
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
		served *server
		route  string
		cases  []callerCase
	}
	readers := &server{deps: Deps{ProjectRepositoryReaders: []ServiceSubject{{Subject: listedReader}},
		AccessAccounts:         []ServiceSubject{{Subject: listedAccessAccount}},
		SessionMoveConsumers:   []ServiceSubject{{Subject: listedSessionMoveConsumer}},
		ExclusionRosterReaders: map[string]string{"ACME": listedRosterReader}, Admins: []string{"alice@example.com"}}}
	var gated []gatedRoute
	for _, rule := range rules {
		gated = append(gated, gatedRoute{readers, rule.route, rule.cases})
	}
	for _, rule := range issueCreatorRules {
		gated = append(gated, gatedRoute{&server{deps: Deps{IssueCreateScope: rule.on}}, rule.route, rule.cases})
	}
	// A run's grant names a person's sign-in only through an identity it reads (goingGrantOf): the
	// header sign-in is one, and a server with no identity names none.
	scopelessToken := resolvedCaller{actor: model.Actor{Owner: new("alice@example.com"), Credential: &model.Credential{TokenID: "t"}}}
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
		gated = append(gated, gatedRoute{&server{deps: Deps{Identity: rule.identity}}, "POST /api/v2/going-runs", rule.cases})
	}
	for _, rule := range gated {
		route, ok := routes[rule.route]
		if !ok {
			t.Fatalf("the route table holds no %s", rule.route)
		}
		served := rule.served
		for _, c := range rule.cases {
			t.Run(route.Caller.Kind.String()+"/"+rule.route+"/"+c.why, func(t *testing.T) {
				t.Parallel()
				reached := 0
				var received []byte
				late := served.gateCallerRuleLate(route, func(_ http.ResponseWriter, r *http.Request) {
					reached++
					received, _ = io.ReadAll(r.Body)
				})
				if c.decode {
					late = served.readV2Body(mustV2Decoder(route), late)
				}
				gate := served.gateCallerScopes(route, served.gateCallerRule(route, late))
				build := func() *http.Request {
					request := httptest.NewRequest(route.Method, route.Pattern, strings.NewReader(c.body))
					request.Header.Set("Content-Type", "application/json")
					if c.length != 0 {
						request.ContentLength = c.length
					}
					if c.dpop {
						request.Header.Set("Authorization", "DPoP presented")
					}
					if keyedMethod(route) {
						request.Header.Set(contracts.IdempotencyKeyHeader, callerCaseKey)
					}
					for name, value := range c.path {
						request.SetPathValue(name, value)
					}
					if c.hidden {
						request, _ = markPathIDHidden(request)
					}
					if c.viewer != nil {
						request = request.WithContext(withHeldViewer(request.Context(), *c.viewer))
					}
					return request
				}
				request := build()
				request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, c.caller))
				response := httptest.NewRecorder()
				withAPIVersion(route.Version, gate)(response, request)
				scoped := c.caller.err == nil && !slices.ContainsFunc(route.Caller.scopes(), func(scope string) bool {
					return !c.caller.actor.Credential.Holds(scope)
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
					admits, lateRefusal := served.callerRuleAdmits(route, build(), c.caller.actor, c.caller.human)
					if admits != c.admitted {
						t.Errorf("callerRuleAdmits answers %t of a caller the gate answered %d %s", admits, response.Code, response.Body.String())
					}
					holdsPerson := c.caller.actor.Credential.Holds(model.ScopePerson)
					if own := route.Caller.refusalCode(); !admits && !own.IsZero() && c.refusal == own && lateRefusal != route.Caller.refusalIsLate(holdsPerson) {
						t.Errorf("callerRuleAdmits answers late %t of the rule's own refusal, and refusalIsLate(%t) answers %t", lateRefusal, holdsPerson, !lateRefusal)
					}
				}
				if c.admitted {
					if reached != 1 {
						t.Fatalf("the gate refused a caller the rule admits: %d %s", response.Code, response.Body.String())
					}
					if string(received) != c.body {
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
					// A caller that resolves to nobody is refused as writeAuthenticationError
					// answers it.
					code, _ = identity.Refusal(identity.ErrNoIdentity)
				}
				name, status := renderCode(route.Version, code, 0)
				if body.Code != name || response.Code != status {
					t.Fatalf("the refusal is %d %s, want %d %s: %s", response.Code, body.Code, status, name, response.Body.String())
				}
				if challenge := response.Header().Get("WWW-Authenticate"); c.challenge != "" && challenge != c.challenge {
					t.Fatalf("the refusal's challenge is %q, want %q", challenge, c.challenge)
				}
				if c.message != "" && body.Error != c.message {
					t.Fatalf("the refusal's message is %q, want %q", body.Error, c.message)
				}
			})
		}
	}
}

// callerRuleAdmits is whether route's caller rule admits actor, a caller the scope part of the gate
// admitted, and whether it is a person at a browser (human), on r, a request as the route's mux
// hands it: its path values set and its body unread. It sends r through the rule's own early and
// late parts (gateCallerRule, gateCallerRuleLate), each mounted from the facts of the rule's kind,
// the late part behind the controller gate of a rule whose alternative is the controller rule
// (gateControllerRule), with the caller's viewer carried between them as the sight gate carries it,
// read where the server has a store and r carries none (refusesAllButAnAdmin reads it); a socket's
// kind that states a gate of its own (callerKindFacts.socketGate) is asked that gate alone, which
// reads r's credential itself. Where the rule refuses the caller, late is whether its late part
// refused it. It reads r's body, and a late part may read the server's store (requireSeenIssue,
// isIssueDaemon's callers).
func (s *server) callerRuleAdmits(route apiRoute, r *http.Request, actor model.Actor, human bool) (admits, late bool) {
	admitted := resolvedCaller{actor: actor, human: human}
	r = r.WithContext(context.WithValue(context.WithValue(r.Context(), resolvedCallerKey{}, admitted), admittedCallerKey{}, admitted))
	if gate := route.Caller.Kind.facts().socketGate; gate != nil {
		gate(s, func(http.ResponseWriter, *http.Request) { admits = true })(httptest.NewRecorder(), r)
		return admits, false
	}
	early := false
	lateParts := s.gateControllerRule(route, s.gateCallerRuleLate(route, func(http.ResponseWriter, *http.Request) { admits = true }))
	s.gateCallerRule(route, func(w http.ResponseWriter, r *http.Request) {
		early = true
		if _, read := viewerFrom(r.Context()); !read && s.deps.Store != nil {
			r = requestWithViewer(r, actor)
			_, _ = s.requestViewer(r.Context())
		}
		lateParts(w, r)
	})(httptest.NewRecorder(), r)
	return admits, early && !admits
}

// refusalIsLate is whether the rule gives its own refusal (refusalCode) of a caller in the late
// part of the gate (gateCallerRuleLate) rather than the early part (gateCallerRule), for a caller
// whose credential holds person or not, as its kind's facts mount the two parts
// (callerKindFacts.refuses, lateRefuses, lateGate): the late part for a kind that states a late
// test or a late gate and no early test, the results token's rule, the follower rule, the
// subscription remover's rule, the project controller's rule, the project daemon's rule and the
// command-bar run's credential rule, since the project check, and for an issue's removal the check
// of the issue the caller sees, answers first, the exclusion roster's reader's rule, the access
// answers' account rule and the members' rules, since the sight gate answers first, and the step
// writer's rule, which judges every writer but a person by the writer its body names; for the two
// Legion daemon rules, which state both, the early part for a credential that holds person and the
// late part for every other, which is judged by the writer its body names; and the early part for
// every other kind.
func (rule callerRule) refusalIsLate(holdsPerson bool) bool {
	facts := rule.Kind.facts()
	return (facts.lateRefuses != nil || facts.lateGate != nil) && (facts.refuses == nil || !holdsPerson)
}
