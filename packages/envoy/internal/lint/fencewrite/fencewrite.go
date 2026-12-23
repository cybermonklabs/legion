// Package fencewrite holds what the Legion fence's second check rests on: the fence's step runs in
// each transaction the shared pool opens for a daemon's write (store.WithFenceStep,
// legion.TransactionStep), a statement sent on the pool outside a transaction commits on its own
// and runs no step, and neither does a transaction begun on a context that is not the request's,
// so either could commit a deposed daemon's write after a raise returned.
//
// The rule reads the server program as package program summarises it, in each root pass whose
// closure holds package api, and api's route table (package routes). It walks, with keyedwrite's
// walk (keyedwrite.Guard), each write route a Legion daemon's credential reaches the fence's
// wrapper on (DaemonWrite): every route that is not a GET, but the raise of the fence
// (routeRow.RaisesFence), whose one write is the fence's own, and the routes an outer layer
// refuses a daemon's credential first (OuterRefusal). From each route's handler it follows what
// keyedwrite follows and the work a handler hands the server's background tracker too, which runs
// on for the same write; from the Replay a route's declaration names, which answers a repeat that
// passed the first check, a method or what a call that builds one runs, is handed and returns
// (replayRecovered(s, s.replayComment)), and the same of each call whose result that call is
// handed (replayUpload's in replayKeptOrRecovered(s, s.replayUpload(s.replayedUploadV2)), and so
// on down), and from the Reread, RefuseKey and KeyedFor it names, which answer a repeat whose key
// kept a post, a refusal the keyed layer decides itself and which keyed route a request takes;
// from each replay keyedReplays builds for the /api/v1 route files, whose declarations name none,
// each call of its body read as such a call, from each reread keyedRereads names for them, and
// from each function written into a field of keyedRoute anywhere in package api, or built by a
// call written there, once for all of their routes, whether or not a daemon's write reaches them
// (POST /api/v1/broadcasts, a deployment write, among them); and from each layer routeLayers puts
// inside fenceDaemonWrites, as innerLayers reads them.
// A variable or field holds the functions written into it, what a call stored in it returns (what
// the call hands a parameter its callee returns among it, and what a call through another such
// variable returns, read again until no stored set grows) and, for a field a declared
// function writes from its parameter, what each call of that function by name hands the
// parameter, through the callers' own parameters they hand on (in the rule's test data,
// newMentionSender to newMentionSenderOn).
//
// In every function it reaches it reports what keyedwrite reports (keyedwrite.Guard.Judge): a write
// statement, or one whose SQL it cannot read, on the shared pool or on another pool or connection,
// a CopyFrom or a SendBatch on one, a transaction another pool's own Begin, BeginTx or BeginFunc
// opens but a read-only one, and such a statement sent through an interface that may hold a pool on
// a path that hands it one. And it reports each transaction of the shared pool, its Begin or
// BeginTx or pgx's BeginFunc or BeginTxFunc handed it, begun on a context that is not the request's
// (contexts): the request's own (http.Request.Context), a context store.WithFenceStep gives a call
// of legion.TransactionStep written in place as its step, or the step store.FenceStepOf reads off a
// request's context, or one derived from such a context, the context a function of another module
// or of package context returns from its first context argument and one of the module from what its
// returns give; a nil context is taken as the request's, since pgx begins no transaction on one.
// Any other context, context.Background or TODO, a struct field no reached function fills from a
// request's, a package variable, holds none of the request's values, the fence's step among them. A
// context parameter is the request's until a reached call hands it one that is not, through a
// function value handed down too (retryRecord's write); and a parameter handed contexts made in
// several functions is judged by one made in a function Allowed does not name, where there is one.
// Stops and Allowed name, each with its reason, the functions it does not follow and those whose
// writes, and the contexts made in them, it leaves; it stops at keyedwrite.PoolStops too, the
// shared pool's own statement methods, which it judges at their calls.
//
// The rule is held to what it must see, so it cannot pass by seeing nothing: the functions of
// Reached are reached, a bare pool statement is seen, each stop of Stops is met, each function of
// Allowed reached and a function read off each of keyedReplays, keyedRereads and keyedRoute's
// fields (rootTables). An entry whose function is gone is reported at its package's clause; a
// route declaration whose method, pattern, handler, mounts, scopes, write class, fence mark,
// Replay, Reread, RefuseKey or KeyedFor the route reader cannot read, at that declaration or
// field; and a value of keyedRereads it cannot read, at that value.
//
// The write routes the Legion daemon's client calls are held to the walk outside the rule, by api's
// TestEachWriteOfTheDaemonsClientIsOnAWalkedRoute: the client is the source of another module,
// which no compile of this module takes as input, so that test reads it (package daemonclient)
// and holds the route each write call names to DaemonWrite, the choice of routes the walk makes.
//
// Its known limits, through none of which anyone has shown a write:
//
//   - A function a call returns that is handed straight to another call is no callee of that call
//     (in run(s.callback()) the walk reaches run but not what s.callback returns). Such a function
//     is followed only where the called function, or one it hands the parameter on to, stores it
//     in a field; in routeLayers, where a layer call's argument is such a call (innerLayers); and
//     in a call that builds what a keyed write runs beside its handler, in a route's declaration
//     (replays), in keyedReplays's body or written into a field of keyedRoute (built).
//   - A variable or a field holds a function written in place, a named one and one a call returns,
//     and a field also one a declared function's parameter fills, but a function copied from
//     another variable or field is lost: a call through, or a call handed, a variable that a field
//     or another variable fills is not followed (in f := m.release; run(f) the walk reaches run but
//     not what f holds); a field written from another field, or from a variable that is no
//     parameter of a declared function, holds nothing; a multi-value assignment (acquired, err :=
//     ...) fills nothing with functions; and a function returned through a variable is lost, but
//     a parameter of the function that returns it (of b := wrap(a), where wrap returns its
//     parameter, b holds what a holds).
//   - A field a declared function writes from its parameter holds only what the calls that name
//     that function hand it. A call through a function value hands it nothing. So does a call of
//     an interface method: it hands the interface method's parameters, which no body stores, not
//     the implementation's. A call stored in a variable or field that runs through, or is handed,
//     a field that only such a parameter fills stores nothing of it, since those fields are filled
//     after the stores are read.
//   - A function returned through a longer chain of returned calls and parameters than
//     program.Program.Returned follows.
//   - A function a parameter brings, returned through a second wrapper, is lost: for
//     outer(send) { return wrap(send) }, where wrap returns its parameter, b := outer(a) holds
//     nothing of a, since the call of wrap in outer is handed outer's parameter, which holds
//     nothing there.
//   - What a route's keyed write runs beside its handler is followed from the declaration of each
//     daemon route that names it (its Replay, Reread, RefuseKey and KeyedFor), from keyedReplays's
//     calls and keyedRereads's methods, and from what is written into keyedRoute's fields, once for
//     all of their routes. A field of keyedRoute written from another field, or from a variable
//     that is no parameter of a declared function, holds nothing: keyedWrites's copy of a row's
//     fields, which the declarations and the tables give, and keyedReplays's upload, which its
//     calls give. Any other such function is followed only where the walk reaches it otherwise.
//   - The project resolvers resolverOf gives, which withinSeenDocument and gateControllerRule
//     (through admitController) run inside the fence's check, are not reached from them: each
//     takes its resolver through a two-value assignment (resolve, _ := ... and resolve, addressed
//     := ...), which fills nothing with functions. They are read-only lookups of a project today;
//     a write added to a resolver is not walked.
//   - For a field, the context rule reads only the writers the walk reached, so an unreached
//     function that fills it from another context goes unseen.
//   - For a call whose callee has no body the summaries keep (another module's, package
//     context's, or any call through a function value, even one a variable or field resolves),
//     the context rule takes the result to come from the call's first context argument; a call of
//     an interface method, from what each implementation the closure holds returns, a test
//     double's (clocktest.Fake) included.
//   - A context the summary does not follow (an index, a type assertion, a dereference, a
//     function's result read through a variable it is returned in) counts as made from nothing,
//     and is refused; a struct literal, or its address, comes from its embedded context.
//   - The context of a request that WithContext or Clone made counts as the request's, since the
//     summary takes every http.Request.Context as the request's own: a transaction begun on
//     r.WithContext(context.Background()).Context() is not reported.
//   - A root that Allowed does not name, behind an allowed root the context rule finds first among
//     a field's writers, a call's bodies or a variable's assignments (a request context gives none
//     and never ends that search).
//   - A transaction or batch begun through an interface rather than store.Pool or pgx's BeginFunc
//     and BeginTxFunc.
//   - pgx's BeginFunc or BeginTxFunc handed a pool other than store.Pool, which neither check
//     refuses.
//   - SQL that neither keyedwrite.WriteStatement nor a call of keyedwrite.WritingSQLFunctions reads
//     as a write.
package fencewrite

import (
	"net/http"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

// Analyzer reports, in each root pass whose closure holds package api, every write a Legion
// daemon's write route reaches outside the transactions the fence's step runs in, and every census
// entry the rule no longer sees as it says.
var Analyzer = &analysis.Analyzer{
	Name:     "fencewrite",
	Doc:      "reports each bare pool write, CopyFrom, SendBatch, unreadable statement or non-read-only transaction on another pool, each such statement sent through an interface that may hold a pool, and each transaction of the shared pool begun on a context that is not the request's, that a write route a Legion daemon's credential reaches the fence's wrapper on runs in the non-test files of the program, so outside the transactions the fence's step runs in; and a stale entry of fencewrite's censuses",
	Requires: []*analysis.Analyzer{program.Analyzer},
	Run:      run,
}

// Function and Exception are keyedwrite's: a function of the module by its file and its name, and
// one the rule treats apart with its reason.
type (
	Function  = keyedwrite.Function
	Exception = keyedwrite.Exception
)

// Stops are the functions the rule does not follow from a daemon route's handler, Replay or inner
// layer, each with the reason what it runs is no write of the daemon's that the fence must check;
// beside them the rule stops at keyedwrite.PoolStops.
var Stops = []Exception{
	// Resolving the caller writes the credential's and the person's own bookkeeping (a personal
	// token's last use, a sign-in's person and session rows). A daemon's broker token is resolved
	// before the fence's first check reads it (decideBrokerToken, legionDaemonProject), and what
	// the resolution writes is the caller's, not the write's (the caller's own bookkeeping, such as
	// a spent proof of a broker token, is not the write's).
	{Function: Function{File: "internal/dispatch/api/server.go", Name: "server.optionalActor"}, Reason: "the caller's own bookkeeping, resolved before the fence's first check"},
	// A document's version at a cut, read in one batch that the store sends at a cut in a
	// read-only transaction of its own (store.Pool.SendBatch), which refuses every write.
	{Function: Function{File: "internal/dispatch/api/document_as_of.go", Name: "server.versionAtTheCut"}, Reason: "reads at a cut, in a read-only transaction"},
	// The delivery tables' attribution reads, whose SQL the Attributor builds once when it is made
	// (attributionCandidatesQuery, headAttributedQuery): each is a select.
	{Function: Function{File: "internal/dispatch/delivery/attribution.go", Name: "Attributor.resolveAttributionCandidates"}, Reason: "reads a pull request's attribution candidates with a select"},
	{Function: Function{File: "internal/dispatch/delivery/linked_pull_requests.go", Name: "Attributor.HeadAttributedTo"}, Reason: "reads whether a head is the issue's pull request's with a select"},
	// The blocks the replies a replay answers with name, read with one select whose tables the item
	// kind names (refs.ReplyBlocks builds it from kind.tables()).
	{Function: Function{File: "internal/dispatch/refs/reply_blocks.go", Name: "ReplyBlocks"}, Reason: "reads the blocks replies name with a select built from the item kind's tables"},
}

// Allowed are the functions whose bare writes of the store's pool a daemon route may make outside
// a transaction, or that make the context of a transaction from no request, each with the reason
// it is no change of the write's own that a raise must order (what can follow a raise is not the
// write's own change: the display trees of a text a committed write stored, sent outside a
// transaction).
var Allowed = []Exception{
	// The display trees of a text a committed write stored, written after that write's fenced
	// transaction committed (api's storeDisplayTrees), and the trees a read made for itself, which
	// the server's background work stores beside its answer (api's displayTreeReader.storeOf,
	// storeTreesDetached): the reading of a text, keyed by the text itself and inserted `on conflict
	// do nothing`, so a row never written costs a reader one markdown parse; a failure is only
	// logged, and no write is undone for it.
	{Function: Function{File: "internal/dispatch/texttrees/texttrees.go", Name: "Table.storeTrees"}, Reason: "the display trees of a text a committed write stored, after its fenced commit"},
	// This process's count of a document's queued conditional edits, written again as an edit leaves
	// the queue: the queue's own bookkeeping, never the daemon's change, and a failure is only
	// logged (keyedwrite.Allowed says the same for the key).
	{Function: Function{File: "internal/dispatch/docs/conditional_edit_queue.go", Name: "Service.releaseConditionalEdit"}, Reason: "the conditional-edit queue's own count, as an edit leaves it"},
	// The functions below make the context of a transaction from no request, each for work that is
	// no change of a daemon's write.
	//
	// A project's search term statistics, refreshed on the server's lifetime once for every check of
	// the project that asks at once (singleflight): the server's own statistics of what the project
	// holds, which a write's own change does not wait for.
	{Function: Function{File: "internal/dispatch/api/related_terms.go", Name: "server.ensureSearchTermStats"}, Reason: "the project's search term statistics, refreshed once for every check that asks"},
	// The close of a room whose issue closed, or whose document was deleted, after an append the
	// gate refused changed nothing: the room's own state (its last actor, its closed mark, its
	// removal), on a context of its own since the room must close whatever the request does.
	{Function: Function{File: "internal/dispatch/docs/service.go", Name: "Service.refuseClosedIssueAppend"}, Reason: "closes a closed issue's room after a refused append that changed nothing"},
	{Function: Function{File: "internal/dispatch/docs/service.go", Name: "Service.refuseDeletedDocumentAppend"}, Reason: "removes a deleted document's room after a refused append that changed nothing"},
	// A timer's settlement of a room: it stores the room's updates not yet stored, a browser's among
	// them (flushThrough), its own repairs of the room (storeRepair), and a version of what the room
	// holds. Each update of a daemon's write in the room was committed by that write's own
	// transaction under the fence's step, and a browser's update and the settlement's repairs are no
	// daemon's write, so it adds no change of a daemon's write that its fence check did not pass.
	{Function: Function{File: "internal/dispatch/docs/service.go", Name: "Service.settleRoom"}, Reason: "a timer's settlement: a daemon's updates it saves were committed by fenced writes of their own; the rest are no daemon's"},
	// The keyed layer's own record of a request's key, a layer inside the fence's check: claimed
	// before the handler, renewed while it runs, settled or released once it has answered. The
	// write's own change and the key's commit mark commit in the handler's fenced transaction; a
	// write refused there must still settle or release its key, or the key would stay leased.
	{Function: Function{File: "internal/dispatch/api/request_keys.go", Name: "server.claimRequestKey"}, Reason: "the keyed layer's claim of the request's key, before the handler's fenced transaction"},
	{Function: Function{File: "internal/dispatch/api/request_keys.go", Name: "server.renewRequestKey"}, Reason: "the keyed layer's renewal of the request's key's lease while the handler runs"},
	{Function: Function{File: "internal/dispatch/api/request_keys.go", Name: "server.settleRequestKey"}, Reason: "the keyed layer's stored answer of the request's key, after the handler answered"},
	{Function: Function{File: "internal/dispatch/api/request_keys.go", Name: "server.releaseRequestKey"}, Reason: "the keyed layer's release of the request's key, which a refused write must still make"},
}

// Reached are the functions behind the daemon's routes the walk must reach: the writes of an
// issue, an artifact, a message and a claim, and the going run's records of its posts and its
// searches.
var Reached = []Function{
	{File: "internal/dispatch/api/issue_patch_rank.go", Name: "server.writeIssue"},
	{File: "internal/dispatch/api/artifacts.go", Name: "server.storeArtifact"},
	{File: "internal/dispatch/api/messages.go", Name: "server.createStoredMessage"},
	{File: "internal/dispatch/api/issue_claim.go", Name: "server.claimWrite"},
	{File: "internal/dispatch/api/going.go", Name: "server.recordGoingPosts"},
	{File: "internal/dispatch/api/search_record.go", Name: "server.insertSearchRecord"},
}

// refusal is the message of each write the rule refuses: the function it is made in, and the
// write.
const refusal = "a route a Legion daemon's write reaches runs, in %s, %s, outside the transactions the fence's step runs in. " +
	"Make the write inside a transaction of the shared pool (s.begin, store.Pool.Begin) begun on the request's context or one derived from it, whose commit runs the fence's step, " +
	"or name its function in fencewrite.Allowed with the reason it is no change of the daemon's write"

// The function whose layers the walk reads (inner layers), and the fence's check among them.
var (
	routeLayers = program.Ref{Path: routes.APIPackage, Name: "server.routeLayers"}
	fenceCheck  = program.Ref{Path: routes.APIPackage, Name: "server.fenceDaemonWrites"}
)

// A rootTable is where package api holds functions a route runs beside its handler for routes
// whose declarations do not name them: the /api/v1 routes, whose routeDecl has no field for them,
// and the keyed route a KeyedFor picks. name is the table as a report names it, what says what it
// holds, and read reads those functions. The keyed layer runs them for every route it mounts them
// on, so the walk takes each once, for all of their routes, whether or not a daemon's write
// reaches them.
type rootTable struct {
	name, what string
	read       func(*program.Program, *routes.Table) []*program.Func
}

var rootTables = []rootTable{
	{name: "api.server.keyedReplays", what: "the keyed layer's replays of the routes whose declarations name none",
		read: callsOf(program.Ref{Path: routes.APIPackage, Name: "server.keyedReplays"})},
	{name: "api.keyedRereads", what: "the rereads of the /api/v1 routes, which routes() puts on their rows", read: methodsOf("keyedRereads")},
	{name: "api.keyedRoute", what: "the replay, refusal and reread the keyed layer runs for a route, in its fields", read: fieldsOf(routes.APIPackage + ".keyedRoute")},
}

// deploymentScope is the write class of a write that belongs to the deployment (api's
// scopeDeployment), which the project check refuses a credential that names one project.
const deploymentScope = "deployment"

// unreadFields are the fields of a route declaration the rule reads a daemon route's mounts,
// handler, outer refusal, raise and what its keyed write runs beside its handler from.
var unreadFields = []string{
	routes.FieldMethod, routes.FieldPattern, routes.FieldHandler, routes.FieldTestHook, routes.FieldVersions, routes.FieldOAuthScopes,
	routes.FieldOAuthAlternative, routes.FieldWriteClass, routes.FieldScope, routes.FieldRaisesFence,
	routes.FieldReplay, routes.FieldReread, routes.FieldRefuseKey, routes.FieldKeyedFor,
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
		found := t.read(p, result.Routes)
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
// whether it is the raise of the fence, its OAuth scopes, whether it names the controller rule
// (api's controllerRule, in routeRow.OAuthAlternative) and its write class (routeRow.Scope). The
// rule reads them off the route's declaration (routeOf); api's tests off the row the server mounts.
type Route struct {
	Method         string
	RaisesFence    bool
	OAuthScopes    []string
	ControllerRule bool
	WriteClass     string
}

// DaemonWrite is whether a Legion daemon's write reaches the fence's wrapper on route, so the walk
// takes it: a route that is not a GET, not the raise, and not one an outer layer refuses a daemon's
// credential first (OuterRefusal).
func DaemonWrite(route Route) bool {
	return route.Method != http.MethodGet && !route.RaisesFence && OuterRefusal(route) == ""
}

// Refusal is a layer outside the fence's wrapper that refuses a Legion daemon's write.
type Refusal string

const (
	// ScopeGate refuses a route whose OAuth scopes name any scope but legion-status, the one a
	// daemon's token holds, but a route that names the controller rule: the scope gate lets a
	// credential that proves its session past it, as a daemon's does, and the controller rule's own
	// gate (api's gateControllerRule) runs inside the wrapper.
	ScopeGate Refusal = "the scope gate"
	// ProjectCheck refuses a write that belongs to the deployment, since a daemon's token names its
	// one project.
	ProjectCheck Refusal = "the project check"
)

// OuterRefusal is the layer outside the fence's wrapper that refuses a Legion daemon's write to
// route first, in the order the server runs them, and "" where none does.
func OuterRefusal(route Route) Refusal {
	switch {
	case !route.ControllerRule && slices.ContainsFunc(route.OAuthScopes, func(scope string) bool { return scope != oauthwire.ScopeLegionStatus }):
		return ScopeGate
	case route.WriteClass == deploymentScope:
		return ProjectCheck
	}
	return ""
}

// routeOf is route as DaemonWrite reads it, off its declaration.
func routeOf(route routes.Route) Route {
	declaration := route.Declaration
	return Route{
		Method: route.Method, RaisesFence: declaration.RaisesFence, OAuthScopes: declaration.Scopes,
		ControllerRule: declaration.ControllerRule, WriteClass: declaration.Scope,
	}
}

// beside is each function the declaration names that its keyed write runs beside the route's
// handler: its Replay (replays); its Reread, which answers a repeat whose key kept a post; its
// RefuseKey, which answers a refusal the keyed layer decides itself; and its KeyedFor, which
// picks the keyed route of a request.
func beside(p *program.Program, api *program.Package, declaration *routes.Declaration) []*program.Func {
	found := replays(p, api, declaration)
	for _, name := range []string{declaration.Reread, declaration.RefuseKey, declaration.KeyedFor} {
		if fn := p.Method(name); fn != nil {
			found = append(found, fn)
		}
	}
	return found
}

// replays is each function the Replay declaration names runs: the method it names, or, for a call
// that builds one, what the call builds (built); for a function literal, the literal.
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

// callsOf reads a table that is a function, ref, by what each call of its body builds (built):
// the summary keeps no value of a map literal, so each call is taken as building one, one held in a
// variable first (keyedReplays's upload) among them. None where ref is gone.
func callsOf(ref program.Ref) func(*program.Program, *routes.Table) []*program.Func {
	return func(p *program.Program, _ *routes.Table) []*program.Func {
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

// methodsOf reads a table that is a variable of routes.MethodTables, name, by each method it names
// as the route reader reads it. None where name is gone.
func methodsOf(name string) func(*program.Program, *routes.Table) []*program.Func {
	return func(p *program.Program, table *routes.Table) []*program.Func {
		var found []*program.Func
		for _, method := range table.MethodsOf(name) {
			if fn := p.Method(method); fn != nil {
				found = append(found, fn)
			}
		}
		return found
	}
}

// fieldsOf reads a table that is a struct type, typ, by each function the program stores in its
// fields (program.Program.Fields) and what each call stored there builds (built), wherever in
// the closure it is written, even in a function no call reaches. None where nothing is stored.
func fieldsOf(typ string) func(*program.Program, *routes.Table) []*program.Func {
	return func(p *program.Program, _ *routes.Table) []*program.Func {
		found, calls := p.Fields(typ)
		for _, site := range calls {
			found = append(found, built(p, site)...)
		}
		return found
	}
}

// built is what a call that builds what a keyed write runs beside its handler (a Replay, a
// refusal) runs, is passed and is handed, and what it returns, and the same of each call it is
// handed the result of as an argument of a function type (program.Call's Returning), and so on
// down.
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

// innerLayers is each layer routeLayers wraps a route's handler in inside the fence's check. A
// layer is each call before the call of fenceDaemonWrites whose result is stored in the variable
// that call's result is stored in, taken by its constructor and the handler it returns; and each
// call whose result such a call is handed as an argument of a function type (program.Call's
// Returning), and so on down, taken by the handler it returns alone: its body can hand a layer the
// route's own handler, which the walk takes from the route table, where each route's refusals hold.
// The handler variable a stored layer is handed is not followed, nor is it where a layer hands it
// back (program.Program.ReturnedOwn): in the program the walk reads, it holds every handler
// routeLayers stores in it, the fence's check and the layers outside it among them; each layer
// inside is taken on its own. A layer runs for every route it wraps, so the walk judges it once
// for all of them. None where routeLayers or its call of fenceDaemonWrites is gone.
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

// before is whether a comes before b in one file.
func before(a, b program.Pos) bool {
	return a.Line < b.Line || a.Line == b.Line && a.Column < b.Column
}

// reportCensus reports each census entry the rule no longer sees as the entry says, in a root
// whose closure holds the entry's package.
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
