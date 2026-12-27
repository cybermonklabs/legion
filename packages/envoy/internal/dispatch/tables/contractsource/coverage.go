package contractsource

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"
)

// InventoryCoverage is the independently expected source execution account.
type InventoryCoverage struct {
	Inputs          Inputs            `json:"inputs"`
	Entries         []InventoryEntry  `json:"entries"`
	API             string            `json:"api"`
	SummaryDigest   string            `json:"summary_digest,omitempty"`
	RepositoryFiles map[string]string `json:"repository_files"`
	Packages        []string          `json:"packages"`
}

type inventorySyntax struct {
	program *Program
	pkg     *packages.Package
	parents map[ast.Node]ast.Node
	files   map[*token.File]string
	calls   map[token.Pos]*ast.CallExpr
}

// ExpectedCoverage derives entries from selected syntax and compiler types, without reading SSA.
func ExpectedCoverage(program *Program) (InventoryCoverage, error) {
	result := InventoryCoverage{}
	pkgs, err := inventoryPackages(program)
	if err != nil {
		return result, err
	}
	result.Inputs = program.Inputs
	result.API = APIIdentity()
	result.RepositoryFiles, err = RepositoryFiles(os.DirFS(program.Root))
	if err != nil {
		return result, err
	}
	operational, err := operationalPackages(program)
	if err != nil {
		return result, err
	}
	result.Packages = slices.Sorted(maps.Keys(operational))
	seen := make(map[InventoryKey]bool)
	for _, pkg := range pkgs {
		if pkg.Types == types.Unsafe {
			continue
		}
		syntax, err := newInventorySyntax(program, pkg)
		if err != nil {
			return result, err
		}
		add := func(entry InventoryEntry) {
			if err != nil {
				return
			}
			if seen[entry.Key] {
				err = fmt.Errorf("inventory coverage: duplicate expected entry %+v", entry.Key)
				return
			}
			seen[entry.Key] = true
			result.Entries = append(result.Entries, entry)
		}
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				switch decl := decl.(type) {
				case *ast.FuncDecl:
					entry, failure := syntax.body(decl)
					if failure != nil {
						return result, failure
					}
					add(entry)
				case *ast.GenDecl:
					if decl.Tok != token.VAR {
						continue
					}
					for _, spec := range decl.Specs {
						for _, value := range spec.(*ast.ValueSpec).Values {
							entry, failure := syntax.initializer(value)
							if failure != nil {
								return result, failure
							}
							add(entry)
						}
					}
				}
			}
			ast.Inspect(file, func(node ast.Node) bool {
				if err != nil || node == nil {
					return false
				}
				switch node := node.(type) {
				case *ast.FuncLit:
					entry, failure := syntax.body(node)
					if failure != nil {
						err = failure
						return false
					}
					add(entry)
				case *ast.RangeStmt:
					if inventorySignature(pkg.TypesInfo.TypeOf(node.X)) != nil {
						entry, failure := syntax.body(node)
						if failure != nil {
							err = failure
							return false
						}
						add(entry)
						entry, failure = syntax.iterator(node)
						if failure != nil {
							err = failure
							return false
						}
						add(entry)
					}
				case *ast.CallExpr:
					if syntax.runtime(node) {
						entry, include, failure := syntax.call(node)
						if failure != nil {
							err = failure
							return false
						}
						if include {
							add(entry)
						}
					}
				}
				if expr, ok := node.(ast.Expr); ok && syntax.runtime(expr) {
					entry, include, failure := syntax.functionValue(expr)
					if failure != nil {
						err = failure
						return false
					}
					if include {
						add(entry)
					}
				}
				return true
			})
			if err != nil {
				return result, err
			}
		}
	}
	sortInventory(result.Entries)
	return result, nil
}

// VerifyInventory refuses omissions, extra entries, duplicates and changed input or typed identities.
func VerifyInventory(program *Program, analyzed ExecutionInventory) error {
	if err := verifyInventoryEntries(program, analyzed); err != nil {
		return err
	}
	mapped, err := BuildInventory(program)
	if err != nil {
		return err
	}
	functions := make(map[*ssa.Function]bool, len(mapped.Functions))
	for _, fn := range mapped.Functions {
		functions[fn] = true
	}
	seenFunctions := make(map[*ssa.Function]bool, len(analyzed.Functions))
	for _, fn := range analyzed.Functions {
		if fn == nil || !functions[fn] || seenFunctions[fn] {
			return fmt.Errorf("inventory coverage: missing, duplicate or unexpected compiler body mapping")
		}
		seenFunctions[fn] = true
	}
	if len(seenFunctions) != len(functions) {
		return fmt.Errorf("inventory coverage: missing compiler body mapping")
	}
	witnesses := make(map[InventoryKey]InventoryEntry, len(mapped.Entries))
	for _, entry := range mapped.Entries {
		witnesses[entry.Key] = entry
	}
	for _, entry := range analyzed.Entries {
		want := witnesses[entry.Key]
		if entry.Function == nil || entry.Function != want.Function || entry.Unmapped != want.Unmapped || !slices.Equal(entry.Instructions, want.Instructions) {
			return fmt.Errorf("inventory coverage: missing or changed compiler execution mapping for %+v", entry.Key)
		}
	}
	return nil
}

func verifyInventoryEntries(program *Program, analyzed ExecutionInventory) error {
	expected, err := ExpectedCoverage(program)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(expected.Inputs, analyzed.Inputs) {
		return fmt.Errorf("inventory coverage: analyzed inputs differ from the verified load")
	}
	remaining := make(map[InventoryKey]InventoryEntry, len(expected.Entries))
	for _, entry := range expected.Entries {
		remaining[entry.Key] = entry
	}
	seen := make(map[InventoryKey]bool, len(analyzed.Entries))
	for _, entry := range analyzed.Entries {
		if seen[entry.Key] {
			return fmt.Errorf("inventory coverage: duplicate analyzed entry %+v", entry.Key)
		}
		seen[entry.Key] = true
		want, ok := remaining[entry.Key]
		if !ok {
			return fmt.Errorf("inventory coverage: unexpected analyzed entry %+v", entry.Key)
		}
		if !reflect.DeepEqual(entry.Execution, want.Execution) || entry.Dynamic != want.Dynamic || entry.Bodyless != want.Bodyless {
			return fmt.Errorf("inventory coverage: typed classification differs for %+v", entry.Key)
		}
		delete(remaining, entry.Key)
	}
	if len(remaining) != 0 {
		for _, entry := range expected.Entries {
			if _, missing := remaining[entry.Key]; missing {
				return fmt.Errorf("inventory coverage: missing analyzed entry %+v", entry.Key)
			}
		}
	}
	return nil
}

func inventoryPackages(program *Program) ([]*packages.Package, error) {
	if program == nil || program.Root == "" || len(program.SourcePackages) == 0 || len(program.SourceFiles) == 0 {
		return nil, fmt.Errorf("inventory: verified source packages and source identities are required")
	}
	var result []*packages.Package
	seen := make(map[*packages.Package]bool)
	paths := make(map[string]*packages.Package)
	var visit func(*packages.Package) error
	visit = func(pkg *packages.Package) error {
		if pkg == nil {
			return fmt.Errorf("inventory: imported source package is missing")
		}
		if seen[pkg] {
			return nil
		}
		seen[pkg] = true
		if pkg.Types == nil || pkg.TypesInfo == nil || pkg.Fset == nil || pkg.PkgPath == "" || pkg.Types.Path() != pkg.PkgPath || pkg.IllTyped || len(pkg.Errors) != 0 {
			return fmt.Errorf("inventory: source package %q has missing or invalid compiler type mappings", pkg.PkgPath)
		}
		if pkg.Types != types.Unsafe && (pkg.TypesInfo.Defs == nil || pkg.TypesInfo.Uses == nil || pkg.TypesInfo.Types == nil || pkg.TypesInfo.Selections == nil || pkg.TypesInfo.Instances == nil) {
			return fmt.Errorf("inventory: %s has missing compiler type maps", pkg.PkgPath)
		}
		dependencies := make(map[*types.Package]*packages.Package, len(pkg.Imports))
		for _, dependency := range pkg.Imports {
			if dependency == nil || dependency.Types == nil {
				return fmt.Errorf("inventory: %s has a missing imported source mapping", pkg.PkgPath)
			}
			if previous := dependencies[dependency.Types]; previous != nil && previous != dependency {
				return fmt.Errorf("inventory: %s has an ambiguous imported compiler package %s", pkg.PkgPath, dependency.PkgPath)
			}
			dependencies[dependency.Types] = dependency
		}
		for _, imported := range pkg.Types.Imports() {
			if dependencies[imported] == nil {
				return fmt.Errorf("inventory: %s has a missing imported source mapping for %s", pkg.PkgPath, imported.Path())
			}
		}
		if previous := paths[pkg.PkgPath]; previous != nil && previous != pkg {
			return fmt.Errorf("inventory: ambiguous source package %q", pkg.PkgPath)
		}
		paths[pkg.PkgPath] = pkg
		result = append(result, pkg)
		imports := make([]string, 0, len(pkg.Imports))
		for path := range pkg.Imports {
			imports = append(imports, path)
		}
		slices.Sort(imports)
		for _, path := range imports {
			if err := visit(pkg.Imports[path]); err != nil {
				return err
			}
		}
		return nil
	}
	for _, pkg := range program.SourcePackages {
		if err := visit(pkg); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(result, func(a, b *packages.Package) int { return strings.Compare(a.PkgPath, b.PkgPath) })
	return result, nil
}

func newInventorySyntax(program *Program, pkg *packages.Package) (*inventorySyntax, error) {
	x := &inventorySyntax{program: program, pkg: pkg, parents: make(map[ast.Node]ast.Node), files: make(map[*token.File]string), calls: make(map[token.Pos]*ast.CallExpr)}
	compiled := make(map[string]bool, len(pkg.CompiledGoFiles))
	for _, name := range pkg.CompiledGoFiles {
		name = filepath.Clean(name)
		if compiled[name] {
			return nil, fmt.Errorf("inventory: duplicate compiled source %s", name)
		}
		compiled[name] = true
	}
	if len(compiled) == 0 && len(pkg.GoFiles) == 0 && len(pkg.Syntax) == 0 {
		return x, nil
	}
	if len(compiled) == 0 || len(pkg.Syntax) == 0 {
		return nil, fmt.Errorf("inventory: source package %s has no selected syntax", pkg.PkgPath)
	}
	for _, file := range pkg.Syntax {
		if file == nil {
			return nil, fmt.Errorf("inventory: source package %s has missing syntax", pkg.PkgPath)
		}
		tf := pkg.Fset.File(file.Pos())
		if tf == nil || pkg.Fset.File(file.End()) != tf {
			return nil, fmt.Errorf("inventory: source package %s has no file mapping", pkg.PkgPath)
		}
		name := filepath.Clean(tf.Name())
		if !compiled[name] || strings.HasSuffix(name, "_test.go") {
			return nil, fmt.Errorf("inventory: unexpected or duplicate selected source %s", name)
		}
		delete(compiled, name)
		identity, ok := sourceIdentity(program.Root, program.ToolchainRoot, pkg, tf.Name())
		if !ok || program.SourceFiles[identity] == "" {
			return nil, fmt.Errorf("inventory: source %s has no verified canonical source mapping", tf.Name())
		}
		x.files[tf] = identity
		var stack []ast.Node
		var failure error
		ast.Inspect(file, func(node ast.Node) bool {
			if node == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if len(stack) != 0 {
				x.parents[node] = stack[len(stack)-1]
			}
			stack = append(stack, node)
			if call, ok := node.(*ast.CallExpr); ok {
				if x.calls[call.Lparen] != nil {
					failure = fmt.Errorf("inventory: ambiguous source call at %s", pkg.Fset.PositionFor(call.Lparen, false))
				}
				x.calls[call.Lparen] = call
			}
			return true
		})
		if failure != nil {
			return nil, failure
		}
	}
	if len(compiled) != 0 {
		return nil, fmt.Errorf("inventory: source package %s is missing selected syntax", pkg.PkgPath)
	}
	return x, nil
}

func (x *inventorySyntax) key(kind InventoryKind, node ast.Node) (InventoryKey, error) {
	key := InventoryKey{Kind: kind, Package: x.pkg.PkgPath}
	file := x.pkg.Fset.File(node.Pos())
	if file == nil || x.pkg.Fset.File(node.End()) != file || x.files[file] == "" {
		return key, fmt.Errorf("inventory: %s has an unmapped source span", x.pkg.PkgPath)
	}
	key.Source, key.Start, key.End = x.files[file], file.Offset(node.Pos()), file.Offset(node.End())
	var lexical []string
	for current := node; current != nil; current = x.parents[current] {
		switch current := current.(type) {
		case *ast.FuncDecl:
			obj, ok := x.pkg.TypesInfo.Defs[current.Name].(*types.Func)
			if !ok || obj.Pkg() != x.pkg.Types {
				return key, fmt.Errorf("inventory: %s has no declaration type mapping for %s", key.Source, current.Name.Name)
			}
			key.Declaration = inventoryFunction(obj)
			lexical = append(lexical, obj.Name())
			slices.Reverse(lexical)
			key.Lexical = strings.Join(lexical, "/")
			return key, nil
		case *ast.FuncLit:
			lexical = append(lexical, "closure@"+strconv.Itoa(file.Offset(current.Pos())))
		case *ast.RangeStmt:
			if node != current && node.Pos() >= current.Body.Pos() && inventorySignature(x.pkg.TypesInfo.TypeOf(current.X)) != nil {
				lexical = append(lexical, "yield@"+strconv.Itoa(file.Offset(current.Range)))
			}
		case *ast.ValueSpec:
			parent, ok := x.parents[current].(*ast.GenDecl)
			if !ok || parent.Tok != token.VAR {
				continue
			}
			if _, top := x.parents[parent].(*ast.File); !top {
				continue
			}
			for i, value := range current.Values {
				if node.Pos() < value.Pos() || node.End() > value.End() {
					continue
				}
				names := current.Names
				if len(current.Values) == len(names) {
					names = names[i : i+1]
				}
				var declared []string
				for _, name := range names {
					if _, ok := x.pkg.TypesInfo.Defs[name].(*types.Var); !ok {
						return key, fmt.Errorf("inventory: %s has no initializer type mapping for %s", key.Source, name.Name)
					}
					declared = append(declared, name.Name)
				}
				key.Declaration = PrimitiveFunction{Package: x.pkg.PkgPath, Name: strings.Join(declared, ",")}
				lexical = append(lexical, "$init@"+strconv.Itoa(file.Offset(value.Pos())))
				slices.Reverse(lexical)
				key.Lexical = strings.Join(lexical, "/")
				return key, nil
			}
		}
	}
	return key, fmt.Errorf("inventory: %s:%d has no lexical declaration mapping", key.Source, key.Start)
}

func (x *inventorySyntax) body(node ast.Node) (InventoryEntry, error) {
	kind := InventoryBody
	bodyless := false
	var signature types.Type
	switch node := node.(type) {
	case *ast.FuncDecl:
		fn, ok := x.pkg.TypesInfo.Defs[node.Name].(*types.Func)
		if !ok {
			return InventoryEntry{}, fmt.Errorf("inventory: %s has no typed function declaration %s", x.pkg.PkgPath, node.Name.Name)
		}
		signature = fn.Signature()
		bodyless = node.Body == nil
		if bodyless {
			kind = InventoryDeclaration
		}
	case *ast.FuncLit:
		signature = x.pkg.TypesInfo.TypeOf(node)
	case *ast.RangeStmt:
		iterator := inventorySignature(x.pkg.TypesInfo.TypeOf(node.X))
		if iterator != nil && iterator.Params().Len() == 1 {
			signature = iterator.Params().At(0).Type()
		}
	default:
		return InventoryEntry{}, fmt.Errorf("inventory: unsupported synthetic body mapping %T", node)
	}
	if inventorySignature(signature) == nil {
		return InventoryEntry{}, fmt.Errorf("inventory: %s has no body signature mapping at %s", x.pkg.PkgPath, x.pkg.Fset.PositionFor(node.Pos(), false))
	}
	key, err := x.key(kind, node)
	key.Signature = types.TypeString(signature, nil)
	return InventoryEntry{Key: key, Bodyless: bodyless}, err
}

func (x *inventorySyntax) initializer(value ast.Expr) (InventoryEntry, error) {
	if x.pkg.TypesInfo.TypeOf(value) == nil {
		return InventoryEntry{}, fmt.Errorf("inventory: %s has no initializer type mapping", x.pkg.PkgPath)
	}
	key, err := x.key(InventoryInitializer, value)
	key.Signature = types.TypeString(x.pkg.TypesInfo.TypeOf(value), nil)
	return InventoryEntry{Key: key}, err
}

func (x *inventorySyntax) runtime(node ast.Node) bool {
	child := node
	for parent := x.parents[node]; parent != nil; parent = x.parents[parent] {
		if expr, ok := parent.(ast.Expr); ok {
			if tv := x.pkg.TypesInfo.Types[expr]; tv.IsType() || tv.Value != nil {
				return false
			}
		}
		switch parent := parent.(type) {
		case *ast.KeyValueExpr:
			if child == parent.Key {
				if name, ok := child.(*ast.Ident); ok {
					if field, ok := x.pkg.TypesInfo.Uses[name].(*types.Var); ok && field.IsField() {
						return false
					}
				}
			}
		case *ast.FuncType:
			return false
		case *ast.FuncDecl:
			return child == parent.Body
		case *ast.FuncLit:
			return child == parent.Body
		case *ast.GenDecl:
			if parent.Tok != token.VAR {
				return false
			}
		case *ast.ValueSpec:
			for _, value := range parent.Values {
				if child == value {
					if decl, ok := x.parents[parent].(*ast.GenDecl); ok {
						if _, top := x.parents[decl].(*ast.File); top {
							return true
						}
					}
				}
			}
		}
		child = parent
	}
	return false
}

func (x *inventorySyntax) call(call *ast.CallExpr) (InventoryEntry, bool, error) {
	value, present := x.pkg.TypesInfo.Types[call.Fun]
	if !present || value.Type == nil {
		return InventoryEntry{}, false, fmt.Errorf("inventory: %s has no call type mapping at %s", x.pkg.PkgPath, x.pkg.Fset.PositionFor(call.Pos(), false))
	}
	if value.IsType() || value.IsBuiltin() {
		return InventoryEntry{}, false, nil
	}
	entry, err := x.callable(InventoryCall, call, call.Fun)
	return entry, true, err
}

func (x *inventorySyntax) reference(expr ast.Expr) ast.Expr {
	for {
		switch parent := x.parents[expr].(type) {
		case *ast.ParenExpr:
			expr = parent
		case *ast.SelectorExpr:
			if parent.Sel != expr {
				return ast.Unparen(expr)
			}
			expr = parent
		case *ast.IndexExpr:
			if parent.X != expr || !x.instantiation(parent.X) {
				return ast.Unparen(expr)
			}
			expr = parent
		case *ast.IndexListExpr:
			if parent.X != expr || !x.instantiation(parent.X) {
				return ast.Unparen(expr)
			}
			expr = parent
		default:
			return ast.Unparen(expr)
		}
	}
}

func (x *inventorySyntax) instantiation(expr ast.Expr) bool {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		_, ok := x.pkg.TypesInfo.Instances[expr]
		return ok
	case *ast.SelectorExpr:
		_, ok := x.pkg.TypesInfo.Instances[expr.Sel]
		return ok
	}
	return false
}

func (x *inventorySyntax) functionValue(expr ast.Expr) (InventoryEntry, bool, error) {
	if x.reference(expr) != expr {
		return InventoryEntry{}, false, nil
	}
	child, parent := expr, x.parents[expr]
	for {
		paren, ok := parent.(*ast.ParenExpr)
		if !ok {
			break
		}
		child, parent = paren, x.parents[paren]
	}
	if assignment, ok := parent.(*ast.AssignStmt); ok && slices.Contains(assignment.Lhs, child) {
		return InventoryEntry{}, false, nil
	}
	tv, present := x.pkg.TypesInfo.Types[expr]
	if !present {
		switch expr := expr.(type) {
		case *ast.Ident:
			if fn, ok := x.pkg.TypesInfo.Uses[expr].(*types.Func); ok || x.pkg.TypesInfo.Uses[expr] != nil && inventorySignature(x.pkg.TypesInfo.Uses[expr].Type()) != nil {
				return InventoryEntry{}, false, fmt.Errorf("inventory: %s has no function value type mapping for %v", x.pkg.PkgPath, fn)
			}
		case *ast.SelectorExpr:
			if selection := x.pkg.TypesInfo.Selections[expr]; selection != nil && inventorySignature(selection.Type()) != nil {
				return InventoryEntry{}, false, fmt.Errorf("inventory: %s has no selected function value type mapping", x.pkg.PkgPath)
			}
		}
	}
	if !present || tv.IsType() || tv.IsBuiltin() || inventorySignature(tv.Type) == nil {
		return InventoryEntry{}, false, nil
	}
	if call, ok := parent.(*ast.CallExpr); ok && x.reference(call.Fun) == expr {
		return InventoryEntry{}, false, nil
	}
	kind := InventoryFunctionValue
	if unary, ok := parent.(*ast.UnaryExpr); ok && unary.Op == token.AND {
		kind = InventoryFunctionAddress
	}
	entry, err := x.callable(kind, expr, expr)
	return entry, true, err
}

func (x *inventorySyntax) callable(kind InventoryKind, node ast.Node, expr ast.Expr) (InventoryEntry, error) {
	key, err := x.key(kind, node)
	if err != nil {
		return InventoryEntry{}, err
	}
	typ := x.pkg.TypesInfo.TypeOf(expr)
	if inventorySignature(typ) == nil {
		return InventoryEntry{}, fmt.Errorf("inventory: %s:%d has no callable type mapping", key.Source, key.Start)
	}
	base := ast.Unparen(expr)
	switch indexed := base.(type) {
	case *ast.IndexExpr:
		if x.instantiation(indexed.X) {
			base = ast.Unparen(indexed.X)
		}
	case *ast.IndexListExpr:
		base = ast.Unparen(indexed.X)
	}
	switch base := base.(type) {
	case *ast.Ident:
		if x.pkg.TypesInfo.Uses[base] == nil {
			return InventoryEntry{}, fmt.Errorf("inventory: %s:%d has no callable object mapping", key.Source, key.Start)
		}
	case *ast.SelectorExpr:
		if x.pkg.TypesInfo.Uses[base.Sel] == nil {
			return InventoryEntry{}, fmt.Errorf("inventory: %s:%d has no selected callable object mapping", key.Source, key.Start)
		}
		if _, selected := x.pkg.TypesInfo.Selections[base]; !selected {
			prefix, ok := ast.Unparen(base.X).(*ast.Ident)
			if !ok {
				return InventoryEntry{}, fmt.Errorf("inventory: %s:%d has no callable receiver mapping", key.Source, key.Start)
			}
			if _, imported := x.pkg.TypesInfo.Uses[prefix].(*types.PkgName); !imported {
				return InventoryEntry{}, fmt.Errorf("inventory: %s:%d has no callable receiver mapping", key.Source, key.Start)
			}
		}
	}
	key.Signature = types.TypeString(typ, nil)
	fn, _ := typeutil.Callee(x.pkg.TypesInfo, &ast.CallExpr{Fun: expr}).(*types.Func)
	entry := InventoryEntry{Key: key, Dynamic: fn == nil}
	if _, closure := ast.Unparen(expr).(*ast.FuncLit); closure {
		entry.Dynamic = false
	}
	if fn == nil {
		return entry, nil
	}
	entry.Key.Target = inventoryFunction(fn)
	var receiver types.Type
	methodExpression := false
	if selector, ok := base.(*ast.SelectorExpr); ok {
		if selection := x.pkg.TypesInfo.Selections[selector]; selection != nil {
			receiver = selection.Recv()
			methodExpression = selection.Kind() == types.MethodExpr
		}
	}
	if receiver != nil && types.IsInterface(receiver) || fn.Signature().Recv() != nil && types.IsInterface(fn.Signature().Recv().Type()) {
		entry.Dynamic = true
	}
	argument, watched := sqlsites.Execution(fn, receiver)
	if !watched && receiver != nil {
		argument, watched = sqlsites.Execution(fn, nil)
	}
	if watched {
		if methodExpression {
			argument.Index++
		}
		entry.Execution = &argument
	}
	return entry, nil
}

func (x *inventorySyntax) iterator(node *ast.RangeStmt) (InventoryEntry, error) {
	key, err := x.key(InventoryCall, node)
	if err != nil {
		return InventoryEntry{}, err
	}
	file := x.pkg.Fset.File(node.Pos())
	key.End = file.Offset(node.X.End())
	key.Signature = types.TypeString(x.pkg.TypesInfo.TypeOf(node.X), nil)
	return InventoryEntry{Key: key, Dynamic: true}, nil
}

func inventorySignature(typ types.Type) *types.Signature {
	if typ == nil {
		return nil
	}
	typ = types.Unalias(typ)
	if signature, ok := typ.Underlying().(*types.Signature); ok {
		return signature
	}
	if parameter, ok := typ.(*types.TypeParam); ok {
		if constraint, ok := parameter.Constraint().Underlying().(*types.Interface); ok {
			for i := range constraint.NumEmbeddeds() {
				embedded := constraint.EmbeddedType(i)
				if union, ok := embedded.(*types.Union); ok && union.Len() != 0 {
					embedded = union.Term(0).Type()
				}
				if signature := inventorySignature(embedded); signature != nil {
					return signature
				}
			}
		}
	}
	return nil
}

func inventoryFunction(fn *types.Func) PrimitiveFunction {
	fn = fn.Origin()
	result := PrimitiveFunction{Name: fn.Name()}
	if fn.Pkg() != nil {
		result.Package = fn.Pkg().Path()
	}
	if receiver := fn.Signature().Recv(); receiver != nil {
		result.Receiver = types.TypeString(receiver.Type(), nil)
	}
	return result
}

func sortInventory(entries []InventoryEntry) {
	slices.SortFunc(entries, func(a, b InventoryEntry) int {
		if n := strings.Compare(a.Key.Package, b.Key.Package); n != 0 {
			return n
		}
		if n := strings.Compare(a.Key.Source, b.Key.Source); n != 0 {
			return n
		}
		if n := cmp.Compare(a.Key.Start, b.Key.Start); n != 0 {
			return n
		}
		if n := cmp.Compare(a.Key.End, b.Key.End); n != 0 {
			return n
		}
		return strings.Compare(string(a.Key.Kind), string(b.Key.Kind))
	})
}
