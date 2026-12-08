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
// Dependency bodies preserve callback invocation evidence. Calls into shared
// dependency code are resolved with the particular call's parameters and
// closure captures; merely passing or returning a function adds no call edge.
// write_path_invocations_test.go also records the runtime's AfterFunc and
// AddCleanup invocation contracts, whose handoffs have no Go call edge.
//
// The graph assumes no reflection, unsafe pointer conversion or go:linkname
// bypass into a writer. Go's internal rule is an import-path boundary, not a
// module boundary: child modules under github.com/sjawhar/envoy may import it.
// All repository modules remain in the source scan; files the typed load does
// not compile use source declarations for call targets and SQL values.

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
	// roots and their child invocations contain AST-only, binding-specific
	// proofs. A source environment never retains an SSA frame or program.
	roots map[*ast.CallExpr][]*mapTypedCall
	// graph holds each source function that may reach a graph writer.
	graph map[ast.Node]bool
	// graphAt holds each call that may reach a writer, through a callee or a
	// dependency invocation; writerAt each call that may call one itself.
	graphAt, writerAt map[*ast.CallExpr]bool
	// failures name each writer the graph shows called where no repository
	// call site holds the call.
	failures []error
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
func newMapTypedCalls(pkgs []*packages.Package, writers map[string]bool) (*mapTypedCalls, error) {
	typed := &mapTypedCalls{
		files: map[string]*mapTypedFile{}, callees: map[*ast.CallExpr][]ast.Node{},
		invoked: map[*ast.CallExpr][]ast.Node{}, graph: map[ast.Node]bool{},
		graphAt: map[*ast.CallExpr]bool{}, writerAt: map[*ast.CallExpr]bool{},
		effects: map[*ast.CallExpr][]mapTypedEffect{}, known: map[*ast.CallExpr]bool{},
		dispatch: map[*ast.CallExpr]bool{}, roots: map[*ast.CallExpr][]*mapTypedCall{},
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

	// Include promoted methods and instantiated runtime types in the receiver
	// proof. A declaring receiver alone does not describe its embedding types.
	var receivers []types.Type
	type receiverKey struct {
		base    types.Type
		pointer bool
	}
	seenReceivers := map[receiverKey]bool{}
	addReceiver := func(typ types.Type) {
		typ = types.Unalias(typ)
		if types.IsInterface(typ) {
			return
		}
		key := receiverKey{base: typ}
		if pointer, ok := typ.(*types.Pointer); ok {
			key = receiverKey{base: types.Unalias(pointer.Elem()), pointer: true}
		}
		if !seenReceivers[key] {
			seenReceivers[key] = true
			receivers = append(receivers, typ)
		}
	}
	for _, typ := range program.RuntimeTypes() {
		addReceiver(typ)
	}
	for _, pkg := range built {
		for _, name := range pkg.Types.Scope().Names() {
			if object, ok := pkg.Types.Scope().Lookup(name).(*types.TypeName); ok {
				typ := types.Unalias(object.Type())
				switch typ.(type) {
				case *types.Named, *types.Struct:
					addReceiver(typ)
					if !types.IsInterface(typ) && !seenReceivers[receiverKey{base: typ, pointer: true}] {
						addReceiver(types.NewPointer(typ))
					}
				case *types.Pointer:
					addReceiver(typ)
				}
			}
		}
	}
	invocations := newMapDependencyInvocations(graph, dependency, writer, receivers, repositoryPackages)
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
				if invocations.closedNonwriter(site) {
					typed.roots[call] = append(typed.roots[call], &mapTypedCall{closed: true})
					continue
				}
				for _, target := range invocations.invoked(site) {
					add(typed.invoked, call, source(target, map[*ssa.Function]bool{}))
				}
				typed.roots[call] = append(typed.roots[call], invocations.projectCall(site, lparens, typed))
				if invocations.writes[site] {
					typed.graphAt[call] = true
					if syntax := mapFunctionSyntax(fn); syntax != nil {
						typed.graph[syntax] = true
					}
				}
				for _, effect := range invocations.effects[site] {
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
	}
	typed.failures = append(typed.failures, invocations.failures...)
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

// Project one completed query before its frames are cleared. Frame identity
// remains local to this projection, including receiver and closure bindings.
func (resolver *mapDependencyInvocations) projectCall(root ssa.CallInstruction, lparens map[token.Pos]*ast.CallExpr, typed *mapTypedCalls) *mapTypedCall {
	frames := map[mapInvocationTarget]*mapTypedInvocation{}
	var project func(ssa.CallInstruction, *mapInvocationFrame) *mapTypedCall
	var invocation func(mapInvocationTarget) *mapTypedInvocation
	invocation = func(target mapInvocationTarget) *mapTypedInvocation {
		node := mapFunctionSyntax(target.function)
		body := resolver.bodies[target]
		if node == nil || resolver.dependency(target.function) || body == nil {
			return nil
		}
		if prior := frames[target]; prior != nil {
			return prior
		}
		proof := &mapTypedInvocation{function: node, closed: body.complete && body.done && !body.residual, writes: body.writes}
		frames[target] = proof
		if body.writes {
			typed.graph[node] = true
		}
		reachable := resolver.blocks[target.frame]
		for _, block := range target.function.Blocks {
			for _, instruction := range block.Instrs {
				site, ok := instruction.(ssa.CallInstruction)
				if !ok {
					continue
				}
				call := lparens[site.Common().Pos()]
				if call == nil {
					continue
				}
				var child *mapTypedCall
				if reachable != nil && !reachable[block] {
					child = &mapTypedCall{closed: true, skipped: true}
				} else {
					child = project(site, target.frame)
					if child == nil && resolver.closedNonwriter(site) {
						child = &mapTypedCall{closed: true}
					}
				}
				if child != nil {
					if proof.calls == nil {
						proof.calls = map[*ast.CallExpr]*mapTypedCall{}
					}
					proof.calls[call] = child
				}
			}
		}
		return proof
	}
	project = func(site ssa.CallInstruction, caller *mapInvocationFrame) *mapTypedCall {
		result := resolver.calls[mapInvocationCall{site, caller}]
		if result == nil {
			return nil
		}
		proof := &mapTypedCall{closed: result.complete && result.done && !result.residual, writes: result.writes}
		for _, target := range result.invoked {
			if child := invocation(target); child != nil && !slices.Contains(proof.invocations, child) {
				proof.invocations = append(proof.invocations, child)
			}
		}
		return proof
	}
	return project(root, nil)
}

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
