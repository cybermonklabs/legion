// unreadable_states_test.go holds the routes that answer a row of a project its caller may not
// read as an id no row holds (rowsHiddenByHandler), and the capability route's answer about their
// calls, to that answer in every state the verdict matrix gives a census rule of theirs and in the
// no-op their descriptions name. The rules and their states are not chosen here: they are the cases
// each family's capabilityMatrixStates literal lists on those routes, read from the families' files
// as the census reads them, and each case's row and request are the family's case's own, built as
// the matrix builds its call (capability_matrix_test.go).
package api

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// unreadableStateSources are the families' files of the verdict matrix. Each family's census states
// are a var _ = capabilityMatrixStates{...} literal there, which the census reads from source
// (capabilitycensus's matrixSource) and nothing holds at run time, so the test reads the same
// literals from the same files.
//
//go:embed capability_matrix_*_test.go
var unreadableStateSources embed.FS

// unreadableCensusStates is each rule's cases, "<tool>/<state>", as the families' literals list
// them, merged by rule as the census merges them: a rule two literals name takes the cases of both.
// A literal written in any form the test cannot read as a string fails t, as the census refuses one
// it cannot read as a constant.
func unreadableCensusStates(t *testing.T) map[string][]string {
	t.Helper()
	names, err := fs.Glob(unreadableStateSources, "*.go")
	if err != nil || len(names) == 0 {
		t.Fatalf("read the families' files of the verdict matrix: %v, %d files", err, len(names))
	}
	files := token.NewFileSet()
	states := map[string][]string{}
	declared := 0
	for _, name := range names {
		source, err := unreadableStateSources.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		file, err := parser.ParseFile(files, name, source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if named, ok := literal.Type.(*ast.Ident); !ok || named.Name != "capabilityMatrixStates" {
				return true
			}
			declared++
			for _, element := range literal.Elts {
				pair, paired := element.(*ast.KeyValueExpr)
				if !paired {
					t.Fatalf("%s: a capabilityMatrixStates entry with no rule", files.Position(element.Pos()))
				}
				rule, named := unreadableStateString(pair.Key)
				state, written := ast.Unparen(pair.Value).(*ast.CompositeLit)
				if !named || !written {
					t.Fatalf("%s: a capabilityMatrixStates entry whose rule or state the test cannot read", files.Position(element.Pos()))
				}
				for _, field := range state.Elts {
					member, ok := field.(*ast.KeyValueExpr)
					if !ok {
						t.Fatalf("%s: a field of the state of %s that names no member", files.Position(field.Pos()), rule)
					}
					if key, keyed := member.Key.(*ast.Ident); !keyed || key.Name != "cases" {
						continue
					}
					listed, ok := ast.Unparen(member.Value).(*ast.CompositeLit)
					if !ok {
						t.Fatalf("%s: the cases of %s are no list the test can read", files.Position(member.Pos()), rule)
					}
					for _, each := range listed.Elts {
						text, read := unreadableStateString(each)
						if !read {
							t.Fatalf("%s: a case of %s that is not written as a string", files.Position(each.Pos()), rule)
						}
						if !slices.Contains(states[rule], text) {
							states[rule] = append(states[rule], text)
						}
					}
				}
			}
			return false
		})
	}
	if declared == 0 {
		t.Fatalf("no file of %v declares a capabilityMatrixStates literal", names)
	}
	return states
}

// unreadableStateString is the value of expression where it is a string literal or a sum of them.
func unreadableStateString(expression ast.Expr) (string, bool) {
	switch expression := ast.Unparen(expression).(type) {
	case *ast.BasicLit:
		if expression.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(expression.Value)
		return text, err == nil
	case *ast.BinaryExpr:
		left, leftRead := unreadableStateString(expression.X)
		right, rightRead := unreadableStateString(expression.Y)
		return left + right, expression.Op == token.ADD && leftRead && rightRead
	}
	return "", false
}

// unreadableStateOnTheRoutes is whether each's call takes a route that answers a hidden row as a
// missing one, as matrixWantOf reads it: a tool whose routes hold a write to the rows its caller
// reads (matrixRowsHiddenAtTheGate), or dispatch_result's retraction, a case that names no issue.
func unreadableStateOnTheRoutes(each capabilityMatrixCase) bool {
	return matrixRowsHiddenAtTheGate[each.tool] || each.tool == "dispatch_result" && each.targets["issue"] == ""
}

// unreadableStateCase is one case a census state lists on a route that answers a hidden row as a
// missing one, with every rule whose state lists it.
type unreadableStateCase struct {
	rules []string
	each  capabilityMatrixCase
}

func (state *unreadableStateCase) name() string {
	return state.each.tool + "/" + state.each.state
}

// unreadableStateCases is each census state's case on such a route, by the family that declares it,
// in the order of the rules' names and then of each rule's cases. A case a state lists on a tool of
// those routes that no family declares, or that two declare, fails t, and so does such a tool whose
// rules no state reaches, since then the walk holds none of them.
func unreadableStateCases(t *testing.T, states map[string][]string) map[string][]*unreadableStateCase {
	t.Helper()
	families := slices.Sorted(maps.Keys(capabilityMatrixFamilies))
	byFamily := map[string][]*unreadableStateCase{}
	held := map[string]*unreadableStateCase{}
	reached := map[string]bool{}
	for _, rule := range slices.Sorted(maps.Keys(states)) {
		for _, listed := range states[rule] {
			tool, _, _ := strings.Cut(listed, "/")
			if !matrixRowsHiddenAtTheGate[tool] && tool != "dispatch_result" {
				continue
			}
			if state, seen := held[listed]; seen {
				state.rules = append(state.rules, rule)
				continue
			}
			var family string
			var found []capabilityMatrixCase
			for _, name := range families {
				for _, each := range capabilityMatrixFamilies[name].cases {
					if each.tool+"/"+each.state == listed {
						family, found = name, append(found, each)
					}
				}
			}
			if len(found) != 1 {
				t.Errorf("the census state of %s lists %s, which %d cases of the families hold, want one: the test cannot build it", rule, listed, len(found))
				continue
			}
			if !unreadableStateOnTheRoutes(found[0]) {
				continue
			}
			state := &unreadableStateCase{rules: []string{rule}, each: found[0]}
			held[listed] = state
			byFamily[family] = append(byFamily[family], state)
			reached[tool] = true
		}
	}
	for _, tool := range append(slices.Sorted(maps.Keys(matrixRowsHiddenAtTheGate)), "dispatch_result") {
		if !reached[tool] {
			t.Errorf("no census state lists a case of %s on a route that answers a hidden row as a missing one, so the test holds none of its rules", tool)
		}
	}
	return byFamily
}

// unreadableStateRequest is a request GoingCaller builds: its method, its path and its body.
type unreadableStateRequest struct {
	method, path string
	body         map[string]any
}

// unreadableStateDoer keeps the request GoingCaller builds in sent and sends it nowhere.
type unreadableStateDoer struct {
	sent *unreadableStateRequest
}

func (doer unreadableStateDoer) Do(request *http.Request) (*http.Response, error) {
	body := map[string]any{}
	if request.Body != nil {
		read, err := io.ReadAll(request.Body)
		if err != nil {
			return nil, err
		}
		if len(read) > 0 {
			if err := json.Unmarshal(read, &body); err != nil {
				return nil, err
			}
		}
	}
	*doer.sent = unreadableStateRequest{method: request.Method, path: request.URL.EscapedPath(), body: body}
	return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Request: request}, nil
}

// unreadableStateRequestOf is the request GoingCaller builds from catalogue for tool with arguments.
func unreadableStateRequestOf(ctx context.Context, catalogue GoingCatalogue, tool string, arguments map[string]any) (unreadableStateRequest, error) {
	var sent unreadableStateRequest
	response, err := GoingCaller{Catalogue: catalogue, BaseURL: testServerURL, Doer: unreadableStateDoer{sent: &sent}}.Do(ctx, tool, arguments)
	if err != nil {
		return sent, err
	}
	_ = response.Body.Close()
	return sent, nil
}

// unreadableStateCall is one case's call at one version: the route it takes, the argument its
// {id} takes, whether that route keys a write (keyedMethod), whether it admits an approve-only
// token to the request's state (apiRoute.ApproveOnly, ApproveStates), and the requests GoingCaller
// builds for the row and for the id no row holds.
type unreadableStateCall struct {
	route        apiRoute
	argument     string
	keyed        bool
	approveOnly  bool
	row, missing unreadableStateRequest
}

// unreadableStateCallAt is the call catalogue's row of tool takes with arguments, and the row it
// names: the whole id the route's {id} takes. A call whose route names its row otherwise, or is no
// route that answers a hidden row as a missing one, is an error.
func unreadableStateCallAt(ctx context.Context, catalogue GoingCatalogue, routes map[string]apiRoute, tool string, arguments map[string]any,
	missing string) (unreadableStateCall, string, error) {
	entry, held := catalogue.Lookup(tool)
	if !held {
		return unreadableStateCall{}, "", fmt.Errorf("the catalogue holds no action %s", tool)
	}
	chosen, _, filled := chooseGoingRoute(entry, arguments, "")
	if !filled {
		return unreadableStateCall{}, "", fmt.Errorf("no row of %s takes the call", tool)
	}
	name := chosen.Method + " " + chosen.Pattern
	argument := chosen.path["id"]
	row, _ := arguments[argument].(string)
	route, mounted := routes[name]
	_, hidden := rowsHiddenByHandler[name]
	switch {
	case len(chosen.path) != 1 || argument == "":
		return unreadableStateCall{}, "", fmt.Errorf("%s names its row by no {id} alone", name)
	case uuid.Validate(row) != nil:
		return unreadableStateCall{}, "", fmt.Errorf("%s names the row %q, no whole id", name, row)
	case !mounted:
		return unreadableStateCall{}, "", fmt.Errorf("%s is no route the server mounts", name)
	case !hidden:
		return unreadableStateCall{}, "", fmt.Errorf("%s is no route that answers a hidden row as a missing one (rowsHiddenByHandler)", name)
	}
	absent := maps.Clone(arguments)
	absent[argument] = missing
	call := unreadableStateCall{route: route, argument: argument, keyed: keyedMethod(route)}
	var err error
	if call.row, err = unreadableStateRequestOf(ctx, catalogue, tool, arguments); err != nil {
		return unreadableStateCall{}, "", err
	}
	if call.missing, err = unreadableStateRequestOf(ctx, catalogue, tool, absent); err != nil {
		return unreadableStateCall{}, "", err
	}
	state, _ := call.row.body["state"].(string)
	call.approveOnly = route.ApproveOnly && (route.ApproveStates == nil || slices.Contains(route.ApproveStates, state))
	return call, row, nil
}

// unreadableStateBuilt is one case built on a family's server: the targets its check names, with
// each lookup read, the row its call names, a whole random uuid no row holds, its call at /api/v2
// and at the /api/v1 twin the /api/v1 catalogue's row of its tool takes, and the projects its row
// belongs to, read through the /api/v2 route's own resolvers, with the ones still public.
type unreadableStateBuilt struct {
	*unreadableStateCase
	targets          map[string]string
	row, missing     string
	calls            []unreadableStateCall
	projects, public []string
}

// buildUnreadableState builds state on rig as the matrix builds its call (capabilityMatrixRig.run):
// its targets with each lookup read on rig's clone, and its arguments its targets and policy but
// for policy's actor, with what it withholds from its check.
func buildUnreadableState(t *testing.T, rig *brokerTokenRig, routes map[string]apiRoute, state *unreadableStateCase) (unreadableStateBuilt, error) {
	t.Helper()
	ctx := t.Context()
	built := unreadableStateBuilt{unreadableStateCase: state, targets: map[string]string{}, missing: uuid.NewString()}
	targets := built.targets
	maps.Copy(targets, state.each.targets)
	for name, statement := range state.each.lookup {
		var id string
		if err := rig.database.Pool.QueryRow(ctx, statement).Scan(&id); err != nil {
			return built, fmt.Errorf("look up the target %s: %w", name, err)
		}
		targets[name] = id
	}
	arguments := callArguments(targets, state.each.policy)
	delete(arguments, "actor")
	maps.Copy(arguments, state.each.withheld)
	for _, catalogue := range []GoingCatalogue{rig.served.goingV2, rig.served.going} {
		call, row, err := unreadableStateCallAt(ctx, catalogue, routes, state.each.tool, arguments, built.missing)
		if err != nil {
			return built, err
		}
		if built.row != "" && row != built.row {
			return built, fmt.Errorf("its /api/v2 call names the row %s and its /api/v1 call %s", built.row, row)
		}
		built.row = row
		built.calls = append(built.calls, call)
	}
	route := built.calls[0].route
	// The check names the row among its targets, as the matrix's check of the case does, so the
	// check of an id no row holds is the same check with that target alone changed.
	if targets[built.calls[0].argument] != built.row {
		return built, fmt.Errorf("its row %s is no target its check names", built.row)
	}
	resolve, addressed := rig.served.resolverOf(route.ProjectOf)
	if !addressed {
		return built, fmt.Errorf("%s %s reads its row's project through no resolver", route.Method, route.Pattern)
	}
	resolvers := []projectResolver{resolve}
	if second := rig.served.secondProjectResolverFor(route); second != nil {
		resolvers = append(resolvers, second)
	}
	for _, resolver := range resolvers {
		project, private, err := resolver(ctx, rig.database.Pool, stepPath{"id": built.row})
		if err != nil {
			return built, fmt.Errorf("read the project of the row %s: %w", built.row, err)
		}
		if project == "" || slices.Contains(built.projects, project) {
			continue
		}
		built.projects = append(built.projects, project)
		if !private {
			built.public = append(built.public, project)
		}
	}
	return built, nil
}

// unreadableStateCaller is one credential a request is sent under. actor is the actor its body
// names, as a credential that proves no session names the one it acts as (credentialClass.actor),
// and nil for one that names none. approveOnly is whether it is an approve-only token, which a route
// takes only where the approve list names the request.
type unreadableStateCaller struct {
	name        string
	actor       any
	approveOnly bool
	request     func(t *testing.T, method, path string, body any) *http.Request
}

// unreadableStateCallers are the callers on rig, each acting for unlistedPerson, a full member whom
// no access list names, or for no person: at a browser; by a personal token that lists no project
// and names in actor capabilityActingSession, as the matrix's personal classes do; by the shared
// agent token naming that session; and by an approve-only token.
func unreadableStateCallers(t *testing.T, rig *brokerTokenRig) []unreadableStateCaller {
	t.Helper()
	personal := mintPersonalToken(t, rig.handler, unlistedPerson, "the unlisted person's token", nil).Token
	caller := newBrokerCaller(t)
	const approveToken = "the unlisted person's approve-only token"
	approve := approveOnlyAnswer(caller.jkt)
	approve.Person = unlistedPerson
	rig.broker.Says(approveToken, approve)
	acting := map[string]any{"kind": "session", "id": capabilityActingSession}
	bearer := func(token string) func(*testing.T, string, string, any) *http.Request {
		return func(t *testing.T, method, path string, body any) *http.Request {
			return brokerRequest(t, method, path, body, "Bearer "+token, "")
		}
	}
	return []unreadableStateCaller{
		{name: "the unlisted person at a browser", request: func(t *testing.T, method, path string, body any) *http.Request {
			return withPerson(brokerRequest(t, method, path, body, "", ""), unlistedPerson)
		}},
		{name: "the unlisted person's personal token, which lists no project", actor: acting, request: bearer(personal)},
		{name: "the shared agent token, naming a session in actor", actor: acting, request: bearer("agent-token")},
		{name: approveToken, approveOnly: true, request: func(t *testing.T, method, path string, body any) *http.Request {
			return caller.presenting(t, method, path, approveToken, body)
		}},
	}
}

// send is caller's request sent with the case's added members, as the matrix's call adds them
// over the caller's own actor (capabilityCallDoer), under key where it is not "".
func (caller unreadableStateCaller) send(t *testing.T, rig *brokerTokenRig, sent unreadableStateRequest, added map[string]any, key string) *httptest.ResponseRecorder {
	t.Helper()
	body := maps.Clone(sent.body)
	if caller.actor != nil {
		body["actor"] = caller.actor
	}
	maps.Copy(body, added)
	request := caller.request(t, sent.method, sent.path, body)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return rig.serve(request)
}

// describe names caller's request of call on state, keyed or not, for a failure.
func (state unreadableStateBuilt) describe(caller unreadableStateCaller, call unreadableStateCall, keyed bool) string {
	key := "with no Idempotency-Key"
	if keyed {
		key = "under an Idempotency-Key"
	}
	return fmt.Sprintf("%s by %s, %s %s %s (a state of %s)", state.name(), caller.name, call.route.Method, call.route.Pattern, key,
		strings.Join(state.rules, ", "))
}

// unreadableStateHolds fails t unless hidden, the request of the row its caller may not read,
// answers what absent, the same request of the id missing, answers, once missing is read as row in
// absent's body.
func unreadableStateHolds(t *testing.T, what, row, missing string, hidden, absent *httptest.ResponseRecorder) {
	t.Helper()
	if want := strings.ReplaceAll(absent.Body.String(), missing, row); hidden.Code != absent.Code || hidden.Body.String() != want {
		t.Errorf("%s: the row %s answers %d %s, and an id no row holds %d %s, want one answer",
			what, row, hidden.Code, strings.TrimSpace(hidden.Body.String()), absent.Code, strings.TrimSpace(absent.Body.String()))
	}
	// Each request carries a key of its own, so the echoed key's value differs; whether it is echoed,
	// and whether the answer is a replay, must not.
	for _, name := range []string{"Idempotency-Key", "Idempotency-Replayed"} {
		got, want := hidden.Header().Get(name), absent.Header().Get(name)
		if name == "Idempotency-Key" {
			got, want = strconv.FormatBool(got != ""), strconv.FormatBool(want != "")
		}
		if got != want {
			t.Errorf("%s: the row %s answers the header %s %q, and an id no row holds %q, want one", what, row, name, got, want)
		}
	}
}

// unreadableStatePairs sends, as each of callers the route takes, state's call of the row and of
// the id no row holds, on each version, and fails t unless the two answer alike
// (unreadableStateHolds). Each request is under an Idempotency-Key of its own where the route keys
// a write, and the approve-only token sends each also with none.
func unreadableStatePairs(t *testing.T, rig *brokerTokenRig, state unreadableStateBuilt, callers []unreadableStateCaller) {
	t.Helper()
	for _, call := range state.calls {
		for _, caller := range callers {
			if caller.approveOnly && !call.approveOnly {
				continue
			}
			keyings := []bool{call.keyed}
			if call.keyed && caller.approveOnly {
				keyings = append(keyings, false)
			}
			for _, keyed := range keyings {
				hiddenKey, absentKey := "", ""
				if keyed {
					hiddenKey, absentKey = uuid.NewString(), uuid.NewString()
				}
				unreadableStateHolds(t, state.describe(caller, call, keyed), state.row, state.missing,
					caller.send(t, rig, call.row, state.each.added, hiddenKey), caller.send(t, rig, call.missing, state.each.added, absentKey))
			}
		}
	}
}

// unreadableStateChecks asks the capability route, as each of callers, about state's call of the
// row and about the same call naming the id no row holds in the row's target, as the matrix asks
// about a case (capabilityRequest, capabilityRig.send), and fails t unless both answer 200 with
// one answer, its steps, routes, verdicts, codes and messages, once the missing id is read as the
// row's. The capability route plans its steps from the /api/v2 catalogue, which every state of
// the walk is built from. An approve-only token's check of a resolve of an ask that is no approval
// request is denied APPROVE_ONLY_TOKEN for both, by the route's state gate, before any row is read.
func unreadableStateChecks(t *testing.T, rig *brokerTokenRig, state unreadableStateBuilt, callers []unreadableStateCaller) {
	t.Helper()
	asking := capabilityRig{check: rig}
	call := state.calls[0]
	absentTargets := maps.Clone(state.targets)
	absentTargets[call.argument] = state.missing
	askKind := ""
	resolvesAnAsk := call.route.Method+" "+call.route.Pattern == "PUT /api/v2/asks/{id}/state" && call.row.body["state"] == "resolved"
	if resolvesAnAsk {
		if err := rig.database.Pool.QueryRow(t.Context(), `select kind from asks where id = $1::uuid`, state.row).Scan(&askKind); err != nil {
			t.Fatalf("%s: read the kind of the ask %s: %v", state.name(), state.row, err)
		}
	}
	for _, caller := range callers {
		class := credentialClass{name: caller.name, acting: caller.actor != nil, request: caller.request}
		hidden := asking.send(t, class, capabilityRequest(class, state.each.tool, state.targets, state.each.policy), nil)
		absent := asking.send(t, class, capabilityRequest(class, state.each.tool, absentTargets, state.each.policy), nil)
		what := fmt.Sprintf("%s by %s, the capability check of %s %s (a state of %s)", state.name(), caller.name, call.route.Method, call.route.Pattern,
			strings.Join(state.rules, ", "))
		if hidden.response.Code != http.StatusOK || absent.response.Code != http.StatusOK {
			t.Errorf("%s: the check of the row %s answered %d %s, and of an id no row holds %d %s, want 200 each", what, state.row,
				hidden.response.Code, strings.TrimSpace(hidden.response.Body.String()), absent.response.Code, strings.TrimSpace(absent.response.Body.String()))
			continue
		}
		if want := strings.ReplaceAll(absent.response.Body.String(), state.missing, state.row); hidden.response.Body.String() != want {
			t.Errorf("%s: the row %s answers %s, and an id no row holds %s, want one answer", what, state.row,
				strings.TrimSpace(hidden.response.Body.String()), strings.TrimSpace(absent.response.Body.String()))
		}
		if !caller.approveOnly || !resolvesAnAsk || askKind == "approval" {
			continue
		}
		for _, answered := range []checked{hidden, absent} {
			if steps := answered.answer.Steps; len(steps) != 1 || steps[0].Verdict != "denied" || steps[0].Code != "APPROVE_ONLY_TOKEN" {
				t.Errorf("%s: the check answered %+v, want one step denied APPROVE_ONLY_TOKEN, the state gate's refusal of an ask that is no approval request",
					what, answered.answer)
			}
		}
	}
}

// unreadableStateNoOpProject is the public project each family's first clone files the no-op
// rows in, which turns private with the census rows' projects.
const unreadableStateNoOpProject = "MXNOOP"

// unreadableStateNoOp is a state route whose description names a no-op that a call through its
// tool's catalogue binding meets: a body equal to the row's present state, from the caller who set
// it, which answers 200 and writes nothing. seed files a row of the route on issue, as
// brokerTestPerson or as a session no caller proves, its text naming setter, and answers the targets
// and the rest of the arguments whose call sets the state the no-op repeats.
type unreadableStateNoOp struct {
	tool, route string
	seed        func(t *testing.T, rig *brokerTokenRig, issue, setter string) (map[string]string, map[string]any)
}

// unreadableStateNoOps are the no-ops of the comment's, the ask's and the result's state routes: a
// resolve of a comment, a resolve of a question with its reason, and a retraction of a result with
// its reason, each repeated by its setter. The families' own setter repeats (the asks family's
// setter-repeat, the records family's setters-repeat, the comments family's accepted-suggestion)
// are brokerTestPerson's, the matrix's browser class, which owns the hidden rows' projects and is
// no caller of the walk, so to its callers each is another caller's repeat.
var unreadableStateNoOps = []unreadableStateNoOp{
	{tool: "dispatch_resolve_comment", route: "PUT /api/v2/comments/{id}/state",
		seed: func(t *testing.T, rig *brokerTokenRig, issue, setter string) (map[string]string, map[string]any) {
			return map[string]string{"comment": seededID(t, rig, "comment", "/api/v1/issues/"+issue+"/comments", map[string]any{
				"body": "A remark " + setter + " resolves twice.",
			})}, nil
		}},
	{tool: "dispatch_resolve_ask", route: "PUT /api/v2/asks/{id}/state",
		seed: func(t *testing.T, rig *brokerTokenRig, issue, setter string) (map[string]string, map[string]any) {
			return map[string]string{"ask": seededID(t, rig, "ask", "/api/v1/issues/"+issue+"/asks", map[string]any{
				"question": "Which way, as " + setter + " resolves it twice?",
			})}, map[string]any{"kind": "resolved", "reason": "Settled twice by " + setter + "."}
		}},
	// The result is recorded by capabilityActingSession, the session the shared agent token names,
	// so that token is its recorder, whom a retraction admits; a caller that carries a person is
	// admitted for its person.
	{tool: "dispatch_result", route: "PUT /api/v2/results/{id}/state",
		seed: func(t *testing.T, rig *brokerTokenRig, issue, setter string) (map[string]string, map[string]any) {
			recorded := recordResultAsSession(t, rig.handler, issue, capabilityActingSession, resultBody("k1", "pass", headCommit, nil))
			return map[string]string{"retract": recorded.ID}, map[string]any{"reason": "Retracted twice by " + setter + "."}
		}},
}

// unreadableStateSetter is a no-op state built on a row its caller set.
type unreadableStateSetter struct {
	state  unreadableStateBuilt
	caller unreadableStateCaller
}

// unreadableStateSetNoOps files, on rig, a row of each no-op route whose tool family's cases call,
// in unreadableStateNoOpProject, for each of callers its call admits: the caller sets the row's
// state through its tool's /api/v2 binding while it reads the project, and sends the same call
// again, which must be taken, since it is the no-op. A row whose state its caller cannot set, or
// whose repeat is not taken, fails t: the no-op cannot be built on it.
func unreadableStateSetNoOps(t *testing.T, rig *brokerTokenRig, routes map[string]apiRoute, family capabilityMatrixFamily, callers []unreadableStateCaller) []unreadableStateSetter {
	t.Helper()
	var held []unreadableStateNoOp
	for _, noOp := range unreadableStateNoOps {
		if slices.ContainsFunc(family.cases, func(each capabilityMatrixCase) bool { return each.tool == noOp.tool }) {
			held = append(held, noOp)
		}
	}
	if len(held) == 0 {
		return nil
	}
	requireTaken(t, "create project "+unreadableStateNoOpProject, rig.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": unreadableStateNoOpProject, "name": unreadableStateNoOpProject}), http.StatusCreated)
	issue := createdIssue(t, "file the no-op rows' issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": unreadableStateNoOpProject, "title": "Rows each caller sets and sets again", "force": true})).Key
	uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	taken := func(response *httptest.ResponseRecorder) bool {
		return response.Code >= http.StatusOK && response.Code < http.StatusMultipleChoices
	}
	var setters []unreadableStateSetter
	for _, noOp := range held {
		for _, caller := range callers {
			targets, policy := noOp.seed(t, rig, issue, caller.name)
			// No capabilityMatrixCase literal: the census reads each as a case the families declare.
			var each capabilityMatrixCase
			each.tool, each.state, each.targets, each.policy = noOp.tool, "a body equal to its present state, from the caller who set it", targets, policy
			state, err := buildUnreadableState(t, rig, routes, &unreadableStateCase{rules: []string{"the no-op of " + noOp.route}, each: each})
			if err != nil {
				t.Errorf("the no-op of %s by %s: %v, so the test cannot build it", noOp.route, caller.name, err)
				continue
			}
			call := state.calls[0]
			if name := call.route.Method + " " + call.route.Pattern; name != noOp.route {
				t.Errorf("the no-op of %s by %s: %s's /api/v2 binding takes %s", noOp.route, caller.name, noOp.tool, name)
				continue
			}
			if caller.approveOnly && !call.approveOnly {
				// The approve list admits the token to no state this binding sends, so it sets none.
				continue
			}
			set := caller.send(t, rig, call.row, nil, "")
			again := caller.send(t, rig, call.row, nil, "")
			if !taken(set) || !taken(again) {
				t.Errorf("the no-op of %s by %s: setting the state answered %d %s and the same call again %d %s while the caller reads the row, want both taken, so the test cannot build it",
					noOp.route, caller.name, set.Code, strings.TrimSpace(set.Body.String()), again.Code, strings.TrimSpace(again.Body.String()))
				continue
			}
			setters = append(setters, unreadableStateSetter{state: state, caller: caller})
		}
	}
	return setters
}

// newUnreadableStateRig is a server on a clone of fill built with family's options, as the matrix's
// call twin is but with the test's header sign-in, on which unlistedPerson is a full member.
func newUnreadableStateRig(t *testing.T, fill storetest.Filled, family capabilityMatrixFamily) *brokerTokenRig {
	t.Helper()
	var options testServerOptions
	if family.options != nil {
		options = family.options(t)
	}
	options.store = storetest.OpenFilled(t, fill)
	rig := newBrokerTokenRigOn(t, options)
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	return rig
}

// unreadableStateHide makes each of projects private on rig, owned by brokerTestPerson, whom no
// caller acts for, in one transaction.
func unreadableStateHide(t *testing.T, rig *brokerTokenRig, projects []string) {
	t.Helper()
	ctx := t.Context()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	for _, project := range projects {
		if _, _, err := access.SetOwner(ctx, tx, rig.deps.Events, project, brokerTestPerson, by); err != nil {
			t.Fatalf("give %s to %s: %v", project, brokerTestPerson, err)
		}
		if _, _, err := access.SetVisibility(ctx, tx, rig.deps.Events, project, model.ProjectPrivate, by); err != nil {
			t.Fatalf("make %s private: %v", project, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write: %v", err)
	}
}

// unreadableStateKept is a keyed request a caller sent while it read the row's project, kept under
// key, and the same request for an id no row holds, kept under missingKey.
type unreadableStateKept struct {
	call            unreadableStateCall
	caller          unreadableStateCaller
	key, missingKey string
}

// unreadableStateKeep sends, on rig, each caller's keyed request of each state whose row belongs to
// projects that are all public still, so its caller reads it, and answers those kept, by state. A
// row of no project, or of a project private already, no caller read before it was hidden.
func unreadableStateKeep(t *testing.T, rig *brokerTokenRig, built []unreadableStateBuilt) [][]unreadableStateKept {
	t.Helper()
	callers := unreadableStateCallers(t, rig)
	kept := make([][]unreadableStateKept, len(built))
	for index, state := range built {
		if len(state.projects) == 0 || len(state.public) != len(state.projects) {
			t.Logf("%s: its row belongs to no project or to one private already, so no caller read it before it was hidden and no keyed request of it is kept", state.name())
			continue
		}
		for _, call := range state.calls {
			if !call.keyed {
				continue
			}
			for _, caller := range callers {
				if caller.approveOnly && !call.approveOnly {
					continue
				}
				// The keyed layer replays a kept answer that a refusal reading no row gave as it is, so
				// the hidden row's repeat is held to the missing id's own repeat under its own key.
				key, missingKey := uuid.NewString(), uuid.NewString()
				if first := caller.send(t, rig, call.row, state.each.added, key); first.Code >= http.StatusInternalServerError {
					t.Errorf("%s, while the caller reads the project: %d %s", state.describe(caller, call, true), first.Code, strings.TrimSpace(first.Body.String()))
					continue
				}
				if first := caller.send(t, rig, call.missing, state.each.added, missingKey); first.Code >= http.StatusInternalServerError {
					t.Errorf("%s, for an id no row holds: %d %s", state.describe(caller, call, true), first.Code, strings.TrimSpace(first.Body.String()))
					continue
				}
				kept[index] = append(kept[index], unreadableStateKept{call: call, caller: caller, key: key, missingKey: missingKey})
			}
		}
	}
	return kept
}

// TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachCensusStateOfItsRoute: on each route that
// answers a row of a project its caller may not read as an id no row holds (rowsHiddenByHandler),
// each census rule, in each state the verdict matrix gives it there, answers such a caller for such a
// row exactly as for an id no row holds, on /api/v2 and on the route's /api/v1 twin. The states are
// the cases each family's capabilityMatrixStates literal lists, read from the families' files
// (unreadableCensusStates) and merged by rule as the census merges them, whose call takes such a
// route: a tool the matrix holds to the rows its caller reads at the project gate
// (matrixRowsHiddenAtTheGate), or dispatch_result's retraction, which names no issue
// (unreadableStateOnTheRoutes). Each is built as the matrix builds its call, on a server on a clone of
// the matrix's fixture with its family's options: its lookups read there, and its request the one
// GoingCaller builds from the /api/v2 catalogue and, for the twin, from the /api/v1 catalogue, each
// naming its row by its whole id, which the server's own resolvers place in its projects. A listed
// state the test cannot build fails it.
//
// Each row is hidden from the callers: its projects turn private, owned by brokerTestPerson, whom no
// caller acts for (access.SetOwner, access.SetVisibility), and a row of no project, a direct message
// that names no party, is one the conversation rule shows to no caller while a project is private
// (access.MessageClause). The callers are the unlisted person, a full member on no access list, at a
// browser and by a personal token that lists no project; the shared agent token; and the unlisted
// person's approve-only token, on a route and state the approve list admits (apiRoute.ApproveOnly,
// ApproveStates), with no Idempotency-Key and under one. A caller that proves no session names
// capabilityActingSession in actor, as the matrix's personal classes do. Each sends the row's request
// and the same request naming a whole random uuid no row holds, with the case's added members as the
// matrix's call adds them, each under an Idempotency-Key of its own where the route keys a write
// (keyedMethod), and the two answer the same status and body once the missing id is read as the
// row's.
//
// Each caller also asks the capability route, as the matrix asks about a case, about the row's
// call and the same call naming the id no row holds (unreadableStateChecks): the two answers are
// one, but for the id, and an approve-only token's check of a resolve of an ask that is no approval
// request is denied APPROVE_ONLY_TOKEN for both. On the comment's, the ask's and the result's state
// routes, each caller the route takes also sets the state of a row of a project of the test's own
// while it reads it, and sends the same call again, the no-op the route's description names
// (unreadableStateNoOps): once that project is private, the setter's no-op of the row answers, on
// the call and on the capability route, as the same no-op of an id no row holds does.
//
// On a second clone, each caller first sends each case's keyed request while the row's projects are
// still public and the caller reads them, and the request is kept under its key, taken or refused;
// once they are private, the same request under the same key answers as the request of an id no row
// holds does, never the answer the key kept. The first clone takes no request of a census row
// before its switch, so each such row stands in its census state when its pairs are sent.
func TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachCensusStateOfItsRoute(t *testing.T) {
	t.Parallel()
	byFamily := unreadableStateCases(t, unreadableCensusStates(t))
	fill := capabilityMatrixFixture(t)
	for _, name := range slices.Sorted(maps.Keys(byFamily)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			family := capabilityMatrixFamilies[name]
			rig := newUnreadableStateRig(t, fill, family)
			routes := map[string]apiRoute{}
			for _, route := range rig.served.routes() {
				routes[route.Method+" "+route.Pattern] = route
			}
			var built []unreadableStateBuilt
			var public []string
			for _, state := range byFamily[name] {
				each, err := buildUnreadableState(t, rig, routes, state)
				if err != nil {
					t.Errorf("%s, a state of %s: %v, so the test cannot build it", state.name(), strings.Join(state.rules, ", "), err)
					continue
				}
				built = append(built, each)
				for _, project := range each.public {
					if !slices.Contains(public, project) {
						public = append(public, project)
					}
				}
			}
			callers := unreadableStateCallers(t, rig)
			setters := unreadableStateSetNoOps(t, rig, routes, family, callers)
			// The no-op rows are the first clone's alone, so their project turns private there alone.
			hidden := slices.Clone(public)
			for _, setter := range setters {
				for _, project := range setter.state.public {
					if !slices.Contains(hidden, project) {
						hidden = append(hidden, project)
					}
				}
			}
			replay := newUnreadableStateRig(t, fill, family)
			kept := unreadableStateKeep(t, replay, built)
			unreadableStateHide(t, rig, hidden)
			unreadableStateHide(t, replay, public)
			for index, state := range built {
				t.Run(state.name(), func(t *testing.T) {
					// Making projects private hides only a row of a project. Whether a row of no
					// project, such as a direct message, is read is the conversation rule's, which
					// differs by caller and is held in unreadable_rows_test.go.
					if len(state.projects) == 0 {
						t.Logf("%s: its row belongs to no project, so hiding the projects hides nothing of it", state.name())
						return
					}
					unreadableStatePairs(t, rig, state, callers)
					unreadableStateChecks(t, rig, state, callers)
					for _, request := range kept[index] {
						unreadableStateHolds(t, state.describe(request.caller, request.call, true)+", repeated under the key it was kept under while the caller read the project, against an id no row holds repeated under its own kept key",
							state.row, state.missing,
							request.caller.send(t, replay, request.call.row, state.each.added, request.key),
							request.caller.send(t, replay, request.call.missing, state.each.added, request.missingKey))
					}
				})
			}
			for _, setter := range setters {
				t.Run(setter.state.name()+" by "+setter.caller.name, func(t *testing.T) {
					unreadableStatePairs(t, rig, setter.state, []unreadableStateCaller{setter.caller})
					unreadableStateChecks(t, rig, setter.state, []unreadableStateCaller{setter.caller})
				})
			}
		})
	}
}
