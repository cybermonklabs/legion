// Package specwriter holds R1 of the spec writer's check (dispatch://INFRA-4764): on a Legion-run
// issue, a version of the spec or the Verification document from a writer who is no person and no
// architect is refused on every route that writes one, by api's refuseSpecWriter
// (internal/dispatch/api/spec_writer.go).
//
// The rule reads the server program as package program summarises it, in each root pass (a main
// package, a test package) whose closure holds package api, and every route of api's table
// (package routes) with its test hooks in, every /api/v1 and /api/v2 mount of each declaration,
// of every method, since a route of any method may write a document. From each route's handler it
// follows every call and every function a call is handed, through interfaces and variables as
// package program resolves them, entering every function of api and every function of docs that is
// neither a method nor a function literal inside one: an upload writes its document's text through
// docs.WriteDocumentText, a plain function. A route whose path calls one of Sinks, the writes of
// the document service that make or change a version of a document, through docs.API or
// docs.Service, is reported unless its path also calls refuseSpecWriter, it declares the person
// scope (model.ScopePerson) as every request's, which no worker's credential holds, or Exempt
// names it with its reason. The walk reads each body whole, branches included: a handler that
// checks under a condition passes, and the route's behavior tests hold the branches.
//
// Each route Exempt names is one the server declares and whose path still calls no check, so an
// exemption that has stopped being true is reported rather than left to describe the opposite of
// what its handler does. The rule is held to what it must see, so it cannot pass by seeing
// nothing: refuseSpecWriter is declared, the table holds a route, and each sink is a method
// docs.Service still has and some route reaches. A route declaration whose method, pattern,
// handler, scopes, test-hook mark or versions the route reader cannot read is reported too.
package specwriter

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports, in each root pass whose closure holds package api, each route whose path
// writes a document and checks no writer, and each entry of Sinks and Exempt the rule no longer
// sees as it says.
var Analyzer = newAnalyzer(Census{Sinks: Sinks, Exempt: Exempt})

// Census is what the rule judges by: the module's own (Sinks, Exempt), or a test's.
type Census struct {
	Sinks  []string
	Exempt []Exemption
}

// newAnalyzer is the rule over census.
func newAnalyzer(census Census) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "specwriter",
		Doc:      "reports a route of package api whose path calls a document write of specwriter.Sinks and neither calls refuseSpecWriter nor declares the person scope, outside specwriter.Exempt, and a stale entry of specwriter.Sinks or specwriter.Exempt",
		Requires: []*analysis.Analyzer{program.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, census) },
	}
}

// Exemption is a route ("<method> <pattern>") that reaches a document write and is left
// unchecked, with the reason it is left.
type Exemption struct {
	Route, Reason string
}

// Sinks are the writes of the document service that make or change a version of a document, by
// method name: the nine the spec's Design names, with KeepAskBlockInStep, the answer, resolve and
// decline routes' write of an ask's state into the ask's block, among them; and the accept and
// the reject of a suggestion, which change a document's text too (plan, "Where the plan departs
// from the spec's words"). A call names one through the interface the handlers hold (docs.API) or
// through the service itself (docs.Service), and either is a call of the sink.
var Sinks = []string{
	"AcceptSuggestion", "ApplyOps", "KeepAskBlockInStep", "NamedVersion", "RebuildDocument",
	"RejectSuggestion", "ReplaceText", "SeedText", "SetAskBlockText", "SnapshotVersion",
	"WriteIssueAskStates",
}

// anchoredWriteExemption is why Exempt leaves the four anchored comment and ask routes unchecked
// (dispatch://INFRA-4764/spec, Design, "The two writes R1 leaves as they are").
const anchoredWriteExemption = "an anchored comment, ask or suggestion writes a version (MarkQuote and SnapshotVersion, anchors.go) " +
	"that adds only its writer's mark around words others wrote, and a comment or a suggestion is how a worker " +
	"proposes a change to the architect; dispatch suggest posts on the two comment routes " +
	"(packages/envoy-client/src/dispatch-commands/conversation.ts)"

// Exempt names every route that reaches a document write and is left unchecked, with the reason,
// each /api/v1 route beside its /api/v2 successor, which runs the same handler work. No test hook
// reaches a document write today: a hook that does goes in with the reason "a test hook, mounted
// only with TestHooksEnabled".
var Exempt = []Exemption{
	{"POST /api/v1/issues/{key}/comments", anchoredWriteExemption},
	{"POST /api/v1/artifacts/{id}/comments", anchoredWriteExemption},
	{"POST /api/v1/issues/{key}/asks", anchoredWriteExemption},
	{"POST /api/v1/artifacts/{id}/asks", anchoredWriteExemption},
	{"POST /api/v2/issues/{key}/comments", anchoredWriteExemption},
	{"POST /api/v2/artifacts/{id}/comments", anchoredWriteExemption},
	{"POST /api/v2/issues/{key}/asks", anchoredWriteExemption},
	{"POST /api/v2/artifacts/{id}/asks", anchoredWriteExemption},
}

// apiPackage is the package whose route table names the routes and whose every function the walk
// enters; docsPackage is the document service's, whose plain functions it enters too.
const (
	apiPackage  = routes.APIPackage
	docsPackage = "github.com/sjawhar/envoy/internal/dispatch/docs"
)

// writerCheck is the check of a spec's writer, named as package program names a function: its
// package's name, then its own.
const writerCheck = "api.refuseSpecWriter"

// sinkTypes are the two types a sink is called through, as package program names a method.
var sinkTypes = []string{"docs.API.", "docs.Service."}

// unreadFields are the fields of a route declaration the rule reads a route's mounts, its handler
// and its scopes from.
var unreadFields = []string{routes.FieldMethod, routes.FieldPattern, routes.FieldHandler, routes.FieldOAuthScopes, routes.FieldTestHook, routes.FieldVersions}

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
		program.Report(pass, unread.Site, "the route reader cannot read a declaration of package api (%s), so the rule cannot tell what its route serves or what scope it needs", unread.Why)
	}
	for index := range result.Routes.Declarations {
		for _, unread := range result.Routes.Declarations[index].Unread {
			if slices.Contains(unreadFields, unread.Field) {
				program.Report(pass, unread.Site, "the route reader cannot read the %s of a route of package api (%s), so the rule cannot tell what the route serves or what scope it needs", unread.Field, unread.Why)
			}
		}
	}
	if len(p.Named(writerCheck)) == 0 {
		program.Report(pass, program.Stale(nil, api), "%s, the check every route that writes a checked document calls, is not declared: write it (spec_writer.go), or point the rule at its replacement", writerCheck)
	}
	mounted := result.Routes.Routes()
	if len(mounted) == 0 {
		program.Report(pass, program.Stale(nil, api), "the rule reads no route off api's route table, so it would pass by seeing nothing")
		return nil
	}
	w := &walk{sinks: census.Sinks, steps: map[*program.Func]*step{}}
	var handlers []*program.Func
	for _, route := range mounted {
		if route.Declaration.Unknown(routes.FieldHandler) {
			continue
		}
		if handler := p.Handler(route.Declaration); handler != nil {
			handlers = append(handlers, handler)
		}
	}
	byHandler := w.reachOf(p, handlers)
	served := map[string]*routes.Declaration{}
	reaches := map[string]*reach{}
	for _, route := range mounted {
		name, declaration := route.Name(), route.Declaration
		if other, twice := served[name]; twice && other != declaration {
			program.Report(pass, declaration.Site, "%s is mounted by a second declaration, beside the one at %s: the rule reads one route for each method and pattern", name, other.Site)
		}
		served[name] = declaration
		if declaration.Unknown(routes.FieldHandler) {
			continue
		}
		handler := p.Handler(declaration)
		if handler == nil {
			program.Report(pass, declaration.Site, "the rule cannot read the handler %s of %s off its declaration", declaration.Handler, name)
			reaches[name] = &reach{sinks: map[string][]string{}}
			continue
		}
		reaches[name] = byHandler[handler]
	}
	if docs := p.Package(docsPackage); docs != nil {
		every := slices.Collect(maps.Values(reaches))
		for _, sink := range census.Sinks {
			declared := p.Named("docs.Service." + sink)
			switch {
			case len(declared) == 0:
				program.Report(pass, program.Stale(nil, docs), "docs.Service.%s, a document write the rule looks for, is gone: point specwriter.Sinks at its replacement", sink)
			case !slices.ContainsFunc(every, func(r *reach) bool { return len(r.sinks[sink]) > 0 }):
				program.Report(pass, program.Stale(declared[0], docs), "no declared route reaches %s (specwriter.Sinks), so the rule sees none of its calls", sink)
			}
		}
	}
	exempt := map[string]string{}
	for _, exemption := range census.Exempt {
		exempt[exemption.Route] = exemption.Reason
	}
	for _, name := range slices.Sorted(maps.Keys(reaches)) {
		r, declaration := reaches[name], served[name]
		if len(r.sinks) == 0 || r.checks || slices.Contains(declaration.Scopes, model.ScopePerson) {
			continue
		}
		if _, exempted := exempt[name]; exempted {
			continue
		}
		program.Report(pass, declaration.Site, "%s reaches %s and never checks its writer: "+
			"call refuseSpecWriter on the route's path before its first document call (spec_writer.go), declare model.ScopePerson for the route (its declaration's OAuthScopes, or a routeRow's OAuthScopes), or name it in specwriter.Exempt with the reason it is left",
			name, r.describe())
	}
	for _, exemption := range census.Exempt {
		declaration, isServed := served[exemption.Route]
		switch {
		case !isServed:
			program.Report(pass, program.Stale(nil, api), "specwriter.Exempt names %s, which the server declares no route at: delete its line, or point it at the route that replaced it", exemption.Route)
		case reaches[exemption.Route] != nil && reaches[exemption.Route].checks:
			program.Report(pass, declaration.Site, "%s: its path calls %s now, so its exemption in specwriter.Exempt (%s) is no longer true: delete the route's line", exemption.Route, writerCheck, exemption.Reason)
		}
	}
	return nil
}

// reach is what one route's path runs: each sink it reaches, by method name, with every call on
// the path that reaches it ("<file>:<line>", sorted), and whether it calls the check.
type reach struct {
	sinks  map[string][]string
	checks bool
}

// describe names each sink r reaches, in order, with the calls that reach it.
func (r *reach) describe() string {
	var named []string
	for _, sink := range slices.Sorted(maps.Keys(r.sinks)) {
		named = append(named, sink+" ("+strings.Join(r.sinks[sink], ", ")+")")
	}
	return strings.Join(named, ", ")
}

// walk reads routes' paths for the calls of sinks, caching each function's step, since routes
// share much of their path.
type walk struct {
	sinks []string
	steps map[*program.Func]*step
}

// step is what one function's own body does: the sinks it calls and where, whether it calls the
// check, and each function the walk enters from it.
type step struct {
	sinks  map[string][]string
	checks bool
	next   []*program.Func
}

// enters reports whether the walk reads fn: any function of api, or a function of docs that is
// neither a method nor a function literal inside one.
func enters(fn *program.Func) bool {
	switch fn.Package.Path {
	case apiPackage:
		return true
	case docsPackage:
		declared := fn.Declared()
		return declared == nil || declared.Function.Receiver == ""
	}
	return false
}

// reachOf is what running each of handlers runs: each sink called by a function the walk enters
// from the handler, the handler itself among them, and whether one of them calls the check. It is
// read backwards once for the program, from each function that calls a sink or the check to each
// handler that reaches it, as decisionblock reads which functions reach its check.
func (w *walk) reachOf(p *program.Program, handlers []*program.Func) map[*program.Func]*reach {
	reaches := map[*program.Func]*reach{}
	for _, handler := range handlers {
		reaches[handler] = &reach{sinks: map[string][]string{}}
	}
	// callers is each function the walk enters from another, with every function it is entered
	// from.
	callers := map[*program.Func][]*program.Func{}
	for _, fn := range p.Functions {
		if !enters(fn) {
			continue
		}
		for _, next := range w.step(fn).next {
			callers[next] = append(callers[next], fn)
		}
	}
	for _, fn := range p.Functions {
		if !enters(fn) {
			continue
		}
		s := w.step(fn)
		if len(s.sinks) == 0 && !s.checks {
			continue
		}
		seen := map[*program.Func]bool{fn: true}
		for queue := []*program.Func{fn}; len(queue) > 0; {
			at := queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			if r, isHandler := reaches[at]; isHandler {
				r.checks = r.checks || s.checks
				for sink, calls := range s.sinks {
					r.sinks[sink] = append(r.sinks[sink], calls...)
				}
			}
			for _, caller := range callers[at] {
				if !seen[caller] {
					seen[caller] = true
					queue = append(queue, caller)
				}
			}
		}
	}
	for _, r := range reaches {
		for sink, calls := range r.sinks {
			slices.Sort(calls)
			r.sinks[sink] = slices.Compact(calls)
		}
	}
	return reaches
}

// step reads fn's own body once.
func (w *walk) step(fn *program.Func) *step {
	if s, read := w.steps[fn]; read {
		return s
	}
	s := &step{sinks: map[string][]string{}, checks: len(fn.Function.SpecChecks) > 0}
	w.steps[fn] = s
	for _, call := range fn.Calls {
		if sink, isSink := w.sinkOf(call.Name); isSink {
			site := call.Site()
			s.sinks[sink] = append(s.sinks[sink], fmt.Sprintf("%s:%d", site.Path, site.Line))
		}
		for _, callees := range [][]*program.Func{call.Named, call.Stored, call.Passed} {
			for _, callee := range callees {
				if enters(callee) && !slices.Contains(s.next, callee) {
					s.next = append(s.next, callee)
				}
			}
		}
	}
	return s
}

// sinkOf is the sink a call of name calls ("docs.API.ApplyOps"), and whether it is one of the
// walk's sinks.
func (w *walk) sinkOf(name string) (string, bool) {
	for _, through := range sinkTypes {
		if method, called := strings.CutPrefix(name, through); called && slices.Contains(w.sinks, method) {
			return method, true
		}
	}
	return "", false
}
