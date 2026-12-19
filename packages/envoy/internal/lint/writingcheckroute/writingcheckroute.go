// Package writingcheckroute holds the writing check on the path of every write that takes prose:
// a POST, PATCH or PUT route of api's table that writes prose reaches, somewhere in what its
// handler runs inside package api, a call of api's server.writingCheck, the check that reads a
// write's prose for the person who reads it (internal/dispatch/api/writing_check.go), so no route
// stores prose the check never read. A route whose dry run takes prose and stores none of it
// gives the reason in its prose policy (writingRoute.DryRun) and reaches the check nowhere, so a
// reason that has stopped being true is reported rather than left to describe the opposite of
// what its handler does.
//
// A route writes prose where its declaration's prose policy (routeDecl.Writing, routeRow.Writing)
// names a reader rule (writingRoute.Reader). Whether a request carries prose is the field
// registry's (proseRegistry, internal/dispatch/api/writing_check_fields.go), read at run time:
// TestEveryProseRouteNamesItsReaderRule (internal/dispatch/api/writing_check_reader_test.go)
// holds that a route names a reader rule or a dry-run reason exactly when a type its request may
// be carries a member the registry marks prose, so this rule reads the policy the route table
// declares, as the route reader reads it (package routes), and the two hold together every route
// whose request carries prose to the check.
//
// The rule reads the server program as package program summarises it, in each root pass (a main
// package, a test package) whose closure holds package api, and each route that api's non-test
// files declare in its table, with its test hooks in, at each version it is mounted at. The walk
// follows every call and every function a call is handed, through interfaces and variables as
// package program resolves them, and stops at the edge of package api, since writingCheck is
// unexported. It proves the check stands on the route's path, not that every branch reaches it:
// a handler that checks under a condition passes, and the route's own tests hold the branch.
//
// The rule is held to what it must see, so it cannot pass by seeing nothing: the check is
// declared, the table holds a POST, PATCH or PUT route, each route of Sees writes prose and
// reaches the check, each route of Asks writes prose and is one the decision-block rule exempts
// (decisionblock.Exempt), as the ask writes are, since the writing check reads an ask's own
// words, and each route of Plain is served and names no prose policy. A route declaration whose
// method, pattern, handler, test-hook mark, versions or prose policy the route reader cannot read
// is reported too.
package writingcheckroute

import (
	"maps"
	"net/http"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/decisionblock"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports, in each root pass whose closure holds package api, each POST, PATCH or PUT
// route whose prose policy names a reader rule and that reaches no api.server.writingCheck, each
// route whose policy gives a dry-run reason and that reaches it, and each entry of Sees, Asks and
// Plain the rule no longer sees as it says.
var Analyzer = newAnalyzer(Census{Sees: Sees, Asks: Asks, Plain: Plain, DecisionBlockExempt: exemptRoutes(decisionblock.Exempt)})

// Census is what the rule judges by: the module's own, or a test's.
type Census struct {
	Sees, Asks, Plain []string
	// DecisionBlockExempt is each route the decision-block rule exempts ("<method> <pattern>").
	DecisionBlockExempt []string
}

// newAnalyzer is the rule over census.
func newAnalyzer(census Census) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "writingcheckroute",
		Doc:      "reports a POST, PATCH or PUT route declared in a non-test file of package api whose prose policy (Writing) names a reader rule and that reaches no call of api.server.writingCheck, one whose policy gives a dry-run reason and reaches it, and a stale entry of writingcheckroute.Sees, Asks or Plain",
		Requires: []*analysis.Analyzer{program.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, census) },
	}
}

// Sees are writes the check exists for, named so the rule cannot pass by seeing nothing: a
// comment and a message at each version, and the comment-body PUT, which reaches the check
// through the helpers its handler calls.
var Sees = []string{
	"POST /api/v1/issues/{key}/comments",
	"POST /api/v2/issues/{key}/comments",
	"POST /api/v1/issues/{key}/messages",
	"POST /api/v2/issues/{key}/messages",
	"PUT /api/v2/comments/{id}/body",
}

// Asks are the five ask writes at /api/v1 that the decision-block rule leaves alone: an ask's
// question, its options, its answer and its resolution are a person's or a session's own words,
// which the writing check reads, so each writes prose, and the decision-block rule still exempts
// each.
var Asks = []string{
	"POST /api/v1/issues/{key}/asks",
	"POST /api/v1/artifacts/{id}/asks",
	"PATCH /api/v1/asks/{id}",
	"POST /api/v1/asks/{id}/answer",
	"POST /api/v1/asks/{id}/resolve",
}

// Plain are writes that carry no prose a person reads: a JSON handoff, a related-project link and
// a going request.
var Plain = []string{
	"POST /api/v1/issues/{key}/handoffs/{phase}",
	"POST /api/v1/projects/{key}/related",
	"POST /api/v1/going/requests",
}

// apiPackage is the package whose route table names the routes and whose functions the walk
// reads.
const apiPackage = routes.APIPackage

// writeMethods are the methods a write takes its body on.
var writeMethods = []string{http.MethodPost, http.MethodPatch, http.MethodPut}

// unreadFields are the fields of a route declaration the rule reads a route's key, its handler
// and its prose policy from.
var unreadFields = []string{routes.FieldMethod, routes.FieldPattern, routes.FieldHandler, routes.FieldTestHook, routes.FieldVersions, routes.FieldWriting}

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
	program.ReportUnread(pass, result.Routes, "whether the route writes prose or what serves it", unreadFields...)
	if len(p.Named(program.WritingCheck)) == 0 {
		program.Report(pass, program.Stale(nil, api), "%s, the check the rule reads a prose route by, is gone: point the rule at its replacement", program.WritingCheck)
		return nil
	}
	writes := map[string]routes.Route{}
	for _, route := range result.Routes.Routes() {
		if slices.Contains(writeMethods, route.Method) {
			writes[route.Name()] = route
		}
	}
	if len(writes) == 0 {
		program.Report(pass, program.Stale(nil, api), "the rule reads no POST, PATCH or PUT route off api's route table, so it would pass by seeing nothing")
		return nil
	}
	checked := reachingTheCheck(p)
	checks := func(route routes.Route) bool {
		handler := p.Handler(route.Declaration)
		return handler != nil && checked[handler]
	}
	for _, name := range slices.Sorted(maps.Keys(writes)) {
		route := writes[name]
		declaration := route.Declaration
		if declaration.Unknown(routes.FieldHandler) || declaration.Unknown(routes.FieldWriting) {
			continue
		}
		switch {
		case declaration.DryRun != "":
			if checks(route) {
				program.Report(pass, declaration.Site, "%s reaches %s, so the dry-run reason its Writing gives (%s) is false: delete the route's DryRun", name, program.WritingCheck, declaration.DryRun)
			}
		case declaration.Reader != "" && !checks(route):
			program.Report(pass, declaration.Site, "%s writes prose (its Writing names the reader rule %q) and never reaches %s, so it stores prose the check never read: "+
				"call s.writingCheck(r, actor, input) in the handler, as the comment, message and issue writes do, or give the reason its dry run is not read (writingRoute.DryRun)",
				name, declaration.Reader, program.WritingCheck)
		}
	}
	served := func(entry, list string) (routes.Route, bool) {
		route, ok := writes[entry]
		if !ok {
			program.Report(pass, program.Stale(nil, api), "the rule reads no POST, PATCH or PUT route %s (writingcheckroute.%s) off api's route table", entry, list)
		}
		return route, ok
	}
	for _, name := range census.Sees {
		route, ok := served(name, "Sees")
		switch {
		case !ok:
		case route.Declaration.Reader == "":
			program.Report(pass, route.Declaration.Site, "the rule reads no reader rule on %s (writingcheckroute.Sees), the write that stores prose", name)
		case !checks(route):
			program.Report(pass, route.Declaration.Site, "the rule does not reach %s from %s (writingcheckroute.Sees), which calls it", program.WritingCheck, name)
		}
	}
	for _, name := range census.Asks {
		route, ok := served(name, "Asks")
		switch {
		case !ok:
		case route.Declaration.Reader == "":
			program.Report(pass, route.Declaration.Site, "the rule reads no reader rule on %s (writingcheckroute.Asks), an ask write whose own words the check reads", name)
		case !slices.Contains(census.DecisionBlockExempt, name):
			program.Report(pass, route.Declaration.Site, "%s (writingcheckroute.Asks) is not in decisionblock.Exempt: the writing check reads an ask's own words and leaves the decision-block rule's exemption of the ask writes alone", name)
		}
	}
	for _, name := range census.Plain {
		route, ok := served(name, "Plain")
		if ok && (route.Declaration.Reader != "" || route.Declaration.DryRun != "") {
			program.Report(pass, route.Declaration.Site, "%s (writingcheckroute.Plain) names a prose policy, but it carries no prose a person reads", name)
		}
	}
	return nil
}

// exemptRoutes is the route of each exemption.
func exemptRoutes(exemptions []decisionblock.Exemption) []string {
	names := make([]string, 0, len(exemptions))
	for _, exemption := range exemptions {
		names = append(names, exemption.Route)
	}
	return names
}

// reachingTheCheck is each function of api that runs the check: one whose own body calls
// api.server.writingCheck, or that calls or hands a call a function of api that does, through
// interfaces and variables as package program resolves a call.
func reachingTheCheck(p *program.Program) map[*program.Func]bool {
	return p.Reaching(apiPackage, func(fn *program.Function) bool { return len(fn.WritingChecks) > 0 })
}
