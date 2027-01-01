//go:build testhooks

package rest_test

import (
	"fmt"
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

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/toolspec"
)

func unreadableStateOnTheRoutes(each capabilityMatrixCase) bool {
	if strings.Contains(each.state, "missing") || each.targets["comment"] == matrixOwnerlessComment {
		return false
	}
	return matrixRowsHiddenAtTheGate[each.tool] || each.tool == "dispatch_result" && each.targets["issue"] == ""
}

type unreadableStateCase struct {
	each capabilityMatrixCase
}

func (state *unreadableStateCase) Name() string {
	return state.each.tool + "/" + state.each.state
}

func unreadableStateCases(t *testing.T) map[string][]*unreadableStateCase {
	t.Helper()
	byFamily := map[string][]*unreadableStateCase{}
	reached := map[string]bool{}
	for name, family := range capabilityMatrixFamilies {
		for _, each := range family.cases {
			if unreadableStateOnTheRoutes(each) {
				byFamily[name] = append(byFamily[name], &unreadableStateCase{each: each})
				reached[each.tool] = true
			}
		}
	}
	for _, tool := range append(slices.Sorted(maps.Keys(matrixRowsHiddenAtTheGate)), "dispatch_result") {
		if !reached[tool] {
			t.Errorf("the matrix holds no case of %s on a route that answers a hidden row as a missing one", tool)
		}
	}
	for name := range byFamily {
		if len(capabilityMatrixFamilies[name].unreadableTests) == 0 {
			t.Errorf("the %s family holds cases on a route that answers a hidden row as a missing one, and names no test of them", name)
		}
	}
	return byFamily
}

type unreadableStateCall struct {
	route        core.ApiRouteForTest
	argument     string
	keyed        bool
	approveOnly  bool
	row, missing testserver.GoingCall
}

var unreadableStateV1Rows = map[string]core.GoingRoute{
	"dispatch_edit_ask":        {Method: http.MethodPatch, Pattern: "/api/v1/asks/{id}", Path: map[string]string{"id": "ask"}},
	"dispatch_resolve_ask":     {Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/resolve", Path: map[string]string{"id": "ask"}},
	"dispatch_edit_comment":    {Method: http.MethodPatch, Pattern: "/api/v1/comments/{id}", Path: map[string]string{"id": "comment"}},
	"dispatch_delete_comment":  {Method: http.MethodDelete, Pattern: "/api/v1/comments/{id}", Path: map[string]string{"id": "comment"}},
	"dispatch_resolve_comment": {Method: http.MethodPost, Pattern: "/api/v1/comments/{id}/resolve", Path: map[string]string{"id": "comment"}},
	"dispatch_edit_message":    {Method: http.MethodPatch, Pattern: "/api/v1/messages/{id}", Path: map[string]string{"id": "message"}},
	"dispatch_delete_message":  {Method: http.MethodDelete, Pattern: "/api/v1/messages/{id}", Path: map[string]string{"id": "message"}},
	"dispatch_result":          {Method: http.MethodPost, Pattern: "/api/v1/results/{id}/retract", Path: map[string]string{"id": "retract"}},
}

func unreadableStateV1Catalogue() core.GoingCatalogue {
	catalogue := core.GoingCatalogue{ByAction: map[string]int{}}
	for _, tool := range toolspec.DispatchTools {
		if row, held := unreadableStateV1Rows[tool.Name]; held {
			catalogue.ByAction[tool.Name] = len(catalogue.ActionsForAPI)
			catalogue.ActionsForAPI = append(catalogue.ActionsForAPI, core.GoingAction{
				Action: tool.Name, Routes: []core.GoingRoute{row}, Request: tool.Arguments,
			})
		}
	}
	return catalogue
}

func unreadableStateCallAt(catalogue core.GoingCatalogue, routes map[string]core.ApiRouteForTest, tool string, arguments map[string]any,
	missing string) (unreadableStateCall, string, error) {
	sent, err := testserver.GoingCallOf(catalogue, tool, arguments, "")
	if err != nil {
		return unreadableStateCall{}, "", err
	}
	name := sent.Route.Method + " " + sent.Route.Pattern
	argument := core.GoingRoutePathForTest(&sent.Route)["id"]
	row, _ := arguments[argument].(string)
	route, mounted := routes[name]
	hidden := route.HidesRow != nil
	switch {
	case len(core.GoingRoutePathForTest(&sent.Route)) != 1 || argument == "":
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
	call := unreadableStateCall{route: route, argument: argument, keyed: usecases.KeyedMethodForTest(route), row: sent}
	if call.missing, err = testserver.GoingCallOf(catalogue, tool, absent, ""); err != nil {
		return unreadableStateCall{}, "", err
	}
	state, _ := call.row.Body["state"].(string)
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

func buildUnreadableState(t *testing.T, rig *testserver.BrokerTokenRig, routes map[string]core.ApiRouteForTest, state *unreadableStateCase) (unreadableStateBuilt, error) {
	t.Helper()
	ctx := t.Context()
	built := unreadableStateBuilt{unreadableStateCase: state, targets: map[string]string{}, missing: uuid.NewString()}
	targets := built.targets
	maps.Copy(targets, state.each.targets)
	for name, statement := range state.each.lookup {
		var id string
		if err := rig.Database.Pool.QueryRow(ctx, statement).Scan(&id); err != nil {
			return built, fmt.Errorf("look up the target %s: %w", name, err)
		}
		targets[name] = id
	}
	arguments := callArguments(targets, state.each.policy)
	delete(arguments, "actor")
	maps.Copy(arguments, state.each.withheld)
	for _, catalogue := range []core.GoingCatalogue{api.ServerGoingV2ForTest(rig.Served), unreadableStateV1Catalogue()} {
		call, row, err := unreadableStateCallAt(catalogue, routes, state.each.tool, arguments, built.missing)
		if err != nil {
			return built, err
		}
		if built.row != "" && row != built.row {
			return built, fmt.Errorf("its /api/v2 call names the row %s and its /api/v1 call %s", built.row, row)
		}
		built.row = row
		built.calls = append(built.calls, call)
	}
	testserver.CapabilityRig{Check: rig, Call: rig}.RequireRowsHeld(t, state.Name(), built.row)
	route := built.calls[0].route
	if targets[built.calls[0].argument] != built.row {
		return built, fmt.Errorf("its row %s is no target its check names", built.row)
	}
	resolve, addressed := api.ServerResolverOfForTest(rig.Served, route.ProjectOf)
	if !addressed {
		return built, fmt.Errorf("%s %s reads its row's project through no resolver", route.Method, route.Pattern)
	}
	resolvers := []core.ProjectResolverForTest{resolve}
	if second := api.ServerSecondProjectResolverForForTest(rig.Served, route); second != nil {
		resolvers = append(resolvers, second)
	}
	for _, resolver := range resolvers {
		project, private, err := resolver(ctx, rig.Database.Pool, core.StepPathForTest{"id": built.row})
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
	readsProject              string
	request                   func(t *testing.T, method, path string, body any) *http.Request
}

var unreadableStateActing = map[string]any{"kind": "session", "id": apitest.CapabilityActingSession}

func unreadableStateCallers(t *testing.T, rig *testserver.BrokerTokenRig) []unreadableStateCaller {
	t.Helper()
	personal := apitest.MintPersonalToken(t, rig.Handler, apitest.UnlistedPerson, "the unlisted person's token", nil).Token
	caller := testserver.NewBrokerCaller(t)
	const approveToken = "the unlisted person's approve-only token"
	approve := apitest.ApproveOnlyAnswer(caller.Jkt)
	approve.Person = apitest.UnlistedPerson
	rig.Broker.Says(approveToken, approve)
	return []unreadableStateCaller{
		{name: "the unlisted person at a browser", answersUnreadable: true, request: apitest.UnreadableStateAtABrowser(apitest.UnlistedPerson)},
		{name: "the unlisted person's personal token, which lists no project", actor: unreadableStateActing, answersUnreadable: true, request: apitest.UnreadableStateBearer(personal)},
		{name: "the shared agent token, naming a session in actor", actor: unreadableStateActing, request: apitest.UnreadableStateBearer("agent-token")},
		{name: approveToken, session: apitest.BrokerTestSession, approveOnly: true, request: testserver.UnreadableStatePresenting(caller, approveToken)},
	}
}

func unreadableStateOtherCallers(t *testing.T, rig *testserver.BrokerTokenRig, issuer *apitest.ServiceTokenIssuer) []unreadableStateCaller {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	const ownerBroker, ownerNaming, ownerPod, ownerBox = "the owner's broker token, which names no project", "the owner's broker token naming " + apitest.BrokerTestProject,
		"the owner's pod's token", "the owner's box sign-in"
	pod := apitest.PersonScopedTokenAnswer(caller.Jkt)
	pod.PersonPod = true
	rig.Broker.Says(ownerBroker, apitest.PersonScopedTokenAnswer(caller.Jkt))
	rig.Broker.Says(ownerNaming, apitest.LiveNamedToken(caller.Jkt))
	rig.Broker.Says(ownerPod, pod)
	rig.Broker.Says(ownerBox, apitest.SignInApproveAnswer(caller.Jkt))
	const listed = "MXRMEM"
	for _, project := range []string{listed, unreadableStateNoOpProject} {
		apitest.RequireTaken(t, "create project "+project, rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
		testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnreadableRowRestricted, string(model.MemberRestricted), project)
	}
	restricted := apitest.MintListingToken(t, rig.Handler, apitest.UnreadableRowRestricted, "the restricted member's token", []string{listed, unreadableStateNoOpProject})
	return []unreadableStateCaller{
		{name: ownerBroker, session: apitest.BrokerTestSession, answersUnreadable: true, request: testserver.UnreadableStatePresenting(caller, ownerBroker)},
		{name: "the owner's personal token, which lists other projects", actor: unreadableStateActing, answersUnreadable: true, request: apitest.UnreadableStateBearer(testserver.WritingPersonalToken)},
		{name: ownerNaming, session: apitest.BrokerTestSession, answersAsItsCall: true, readsProject: apitest.BrokerTestProject, request: testserver.UnreadableStatePresenting(caller, ownerNaming)},
		{name: ownerPod, session: apitest.BrokerTestSession, request: testserver.UnreadableStatePresenting(caller, ownerPod)},
		{name: ownerBox, session: apitest.BrokerTestSession, request: testserver.UnreadableStatePresenting(caller, ownerBox)},
		{name: "a service-account token of the bare issuer, naming a session in actor", actor: unreadableStateActing,
			request: apitest.UnreadableStateBearer(issuer.MintMethod(t, apitest.ServiceTokenAudience))},
		{name: "the restricted member at a browser", answersUnreadable: true, readsOnlyItsConversations: true,
			request: apitest.UnreadableStateAtABrowser(apitest.UnreadableRowRestricted)},
		{name: "the restricted member's personal token", actor: unreadableStateActing, answersUnreadable: true, readsOnlyItsConversations: true,
			request: apitest.UnreadableStateBearer(restricted)},
	}
}

func unreadableStateNamingCallers(rig *testserver.BrokerTokenRig, caller *testserver.BrokerCaller, project string) []unreadableStateCaller {
	scoped := apitest.LiveNamedToken(caller.Jkt)
	scoped.Person, scoped.Projects = apitest.UnlistedPerson, []string{project}
	delegated := apitest.PersonScopedTokenAnswer(caller.Jkt)
	delegated.Person, delegated.Subject, delegated.Scope = apitest.UnlistedPerson, apitest.BrokerTestSession, ""
	delegated.ProjectScope, delegated.Projects = ciphertoken.ProjectScopeDelegated, []string{project}
	delegated.Act = &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + project}
	scopedToken, delegatedToken := "the unlisted person's token naming "+project, "the unlisted person's delegated token of "+project
	rig.Broker.Says(scopedToken, scoped)
	rig.Broker.Says(delegatedToken, delegated)
	return []unreadableStateCaller{
		{name: scopedToken, session: apitest.BrokerTestSession, answersAsItsCall: true, request: testserver.UnreadableStatePresenting(caller, scopedToken)},
		{name: delegatedToken, session: apitest.BrokerTestSession, delegated: true, answersAsItsCall: true,
			request: testserver.UnreadableStatePresenting(caller, delegatedToken)},
	}
}

var unreadableStateGates = map[string]string{
	"service-broker":     "SIGN_IN_REQUIRED",
	"results-only":       "RESULTS_ONLY_TOKEN",
	"read-only-broker":   "READ_ONLY_TOKEN",
	"read-only-personal": "READ_ONLY_TOKEN",
	"cut":                "READ_ONLY_TOKEN",
}

func unreadableStateGatedCallers(t *testing.T, rig *testserver.BrokerTokenRig, issuer *apitest.ServiceTokenIssuer) []unreadableStateCaller {
	t.Helper()
	var gated []unreadableStateCaller
	for _, class := range testserver.CredentialClasses(t, issuer, asof.CutAt(apitest.DatabaseClock(t, rig.Database).Add(-time.Hour)), rig) {
		if gate := unreadableStateGates[class.Name]; gate != "" {
			gated = append(gated, unreadableStateCaller{name: "the credential class " + class.Name, actor: class.Actor(), session: class.Session,
				gate: gate, request: class.Request})
		}
	}
	if len(gated) != len(unreadableStateGates) {
		t.Fatalf("credentialClasses gives %d of the %d classes that a gate refuses before any row is read", len(gated), len(unreadableStateGates))
	}
	return gated
}

func (caller unreadableStateCaller) Send(t *testing.T, rig *testserver.BrokerTokenRig, sent testserver.GoingCall, added map[string]any, key string) *httptest.ResponseRecorder {
	t.Helper()
	body := maps.Clone(sent.Body)
	if caller.actor != nil {
		body["actor"] = caller.actor
	}
	maps.Copy(body, added)
	request := caller.request(t, sent.Route.Method, sent.Path, body)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return rig.Serve(request)
}

func (state unreadableStateBuilt) Describe(caller unreadableStateCaller, call unreadableStateCall, keyed bool) string {
	key := "with no Idempotency-Key"
	if keyed {
		key = "under an Idempotency-Key"
	}
	return fmt.Sprintf("%s by %s, %s %s %s", state.Name(), caller.name, call.route.Method, call.route.Pattern, key)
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

func unreadableStatePairs(t *testing.T, rig *testserver.BrokerTokenRig, state unreadableStateBuilt, callers []unreadableStateCaller) {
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
				unreadableStateHolds(t, state.Describe(caller, call, keyed), state.row, state.missing,
					caller.Send(t, rig, call.row, state.each.added, hiddenKey), caller.Send(t, rig, call.missing, state.each.added, absentKey))
			}
		}
	}
}

func unreadableStateChecks(t *testing.T, rig *testserver.BrokerTokenRig, contract *testserver.TourContract, state unreadableStateBuilt, callers []unreadableStateCaller) {
	t.Helper()
	asking := testserver.CapabilityRig{Check: rig}
	checks := testserver.TableRoute(t, "POST "+apitest.CapabilityChecksPath)
	call := state.calls[0]
	absentTargets := maps.Clone(state.targets)
	absentTargets[call.argument] = state.missing
	askKind := ""
	resolvesAnAsk := call.route.Method+" "+call.route.Pattern == "PUT /api/v2/asks/{id}/state" && call.row.Body["state"] == "resolved"
	if resolvesAnAsk {
		if err := rig.Database.Pool.QueryRow(t.Context(), `select kind from asks where id = $1::uuid`, state.row).Scan(&askKind); err != nil {
			t.Fatalf("%s: read the kind of the ask %s: %v", state.Name(), state.row, err)
		}
	}
	for _, caller := range callers {
		class := apitest.CredentialClass{Name: caller.name, Acting: caller.actor != nil, Request: caller.request}
		hidden := asking.Send(t, class, apitest.CapabilityRequest(class, state.each.tool, state.targets, state.each.policy), nil)
		absent := asking.Send(t, class, apitest.CapabilityRequest(class, state.each.tool, absentTargets, state.each.policy), nil)
		what := fmt.Sprintf("%s by %s, the capability check of %s %s", state.Name(), caller.name, call.route.Method, call.route.Pattern)
		if hidden.Response.Code != http.StatusOK || absent.Response.Code != http.StatusOK {
			t.Errorf("%s: the check of the row %s answered %d %s, and of an id no row holds %d %s, want 200 each", what, state.row,
				hidden.Response.Code, strings.TrimSpace(hidden.Response.Body.String()), absent.Response.Code, strings.TrimSpace(absent.Response.Body.String()))
			continue
		}
		if want := strings.ReplaceAll(absent.Response.Body.String(), state.missing, state.row); hidden.Response.Body.String() != want {
			t.Errorf("%s: the row %s answers %s, and an id no row holds %s, want one answer", what, state.row,
				strings.TrimSpace(hidden.Response.Body.String()), strings.TrimSpace(absent.Response.Body.String()))
		}
		var answers []requestkit.CapabilityCheckAnswerForTest
		for _, checked := range []*httptest.ResponseRecorder{hidden.Response, absent.Response} {
			contract.Hold(t, checks, checked)
			answers = append(answers, apitest.DecodeBody[requestkit.CapabilityCheckAnswerForTest](t, checked))
		}
		switch {
		case caller.answersUnreadable:
			want := core.CapabilityStepAnswerForTest{Method: call.route.Method, Route: call.route.Pattern, Verdict: "at-call", Reason: "TARGET_NOT_READABLE"}
			for _, answer := range answers {
				if answer.Decision != "at-call" || len(answer.Steps) != 1 || len(answer.Gaps) != 0 || answer.Steps[0] != want {
					t.Errorf("%s: the check answered %+v, want at-call with no gaps and the one step %+v", what, answer, want)
				}
			}
		case caller.answersAsItsCall:
			refused := caller.Send(t, rig, call.missing, state.each.added, "")
			contract.HoldStatusOrDefault(t, call.route, refused)
			refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, refused)
			if refused.Code < http.StatusBadRequest || refused.Code >= http.StatusInternalServerError {
				t.Errorf("%s: its call for an id no row holds answered %d %s, want a refusal", what, refused.Code, strings.TrimSpace(refused.Body.String()))
			}
			for _, answer := range answers {
				if answer.Decision != "denied" || len(answer.Steps) != 1 || len(answer.Gaps) != 0 ||
					answer.Steps[0].Method != call.route.Method || answer.Steps[0].Route != call.route.Pattern || answer.Steps[0].Verdict != "denied" ||
					answer.Steps[0].Code != refusal.Code || answer.Steps[0].Message != refusal.Error {
					t.Errorf("%s: the check answered %+v, want no gaps and one step %s %s denied with the code and message of its call for an id no row holds, which answers %d %s",
						what, answer, call.route.Method, call.route.Pattern, refused.Code, strings.TrimSpace(refused.Body.String()))
				}
			}
		case caller.approveOnly && resolvesAnAsk && askKind != "approval":
			for _, answer := range answers {
				if steps := answer.Steps; len(steps) != 1 || steps[0].Verdict != "denied" || steps[0].Code != "APPROVE_ONLY_TOKEN" {
					t.Errorf("%s: the check answered %+v, want one step denied APPROVE_ONLY_TOKEN, the state gate's refusal of an ask that is no approval request",
						what, answer)
				}
			}
		}
	}
}

const unreadableStateNoOpProject = "MXNOOP"

type unreadableStateNoOp struct {
	tool, route string
	seed        func(t *testing.T, rig *testserver.BrokerTokenRig, issue string, setter unreadableStateCaller) (map[string]string, map[string]any)
}

var unreadableStateNoOps = []unreadableStateNoOp{
	{tool: "dispatch_resolve_comment", route: "PUT /api/v2/comments/{id}/state",
		seed: func(t *testing.T, rig *testserver.BrokerTokenRig, issue string, setter unreadableStateCaller) (map[string]string, map[string]any) {
			return map[string]string{"comment": testserver.SeededID(t, rig, "comment", "/api/v1/issues/"+issue+"/comments", map[string]any{
				"body": "A remark " + setter.name + " resolves twice.",
			})}, nil
		}},
	{tool: "dispatch_resolve_ask", route: "PUT /api/v2/asks/{id}/state",
		seed: func(t *testing.T, rig *testserver.BrokerTokenRig, issue string, setter unreadableStateCaller) (map[string]string, map[string]any) {
			return map[string]string{"ask": testserver.SeededID(t, rig, "ask", "/api/v1/issues/"+issue+"/asks", map[string]any{
				"question": "Which way, as " + setter.name + " resolves it twice?",
			})}, map[string]any{"kind": "resolved", "reason": "Settled twice by " + setter.name + "."}
		}},
	{tool: "dispatch_result", route: "PUT /api/v2/results/{id}/state",
		seed: func(t *testing.T, rig *testserver.BrokerTokenRig, issue string, setter unreadableStateCaller) (map[string]string, map[string]any) {
			recorder := setter.session
			if recorder == "" {
				recorder = apitest.CapabilityActingSession
			}
			recorded := apitest.RecordResultAsSession(t, rig.Handler, issue, recorder, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
			return map[string]string{"retract": recorded.ID}, map[string]any{"reason": "Retracted twice by " + setter.name + "."}
		}},
}

type unreadableStateExcuse struct {
	reason, code string
}

func unreadableStateNoOpExcuse(caller unreadableStateCaller, call unreadableStateCall) unreadableStateExcuse {
	route := call.route.Method + " " + call.route.Pattern
	state, _ := call.row.Body["state"].(string)
	switch {
	case caller.gate != "":
		return unreadableStateExcuse{"a gate of every write refuses the class before any row is read", caller.gate}
	case caller.approveOnly && !call.route.ApproveOnly:
		return unreadableStateExcuse{"the approve list admits an approve-only token to no state of " + route, "APPROVE_ONLY_TOKEN"}
	case caller.approveOnly && !call.approveOnly:
		return unreadableStateExcuse{fmt.Sprintf("the approve list admits an approve-only token to %s in the states %s alone, and the no-op sends state %s",
			route, strings.Join(call.route.ApproveStates, " and "), state), "APPROVE_ONLY_TOKEN"}
	case caller.delegated && call.route.Delegation == "":
		return unreadableStateExcuse{"the delegation list admits a delegated token to no state of " + route, apitest.DelegationOnlyCode}
	case caller.delegated && call.route.DelegationState != "" && call.route.DelegationState != state:
		return unreadableStateExcuse{fmt.Sprintf("the delegation list admits a delegated token to %s in the state %s alone, and the no-op sends state %s",
			route, call.route.DelegationState, state), apitest.DelegationOnlyCode}
	}
	return unreadableStateExcuse{}
}

type unreadableStateSetter struct {
	state  unreadableStateBuilt
	caller unreadableStateCaller
}

func unreadableStateSetNoOps(t *testing.T, contract *testserver.TourContract, rig *testserver.BrokerTokenRig, routes map[string]core.ApiRouteForTest, family capabilityMatrixFamily, callers []unreadableStateCaller,
	naming *testserver.BrokerCaller) []unreadableStateSetter {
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
	issue := apitest.CreatedIssue(t, "file the no-op rows' issue", rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": unreadableStateNoOpProject, "title": "Rows each caller sets and sets again", "force": true})).Key
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	restricted := apitest.LiveNamedToken(naming.Jkt)
	restricted.Person, restricted.Projects = apitest.UnreadableRowRestricted, []string{unreadableStateNoOpProject}
	const restrictedToken = "the restricted member's token naming " + unreadableStateNoOpProject
	rig.Broker.Says(restrictedToken, restricted)
	callers = slices.Concat(callers, unreadableStateNamingCallers(rig, naming, unreadableStateNoOpProject), []unreadableStateCaller{
		{name: restrictedToken, session: apitest.BrokerTestSession, answersAsItsCall: true, request: testserver.UnreadableStatePresenting(naming, restrictedToken)},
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
			state, err := buildUnreadableState(t, rig, routes, &unreadableStateCase{each: each})
			if err != nil {
				t.Errorf("the no-op of %s by %s: %v, so the test cannot build it", noOp.route, caller.name, err)
				continue
			}
			call := state.calls[0]
			if name := call.route.Method + " " + call.route.Pattern; name != noOp.route {
				t.Errorf("the no-op of %s by %s: %s's /api/v2 binding takes %s", noOp.route, caller.name, noOp.tool, name)
				continue
			}
			set := caller.Send(t, rig, call.row, nil, "")
			if excuse := unreadableStateNoOpExcuse(caller, call); excuse != (unreadableStateExcuse{}) {
				contract.HoldStatusOrDefault(t, call.route, set)
				if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, set); set.Code != http.StatusForbidden || refusal.Code != excuse.code {
					t.Errorf("the no-op of %s by %s: the test holds that it cannot set the state (%s), and setting it answered %d %s, want 403 %s",
						noOp.route, caller.name, excuse.reason, set.Code, strings.TrimSpace(set.Body.String()), excuse.code)
				}
				if caller.gate != "" {
					unreadableStateHolds(t, "the no-op of "+noOp.route+" by "+caller.name+", while its row is there to read", state.row, state.missing,
						set, caller.Send(t, rig, call.missing, nil, ""))
				}
				t.Logf("the no-op of %s by %s is not set: %s; setting it answered %d %s", noOp.route, caller.name, excuse.reason, set.Code, excuse.code)
				continue
			}
			again := caller.Send(t, rig, call.row, nil, "")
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

func newUnreadableStateRig(t *testing.T, fill storetest.Filled, family capabilityMatrixFamily, issuer *apitest.ServiceTokenIssuer) *testserver.BrokerTokenRig {
	t.Helper()
	var options testserver.TestServerOptions
	if family.options != nil {
		options = family.options(t)
	}
	options.Store = storetest.OpenFilled(t, fill)
	options.Oidc = issuer.Verifier(t)
	rig := testserver.NewBrokerTokenRigOn(t, options, apitest.ServeDelegationForTest)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnreadableRowRestricted, string(model.MemberRestricted), "")
	return rig
}

func unreadableStateHide(t *testing.T, rig *testserver.BrokerTokenRig, projects []string) {
	t.Helper()
	ctx := t.Context()
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	for _, project := range projects {
		if _, _, err := access.SetOwner(ctx, tx, rig.Deps.Events, project, apitest.BrokerTestPerson, by); err != nil {
			t.Fatalf("give %s to %s: %v", project, apitest.BrokerTestPerson, err)
		}
		if _, _, err := access.SetVisibility(ctx, tx, rig.Deps.Events, project, model.ProjectPrivate, by); err != nil {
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

var unreadableStatesNotKept = map[string]string{
	"dispatch_resolve_ask/block-id-with-no-block-document": "its row names a block and no document, which no write of the server stores, so its call answers 500 to a caller who reads it",
}

func unreadableStateKeep(t *testing.T, rig *testserver.BrokerTokenRig, built []unreadableStateBuilt) [][]unreadableStateKept {
	t.Helper()
	callers := unreadableStateCallers(t, rig)
	kept := make([][]unreadableStateKept, len(built))
	for index, state := range built {
		if reason := unreadableStatesNotKept[state.Name()]; reason != "" {
			t.Logf("%s: no keyed request of it is kept: %s", state.Name(), reason)
			continue
		}
		if len(state.projects) == 0 || len(state.public) != len(state.projects) {
			t.Logf("%s: its row belongs to no project or to one private already, so no caller read it before it was hidden and no keyed request of it is kept", state.Name())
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
				if first := caller.Send(t, rig, call.row, state.each.added, key); first.Code >= http.StatusInternalServerError {
					t.Errorf("%s, while the caller reads the project: %d %s", state.Describe(caller, call, true), first.Code, strings.TrimSpace(first.Body.String()))
					continue
				}
				if first := caller.Send(t, rig, call.missing, state.each.added, missingKey); first.Code >= http.StatusInternalServerError {
					t.Errorf("%s, for an id no row holds: %d %s", state.Describe(caller, call, true), first.Code, strings.TrimSpace(first.Body.String()))
					continue
				}
				kept[index] = append(kept[index], unreadableStateKept{call: call, caller: caller, key: key, missingKey: missingKey})
			}
		}
	}
	return kept
}

func TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfAsks1(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	requireUnreadableStatesAnswerAsMissing(t, "asks")
}

func TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfAsks2(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	requireUnreadableStatesAnswerAsMissing(t, "asks")
}

func TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfAsks3(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	requireUnreadableStatesAnswerAsMissing(t, "asks")
}

func TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfComments1(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	requireUnreadableStatesAnswerAsMissing(t, "comments")
}

func TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfComments2(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	requireUnreadableStatesAnswerAsMissing(t, "comments")
}

func TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfComments3(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	requireUnreadableStatesAnswerAsMissing(t, "comments")
}

func TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfMessages(t *testing.T) {
	fillCapabilityMatrixAlone(t, "messages")
	t.Parallel()
	requireUnreadableStatesAnswerAsMissing(t, "messages")
}

func TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfRecords(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	requireUnreadableStatesAnswerAsMissing(t, "records")
}

// One test holds every state of a row, since a keyed request is repeated once the later states have
// changed the row, a comment that is deleted by then among them. The no-op states follow the last row.
func requireUnreadableStatesAnswerAsMissing(t *testing.T, family string) {
	t.Helper()
	matrix := registeredCapabilityMatrixFamily(t, family)
	lane := laneOf(t, matrix.unreadableTests)
	fill := capabilityMatrixFixture(t, family)
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := newUnreadableStateRig(t, fill, matrix, issuer)
	contract := testserver.NewTourContract(t)
	routes := map[string]core.ApiRouteForTest{}
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		routes[route.Method+" "+route.Pattern] = route
	}
	var built []unreadableStateBuilt
	var rows, public []string
	for _, state := range unreadableStateCases(t)[family] {
		each, err := buildUnreadableState(t, rig, routes, state)
		if err != nil {
			t.Errorf("%s: %v, so the test cannot build it", state.Name(), err)
			continue
		}
		if !slices.Contains(rows, each.row) {
			rows = append(rows, each.row)
		}
		if slices.Index(rows, each.row)%len(matrix.unreadableTests) != lane {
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
	naming := testserver.NewBrokerCaller(t)
	var setters []unreadableStateSetter
	if len(rows)%len(matrix.unreadableTests) == lane {
		setters = unreadableStateSetNoOps(t, contract, rig, routes, matrix, slices.Concat(callers, others, unreadableStateGatedCallers(t, rig, issuer)), naming)
	}
	hidden := slices.Clone(public)
	for _, setter := range setters {
		for _, project := range setter.state.public {
			if !slices.Contains(hidden, project) {
				hidden = append(hidden, project)
			}
		}
	}
	replay := newUnreadableStateRig(t, fill, matrix, issuer)
	kept := unreadableStateKeep(t, replay, built)
	unreadableStateHide(t, rig, hidden)
	apitest.AccessWrite(t, rig.Database, "take "+apitest.UnreadableRowRestricted+" off "+unreadableStateNoOpProject+"'s access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, unreadableStateNoOpProject, access.PrincipalPerson, apitest.UnreadableRowRestricted,
			model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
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
		t.Run(state.Name(), func(t *testing.T) {
			every := slices.Concat(callers, others)
			if len(state.projects) == 0 {
				every = slices.DeleteFunc(every, func(caller unreadableStateCaller) bool { return !caller.readsOnlyItsConversations })
			} else {
				every = slices.DeleteFunc(every, func(caller unreadableStateCaller) bool { return caller.readsProject == state.projects[0] })
				every = append(every, byProject[state.projects[0]]...)
			}
			unreadableStatePairs(t, rig, state, every)
			unreadableStateChecks(t, rig, contract, state, every)
			for _, request := range kept[index] {
				unreadableStateHolds(t, state.Describe(request.caller, request.call, true)+", repeated under the key it was kept under while the caller read the project, against an id no row holds repeated under its own kept key",
					state.row, state.missing,
					request.caller.Send(t, replay, request.call.row, state.each.added, request.key),
					request.caller.Send(t, replay, request.call.missing, state.each.added, request.missingKey))
			}
		})
	}
	for _, setter := range setters {
		t.Run(setter.state.Name()+" by "+setter.caller.name, func(t *testing.T) {
			unreadableStatePairs(t, rig, setter.state, []unreadableStateCaller{setter.caller})
			unreadableStateChecks(t, rig, contract, setter.state, []unreadableStateCaller{setter.caller})
		})
	}
}
