// Package decisionblock holds the ask block's refusal: a body a person reads is refused when it
// holds an ask block, the rule written once, in the shared check itemblocks.Check and the one
// helper that words its answer, api's blockBoundError (internal/dispatch/api/server.go), so
// DECISION_BLOCK_IN_BODY is one refusal with one wording and a writer added later gets it.
//
// The rule reads the server program as package program summarises it, in each root pass (a main
// package, a test package) whose closure holds package api, and each route that api's non-test
// files declare in its table (package routes), with its test hooks in. A route is in scope
// when the server keys it (keyedMethod: a POST or a PATCH, and a PUT or a DELETE of a route the
// rules of /api/v2 bind) and a type its request may be (its request, or each arm of a state or
// kind union) carries a JSON member body of type string or *string, read through pointers and
// through embedded structs that name no member (program.Package.Bodies). A route in scope reaches,
// somewhere in what its handler runs inside package api, a call of blockBoundError over a call of
// itemblocks.Check, or its declaration states DecisionBlockExempt, the reason it is left. The walk
// follows every call and every function a call is handed, through interfaces and variables as
// package program resolves them, and stops at the edge of package api, since blockBoundError is
// unexported. It proves the check stands on the route's path, not that every branch reaches it: a
// handler that checks under a condition passes, and the route's own tests hold the branch.
//
// Each declaration that states DecisionBlockExempt serves a keyed route that still reaches no
// check, so an exemption that has stopped being true is reported rather than left to describe the
// opposite of what its handler does. The rule is held to what it must see, so it cannot pass by
// seeing nothing: the two functions of the check are declared, the table holds a keyed route, and
// each route of Sees, the writes the rule exists for, is a keyed route that takes a body and
// reaches the check. A route declaration whose method, pattern, handler, test-hook mark, versions,
// INFRA-979 mark, body, shape or decision-block exemption the route reader cannot read is
// reported too.
package decisionblock

import (
	"maps"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports, in each root pass whose closure holds package api, each keyed route that takes
// a body string and reaches no blockBoundError(itemblocks.Check(...)) and whose declaration states
// no DecisionBlockExempt, each such exemption the rule no longer sees as it says, and each entry of
// Sees the rule no longer sees as it says.
var Analyzer = newAnalyzer(Census{Sees: Sees})

// Census is what the rule judges by: the module's own (Sees), or a test's.
type Census struct {
	Sees []string
}

// newAnalyzer is the rule over census.
func newAnalyzer(census Census) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "decisionblock",
		Doc:      "reports a keyed route declared in a non-test file of package api whose request carries a JSON member body of type string that reaches no call of blockBoundError over a call of itemblocks.Check and whose declaration states no DecisionBlockExempt, a DecisionBlockExempt that is false or stated on a route the server does not key, and a stale entry of decisionblock.Sees",
		Requires: []*analysis.Analyzer{program.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, census) },
	}
}

// Sees are the three writes the issue exists for, at each version, named so the rule cannot pass
// by seeing nothing: a comment, a message and a broadcast. They hold the rule to its walk, never
// the rule itself, which is read from the table and the request types and holds every route they
// name as well as these.
var Sees = []string{
	"POST /api/v1/issues/{key}/comments",
	"POST /api/v1/issues/{key}/messages",
	"POST /api/v1/broadcasts",
	"POST /api/v2/issues/{key}/comments",
	"POST /api/v2/issues/{key}/messages",
	"POST /api/v2/broadcasts",
}

// apiPackage is the package whose route table names the keyed routes and whose functions the walk
// reads; itemblocksPackage declares the shared check.
const (
	apiPackage        = routes.APIPackage
	itemblocksPackage = "github.com/sjawhar/envoy/internal/dispatch/itemblocks"
)

// unionKinds are the body kinds whose request is each of the union's arms (apiRoute.Body.Arms).
var unionKinds = []string{"bodyStateUnion", "bodyKindUnion"}

// unreadFields are the fields of a route declaration the rule reads a route's key, its handler and
// its request from.
var unreadFields = []string{routes.FieldMethod, routes.FieldPattern, routes.FieldHandler, routes.FieldTestHook, routes.FieldVersions, routes.FieldOfINFRA979, routes.FieldNoRequestKey, routes.FieldBody, routes.FieldShape, routes.FieldDecisionBlockExempt}

func run(pass *analysis.Pass, census Census) error {
	result := pass.ResultOf[program.Analyzer].(*program.Result)
	if !result.Root || result.Routes == nil {
		return nil
	}
	p := result.Program()
	api := p.Package(apiPackage)
	if api == nil {
		return nil
	}
	program.ReportUnread(pass, result.Routes, "whether the route is keyed, what serves it or what it takes", unreadFields...)
	gone := false
	for _, check := range []struct{ name, path string }{{program.DecisionBlockCheck, itemblocksPackage}, {program.DecisionBlockRefusal, apiPackage}} {
		if len(p.Named(check.name)) > 0 {
			continue
		}
		gone = true
		pkg := p.Package(check.path)
		if pkg == nil {
			pkg = api
		}
		program.Report(pass, program.Stale(nil, pkg), "%s, the check the rule reads a body route by, is gone: point the rule at its replacement", check.name)
	}
	if gone {
		return nil
	}
	keyed := map[string]routes.Route{}
	keyedDeclarations := map[*routes.Declaration]bool{}
	for _, route := range result.Routes.Routes() {
		if route.Keyed() {
			keyed[route.Name()] = route
			keyedDeclarations[route.Declaration] = true
		}
	}
	if len(keyed) == 0 {
		program.Report(pass, program.Stale(nil, api), "the rule reads no keyed route off api's route table, so it would pass by seeing nothing")
		return nil
	}
	checked := reachingTheCheck(p)
	checks := func(route routes.Route) bool {
		handler := p.Handler(route.Declaration)
		return handler != nil && checked[handler]
	}
	bodies := api.Bodies
	for _, name := range slices.Sorted(maps.Keys(keyed)) {
		route := keyed[name]
		if route.Declaration.Unknown(routes.FieldHandler) {
			continue
		}
		reason := route.Declaration.DecisionBlockExempt
		switch {
		case reason != "":
			if checks(route) {
				program.Report(pass, route.Declaration.Site, "%s reaches %s(%s(...)), so its declaration's DecisionBlockExempt (%s) is false: delete the field", name, program.DecisionBlockRefusal, program.DecisionBlockCheck, reason)
			}
		case !carriesBody(route.Declaration, bodies), checks(route):
		default:
			program.Report(pass, route.Declaration.Site, "%s takes a body string a person reads and never reaches %s(%s(...)), so it stores an ask block unrefused: "+
				"call blockBoundError(itemblocks.Check(\"body\", <the body>)) in the handler, as the comment, message and broadcast writes do, or state DecisionBlockExempt on its declaration with the reason it is left alone",
				name, program.DecisionBlockRefusal, program.DecisionBlockCheck)
		}
	}
	reported := map[*routes.Declaration]bool{}
	for _, route := range result.Routes.Routes() {
		declaration := route.Declaration
		if declaration.DecisionBlockExempt == "" || keyedDeclarations[declaration] || reported[declaration] {
			continue
		}
		reported[declaration] = true
		program.Report(pass, declaration.Site, "%s states DecisionBlockExempt (%s), but the server keys no route its declaration serves: delete the field", route.Name(), declaration.DecisionBlockExempt)
	}
	for _, name := range census.Sees {
		route, served := keyed[name]
		switch {
		case !served:
			program.Report(pass, program.Stale(nil, api), "the rule reads no keyed route %s (decisionblock.Sees) off api's route table", name)
		case !carriesBody(route.Declaration, bodies):
			program.Report(pass, route.Declaration.Site, "the rule reads no body string on %s (decisionblock.Sees), the route that stores one", name)
		case !checks(route):
			program.Report(pass, route.Declaration.Site, "the rule does not reach %s(%s(...)) from %s (decisionblock.Sees), which calls it", program.DecisionBlockRefusal, program.DecisionBlockCheck, name)
		}
	}
	return nil
}

// carriesBody reports whether a type the declaration's request may be carries a body string: each
// arm of a state or kind union, and the request of any other body.
func carriesBody(declaration *routes.Declaration, bodies []string) bool {
	requests := []string{declaration.Request}
	if slices.Contains(unionKinds, declaration.BodyKind) {
		requests = requests[:0]
		for _, arm := range declaration.Arms {
			requests = append(requests, arm.Type)
		}
	}
	return slices.ContainsFunc(requests, func(request string) bool {
		_, found := slices.BinarySearch(bodies, request)
		return request != "" && found
	})
}

// reachingTheCheck is each function of api that runs the check: one whose own body calls
// blockBoundError over a call of itemblocks.Check, or that calls or hands a call a function of api
// that does, through interfaces and variables as package program resolves a call.
func reachingTheCheck(p *program.Program) map[*program.Func]bool {
	reaches := map[*program.Func]bool{}
	callers := map[*program.Func][]*program.Func{}
	var queue []*program.Func
	for _, fn := range p.Functions {
		if fn.Package.Path != apiPackage {
			continue
		}
		if len(fn.Function.DecisionChecks) > 0 {
			reaches[fn] = true
			queue = append(queue, fn)
		}
		for _, call := range fn.Calls {
			for callee := range call.Targets() {
				if callee.Package.Path == apiPackage {
					callers[callee] = append(callers[callee], fn)
				}
			}
		}
	}
	for len(queue) > 0 {
		fn := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, caller := range callers[fn] {
			if !reaches[caller] {
				reaches[caller] = true
				queue = append(queue, caller)
			}
		}
	}
	return reaches
}
