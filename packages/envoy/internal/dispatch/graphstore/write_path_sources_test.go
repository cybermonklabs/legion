package graphstore

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
)

const dispatchSourcePrefix = "packages/envoy/internal/dispatch/"

// mapSourceGraph is the repository's Go source, with the typed call graph of the
// module that can write the store. It deliberately reads neither coverage
// register. The strings use the append-only guard's evaluator; imports,
// arguments, return values and composite fields supply its resolution seam.
// References retain their binding environment, so two queues using one drain do
// not turn every caller of that drain into a graph-writing queue.
type mapSourceGraph struct {
	positions          *token.FileSet
	files              []*mapSourceFile
	functions          []*mapSourceFunction
	declarations       map[*ast.FuncDecl]*mapSourceFunction
	funcObjects        map[*types.Func]*mapSourceFunction
	byCall             map[string][]*mapSourceFunction
	globals            map[string][]mapSourceRef
	fields             map[string][]mapSourceRef
	types              map[string]*ast.StructType
	literals           map[*ast.FuncLit]*mapSourceFunction
	typeFiles          map[string]*mapSourceFile
	namedTypes         map[ast.Expr]string
	typed              *mapTypedCalls
	lookup             *mapUntypedLookup
	referencing        map[ast.Expr]bool
	bindings           map[mapSourceBinding]*mapSourceEnv
	objects            map[*ast.Object][]mapSourceRef
	handles            map[*ast.Object]bool
	flow               map[*ast.Object][]mapSourceRef
	sqlSources         []mapSourceRef
	owners             map[ast.Node]*mapSourceFunction
	parents            map[ast.Node]ast.Node
	writers            map[string]bool
	modules            map[string]string
	primaryKeys        map[string]map[string]bool
	workFunctions      map[string][]mapWorkFunction
	inputOwners        map[*ast.Object]*mapSourceFunction
	callSites          map[*mapSourceFunction][]mapSourceCall
	contexts           map[*mapSourceFunction][]*mapSourceEnv
	invocationMode     int
	invocationFailures []error
	invocationReported map[*ast.CallExpr]bool
	invocationRoot     *mapSourceCall
	// environments counts the per-call environments the source layer makes,
	// which the diagnostic reports.
	environments mapSourceEnvironments
}

type mapSourceFile struct {
	*scannedFile
	pkg     string
	imports map[string]string
	// info is nil for a file the module's build does not compile.
	info *types.Info
}

type mapSourceFunction struct {
	file *mapSourceFile
	name string
	// syntax is the declaration or literal the call graph names the function by.
	syntax     ast.Node
	decl       *ast.FuncDecl
	body       *ast.BlockStmt
	calls      []*mapSourceFunction
	graph      bool
	returns    []ast.Expr
	copies     bool
	parametric bool
}

// Environments are immutable after publication. Pointer identity is therefore
// a complete cache discriminator, including bindings captured by their values.
type mapSourceEnv struct {
	values   map[*ast.Object][]mapSourceRef
	parent   *mapSourceEnv
	compiled *mapTypedInvocation
}

func (env *mapSourceEnv) lookup(object *ast.Object) ([]mapSourceRef, bool) {
	for env != nil {
		if refs, found := env.values[object]; found {
			return refs, true
		}
		env = env.parent
	}
	return nil, false
}

type mapSourceBinding struct {
	function *mapSourceFunction
	call     *ast.CallExpr
	env      *mapSourceEnv
	capture  *mapSourceEnv
	receiver mapSourceRef
}

type mapSourceRef struct {
	file *mapSourceFile
	expr ast.Expr
	env  *mapSourceEnv
}

func newMapSourceGraph() *mapSourceGraph {
	g := &mapSourceGraph{
		positions: token.NewFileSet(), byCall: map[string][]*mapSourceFunction{},
		declarations: map[*ast.FuncDecl]*mapSourceFunction{}, funcObjects: map[*types.Func]*mapSourceFunction{},
		globals: map[string][]mapSourceRef{}, fields: map[string][]mapSourceRef{},
		types: map[string]*ast.StructType{}, objects: map[*ast.Object][]mapSourceRef{},
		literals:  map[*ast.FuncLit]*mapSourceFunction{},
		typeFiles: map[string]*mapSourceFile{}, referencing: map[ast.Expr]bool{},
		flow:       map[*ast.Object][]mapSourceRef{},
		handles:    map[*ast.Object]bool{},
		bindings:   map[mapSourceBinding]*mapSourceEnv{},
		namedTypes: map[ast.Expr]string{},
		modules:    map[string]string{}, primaryKeys: map[string]map[string]bool{},
		owners: map[ast.Node]*mapSourceFunction{}, parents: map[ast.Node]ast.Node{}, writers: map[string]bool{},
		inputOwners:        map[*ast.Object]*mapSourceFunction{},
		callSites:          map[*mapSourceFunction][]mapSourceCall{},
		contexts:           map[*mapSourceFunction][]*mapSourceEnv{},
		invocationReported: map[*ast.CallExpr]bool{},
		environments:       mapSourceEnvironments{perRoot: map[string]int{}},
		typed:              &mapTypedCalls{},
	}
	for _, name := range graphstoretest.WriteFunctions() {
		g.writers[name] = true
	}
	return g
}

// readMapSources reads the repository's Go source and builds the typed call
// graph of packages/envoy. The repository scan passes dependencyBodies, for the
// reason write_path_typed_test.go gives; a planted fixture's graph needs none.
func readMapSources(root string, dependencyBodies bool) (*mapSourceGraph, error) {
	return readMapSourcesInPhases(root, dependencyBodies, nil)
}

// readMapSourcesInPhases is readMapSources with phase called at the end of each
// phase (load, program, summaries, source), with what the phase built.
func readMapSourcesInPhases(root string, dependencyBodies bool, phase func(string, ...any)) (*mapSourceGraph, error) {
	g := newMapSourceGraph()
	var paths []string
	// go.mod boundaries do not end this walk: fixtures and tools in other modules can
	// write graph SQL. Only dependency trees and Go's fixture directories are omitted.
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			name := entry.Name()
			if path != root && (name == "vendor" || name == "node_modules" || name == "testdata" ||
				name == "dist" || name == "build" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Name() == "go.mod" {
			source, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, line := range strings.Split(string(source), "\n") {
				fields := strings.Fields(line)
				if len(fields) > 1 && fields[0] == "module" {
					directory, err := repositoryPath(root, filepath.Dir(path))
					if err != nil {
						return err
					}
					if directory == "." {
						directory = ""
					}
					g.modules[directory] = strings.Trim(fields[1], `"`)
					break
				}
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		relative, err := repositoryPath(root, path)
		if err != nil {
			return err
		}
		// This register is not evidence for this scan, even though it is Go source.
		if relative == dispatchSourcePrefix+"store/storetest/lockstep/sites.go" {
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// The call graph's program and dependency syntax are garbage once it is
	// built, before the other modules' files are parsed.
	pkgs, err := mapLoadPackages(root, g.positions, dependencyBodies)
	if err != nil {
		return nil, err
	}
	if phase != nil {
		phase("load", pkgs)
	}
	g.typed, err = newMapTypedCalls(pkgs, g.writers, phase)
	if err != nil {
		return nil, err
	}
	for _, path := range paths {
		relative, err := repositoryPath(root, path)
		if err != nil {
			return nil, err
		}
		if typed := g.typed.files[relative]; typed != nil {
			g.addFile(relative, typed.syntax, typed.info)
			continue
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		syntax, err := parser.ParseFile(g.positions, relative, source, 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", relative, err)
		}
		g.addFile(relative, syntax, nil)
	}
	if len(g.files) == 0 {
		return nil, fmt.Errorf("no production Go sources under %s", root)
	}
	g.connect()
	if phase != nil {
		phase("source", g)
	}
	return g, nil
}

// packagePath is the import path of the package holding a repository file.
func (g *mapSourceGraph) packagePath(path string) string {
	pkg := filepath.ToSlash(filepath.Dir(path))
	if strings.HasPrefix(pkg, "packages/envoy/") {
		pkg = "github.com/sjawhar/envoy/" + strings.TrimPrefix(pkg, "packages/envoy/")
	}
	longest := -1
	directory := filepath.ToSlash(filepath.Dir(path))
	for moduleDirectory, module := range g.modules {
		if (moduleDirectory == "" || directory == moduleDirectory || strings.HasPrefix(directory, moduleDirectory+"/")) && len(moduleDirectory) > longest {
			pkg = strings.TrimSuffix(module, "/")
			if suffix := strings.TrimPrefix(strings.TrimPrefix(directory, moduleDirectory), "/"); suffix != "" {
				pkg += "/" + suffix
			}
			longest = len(moduleDirectory)
		}
	}
	return pkg
}

func (g *mapSourceGraph) addFile(path string, syntax *ast.File, info *types.Info) {
	pkg := g.packagePath(path)
	file := &mapSourceFile{
		scannedFile: newScannedFile(path, syntax, &scannedPackage{constants: map[string]constantRef{}}),
		pkg:         pkg, imports: map[string]string{}, info: info,
	}
	for _, spec := range syntax.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		name := filepath.Base(path)
		if strings.HasPrefix(name, "v") {
			if _, err := strconv.Atoi(strings.TrimPrefix(name, "v")); err == nil {
				name = filepath.Base(filepath.Dir(path))
			}
		}
		if spec.Name != nil {
			name = spec.Name.Name
		}
		file.imports[name] = path
	}
	g.files = append(g.files, file)
	var stack []ast.Node
	ast.Inspect(syntax, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		if len(stack) > 0 {
			g.parents[node] = stack[len(stack)-1]
		}
		stack = append(stack, node)
		return true
	})
	for _, declaration := range syntax.Decls {
		switch decl := declaration.(type) {
		case *ast.FuncDecl:
			if decl.Body == nil {
				continue
			}
			name := decl.Name.Name
			key := "func:" + pkg + "." + name
			if decl.Recv != nil {
				name = strings.TrimPrefix(graphstoretest.ReceiverName(decl.Recv), "*") + "." + name
				key = "method:" + pkg + "." + decl.Name.Name
			}
			fn := &mapSourceFunction{file: file, name: name, syntax: decl, decl: decl, body: decl.Body}
			g.functions = append(g.functions, fn)
			g.declarations[decl] = fn
			if info != nil {
				if object, ok := info.Defs[decl.Name].(*types.Func); ok {
					g.funcObjects[object] = fn
				}
			}
			g.byCall[key] = append(g.byCall[key], fn)
			ast.Inspect(decl.Body, func(node ast.Node) bool {
				if node != nil {
					g.owners[node] = fn
				}
				return true
			})
		case *ast.GenDecl:
			var inherited []ast.Expr
			for _, specification := range decl.Specs {
				switch spec := specification.(type) {
				case *ast.TypeSpec:
					if structure, ok := spec.Type.(*ast.StructType); ok {
						g.types[pkg+"."+spec.Name.Name] = structure
						g.typeFiles[pkg+"."+spec.Name.Name] = file
					}
				case *ast.ValueSpec:
					if len(spec.Values) > 0 {
						inherited = spec.Values
					}
					values := spec.Values
					if decl.Tok == token.CONST {
						values = inherited
					}
					for index, name := range spec.Names {
						if index < len(values) {
							ref := mapSourceRef{file: file, expr: values[index]}
							g.globals[pkg+"."+name.Name] = append(g.globals[pkg+"."+name.Name], ref)
						}
					}
				}
			}
		}
	}
	ast.Inspect(syntax, func(node ast.Node) bool {
		add := func(target ast.Expr, value ast.Expr) {
			if name, ok := target.(*ast.Ident); ok && name.Obj != nil {
				g.objects[name.Obj] = append(g.objects[name.Obj], mapSourceRef{file: file, expr: value})
			}
		}
		switch n := node.(type) {
		case *ast.CallExpr:
			if selector, ok := n.Fun.(*ast.SelectorExpr); ok {
				switch selector.Sel.Name {
				case "Query", "QueryRow", "Exec", "CopyFrom", "Begin", "BeginTx", "Queue":
					receiver := selector.X
					for {
						field, ok := receiver.(*ast.SelectorExpr)
						if !ok {
							break
						}
						receiver = field.X
					}
					if name, ok := receiver.(*ast.Ident); ok && name.Obj != nil {
						g.handles[name.Obj] = true
					}
				}
			}
			if selector, ok := n.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Scan" {
				for _, target := range n.Args {
					if address, ok := target.(*ast.UnaryExpr); ok {
						target = address.X
					}
					for {
						field, ok := target.(*ast.SelectorExpr)
						if !ok {
							break
						}
						target = field.X
					}
					if name, ok := target.(*ast.Ident); ok && name.Obj != nil {
						g.flow[name.Obj] = append(g.flow[name.Obj], mapSourceRef{file: file, expr: selector.X})
					}
				}
			}
		case *ast.FuncLit:
			fn := &mapSourceFunction{file: file, name: g.inside(file, n), syntax: n, decl: &ast.FuncDecl{Type: n.Type, Body: n.Body}, body: n.Body}
			g.literals[n] = fn
			g.functions = append(g.functions, fn)
		case *ast.ValueSpec:
			for i, value := range n.Values {
				if i < len(n.Names) {
					add(n.Names[i], value)
				}
			}
		case *ast.AssignStmt:
			for i, target := range n.Lhs {
				if len(n.Rhs) == len(n.Lhs) {
					add(target, n.Rhs[i])
				} else if len(n.Rhs) == 1 {
					add(target, n.Rhs[0])
				}
			}
		case *ast.RangeStmt:
			if ident, ok := n.Value.(*ast.Ident); ok && ident.Obj != nil {
				g.objects[ident.Obj] = append(g.objects[ident.Obj], mapSourceRef{file: file, expr: n.X})
			}
		case *ast.SendStmt:
			add(n.Chan, n.Value)
		}
		return true
	})
}

func sourceRefsWithEnv(refs []mapSourceRef, env *mapSourceEnv) []mapSourceRef {
	out := make([]mapSourceRef, len(refs))
	for i, ref := range refs {
		out[i] = ref
		if out[i].env == nil {
			out[i].env = env
		}
	}
	return out
}

// references follows values, not spelling: an imported constant, a local assignment,
// a returned composite and a field of that composite all keep their source expression.
func (g *mapSourceGraph) references(ref mapSourceRef) []mapSourceRef {
	if ref.expr == nil {
		return nil
	}
	if g.referencing[ref.expr] {
		// Keep an unresolved cycle as a source value. SQL evaluation can then
		// report its unknown table instead of treating the branch as absent.
		return []mapSourceRef{ref}
	}
	g.referencing[ref.expr] = true
	defer delete(g.referencing, ref.expr)
	follow := func(refs []mapSourceRef) []mapSourceRef {
		var out []mapSourceRef
		for _, next := range sourceRefsWithEnv(refs, ref.env) {
			out = append(out, g.references(next)...)
		}
		return out
	}
	switch n := ast.Unparen(ref.expr).(type) {
	case *ast.Ident:
		if refs, ok := ref.env.lookup(n.Obj); n.Obj != nil && ok {
			var out []mapSourceRef
			for _, next := range refs {
				// A nil caller environment is meaningful. Do not replace it
				// with the callee's frame and accidentally bind it to itself.
				out = append(out, g.references(next)...)
			}
			return out
		}
		if g.invocationMode > 0 && n.Obj != nil {
			if _, parameter := n.Obj.Decl.(*ast.Field); parameter {
				return []mapSourceRef{ref}
			}
		}
		if n.Obj != nil {
			if refs := g.objects[n.Obj]; len(refs) > 0 {
				return follow(refs)
			}
		}
		if refs := g.globals[ref.file.pkg+"."+n.Name]; len(refs) > 0 {
			return follow(refs)
		}
	case *ast.CompositeLit:
		if g.invocationMode > 0 {
			return []mapSourceRef{ref}
		}
		switch n.Type.(type) {
		case *ast.ArrayType, *ast.MapType:
			var elements []ast.Expr
			for _, element := range n.Elts {
				if keyed, ok := element.(*ast.KeyValueExpr); ok {
					element = keyed.Value
				}
				elements = append(elements, element)
			}
			return followRefsOfArguments(g, ref, elements)
		}
	case *ast.UnaryExpr:
		if n.Op == token.AND || n.Op == token.ARROW {
			return follow([]mapSourceRef{{file: ref.file, expr: n.X}})
		}
	case *ast.IndexExpr:
		if g.invocationMode > 0 {
			return []mapSourceRef{ref} // Unproved indexed calls are refused.
		}
		return follow([]mapSourceRef{{file: ref.file, expr: n.X}})
	case *ast.StarExpr:
		if g.invocationMode > 0 {
			return follow([]mapSourceRef{{file: ref.file, expr: n.X}})
		}
	case *ast.TypeAssertExpr:
		asserted := g.typeName(ref.file, n.Type)
		if g.types[asserted] == nil {
			return []mapSourceRef{ref}
		}
		var out []mapSourceRef
		for _, value := range g.references(mapSourceRef{ref.file, n.X, ref.env}) {
			if literal, ok := ast.Unparen(value.expr).(*ast.CompositeLit); ok {
				if g.compositeType(value.file, literal) == asserted {
					out = append(out, value)
				}
			} else {
				out = append(out, ref)
			}
		}
		return out
	case *ast.SelectorExpr:
		if alias, ok := n.X.(*ast.Ident); ok && alias.Obj == nil {
			if pkg := ref.file.imports[alias.Name]; pkg != "" {
				if refs := g.globals[pkg+"."+n.Sel.Name]; len(refs) > 0 {
					return follow(refs)
				}
			}
		}
		if g.invocationMode > 0 {
			var out []mapSourceRef
			for _, base := range g.references(mapSourceRef{ref.file, n.X, ref.env}) {
				if literal, ok := ast.Unparen(base.expr).(*ast.CompositeLit); ok {
					if values := g.compositeField(base, literal, n.Sel.Name); len(values) > 0 {
						out = append(out, sourceRefsWithEnv(values, base.env)...)
						continue
					}
				}
				var selected ast.Expr = n
				if base.expr != n.X || base.file != ref.file {
					selected = &ast.SelectorExpr{X: base.expr, Sel: n.Sel}
				}
				out = append(out, mapSourceRef{base.file, selected, base.env})
			}
			return follow(out)
		}
		var out []mapSourceRef
		for _, base := range g.references(mapSourceRef{ref.file, n.X, ref.env}) {
			literal, ok := ast.Unparen(base.expr).(*ast.CompositeLit)
			if !ok {
				continue
			}
			out = append(out, g.compositeField(base, literal, n.Sel.Name)...)
		}
		if len(out) > 0 {
			return follow(out)
		}
		var fields []mapSourceRef
		for _, owner := range g.fieldOwners(ref.file, n) {
			fields = append(fields, g.fields[owner+"."+n.Sel.Name]...)
		}
		if len(fields) > 0 {
			return follow(fields)
		}
	case *ast.CallExpr:
		if g.invocationMode > 0 {
			if len(n.Args) == 1 && g.sourceConversion(ref.file, n.Fun) {
				return g.references(mapSourceRef{ref.file, n.Args[0], ref.env})
			}
			targets, _, _ := g.sourceTargets(mapSourceRef{ref.file, n.Fun, ref.env})
			var out []mapSourceRef
			for _, target := range targets {
				env := g.bindTarget(target, ref, n)
				for _, value := range target.fn.returns {
					out = append(out, mapSourceRef{target.fn.file, value, env})
				}
			}
			if len(out) > 0 {
				return follow(out)
			}
			return []mapSourceRef{ref}
		}
		if ident, ok := n.Fun.(*ast.Ident); ok && (ident.Name == "append" || ident.Name == "make") {
			return followRefsOfArguments(g, ref, n.Args)
		}
		var out []mapSourceRef
		for _, fn := range g.referenceTargets(ref.file, n, ref.env) {
			env := g.bind(fn, ref, n)
			for _, value := range fn.returns {
				out = append(out, mapSourceRef{fn.file, value, env})
			}
		}
		if len(out) > 0 {
			return follow(out)
		}
	}
	return []mapSourceRef{ref}
}

// referenceTargets are the functions a call runs under a value walk's binding.
// The call graph holds every target across call sites; a bound callee value that
// names a function directly narrows them, so two invocations of the same
// callback helper keep their different SQL and queue values. A bound value
// that names none, such as a field or an interface method, keeps the call
// graph's targets.
func (g *mapSourceGraph) referenceTargets(file *mapSourceFile, call *ast.CallExpr, env *mapSourceEnv) []*mapSourceFunction {
	if env == nil {
		return g.callTargets(file, call)
	}
	var targets []*mapSourceFunction
	for _, value := range g.references(mapSourceRef{file, call.Fun, env}) {
		found := g.valueTargets(value.file, value.expr)
		if len(found) == 0 {
			found = g.callTargets(file, call)
		}
		for _, target := range found {
			if !slices.Contains(targets, target) {
				targets = append(targets, target)
			}
		}
	}
	return targets
}

func followRefsOfArguments(g *mapSourceGraph, ref mapSourceRef, args []ast.Expr) []mapSourceRef {
	var out []mapSourceRef
	for _, arg := range args {
		out = append(out, g.references(mapSourceRef{ref.file, arg, ref.env})...)
	}
	return out
}

func (g *mapSourceGraph) compositeField(ref mapSourceRef, literal *ast.CompositeLit, field string) []mapSourceRef {
	var out []mapSourceRef
	structure := g.types[g.compositeType(ref.file, literal)]
	for i, element := range literal.Elts {
		if keyed, ok := element.(*ast.KeyValueExpr); ok {
			if key, ok := keyed.Key.(*ast.Ident); ok && key.Name == field {
				out = append(out, mapSourceRef{ref.file, keyed.Value, ref.env})
			}
			continue
		}
		if structure != nil {
			at := 0
			for _, declared := range structure.Fields.List {
				for _, name := range declared.Names {
					if at == i && name.Name == field {
						out = append(out, mapSourceRef{ref.file, element, ref.env})
					}
					at++
				}
			}
		} else if literal.Type == nil {
			// Elements of a slice of structs may elide their type. Keyed elements above
			// still resolve; unkeyed ones need their enclosing composite's element type.
			if parent, ok := g.parents[literal].(*ast.CompositeLit); ok {
				if array, ok := parent.Type.(*ast.ArrayType); ok {
					copy := *literal
					copy.Type = array.Elt
					return g.compositeField(ref, &copy, field)
				}
			}
		}
	}
	return out
}

func (g *mapSourceGraph) typeName(file *mapSourceFile, expression ast.Expr) string {
	if name, found := g.namedTypes[expression]; found {
		return name
	}
	name := ""
	switch n := expression.(type) {
	case *ast.Ident:
		if n.Obj == nil && types.Universe.Lookup(n.Name) != nil {
			name = n.Name
		} else {
			name = file.pkg + "." + n.Name
		}
	case *ast.SelectorExpr:
		if alias, ok := n.X.(*ast.Ident); ok {
			name = file.imports[alias.Name] + "." + n.Sel.Name
		}
	case *ast.StarExpr:
		name = g.typeName(file, n.X)
	case *ast.ArrayType:
		name = g.typeName(file, n.Elt)
	case *ast.IndexExpr:
		name = g.typeName(file, n.X)
	case *ast.IndexListExpr:
		name = g.typeName(file, n.X)
	}
	g.namedTypes[expression] = name
	return name
}

// A compiled proof is selected through the same incoming environment as SQL.
// A lexical capture is not an invocation of the captured function.
func (g *mapSourceGraph) compiledCall(call *ast.CallExpr, env *mapSourceEnv) (*mapTypedCall, bool) {
	if env != nil {
		owner := g.callOwner(call)
		proof := env.compiled
		if owner == nil || proof == nil || proof.function != owner.syntax || !proof.closed {
			return nil, false
		}
		if result := proof.calls[call]; result != nil && result.closed {
			return result, true
		}
		if !proof.writes {
			return nil, true
		}
		return nil, false
	}
	// Several SSA instantiations can share one source call. Without its bound
	// caller there is no basis for choosing one of those invocation records.
	roots := g.typed.roots[call]
	if len(roots) == 1 && roots[0] != nil && roots[0].closed {
		return roots[0], true
	}
	return nil, false
}

func (g *mapSourceGraph) boundInvocation(fn *mapSourceFunction, call *ast.CallExpr, caller *mapSourceEnv) *mapTypedInvocation {
	result, known := g.compiledCall(call, caller)
	if !known || result == nil || result.skipped {
		return nil
	}
	var matched *mapTypedInvocation
	for _, invocation := range result.invocations {
		if invocation.function != fn.syntax {
			continue
		}
		if matched != nil && matched != invocation {
			return nil // Different captures or arguments require separate contexts.
		}
		matched = invocation
	}
	return matched
}

func (g *mapSourceGraph) bind(fn *mapSourceFunction, caller mapSourceRef, call *ast.CallExpr) *mapSourceEnv {
	return g.bindTarget(mapBoundSource{fn: fn, capture: caller.env}, caller, call)
}

func (g *mapSourceGraph) bindTarget(target mapBoundSource, caller mapSourceRef, call *ast.CallExpr) *mapSourceEnv {
	fn := target.fn
	key := mapSourceBinding{fn, call, caller.env, target.capture, target.receiver}
	if env, found := g.bindings[key]; found {
		return env
	}
	env := &mapSourceEnv{values: map[*ast.Object][]mapSourceRef{}}
	g.madeEnvironment(&g.environments.bindTarget)
	if _, literal := fn.syntax.(*ast.FuncLit); literal {
		env.parent = target.capture
	}
	eachSourceBinding(fn, caller, call, func(object *ast.Object, ref mapSourceRef) {
		env.values[object] = []mapSourceRef{ref}
	})
	if target.receiver.expr != nil && fn.decl.Recv != nil {
		for _, field := range fn.decl.Recv.List {
			for _, name := range field.Names {
				env.values[name.Obj] = []mapSourceRef{target.receiver}
			}
		}
	}
	env.compiled = g.boundInvocation(fn, call, caller.env)
	g.bindings[key] = env
	return env
}

// eachSourceBinding pairs each parameter of fn with the argument call passes it,
// the receiver with the selector's base.
func eachSourceBinding(fn *mapSourceFunction, caller mapSourceRef, call *ast.CallExpr, yield func(*ast.Object, mapSourceRef)) {
	at := 0
	if fn.decl.Type.Params != nil {
		for _, field := range fn.decl.Type.Params.List {
			for _, name := range field.Names {
				if at < len(call.Args) && name.Obj != nil {
					yield(name.Obj, mapSourceRef{caller.file, call.Args[at], caller.env})
				}
				at++
			}
		}
	}
	if fn.decl.Recv != nil {
		if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
			for _, name := range fn.decl.Recv.List[0].Names {
				if name.Obj != nil {
					yield(name.Obj, mapSourceRef{caller.file, selector.X, caller.env})
				}
			}
		}
	}
}

// writer names the graph writer a call runs as the code names it. A call of a
// function value that the call graph shows may be a writer is named by its
// callee expression.
func (g *mapSourceGraph) writer(file *mapSourceFile, call *ast.CallExpr) (string, bool) {
	expression := call.Fun
	key := graphstoretest.CallKey(file.pkg, file.imports, expression)
	prefix := "func:" + graphstoreImportPath + "."
	if name, ok := expression.(*ast.Ident); ok && name.Obj == nil &&
		file.imports["."] == graphstoreImportPath && g.writers[name.Name] {
		return name.Name, true
	}
	if !strings.HasPrefix(key, prefix) {
		if g.typed.writerAt[call] {
			return unseenName(expression), true
		}
		if file.info == nil {
			for _, target := range g.callTargets(file, call) {
				if target.file.pkg == graphstoreImportPath && target.decl.Recv == nil &&
					target.decl.Name != nil && g.writers[target.decl.Name.Name] {
					return unseenName(expression), true
				}
			}
		}
		return "", false
	}
	name := strings.TrimPrefix(key, prefix)
	if !g.writers[name] {
		return "", false
	}
	if file.pkg == graphstoreImportPath {
		return name, true
	}
	if selector, ok := expression.(*ast.SelectorExpr); ok {
		if alias, ok := selector.X.(*ast.Ident); ok {
			return alias.Name + "." + name, true
		}
	}
	return name, true
}

// connect attaches the call graph to the source: each function's callees and
// writes, and the source values each parameter and typed field receives.
func (g *mapSourceGraph) connect() {
	// Return syntax is immutable and shared by unbound target lookup and bound
	// SQL evaluation. The latter still supplies its own call environment.
	for _, fn := range g.functions {
		inputs := func(fields *ast.FieldList) {
			if fields != nil {
				for _, field := range fields.List {
					for _, name := range field.Names {
						if name.Obj != nil {
							g.inputOwners[name.Obj] = fn
						}
					}
				}
			}
		}
		inputs(fn.decl.Type.Params)
		inputs(fn.decl.Recv)
		ast.Inspect(fn.body, func(node ast.Node) bool {
			if _, nested := node.(*ast.FuncLit); nested {
				return false
			}
			if result, ok := node.(*ast.ReturnStmt); ok {
				fn.returns = append(fn.returns, result.Results...)
			}
			return true
		})
	}
	// Resolve field values by their declared struct type, rather than merging every
	// field called "table". Function-valued dependency slots also keep their names.
	for _, file := range g.files {
		ast.Inspect(file.syntax, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.CompositeLit:
				typ := g.compositeType(file, n)
				if typ == "" {
					return true
				}
				for _, element := range n.Elts {
					if keyed, ok := element.(*ast.KeyValueExpr); ok {
						if name, ok := keyed.Key.(*ast.Ident); ok {
							key := typ + "." + name.Name
							g.fields[key] = append(g.fields[key], mapSourceRef{file: file, expr: keyed.Value})
						}
					}
				}
			case *ast.AssignStmt:
				if file.info == nil {
					return true
				}
				// A store into a field is one of that field's values too.
				for i, target := range n.Lhs {
					selector, ok := target.(*ast.SelectorExpr)
					if !ok || len(n.Rhs) != len(n.Lhs) && len(n.Rhs) != 1 {
						continue
					}
					value := n.Rhs[0]
					if len(n.Rhs) == len(n.Lhs) {
						value = n.Rhs[i]
					}
					for _, owner := range g.fieldOwners(file, selector) {
						key := owner + "." + selector.Sel.Name
						g.fields[key] = append(g.fields[key], mapSourceRef{file: file, expr: value})
					}
				}
			}
			return true
		})
	}
	// Attach typed argument sources first. An untyped helper's target can depend
	// on another helper's arguments, so add their finite source edges to a fixed
	// point. Cached unbound facts are invalidated whenever those sources grow.
	type sourceCall struct {
		file *mapSourceFile
		call *ast.CallExpr
	}
	var untyped []sourceCall
	seen := map[*ast.Object]map[ast.Expr]bool{}
	bind := func(file *mapSourceFile, call *ast.CallExpr) bool {
		changed := false
		for _, fn := range g.callTargets(file, call) {
			eachSourceBinding(fn, mapSourceRef{file: file, expr: call}, call, func(object *ast.Object, ref mapSourceRef) {
				if seen[object] == nil {
					seen[object] = map[ast.Expr]bool{}
					for _, prior := range g.objects[object] {
						seen[object][prior.expr] = true
					}
				}
				if !seen[object][ref.expr] {
					seen[object][ref.expr] = true
					g.objects[object] = append(g.objects[object], ref)
					changed = true
				}
			})
		}
		return changed
	}
	for _, file := range g.files {
		ast.Inspect(file.syntax, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if file.info == nil {
					untyped = append(untyped, sourceCall{file, call})
				} else {
					bind(file, call)
				}
			}
			return true
		})
	}
	for {
		changed := false
		for _, site := range untyped {
			changed = bind(site.file, site.call) || changed
		}
		if !changed {
			break
		}
		g.lookup = nil
	}
	for _, file := range g.files {
		ast.Inspect(file.syntax, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				for _, target := range g.callTargets(file, call) {
					site := mapSourceCall{file: file, call: call}
					if !slices.Contains(g.callSites[target], site) {
						g.callSites[target] = append(g.callSites[target], site)
					}
				}
				for _, target := range g.sourceFunctions(g.typed.invoked[call]) {
					site := mapSourceCall{file: file, call: call, callback: true}
					if !slices.Contains(g.callSites[target], site) {
						g.callSites[target] = append(g.callSites[target], site)
					}
				}
			}
			return true
		})
	}
	// SQL target lookup keeps VTA's candidate set, but graph reach never uses
	// that union. A quiet caller cannot inherit another callback's fn.graph.
	for _, fn := range g.functions {
		fn.graph = g.typed.graph[fn.syntax]
		ast.Inspect(fn.body, func(node ast.Node) bool {
			if _, nested := node.(*ast.FuncLit); nested {
				return false
			}
			if call, ok := node.(*ast.CallExpr); ok {
				if len(g.typed.effects[call]) > 0 || g.typed.dispatch[call] {
					fn.parametric = true
				}
				if g.typed.graphAt[call] {
					fn.graph = true
				}
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "CopyFrom" {
					fn.copies = true
				}
				fn.calls = append(fn.calls, g.callTargets(fn.file, call)...)
				fn.calls = append(fn.calls, g.sourceFunctions(g.typed.invoked[call])...)
			}
			return true
		})
	}
	// Reach uses actual call effects, not fn.calls' lookup-only VTA union.
	for changed := true; changed; {
		changed = false
		for _, fn := range g.functions {
			g.environments.root = fn.file.path + " " + fn.name
			if !fn.graph && g.writesGraphIn(fn.file, fn.body, nil, map[*mapSourceFunction]bool{fn: true}) {
				fn.graph, changed = true, true
			}
			if !fn.copies && slices.ContainsFunc(fn.calls, func(callee *mapSourceFunction) bool { return callee.copies }) {
				fn.copies, changed = true, true
			}
		}
	}
	// Bound compiled records certify the contexts they resolved. Other incoming
	// source bindings still apply residual effects in their own environments.
	for _, fn := range g.functions {
		g.environments.root = fn.file.path + " " + fn.name
		if !fn.parametric || fn.graph {
			continue
		}
		for _, env := range g.sourceContexts(fn, map[*mapSourceFunction]bool{}) {
			if g.writesGraphIn(fn.file, fn.body, env, map[*mapSourceFunction]bool{fn: true}) {
				fn.graph = true
			}
		}
	}
}

func (g *mapSourceGraph) strings(ref mapSourceRef, active map[ast.Expr]bool) []built {
	if ref.expr == nil || active[ref.expr] {
		return placeholder("recursive source value")
	}
	active[ref.expr] = true
	defer delete(active, ref.expr)
	scan := newRemovalScan()
	scan.files = g.positions
	scan.resolve = func(_ *scannedFile, expression ast.Expr) ([]built, bool) {
		switch n := expression.(type) {
		case *ast.Ident, *ast.SelectorExpr:
			refs := g.references(mapSourceRef{ref.file, expression, ref.env})
			var values []built
			for _, next := range refs {
				if next.expr != expression {
					values = append(values, g.strings(next, active)...)
				}
			}
			if len(values) > 0 {
				return evaluation{scan: scan, file: ref.file.scannedFile}.borrowed(expression, distinct(values)), true
			}
		case *ast.CallExpr:
			if _, ok := ref.file.formatAt(n); ok {
				return nil, false
			}
			if selector, ok := n.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Join" && len(n.Args) == 2 {
				if pkg, ok := selector.X.(*ast.Ident); ok && ref.file.imports[pkg.Name] == "strings" {
					var parts []string
					for _, next := range g.references(mapSourceRef{ref.file, n.Args[0], ref.env}) {
						for _, value := range g.strings(next, active) {
							parts = append(parts, value.text())
						}
					}
					delimiters := g.strings(mapSourceRef{ref.file, n.Args[1], ref.env}, active)
					if len(parts) > 0 && len(delimiters) == 1 {
						return []built{{{text: strings.Join(parts, delimiters[0].text()), line: g.positions.Position(n.Pos()).Line, borrowed: true}}}, true
					}
				}
			}
			refs := g.references(mapSourceRef{ref.file, expression, ref.env})
			var values []built
			for _, next := range refs {
				if next.expr != expression {
					values = append(values, g.strings(next, active)...)
				}
			}
			if len(values) > 0 {
				return evaluation{scan: scan, file: ref.file.scannedFile}.borrowed(expression, distinct(values)), true
			}
		}
		return nil, false
	}
	return evaluation{scan: scan, file: ref.file.scannedFile}.value(ref.expr)
}

// queryStrings follows the producer of a range's work back through helper calls and
// registrations to its Query/QueryRow input. SQL in unrelated callers is not a queue.
func (g *mapSourceGraph) queryStrings(ref mapSourceRef, active map[ast.Node]bool) []mapQuery {
	if ref.expr == nil || active[ref.expr] {
		return nil
	}
	if name, ok := ast.Unparen(ref.expr).(*ast.Ident); ok && g.handles[name.Obj] {
		return nil
	}
	active[ref.expr] = true
	defer delete(active, ref.expr)
	var queries []mapQuery
	switch n := ast.Unparen(ref.expr).(type) {
	case *ast.Ident:
		refs, bound := ref.env.lookup(n.Obj)
		if !bound {
			refs = g.objects[n.Obj]
			if len(refs) == 0 {
				refs = g.globals[ref.file.pkg+"."+n.Name]
			}
		}
		for _, next := range sourceRefsWithEnv(refs, ref.env) {
			queries = append(queries, g.queryStrings(next, active)...)
		}
		for _, next := range sourceRefsWithEnv(g.flow[n.Obj], ref.env) {
			queries = append(queries, g.queryStrings(next, active)...)
		}
	case *ast.SelectorExpr:
		for _, next := range g.references(ref) {
			if next.expr != ref.expr {
				queries = append(queries, g.queryStrings(next, active)...)
			}
		}
		queries = append(queries, g.queryStrings(mapSourceRef{ref.file, n.X, ref.env}, active)...)
	case *ast.UnaryExpr:
		queries = append(queries, g.queryStrings(mapSourceRef{ref.file, n.X, ref.env}, active)...)
	case *ast.StarExpr:
		queries = append(queries, g.queryStrings(mapSourceRef{ref.file, n.X, ref.env}, active)...)
	case *ast.BinaryExpr:
		queries = append(queries, g.queryStrings(mapSourceRef{ref.file, n.X, ref.env}, active)...)
		queries = append(queries, g.queryStrings(mapSourceRef{ref.file, n.Y, ref.env}, active)...)
	case *ast.IndexExpr:
		queries = append(queries, g.queryStrings(mapSourceRef{ref.file, n.X, ref.env}, active)...)
	case *ast.CallExpr:
		for _, arg := range n.Args {
			queries = append(queries, g.queryStrings(mapSourceRef{ref.file, arg, ref.env}, active)...)
		}
	}
	ast.Inspect(ref.expr, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		queries = append(queries, g.queriesAtCall(mapSourceRef{ref.file, call, ref.env}, call, active)...)
		return true
	})
	return queries
}

func (g *mapSourceGraph) queriesAtCall(ref mapSourceRef, call *ast.CallExpr, active map[ast.Node]bool) []mapQuery {
	var queries []mapQuery
	if selector, ok := call.Fun.(*ast.SelectorExpr); ok && (selector.Sel.Name == "Query" || selector.Sel.Name == "QueryRow") && len(call.Args) > 1 {
		for _, value := range g.strings(mapSourceRef{ref.file, call.Args[1], ref.env}, map[ast.Expr]bool{}) {
			queries = append(queries, mapQuery{file: ref.file.path, line: g.positions.Position(call.Pos()).Line, sql: value.text()})
		}
	}
	for _, fn := range g.callTargets(ref.file, call) {
		if active[fn.body] {
			continue
		}
		active[fn.body] = true
		env := g.bind(fn, ref, call)
		ast.Inspect(fn.body, func(node ast.Node) bool {
			if inner, ok := node.(*ast.CallExpr); ok {
				queries = append(queries, g.queriesAtCall(mapSourceRef{fn.file, inner, env}, inner, active)...)
			}
			return true
		})
		delete(active, fn.body)
	}
	return queries
}

func (g *mapSourceGraph) writesGraph(file *mapSourceFile, node ast.Node) bool {
	return g.writesGraphIn(file, node, nil, map[*mapSourceFunction]bool{})
}

func (g *mapSourceGraph) writesGraphIn(file *mapSourceFile, node ast.Node, env *mapSourceEnv, active map[*mapSourceFunction]bool) bool {
	writes := false
	ast.Inspect(node, func(node ast.Node) bool {
		if _, nested := node.(*ast.FuncLit); nested {
			return false
		}
		if call, ok := node.(*ast.CallExpr); ok {
			writes = g.callGraph(file, call, env, active) || writes
		}
		// Continue checking other invocation effects even after a known write.
		return true
	})
	return writes
}

func (g *mapSourceGraph) queues() (map[string]map[string]bool, []error) {
	queues := map[string]map[string]bool{}
	var failures []error
	seen := map[string]bool{}
	add := func(query mapQuery) {
		key := query.file + ":" + strconv.Itoa(query.line) + ":" + query.sql
		if seen[key] {
			return
		}
		seen[key] = true
		selected, err := mapWorkSelectionsWithFunctions(query.sql, g.primaryKeys, g.workFunctions)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s:%d: %w", query.file, query.line, err))
			return
		}
		for table, columns := range selected {
			if queues[table] == nil {
				queues[table] = map[string]bool{}
			}
			maps.Copy(queues[table], columns)
		}
	}
	type queueVisit struct {
		function   *mapSourceFunction
		env        *mapSourceEnv
		registered bool
	}
	var visit func(*mapSourceFunction, *mapSourceEnv, bool, map[*mapSourceFunction]bool)
	visited := map[queueVisit]bool{}
	visit = func(fn *mapSourceFunction, env *mapSourceEnv, registered bool, active map[*mapSourceFunction]bool) {
		if active[fn] {
			return
		}
		active[fn] = true
		defer delete(active, fn)
		key := queueVisit{fn, env, registered}
		if visited[key] {
			return
		}
		visited[key] = true
		g.madeEnvironment(&g.environments.queueVisits)
		ast.Inspect(fn.body, func(node ast.Node) bool {
			if _, nested := node.(*ast.FuncLit); nested {
				return false
			}
			switch loop := node.(type) {
			case *ast.RangeStmt:
				if !registered && !g.writesGraphIn(fn.file, loop.Body, env, map[*mapSourceFunction]bool{}) {
					return true
				}
				for _, query := range g.queryStrings(mapSourceRef{fn.file, loop.X, env}, map[ast.Node]bool{}) {
					add(query)
				}
				if registered {
					bound := &mapSourceEnv{values: map[*ast.Object][]mapSourceRef{}, parent: env}
					g.madeEnvironment(&g.environments.queueVisits)
					if env != nil {
						bound.compiled = env.compiled
					}
					if name, ok := loop.Value.(*ast.Ident); ok {
						bound.values[name.Obj] = []mapSourceRef{{fn.file, loop.X, env}}
					}
					ast.Inspect(loop.Body, func(node ast.Node) bool {
						if call, ok := node.(*ast.CallExpr); ok {
							for _, target := range g.callTargets(fn.file, call) {
								visit(target, g.bind(target, mapSourceRef{fn.file, call, bound}, call), true, active)
							}
						}
						return true
					})
				}
			case *ast.ForStmt:
				if registered || g.writesGraphIn(fn.file, loop.Body, env, map[*mapSourceFunction]bool{}) {
					if loop.Cond != nil {
						for _, query := range g.queryStrings(mapSourceRef{fn.file, loop.Cond, env}, map[ast.Node]bool{}) {
							add(query)
						}
					}
					ast.Inspect(loop.Body, func(node ast.Node) bool {
						call, ok := node.(*ast.CallExpr)
						if !ok || !g.writesGraphIn(fn.file, call, env, map[*mapSourceFunction]bool{}) {
							return true
						}
						for _, argument := range call.Args {
							for _, query := range g.queryStrings(mapSourceRef{fn.file, argument, env}, map[ast.Node]bool{}) {
								add(query)
							}
						}
						return true
					})
				}
			}
			return true
		})
		combined := g.drainCombiner(fn, env)
		// Every graph-reaching function is a root below, with all of its source
		// arguments in the solved graph. Only registrations need another visit
		// carrying the particular caller environment and the registered flag.
		if !registered && !combined {
			return
		}
		ast.Inspect(fn.body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				for _, target := range g.callTargets(fn.file, call) {
					visit(target, g.bind(target, mapSourceRef{fn.file, call, env}, call), true, active)
				}
			}
			return true
		})
	}
	for _, fn := range g.functions {
		g.environments.root = fn.file.path + " " + fn.name
		if fn.graph || fn.parametric {
			for _, env := range g.sourceContexts(fn, map[*mapSourceFunction]bool{}) {
				visit(fn, env, false, map[*mapSourceFunction]bool{})
			}
		}
	}
	failures = append(failures, g.invocationFailures...)
	return queues, failures
}

// A straight-line pass that invokes several drains registers those drains together.
// A loop with independent arms is not such a registration: each arm must itself
// supply graph work. This keeps an unrelated index arm out of a graph-writing tick.
func (g *mapSourceGraph) drainCombiner(fn *mapSourceFunction, env *mapSourceEnv) bool {
	if !fn.graph {
		return false
	}
	for _, statement := range fn.body.List {
		switch statement.(type) {
		case *ast.AssignStmt, *ast.ExprStmt, *ast.ReturnStmt:
		default:
			return false
		}
	}
	drains := map[*mapSourceFunction]bool{}
	for _, target := range fn.calls {
		ast.Inspect(target.body, func(node ast.Node) bool {
			switch node.(type) {
			case *ast.RangeStmt, *ast.ForStmt:
				drains[target] = true
				return false
			}
			return true
		})
	}
	return len(drains) > 1 && g.writesGraphIn(fn.file, fn.body, env, map[*mapSourceFunction]bool{fn: true})
}

type mapQuery struct {
	file string
	line int
	sql  string
}

func mapSourcePath(path string) string { return strings.TrimPrefix(path, dispatchSourcePrefix) }

func (g *mapSourceGraph) inside(file *mapSourceFile, node ast.Node) string {
	if fn := g.owners[node]; fn != nil {
		return fn.name
	}
	for parent := node; parent != nil; parent = g.parents[parent] {
		if spec, ok := parent.(*ast.ValueSpec); ok {
			var names []string
			for _, name := range spec.Names {
				names = append(names, name.Name)
			}
			return strings.Join(names, ", ")
		}
	}
	return "package-level declaration"
}

type mapBoundSource struct {
	fn       *mapSourceFunction
	capture  *mapSourceEnv
	receiver mapSourceRef
}

type mapSourceCall struct {
	file     *mapSourceFile
	call     *ast.CallExpr
	callback bool
}

func (g *mapSourceGraph) callOwner(node ast.Node) *mapSourceFunction {
	for node != nil {
		switch syntax := node.(type) {
		case *ast.FuncDecl:
			return g.declarations[syntax]
		case *ast.FuncLit:
			return g.literals[syntax]
		}
		node = g.parents[node]
	}
	return nil
}

func (g *mapSourceGraph) formalSource(object *ast.Object) bool {
	owner := g.inputOwners[object]
	if owner == nil || g.invocationRoot == nil {
		return owner != nil
	}
	for fn := g.callOwner(g.invocationRoot.call); fn != nil; fn = g.callOwner(g.parents[fn.syntax]) {
		if fn == owner {
			return true
		}
	}
	return false
}

// Only an exact formal receiver/field leaf can be deferred to a caller. A
// lookup, Phi-like assignment union or factory expression is not such a leaf.
func (g *mapSourceGraph) formalReceiver(ref mapSourceRef) bool {
	expression := ast.Unparen(ref.expr)
	for {
		switch value := expression.(type) {
		case *ast.SelectorExpr:
			expression = ast.Unparen(value.X)
		case *ast.StarExpr:
			expression = ast.Unparen(value.X)
		case *ast.Ident:
			if value.Obj == nil {
				return false
			}
			if _, parameter := value.Obj.Decl.(*ast.Field); !parameter {
				return false
			}
			_, bound := ref.env.lookup(value.Obj)
			return !bound && g.formalSource(value.Obj)
		default:
			return false
		}
	}
}

// callbackElements applies a slice projection in the same environment as its
// SQL arguments. Field assignments retain the receiver and the mutator's inputs.
func (g *mapSourceGraph) callbackElements(ref mapSourceRef) ([]mapSourceRef, bool, bool) {
	g.invocationMode++
	defer func() { g.invocationMode-- }()
	type fieldKey struct {
		base  mapSourceRef
		field string
	}
	fields := map[fieldKey]bool{}
	active := map[mapSourceRef]bool{}
	var visit func(mapSourceRef) ([]mapSourceRef, bool, bool)
	visit = func(ref mapSourceRef) ([]mapSourceRef, bool, bool) {
		if active[ref] {
			return nil, false, false
		}
		active[ref] = true
		defer delete(active, ref)
		var found []mapSourceRef
		complete, deferred := true, false
		add := func(source mapSourceRef) {
			values, known, formal := visit(source)
			found = append(found, values...)
			complete, deferred = complete && known, deferred || formal
		}
		for _, value := range g.references(ref) {
			switch expression := ast.Unparen(value.expr).(type) {
			case *ast.Ident:
				if expression.Name == "nil" && expression.Obj == nil {
					continue
				}
				if expression.Obj != nil && g.formalSource(expression.Obj) {
					if _, bound := value.env.lookup(expression.Obj); !bound {
						deferred = true
						continue
					}
				}
				complete = false
			case *ast.CompositeLit:
				if _, array := expression.Type.(*ast.ArrayType); !array {
					complete = false
					continue
				}
				for _, element := range expression.Elts {
					if keyed, ok := element.(*ast.KeyValueExpr); ok {
						element = keyed.Value
					}
					found = append(found, mapSourceRef{value.file, element, value.env})
				}
			case *ast.CallExpr:
				name, builtin := expression.Fun.(*ast.Ident)
				if !builtin || name.Name != "append" || name.Obj != nil || len(expression.Args) == 0 {
					complete = false
					continue
				}
				add(mapSourceRef{value.file, expression.Args[0], value.env})
				for _, argument := range expression.Args[1:] {
					source := mapSourceRef{value.file, argument, value.env}
					if expression.Ellipsis.IsValid() {
						add(source)
					} else {
						found = append(found, source)
					}
				}
			case *ast.SelectorExpr:
				if g.formalReceiver(value) {
					deferred = true
					continue
				}
				for _, base := range g.references(mapSourceRef{value.file, expression.X, value.env}) {
					literal, known := ast.Unparen(base.expr).(*ast.CompositeLit)
					if !known {
						complete = false
						continue
					}
					key := fieldKey{base, expression.Sel.Name}
					if fields[key] {
						continue // A repeated field closes an append/store union.
					}
					fields[key] = true
					for _, initial := range g.compositeField(base, literal, key.field) {
						add(initial)
					}
					for _, stored := range g.fields[g.compositeType(base.file, literal)+"."+key.field] {
						assignment, ok := g.parents[stored.expr].(*ast.AssignStmt)
						owner := g.callOwner(stored.expr)
						if !ok || owner == nil {
							continue
						}
						for at, target := range assignment.Lhs {
							field, ok := target.(*ast.SelectorExpr)
							if !ok || field.Sel.Name != key.field ||
								len(assignment.Rhs) != len(assignment.Lhs) || assignment.Rhs[at] != stored.expr {
								continue
							}
							owner.parametric = true
							for _, env := range g.sourceContexts(owner, map[*mapSourceFunction]bool{}) {
								for _, receiver := range g.references(mapSourceRef{stored.file, field.X, env}) {
									if receiver == base {
										if g.parents[assignment] != owner.body {
											complete = false
										} else {
											add(mapSourceRef{stored.file, stored.expr, env})
										}
									} else if _, concrete := ast.Unparen(receiver.expr).(*ast.CompositeLit); !concrete {
										complete = false
									}
								}
							}
						}
					}
					delete(fields, key)
				}
			default:
				complete = false
			}
		}
		return found, complete, deferred
	}
	return visit(ref)
}

func (g *mapSourceGraph) sourceTargets(ref mapSourceRef) ([]mapBoundSource, bool, bool) {
	g.invocationMode++
	defer func() { g.invocationMode-- }()
	var found []mapBoundSource
	complete, deferred := true, false
	for _, value := range g.references(ref) {
		switch expression := ast.Unparen(value.expr).(type) {
		case *ast.Ident:
			if expression.Name == "nil" && expression.Obj == nil {
				continue
			}
			if expression.Obj != nil {
				if _, parameter := expression.Obj.Decl.(*ast.Field); parameter {
					if _, bound := value.env.lookup(expression.Obj); !bound {
						if g.formalSource(expression.Obj) {
							deferred = true
						} else {
							complete = false
						}
						continue
					}
				}
			}
			targets := g.valueTargets(value.file, expression)
			if len(targets) == 0 {
				complete = false
			}
			for _, fn := range targets {
				target := mapBoundSource{fn: fn}
				if !slices.Contains(found, target) {
					found = append(found, target)
				}
			}
		case *ast.FuncLit:
			if fn := g.literals[expression]; fn != nil {
				target := mapBoundSource{fn: fn, capture: value.env}
				if !slices.Contains(found, target) {
					found = append(found, target)
				}
			} else {
				complete = false
			}
		case *ast.SelectorExpr:
			if alias, ok := expression.X.(*ast.Ident); ok && alias.Obj == nil && value.file.imports[alias.Name] != "" {
				targets := g.byCall["func:"+value.file.imports[alias.Name]+"."+expression.Sel.Name]
				if len(targets) == 0 {
					complete = false
				}
				for _, fn := range targets {
					target := mapBoundSource{fn: fn}
					if !slices.Contains(found, target) {
						found = append(found, target)
					}
				}
				continue
			}
			matched := false
			for _, base := range g.references(mapSourceRef{value.file, expression.X, value.env}) {
				if g.formalReceiver(base) {
					deferred, matched = true, true
					continue
				}
				if input, ok := ast.Unparen(base.expr).(*ast.Ident); ok && input.Obj != nil {
					if _, parameter := input.Obj.Decl.(*ast.Field); parameter {
						if _, bound := base.env.lookup(input.Obj); !bound {
							if g.formalSource(input.Obj) {
								deferred = true
								matched = true
							}
							continue
						}
					}
				}
				var names []string
				if literal, ok := ast.Unparen(base.expr).(*ast.CompositeLit); ok {
					names = []string{g.compositeType(base.file, literal)}
				} else {
					names = g.untypedTypes(base.file, base.expr)
				}
				for _, name := range names {
					at := strings.LastIndex(name, ".")
					if at < 0 {
						continue
					}
					for _, fn := range g.byCall["method:"+name[:at]+"."+expression.Sel.Name] {
						if strings.TrimPrefix(graphstoretest.ReceiverName(fn.decl.Recv), "*") == name[at+1:] {
							matched = true
							target := mapBoundSource{fn: fn, receiver: base}
							if !slices.Contains(found, target) {
								found = append(found, target)
							}
						}
					}
				}
			}
			complete = complete && matched
		default:
			complete = false
		}
	}
	return found, complete, deferred
}

func (g *mapSourceGraph) sourceFailure(file *mapSourceFile, call *ast.CallExpr, detail string) {
	innerFile, innerCall := file, call
	if g.invocationRoot != nil {
		file, call = g.invocationRoot.file, g.invocationRoot.call
	}
	if g.invocationReported[call] {
		return
	}
	g.invocationReported[call] = true
	g.invocationFailures = append(g.invocationFailures, fmt.Errorf("%s: unresolved graph-relevant source invocation in %s: %s (inner %s in %s)",
		g.positions.Position(call.Pos()), g.inside(file, call), detail,
		g.positions.Position(innerCall.Pos()), g.inside(innerFile, innerCall)))
}

func (g *mapSourceGraph) callbackGraph(ref mapSourceRef, rootFile *mapSourceFile, root *ast.CallExpr, arguments []ast.Expr, active map[*mapSourceFunction]bool) bool {
	targets, complete, deferred := g.sourceTargets(ref)
	if deferred {
		owner := g.callOwner(root)
		if g.invocationRoot != nil {
			owner = g.callOwner(g.invocationRoot.call)
		}
		if owner != nil {
			owner.parametric = true
		}
	}
	if !complete {
		g.sourceFailure(rootFile, root, "callback value has no complete bound producer")
	}
	writes := false
	for _, target := range targets {
		if target.fn.file.pkg == graphstoreImportPath && target.fn.decl.Recv == nil &&
			target.fn.decl.Name != nil && g.writers[target.fn.decl.Name.Name] {
			writes = true
			continue
		}
		if active[target.fn] {
			g.sourceFailure(rootFile, root, "recursive bound callback")
			continue
		}
		active[target.fn] = true
		env := &mapSourceEnv{values: map[*ast.Object][]mapSourceRef{}}
		g.madeEnvironment(&g.environments.callbackGraph)
		if _, literal := target.fn.syntax.(*ast.FuncLit); literal {
			env.parent = target.capture
		}
		at := 0
		for _, field := range target.fn.decl.Type.Params.List {
			for _, name := range field.Names {
				if at < len(arguments) {
					env.values[name.Obj] = []mapSourceRef{{rootFile, arguments[at], ref.env}}
				}
				at++
			}
		}
		if target.receiver.expr != nil && target.fn.decl.Recv != nil {
			for _, field := range target.fn.decl.Recv.List {
				for _, name := range field.Names {
					env.values[name.Obj] = []mapSourceRef{target.receiver}
				}
			}
		}
		writes = g.writesGraphIn(target.fn.file, target.fn.body, env, active) || writes
		delete(active, target.fn)
	}
	return writes
}

func (g *mapSourceGraph) sourceConversion(file *mapSourceFile, expression ast.Expr) bool {
	var name *ast.Ident
	switch value := expression.(type) {
	case *ast.Ident:
		name = value
		if value.Obj != nil && value.Obj.Kind == ast.Typ {
			return true
		}
	case *ast.SelectorExpr:
		name = value.Sel
	case *ast.IndexExpr:
		return g.sourceConversion(file, value.X)
	case *ast.IndexListExpr:
		return g.sourceConversion(file, value.X)
	}
	if file.info != nil && name != nil {
		_, typeName := file.info.Uses[name].(*types.TypeName)
		return typeName
	}
	return false
}

func (g *mapSourceGraph) functionArgument(file *mapSourceFile, expression ast.Expr) bool {
	switch value := ast.Unparen(expression).(type) {
	case *ast.FuncLit:
		return true
	case *ast.Ident:
		if file.info != nil {
			object := file.info.Uses[value]
			if object == nil {
				object = file.info.Defs[value]
			}
			if object != nil {
				_, function := types.Unalias(object.Type()).Underlying().(*types.Signature)
				return function
			}
		}
		if value.Obj != nil {
			if value.Obj.Kind == ast.Fun {
				return true
			}
			if field, ok := value.Obj.Decl.(*ast.Field); ok {
				_, function := field.Type.(*ast.FuncType)
				return function
			}
		}
	case *ast.SelectorExpr:
		if file.info != nil {
			object := file.info.Uses[value.Sel]
			if object != nil {
				_, function := types.Unalias(object.Type()).Underlying().(*types.Signature)
				return function
			}
		}
	}
	return false
}

func (g *mapSourceGraph) callGraph(file *mapSourceFile, call *ast.CallExpr, env *mapSourceEnv, active map[*mapSourceFunction]bool) bool {
	if g.invocationRoot == nil {
		g.invocationRoot = &mapSourceCall{file: file, call: call}
		defer func() { g.invocationRoot = nil }()
	}
	if result, known := g.compiledCall(call, env); known {
		return result != nil && result.writes
	}
	if g.typed.known[call] && !g.typed.dispatch[call] {
		writes := g.typed.graphAt[call]
		for _, effect := range g.typed.effects[call] {
			if !effect.elements {
				writes = g.callbackGraph(mapSourceRef{file, effect.value, env}, file, call, nil, active) || writes
				continue
			}
			values, complete, deferred := g.callbackElements(mapSourceRef{file, effect.value, env})
			if deferred {
				if owner := g.callOwner(g.invocationRoot.call); owner != nil {
					owner.parametric = true
				}
			}
			if !complete {
				g.sourceFailure(file, call, "callback slice has no complete bound producer")
			}
			for _, value := range values {
				writes = g.callbackGraph(value, file, call, nil, active) || writes
			}
		}
		return writes
	}
	key := graphstoretest.CallKey(file.pkg, file.imports, call.Fun)
	if strings.HasPrefix(key, "func:"+graphstoreImportPath+".") &&
		g.writers[strings.TrimPrefix(key, "func:"+graphstoreImportPath+".")] {
		return true
	}
	if g.sourceConversion(file, call.Fun) {
		return false
	}
	if name, ok := call.Fun.(*ast.Ident); ok && name.Obj == nil && types.Universe.Lookup(name.Name) != nil &&
		len(g.byCall["func:"+file.pkg+"."+name.Name]) == 0 && len(g.globals[file.pkg+"."+name.Name]) == 0 {
		return false
	}
	if key == "func:time.AfterFunc" || key == "func:runtime.AddCleanup" {
		if len(call.Args) > 1 {
			var arguments []ast.Expr
			if key == "func:runtime.AddCleanup" {
				arguments = call.Args[2:]
			}
			return g.callbackGraph(mapSourceRef{file, call.Args[1], env}, file, call, arguments, active)
		}
		g.sourceFailure(file, call, "missing runtime callback")
		return false
	}
	targets, complete, deferred := g.sourceTargets(mapSourceRef{file, call.Fun, env})
	if deferred {
		if owner := g.callOwner(g.invocationRoot.call); owner != nil {
			owner.parametric = true
		}
	}
	if !complete && len(targets) == 0 {
		if strings.HasPrefix(key, "func:") {
			for _, argument := range call.Args {
				if g.functionArgument(file, argument) {
					g.callbackGraph(mapSourceRef{file, argument, env}, file, call, nil, active)
					g.sourceFailure(file, call, "foreign callback invocation has no source contract")
				}
			}
			return false
		}
		if selector, ok := call.Fun.(*ast.SelectorExpr); ok && len(g.untypedTypes(file, selector.X)) > 0 {
			return false
		}
		g.sourceFailure(file, call, "callee value has no complete bound producer")
	}
	if !complete && len(targets) > 0 {
		g.sourceFailure(file, call, "callee has an unresolved branch beside its known targets")
	}
	writes := false
	for _, target := range targets {
		if active[target.fn] {
			g.sourceFailure(file, call, "recursive source call binding")
			continue
		}
		active[target.fn] = true
		writes = g.writesGraphIn(target.fn.file, target.fn.body, g.bindTarget(target, mapSourceRef{file, call, env}, call), active) || writes
		delete(active, target.fn)
	}
	return writes
}

func (g *mapSourceGraph) sourceContexts(fn *mapSourceFunction, active map[*mapSourceFunction]bool) []*mapSourceEnv {
	if contexts, known := g.contexts[fn]; known {
		return contexts
	}
	if !fn.parametric || len(g.callSites[fn]) == 0 {
		return []*mapSourceEnv{nil}
	}
	if active[fn] {
		return nil
	}
	active[fn] = true
	defer delete(active, fn)
	var found []*mapSourceEnv
	for _, site := range g.callSites[fn] {
		caller := g.callOwner(site.call)
		contexts := []*mapSourceEnv{nil}
		if caller != nil {
			if active[caller] {
				g.sourceFailure(site.file, site.call, "recursive queue registration binding")
				continue
			}
			contexts = g.sourceContexts(caller, active)
		}
		for _, env := range contexts {
			compiled, known := g.compiledCall(site.call, env)
			if known && compiled != nil && compiled.skipped {
				continue
			}
			if site.callback {
				if known {
					invoked := false
					if compiled != nil {
						for _, target := range compiled.invocations {
							invoked = invoked || target.function == fn.syntax
						}
					}
					if !invoked {
						continue
					}
				}
				bound := &mapSourceEnv{values: map[*ast.Object][]mapSourceRef{}}
				g.madeEnvironment(&g.environments.sourceContexts)
				if _, literal := fn.syntax.(*ast.FuncLit); literal {
					bound.parent = env
				}
				if fn.decl.Type.Params.NumFields() == 0 {
					bound.compiled = g.boundInvocation(fn, site.call, env)
				}
				found = append(found, bound)
				continue
			}
			targets, complete, _ := g.sourceTargets(mapSourceRef{site.file, site.call.Fun, env})
			if !complete {
				g.sourceFailure(site.file, site.call, "queue callback target has no complete binding")
			}
			for _, target := range targets {
				if target.fn == fn {
					bound := g.bindTarget(target, mapSourceRef{site.file, site.call, env}, site.call)
					if !slices.Contains(found, bound) {
						found = append(found, bound)
					}
				}
			}
		}
	}
	g.contexts[fn] = found
	return found
}

// mapSourceEnvironments counts the per-call environments the source layer
// makes: those bindTarget binds, those callbackGraph binds for a callback, those
// sourceContexts binds for a queue callback, and the queue visits with the
// environments they bind. perRoot holds the count each top-level function of
// the layer's passes made, under root's name.
type mapSourceEnvironments struct {
	bindTarget, callbackGraph, sourceContexts, queueVisits int
	root                                                   string
	perRoot                                                map[string]int
}

func (g *mapSourceGraph) madeEnvironment(kind *int) {
	*kind++
	g.environments.perRoot[g.environments.root]++
}
