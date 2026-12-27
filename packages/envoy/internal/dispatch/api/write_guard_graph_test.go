//go:build !race

package api

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"iter"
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
	guardRegistry = guardStore + "/advisorystore"
	guardPGX      = "github.com/jackc/pgx/v5"
)

type guardSite struct{ pkg, function string }

func (fn *lockFunction) guardSite() guardSite {
	return guardSite{strings.TrimPrefix(fn.path, guardDispatch), strings.TrimPrefix(fn.site, fn.pkg+".")}
}

func (s *writeGuardGraph) undeclared(sites iter.Seq[guardSite]) []guardSite {
	declared := map[guardSite]bool{}
	for _, fn := range s.functions {
		if !s.testPackages[fn.path] {
			declared[fn.guardSite()] = true
		}
	}
	for _, source := range s.sources {
		if !s.testPackages[source.importPath] {
			s.declareFunctionFields(source, declared)
		}
	}
	var out []guardSite
	for site := range sites {
		if !declared[site] {
			out = append(out, site)
		}
	}
	slices.SortFunc(out, func(a, b guardSite) int {
		return cmp.Or(strings.Compare(a.pkg, b.pkg), strings.Compare(a.function, b.function))
	})
	return out
}

// declareFunctionFields adds to declared the site fieldSite gives each field of a struct type that
// source declares and that holds a function.
func (s *writeGuardGraph) declareFunctionFields(source moduleSource, declared map[guardSite]bool) {
	pkg := strings.TrimPrefix(source.importPath, guardDispatch)
	ast.Inspect(source.file, func(n ast.Node) bool {
		spec, ok := n.(*ast.TypeSpec)
		if !ok {
			return true
		}
		structure, ok := spec.Type.(*ast.StructType)
		if !ok {
			return true
		}
		for _, field := range structure.Fields.List {
			if _, holdsFunction := s.info.TypeOf(field.Type).Underlying().(*types.Signature); !holdsFunction {
				continue
			}
			for _, name := range field.Names {
				declared[guardSite{pkg, spec.Name.Name + "." + name.Name}] = true
			}
		}
		return true
	})
}

func (s *writeGuardGraph) refuseUndeclared(t *testing.T, table string, sites iter.Seq[guardSite]) {
	t.Helper()
	for _, site := range s.undeclared(sites) {
		t.Errorf("%s names %s.%s, which no code declares as a function or as a field that holds one: delete the entry, or read what took its place and name that", table, site.pkg, site.function)
	}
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

type guardArgument struct {
	guardCall
	value  ast.Expr
	result *guardResult
}

type writeGuardGraph struct {
	*lockGraph
	calls             map[*lockFunction][]*ast.CallExpr
	callers           map[*lockFunction][]*ast.CallExpr
	values            map[*types.Var][]ast.Expr
	incoming          map[*types.Var][]guardArgument
	batches           map[*types.Var][]*ast.CallExpr
	queuedCallbacks   map[*ast.CallExpr][]ast.Expr
	results           map[*types.Var][]guardResult
	allReturns        map[*lockFunction][]*ast.ReturnStmt
	begunOn           map[*types.Var][]guardBegin
	takeOpaque        map[*types.Var]bool
	spans             []guardSpan
	files             []guardFile
	valuedFunctions   map[*types.Func]bool
	judgedAtCallers   map[*types.Var]bool
	flowsMu           *sync.Mutex
	flows             map[*lockFunction]*cfg.CFG
	sourceUses        map[types.Object][]*ast.Ident
	sourceInvocations map[*ast.Ident]*ast.CallExpr
	sourcePasses      map[*ast.Ident][]*types.Var
	sourceChecks      *rawSourceCounters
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
	return makeWriteGuardGraph(graph), nil
}

func makeWriteGuardGraph(graph *lockGraph) *writeGuardGraph {
	s := &writeGuardGraph{
		lockGraph:       graph,
		calls:           map[*lockFunction][]*ast.CallExpr{},
		callers:         map[*lockFunction][]*ast.CallExpr{},
		values:          map[*types.Var][]ast.Expr{},
		incoming:        map[*types.Var][]guardArgument{},
		flowsMu:         &sync.Mutex{},
		flows:           map[*lockFunction]*cfg.CFG{},
		batches:         map[*types.Var][]*ast.CallExpr{},
		queuedCallbacks: map[*ast.CallExpr][]ast.Expr{},
		results:         map[*types.Var][]guardResult{},
		allReturns:      map[*lockFunction][]*ast.ReturnStmt{},
		begunOn:         map[*types.Var][]guardBegin{},
		takeOpaque:      map[*types.Var]bool{},
		sourceChecks:    &rawSourceCounters{},
	}
	changesOptions := func(targets ...ast.Expr) {
		for _, target := range targets {
			if field, ok := ast.Unparen(target).(*ast.SelectorExpr); ok && guardType(s.info.TypeOf(field.X)) == guardPGX+".TxOptions" {
				if v := s.variable(field.X); v != nil {
					s.takeOpaque[v] = true
				}
			}
		}
	}
	for _, source := range s.sources {
		if s.testPackages[source.importPath] {
			continue
		}
		ast.Inspect(source.file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.RangeStmt:
				changesOptions(n.Key, n.Value)
				if v := s.variable(n.Key); v != nil {
					s.takeOpaque[v] = true
				}
				if v := s.variable(n.Value); v != nil {
					s.takeOpaque[v] = true
				}
			case *ast.UnaryExpr:
				if n.Op == token.AND {
					if v := s.variable(n.X); v != nil {
						s.takeOpaque[v] = true
					}
				}
			case *ast.AssignStmt:
				changesOptions(n.Lhs...)
				if len(n.Lhs) == len(n.Rhs) {
					for i, lhs := range n.Lhs {
						s.bind(lhs, n.Rhs[i])
					}
					for i, lhs := range n.Lhs {
						s.addBatchCallbacks(s.receiver(lhs), n.Rhs[i:i+1])
					}
				} else if len(n.Rhs) == 1 {
					if assertion, ok := ast.Unparen(n.Rhs[0]).(*ast.TypeAssertExpr); ok && len(n.Lhs) == 2 {
						s.bind(n.Lhs[0], assertion.X)
					} else if _, call := ast.Unparen(n.Rhs[0]).(*ast.CallExpr); !call {
						for _, lhs := range n.Lhs {
							if v := s.variable(lhs); v != nil {
								s.takeOpaque[v] = true
							}
						}
					}
				}
			case *ast.ValueSpec:
				if len(n.Names) == len(n.Values) {
					for i, lhs := range n.Names {
						s.bind(lhs, n.Values[i])
					}
				} else if len(n.Values) == 1 {
					if assertion, ok := ast.Unparen(n.Values[0]).(*ast.TypeAssertExpr); ok && len(n.Names) == 2 {
						s.bind(n.Names[0], assertion.X)
					} else if _, call := ast.Unparen(n.Values[0]).(*ast.CallExpr); !call {
						for _, lhs := range n.Names {
							if v := s.variable(lhs); v != nil {
								s.takeOpaque[v] = true
							}
						}
					}
				}
			case *ast.KeyValueExpr:
				s.bind(n.Key, n.Value)
			case *ast.CompositeLit:
				s.bindFields(n)
			case *ast.CallExpr:
				if s.info.Types[n.Fun].IsType() {
					typ := s.info.TypeOf(n)
					if typ != nil {
						if pointer, ok := types.Unalias(typ).(*types.Pointer); ok {
							typ = pointer.Elem()
						}
						if fields, ok := typ.Underlying().(*types.Struct); ok {
							for field := range fields.Fields() {
								s.takeOpaque[field.Origin()] = true
							}
						}
					}
				}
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
	s.walkRawBindings(func(_ moduleSource, v *types.Var, result guardResult) {
		s.results[v] = append(s.results[v], result)
	}, func(_ *lockFunction, call *ast.CallExpr, body *lockFunction, receiver ast.Expr) {
		if body.sig != nil && body.sig.Params().Len() > 0 {
			tx := body.sig.Params().At(0)
			s.begunOn[tx] = append(s.begunOn[tx], guardBegin{call, receiver})
		}
	})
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
			args := call.Args
			var tuple *ast.CallExpr
			var results *types.Tuple
			if len(args) == 1 {
				tuple, _ = ast.Unparen(args[0]).(*ast.CallExpr)
				results, _ = s.info.TypeOf(args[0]).(*types.Tuple)
			}
			offset := s.argumentOffset(call)
			for _, callee := range s.direct(call) {
				if callee.sig == nil {
					continue
				}
				s.callers[callee] = append(s.callers[callee], call)
				params := callee.sig.Params()
				if tuple != nil && results != nil {
					for i := offset; i < results.Len() && i-offset < params.Len(); i++ {
						param := params.At(i - offset)
						s.incoming[param] = append(s.incoming[param], guardArgument{guardCall{fn, call}, nil, &guardResult{tuple, i}})
					}
					continue
				}
				for i, arg := range args[offset:] {
					if i >= params.Len() {
						break
					}
					s.incoming[params.At(i)] = append(s.incoming[params.At(i)], guardArgument{guardCall{fn, call}, arg, nil})
				}
			}
		}
	}
	s.spans, s.files = spansOf(s.lockGraph), filesOf(s.sources)
	s.valuedFunctions = s.functionsUsedAsValues()
	s.indexSourceFunctionUses()
	s.judgedAtCallers = s.paramsJudgedAtCallers()
	return s
}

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
			if arg.value != nil {
				calls = append(calls, s.batchQueries(arg.value, seen)...)
			}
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
