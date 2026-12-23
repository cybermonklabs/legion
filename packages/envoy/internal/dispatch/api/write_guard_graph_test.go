//go:build !race

package api

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/tools/go/cfg"
)

const (
	guardModule   = "github.com/sjawhar/envoy/"
	guardDispatch = guardModule + "internal/dispatch/"
	guardServer   = guardModule + "cmd/dispatch"
	guardFixtures = guardDispatch + "api/testdata/writeguards"
	guardStore    = guardDispatch + "store"
	guardPGX      = "github.com/jackc/pgx/v5"
)

type guardSite struct{ pkg, function string }

func (fn *lockFunction) guardSite() guardSite {
	return guardSite{strings.TrimPrefix(fn.path, guardDispatch), strings.TrimPrefix(fn.site, fn.pkg+".")}
}

type guardDiagnostic struct {
	fn  *lockFunction
	at  ast.Node
	why string
}

func (s *writeGuardGraph) report(t *testing.T, diagnostics []guardDiagnostic) {
	t.Helper()
	var lines []string
	for _, d := range diagnostics {
		lines = append(lines, fmt.Sprintf("%s: %s: %s", s.line(d.fn.source, d.at), d.fn.site, d.why))
	}
	slices.Sort(lines)
	for _, line := range slices.Compact(lines) {
		t.Error(line)
	}
}

func assertGuardFinds(t *testing.T, diagnostics []guardDiagnostic, want ...string) {
	t.Helper()
	var found []string
	for _, d := range diagnostics {
		found = append(found, d.fn.site+": "+d.why)
	}
	for _, needle := range want {
		if !slices.ContainsFunc(found, func(s string) bool { return strings.Contains(s, needle) }) {
			t.Errorf("missed %q in %q", needle, found)
		}
	}
}

// serverFunctions is the code a guard reads: each function of Dispatch's packages and of the server
// package (guardServer), outside the guard fixtures, that keep accepts. It fails t where that holds
// no function of the server package as server code: none of them is kept, or the graph counts the
// package as test support, which each guard skips.
func (s *writeGuardGraph) serverFunctions(t *testing.T, keep func(*lockFunction) bool) []*lockFunction {
	t.Helper()
	var checked []*lockFunction
	for _, fn := range s.functions {
		if fn.path != guardFixtures && (strings.HasPrefix(fn.path, guardDispatch) || fn.path == guardServer) && keep(fn) {
			checked = append(checked, fn)
		}
	}
	if s.testPackages[guardServer] || !slices.ContainsFunc(checked, func(fn *lockFunction) bool { return fn.path == guardServer }) {
		t.Fatalf("the check reads no function of %s as server code", guardServer)
	}
	return checked
}

type guardCall struct {
	fn   *lockFunction
	expr *ast.CallExpr
}

// guardArgument is a value a call passes for a parameter: the argument itself, or, where the
// call's sole argument is a call with several results, as g in f(g()), that call (value) and its
// result that fills the parameter.
type guardArgument struct {
	guardCall
	value  ast.Expr
	result *guardResult
}

type writeGuardGraph struct {
	*lockGraph
	calls           map[*lockFunction][]*ast.CallExpr
	values          map[*types.Var][]ast.Expr
	incoming        map[*types.Var][]guardArgument
	batches         map[*types.Var][]*ast.CallExpr
	queuedCallbacks map[*ast.CallExpr][]ast.Expr
	// results are the calls whose results a tuple assignment gives each variable, allReturns
	// each function's return statements, and begunOn the begins whose callback transaction
	// each parameter is: the paths rawOrigin follows a raw value along beside values and incoming.
	// results and begunOn leave out the store package (exemptStore).
	results    map[*types.Var][]guardResult
	allReturns map[*lockFunction][]*ast.ReturnStmt
	begunOn    map[*types.Var][]guardBegin
	// spans are the functions' declarations in the order they start, which enclosingAt searches;
	// files the source files likewise, with their packages, which packageAt searches.
	spans []guardSpan
	files []guardFile
	// judgedAtCallers are the parameters of a raw type whose every argument the trace sees
	// (paramsJudgedAtCallers): rawOrigin judges each argument at its caller's source.
	judgedAtCallers map[*types.Var]bool
	// Parallel guards share control-flow graphs built on demand.
	flowsMu sync.Mutex
	flows   map[*lockFunction]*cfg.CFG
}

var sharedWriteGuardGraph = sync.OnceValues(buildWriteGuardGraph)

func newWriteGuardGraph(t *testing.T) *writeGuardGraph {
	t.Helper()
	graph, err := sharedWriteGuardGraph()
	if err != nil {
		t.Fatal(err)
	}
	return graph
}

func buildWriteGuardGraph() (*writeGuardGraph, error) {
	graph, err := sharedCopyLockGraph()
	if err != nil {
		return nil, err
	}
	s := &writeGuardGraph{
		lockGraph:       graph,
		calls:           map[*lockFunction][]*ast.CallExpr{},
		values:          map[*types.Var][]ast.Expr{},
		incoming:        map[*types.Var][]guardArgument{},
		flows:           map[*lockFunction]*cfg.CFG{},
		batches:         map[*types.Var][]*ast.CallExpr{},
		queuedCallbacks: map[*ast.CallExpr][]ast.Expr{},
		results:         map[*types.Var][]guardResult{},
		allReturns:      map[*lockFunction][]*ast.ReturnStmt{},
		begunOn:         map[*types.Var][]guardBegin{},
	}
	for _, source := range s.sources {
		if s.testPackages[source.importPath] {
			continue
		}
		inStore := exemptStore(source.importPath)
		ast.Inspect(source.file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				if len(n.Lhs) == len(n.Rhs) {
					for i, lhs := range n.Lhs {
						s.bind(lhs, n.Rhs[i])
					}
					for i, lhs := range n.Lhs {
						s.addBatchCallbacks(s.receiver(lhs), n.Rhs[i:i+1])
					}
				} else if !inStore {
					s.bindResults(n.Lhs, n.Rhs)
				}
			case *ast.ValueSpec:
				if len(n.Names) == len(n.Values) {
					for i, lhs := range n.Names {
						s.bind(lhs, n.Values[i])
					}
				} else if !inStore {
					names := make([]ast.Expr, len(n.Names))
					for i, name := range n.Names {
						names[i] = name
					}
					s.bindResults(names, n.Values)
				}
			case *ast.KeyValueExpr:
				s.bind(n.Key, n.Value)
			case *ast.CompositeLit:
				s.bindFields(n)
			}
			return true
		})
	}
	for _, fn := range s.functions {
		s.calls[fn] = ownCalls(fn)
		ast.Inspect(fn.body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				s.allReturns[fn] = append(s.allReturns[fn], n)
			}
			return true
		})
	}
	for _, fn := range s.functions {
		if s.testPackages[fn.path] {
			continue
		}
		for _, call := range s.calls[fn] {
			if method := s.called(call.Fun); guardMethod(method, guardPGX+".Batch", "Queue") {
				if batch := s.variable(s.receiver(call.Fun)); batch != nil {
					s.batches[batch] = append(s.batches[batch], call)
				}
			} else {
				s.addBatchCallbacks(s.receiver(call.Fun), call.Args)
			}
			for _, f := range s.symbols(call.Fun) {
				if receiver, _, callback := s.beginCall(call, f); callback && !exemptStore(fn.path) {
					for _, body := range s.bodies(call.Args[len(call.Args)-1]) {
						if body.sig != nil && body.sig.Params().Len() > 0 {
							tx := body.sig.Params().At(0)
							s.begunOn[tx] = append(s.begunOn[tx], guardBegin{call, receiver})
						}
					}
				}
			}
			args := call.Args[s.argumentOffset(call):]
			var tuple *ast.CallExpr
			var results *types.Tuple
			if len(args) == 1 {
				tuple, _ = ast.Unparen(args[0]).(*ast.CallExpr)
				results, _ = s.info.TypeOf(args[0]).(*types.Tuple)
			}
			for _, callee := range s.direct(call) {
				if callee.sig == nil {
					continue
				}
				params := callee.sig.Params()
				if tuple != nil && results != nil {
					for i := range min(results.Len(), params.Len()) {
						s.incoming[params.At(i)] = append(s.incoming[params.At(i)], guardArgument{guardCall{fn, call}, tuple, &guardResult{tuple, i}})
					}
					continue
				}
				for i, arg := range args {
					if i >= params.Len() {
						break
					}
					s.incoming[params.At(i)] = append(s.incoming[params.At(i)], guardArgument{guardCall{fn, call}, arg, nil})
				}
			}
		}
	}
	s.spans, s.files = spansOf(s.lockGraph), filesOf(s.sources)
	s.judgedAtCallers = s.paramsJudgedAtCallers()
	return s, nil
}

// bindFields binds each element a struct literal gives without a key to its field, as bind does a
// keyed one.
func (s *writeGuardGraph) bindFields(lit *ast.CompositeLit) {
	typ := s.info.TypeOf(lit)
	if typ == nil {
		return
	}
	if pointer, ok := typ.Underlying().(*types.Pointer); ok {
		typ = pointer.Elem()
	}
	fields, ok := typ.Underlying().(*types.Struct)
	if !ok {
		return
	}
	for i, element := range lit.Elts {
		if _, keyed := element.(*ast.KeyValueExpr); keyed || i >= fields.NumFields() {
			return
		}
		field := fields.Field(i).Origin()
		s.values[field] = append(s.values[field], element)
	}
}

func (s *writeGuardGraph) bind(lhs, rhs ast.Expr) {
	if v := s.variable(lhs); v != nil {
		s.values[v] = append(s.values[v], rhs)
	}
}

func guardUnwrap(e ast.Expr) ast.Expr {
	switch e := ast.Unparen(e).(type) {
	case *ast.IndexExpr:
		return ast.Unparen(e.X)
	case *ast.IndexListExpr:
		return ast.Unparen(e.X)
	default:
		return e
	}
}

func (s *writeGuardGraph) object(e ast.Expr) types.Object {
	switch e := guardUnwrap(e).(type) {
	case *ast.Ident:
		return s.info.ObjectOf(e)
	case *ast.SelectorExpr:
		if sel := s.info.Selections[e]; sel != nil {
			return sel.Obj()
		}
		return s.info.Uses[e.Sel]
	}
	return nil
}

func (s *writeGuardGraph) variable(e ast.Expr) *types.Var {
	v, _ := s.object(e).(*types.Var)
	if v == nil {
		return nil
	}
	return v.Origin()
}

func (s *writeGuardGraph) called(e ast.Expr) *types.Func {
	f, _ := s.object(e).(*types.Func)
	return f
}

func (s *writeGuardGraph) receiver(e ast.Expr) ast.Expr {
	if sel, ok := guardUnwrap(e).(*ast.SelectorExpr); ok && s.info.Selections[sel] != nil {
		return sel.X
	}
	return nil
}

func (s *writeGuardGraph) argumentOffset(call *ast.CallExpr) int {
	if sel, ok := guardUnwrap(call.Fun).(*ast.SelectorExpr); ok {
		if selection := s.info.Selections[sel]; selection != nil && selection.Kind() == types.MethodExpr && len(call.Args) != 0 {
			return 1
		}
	}
	return 0
}

// callReceiver is the value call's method runs on: the value its selector selects the method of,
// or a method expression's first argument.
func (s *writeGuardGraph) callReceiver(call *ast.CallExpr) ast.Expr {
	if s.argumentOffset(call) == 1 {
		return call.Args[0]
	}
	return s.receiver(call.Fun)
}

func guardType(t types.Type) string {
	if t == nil {
		return ""
	}
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	if n, ok := t.(*types.Named); ok && n.Obj().Pkg() != nil {
		return n.Obj().Pkg().Path() + "." + n.Obj().Name()
	}
	return ""
}

func guardReceiver(fn *types.Func) string {
	if fn != nil && fn.Signature().Recv() != nil {
		return guardType(fn.Signature().Recv().Type())
	}
	return ""
}

func guardMethod(fn *types.Func, typ, name string) bool {
	return fn != nil && fn.Name() == name && guardReceiver(fn) == typ
}

func guardPackage(fn *types.Func) string {
	if fn == nil || fn.Pkg() == nil {
		return ""
	}
	return fn.Pkg().Path()
}

// Each value follows all its assignments. This also preserves driver and standard-library
// function values, whose declarations have no source body in the graph.
func (s *writeGuardGraph) functionValues(e ast.Expr, visit func(ast.Expr, *types.Func)) {
	seen := map[*types.Var]bool{}
	seenReturns := map[*ast.CallExpr]bool{}
	var follow func(ast.Expr)
	follow = func(e ast.Expr) {
		if v := s.variable(e); v != nil {
			if seen[v] {
				return
			}
			seen[v] = true
			for _, value := range s.values[v] {
				follow(value)
			}
			return
		}
		if call, ok := ast.Unparen(e).(*ast.CallExpr); ok && s.functionTyped(s.info.TypeOf(call)) {
			if seenReturns[call] {
				return
			}
			seenReturns[call] = true
			if tv := s.info.Types[call.Fun]; tv.IsType() && len(call.Args) == 1 {
				follow(call.Args[0])
				return
			}
			for _, factory := range s.direct(call) {
				if factory.sig == nil || factory.sig.Results().Len() != 1 || !s.functionTyped(factory.sig.Results().At(0).Type()) {
					continue
				}
				for _, ret := range s.allReturns[factory] {
					for _, value := range ret.Results {
						follow(value)
					}
				}
			}
			return
		}
		visit(e, s.called(e))
	}
	follow(e)
}

func (s *writeGuardGraph) functionTyped(t types.Type) bool {
	if t == nil {
		return false
	}
	_, ok := t.Underlying().(*types.Signature)
	return ok
}

func (s *writeGuardGraph) symbols(e ast.Expr) []*types.Func {
	var result []*types.Func
	s.functionValues(e, func(_ ast.Expr, f *types.Func) {
		if f != nil && !slices.Contains(result, f) {
			result = append(result, f)
		}
	})
	return result
}

func (s *writeGuardGraph) bodies(e ast.Expr) []*lockFunction {
	var result []*lockFunction
	s.functionValues(e, func(expr ast.Expr, f *types.Func) {
		if f != nil {
			if receiver := s.receiver(expr); receiver != nil {
				result = append(result, s.funcTargetsAt(f, s.info.TypeOf(receiver))...)
			} else {
				result = append(result, s.funcTargets(f)...)
			}
		} else if lit, ok := ast.Unparen(expr).(*ast.FuncLit); ok {
			result = append(result, s.literal(lit)...)
		}
	})
	return result
}

func (s *writeGuardGraph) direct(call *ast.CallExpr) []*lockFunction { return s.bodies(call.Fun) }

func (s *writeGuardGraph) callees(call *ast.CallExpr) []*lockFunction {
	out := slices.DeleteFunc(s.direct(call), func(fn *lockFunction) bool {
		// Effects of these adapters belong at the call that runs the SQL. Following the
		// store's adapters into the driver would count shared-pool writes as separate ones.
		if fn.sig == nil || fn.sig.Recv() == nil {
			return false
		}
		switch guardType(fn.sig.Recv().Type()) {
		case sharedPool, guardStore + ".classedTx", guardStore + ".savepoint", guardStore + ".RawPool":
			switch fn.site[strings.LastIndex(fn.site, ".")+1:] {
			case "Exec", "Query", "QueryRow", "SendBatch", "CopyFrom":
				return true
			}
		}
		return false
	})
	if guardReceiver(s.called(call.Fun)) == guardPGX+".QueuedQuery" {
		return out
	}
	for _, argument := range call.Args {
		out = append(out, s.bodies(argument)...)
	}
	if f := s.called(call.Fun); f != nil && f.Name() == "SendBatch" {
		args := call.Args[s.argumentOffset(call):]
		if len(args) < 2 {
			return out
		}
		// pgx starts these callbacks while the batch results are consumed, not at Queue.
		for _, queued := range s.batchQueries(args[1], map[*types.Var]bool{}) {
			for _, value := range s.queuedCallbacks[queued] {
				out = append(out, s.bodies(value)...)
			}
		}
	}
	return out
}

func (s *writeGuardGraph) addBatchCallbacks(receiver ast.Expr, callbacks []ast.Expr) {
	if guardType(s.info.TypeOf(receiver)) != guardPGX+".QueuedQuery" {
		return
	}
	add := func(e ast.Expr) {
		if queued, ok := ast.Unparen(e).(*ast.CallExpr); ok && guardMethod(s.called(queued.Fun), guardPGX+".Batch", "Queue") {
			s.queuedCallbacks[queued] = append(s.queuedCallbacks[queued], callbacks...)
		}
	}
	add(receiver)
	for _, value := range s.values[s.variable(receiver)] {
		add(value)
	}
}

func (s *writeGuardGraph) batchQueries(expr ast.Expr, seen map[*types.Var]bool) []*ast.CallExpr {
	if addr, ok := ast.Unparen(expr).(*ast.UnaryExpr); ok && addr.Op == token.AND {
		return s.batchQueries(addr.X, seen)
	}
	var calls []*ast.CallExpr
	if v := s.variable(expr); v != nil && !seen[v] {
		seen[v] = true
		calls = append(calls, s.batches[v]...)
		for _, value := range s.values[v] {
			calls = append(calls, s.batchQueries(value, seen)...)
		}
		for _, arg := range s.incoming[v] {
			calls = append(calls, s.batchQueries(arg.value, seen)...)
		}
	}
	return calls
}

func (s *writeGuardGraph) flow(fn *lockFunction) *cfg.CFG {
	s.flowsMu.Lock()
	cached := s.flows[fn]
	s.flowsMu.Unlock()
	if cached != nil {
		return cached
	}
	flow := cfg.New(fn.body, func(call *ast.CallExpr) bool {
		fn := s.called(call.Fun)
		return !(guardPackage(fn) == "os" && fn.Name() == "Exit") && s.object(call.Fun) != types.Universe.Lookup("panic")
	})
	s.flowsMu.Lock()
	defer s.flowsMu.Unlock()
	if cached := s.flows[fn]; cached != nil {
		return cached
	}
	s.flows[fn] = flow
	return flow
}

// guardDescend visits each call after its receiver and arguments, without executing a closure
// merely because it is declared. Its body is visited through the call graph instead.
func guardDescend(n ast.Node, visit func(*ast.CallExpr)) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			guardDescend(n.Fun, visit)
			for _, arg := range n.Args {
				guardDescend(arg, visit)
			}
			visit(n)
			return false
		}
		return true
	})
}

func writeRouteRoots(t *testing.T, s *writeGuardGraph) []*lockFunction {
	t.Helper()
	var roots []*lockFunction
	for _, row := range tableRowsInSource(t, s.lockGraph) {
		if slices.ContainsFunc(row.names, func(route string) bool {
			method, _, _ := strings.Cut(route, " ")
			switch method {
			case "POST", "PATCH", "PUT", "DELETE":
				return true
			}
			return false
		}) {
			roots = append(roots, s.bodies(row.handler)...)
		}
	}
	// Read the additional mounts from the router's calls to WrapWriteMount, including logout
	// and the any-method GitHub proxy. The table cannot account for those mounts.
	mount := s.named["routes.mount"]
	if mount == nil {
		t.Fatal("cannot find routes.mount for write mounts outside the route table")
	}
	for _, call := range s.calls[mount] {
		field := s.variable(call.Fun)
		if field == nil || field.Name() != "WrapWriteMount" || guardType(s.info.TypeOf(s.receiver(call.Fun))) != guardDispatch+"api.Background" {
			continue
		}
		var handlers []*lockFunction
		if len(call.Args) == 3 {
			handlers = s.bodies(call.Args[2])
			if wrap, ok := ast.Unparen(call.Args[2]).(*ast.CallExpr); ok && len(wrap.Args) > 0 &&
				guardPackage(s.called(wrap.Fun)) == guardDispatch+"api" && s.called(wrap.Fun).Name() == "TagGitHubCalls" {
				handlers = s.bodies(wrap.Args[len(wrap.Args)-1])
			}
		}
		if len(handlers) == 0 {
			t.Errorf("%s: cannot read handler of WrapWriteMount", s.line(mount.source, call))
		}
		roots = append(roots, handlers...)
	}
	if !slices.Contains(roots, s.named["routes.router.authLogout"]) {
		t.Error("the write route inventory missed logout")
	}
	if !slices.Contains(roots, s.named["routes.router.apiGithubRest"]) {
		t.Error("the write route inventory missed the GitHub proxy")
	}
	return roots
}

func (s *writeGuardGraph) walk(roots []*lockFunction, next func(*lockFunction, *ast.CallExpr) []*lockFunction) map[*lockFunction]bool {
	seen := map[*lockFunction]bool{}
	var walk func(*lockFunction)
	walk = func(fn *lockFunction) {
		if fn == nil || seen[fn] {
			return
		}
		seen[fn] = true
		for _, call := range s.calls[fn] {
			for _, callee := range next(fn, call) {
				walk(callee)
			}
		}
	}
	for _, fn := range roots {
		walk(fn)
	}
	return seen
}

func (s *writeGuardGraph) fixtureFunctions() []*lockFunction {
	return slices.DeleteFunc(slices.Collect(maps.Keys(s.calls)), func(fn *lockFunction) bool { return fn.path != guardFixtures })
}

func (s *writeGuardGraph) text(e ast.Expr) (string, bool) {
	if value := s.info.Types[e].Value; value != nil && value.Kind() == constant.String {
		return constant.StringVal(value), true
	}
	return "", false
}
