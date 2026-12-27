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
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//go:embed capability_matrix_*_test.go
var unreadableStateSources embed.FS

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

var unreadableAtCallStates = map[string][]string{
	"api.server.threadMarkAtCall": {"dispatch_edit_comment/anchored-comment", "dispatch_edit_comment/reply-in-an-anchored-thread"},
	"api.projectMarkAtCall":       {"dispatch_resolve_comment/anchored-comment"},
	"api.server.judgeCommentState, which answers a reply in an anchored thread with no margin record": {
		"dispatch_resolve_comment/reply-in-an-anchored-thread"},
}

const unreadableStateLocalCase = "dispatch_result/a-pinned-ci-check-with-no-listener-bucket"

const unreadableStateLocalReason = "TestCapabilityResultCIAbsenceStoredState builds it on a staged server with no CI bucket, which no family's options give, " +
	"and its route, POST /api/v2/issues/{key}/results, names an issue and no row by its id"

func unreadableStateOnTheRoutes(each capabilityMatrixCase) bool {
	return matrixRowsHiddenAtTheGate[each.tool] || each.tool == "dispatch_result" && each.targets["issue"] == ""
}

type unreadableStateCase struct {
	rules []string
	each  capabilityMatrixCase
}

func (state *unreadableStateCase) name() string {
	return state.each.tool + "/" + state.each.state
}

func unreadableStateCases(t *testing.T, states map[string][]string) map[string][]*unreadableStateCase {
	t.Helper()
	families := slices.Sorted(maps.Keys(capabilityMatrixFamilies))
	byFamily := map[string][]*unreadableStateCase{}
	held := map[string]*unreadableStateCase{}
	reached := map[string]bool{}
	local := false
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
			if listed == unreadableStateLocalCase {
				local = true
				if len(found) == 0 {
					t.Logf("the census state of %s lists %s, which no family holds: %s", rule, listed, unreadableStateLocalReason)
					continue
				}
				t.Errorf("the %s family holds %s, which this test names as a case no family holds: remove unreadableStateLocalCase", family, listed)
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
	if !local {
		t.Errorf("no census state lists %s, which this test names as a case no family holds: remove unreadableStateLocalCase", unreadableStateLocalCase)
	}
	for _, tool := range append(slices.Sorted(maps.Keys(matrixRowsHiddenAtTheGate)), "dispatch_result") {
		if !reached[tool] {
			t.Errorf("no census state lists a case of %s on a route that answers a hidden row as a missing one, so the test holds none of its rules", tool)
		}
	}
	return byFamily
}

type unreadableStateRequest struct {
	method, path string
	body         map[string]any
}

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

func unreadableStateRequestOf(ctx context.Context, catalogue GoingCatalogue, tool string, arguments map[string]any) (unreadableStateRequest, error) {
	var sent unreadableStateRequest
	response, err := GoingCaller{Catalogue: catalogue, BaseURL: testServerURL, Doer: unreadableStateDoer{sent: &sent}}.Do(ctx, tool, arguments)
	if err != nil {
		return sent, err
	}
	_ = response.Body.Close()
	return sent, nil
}

type unreadableStateCall struct {
	route        apiRoute
	argument     string
	keyed        bool
	approveOnly  bool
	row, missing unreadableStateRequest
}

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
	hidden := route.HidesRow != nil
	switch {
	case len(chosen.path) != 1 || argument == "":
		return unreadableStateCall{}, "", fmt.Errorf("%s names its row by no {id} alone", name)
	case uuid.Validate(row) != nil:
		return unreadableStateCall{}, "", fmt.Errorf("%s names the row %q, no whole id", name, row)
	case !mounted:
		return unreadableStateCall{}, "", fmt.Errorf("%s is no route the server mounts", name)
	case !hidden:
		return unreadableStateCall{}, "", fmt.Errorf("%s is no route that answers a hidden row as a missing one (routeRow.HidesRow)", name)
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

type unreadableStateBuilt struct {
	*unreadableStateCase
	targets          map[string]string
	row, missing     string
	calls            []unreadableStateCall
	projects, public []string
}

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

type unreadableStateCaller struct {
	name                      string
	actor                     any
	session                   string
	approveOnly               bool
	delegated                 bool
	gate                      string
	answersUnreadable         bool
	answersAsItsCall          bool
	readsOnlyItsConversations bool
	request                   func(t *testing.T, method, path string, body any) *http.Request
}

func unreadableStateBearer(token string) func(*testing.T, string, string, any) *http.Request {
	return func(t *testing.T, method, path string, body any) *http.Request {
		return brokerRequest(t, method, path, body, "Bearer "+token, "")
	}
}

func unreadableStatePresenting(caller *brokerCaller, token string) func(*testing.T, string, string, any) *http.Request {
	return func(t *testing.T, method, path string, body any) *http.Request {
		return caller.presenting(t, method, path, token, body)
	}
}

func unreadableStateAtABrowser(login string) func(*testing.T, string, string, any) *http.Request {
	return func(t *testing.T, method, path string, body any) *http.Request {
		return withPerson(brokerRequest(t, method, path, body, "", ""), login)
	}
}

var unreadableStateActing = map[string]any{"kind": "session", "id": capabilityActingSession}

func unreadableStateCallers(t *testing.T, rig *brokerTokenRig) []unreadableStateCaller {
	t.Helper()
	personal := mintPersonalToken(t, rig.handler, unlistedPerson, "the unlisted person's token", nil).Token
	caller := newBrokerCaller(t)
	const approveToken = "the unlisted person's approve-only token"
	approve := approveOnlyAnswer(caller.jkt)
	approve.Person = unlistedPerson
	rig.broker.Says(approveToken, approve)
	return []unreadableStateCaller{
		{name: "the unlisted person at a browser", answersUnreadable: true, request: unreadableStateAtABrowser(unlistedPerson)},
		{name: "the unlisted person's personal token, which lists no project", actor: unreadableStateActing, answersUnreadable: true, request: unreadableStateBearer(personal)},
		{name: "the shared agent token, naming a session in actor", actor: unreadableStateActing, request: unreadableStateBearer("agent-token")},
		{name: approveToken, session: brokerTestSession, approveOnly: true, request: unreadableStatePresenting(caller, approveToken)},
	}
}

func unreadableStateOtherCallers(t *testing.T, rig *brokerTokenRig, issuer *serviceTokenIssuer) []unreadableStateCaller {
	t.Helper()
	caller := newBrokerCaller(t)
	const ownerBroker, ownerNaming, ownerPod, ownerBox = "the owner's broker token, which names no project", "the owner's broker token naming " + brokerTestProject,
		"the owner's pod's token", "the owner's box sign-in"
	pod := personScopedTokenAnswer(caller.jkt)
	pod.PersonPod = true
	rig.broker.Says(ownerBroker, personScopedTokenAnswer(caller.jkt))
	rig.broker.Says(ownerNaming, liveNamedToken(caller.jkt))
	rig.broker.Says(ownerPod, pod)
	rig.broker.Says(ownerBox, signInApproveAnswer(caller.jkt))
	const listed = "MXRMEM"
	for _, project := range []string{listed, unreadableStateNoOpProject} {
		requireTaken(t, "create project "+project, rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
		seedMember(t, rig.database, rig.deps, unreadableRowRestricted, string(model.MemberRestricted), project)
	}
	restricted := mintListingToken(t, rig.handler, unreadableRowRestricted, "the restricted member's token", []string{listed, unreadableStateNoOpProject})
	return []unreadableStateCaller{
		{name: ownerBroker, session: brokerTestSession, answersUnreadable: true, request: unreadableStatePresenting(caller, ownerBroker)},
		{name: "the owner's personal token, which lists no project", actor: unreadableStateActing, answersUnreadable: true, request: unreadableStateBearer(writingPersonalToken)},
		{name: ownerNaming, session: brokerTestSession, answersAsItsCall: true, request: unreadableStatePresenting(caller, ownerNaming)},
		{name: ownerPod, session: brokerTestSession, request: unreadableStatePresenting(caller, ownerPod)},
		{name: ownerBox, session: brokerTestSession, request: unreadableStatePresenting(caller, ownerBox)},
		{name: "a service-account token of the bare issuer, naming a session in actor", actor: unreadableStateActing,
			request: unreadableStateBearer(issuer.mint(t, serviceTokenAudience))},
		{name: "the restricted member at a browser", answersUnreadable: true, readsOnlyItsConversations: true,
			request: unreadableStateAtABrowser(unreadableRowRestricted)},
		{name: "the restricted member's personal token", actor: unreadableStateActing, answersUnreadable: true, readsOnlyItsConversations: true,
			request: unreadableStateBearer(restricted)},
	}
}

func unreadableStateNamingCallers(rig *brokerTokenRig, caller *brokerCaller, project string) []unreadableStateCaller {
	scoped := liveNamedToken(caller.jkt)
	scoped.Person, scoped.Projects = unlistedPerson, []string{project}
	delegated := personScopedTokenAnswer(caller.jkt)
	delegated.Person, delegated.Subject, delegated.Scope = unlistedPerson, brokerTestSession, ""
	delegated.ProjectScope, delegated.Projects = ciphertoken.ProjectScopeDelegated, []string{project}
	delegated.Act = &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + project}
	scopedToken, delegatedToken := "the unlisted person's token naming "+project, "the unlisted person's delegated token of "+project
	rig.broker.Says(scopedToken, scoped)
	rig.broker.Says(delegatedToken, delegated)
	return []unreadableStateCaller{
		{name: scopedToken, session: brokerTestSession, answersAsItsCall: true, request: unreadableStatePresenting(caller, scopedToken)},
		{name: delegatedToken, session: brokerTestSession, delegated: true, answersAsItsCall: true,
			request: unreadableStatePresenting(caller, delegatedToken)},
	}
}

var unreadableStateGates = map[string]string{
	"service-broker":     "SIGN_IN_REQUIRED",
	"results-only":       "RESULTS_ONLY_TOKEN",
	"read-only-broker":   "READ_ONLY_TOKEN",
	"read-only-personal": "READ_ONLY_TOKEN",
	"cut":                "READ_ONLY_TOKEN",
}

func unreadableStateGatedCallers(t *testing.T, rig *brokerTokenRig, issuer *serviceTokenIssuer) []unreadableStateCaller {
	t.Helper()
	var gated []unreadableStateCaller
	for _, class := range credentialClasses(t, issuer, asof.CutAt(databaseClock(t, rig.database).Add(-time.Hour)), rig) {
		if gate := unreadableStateGates[class.name]; gate != "" {
			gated = append(gated, unreadableStateCaller{name: "the credential class " + class.name, actor: class.actor(), session: class.session,
				gate: gate, request: class.request})
		}
	}
	if len(gated) != len(unreadableStateGates) {
		t.Fatalf("credentialClasses gives %d of the %d classes that a gate refuses before any row is read", len(gated), len(unreadableStateGates))
	}
	return gated
}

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

func (state unreadableStateBuilt) describe(caller unreadableStateCaller, call unreadableStateCall, keyed bool) string {
	key := "with no Idempotency-Key"
	if keyed {
		key = "under an Idempotency-Key"
	}
	return fmt.Sprintf("%s by %s, %s %s %s (a state of %s)", state.name(), caller.name, call.route.Method, call.route.Pattern, key,
		strings.Join(state.rules, ", "))
}

func unreadableStateHolds(t *testing.T, what, row, missing string, hidden, absent *httptest.ResponseRecorder) {
	t.Helper()
	if want := strings.ReplaceAll(absent.Body.String(), missing, row); hidden.Code != absent.Code || hidden.Body.String() != want {
		t.Errorf("%s: the row %s answers %d %s, and an id no row holds %d %s, want one answer",
			what, row, hidden.Code, strings.TrimSpace(hidden.Body.String()), absent.Code, strings.TrimSpace(absent.Body.String()))
	}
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
		switch {
		case caller.answersUnreadable:
			for _, answered := range []checked{hidden, absent} {
				requireUnreadableStep(t, what, answered.answer, call.route.Method, call.route.Pattern)
			}
		case caller.answersAsItsCall:
			refused := caller.send(t, rig, call.missing, state.each.added, "")
			for _, answered := range []checked{hidden, absent} {
				requireDeniedAsItsCall(t, what, answered.answer, call.route.Method, call.route.Pattern, refused)
			}
		case caller.approveOnly && resolvesAnAsk && askKind != "approval":
			for _, answered := range []checked{hidden, absent} {
				if steps := answered.answer.Steps; len(steps) != 1 || steps[0].Verdict != "denied" || steps[0].Code != "APPROVE_ONLY_TOKEN" {
					t.Errorf("%s: the check answered %+v, want one step denied APPROVE_ONLY_TOKEN, the state gate's refusal of an ask that is no approval request",
						what, answered.answer)
				}
			}
		}
	}
}

const unreadableStateNoOpProject = "MXNOOP"

type unreadableStateNoOp struct {
	tool, route string
	seed        func(t *testing.T, rig *brokerTokenRig, issue string, setter unreadableStateCaller) (map[string]string, map[string]any)
}

var unreadableStateNoOps = []unreadableStateNoOp{
	{tool: "dispatch_resolve_comment", route: "PUT /api/v2/comments/{id}/state",
		seed: func(t *testing.T, rig *brokerTokenRig, issue string, setter unreadableStateCaller) (map[string]string, map[string]any) {
			return map[string]string{"comment": seededID(t, rig, "comment", "/api/v1/issues/"+issue+"/comments", map[string]any{
				"body": "A remark " + setter.name + " resolves twice.",
			})}, nil
		}},
	{tool: "dispatch_resolve_ask", route: "PUT /api/v2/asks/{id}/state",
		seed: func(t *testing.T, rig *brokerTokenRig, issue string, setter unreadableStateCaller) (map[string]string, map[string]any) {
			return map[string]string{"ask": seededID(t, rig, "ask", "/api/v1/issues/"+issue+"/asks", map[string]any{
				"question": "Which way, as " + setter.name + " resolves it twice?",
			})}, map[string]any{"kind": "resolved", "reason": "Settled twice by " + setter.name + "."}
		}},
	{tool: "dispatch_result", route: "PUT /api/v2/results/{id}/state",
		seed: func(t *testing.T, rig *brokerTokenRig, issue string, setter unreadableStateCaller) (map[string]string, map[string]any) {
			recorder := setter.session
			if recorder == "" {
				recorder = capabilityActingSession
			}
			recorded := recordResultAsSession(t, rig.handler, issue, recorder, resultBody("k1", "pass", headCommit, nil))
			return map[string]string{"retract": recorded.ID}, map[string]any{"reason": "Retracted twice by " + setter.name + "."}
		}},
}

type unreadableStateExcuse struct {
	reason, code string
}

func unreadableStateNoOpExcuse(caller unreadableStateCaller, call unreadableStateCall) unreadableStateExcuse {
	route := call.route.Method + " " + call.route.Pattern
	state, _ := call.row.body["state"].(string)
	switch {
	case caller.gate != "":
		return unreadableStateExcuse{"a gate of every write refuses the class before any row is read", caller.gate}
	case caller.approveOnly && !call.route.ApproveOnly:
		return unreadableStateExcuse{"the approve list admits an approve-only token to no state of " + route, "APPROVE_ONLY_TOKEN"}
	case caller.approveOnly && !call.approveOnly:
		return unreadableStateExcuse{fmt.Sprintf("the approve list admits an approve-only token to %s in the states %s alone, and the no-op sends state %s",
			route, strings.Join(call.route.ApproveStates, " and "), state), "APPROVE_ONLY_TOKEN"}
	case caller.delegated && call.route.Delegation == "":
		return unreadableStateExcuse{"the delegation list admits a delegated token to no state of " + route, delegationOnlyCode}
	case caller.delegated && call.route.DelegationState != "" && call.route.DelegationState != state:
		return unreadableStateExcuse{fmt.Sprintf("the delegation list admits a delegated token to %s in the state %s alone, and the no-op sends state %s",
			route, call.route.DelegationState, state), delegationOnlyCode}
	}
	return unreadableStateExcuse{}
}

type unreadableStateSetter struct {
	state  unreadableStateBuilt
	caller unreadableStateCaller
}

func unreadableStateSetNoOps(t *testing.T, rig *brokerTokenRig, routes map[string]apiRoute, family capabilityMatrixFamily, callers []unreadableStateCaller,
	naming *brokerCaller) []unreadableStateSetter {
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
	issue := createdIssue(t, "file the no-op rows' issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": unreadableStateNoOpProject, "title": "Rows each caller sets and sets again", "force": true})).Key
	uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	restricted := liveNamedToken(naming.jkt)
	restricted.Person, restricted.Projects = unreadableRowRestricted, []string{unreadableStateNoOpProject}
	const restrictedToken = "the restricted member's token naming " + unreadableStateNoOpProject
	rig.broker.Says(restrictedToken, restricted)
	callers = slices.Concat(callers, unreadableStateNamingCallers(rig, naming, unreadableStateNoOpProject), []unreadableStateCaller{
		{name: restrictedToken, session: brokerTestSession, answersAsItsCall: true, request: unreadableStatePresenting(naming, restrictedToken)},
	})
	taken := func(response *httptest.ResponseRecorder) bool {
		return response.Code >= http.StatusOK && response.Code < http.StatusMultipleChoices
	}
	var setters []unreadableStateSetter
	for _, noOp := range held {
		for _, caller := range callers {
			targets, policy := noOp.seed(t, rig, issue, caller)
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
			set := caller.send(t, rig, call.row, nil, "")
			if excuse := unreadableStateNoOpExcuse(caller, call); excuse != (unreadableStateExcuse{}) {
				if code, _ := unreadableRowRefusal(set); set.Code != http.StatusForbidden || code != excuse.code {
					t.Errorf("the no-op of %s by %s: the test holds that it cannot set the state (%s), and setting it answered %d %s, want 403 %s",
						noOp.route, caller.name, excuse.reason, set.Code, strings.TrimSpace(set.Body.String()), excuse.code)
				}
				if caller.gate != "" {
					unreadableStateHolds(t, "the no-op of "+noOp.route+" by "+caller.name+", while its row is there to read", state.row, state.missing,
						set, caller.send(t, rig, call.missing, nil, ""))
				}
				t.Logf("the no-op of %s by %s is not set: %s; setting it answered %d %s", noOp.route, caller.name, excuse.reason, set.Code, excuse.code)
				continue
			}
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

func newUnreadableStateRig(t *testing.T, fill storetest.Filled, family capabilityMatrixFamily, issuer *serviceTokenIssuer) *brokerTokenRig {
	t.Helper()
	var options testServerOptions
	if family.options != nil {
		options = family.options(t)
	}
	options.store = storetest.OpenFilled(t, fill)
	options.oidc = issuer.verifier(t)
	rig := newBrokerTokenRigOn(t, options, serveDelegationForTest)
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	seedMember(t, rig.database, rig.deps, unreadableRowRestricted, string(model.MemberRestricted), "")
	return rig
}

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

type unreadableStateKept struct {
	call            unreadableStateCall
	caller          unreadableStateCaller
	key, missingKey string
}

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

func TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachCensusStateOfItsRoute(t *testing.T) {
	t.Parallel()
	states := unreadableCensusStates(t)
	for rule, cases := range unreadableAtCallStates {
		states[rule] = append(states[rule], cases...)
	}
	byFamily := unreadableStateCases(t, states)
	fill := capabilityMatrixFixture(t)
	for _, name := range slices.Sorted(maps.Keys(byFamily)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			family := capabilityMatrixFamilies[name]
			issuer := newServiceTokenIssuer(t)
			rig := newUnreadableStateRig(t, fill, family, issuer)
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
			others := unreadableStateOtherCallers(t, rig, issuer)
			naming := newBrokerCaller(t)
			setters := unreadableStateSetNoOps(t, rig, routes, family, slices.Concat(callers, others, unreadableStateGatedCallers(t, rig, issuer)), naming)
			hidden := slices.Clone(public)
			for _, setter := range setters {
				for _, project := range setter.state.public {
					if !slices.Contains(hidden, project) {
						hidden = append(hidden, project)
					}
				}
			}
			replay := newUnreadableStateRig(t, fill, family, issuer)
			kept := unreadableStateKeep(t, replay, built)
			unreadableStateHide(t, rig, hidden)
			accessWrite(t, rig.database, "take "+unreadableRowRestricted+" off "+unreadableStateNoOpProject+"'s access list", func(tx pgx.Tx) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, unreadableStateNoOpProject, access.PrincipalPerson, unreadableRowRestricted,
					model.Actor{Kind: "user", ID: brokerTestPerson})
				return err
			})
			unreadableStateHide(t, replay, public)
			byProject := map[string][]unreadableStateCaller{}
			for _, state := range built {
				if len(state.projects) > 0 && byProject[state.projects[0]] == nil {
					byProject[state.projects[0]] = unreadableStateNamingCallers(rig, naming, state.projects[0])
				}
			}
			for index, state := range built {
				t.Run(state.name(), func(t *testing.T) {
					every := slices.Concat(callers, others)
					if len(state.projects) == 0 {
						every = slices.DeleteFunc(every, func(caller unreadableStateCaller) bool { return !caller.readsOnlyItsConversations })
					} else {
						every = append(every, byProject[state.projects[0]]...)
					}
					unreadableStatePairs(t, rig, state, every)
					unreadableStateChecks(t, rig, state, every)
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
