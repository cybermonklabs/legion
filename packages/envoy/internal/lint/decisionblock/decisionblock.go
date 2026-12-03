// Package decisionblock holds R2 of the decision block's refusal (dispatch://INFRA-1201): a body
// a person reads is refused when it holds a decision block, the rule written once, in the shared
// check itemblocks.Check and the one helper that words its answer, api's blockBoundError
// (internal/dispatch/api/server.go), so DECISION_BLOCK_IN_BODY is one refusal with one wording
// and a writer added later gets it.
//
// The rule reads the server program as package program summarises it, in each root pass (a main
// package, a test package) whose closure holds package api, and each route of api's table (package
// routes) with its test hooks in. A route is in scope when the server keys it (keyedMethod: a POST
// or a PATCH, and a PUT or a DELETE of a route the rules of /api/v2 bind) and a type its request
// may be (its request, or each arm of a state or kind union) carries a JSON member body of type
// string or *string, read through pointers and through embedded structs that name no member
// (program.Package.Bodies). A route in scope reaches, somewhere in what its handler runs inside
// package api, a call of blockBoundError over a call of itemblocks.Check, or Exempt names it with
// the reason it is left. The walk follows every call and every function a call is handed, through
// interfaces and variables as package program resolves them, and stops at the edge of package api,
// since blockBoundError is unexported. It proves the check stands on the route's path, not that
// every branch reaches it: a handler that checks under a condition passes, and the route's own
// tests hold the branch.
//
// Each route Exempt names is a keyed route the server serves and still reaches no check, so an
// exemption that has stopped being true is reported rather than left to describe the opposite of
// what its handler does. The rule is held to what it must see, so it cannot pass by seeing
// nothing: the two functions of the check are declared, the table holds a keyed route, and each
// route of Sees, the writes the rule exists for, is a keyed route that takes a body and reaches
// the check. A route declaration whose method, pattern, handler, test-hook mark, versions,
// INFRA-979 mark, body or shape the route reader cannot read is reported too.
package decisionblock

import (
	"maps"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports, in each root pass whose closure holds package api, each keyed route that takes
// a body string and reaches no blockBoundError(itemblocks.Check(...)), and each entry of Exempt and
// Sees the rule no longer sees as it says.
var Analyzer = newAnalyzer(Census{Exempt: Exempt, Sees: Sees})

// Census is what the rule judges by: the module's own (Exempt, Sees), or a test's.
type Census struct {
	Exempt []Exemption
	Sees   []string
}

// newAnalyzer is the rule over census.
func newAnalyzer(census Census) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "decisionblock",
		Doc:      "reports a keyed route of package api whose request carries a JSON member body of type string that reaches no call of blockBoundError over a call of itemblocks.Check, outside decisionblock.Exempt, and a stale entry of decisionblock.Exempt or decisionblock.Sees",
		Requires: []*analysis.Analyzer{program.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, census) },
	}
}

// Exemption is a keyed route ("<method> <pattern>") whose request carries a person's prose that
// the rule leaves unrefused, with the reason it is left.
type Exemption struct {
	Route, Reason string
}

// askExemption is why Exempt leaves the ask creates unrefused: the decision recorded as "An ask's
// own question, its options and its answers are left alone" (dispatch://INFRA-1201/artifact/decisions-md).
const askExemption = "an ask's question and options are held by validateAskWording, and a decision block in an ask is left alone (dispatch://INFRA-1201/artifact/decisions-md)"

// askEditExemption is why Exempt leaves the ask edits unrefused.
const askEditExemption = "an edit's question and options are held by validateAskWording against the ask as it will be stored, and a decision block in an ask is left alone (dispatch://INFRA-1201/artifact/decisions-md)"

// reviewExemption is why Exempt leaves the review routes unrefused.
const reviewExemption = "while an approval request is open this route answers it, closing the ask with answerTransition, and the decisions document leaves an answer's text alone (dispatch://INFRA-1201/artifact/decisions-md); the same reason text reaches artifact_reviews unchecked through POST /api/v1/asks/{id}/answer (ask_transitions.go), so refusing one side would be inconsistent rather than protective. A decision block written there still draws a card nobody can answer on the approval chip, which this issue does not close"

// handoffExemption is why Exempt leaves both handoff writes unrefused.
const handoffExemption = "the body is one JSON object, held to contracts.DispatchHandoffBodyMax and stored exactly as sent (handoffs.go); every reader is given its fields as JSON and none of it as Markdown, so no decision card is ever drawn from it"

// Exempt names every keyed route whose request carries a person's prose that the rule leaves
// unrefused, with the reason. Everything that takes a body string is held to the check itself, so
// a writer added later is held to it without being named anywhere; a route whose prose rides in a
// member of its own is read by no walk, so this list is kept by hand there, and nothing derives
// it or fails when a later route joins it.
//
// The five ask writes are left alone by one decision (dispatch://INFRA-1201/artifact/decisions-md):
// the same card is drawn for a decision block written in an ask's question, an option's label, an
// answer's text or a resolution's reason, and none of those writes is refused, because an ask
// already reaches a person, so a block inside one is ugly rather than silent; because that wording
// is held by the ask's own check (validateAskWording, asks.go) and not by the body bound this rule
// sits beside; and because refusing a person's answer text would stop the one act the issue exists
// to protect. Each /api/v2 route of the same writes is left alone for its /api/v1 route's reason.
var Exempt = []Exemption{
	{"POST /api/v1/issues/{key}/handoffs/{phase}", handoffExemption},
	// Its /api/v2 route, the same write with the phase in the body
	// (route_api_v2_issues_{key}_handoffs+post.go), for the same reason.
	{"POST /api/v2/issues/{key}/handoffs", handoffExemption},
	{"POST /api/v1/issues/{key}/asks", askExemption},
	{"POST /api/v1/artifacts/{id}/asks", askExemption},
	{"PATCH /api/v1/asks/{id}", askEditExemption},
	{"POST /api/v1/asks/{id}/answer", "refusing a person's answer text would stop the one act this issue exists to protect; the text is held to contracts.DispatchEventBodyMax (ask_transitions.go)"},
	{"POST /api/v1/asks/{id}/resolve", "a resolution's reason is a person's or a session's own wording on an ask that already reached a person, left alone by the same decision (dispatch://INFRA-1201/artifact/decisions-md)"},
	{"POST /api/v1/artifacts/{id}/reviews", reviewExemption},
	// The review that names the version its caller read answers an open approval request as the
	// route above does, so it is left alone for the same reason.
	{"POST /api/v1/artifacts/{id}/versions/{number}/reviews", reviewExemption},
	{"POST /api/v2/issues/{key}/asks", askExemption},
	{"POST /api/v2/artifacts/{id}/asks", askExemption},
	{"PATCH /api/v2/asks/{id}", askEditExemption},
	{"PUT /api/v2/asks/{id}/state", "an answer's text and a resolution's reason are left alone, as POST /api/v1/asks/{id}/answer and /resolve leave them (dispatch://INFRA-1201/artifact/decisions-md)"},
	{"POST /api/v2/artifacts/{id}/reviews", reviewExemption},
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

// bodyCheck is the shared check of a body, and bodyRefusal the helper that words its answer, each
// named as package program names a function: its package's name, then its own.
const (
	bodyCheck   = "itemblocks.Check"
	bodyRefusal = "api.blockBoundError"
)

// unionKinds are the body kinds whose request is each of the union's arms (apiRoute.Body.Arms).
var unionKinds = []string{"bodyStateUnion", "bodyKindUnion"}

// unreadFields are the fields of a route declaration the rule reads a route's key, its handler and
// its request from.
var unreadFields = []string{routes.FieldMethod, routes.FieldPattern, routes.FieldHandler, routes.FieldTestHook, routes.FieldVersions, routes.FieldOfINFRA979, routes.FieldBody, routes.FieldShape}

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
	for _, unread := range result.Routes.Unreadable {
		program.Report(pass, unread.Site, "the route reader cannot read a declaration of package api (%s), so the rule cannot tell whether its route is keyed, what serves it or what it takes", unread.Why)
	}
	for index := range result.Routes.Declarations {
		for _, unread := range result.Routes.Declarations[index].Unread {
			if slices.Contains(unreadFields, unread.Field) {
				program.Report(pass, unread.Site, "the route reader cannot read the %s of a route of package api (%s), so the rule cannot tell whether the route is keyed, what serves it or what it takes", unread.Field, unread.Why)
			}
		}
	}
	gone := false
	for _, check := range []struct{ name, path string }{{bodyCheck, itemblocksPackage}, {bodyRefusal, apiPackage}} {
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
	for _, route := range result.Routes.Routes() {
		if route.Keyed() {
			keyed[route.Name()] = route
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
	exempt := map[string]string{}
	for _, exemption := range census.Exempt {
		exempt[exemption.Route] = exemption.Reason
	}
	for _, name := range slices.Sorted(maps.Keys(keyed)) {
		route := keyed[name]
		if route.Declaration.Unknown(routes.FieldHandler) {
			continue
		}
		reason, exempted := exempt[name]
		switch {
		case exempted:
			if checks(route) {
				program.Report(pass, route.Declaration.Site, "%s reaches %s(%s(...)), so its exemption in decisionblock.Exempt (%s) is false: delete the route's line", name, bodyRefusal, bodyCheck, reason)
			}
		case !carriesBody(route.Declaration, bodies), checks(route):
		default:
			program.Report(pass, route.Declaration.Site, "%s takes a body string a person reads and never reaches %s(%s(...)), so it stores a decision block unrefused: "+
				"call blockBoundError(itemblocks.Check(\"body\", <the body>)) in the handler, as the comment, message and broadcast writes do, or name the route in decisionblock.Exempt with the reason it is left alone",
				name, bodyRefusal, bodyCheck)
		}
	}
	for _, exemption := range census.Exempt {
		if _, served := keyed[exemption.Route]; !served {
			program.Report(pass, program.Stale(nil, api), "decisionblock.Exempt names %s, which the server does not serve as a keyed route: delete its line, or point it at the route that replaced it", exemption.Route)
		}
	}
	for _, name := range census.Sees {
		route, served := keyed[name]
		switch {
		case !served:
			program.Report(pass, program.Stale(nil, api), "the rule reads no keyed route %s (decisionblock.Sees) off api's route table", name)
		case !carriesBody(route.Declaration, bodies):
			program.Report(pass, route.Declaration.Site, "the rule reads no body string on %s (decisionblock.Sees), the route that stores one", name)
		case !checks(route):
			program.Report(pass, route.Declaration.Site, "the rule does not reach %s(%s(...)) from %s (decisionblock.Sees), which calls it", bodyRefusal, bodyCheck, name)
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
			for _, callees := range [][]*program.Func{call.Named, call.Stored, call.Passed} {
				for _, callee := range callees {
					if callee.Package.Path == apiPackage {
						callers[callee] = append(callers[callee], fn)
					}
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
