package decisionblock

import (
	"maps"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/program"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/routes"
)

var Analyzer = newAnalyzer(Census{Sees: Sees})

type Census struct {
	Sees []string
}

func newAnalyzer(census Census) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "decisionblock",
		Doc:      "reports a keyed route declared in a non-test file of package api whose request carries a JSON member body of type string that reaches no call of blockBoundError over a call of itemblocks.Check and whose declaration states no DecisionBlockExempt, a DecisionBlockExempt that is false or stated on a route the server does not key, and a stale entry of decisionblock.Sees",
		Requires: []*analysis.Analyzer{program.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, census) },
	}
}

var Sees = []string{
	"POST /api/v1/issues/{key}/comments",
	"POST /api/v1/issues/{key}/messages",
	"POST /api/v1/broadcasts",
	"POST /api/v2/issues/{key}/comments",
	"POST /api/v2/issues/{key}/messages",
	"POST /api/v2/broadcasts",
}

const (
	apiPackage        = routes.APIPackage
	itemblocksPackage = "github.com/sjawhar/envoy/internal/dispatch/itemblocks"
)

var unionKinds = []string{"bodyStateUnion", "bodyKindUnion"}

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
