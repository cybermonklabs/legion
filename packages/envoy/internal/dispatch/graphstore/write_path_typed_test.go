package graphstore

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/callgraph/vta"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// The callback and type flow of the scan is a typed call graph. go/packages loads
// packages/envoy, go/ssa builds each function, and callgraph/vta refines a CHA
// call graph by the static types and function values that flow through the
// program. Passing VTA no initial graph makes it build that CHA graph itself, on
// demand.
//
// Dependency bodies preserve callback invocation evidence. Each function is
// summarised once, over facts that name no caller (write_path_invocations_test.go),
// and a summary is applied at each call with that call's own facts; merely
// passing or returning a function adds no call edge. The resolver also records
// the runtime's AfterFunc and AddCleanup invocation contracts, whose handoffs
// have no Go call edge, and treats a body Go cannot read that takes a function
// or an unsafe pointer as one that may invoke it.
//
// Go's internal rule is an import-path boundary, not a module boundary: child
// modules under github.com/sjawhar/envoy may import it. All repository modules
// remain in the source scan; files the typed load does not compile use source
// declarations for call targets and SQL values.

// mapTypedCalls holds what the call graph says about repository call sites. It
// names source functions by their syntax, because the scan's own functions are
// created from the same syntax afterwards.
type mapTypedCalls struct {
	files map[string]*mapTypedFile
	// callees are the source functions each call may run.
	callees map[*ast.CallExpr][]ast.Node
	// invoked are repository functions a dependency actually invokes at a call.
	invoked map[*ast.CallExpr][]ast.Node
	// effects are actual called-parameter leaves, applied by the source layer
	// under the same per-call environment as its SQL table arguments.
	effects map[*ast.CallExpr][]mapTypedEffect
	known   map[*ast.CallExpr]bool
	// dispatch calls need their callee/receiver and arguments bound together.
	// The source layer evaluates the original call, not a callback value with
	// its arguments discarded.
	dispatch map[*ast.CallExpr]bool
	// roots and their child invocations contain AST-only proofs of one
	// application each. A source environment never retains an SSA value.
	roots map[*ast.CallExpr][]*mapTypedCall
	// graph holds each source function that may reach a graph writer.
	graph map[ast.Node]bool
	// graphAt holds each call that may reach a writer, through a callee or a
	// dependency invocation; writerAt each call that may call one itself.
	graphAt, writerAt map[*ast.CallExpr]bool
	// failures name each writer the graph shows called where no repository
	// call site holds the call, and each unknown fact the resolver met.
	failures []error
	// counts are the resolver's measurements, which the diagnostic reports.
	counts mapResolverCounts
	// initializations hold, by package path, what each package initializer
	// does when it runs: no repository call site holds its call.
	initializations map[string]*mapTypedInitialization
}

// mapTypedInitialization is a package initializer's settled execution: the
// repository functions it invokes, by syntax, and whether it writes. No
// source context holds an initializer's application, so one that writes or
// is open fails instead where any repository function it can reach selects
// work (mapInitializerReach, mapSelectsWork).
type mapTypedInitialization struct {
	writes, closed bool
	invoked        []ast.Node
}

type mapTypedFile struct {
	syntax *ast.File
	info   *types.Info
}

type mapTypedEffect struct {
	value    ast.Expr
	elements bool
}

type mapTypedCall struct {
	closed, writes, skipped bool
	invocations             []*mapTypedInvocation
}

type mapTypedInvocation struct {
	function       ast.Node
	closed, writes bool
	calls          map[*ast.CallExpr]*mapTypedCall
}

// mapLoadPackages loads packages/envoy as the test's own go command would, in
// its workspace and environment. Its files are parsed under their repository
// paths with object resolution, which the scan's source reader uses; a
// dependency's file keeps its absolute name. With dependencyBodies false a
// dependency comes from export data, which a planted fixture needs no more of.
func mapLoadPackages(root string, positions *token.FileSet, dependencyBodies bool) ([]*packages.Package, error) {
	mode := packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
		packages.NeedTypes | packages.NeedTypesInfo | packages.NeedSyntax | packages.NeedTypesSizes
	if dependencyBodies {
		mode |= packages.NeedDeps
	}
	config := &packages.Config{
		Mode: mode, Dir: filepath.Join(root, "packages", "envoy"), Fset: positions,
		ParseFile: func(positions *token.FileSet, filename string, source []byte) (*ast.File, error) {
			if relative, err := repositoryPath(root, filename); err == nil && strings.HasPrefix(relative, "packages/envoy/") {
				return parser.ParseFile(positions, relative, source, 0)
			}
			return parser.ParseFile(positions, filename, source, parser.SkipObjectResolution)
		},
	}
	return packages.Load(config, "./...")
}

// newMapTypedCalls builds the call graph of pkgs and their dependencies. A file
// whose name is relative is a repository file, as mapLoadPackages names it.
// phase, when set, is called at the end of the program and summary phases with
// what each built, while it is still reachable.
func newMapTypedCalls(pkgs []*packages.Package, writers map[string]bool, phase func(string, ...any)) (*mapTypedCalls, error) {
	typed := &mapTypedCalls{
		files: map[string]*mapTypedFile{}, callees: map[*ast.CallExpr][]ast.Node{},
		invoked: map[*ast.CallExpr][]ast.Node{}, graph: map[ast.Node]bool{},
		graphAt: map[*ast.CallExpr]bool{}, writerAt: map[*ast.CallExpr]bool{},
		effects: map[*ast.CallExpr][]mapTypedEffect{}, known: map[*ast.CallExpr]bool{},
		dispatch: map[*ast.CallExpr]bool{}, roots: map[*ast.CallExpr][]*mapTypedCall{},
		initializations: map[string]*mapTypedInitialization{},
	}
	lparens := map[token.Pos]*ast.CallExpr{}
	parameterNames := map[token.Pos]*ast.Ident{}
	parameters := func(fields *ast.FieldList) {
		if fields != nil {
			for _, field := range fields.List {
				for _, name := range field.Names {
					parameterNames[name.Pos()] = name
				}
			}
		}
	}
	var problems []string
	var infos []*types.Info
	var built []*packages.Package
	repositoryPackages := map[*types.Package]bool{}
	packages.Visit(pkgs, nil, func(pkg *packages.Package) {
		for _, problem := range pkg.Errors {
			problems = append(problems, problem.Error())
		}
		// A dependency loaded without NeedDeps is a placeholder that holds only its ID.
		if pkg.Types == nil {
			return
		}
		built = append(built, pkg)
		repository := false
		for _, file := range pkg.Syntax {
			name := pkg.Fset.File(file.Pos()).Name()
			if filepath.IsAbs(name) {
				continue
			}
			repository = true
			typed.files[name] = &mapTypedFile{syntax: file, info: pkg.TypesInfo}
			ast.Inspect(file, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					lparens[call.Lparen] = call
				}
				switch syntax := node.(type) {
				case *ast.FuncDecl:
					parameters(syntax.Type.Params)
					parameters(syntax.Recv)
				case *ast.FuncLit:
					parameters(syntax.Type.Params)
				}
				return true
			})
		}
		if repository {
			infos = append(infos, pkg.TypesInfo)
			repositoryPackages[pkg.Types] = true
		}
	})
	if len(problems) > 0 {
		return nil, fmt.Errorf("type-check the call graph's packages: %s", strings.Join(problems, "; "))
	}
	// A repository whose paths the go command names differently would leave every
	// file untyped; that is a fault, not a scan by name.
	if len(built) == 0 || len(typed.files) == 0 {
		return nil, fmt.Errorf("the call graph loaded no repository file")
	}
	positions := built[0].Fset
	program := ssa.NewProgram(positions, ssa.InstantiateGenerics)
	created := map[*types.Package]bool{}
	for _, pkg := range built {
		created[pkg.Types] = true
		compiled := program.CreatePackage(pkg.Types, pkg.Syntax, pkg.TypesInfo, true)
		if repositoryPackages[pkg.Types] {
			compiled.SetDebugMode(true)
		}
	}
	// A package that export data supplies has members and no bodies.
	var createImports func([]*types.Package)
	createImports = func(imports []*types.Package) {
		for _, imported := range imports {
			if !created[imported] {
				created[imported] = true
				program.CreatePackage(imported, nil, nil, true)
				createImports(imported.Imports())
			}
		}
	}
	for _, pkg := range built {
		createImports(pkg.Types.Imports())
	}
	program.Build()
	functions := ssautil.AllFunctions(program)
	graph := vta.CallGraph(functions, nil)
	if phase != nil {
		phase("program", program, graph)
	}

	writer := func(fn *ssa.Function) bool {
		if origin := fn.Origin(); origin != nil {
			fn = origin
		}
		return fn.Pkg != nil && fn.Pkg.Pkg.Path() == graphstoreImportPath && fn.Parent() == nil &&
			fn.Signature.Recv() == nil && writers[fn.Name()]
	}
	// A dependency thunk need not have syntax; use its owning package or parent.
	var dependency func(*ssa.Function) bool
	dependency = func(fn *ssa.Function) bool {
		if node := mapFunctionSyntax(fn); node != nil {
			return filepath.IsAbs(positions.File(node.Pos()).Name())
		}
		if parent := fn.Parent(); parent != nil {
			return dependency(parent)
		}
		if fn.Pkg != nil {
			return !repositoryPackages[fn.Pkg.Pkg]
		}
		if object := fn.Object(); object != nil && object.Pkg() != nil {
			return !repositoryPackages[object.Pkg()]
		}
		return false
	}
	sources := map[*ssa.Function][]ast.Node{}
	var source func(*ssa.Function, map[*ssa.Function]bool) []ast.Node
	// A synthetic function, such as a bound method or an interface thunk, stands
	// for the source functions it calls. A dependency function stands for none.
	source = func(fn *ssa.Function, active map[*ssa.Function]bool) []ast.Node {
		if found, ok := sources[fn]; ok {
			return found
		}
		if node := mapFunctionSyntax(fn); node != nil {
			sources[fn] = nil
			if !dependency(fn) {
				sources[fn] = []ast.Node{node}
			}
			return sources[fn]
		}
		if active[fn] || graph.Nodes[fn] == nil {
			return nil
		}
		active[fn] = true
		defer delete(active, fn)
		var found []ast.Node
		for _, edge := range graph.Nodes[fn].Out {
			for _, node := range source(edge.Callee.Func, active) {
				if !slices.Contains(found, node) {
					found = append(found, node)
				}
			}
		}
		sources[fn] = found
		return found
	}
	add := func(into map[*ast.CallExpr][]ast.Node, call *ast.CallExpr, nodes []ast.Node) {
		for _, node := range nodes {
			if !slices.Contains(into[call], node) {
				into[call] = append(into[call], node)
			}
		}
	}

	invocations := newMapDependencyInvocations(program, graph, dependency, writer)
	// Each package initializer is summarised once, in a heap of its own: no
	// importing initializer applies another. Their order here only makes the
	// sweep repeatable; it models no order of initialization, since what a
	// global holds is the union of every store into it.
	var initializers []*ssa.Function
	for _, pkg := range program.AllPackages() {
		if fn := pkg.Func("init"); fn != nil && fn.Synthetic == mapPackageInitializer && len(fn.Blocks) > 0 {
			initializers = append(initializers, fn)
		}
	}
	slices.SortFunc(initializers, func(a, b *ssa.Function) int { return strings.Compare(a.Pkg.Pkg.Path(), b.Pkg.Pkg.Path()) })
	// A sweep summarises every repository function before it resolves any
	// root, so the taints of the unsafe conversions they reach are recorded
	// before a root reads the memory they name. A sweep that records a taint
	// after a finished summary read its location runs again, from fresh
	// summaries; taints only grow, so the sweeps end. So does one that finds
	// a store through a global too late for the global fixed point.
	failed := len(typed.failures)
	for swept := false; !swept; swept = !invocations.restart() {
		invocations.trace.phase("sweep.summaries")
		clear(typed.invoked)
		clear(typed.known)
		clear(typed.roots)
		clear(typed.graphAt)
		clear(typed.graph)
		clear(typed.dispatch)
		clear(typed.effects)
		clear(typed.initializations)
		typed.failures = typed.failures[:failed]
		for _, fn := range initializers {
			invocations.summary(fn)
		}
		for fn := range graph.Nodes {
			if fn != nil && !dependency(fn) && len(fn.Blocks) > 0 {
				invocations.summary(fn)
			}
		}
		invocations.trace.phase("sweep.globals")
		invocations.publishGlobals()
		invocations.trace.phase("sweep.initializations")
		for _, fn := range initializers {
			result := invocations.initialization(fn)
			record := &mapTypedInitialization{writes: result.writes, closed: result.closed}
			// The proofs of what the initializer applies mark the syntax of
			// what writes (typed.graph), as a root's do.
			for _, target := range result.targets {
				invocations.initializationProof(fn, target, lparens, typed)
			}
			// No repository call site holds an initializer's application, so
			// no source context binds it. One that writes or is open fails at
			// each repository function it can reach, on the whole-program
			// call graph, that holds a loop the source layer may read as a
			// queue selection or runs SQL, rather than lose or widen that
			// queue. Reach over-approximates; nothing passes unread.
			if result.writes || !result.closed {
				var selecting []*ssa.Function
				for reached := range mapInitializerReach(graph, fn) {
					if syntax := mapFunctionSyntax(reached); syntax != nil && !dependency(reached) && mapSelectsWork(syntax) {
						selecting = append(selecting, reached)
					}
				}
				slices.SortFunc(selecting, func(a, b *ssa.Function) int { return strings.Compare(a.String(), b.String()) })
				for _, reached := range selecting {
					typed.failures = append(typed.failures, fmt.Errorf("initialization of %s: %s selects work that only a source context can bind; no source context holds this initializer's application",
						fn, reached))
				}
			}
			for _, invoked := range result.invoked {
				for _, node := range source(invoked, map[*ssa.Function]bool{}) {
					if !slices.Contains(record.invoked, node) {
						record.invoked = append(record.invoked, node)
					}
				}
			}
			typed.initializations[fn.Pkg.Pkg.Path()] = record
		}
		invocations.trace.phase("sweep.roots")
		for fn := range graph.Nodes {
			if fn == nil || dependency(fn) {
				continue
			}
			for _, block := range fn.Blocks {
				for _, instruction := range block.Instrs {
					site, ok := instruction.(ssa.CallInstruction)
					if !ok {
						continue
					}
					call := lparens[site.Common().Pos()]
					if call == nil {
						continue // Synthetic calls have no repository source invocation.
					}
					typed.known[call] = true
					root := invocations.root(site)
					for _, target := range root.invoked {
						add(typed.invoked, call, source(target, map[*ssa.Function]bool{}))
					}
					typed.roots[call] = append(typed.roots[call], invocations.projectCall(site, lparens, typed))
					if root.writes {
						typed.graphAt[call] = true
						if syntax := mapFunctionSyntax(fn); syntax != nil {
							typed.graph[syntax] = true
						}
					}
					if root.bind {
						typed.dispatch[call] = true
					}
					for _, effect := range root.projections {
						if effect.bindArguments {
							typed.dispatch[call] = true
							continue
						}
						parameter := parameterNames[effect.position]
						if parameter == nil {
							typed.failures = append(typed.failures, fmt.Errorf("%s: cannot name called input parameter in repository source", positions.Position(call.Pos())))
							continue
						}
						var value ast.Expr = parameter
						for _, field := range effect.fields {
							value = &ast.SelectorExpr{X: value, Sel: ast.NewIdent(field)}
						}
						typed.effects[call] = append(typed.effects[call], mapTypedEffect{value: value, elements: effect.elements})
					}
				}
			}
			if len(fn.Blocks) > 0 {
				invocations.reportStores(fn)
			}
		}
		typed.useClosedRecursiveApplications(invocations, lparens)
	}
	invocations.trace.phase("analysis.done")
	typed.failures = append(typed.failures, invocations.failures...)
	if phase != nil {
		phase("summaries", invocations)
	}
	typed.counts = invocations.counts
	for fn, node := range graph.Nodes {
		if fn == nil {
			continue
		}
		for _, edge := range node.Out {
			call := mapCallAt(lparens, edge)
			if call == nil {
				if writer(edge.Callee.Func) {
					typed.failures = append(typed.failures, fmt.Errorf("%s calls graph writer %s at a call no repository source holds",
						fn, edge.Callee.Func))
				}
				continue
			}
			if writer(edge.Callee.Func) {
				typed.writerAt[call] = true
			}
			add(typed.callees, call, source(edge.Callee.Func, map[*ssa.Function]bool{}))
		}
	}
	// The source reader needs only uses, definitions and selections. The program
	// and every dependency's syntax become garbage when this function returns.
	for _, info := range infos {
		info.Types, info.Implicits, info.Scopes, info.Instances, info.FileVersions = nil, nil, nil, nil, nil
	}
	return typed, nil
}

// mapCallAt is the repository call an edge's site holds.
func mapCallAt(lparens map[token.Pos]*ast.CallExpr, edge *callgraph.Edge) *ast.CallExpr {
	if edge.Site == nil {
		return nil
	}
	return lparens[edge.Site.Common().Pos()]
}

func mapFunctionSyntax(fn *ssa.Function) ast.Node {
	if origin := fn.Origin(); origin != nil {
		fn = origin
	}
	switch node := fn.Syntax().(type) {
	case *ast.FuncDecl, *ast.FuncLit:
		return node
	}
	return nil
}

func (g *mapSourceGraph) sourceFunction(node ast.Node) *mapSourceFunction {
	switch syntax := node.(type) {
	case *ast.FuncDecl:
		return g.declarations[syntax]
	case *ast.FuncLit:
		return g.literals[syntax]
	}
	return nil
}

func (g *mapSourceGraph) sourceFunctions(nodes []ast.Node) []*mapSourceFunction {
	var functions []*mapSourceFunction
	for _, node := range nodes {
		if fn := g.sourceFunction(node); fn != nil {
			functions = append(functions, fn)
		}
	}
	return functions
}

// callTargets are the source functions a call may run. A file without type facts
// is one this module's build does not compile; its calls resolve by name.
func (g *mapSourceGraph) callTargets(file *mapSourceFile, call *ast.CallExpr) []*mapSourceFunction {
	if file.info == nil {
		return g.untypedTargets(file, call.Fun)
	}
	return g.sourceFunctions(g.typed.callees[call])
}

// valueTargets are the source functions an expression names statically. An
// interface method value or a function variable names none.
func (g *mapSourceGraph) valueTargets(file *mapSourceFile, expression ast.Expr) []*mapSourceFunction {
	if file.info == nil {
		return g.untypedTargets(file, expression)
	}
	var object types.Object
	switch n := ast.Unparen(expression).(type) {
	case *ast.FuncLit:
		if fn := g.literals[n]; fn != nil {
			return []*mapSourceFunction{fn}
		}
	case *ast.Ident:
		object = file.info.Uses[n]
	case *ast.SelectorExpr:
		if selection := file.info.Selections[n]; selection != nil {
			if types.IsInterface(selection.Recv()) {
				return nil
			}
			object = selection.Obj()
		} else {
			object = file.info.Uses[n.Sel]
		}
	case *ast.IndexExpr:
		return g.valueTargets(file, n.X)
	case *ast.IndexListExpr:
		return g.valueTargets(file, n.X)
	}
	if fn, ok := object.(*types.Func); ok {
		if target := g.funcObjects[fn.Origin()]; target != nil {
			return []*mapSourceFunction{target}
		}
	}
	return nil
}

// fieldOwners are the named struct types that declare the field a selector reads.
// Type facts name the field's own struct, through embedded fields; a file
// without them reads its base's declared types.
func (g *mapSourceGraph) fieldOwners(file *mapSourceFile, selector *ast.SelectorExpr) []string {
	if file.info == nil {
		return g.untypedTypes(file, selector.X)
	}
	selection := file.info.Selections[selector]
	if selection == nil || selection.Kind() != types.FieldVal {
		return nil
	}
	owner := selection.Recv()
	index := selection.Index()
	for _, at := range index[:len(index)-1] {
		structure, ok := mapDereference(owner).Underlying().(*types.Struct)
		if !ok {
			return nil
		}
		owner = structure.Field(at).Type()
	}
	if name := mapTypeName(mapDereference(owner)); name != "" {
		return []string{name}
	}
	return nil
}

// compositeType names the type of a composite literal as fieldOwners names it:
// with type facts, an alias or an instance names the type it stands for.
func (g *mapSourceGraph) compositeType(file *mapSourceFile, literal *ast.CompositeLit) string {
	if file.info != nil {
		name := literal.Type
		switch n := name.(type) {
		case *ast.IndexExpr:
			name = n.X
		case *ast.IndexListExpr:
			name = n.X
		}
		var identifier *ast.Ident
		switch n := name.(type) {
		case *ast.Ident:
			identifier = n
		case *ast.SelectorExpr:
			identifier = n.Sel
		}
		if identifier != nil {
			if object, ok := file.info.Uses[identifier].(*types.TypeName); ok {
				if typed := mapTypeName(object.Type()); typed != "" {
					return typed
				}
			}
		}
	}
	return g.typeName(file, literal.Type)
}

func mapDereference(typ types.Type) types.Type {
	if pointer, ok := types.Unalias(typ).(*types.Pointer); ok {
		return pointer.Elem()
	}
	return typ
}

func mapTypeName(typ types.Type) string {
	named, ok := types.Unalias(typ).(*types.Named)
	if !ok || named.Origin().Obj().Pkg() == nil {
		return ""
	}
	object := named.Origin().Obj()
	return object.Pkg().Path() + "." + object.Name()
}

// useClosedRecursiveApplications drops the parameter projections and the
// call bindings inside a recursive component whose every entry from outside
// it is a repository call with a closed proof: each call-graph edge into a
// member, and each root that invokes or targets one, as a handoff or a
// callback does with no edge. Each of those proofs settled every call the
// component makes, recursive or not, in its caller's terms, so no source
// binding of the component's own parameters adds to them, and the source
// layer's refusal of a recursive binding is not reached. A component that may
// run SQL keeps them: the source layer reads its SQL values in each binding.
// So does one that reaches a repository loop, which the source layer may read
// as a queue selection over rows a caller outside the component produced and
// passed in through those bindings. Any other component keeps them too, and
// meets that refusal. The proofs, their targets and each call's own result
// stay.
func (typed *mapTypedCalls) useClosedRecursiveApplications(resolver *mapDependencyInvocations, lparens map[token.Pos]*ast.CallExpr) {
	type coverage struct {
		entries int
		open    bool
	}
	components := map[*mapSummary]*coverage{}
	for fn, summary := range resolver.summaries {
		if summary.recursive && summary.component != nil && !resolver.dependency(fn) {
			components[summary.component] = &coverage{}
		}
	}
	if len(components) == 0 {
		return
	}
	// The functions that may run SQL or hold a repository loop, and every
	// caller of one.
	keep := map[*ssa.Function]bool{}
	var pending []*ssa.Function
	for fn := range resolver.graph.Nodes {
		if fn != nil && (mapRunsSQL(fn) || !resolver.dependency(fn) && mapSourceLoop(fn)) {
			keep[fn] = true
			pending = append(pending, fn)
		}
	}
	for len(pending) > 0 {
		fn := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, edge := range resolver.graph.Nodes[fn].In {
			if caller := edge.Caller.Func; caller != nil && !keep[caller] {
				keep[caller] = true
				pending = append(pending, caller)
			}
		}
	}
	for fn, summary := range resolver.summaries {
		component := components[summary.component]
		if component == nil {
			continue
		}
		component.open = component.open || keep[fn] || resolver.dependency(fn)
		node := resolver.graph.Nodes[fn]
		if node == nil {
			component.open = true
			continue
		}
		for _, edge := range node.In {
			if caller := resolver.summaries[edge.Caller.Func]; caller != nil && caller.component == summary.component {
				continue
			}
			component.entries++
			root := resolver.roots[edge.Site]
			component.open = component.open || root == nil || !root.closed
		}
	}
	// A root outside a component that invokes or targets a member is an entry
	// too, whether or not the call graph shows an edge for it.
	enters := func(site ssa.CallInstruction, root *mapRootResult, fn *ssa.Function) {
		member := resolver.summaries[fn]
		if member == nil {
			return
		}
		component := components[member.component]
		if component == nil {
			return
		}
		if caller := resolver.summaries[site.Parent()]; caller != nil && caller.component == member.component {
			return
		}
		component.entries++
		component.open = component.open || !root.closed
	}
	for site, root := range resolver.roots {
		for _, fn := range root.invoked {
			enters(site, root, fn)
		}
		for _, target := range root.targets {
			enters(site, root, target.fn)
		}
	}
	for _, summary := range resolver.summaries {
		if component := components[summary.component]; component != nil && !component.open && component.entries > 0 {
			for site := range summary.calls {
				call := lparens[site.Common().Pos()]
				delete(typed.effects, call)
				delete(typed.dispatch, call)
			}
		}
	}
}

// mapRunsSQL reports whether fn makes a call by a name the source layer reads
// SQL from.
func mapRunsSQL(fn *ssa.Function) bool {
	for _, block := range fn.Blocks {
		for _, instruction := range block.Instrs {
			if site, ok := instruction.(ssa.CallInstruction); ok && mapSQLCall(site) {
				return true
			}
		}
	}
	return false
}

// mapSourceLoop reports whether fn's syntax holds a range or for loop, which
// the source layer's queue visit may read as a queue selection.
func mapSourceLoop(fn *ssa.Function) bool {
	node := mapFunctionSyntax(fn)
	if node == nil {
		return false
	}
	found := false
	ast.Inspect(node, func(node ast.Node) bool {
		switch node.(type) {
		case *ast.RangeStmt, *ast.ForStmt:
			found = true
		}
		return !found
	})
	return found
}

// mapSQLCall reports whether site calls a method by a name the source layer
// reads SQL from.
func mapSQLCall(site ssa.CallInstruction) bool {
	common := site.Common()
	name := common.Value.Name()
	if common.IsInvoke() {
		name = common.Method.Name()
	} else if callee := common.StaticCallee(); callee != nil {
		name = callee.Name()
	}
	switch name {
	case "Query", "QueryRow", "Exec", "CopyFrom", "Begin", "BeginTx", "Queue":
		return true
	}
	return false
}

// mapInitializerReach is every function the initializer fn can run, on the
// whole-program call graph: each callee, synthetic wrappers, closures and
// dependency code alike, and each callback a runtime handoff it reaches
// takes (mapHandedFunctions), whose call the graph may not show.
func mapInitializerReach(graph *callgraph.Graph, fn *ssa.Function) map[*ssa.Function]bool {
	reached := map[*ssa.Function]bool{fn: true}
	pending := []*ssa.Function{fn}
	add := func(fn *ssa.Function) {
		if fn != nil && !reached[fn] {
			reached[fn] = true
			pending = append(pending, fn)
		}
	}
	for len(pending) > 0 {
		fn := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		node := graph.Nodes[fn]
		if node == nil {
			continue
		}
		for _, edge := range node.Out {
			callee := edge.Callee.Func
			add(callee)
			if callee == nil || edge.Site == nil {
				continue
			}
			if at := mapRuntimeCallback(callee); at >= 0 && at < len(edge.Site.Common().Args) {
				for _, handed := range mapHandedFunctions(graph, edge.Site.Common().Args[at]) {
					add(handed)
				}
			}
		}
	}
	return reached
}

// mapHandedFunctions are the functions value, a callback handed to a runtime
// handoff, may be: the function or closure it names, or else every function
// whose signature, without its receiver, is value's own, or every function
// where value's type is no signature.
func mapHandedFunctions(graph *callgraph.Graph, value ssa.Value) []*ssa.Function {
	switch value := value.(type) {
	case *ssa.Function:
		return []*ssa.Function{value}
	case *ssa.MakeClosure:
		if fn, ok := value.Fn.(*ssa.Function); ok {
			return []*ssa.Function{fn}
		}
	case *ssa.MakeInterface:
		return mapHandedFunctions(graph, value.X)
	case *ssa.ChangeType:
		return mapHandedFunctions(graph, value.X)
	case *ssa.Const:
		return nil
	}
	signature, _ := value.Type().Underlying().(*types.Signature)
	var found []*ssa.Function
	for fn := range graph.Nodes {
		if fn == nil {
			continue
		}
		plain := types.NewSignatureType(nil, nil, nil, fn.Signature.Params(), fn.Signature.Results(), fn.Signature.Variadic())
		if signature == nil || types.Identical(plain, signature) {
			found = append(found, fn)
		}
	}
	return found
}

// mapSelectsWork reports whether syntax holds a loop the source layer may
// read as a queue selection, or a call it reads SQL from. A function's syntax
// holds its closures, so a loop a closure holds counts too.
func mapSelectsWork(syntax ast.Node) bool {
	found := false
	ast.Inspect(syntax, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.RangeStmt, *ast.ForStmt:
			found = true
		case *ast.CallExpr:
			if selector, ok := node.Fun.(*ast.SelectorExpr); ok {
				switch selector.Sel.Name {
				case "Query", "QueryRow", "Exec", "CopyFrom", "Begin", "BeginTx", "Queue":
					found = true
				}
			}
		}
		return !found
	})
	return found
}
