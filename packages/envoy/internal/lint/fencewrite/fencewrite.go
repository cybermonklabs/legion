// Package fencewrite holds the rule that each write a Legion daemon's write route reaches runs in a
// transaction of the shared pool begun on a context that carries the request's fence step (the
// request's context, one derived from it, or one store.WithFenceStep gives the request's step),
// since only there does the fence's check run before the commit. A function Allowed names may
// write outside such a transaction, each for a reason that its write is no change a raise must
// order, and the rule does not follow the functions Stops and keyedwrite.PoolStops name.
// Relevant database methods selected as values are unsupported throughout the analyzed server's
// included non-test module source, independent of route reachability and direct-effect exceptions.
package fencewrite

import (
	"net/http"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

// Analyzer runs the rule over the program that program.Analyzer reads.
var Analyzer = &analysis.Analyzer{
	Name:     "fencewrite",
	Doc:      "reports unsupported database method values in the analyzed server's included non-test Envoy-module source; each bare pool write, CopyFrom, SendBatch, unreadable statement or non-read-only transaction on another pool, each such statement sent through an interface that may hold a pool, and each transaction begun on the shared pool, or on an interface that may hold it, on a context that is not the request's, that a write route a Legion daemon's credential reaches the fence's wrapper on runs in the non-test files of the program, so outside the transactions the fence's step runs in; and a stale entry of fencewrite's censuses",
	Requires: []*analysis.Analyzer{program.Analyzer},
	Run:      run,
}

// Function and Exception are keyedwrite's: a function of the module by its file and its name, and
// one the rule treats apart with its reason.
type (
	Function  = keyedwrite.Function
	Exception = keyedwrite.Exception
)

// Stops are the functions the rule does not follow from any function it walks for a daemon's
// route, each with the reason what it runs is no write of the daemon's that the fence must check;
// beside them the rule stops at keyedwrite.PoolStops.
var Stops = []Exception{
	{Function: Function{File: "internal/dispatch/api/document_as_of.go", Name: "server.versionAtTheCut"}, Reason: "reads at a cut, in a read-only transaction"},
	{Function: Function{File: "internal/dispatch/delivery/attribution.go", Name: "Attributor.resolveAttributionCandidates"}, Reason: "reads a pull request's attribution candidates with a select"},
	{Function: Function{File: "internal/dispatch/delivery/linked_pull_requests.go", Name: "Attributor.HeadAttributedTo"}, Reason: "reads whether a head is the issue's pull request's with a select"},
	{Function: Function{File: "internal/dispatch/refs/reply_blocks.go", Name: "ReplyBlocks"}, Reason: "reads the blocks replies name with a select built from the item kind's tables"},
}

// Allowed are the functions whose own bare writes of the store's pool a daemon route may make
// outside a transaction, or that make, themselves or in a function literal they declare, the
// context of a transaction from no request. Each has the reason it is no change of the write's own
// that a raise must order.
var Allowed = []Exception{
	{Function: Function{File: "internal/dispatch/texttrees/texttrees.go", Name: "Table.storeTrees"}, Reason: "the display trees of a text a committed write stored, after its fenced commit"},
	{Function: Function{File: "internal/dispatch/docs/conditional_edit_queue.go", Name: "Service.releaseConditionalEdit"}, Reason: "the conditional-edit queue's own count, as an edit leaves it, committed or refused, on a context not derived from the request"},
	{Function: Function{File: "internal/dispatch/api/related_terms.go", Name: "server.ensureSearchTermStats"}, Reason: "the project's search term statistics, refreshed once for every check that asks"},
	{Function: Function{File: "internal/dispatch/docs/service.go", Name: "Service.closeRefusedAppend"}, Reason: "closes or removes a room whose updates the store will no longer take (its issue closed, its document deleted, its access lost), in a goroutine of its own on a context not derived from the request"},
	{Function: Function{File: "internal/dispatch/docs/service.go", Name: "Service.settleRoom"}, Reason: "a timer's settlement: a daemon's updates it saves were committed by fenced writes of their own; the rest are no daemon's"},
	{Function: Function{File: "internal/dispatch/docs/settlement.go", Name: "settlement.storeStampAlone"}, Reason: "the block ids a settlement the fence refused had already written into its room, which the room holds and serves, stored on a context not derived from the request after the room's own updates before them that the store did not hold yet; the settlement's version, asks and events stay refused"},
	{Function: Function{File: "internal/dispatch/api/request_keys.go", Name: "server.claimRequestKey"}, Reason: "the keyed layer's claim of the request's key, before the handler's fenced transaction"},
	{Function: Function{File: "internal/dispatch/api/request_keys.go", Name: "server.renewRequestKey"}, Reason: "the keyed layer's renewal of the request's key's lease while the handler runs"},
	{Function: Function{File: "internal/dispatch/api/request_keys.go", Name: "server.settleRequestKey"}, Reason: "the keyed layer's stored answer of the request's key, after the handler answered"},
	{Function: Function{File: "internal/dispatch/api/request_keys.go", Name: "server.releaseRequestKey"}, Reason: "the keyed layer's release of the request's key, which a refused write must still make"},
	{Function: Function{File: "internal/dispatch/duty/hold.go", Name: "TryHold"}, Reason: "takes the server-owned short-card scheduling slot in duty_holds, not a change of the daemon's request"},
	{Function: Function{File: "internal/dispatch/duty/hold.go", Name: "Hold.renew"}, Reason: "renews the server-owned duty_holds scheduling slot on a context that carries no request values"},
	{Function: Function{File: "internal/dispatch/duty/hold.go", Name: "Hold.Release"}, Reason: "releases the server-owned duty_holds scheduling slot after the card ends, including after a refused or cancelled request"},
}

// Reached are the functions behind the daemon's routes the walk must reach: the writes of an
// issue, an artifact, a message and a claim, the going run's records of its sources and its
// searches, and two of the late parts of the caller gate, which run inside the fence's check: one a
// kind's facts name and one gateCallerRuleLate calls.
var Reached = []Function{
	{File: "internal/dispatch/api/issue_patch_rank.go", Name: "server.writeIssue"},
	{File: "internal/dispatch/api/artifacts.go", Name: "server.storeArtifact"},
	{File: "internal/dispatch/api/messages.go", Name: "server.createStoredMessage"},
	{File: "internal/dispatch/api/issue_claim.go", Name: "server.claimWrite"},
	{File: "internal/dispatch/api/going.go", Name: "server.recordGoingSources"},
	{File: "internal/dispatch/api/search_record.go", Name: "server.insertSearchRecord"},
	{File: "internal/dispatch/api/route_callers_late.go", Name: "server.gatePathSession"},
	{File: "internal/dispatch/api/route_callers_late.go", Name: "server.gateUploadActor"},
}

const refusal = "a route a Legion daemon's write reaches runs, in %s, %s, outside the transactions the fence's step runs in. " +
	"Make the write inside a transaction of the shared pool (s.begin, store.Pool.Begin) begun on the request's context or one derived from it, whose commit runs the fence's step, " +
	"or name its function in fencewrite.Allowed with the reason it is no change of the daemon's write"

var (
	routeLayers = program.Ref{Path: routes.APIPackage, Name: "server.routeLayers"}
	fenceCheck  = program.Ref{Path: routes.APIPackage, Name: "server.fenceDaemonWrites"}
)

type rootTable struct {
	name, what string
	read       func(*program.Program) []*program.Func
}

var rootTables = []rootTable{
	{name: "api.server.keyedReplays", what: "the keyed layer's replays of the routes whose declarations name none",
		read: callsOf(program.Ref{Path: routes.APIPackage, Name: "server.keyedReplays"})},
	{name: "api.keyedRoute", what: "the replay, refusal and reread the keyed layer runs for a route, in its fields", read: fieldsOf(routes.APIPackage + ".keyedRoute")},
}

const (
	deploymentScope   = "deployment"
	legionStatusScope = "legion-status"
)

var unreadFields = []string{
	routes.FieldMethod, routes.FieldPattern, routes.FieldHandler, routes.FieldCaller, routes.FieldTestHook, routes.FieldVersions,
	routes.FieldWriteClass, routes.FieldScope,
	routes.FieldReplay, routes.FieldReread, routes.FieldRefuseKey, routes.FieldKeyedFor,
	routes.FieldAuthorizeRequestKey, routes.FieldAuthorizeStoredSuccess,
}

func run(pass *analysis.Pass) (any, error) {
	result := pass.ResultOf[program.Analyzer].(*program.Result)
	if !result.Root || result.Routes == nil {
		return nil, nil
	}
	p := result.Program()
	api := p.Package(routes.APIPackage)
	if api == nil {
		return nil, nil
	}
	for _, pkg := range p.Packages {
		seen := map[program.Selector]bool{}
		for _, selection := range pkg.DatabaseSelections {
			if seen[selection] {
				continue
			}
			seen[selection] = true
			program.Report(pass, pkg.Site(selection.At), "an unsupported database method value: %s; call the method directly so its SQL and context can be checked", selection.Name)
		}
	}
	program.ReportUnread(pass, result.Routes, "whether a Legion daemon's write reaches the route or what it runs", unreadFields...)
	g := keyedwrite.NewGuard(p, slices.Concat(Stops, keyedwrite.PoolStops), Allowed, true)
	replayed := map[*routes.Declaration]bool{}
	for _, route := range result.Routes.Routes() {
		declaration := route.Declaration
		if !DaemonWrite(routeOf(route)) || declaration.Unknown(routes.FieldHandler) {
			continue
		}
		handler := p.Handler(declaration)
		if handler == nil {
			program.Report(pass, declaration.Site, "the rule finds no handler %s for %s, a route a Legion daemon's write reaches", declaration.Handler, route.Name())
			continue
		}
		g.Walk(handler)
		if !replayed[declaration] {
			replayed[declaration] = true
			for _, fn := range beside(p, api, declaration) {
				g.Walk(fn)
			}
		}
	}
	for _, t := range rootTables {
		found := t.read(p)
		if len(found) == 0 {
			program.Report(pass, api.Site(api.Clause), "the rule reads nothing off %s, which builds %s, so it would walk none of them", t.name, t.what)
		}
		for _, fn := range found {
			g.Walk(fn)
		}
	}
	layers := innerLayers(p)
	if len(layers) == 0 {
		program.Report(pass, api.Site(api.Clause), "the rule reads no layer inside the fence's check off api.server.routeLayers: each `handler = X(...)` before the call of fenceDaemonWrites, which stores its result in the same variable")
	}
	for _, layer := range layers {
		g.Walk(layer)
	}
	reached := g.Judge(pass, refusal)
	newContexts(p, g, reached).report(pass)
	reportCensus(pass, p, g)
	return nil, nil
}

// Route is what of a mounted route decides whether the walk takes it (DaemonWrite): its method,
// what the facts of its caller rule's kind say (api's callerKind.facts), and its write class
// (routeRow.Scope). Of the facts it holds whether the kind is the raise of the fence
// (fenceRefuses), whether it admits a person signed in at a browser alone (refusesAllButABrowser),
// its OAuth scopes, and whether the controller rule stands beside them (alternative). The rule
// reads them off the route's declaration (routeOf); api's tests off the row the server mounts.
type Route struct {
	Method         string
	RaisesFence    bool
	Browser        bool
	OAuthScopes    []string
	ControllerRule bool
	WriteClass     string
}

// DaemonWrite is whether the walk takes route as a Legion daemon's write: a route that is not a
// GET, not the raise (the fence's own write, whose caller the wrapper checks but no epoch), and
// not one an outer layer refuses a daemon's credential first (OuterRefusal).
func DaemonWrite(route Route) bool {
	return route.Method != http.MethodGet && !route.RaisesFence && OuterRefusal(route) == ""
}

// Refusal is a layer outside the fence's wrapper that refuses a Legion daemon's write.
type Refusal string

const (
	// BrowserGate refuses a route that only a person signed in at a browser may call, which a
	// daemon's broker token never is (api's refusesAllButABrowser, in the scope part or the early
	// part of the caller gate, by the kind).
	BrowserGate Refusal = "the browser sign-in gate"
	// ScopeGate refuses a route whose OAuth scopes name any scope but legion-status, the one a
	// daemon's token holds, but a route that names the controller rule: the scope part of the caller
	// gate (api's gateCallerScopes) lets a credential that proves its session past it, as a daemon's
	// does, and the controller rule's own gate (api's gateControllerRule) runs inside the wrapper.
	ScopeGate Refusal = "the scope gate"
	// ProjectCheck refuses a write that belongs to the deployment, since a daemon's token names its
	// one project.
	ProjectCheck Refusal = "the project check"
)

// OuterRefusal names a layer outside the fence's wrapper that refuses every Legion daemon's write
// to route whatever the server's settings, and is "" where none does. The issue creates get "":
// their caller rule refuses a daemon only with DISPATCH_ISSUE_CREATE_SCOPE on.
func OuterRefusal(route Route) Refusal {
	switch {
	case route.Browser:
		return BrowserGate
	case !route.ControllerRule && slices.ContainsFunc(route.OAuthScopes, func(scope string) bool { return scope != legionStatusScope }):
		return ScopeGate
	case route.WriteClass == deploymentScope:
		return ProjectCheck
	}
	return ""
}

func routeOf(route routes.Route) Route {
	declaration := route.Declaration
	return Route{
		Method: route.Method, RaisesFence: declaration.RaisesFence, Browser: declaration.Browser, OAuthScopes: declaration.Scopes,
		ControllerRule: declaration.ControllerRule, WriteClass: declaration.Scope,
	}
}

func beside(p *program.Program, api *program.Package, declaration *routes.Declaration) []*program.Func {
	found := replays(p, api, declaration)
	for _, name := range []string{declaration.Reread, declaration.RefuseKey, declaration.KeyedFor, declaration.AuthorizeRequestKey, declaration.AuthorizeStoredSuccess} {
		if fn := p.Method(name); fn != nil {
			found = append(found, fn)
		}
	}
	return found
}

func replays(p *program.Program, api *program.Package, declaration *routes.Declaration) []*program.Func {
	if declaration.Replay != "" {
		if fn := p.Method(declaration.Replay); fn != nil {
			return []*program.Func{fn}
		}
		return nil
	}
	if declaration.ReplaySite.Line == 0 {
		return nil
	}
	var found []*program.Func
	for _, fn := range p.Functions {
		if fn.Package != api {
			continue
		}
		if fn.Function.Name == "" && api.Site(fn.Function.At) == declaration.ReplaySite {
			found = append(found, fn)
		}
		for _, site := range fn.Calls {
			if site.Site() == declaration.ReplaySite {
				found = append(found, built(p, site)...)
			}
		}
	}
	return found
}

func callsOf(ref program.Ref) func(*program.Program) []*program.Func {
	return func(p *program.Program) []*program.Func {
		fn := p.Func(ref.Path, ref.Name)
		if fn == nil {
			return nil
		}
		var found []*program.Func
		for _, site := range fn.Calls {
			found = append(found, built(p, site)...)
		}
		return found
	}
}

func fieldsOf(typ string) func(*program.Program) []*program.Func {
	return func(p *program.Program) []*program.Func {
		found, calls := p.Fields(typ)
		for _, site := range calls {
			found = append(found, built(p, site)...)
		}
		return found
	}
}

func built(p *program.Program, site *program.CallSite) []*program.Func {
	found := slices.Collect(site.Targets())
	found = append(found, site.Handed...)
	found = append(found, p.Returned(site)...)
	for _, argument := range site.Call.Returning {
		if argument.Call < len(site.Func.Calls) {
			found = append(found, built(p, site.Func.Calls[argument.Call])...)
		}
	}
	return found
}

func innerLayers(p *program.Program) []*program.Func {
	layers := p.Func(routeLayers.Path, routeLayers.Name)
	if layers == nil {
		return nil
	}
	fence := slices.IndexFunc(layers.Calls, func(site *program.CallSite) bool { return site.Callee == fenceCheck && len(site.Into) > 0 })
	if fence < 0 {
		return nil
	}
	check := layers.Calls[fence]
	var inner []*program.Func
	var handed func(site *program.CallSite)
	handed = func(site *program.CallSite) {
		for _, argument := range site.Call.Returning {
			if argument.Call < len(layers.Calls) {
				nested := layers.Calls[argument.Call]
				inner = append(inner, p.ReturnedOwn(nested)...)
				handed(nested)
			}
		}
	}
	for _, site := range layers.Calls {
		if !before(site.Call.At, check.Call.At) || !slices.ContainsFunc(site.Into, func(key string) bool { return slices.Contains(check.Into, key) }) {
			continue
		}
		inner = append(inner, slices.Collect(site.Runs())...)
		inner = append(inner, p.ReturnedOwn(site)...)
		handed(site)
	}
	return inner
}

func before(a, b program.Pos) bool {
	return a.Line < b.Line || a.Line == b.Line && a.Column < b.Column
}

func reportCensus(pass *analysis.Pass, p *program.Program, g *keyedwrite.Guard) {
	each := func(entries []Function, judge func(fn *program.Func, pkg *program.Package)) {
		for _, entry := range entries {
			fn, pkg := p.Declaration(entry.File, entry.Name)
			if pkg == nil {
				continue
			}
			if fn == nil {
				program.Report(pass, program.Stale(fn, pkg), "the rule finds no function %s.%s, which a census of fencewrite names: point the entry at the function that does what it says now", pkg.Name, entry.Name)
				continue
			}
			judge(fn, pkg)
		}
	}
	functions := func(entries []Exception) []Function {
		var listed []Function
		for _, entry := range entries {
			listed = append(listed, entry.Function)
		}
		return listed
	}
	each(functions(Stops), func(fn *program.Func, pkg *program.Package) {
		if !g.Stopped(fn) {
			program.Report(pass, program.Stale(fn, pkg), "fencewrite.Stops names %s, which no daemon route's walk meets: drop the entry", fn.Name)
		}
	})
	each(functions(Allowed), func(fn *program.Func, pkg *program.Package) {
		if !g.Reaches(fn) {
			program.Report(pass, program.Stale(fn, pkg), "fencewrite.Allowed names %s, which no daemon route's walk reaches: drop the entry", fn.Name)
		}
	})
	each(Reached, func(fn *program.Func, pkg *program.Package) {
		if !g.Reaches(fn) {
			program.Report(pass, program.Stale(fn, pkg), "the rule does not follow a daemon route's handler to %s (fencewrite.Reached), so it would pass by seeing nothing there", fn.Name)
		}
	})
	if api := p.Package(routes.APIPackage); g.PoolStatements() == 0 {
		program.Report(pass, api.Site(api.Clause), "the rule sees no bare pool statement behind the daemon's routes, which read through several, so it would pass by seeing nothing")
	}
}
