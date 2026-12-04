//go:build !race

// The test's owner-operation edges are static: they read the module's source through the
// copy-lock guard's call graph (copyLockGraph), whose files carry this tag, so this file carries it
// too, and the race detector would add nothing to a read of the source.

package api

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// storePackagePath and asOfPackagePath are the packages of the owner operations' helpers
// (store.AsOwner, store.AsOwnerIn, store.QueueAsOwner, store.OwnerRule) and of asof.Bind.
const (
	storePackagePath = "github.com/sjawhar/envoy/internal/dispatch/store"
	asOfPackagePath  = "github.com/sjawhar/envoy/internal/dispatch/asof"
)

// TestEveryRouteDeclaresWhoMayCallIt holds every mount of the API to its declaration, each read
// from the code: every row of the route table, with the test hooks off ((&server{}).routes()) and
// on, at each version it mounts at, and every socket of socketMounts.
//
// The subtest callers prints each declaration's method, whole pattern, caller rule and owner
// rules, and the counts of each version. It checks the declarations against what register mounts
// on a recordingMux, by method and whole pattern, with the test hooks off and on and a document
// service that serves HTTP, so that GET /ws/doc/{room} is mounted too. It fails for a mount no
// declaration names, for a declaration nothing mounts, and for a declaration that states no caller
// rule (callerUndeclared).
//
// The subtest owner operations walks, for each declaration, what its handler runs, and on a keyed
// route what the keyed layer runs of it under its rules - its replay, reread and refuse
// (keyedRouteFunctionsInSource) - through the copy-lock guard's call graph (ownerEdgeWalk), to
// each owner operation it reaches: each call of store.AsOwner, store.AsOwnerIn and
// store.QueueAsOwner, with the rule the call names, and each statement that calls a lookup of
// store.OwnerLookups, dispatch_<name>(...), whose rule is the lookup's name. A row of as_of kind
// asOfAnswers reaches the as-of shadows besides, which asof.Bind puts in front of each statement it
// sends under the request's cut. It fails for an operation reached whose rule the declaration does
// not name, or whose rule the walk cannot read, and for a rule the declaration names that nothing
// reached runs. Each declaration is walked on its own, so two routes whose handlers share one
// helper are told apart: a rule taken off one of them fails that route alone. It prints each call
// of the three helpers in the module with the routes that reach it, and its counts.
func TestEveryRouteDeclaresWhoMayCallIt(t *testing.T) {
	t.Parallel()
	mounts := routeCallerMounts(t)
	t.Run("callers", func(t *testing.T) {
		for _, mount := range mounts {
			t.Logf("%s %s (%s): caller %s, owner rules %v", mount.method, mount.pattern, mount.where(),
				mount.caller.Kind, mount.ownerRules)
		}
		// register refuses a table that holds a declaration with no rule (callerRuleRefusals), by a
		// panic, so such a declaration is named here, before register is called.
		var undeclared []string
		for _, mount := range mounts {
			if mount.caller.Kind == callerUndeclared {
				undeclared = append(undeclared, mount.name()+" ("+mount.where()+")")
			}
		}
		if len(undeclared) > 0 {
			t.Fatalf("%d of the %d declarations state no caller rule (callerUndeclared):\n\t%s\n"+
				"State the rule of each in its declaration's Caller (routeDecl.Caller, routeRow.Caller, socketMounts).",
				len(undeclared), len(mounts), strings.Join(undeclared, "\n\t"))
		}
		for _, hooks := range []bool{false, true} {
			mux := newRecordingMux()
			register(mux, t.Context(), Deps{TestHooksEnabled: hooks, Docs: sweepDocumentSocket{}})
			declared := map[string]bool{}
			for _, mount := range mounts {
				if hooks || !mount.hookOnly {
					declared[mount.name()] = true
				}
			}
			mounted := map[string]bool{}
			for _, name := range mux.mounted() {
				mounted[name] = true
				if !declared[name] {
					t.Errorf("with the test hooks %s, register mounts %s, which no declaration names: it is no row of the "+
						"route table and no socket of socketMounts", callerSetting(hooks), name)
				}
			}
			for _, name := range slices.Sorted(maps.Keys(declared)) {
				if !mounted[name] {
					t.Errorf("with the test hooks %s, %s is declared and register mounts nothing at it", callerSetting(hooks), name)
				}
			}
			t.Logf("with the test hooks %s: %s; %d sockets declared, %d mounts register makes",
				callerSetting(hooks), routeCallerCounts(mounts, hooks), len(socketMounts), len(mounted))
		}
	})
	t.Run("owner operations", func(t *testing.T) {
		graph := copyLockGraph(t)
		for _, name := range slices.Sorted(maps.Keys(ownerEdgeStops)) {
			if graph.named[name] == nil {
				t.Errorf("%s, which ownerEdgeStops lists as a function the walk does not follow, is gone: point the list at its replacement", name)
			}
		}
		walk := newOwnerEdgeWalk(graph)
		handlers := routeTableHandlers(t, graph, func(string) bool { return true })
		maps.Copy(handlers, socketHandlersInSource(t, graph))
		keyed := keyedRouteFunctionsInSource(t, graph)
		walked, reaching, edges, keyedWalked := 0, 0, 0, 0
		routesAt := map[string][]string{}
		for _, mount := range mounts {
			if mount.socket && declaredSocket(mount.pattern).Handler == nil {
				// The document socket is served by the document service (Deps.Docs), no handler of
				// the server's: nothing of a route's handler runs behind it, so its declaration names
				// no owner rule, and its chain sets none (docSocketHandler).
				if len(mount.ownerRules) > 0 {
					t.Errorf("%s names the owner rules %v, and no handler of the server serves it", mount.name(), mount.ownerRules)
				}
				continue
			}
			bodies := handlers[mount.name()]
			if len(bodies) == 0 {
				t.Errorf("%s: the walk resolves no handler for it, so it cannot read the owner operations it makes", mount.name())
				continue
			}
			walked++
			if functions := keyed[mount.name()]; len(functions) > 0 {
				keyedWalked++
				bodies = append(slices.Clone(bodies), functions...)
			}
			reached := walk.reach(bodies)
			if mount.answersAsOf {
				reached = append(reached, asOfShadowsEdge)
			}
			if len(reached) > 0 {
				reaching++
			}
			edges += len(reached)
			for _, edge := range reached {
				routesAt[edge.site()] = append(routesAt[edge.site()], mount.name())
			}
			if problems := ownerEdgeProblems(mount, reached); len(problems) > 0 {
				t.Errorf("%s (%s), whose owner rules are %v:\n\t%s", mount.name(), mount.where(), mount.ownerRules,
					strings.Join(problems, "\n\t"))
			}
		}
		sites := walk.helperSites()
		var unreached []string
		for _, site := range sites {
			if routes := routesAt[site]; len(routes) > 0 {
				t.Logf("%s is reached by %d routes: %s", site, len(routes), strings.Join(routes, ", "))
			} else {
				unreached = append(unreached, site)
			}
		}
		for _, site := range slices.Sorted(maps.Keys(routesAt)) {
			if !slices.Contains(sites, site) {
				t.Logf("%s is reached by %d routes: %s", site, len(routesAt[site]), strings.Join(routesAt[site], ", "))
			}
		}
		t.Logf("no route's handler, replay, reread or refuse reaches %d of the module's calls of the three helpers (a layer's, or the server's own work):\n\t%s",
			len(unreached), strings.Join(unreached, "\n\t"))
		t.Logf("walked %d of %d declarations (%d sockets declared), %d of them from their keyed functions too; %d reach an owner operation, "+
			"%d route-operation edges in all; the module makes %d calls of store.AsOwner, store.AsOwnerIn and store.QueueAsOwner, %d of them reached; "+
			"%d operation sites reached in all; store.OwnerLookups holds %d lookups",
			walked, len(mounts), len(socketMounts), keyedWalked, reaching, edges, len(sites), len(sites)-len(unreached), len(routesAt), len(store.OwnerLookups))
	})
}

// TestRegisterRefusesARouteWithNoCallerRule: a route or a socket that states no caller rule is one
// nobody has said who may call, so register refuses a table that holds one, naming it
// (callerRuleRefusals): a route file's declaration, a row file's row at both of its versions, a
// test hook at both of its paths on a server that mounts the hooks, and a socket, each planted with
// no rule; a bearer rule, a Legion daemon's rule, a results token's rule, an author's rule, a
// follower's rule and an access account's rule planted with no Refusal; a Legion daemon's rule
// planted with no Record, the record its refusal names; and a route of the table planted with
// callerBrowser, which only a socket's gate serves. With every plant at once, the one refusal
// names each of them. The table as it stands is refused nothing, with the test hooks off and on.
func TestRegisterRefusesARouteWithNoCallerRule(t *testing.T) {
	// Not parallel: it writes the package variables routeRegistry, rowRegistry and socketMounts,
	// the declarations every server of the package reads at register (plantedRefusal,
	// withRouteRegistry).
	if refusal := registerRefusal(t); refusal != "" {
		t.Fatalf("api.Register refused the table as it stands: %s", refusal)
	}
	if refusal := hookedRegisterRefusal(t); refusal != "" {
		t.Fatalf("register refused the table as it stands with the test hooks on: %s", refusal)
	}
	const (
		fileRow = "GET /api/v1/limits"
		row     = "POST /search-records/{id}/opened-hits"
		hook    = "POST /api/v1/writes/_test/slow"
		bearer  = "POST /api/v1/comments/{id}/reply"
		daemon  = "PUT /api/v1/issues/{key}/steps/{id}"
		plan    = "PUT /api/v1/issues/{key}/plans/{id}"
		results = "POST /api/v1/projects/{key}/results"
		author  = "POST /api/v1/going/requests"
		follow  = "PUT /api/v1/asks/{id}/followers/{session_id}"
		access  = "GET /api/v1/access/projects/{key}"
		browser = "GET /api/v1/whoami"
	)
	undeclared := func(route *routeDecl) { route.Caller = callerRule{} }
	unrefused := func(route *routeDecl) { route.Caller.Refusal = apicode.Code{} }
	unrecorded := func(route *routeDecl) { route.Caller.Record = "" }
	atABrowser := func(route *routeDecl) { route.Caller = callerRule{Kind: callerBrowser} }
	plants := []callerRulePlant{
		{why: "a route file's declaration with no rule", declarations: []routeChange{{fileRow, undeclared}}, named: []string{fileRow}},
		{why: "a row file's row with no rule", row: row,
			named: []string{"POST /api/v1/search-records/{id}/opened-hits", "POST /api/v2/search-records/{id}/opened-hits"}},
		{why: "a test hook with no rule", declarations: []routeChange{{hook, undeclared}}, hooked: true,
			named: []string{hook, http.MethodPost + " " + testHookV2Pattern(strings.TrimPrefix(hook, http.MethodPost+" "))}},
		{why: "a socket with no rule", socket: true, named: []string{"the socket GET " + liveSocketPattern}},
		{why: "a bearer rule with no refusal", declarations: []routeChange{{bearer, unrefused}}, named: []string{bearer}},
		{why: "a Legion daemon's rule with no refusal", declarations: []routeChange{{daemon, unrefused}}, named: []string{daemon}},
		{why: "a Legion daemon's rule with no record", declarations: []routeChange{{plan, unrecorded}}, named: []string{plan}},
		{why: "a results token's rule with no refusal", declarations: []routeChange{{results, unrefused}}, named: []string{results}},
		{why: "an author's rule with no refusal", declarations: []routeChange{{author, unrefused}}, named: []string{author}},
		{why: "a follower's rule with no refusal", declarations: []routeChange{{follow, unrefused}}, named: []string{follow}},
		{why: "an access account's rule with no refusal", declarations: []routeChange{{access, unrefused}}, named: []string{access}},
		{why: "a route of the table whose rule is callerBrowser", declarations: []routeChange{{browser, atABrowser}}, named: []string{browser}},
	}
	for _, plant := range plants {
		t.Run(plant.why, func(t *testing.T) { requireCallerRuleRefusals(t, plant) })
	}
	t.Run("every plant at once", func(t *testing.T) { requireCallerRuleRefusals(t, plants...) })
}

// callerRulePlant is one declaration TestRegisterRefusesARouteWithNoCallerRule plants: changes to
// route files' declarations, a row file's row with no rule, by "<method> <pattern>" as the row
// states it, or the live socket with no rule; named is each mount the refusal names, and hooked
// that only a server with the test hooks on mounts them.
type callerRulePlant struct {
	why          string
	declarations []routeChange
	row          string
	socket       bool
	named        []string
	hooked       bool
}

// requireCallerRuleRefusals plants each of plants for the length of t and fails t unless
// register's refusal, with the test hooks off and on, is the caller rules' and names each mount a
// plant names, the hooks' only with the hooks on.
func requireCallerRuleRefusals(t *testing.T, plants ...callerRulePlant) {
	t.Helper()
	var changes []routeChange
	for _, plant := range plants {
		changes = append(changes, plant.declarations...)
		if plant.row != "" {
			plantRowWithNoCallerRule(t, plant.row)
		}
		if plant.socket {
			sockets := slices.Clone(socketMounts)
			live := slices.IndexFunc(sockets, func(socket routeDecl) bool { return socket.Pattern == liveSocketPattern })
			if live < 0 {
				t.Fatalf("socketMounts declares no %s", liveSocketPattern)
			}
			sockets[live].Caller = callerRule{}
			kept := socketMounts
			socketMounts = sockets
			t.Cleanup(func() { socketMounts = kept })
		}
	}
	refusal := plantedRefusal(t, changes...)
	hooked := hookedRegisterRefusal(t)
	for _, plant := range plants {
		for _, name := range plant.named {
			if !plant.hooked && !namesCallerRuleRefusal(refusal, name) {
				t.Errorf("%s: api.Register refused %q, want the refusal of the caller rules naming %s", plant.why, refusal, name)
			}
			if !namesCallerRuleRefusal(hooked, name) {
				t.Errorf("%s: with the test hooks on, register refused %q, want the refusal of the caller rules naming %s", plant.why, hooked, name)
			}
		}
	}
}

// namesCallerRuleRefusal reports whether refusal is register's refusal of the caller rules and
// names the mount.
func namesCallerRuleRefusal(refusal, mount string) bool {
	return strings.Contains(refusal, "does not say who may call every route and socket") && strings.Contains(refusal, mount+": ")
}

// plantRowWithNoCallerRule replaces the row file's row named "<method> <pattern>", as the row
// states its pattern, with the same row stating no caller rule, for the length of t.
func plantRowWithNoCallerRule(t *testing.T, name string) {
	t.Helper()
	planted := slices.Clone(rowRegistry)
	index := slices.IndexFunc(planted, func(build func(*server) routeRow) bool {
		row := build(&server{})
		return row.Method+" "+row.Pattern == name
	})
	if index < 0 {
		t.Fatalf("no row file declares %s", name)
	}
	build := planted[index]
	planted[index] = func(s *server) routeRow {
		row := build(s)
		row.Caller = callerRule{}
		return row
	}
	kept := rowRegistry
	rowRegistry = planted
	t.Cleanup(func() { rowRegistry = kept })
}

// hookedRegisterRefusal is the refusal register panics with on the table as it stands on a
// server that mounts the test hooks, and empty when it mounts the table: registerRefusal's, with
// the hooks on.
func hookedRegisterRefusal(t *testing.T) (refusal string) {
	t.Helper()
	defer func() {
		if recovered := recover(); recovered != nil {
			refusal, _ = recovered.(string)
			if refusal == "" {
				t.Fatalf("register panicked with %v, want a refusal in words", recovered)
			}
		}
	}()
	register(http.NewServeMux(), t.Context(), Deps{TestHooksEnabled: true})
	return ""
}

// routeCallerMount is one declaration TestEveryRouteDeclaresWhoMayCallIt reads: a row of the route
// table at one version it mounts at, or a socket of socketMounts.
type routeCallerMount struct {
	method, pattern string
	// version is the version a row mounts at; socket marks a socket of socketMounts, which
	// mounts at no version.
	version apiVersion
	socket  bool
	// hookOnly is a row the table holds only with the test hooks on.
	hookOnly   bool
	caller     callerRule
	ownerRules []store.OwnerRule
	// answersAsOf is a row of as_of kind asOfAnswers, whose statements asof.Bind binds under the
	// request's cut.
	answersAsOf bool
}

func (mount routeCallerMount) name() string { return mount.method + " " + mount.pattern }

// where is what the mount is: a socket, a test hook, or a row at its version.
func (mount routeCallerMount) where() string {
	switch {
	case mount.socket:
		return "a socket"
	case mount.hookOnly:
		return "a test hook at " + versionPrefix(mount.version)
	}
	return "a row at " + versionPrefix(mount.version)
}

// routeCallerMounts is every declaration of the API: each row of the route table with the test
// hooks on, which holds every row of the table with them off and the hooks besides, in the table's
// order, and each socket of socketMounts after them.
func routeCallerMounts(t *testing.T) []routeCallerMount {
	t.Helper()
	hooksOff := map[string]bool{}
	for _, route := range (&server{}).routes() {
		hooksOff[route.Method+" "+route.Pattern] = true
	}
	var mounts []routeCallerMount
	seen := map[string]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		mount := routeCallerMount{
			method: route.Method, pattern: route.Pattern, version: route.Version, hookOnly: !hooksOff[route.Method+" "+route.Pattern],
			caller: route.Caller, ownerRules: route.OwnerRules, answersAsOf: route.Read.AsOf == asOfAnswers,
		}
		if seen[mount.name()] {
			t.Errorf("the route table declares %s twice", mount.name())
			continue
		}
		seen[mount.name()] = true
		mounts = append(mounts, mount)
	}
	for name := range hooksOff {
		if !seen[name] {
			t.Errorf("the route table holds %s with the test hooks off and not with them on", name)
		}
	}
	for _, socket := range socketMounts {
		mount := routeCallerMount{
			method: socket.Method, pattern: socket.Pattern, socket: true, caller: socket.Caller, ownerRules: socket.OwnerRules,
		}
		if seen[mount.name()] {
			t.Errorf("%s is declared twice: in the route table or socketMounts, and in socketMounts", mount.name())
			continue
		}
		seen[mount.name()] = true
		mounts = append(mounts, mount)
	}
	return mounts
}

// routeCallerCounts is how many rows of the table mount at each version with the test hooks on or
// off, by GET and other methods.
func routeCallerCounts(mounts []routeCallerMount, hooks bool) string {
	var counts []string
	for _, version := range []apiVersion{apiV1, apiV2} {
		reads, writes := 0, 0
		for _, mount := range mounts {
			if mount.socket || mount.version != version || (mount.hookOnly && !hooks) {
				continue
			}
			if mount.method == http.MethodGet {
				reads++
			} else {
				writes++
			}
		}
		counts = append(counts, fmt.Sprintf("%s %d rows (%d GET, %d writes)", versionPrefix(version), reads+writes, reads, writes))
	}
	return strings.Join(counts, ", ")
}

// socketHandlersInSource is the handler bodies each socket of socketMounts names, by "<method>
// <pattern>", read from the source of the table as tableRowsInSource reads a route's: its Method
// an http.Method constant, its Pattern a string the constants spell, its Handler a method
// expression of the server. A socket whose handler the graph does not resolve has none, which the
// walk reports. The live socket's bodies include the start of each view register puts in
// s.liveKinds (the events view, an agent view): the socket's handler starts them through that map,
// on its own request's context (subscribeLive), which no call the walk follows names. The walk
// reads no context, so what it reaches of the delivery hub, which runs on the server's lifetime as
// the server's own work and checks no rule, the socket names as well.
func socketHandlersInSource(t *testing.T, graph *lockGraph) map[string][]*lockFunction {
	t.Helper()
	handlers := map[string][]*lockFunction{}
	var views []*lockFunction
	for _, source := range graph.sources {
		if source.file.Name.Name != "api" || strings.HasSuffix(source.path, "_test.go") {
			continue
		}
		ast.Inspect(source.file, func(node ast.Node) bool {
			if assign, ok := node.(*ast.AssignStmt); ok {
				for index, target := range assign.Lhs {
					field, ok := target.(*ast.SelectorExpr)
					if !ok || field.Sel.Name != "liveKinds" || index >= len(assign.Rhs) {
						continue
					}
					kinds, ok := assign.Rhs[index].(*ast.CompositeLit)
					if !ok {
						t.Errorf("%s assigns liveKinds a value the walk cannot read: write it as a map literal", graph.line(source, assign))
						continue
					}
					for _, element := range kinds.Elts {
						pair, ok := element.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						kind, ok := pair.Value.(*ast.CompositeLit)
						if !ok {
							continue
						}
						for _, field := range kind.Elts {
							if start, ok := field.(*ast.KeyValueExpr); ok {
								if key, ok := start.Key.(*ast.Ident); ok && key.Name == "start" {
									views = append(views, graph.functionValue(start.Value)...)
								}
							}
						}
					}
				}
				return true
			}
			spec, ok := node.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for index, name := range spec.Names {
				if name.Name != "socketMounts" || index >= len(spec.Values) {
					continue
				}
				table, ok := spec.Values[index].(*ast.CompositeLit)
				if !ok {
					t.Errorf("%s declares socketMounts with a value the walk cannot read: write it as a []routeDecl literal", source.path)
					continue
				}
				for _, element := range table.Elts {
					columns := map[string]ast.Expr{}
					if literal, ok := element.(*ast.CompositeLit); ok {
						for _, field := range literal.Elts {
							if pair, ok := field.(*ast.KeyValueExpr); ok {
								if key, ok := pair.Key.(*ast.Ident); ok {
									columns[key.Name] = pair.Value
								}
							}
						}
					}
					method, isMethod := ast.Unparen(columns["Method"]).(*ast.SelectorExpr)
					pattern, readable := literalText(columns["Pattern"], "api", graph.constants)
					if !isMethod || !strings.HasPrefix(method.Sel.Name, "Method") || !readable {
						t.Errorf("%s holds a socket of socketMounts whose method or pattern the walk cannot read: name an "+
							"http.Method constant and a pattern the constants spell", graph.line(source, element))
						continue
					}
					mount := strings.ToUpper(strings.TrimPrefix(method.Sel.Name, "Method")) + " " + pattern
					if columns["Handler"] != nil {
						handlers[mount] = graph.functionValue(columns["Handler"])
					}
				}
			}
			return false
		})
	}
	if len(views) == 0 {
		t.Errorf("the walk finds no view start in s.liveKinds, so it cannot read what %s %s's views make", http.MethodGet, liveSocketPattern)
	}
	live := http.MethodGet + " " + liveSocketPattern
	handlers[live] = append(handlers[live], views...)
	return handlers
}

// keyedRouteFunctionsInSource is, for every keyed route of the table (keyedRouteNames), by
// "<method> <pattern>", the bodies of what the keyed layer runs of the route outside its handler,
// under the route's owner rules (keyedRoute.underOwnerRules): a routeRow's Replay, Reread,
// RefuseKey and KeyedFor columns (sourceRow.keyed), and for a route file's declaration its entry
// of keyedReplays and of keyedRereads, which v1Route copies onto the route. Each is read as the
// functions the layer runs when it calls what the column holds: a function it names; a call's
// callee and the functions the call hands it (replayRecovered, whose closure runs the replay it
// wraps); each field of a keyedRoute literal; and, in place of a function that returns a
// keyedRoute, each field of each keyedRoute it returns. Such a function only builds or chooses the
// keyedRoute: statusChangeKeyedRoute, and the issue PATCH's KeyedFor (patchIssueKeyedRoute), which
// the layer calls outside the rules to choose the keyedRoute that serves the request. A keyed
// route that holds one of those functions at run time and has none read here fails, so a
// declaration the read misses is never left out of the walk.
func keyedRouteFunctionsInSource(t *testing.T, graph *lockGraph) map[string][]*lockFunction {
	t.Helper()
	keyed := keyedRouteNames()
	objects := map[*lockFunction]*types.Func{}
	for object, fn := range graph.declared {
		objects[fn] = object
	}
	// routeResult is the index of fn's result of type keyedRoute, or -1 where it returns none.
	routeResult := func(fn *lockFunction) int {
		object := objects[fn]
		if object == nil {
			return -1
		}
		results := object.Signature().Results()
		for index := range results.Len() {
			if named, ok := results.At(index).Type().(*types.Named); ok && named.Obj().Name() == "keyedRoute" {
				return index
			}
		}
		return -1
	}
	var runs func(expression ast.Expr) []*lockFunction
	// returned is, by function that returns a keyedRoute, what the keyedRoutes it returns hold,
	// read once.
	returned := map[*lockFunction][]*lockFunction{}
	// run is functions as the layer runs them: each function itself, but one that returns a
	// keyedRoute, which stands for what each keyedRoute it returns holds.
	run := func(functions []*lockFunction) []*lockFunction {
		var ran []*lockFunction
		for _, fn := range functions {
			index := routeResult(fn)
			if index < 0 {
				ran = append(ran, fn)
				continue
			}
			held, read := returned[fn]
			if !read {
				// A function that returns its own keyedRoute again, through another, adds nothing
				// further.
				returned[fn] = nil
				ast.Inspect(fn.body, func(node ast.Node) bool {
					switch node := node.(type) {
					case *ast.FuncLit:
						return false
					case *ast.ReturnStmt:
						if index < len(node.Results) {
							held = append(held, runs(node.Results[index])...)
						}
					}
					return true
				})
				returned[fn] = held
			}
			ran = append(ran, held...)
		}
		return ran
	}
	runs = func(expression ast.Expr) []*lockFunction {
		switch value := ast.Unparen(expression).(type) {
		case *ast.CallExpr:
			return run(graph.calleesAndPassed(value))
		case *ast.CompositeLit:
			var functions []*lockFunction
			for _, element := range value.Elts {
				if field, ok := element.(*ast.KeyValueExpr); ok {
					element = field.Value
				}
				functions = append(functions, runs(element)...)
			}
			return functions
		}
		return run(graph.functionValue(expression))
	}
	functions := map[string][]*lockFunction{}
	for _, row := range tableRowsInSource(t, graph) {
		for _, name := range row.names {
			if !keyed[name] {
				continue
			}
			for _, column := range row.keyed {
				functions[name] = append(functions[name], runs(column)...)
			}
		}
	}
	constants := routeKeyConstants(t, graph.sources)
	read := map[string]bool{"keyedReplays": false, "keyedRereads": false}
	readTable := func(source moduleSource, table string, value ast.Expr) {
		literal, ok := ast.Unparen(value).(*ast.CompositeLit)
		if !ok {
			t.Errorf("%s gives %s a value the walk cannot read: write it as a map literal", graph.line(source, value), table)
			return
		}
		read[table] = true
		for _, element := range literal.Elts {
			entry, ok := element.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			name, readable := literalText(entry.Key, "api", constants)
			if !readable {
				t.Errorf("%s holds an entry of %s whose route the walk cannot read: spell it with constants and literals",
					graph.line(source, entry), table)
				continue
			}
			if keyed[name] {
				functions[name] = append(functions[name], runs(entry.Value)...)
			}
		}
	}
	for _, source := range graph.sources {
		if source.file.Name.Name != "api" || strings.HasSuffix(source.path, "_test.go") {
			continue
		}
		for _, declared := range source.file.Decls {
			switch declaration := declared.(type) {
			case *ast.FuncDecl:
				if declaration.Name.Name != "keyedReplays" || declaration.Body == nil {
					continue
				}
				for _, statement := range declaration.Body.List {
					if returned, ok := statement.(*ast.ReturnStmt); ok && len(returned.Results) == 1 {
						readTable(source, "keyedReplays", returned.Results[0])
					}
				}
			case *ast.GenDecl:
				for _, spec := range declaration.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for index, name := range value.Names {
						if name.Name == "keyedRereads" && index < len(value.Values) {
							readTable(source, "keyedRereads", value.Values[index])
						}
					}
				}
			}
		}
	}
	for _, table := range slices.Sorted(maps.Keys(read)) {
		if !read[table] {
			t.Errorf("the walk reads no %s off the source, which v1Route copies a route file's keyed functions from: point it at its replacement", table)
		}
	}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		name := route.Method + " " + route.Pattern
		holds := route.Replay != nil || route.Reread != nil || route.RefuseKey != nil || route.KeyedFor != nil
		if keyed[name] && holds && len(functions[name]) == 0 {
			t.Errorf("%s holds a function the keyed layer runs outside its handler (Replay, Reread, RefuseKey, KeyedFor), "+
				"and the walk reads none off the source: state it in its routeRow, or in keyedReplays or keyedRereads", name)
		}
	}
	return functions
}

// ownerRuleSource is how an owner operation names its rule: a store.OwnerRule constant (value), a
// parameter or variable of type store.OwnerRule its caller binds (param), or, where the walk reads
// no rule, why.
type ownerRuleSource struct {
	value store.OwnerRule
	param *types.Var
	why   string
}

// ownerEdge is one owner operation a route's handler reaches: what it is (the helper called, or
// the lookup a statement calls), where its call or statement is and in which function, and its rule
// as the walk read it there, every parameter bound.
type ownerEdge struct {
	what, at, in string
	rule         ownerRuleSource
}

// site is where the operation is, without its rule: a helper's call, or a lookup's statement.
func (edge ownerEdge) site() string { return edge.what + " at " + edge.at + " in " + edge.in }

// asOfShadowsEdge is the owner operation a row of as_of kind asOfAnswers makes beside its
// handler's own: asof.Bind puts the shadows (asof.Shadows) in front of each statement it sends under
// the request's cut, and they read an item's history through the lookups of migration
// 20261129182417_owner_lookups that store.OwnerLookup.Shadow marks, which store.OwnerAsOfShadows
// names.
var asOfShadowsEdge = ownerEdge{
	what: "the as-of shadows", at: "asof.Bind",
	in:   "the statements it binds under the request's cut (as_of kind asOfAnswers)",
	rule: ownerRuleSource{value: store.OwnerAsOfShadows},
}

// ownerEdgeProblems is each owner operation mount reaches whose rule its declaration does not
// name, or whose rule the walk cannot read, and each rule it names that nothing it reaches runs. A
// lookup of the as-of shadows (store.OwnerLookup.Shadow) runs under its own rule or under
// store.OwnerAsOfShadows, as the request pool's check takes it (store's checkOwnerLookups); each is
// a function of a cut that only asof's builders of a cut call, so on a mount that answers no as_of
// no cut reaches the handler (asof.CutFrom) and the statement that calls it never runs.
func ownerEdgeProblems(mount routeCallerMount, reached []ownerEdge) []string {
	declared := map[store.OwnerRule]bool{}
	for _, rule := range mount.ownerRules {
		declared[rule] = true
	}
	ran := map[store.OwnerRule]bool{}
	var problems []string
	for _, edge := range reached {
		shadow := shadowLookups[edge.rule.value]
		switch {
		case edge.rule.why != "":
			problems = append(problems, "reaches "+edge.site()+", and reads no rule there: "+edge.rule.why)
		case declared[edge.rule.value]:
			ran[edge.rule.value] = true
		case shadow && declared[store.OwnerAsOfShadows]:
			ran[store.OwnerAsOfShadows] = true
		case shadow && !mount.answersAsOf:
			// No cut reaches the handler, so the statement that calls it never runs.
		default:
			problems = append(problems, "reaches "+edge.site()+" under the rule "+strconv.Quote(string(edge.rule.value))+
				", which its declaration does not name")
		}
	}
	for _, rule := range mount.ownerRules {
		if !ran[rule] {
			problems = append(problems, "names the rule "+strconv.Quote(string(rule))+", which nothing it reaches runs")
		}
	}
	return problems
}

// shadowLookups is the rule of each lookup of the as-of shadows (store.OwnerLookup.Shadow).
var shadowLookups = func() map[store.OwnerRule]bool {
	shadows := map[store.OwnerRule]bool{}
	for _, lookup := range store.OwnerLookups {
		if lookup.Shadow {
			shadows[lookup.Rule] = true
		}
	}
	return shadows
}()

// ownerLookupCall is a statement's call of a SQL function whose name starts dispatch_, which names
// an owner operation where the name is one of store.OwnerLookups.
var ownerLookupCall = regexp.MustCompile(`(?i)\bdispatch_[a-z0-9_]+\s*\(`)

// ownerEdgeStops are the functions the walk does not follow, each with the reason what it runs is
// no operation of the handler's.
var ownerEdgeStops = map[string]string{
	// decideBrokerToken, outside every route's handler and both sockets', decides a presented
	// broker token and hands the handler its decision (resolvedCallerKey), which optionalActor
	// answers before it would call this, so the session tie the decision writes
	// (access.TieSession) is that layer's operation and never the handler's.
	"api.server.brokerTokenActor": "decideBrokerToken resolves a broker token before the handler runs",
	// A document room's settlement runs on the document service's timer (scheduleSettleAfterLocked
	// arms it), which a read or a write only arms: settleRoom settles under context.Background(),
	// which carries no route's owner rules, so what it makes is the server's own work.
	"docs.Service.settleRoom": "a room's settlement runs on the document service's timer, under context.Background()",
}

// ownerEdgeWalk follows a route's handler through the copy-lock guard's call graph to the owner
// operations it reaches. A call is followed as the keyed-write guard follows one: to what it names
// and to every function it is handed, whatever it does with it, a go statement's included, since
// work a request starts keeps the request's context, and its rules with it; and each function
// literal a body holds is followed too, one it returns or stores included. Three kinds of call
// are not followed into: a call of store.AsOwner, store.AsOwnerIn or store.QueueAsOwner is the
// operation itself, so only the function it is handed is followed; asof.Bind, whose shadows are
// the operation of a row of kind asOfAnswers (asOfShadowsEdge), so its statements belong to no
// other route; and a call of a function of ownerEdgeStops, which runs in a layer outside the
// handler however often the handler names it.
//
// A function that names a package-level variable reaches what the variable's initializer calls,
// what each value an assignment of the module stores in it calls (a func init() filling a
// variable its declaration leaves empty), and what the initializer of each variable those name
// calls: a statement assembled at initialization (var issueMovedJoin = backlogMoveLateral(...))
// sends the text those calls built, which the constants the walk reads a statement through hold
// no part of. It reaches too each lookup a statement text of those values calls
// (initializerLookups), as a table of arms a count assembles its statement from holds them.
//
// A package-level variable may hold functions as values, at any depth of what it holds: refs'
// nodeRegistry is a map of loaders a func init() fills, which a read calls by kind. Each such
// function runs where a call through a value of the type of the slot it sits at runs
// (heldFunctions, functionSlots), so once a walk reads the variable and reaches a call of one of
// those types through a value - a variable, a field, an element of a map or a slice - it follows
// every function the variable holds, and what each reaches in turn. A read that only tests or
// counts what the variable holds (refs.VisibleKind's `_, held := nodeRegistry[kind]`) makes no
// such call, so it follows none.
//
// A rule a function takes as a parameter of type store.OwnerRule is read where its caller binds
// it: the walk carries, into each function a call names, the rule each such parameter is bound to
// there, and into a function literal the bindings of the function it is in.
type ownerEdgeWalk struct {
	graph *lockGraph
	// objects is the declared function of each body, which a literal has none of.
	objects map[*lockFunction]*types.Func
	// lookups is store.OwnerLookups by name.
	lookups map[string]bool
	// bodies is what each body the walk has read makes and calls, read once.
	bodies map[*lockFunction]*ownerBody
	// initializers is the initializer of each package-level variable of the module, each value an
	// assignment of the module stores in one, whole or at an index, and each value a composite
	// literal or an assignment of the module sets a struct field to; initialized what each runs
	// (initializerCalls), held the lookups the statement texts it holds call
	// (initializerLookups), and functions the functions a package-level variable holds as values
	// (heldFunctions), each read once.
	initializers map[*types.Var][]ownerHeldValue
	initialized  map[*types.Var][]*lockFunction
	held         map[*types.Var][]string
	functions    map[*types.Var][]*lockFunction
	// namedFunctions is the functions the module hands a parameter of each named function type
	// (handNamedFunctions), which a call through a value of that type runs.
	namedFunctions map[*types.TypeName][]*lockFunction
	// reached is what each set of handlers reaches, walked once: a row's /api/v1 and /api/v2
	// mounts share their handler.
	reached map[string][]ownerEdge
}

// ownerHeldValue is an expression a variable or a struct field holds, with the name of the package
// it is written in, which its constants resolve in.
type ownerHeldValue struct {
	expression ast.Expr
	pkg        string
}

// ownerBody is what one function's own body makes and calls, as the walk reads it: holding is
// each package-level variable it reads that holds a function as a value (heldFunctions), and
// valueCalls the type of each call it makes through a value (valueCall).
type ownerBody struct {
	operations []ownerEdge
	calls      []ownerCall
	holding    []*types.Var
	valueCalls []*types.Signature
	// namedCalls is the named function type of each call through a value of one (namedFunctions).
	namedCalls []*types.TypeName
}

// ownerCall is one call a body makes: the bodies of the function it names, whose parameters its
// arguments bind (targets), and the bodies it is handed or runs through a value (passed).
type ownerCall struct {
	call            *ast.CallExpr
	targets, passed []*lockFunction
}

// ownerBindings is the rule each parameter of type store.OwnerRule of the function the walk is in
// is bound to.
type ownerBindings map[*types.Var]ownerRuleSource

func newOwnerEdgeWalk(graph *lockGraph) *ownerEdgeWalk {
	walk := &ownerEdgeWalk{
		graph: graph, objects: map[*lockFunction]*types.Func{}, lookups: map[string]bool{},
		bodies: map[*lockFunction]*ownerBody{}, initializers: map[*types.Var][]ownerHeldValue{},
		initialized: map[*types.Var][]*lockFunction{}, held: map[*types.Var][]string{},
		functions: map[*types.Var][]*lockFunction{}, reached: map[string][]ownerEdge{},
		namedFunctions: map[*types.TypeName][]*lockFunction{},
	}
	for object, fn := range graph.declared {
		walk.objects[fn] = object
	}
	for _, lookup := range store.OwnerLookups {
		walk.lookups[strings.ToLower(string(lookup.Rule))] = true
	}
	for _, source := range graph.sources {
		pkg := source.file.Name.Name
		for _, declared := range source.file.Decls {
			declaration, ok := declared.(*ast.GenDecl)
			if !ok || declaration.Tok != token.VAR {
				continue
			}
			for _, spec := range declaration.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Values) == 0 {
					continue
				}
				for index, name := range value.Names {
					variable, ok := graph.info.Defs[name].(*types.Var)
					if !ok {
						continue
					}
					// A declaration of several names from one call (a, b = f()) runs the call for each.
					initializer := value.Values[0]
					if len(value.Values) == len(value.Names) {
						initializer = value.Values[index]
					}
					walk.initializers[variable] = append(walk.initializers[variable], ownerHeldValue{initializer, pkg})
				}
			}
		}
		// The values a struct field or a package-level variable is set to, in any function, a
		// func init() among them, whole or at an index: a statement a constructor builds into a
		// field (delivery's Attributor, whose reads hold their texts in fields) is sent by
		// whichever function reads the field, and a function a func init() stores in a registry
		// (refs' nodeRegistry) runs where a call through a value of its slot's type runs
		// (heldFunctions). And each function a call hands a parameter of a named function type,
		// which the callee may keep where no assignment the walk reads holds it (docs' form gate,
		// kept in an atomic pointer by SetFormGate).
		ast.Inspect(source.file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.KeyValueExpr:
				if key, ok := node.Key.(*ast.Ident); ok {
					if field, ok := graph.info.Uses[key].(*types.Var); ok && field.IsField() {
						walk.initializers[field] = append(walk.initializers[field], ownerHeldValue{node.Value, pkg})
					}
				}
			case *ast.AssignStmt:
				if len(node.Lhs) != len(node.Rhs) {
					return true
				}
				for index, target := range node.Lhs {
					if held := heldTarget(graph, target); held != nil {
						walk.initializers[held] = append(walk.initializers[held], ownerHeldValue{node.Rhs[index], pkg})
					}
				}
			case *ast.CallExpr:
				walk.handNamedFunctions(node)
			}
			return true
		})
	}
	return walk
}

// handNamedFunctions records each declared function or method a call hands a parameter of a named
// function type that the callee keeps rather than runs or hands on. A call through a value of the
// type runs one of them, which no call the walk reaches names: The Spec's form check
// (SpecForm.carryBreaksForm) is handed to the document service as its docs.FormGate when the
// server is built, SetFormGate keeps it, and each carry of an approval calls it there. A function
// handed to a callee that runs it or hands it on is followed from the call that hands it
// (ownerCall.passed), and a function literal from the body that makes it, so neither is recorded
// here: a call through a value of the type runs the ones its own caller handed it, never every one.
func (w *ownerEdgeWalk) handNamedFunctions(call *ast.CallExpr) {
	called := calledFunction(w.graph, call)
	if called == nil {
		return
	}
	signature, ok := called.Type().(*types.Signature)
	if !ok || signature.Params().Len() == 0 {
		return
	}
	params := signature.Params()
	for index, argument := range call.Args {
		at := min(index, params.Len()-1)
		parameter := params.At(at).Type()
		if slice, ok := parameter.(*types.Slice); ok && signature.Variadic() && index >= params.Len()-1 && !call.Ellipsis.IsValid() {
			parameter = slice.Elem()
		}
		named := namedFunctionType(parameter)
		if named == nil || !w.keeps(called, at) {
			continue
		}
		for _, fn := range w.graph.functionValue(argument) {
			if w.objects[fn] != nil {
				w.namedFunctions[named] = append(w.namedFunctions[named], fn)
			}
		}
	}
}

// keeps reports whether a body of called keeps its parameter at index: a use of it that is
// neither a call of it, nor the whole argument of a call, nor a comparison with nil, such as the
// pointer to it SetFormGate stores. A function the module has no body of (the standard library's)
// keeps nothing the walk could follow.
func (w *ownerEdgeWalk) keeps(called *types.Func, index int) bool {
	for _, fn := range w.graph.funcTargets(called) {
		object := w.objects[fn]
		if object == nil {
			continue
		}
		signature, ok := object.Type().(*types.Signature)
		if !ok || index >= signature.Params().Len() {
			continue
		}
		parameter := signature.Params().At(index)
		plain := map[*ast.Ident]bool{}
		ast.Inspect(fn.body, func(node ast.Node) bool {
			var operands []ast.Expr
			switch node := node.(type) {
			case *ast.CallExpr:
				operands = append([]ast.Expr{node.Fun}, node.Args...)
			case *ast.BinaryExpr:
				if node.Op == token.EQL || node.Op == token.NEQ {
					operands = []ast.Expr{node.X, node.Y}
				}
			}
			for _, operand := range operands {
				if ident, ok := ast.Unparen(operand).(*ast.Ident); ok {
					plain[ident] = true
				}
			}
			return true
		})
		kept := false
		ast.Inspect(fn.body, func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok && !plain[ident] && w.graph.info.Uses[ident] == parameter {
				kept = true
			}
			return !kept
		})
		if kept {
			return true
		}
	}
	return false
}

// namedFunctionType is the name of t where t is a named function type, and nil otherwise.
func namedFunctionType(t types.Type) *types.TypeName {
	named, ok := t.(*types.Named)
	if !ok {
		return nil
	}
	if _, ok := named.Underlying().(*types.Signature); !ok {
		return nil
	}
	return named.Origin().Obj()
}

// heldTarget is what an assignment to target stores into, where the walk follows it: a struct
// field, or a package-level variable, assigned whole or at an index (registry[kind] = load); nil
// for a local variable or anything else.
func heldTarget(graph *lockGraph, target ast.Expr) *types.Var {
	target = ast.Unparen(target)
	if indexed, ok := target.(*ast.IndexExpr); ok {
		target = ast.Unparen(indexed.X)
	}
	var object types.Object
	switch target := target.(type) {
	case *ast.Ident:
		object = graph.info.Uses[target]
	case *ast.SelectorExpr:
		object = graph.info.Uses[target.Sel]
	}
	if variable, ok := object.(*types.Var); ok && (variable.IsField() || packageLevel(variable)) {
		return variable
	}
	return nil
}

// packageLevel reports whether variable is declared at its package's scope.
func packageLevel(variable *types.Var) bool {
	return variable.Pkg() != nil && variable.Parent() == variable.Pkg().Scope()
}

// initializerCalls is what the initializer of the package-level variable runs, and what each
// value an assignment stores in it or in a struct field runs, the initializer and the values of
// each variable and field it names included; nothing for any other variable. A function literal
// in such a value runs where the value hands it on or calls it, which the call graph reads
// (lockGraph.calleesAndPassed), or, held in a package-level variable, where a call through a
// value of its slot's type runs, which heldFunctions reads.
func (w *ownerEdgeWalk) initializerCalls(variable *types.Var) []*lockFunction {
	values := w.initializers[variable]
	if len(values) == 0 {
		return nil
	}
	if calls, ok := w.initialized[variable]; ok {
		return calls
	}
	// An initializer that names its own variable again, through another, adds nothing further.
	w.initialized[variable] = nil
	var calls []*lockFunction
	for _, value := range values {
		ast.Inspect(value.expression, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.CallExpr:
				calls = append(calls, w.graph.calleesAndPassed(node)...)
			case *ast.Ident:
				if named, ok := w.graph.info.Uses[node].(*types.Var); ok {
					calls = append(calls, w.initializerCalls(named)...)
				}
			}
			return true
		})
	}
	w.initialized[variable] = calls
	return calls
}

// heldFunctions is every function the package-level variable holds as a value, named or a
// literal, at any depth of each value the module stores in it (initializers), with the functions
// each package-level variable such a value names holds (var all = append(base, more...));
// nothing for any other variable. What a call in such a value names is no value the variable
// holds, only what the call is handed: a func init() that runs a builder stores what it answers,
// and sync.OnceValue(load) answers a function that runs load.
func (w *ownerEdgeWalk) heldFunctions(variable *types.Var) []*lockFunction {
	if !packageLevel(variable) {
		return nil
	}
	if functions, ok := w.functions[variable]; ok {
		return functions
	}
	// A value that names its own variable again, through another, adds nothing further.
	w.functions[variable] = nil
	var functions []*lockFunction
	hold := func(expression ast.Expr) bool {
		held := w.graph.functionValue(expression)
		functions = append(functions, held...)
		return len(held) > 0
	}
	var visit func(node ast.Node) bool
	visit = func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			for _, argument := range node.Args {
				ast.Inspect(argument, visit)
			}
			return false
		case *ast.FuncLit:
			hold(node)
			return false
		case *ast.SelectorExpr:
			return !hold(node)
		case *ast.Ident:
			if named, ok := w.graph.info.Uses[node].(*types.Var); ok {
				functions = append(functions, w.heldFunctions(named)...)
			} else {
				hold(node)
			}
		}
		return true
	}
	for _, value := range w.initializers[variable] {
		ast.Inspect(value.expression, visit)
	}
	w.functions[variable] = functions
	return functions
}

// functionSlots is each function type at which a value of type t holds a function: t itself, or
// the element of a map, a slice, an array, a channel or a pointer, or a field of a struct, at any
// depth. A function a package-level variable holds sits at one of its type's slots and runs where
// a call through a value of that slot's type runs. The walk matches the slot, not the function's
// own type, since the graph's type information records the object each identifier names and no
// expression's type, a literal's among them; a function held at a slot of interface type runs
// only past a type assertion, which the walk does not read.
func functionSlots(t types.Type, seen map[types.Type]bool) []*types.Signature {
	if t == nil || seen[t] {
		return nil
	}
	seen[t] = true
	switch held := t.Underlying().(type) {
	case *types.Signature:
		return []*types.Signature{held}
	case *types.Map:
		return functionSlots(held.Elem(), seen)
	case *types.Slice:
		return functionSlots(held.Elem(), seen)
	case *types.Array:
		return functionSlots(held.Elem(), seen)
	case *types.Chan:
		return functionSlots(held.Elem(), seen)
	case *types.Pointer:
		return functionSlots(held.Elem(), seen)
	case *types.Struct:
		var slots []*types.Signature
		for index := range held.NumFields() {
			slots = append(slots, functionSlots(held.Field(index).Type(), seen)...)
		}
		return slots
	}
	return nil
}

// valueCall is the type of the function call, which names no function or method
// (calledFunction), runs through a value - a variable, a field, an element of a map or a slice,
// what another call answers (valueType) - or nil for a call of a literal, of a builtin, or a
// conversion.
func (w *ownerEdgeWalk) valueCall(call *ast.CallExpr) *types.Signature {
	called := w.valueType(call.Fun)
	if called == nil {
		return nil
	}
	signature, _ := called.Underlying().(*types.Signature)
	return signature
}

// valueType is the type of the value expression reads, where the graph's type information, which
// records the object each identifier names and each selector's selection, gives it: a variable's
// or a field's, an element of what it indexes, what a pointer it dereferences points to, or the
// one result of a call; nil for anything else, a function or a type it names among them.
func (w *ownerEdgeWalk) valueType(expression ast.Expr) types.Type {
	switch expression := ast.Unparen(expression).(type) {
	case *ast.Ident:
		if variable, ok := w.graph.info.Uses[expression].(*types.Var); ok {
			return variable.Type()
		}
	case *ast.SelectorExpr:
		if selection, ok := w.graph.info.Selections[expression]; ok {
			if selection.Kind() == types.FieldVal {
				return selection.Type()
			}
		} else if variable, ok := w.graph.info.Uses[expression.Sel].(*types.Var); ok {
			return variable.Type()
		}
	case *ast.IndexExpr:
		indexed := w.valueType(expression.X)
		if indexed == nil {
			return nil
		}
		switch container := indexed.Underlying().(type) {
		case *types.Map:
			return container.Elem()
		case *types.Slice:
			return container.Elem()
		case *types.Array:
			return container.Elem()
		case *types.Pointer:
			if array, ok := container.Elem().Underlying().(*types.Array); ok {
				return array.Elem()
			}
		}
	case *ast.StarExpr:
		if pointed := w.valueType(expression.X); pointed != nil {
			if pointer, ok := pointed.Underlying().(*types.Pointer); ok {
				return pointer.Elem()
			}
		}
	case *ast.CallExpr:
		var signature *types.Signature
		if named := calledFunction(w.graph, expression); named != nil {
			signature = named.Signature()
		} else if called := w.valueType(expression.Fun); called != nil {
			signature, _ = called.Underlying().(*types.Signature)
		}
		if signature != nil && signature.Results().Len() == 1 {
			return signature.Results().At(0).Type()
		}
	}
	return nil
}

// initializerLookups is each lookup of store.OwnerLookups that a statement text the initializer of
// the package-level variable, a value an assignment stores in it, or a value a struct field is set
// to, holds calls, a constant it hands a call included, and the values of each variable and field
// it names; nothing for any other variable. A statement assembled from a table of texts - refs'
// backlinkArms, whose arms a count reads by kind - or from a filter handed to its builder (api's
// askAnswersStatement) holds its lookups in such a value, which no function body spells and no
// call of the initializer builds.
func (w *ownerEdgeWalk) initializerLookups(variable *types.Var) []string {
	values := w.initializers[variable]
	if len(values) == 0 {
		return nil
	}
	if lookups, ok := w.held[variable]; ok {
		return lookups
	}
	w.held[variable] = nil
	var lookups []string
	for _, value := range values {
		ast.Inspect(value.expression, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.Ident:
				if named, ok := w.graph.info.Uses[node].(*types.Var); ok {
					lookups = append(lookups, w.initializerLookups(named)...)
					return true
				}
			}
			expression, ok := node.(ast.Expr)
			if !ok {
				return true
			}
			text, ok := literalText(expression, value.pkg, w.graph.constants)
			if !ok {
				return true
			}
			lookups = append(lookups, w.lookupsIn(text)...)
			return false
		})
		for _, handed := range w.handedLookups(value.expression, value.pkg) {
			lookups = append(lookups, handed.name)
		}
	}
	w.held[variable] = lookups
	return lookups
}

// lookupsIn is each lookup of store.OwnerLookups text calls, dispatch_<name>(, by its name.
func (w *ownerEdgeWalk) lookupsIn(text string) []string {
	var lookups []string
	for _, match := range ownerLookupCall.FindAllString(text, -1) {
		name := strings.ToLower(strings.TrimRight(strings.TrimSuffix(match, "("), " \t\r\n"))
		if w.lookups[name] {
			lookups = append(lookups, name)
		}
	}
	return lookups
}

// handedLookup is a lookup of store.OwnerLookups a call is handed by its name, and the argument
// that names it.
type handedLookup struct {
	name string
	at   ast.Expr
}

// handedLookups is each argument of a call under root, outside a function literal, that is a
// lookup's name and nothing else and no store.OwnerRule. A builder makes the call of the name it is
// handed (search's matchedOnce writes function + "(q.tsq, ...)", asof's postRewritesAt the same),
// so the argument is where the statement calls the lookup, which no text spells whole: a text
// that splices the builder's call holds its literals apart (literalText). A rule constant only
// names the rule a lookup runs under (store.OwnerLookups, which the request pool's check reads).
func (w *ownerEdgeWalk) handedLookups(root ast.Node, pkg string) []handedLookup {
	var handed []handedLookup
	ast.Inspect(root, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			for _, argument := range node.Args {
				text, ok := literalText(argument, pkg, w.graph.constants)
				if name := strings.ToLower(text); ok && w.lookups[name] && !w.isOwnerRule(argument) {
					handed = append(handed, handedLookup{name: name, at: argument})
				}
			}
		}
		return true
	})
	return handed
}

// isOwnerRule is whether expression names a constant or a variable of type store.OwnerRule. The
// graph records the object each identifier and selector names, not each expression's type.
func (w *ownerEdgeWalk) isOwnerRule(expression ast.Expr) bool {
	var object types.Object
	switch expression := ast.Unparen(expression).(type) {
	case *ast.Ident:
		object = w.graph.info.Uses[expression]
	case *ast.SelectorExpr:
		object = w.graph.info.Uses[expression.Sel]
	}
	if object == nil {
		return false
	}
	named, ok := object.Type().(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "github.com/sjawhar/envoy/internal/dispatch/store" &&
		named.Obj().Name() == "OwnerRule"
}

// reach is every owner operation running handlers reaches, each with its rule bound, by site and
// then rule: what the handlers call, and the functions each package-level variable they read
// holds, once they make a call through a value of a type it holds them at (functionSlots),
// followed the same way.
func (w *ownerEdgeWalk) reach(handlers []*lockFunction) []ownerEdge {
	key := fmt.Sprint(handlers)
	if reached, ok := w.reached[key]; ok {
		return slices.Clone(reached)
	}
	type visit struct {
		fn    *lockFunction
		bound string
	}
	visited := map[visit]bool{}
	found := map[string]ownerEdge{}
	var holding []*types.Var
	holds := map[*types.Var]bool{}
	valueCalls := map[*types.Signature]bool{}
	namedCalls := map[*types.TypeName]bool{}
	var step func(fn *lockFunction, bound ownerBindings)
	step = func(fn *lockFunction, bound ownerBindings) {
		at := visit{fn, bound.key()}
		if fn == nil || visited[at] {
			return
		}
		visited[at] = true
		read := w.body(fn)
		for _, variable := range read.holding {
			if !holds[variable] {
				holds[variable] = true
				holding = append(holding, variable)
			}
		}
		for _, signature := range read.valueCalls {
			valueCalls[signature] = true
		}
		for _, named := range read.namedCalls {
			namedCalls[named] = true
		}
		for _, operation := range read.operations {
			operation.rule = bound.resolve(operation.rule)
			found[operation.site()+"\x00"+string(operation.rule.value)+"\x00"+operation.rule.why] = operation
		}
		for _, call := range read.calls {
			for _, target := range call.targets {
				step(target, w.bind(target, call.call, bound))
			}
			for _, passed := range call.passed {
				if w.objects[passed] == nil {
					step(passed, bound)
				} else {
					step(passed, nil)
				}
			}
		}
	}
	for _, handler := range handlers {
		step(handler, nil)
	}
	// A function a variable holds runs only through a call of the type of the slot it sits at
	// (functionSlots), so a variable the walk read is followed once a call the walk reached is
	// one; what its functions reach may read another such variable, or make another call through
	// a value, so the variables are read again until no more of them is followed. A function the
	// module hands a parameter of a named function type runs once a call the walk reached goes
	// through a value of that type (handNamedFunctions), followed the same way.
	followed := map[*types.Var]bool{}
	followedNamed := map[*types.TypeName]bool{}
	for more := true; more; {
		more = false
		for _, variable := range holding {
			if followed[variable] || !callsThrough(valueCalls, functionSlots(variable.Type(), map[types.Type]bool{})) {
				continue
			}
			followed[variable] = true
			more = true
			for _, fn := range w.heldFunctions(variable) {
				step(fn, nil)
			}
		}
		for _, named := range slices.Collect(maps.Keys(namedCalls)) {
			if followedNamed[named] {
				continue
			}
			followedNamed[named] = true
			more = true
			for _, fn := range w.namedFunctions[named] {
				step(fn, nil)
			}
		}
	}
	reached := slices.Collect(maps.Values(found))
	slices.SortFunc(reached, func(left, right ownerEdge) int {
		return strings.Compare(left.site()+"\x00"+string(left.rule.value)+left.rule.why, right.site()+"\x00"+string(right.rule.value)+right.rule.why)
	})
	w.reached[key] = reached
	return slices.Clone(reached)
}

// callsThrough reports whether one of the types of calls through a value is one of slots, the
// function types a package-level variable holds its functions at.
func callsThrough(valueCalls map[*types.Signature]bool, slots []*types.Signature) bool {
	for _, slot := range slots {
		for called := range valueCalls {
			if types.Identical(called, slot) {
				return true
			}
		}
	}
	return false
}

// body reads what fn's own body makes and calls, once: each call of the three helpers, with the
// rule it names, and each statement that calls a lookup of store.OwnerLookups, with the lookup's
// name as its rule; each call, but a helper's own body and asof.Bind's, which are not followed,
// and the type of each call through a value (valueCall); what the initializer of each
// package-level variable it names runs (initializerCalls); and each such variable that holds a
// function as a value (heldFunctions).
func (w *ownerEdgeWalk) body(fn *lockFunction) *ownerBody {
	if read, ok := w.bodies[fn]; ok {
		return read
	}
	read := &ownerBody{}
	w.bodies[fn] = read
	if _, stop := ownerEdgeStops[fn.name]; stop {
		return read
	}
	for _, call := range ownCalls(fn) {
		named := calledFunction(w.graph, call)
		switch {
		case ownerHelper(named):
			read.operations = append(read.operations, ownerEdge{
				what: functionName(named), at: w.graph.line(fn.source, call), in: fn.name, rule: w.ruleArgument(named, call),
			})
			var passed []*lockFunction
			for _, argument := range call.Args {
				passed = append(passed, w.graph.functionValue(argument)...)
			}
			read.calls = append(read.calls, ownerCall{call: call, passed: passed})
		case named != nil && named.Pkg() != nil && named.Pkg().Path() == asOfPackagePath && named.Name() == "Bind":
		default:
			var targets []*lockFunction
			if named != nil {
				targets = w.graph.funcTargets(named)
			} else if signature := w.valueCall(call); signature != nil {
				read.valueCalls = append(read.valueCalls, signature)
				if slot := namedFunctionType(w.valueType(call.Fun)); slot != nil {
					read.namedCalls = append(read.namedCalls, slot)
				}
			}
			passed := slices.DeleteFunc(w.graph.calleesAndPassed(call), func(callee *lockFunction) bool {
				return slices.Contains(targets, callee)
			})
			read.calls = append(read.calls, ownerCall{call: call, targets: targets, passed: passed})
		}
	}
	// What a package-level variable's initializer runs, for each such variable the body names, and
	// each lookup the statement texts it holds call, and whether it holds functions; and each
	// function literal the body holds, whatever it does with it: one it returns or stores runs
	// where its caller calls it, which no call of this body names (a settle's queue of the session
	// it reached, returned to the settle).
	ast.Inspect(fn.body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			read.calls = append(read.calls, ownerCall{passed: w.graph.functionValue(node)})
			return false
		case *ast.Ident:
			if variable, ok := w.graph.info.Uses[node].(*types.Var); ok {
				if calls := w.initializerCalls(variable); len(calls) > 0 {
					read.calls = append(read.calls, ownerCall{passed: calls})
				}
				if len(w.heldFunctions(variable)) > 0 {
					read.holding = append(read.holding, variable)
				}
				for _, name := range w.initializerLookups(variable) {
					read.operations = append(read.operations, ownerEdge{
						what: "the lookup " + name, at: w.graph.line(fn.source, node), in: fn.name,
						rule: ownerRuleSource{value: store.OwnerRule(name)},
					})
				}
			}
		}
		return true
	})
	ast.Inspect(fn.body, func(node ast.Node) bool {
		if _, ok := node.(*ast.FuncLit); ok {
			return false
		}
		expression, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		text, ok := literalText(expression, fn.pkg, w.graph.constants)
		if !ok {
			return true
		}
		for _, name := range w.lookupsIn(text) {
			read.operations = append(read.operations, ownerEdge{
				what: "the lookup " + name, at: w.graph.line(fn.source, expression), in: fn.name,
				rule: ownerRuleSource{value: store.OwnerRule(name)},
			})
		}
		return false
	})
	for _, handed := range w.handedLookups(fn.body, fn.pkg) {
		read.operations = append(read.operations, ownerEdge{
			what: "the lookup " + handed.name, at: w.graph.line(fn.source, handed.at), in: fn.name,
			rule: ownerRuleSource{value: store.OwnerRule(handed.name)},
		})
	}
	return read
}

// helperSites is the site of every call of the three helpers in the module, but their own calls
// of each other inside package store, by site.
func (w *ownerEdgeWalk) helperSites() []string {
	var sites []string
	for _, fn := range w.graph.functions {
		if inOwnerHelper(fn.name) {
			continue
		}
		for _, call := range ownCalls(fn) {
			if named := calledFunction(w.graph, call); ownerHelper(named) {
				sites = append(sites, ownerEdge{what: functionName(named), at: w.graph.line(fn.source, call), in: fn.name}.site())
			}
		}
	}
	slices.Sort(sites)
	return slices.Compact(sites)
}

// ruleArgument is the rule a call of helper names: the argument at the helper's parameter of type
// store.OwnerRule, or, where the helper has none, why no rule is read.
func (w *ownerEdgeWalk) ruleArgument(helper *types.Func, call *ast.CallExpr) ownerRuleSource {
	parameters := helper.Signature().Params()
	for index := range parameters.Len() {
		if !isOwnerRule(parameters.At(index).Type()) {
			continue
		}
		if index >= len(call.Args) {
			return ownerRuleSource{why: "the call passes no argument at " + functionName(helper) + "'s rule"}
		}
		return w.ruleOf(call.Args[index])
	}
	return ownerRuleSource{why: functionName(helper) + " takes no rule"}
}

// ruleOf is the rule argument names: a store.OwnerRule constant's value, or a parameter or
// variable of that type, which the caller's binding resolves (ownerBindings.resolve).
func (w *ownerEdgeWalk) ruleOf(argument ast.Expr) ownerRuleSource {
	var object types.Object
	switch named := ast.Unparen(argument).(type) {
	case *ast.Ident:
		object = w.graph.info.Uses[named]
	case *ast.SelectorExpr:
		object = w.graph.info.Uses[named.Sel]
	}
	switch object := object.(type) {
	case *types.Const:
		if isOwnerRule(object.Type()) && object.Val().Kind() == constant.String {
			return ownerRuleSource{value: store.OwnerRule(constant.StringVal(object.Val()))}
		}
	case *types.Var:
		if isOwnerRule(object.Type()) {
			return ownerRuleSource{param: object}
		}
	}
	return ownerRuleSource{why: "the walk reads no rule from " + types.ExprString(argument) +
		": name a store.OwnerRule constant, or pass one through a parameter of type store.OwnerRule"}
}

// bind is the rule each parameter of type store.OwnerRule of target is bound to by call, made in
// a function whose own parameters bound binds; nil for a target that takes none.
func (w *ownerEdgeWalk) bind(target *lockFunction, call *ast.CallExpr, bound ownerBindings) ownerBindings {
	object := w.objects[target]
	if object == nil {
		return nil
	}
	var bindings ownerBindings
	parameters := object.Signature().Params()
	for index := range parameters.Len() {
		if !isOwnerRule(parameters.At(index).Type()) {
			continue
		}
		if bindings == nil {
			bindings = ownerBindings{}
		}
		if index < len(call.Args) {
			bindings[parameters.At(index)] = bound.resolve(w.ruleOf(call.Args[index]))
		} else {
			bindings[parameters.At(index)] = ownerRuleSource{why: "the call at " + types.ExprString(call.Fun) + " passes no rule"}
		}
	}
	return bindings
}

// resolve is source with its parameter bound: the rule bound names, or why none is read where
// nothing the walk followed binds it.
func (bound ownerBindings) resolve(source ownerRuleSource) ownerRuleSource {
	if source.param == nil {
		return source
	}
	if rule, ok := bound[source.param]; ok {
		return rule
	}
	return ownerRuleSource{why: "its rule is " + source.param.Name() + ", which no call the walk followed binds"}
}

// key is bound as a visit of the walk tells two bindings apart: empty for none.
func (bound ownerBindings) key() string {
	if len(bound) == 0 {
		return ""
	}
	var parts []string
	for parameter, rule := range bound {
		parts = append(parts, fmt.Sprintf("%d=%s\x00%s", parameter.Pos(), rule.value, rule.why))
	}
	slices.Sort(parts)
	return strings.Join(parts, "\x01")
}

// calledFunction is the function or method call names, or nil for a call through a value, a
// conversion or anything else the type information does not resolve to a function.
func calledFunction(graph *lockGraph, call *ast.CallExpr) *types.Func {
	fun := ast.Unparen(call.Fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = generic.X
	case *ast.IndexListExpr:
		fun = generic.X
	}
	var object types.Object
	switch fun := fun.(type) {
	case *ast.Ident:
		object = graph.info.Uses[fun]
	case *ast.SelectorExpr:
		if selection, ok := graph.info.Selections[fun]; ok {
			object = selection.Obj()
		} else {
			object = graph.info.Uses[fun.Sel]
		}
	}
	fn, ok := object.(*types.Func)
	if !ok || fn.Pkg() == nil {
		return nil
	}
	return fn.Origin()
}

// ownerHelpers are the three functions of package store that run an owner operation.
var ownerHelpers = []string{"AsOwner", "AsOwnerIn", "QueueAsOwner"}

// ownerHelper reports whether fn is one of ownerHelpers.
func ownerHelper(fn *types.Func) bool {
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == storePackagePath && fn.Signature().Recv() == nil &&
		slices.Contains(ownerHelpers, fn.Name())
}

// inOwnerHelper reports whether the graph's function name is one of ownerHelpers or a literal in
// one: AsOwnerIn runs the rule it is handed through AsOwner, which is no call of its own.
func inOwnerHelper(name string) bool {
	for _, helper := range ownerHelpers {
		if name == "store."+helper || strings.HasSuffix(name, " in store."+helper) {
			return true
		}
	}
	return false
}

// isOwnerRule reports whether t is store.OwnerRule.
func isOwnerRule(t types.Type) bool {
	named, ok := t.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == storePackagePath && named.Obj().Name() == "OwnerRule"
}
