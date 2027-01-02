package textcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const (
	storeImport    = "github.com/sjawhar/envoy/internal/dispatch/store"
	registryImport = "github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// TestEveryKeyATurnOpeningTakesHasItsRowsTry holds the registry to what store's turn queue tries:
// in a write's opening (Pool.BeginInTurn) the queue tries each key that the opening takes, in the
// mode in which the opening takes it. It reads, in every non-test file of package store, each
// exported function that calls lockAdvisories, with its parameters that carry registry takes, and
// each mode in which store takes owners (ownerLockLevel). A level that names no mode fails, unless
// store only reads its fields and methods, in functions that do not call lockOwnersAt, as
// TryLockOwners reads ownerLockTry's; so does a level whose type a slice or map literal leaves out.
// Then it reads each direct call of such a function in internal/dispatch and cmd/dispatch, in an
// opening or not, with each take that the call passes: a call of a constructor of advisorystore,
// passed itself, in a slice literal, or through a variable of the calling function. It reads the row
// of each take from the constructor, and its mode from the constructor, from the argument that the
// caller passes for it, or from the row's statement that the take names. It holds each owner row of
// the registry (owner-lock/) to each owner mode. It fails for a take or a mode it cannot read, for a
// try, which store never takes there, and for a row that lists no try in a mode in which it is taken
// (advisorystore.Row.Tries), so a row without its try fails here and not in a request.
func TestEveryKeyATurnOpeningTakesHasItsRowsTry(t *testing.T) {
	t.Parallel()
	const storeDir = "../dispatch/store"
	code := readPackages(t, []string{"../dispatch", "../../cmd/dispatch"})
	registry := code.readRegistry(t, storeDir+"/advisorystore")
	takers := code.advisoryTakers(storeDir)
	ownerModes := code.ownerModes(t, storeDir)
	if len(takers) == 0 || len(ownerModes) == 0 {
		t.Fatalf("store takes advisory keys through %v and owners in %v: want both found", takers, ownerModes)
	}
	sites := map[rowTake][]string{}
	owners := 0
	for _, row := range advisorystore.Rows {
		if !strings.HasPrefix(row.Name, "owner-lock/") {
			continue
		}
		owners++
		for _, mode := range ownerModes {
			sites[rowTake{row, mode}] = append(sites[rowTake{row, mode}], "store's "+modeWord(mode)+" owner locks")
		}
	}
	if owners == 0 {
		t.Fatal("the registry lists no owner-lock/ row")
	}
	calls := 0
	for _, file := range code.files {
		stores := importNames(file.ast, storeImport)
		registries := importNames(file.ast, registryImport)
		inStore := file.dir == storeDir
		for _, declared := range file.ast.Decls {
			function, ok := declared.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				name, ok := calledFromStore(call.Fun, stores, inStore)
				params, taker := takers[name]
				if !ok || !taker {
					return true
				}
				calls++
				at := code.fileSet.Position(call.Pos()).String()
				reader := takeReader{registry: registry, body: function.Body, registries: registries}
				for _, param := range params {
					passed := call.Args[min(param.index, len(call.Args)):]
					if !param.variadic || call.Ellipsis.IsValid() {
						passed = passed[:min(1, len(passed))]
					}
					for _, arg := range passed {
						taken, err := reader.takesOf(arg)
						if err != nil {
							t.Errorf("%s: store.%s takes %v", at, name, err)
							continue
						}
						for _, take := range taken {
							sites[take] = append(sites[take], at)
						}
					}
				}
				return true
			})
		}
	}
	if calls == 0 {
		t.Fatalf("of %d files, none calls %v", len(code.files), takers)
	}
	for taken, at := range sites {
		if !taken.row.Tries(taken.mode) {
			t.Errorf("a turn's opening takes %s %s (%s), and the row lists no try in that mode", taken.row.Name, modeWord(taken.mode), strings.Join(at, ", "))
		}
	}
}

type rowTake struct {
	row  *advisorystore.Row
	mode advisorystore.Mode
}

func modeWord(mode advisorystore.Mode) string {
	if mode == advisorystore.Shared {
		return "shared"
	}
	return "exclusive"
}

type takeParam struct {
	index    int
	variadic bool
}

func (code *packages) advisoryTakers(storeDir string) map[string][]takeParam {
	takers := map[string][]takeParam{}
	for _, file := range code.files {
		if file.dir != storeDir {
			continue
		}
		registries := importNames(file.ast, registryImport)
		for _, declared := range file.ast.Decls {
			function, ok := declared.(*ast.FuncDecl)
			if !ok || function.Recv != nil || !function.Name.IsExported() || function.Body == nil || !calls(function.Body, "lockAdvisories") {
				continue
			}
			index := 0
			for _, field := range function.Type.Params.List {
				kind, variadic := field.Type, false
				switch outer := kind.(type) {
				case *ast.Ellipsis:
					kind, variadic = outer.Elt, true
				case *ast.ArrayType:
					kind = outer.Elt
				}
				isTake := isRegistryName(kind, registries, "Take")
				for range max(1, len(field.Names)) {
					if isTake {
						takers[function.Name.Name] = append(takers[function.Name.Name], takeParam{index, variadic})
					}
					index++
				}
			}
		}
	}
	return takers
}

func calls(body *ast.BlockStmt, name string) bool {
	found := false
	ast.Inspect(body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if callee, ok := call.Fun.(*ast.Ident); ok && callee.Name == name {
				found = true
			}
		}
		return !found
	})
	return found
}

func isRegistryName(expr ast.Expr, registries map[string]bool, name string) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != name {
		return false
	}
	pkg, ok := selector.X.(*ast.Ident)
	return ok && registries[pkg.Name]
}

var turnModes = map[string]advisorystore.Mode{"turnExclusive": advisorystore.Exclusive, "turnShared": advisorystore.Shared}

func (code *packages) ownerModes(t *testing.T, storeDir string) []advisorystore.Mode {
	t.Helper()
	var modes []advisorystore.Mode
	type modeless struct {
		variable string
		at       token.Pos
	}
	var modelessLevels []modeless
	for _, file := range code.files {
		if file.dir != storeDir {
			continue
		}
		bound := map[*ast.CompositeLit]string{}
		ast.Inspect(file.ast, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.ValueSpec:
				for i, name := range node.Names {
					if i < len(node.Values) {
						if level := levelLiteral(node.Values[i]); level != nil {
							bound[level] = name.Name
						}
					}
				}
			case *ast.CompositeLit:
				for _, elided := range elidedLevels(node) {
					t.Errorf("%s: an owner lock level whose type the literal leaves out, which this test cannot read; write ownerLockLevel{...}", code.fileSet.Position(elided.Pos()))
				}
				if !isOwnerLockLevel(node.Type) {
					return true
				}
				value := fieldValue(node, "mode")
				if value == nil {
					modelessLevels = append(modelessLevels, modeless{bound[node], node.Pos()})
					return true
				}
				mode, known := advisorystore.Mode(0), false
				if name, ok := value.(*ast.Ident); ok {
					mode, known = turnModes[name.Name]
				}
				if !known {
					t.Errorf("%s: an owner lock level takes its owners in a mode that is neither turnExclusive nor turnShared", code.fileSet.Position(value.Pos()))
				} else if !slices.Contains(modes, mode) {
					modes = append(modes, mode)
				}
			}
			return true
		})
	}
	for _, level := range modelessLevels {
		if use := code.queueUseOf(storeDir, level.variable); use != "" {
			t.Errorf("%s: an owner lock level names no mode by key, and %s, so this test cannot tell in which mode the queue takes its owners", code.fileSet.Position(level.at), use)
		}
	}
	return modes
}

func isOwnerLockLevel(expr ast.Expr) bool {
	if pointer, ok := expr.(*ast.StarExpr); ok {
		expr = pointer.X
	}
	name, ok := expr.(*ast.Ident)
	return ok && name.Name == "ownerLockLevel"
}

func levelLiteral(expr ast.Expr) *ast.CompositeLit {
	if address, ok := expr.(*ast.UnaryExpr); ok {
		expr = address.X
	}
	if level, ok := expr.(*ast.CompositeLit); ok && isOwnerLockLevel(level.Type) {
		return level
	}
	return nil
}

func elidedLevels(outer *ast.CompositeLit) []ast.Expr {
	var element ast.Expr
	switch kind := outer.Type.(type) {
	case *ast.ArrayType:
		element = kind.Elt
	case *ast.MapType:
		element = kind.Value
	}
	if !isOwnerLockLevel(element) {
		return nil
	}
	var elided []ast.Expr
	for _, value := range outer.Elts {
		if pair, ok := value.(*ast.KeyValueExpr); ok {
			value = pair.Value
		}
		if level, ok := value.(*ast.CompositeLit); ok && level.Type == nil {
			elided = append(elided, level)
		}
	}
	return elided
}

func (code *packages) queueUseOf(storeDir, variable string) string {
	if variable == "" {
		return "it is bound to no variable"
	}
	for _, file := range code.files {
		if file.dir != storeDir {
			continue
		}
		var stack []ast.Node
		use := ""
		ast.Inspect(file.ast, func(node ast.Node) bool {
			if node == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if use != "" {
				return false
			}
			if ident, ok := node.(*ast.Ident); ok && ident.Name == variable && len(stack) > 0 {
				use = code.levelUse(ident, stack)
			}
			stack = append(stack, node)
			return true
		})
		if use != "" {
			return use
		}
	}
	return ""
}

func (code *packages) levelUse(ident *ast.Ident, stack []ast.Node) string {
	at := code.fileSet.Position(ident.Pos())
	switch parent := stack[len(stack)-1].(type) {
	case *ast.ValueSpec:
		if slices.Contains(parent.Names, ident) {
			return ""
		}
		return fmt.Sprintf("store uses %s as a value at %s", ident.Name, at)
	case *ast.SelectorExpr:
		if parent.X != ident {
			return fmt.Sprintf("store uses %s as a value at %s", ident.Name, at)
		}
	default:
		return fmt.Sprintf("store uses %s as a value at %s", ident.Name, at)
	}
	for i := len(stack) - 1; i >= 0; i-- {
		function, ok := stack[i].(*ast.FuncDecl)
		if !ok {
			continue
		}
		if function.Name.Name == "lockOwnersAt" || calls(function.Body, "lockOwnersAt") {
			return fmt.Sprintf("store reads %s in %s, which reaches lockOwnersAt, at %s", ident.Name, function.Name.Name, at)
		}
		break
	}
	return ""
}

func calledFromStore(fun ast.Expr, stores map[string]bool, inStore bool) (string, bool) {
	switch callee := fun.(type) {
	case *ast.SelectorExpr:
		if pkg, ok := callee.X.(*ast.Ident); ok && stores[pkg.Name] {
			return callee.Sel.Name, true
		}
	case *ast.Ident:
		return callee.Name, inStore
	}
	return "", false
}

func fieldValue(literal *ast.CompositeLit, name string) ast.Expr {
	for _, element := range literal.Elts {
		if field, ok := element.(*ast.KeyValueExpr); ok {
			if key, ok := field.Key.(*ast.Ident); ok && key.Name == name {
				return field.Value
			}
		}
	}
	return nil
}

type parsedFile struct {
	dir string
	ast *ast.File
}

type packages struct {
	fileSet *token.FileSet
	files   []parsedFile
}

func readPackages(t *testing.T, roots []string) *packages {
	t.Helper()
	code := &packages{}
	_, err := goFiles(roots, false, func(at string, file *ast.File, fileSet *token.FileSet) {
		code.fileSet = fileSet
		code.files = append(code.files, parsedFile{filepath.ToSlash(filepath.Dir(at)), file})
	})
	if err != nil {
		t.Fatal(err)
	}
	return code
}

type registrySource struct {
	rows         map[string]*advisorystore.Row
	constructors map[string]*ast.FuncDecl
}

var registryModes = map[string]advisorystore.Mode{"Exclusive": advisorystore.Exclusive, "Shared": advisorystore.Shared, "Tried": advisorystore.Tried}

func (code *packages) readRegistry(t *testing.T, dir string) *registrySource {
	t.Helper()
	listed := map[string]*advisorystore.Row{}
	for _, row := range advisorystore.Rows {
		listed[row.Name] = row
	}
	registry := &registrySource{rows: map[string]*advisorystore.Row{}, constructors: map[string]*ast.FuncDecl{}}
	for _, file := range code.files {
		if file.dir != dir {
			continue
		}
		for _, declared := range file.ast.Decls {
			switch declared := declared.(type) {
			case *ast.GenDecl:
				for _, spec := range declared.Specs {
					values, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, name := range values.Names {
						if i >= len(values.Values) {
							continue
						}
						literal, ok := values.Values[i].(*ast.CompositeLit)
						if !ok {
							continue
						}
						if kind, typed := literal.Type.(*ast.Ident); !typed || kind.Name != "Row" {
							continue
						}
						if named, ok := fieldValue(literal, "Name").(*ast.BasicLit); ok {
							if text, err := strconv.Unquote(named.Value); err == nil {
								registry.rows[name.Name] = listed[text]
							}
						}
					}
				}
			case *ast.FuncDecl:
				results := declared.Type.Results
				if declared.Recv != nil || !declared.Name.IsExported() || declared.Body == nil || results == nil || len(results.List) != 1 {
					continue
				}
				if kind, ok := results.List[0].Type.(*ast.Ident); ok && kind.Name == "Take" {
					registry.constructors[declared.Name.Name] = declared
				}
			}
		}
	}
	if len(registry.rows) == 0 || len(registry.constructors) == 0 {
		t.Fatalf("%s declares %d rows by name and %d constructors of a take: want both found", dir, len(registry.rows), len(registry.constructors))
	}
	return registry
}

type takeReader struct {
	registry   *registrySource
	body       *ast.BlockStmt
	registries map[string]bool
	reading    []string
}

func (r *takeReader) takesOf(expr ast.Expr) ([]rowTake, error) {
	switch expr := expr.(type) {
	case *ast.ParenExpr:
		return r.takesOf(expr.X)
	case *ast.CompositeLit:
		var taken []rowTake
		for _, element := range expr.Elts {
			more, err := r.takesOf(element)
			if err != nil {
				return nil, err
			}
			taken = append(taken, more...)
		}
		return taken, nil
	case *ast.CallExpr:
		if callee, ok := expr.Fun.(*ast.Ident); ok {
			switch callee.Name {
			case "make":
				return nil, nil
			case "append":
				var taken []rowTake
				for _, arg := range expr.Args {
					more, err := r.takesOf(arg)
					if err != nil {
						return nil, err
					}
					taken = append(taken, more...)
				}
				return taken, nil
			}
		}
		if callee, ok := expr.Fun.(*ast.SelectorExpr); ok && isRegistryName(callee, r.registries, callee.Sel.Name) {
			return r.constructed(callee.Sel.Name, expr.Args)
		}
	case *ast.Ident:
		if slices.Contains(r.reading, expr.Name) {
			return nil, nil
		}
		values := assignedValues(r.body, expr.Name)
		if len(values) == 0 {
			break
		}
		r.reading = append(r.reading, expr.Name)
		defer func() { r.reading = r.reading[:len(r.reading)-1] }()
		var taken []rowTake
		for _, value := range values {
			more, err := r.takesOf(value)
			if err != nil {
				return nil, err
			}
			taken = append(taken, more...)
		}
		return taken, nil
	}
	return nil, fmt.Errorf("%s, which this test cannot read as takes of the registry's constructors", types.ExprString(expr))
}

func (r *takeReader) constructed(name string, args []ast.Expr) ([]rowTake, error) {
	if name == "TakeOf" && len(args) > 1 {
		row, err := r.registry.rowOf(args[0], r.registries)
		if err != nil {
			return nil, err
		}
		modes, err := r.modesOf(args[1])
		if err != nil {
			return nil, err
		}
		return takesIn(row, modes, name)
	}
	constructor := r.registry.constructors[name]
	if constructor == nil {
		return nil, fmt.Errorf("advisorystore.%s, which is no constructor of a take", name)
	}
	var params []string
	for _, field := range constructor.Type.Params.List {
		for _, param := range field.Names {
			params = append(params, param.Name)
		}
	}
	var taken []rowTake
	var problem error
	ast.Inspect(constructor.Body, func(node ast.Node) bool {
		if problem != nil {
			return false
		}
		var row *advisorystore.Row
		var modes []advisorystore.Mode
		switch node := node.(type) {
		case *ast.CallExpr:
			callee, ok := node.Fun.(*ast.Ident)
			if !ok || callee.Name != "take" && callee.Name != "TakeOf" || len(node.Args) < 2 {
				return true
			}
			if row, problem = r.registry.rowOf(node.Args[0], nil); problem != nil {
				return false
			}
			modes, problem = r.constructorModes(node.Args[1], params, args)
		case *ast.CompositeLit:
			if kind, ok := node.Type.(*ast.Ident); !ok || kind.Name != "Take" {
				return true
			}
			if row, problem = r.registry.rowOf(fieldValue(node, "row"), nil); problem != nil {
				return false
			}
			var mode advisorystore.Mode
			mode, problem = r.registry.statementMode(row, fieldValue(node, "statement"))
			modes = []advisorystore.Mode{mode}
		default:
			return true
		}
		if problem == nil {
			var more []rowTake
			more, problem = takesIn(row, modes, name)
			taken = append(taken, more...)
		}
		return false
	})
	if problem == nil && len(taken) == 0 {
		problem = fmt.Errorf("advisorystore.%s, which builds no take that this test can read", name)
	}
	if problem != nil {
		return nil, problem
	}
	return taken, nil
}

func takesIn(row *advisorystore.Row, modes []advisorystore.Mode, constructor string) ([]rowTake, error) {
	taken := make([]rowTake, 0, len(modes))
	for _, mode := range modes {
		if mode != advisorystore.Exclusive && mode != advisorystore.Shared {
			return nil, fmt.Errorf("a take of %s through advisorystore.%s in a mode that is neither Exclusive nor Shared", row.Name, constructor)
		}
		taken = append(taken, rowTake{row, mode})
	}
	return taken, nil
}

func (r *registrySource) rowOf(expr ast.Expr, registries map[string]bool) (*advisorystore.Row, error) {
	address, ok := expr.(*ast.UnaryExpr)
	if !ok || address.Op != token.AND {
		return nil, fmt.Errorf("a take whose row %s is no address of a row", types.ExprString(expr))
	}
	name := ""
	switch row := address.X.(type) {
	case *ast.Ident:
		name = row.Name
	case *ast.SelectorExpr:
		if isRegistryName(row, registries, row.Sel.Name) {
			name = row.Sel.Name
		}
	}
	if found := r.rows[name]; found != nil {
		return found, nil
	}
	return nil, fmt.Errorf("a take of %s, which names no row of advisorystore.Rows", types.ExprString(expr))
}

func (r *registrySource) statementMode(row *advisorystore.Row, expr ast.Expr) (advisorystore.Mode, error) {
	index, ok := expr.(*ast.IndexExpr)
	var statements *ast.SelectorExpr
	if ok {
		statements, ok = index.X.(*ast.SelectorExpr)
	}
	var owner *ast.Ident
	if ok {
		owner, ok = statements.X.(*ast.Ident)
	}
	var position *ast.BasicLit
	if ok {
		position, ok = index.Index.(*ast.BasicLit)
	}
	if ok && statements.Sel.Name == "Statements" && r.rows[owner.Name] == row && position.Kind == token.INT {
		if at, err := strconv.Atoi(position.Value); err == nil && at < len(row.Statements) {
			return row.Statements[at].Mode, nil
		}
	}
	return 0, fmt.Errorf("a take of %s whose statement %s this test cannot read", row.Name, types.ExprString(expr))
}

func (r *takeReader) constructorModes(expr ast.Expr, params []string, args []ast.Expr) ([]advisorystore.Mode, error) {
	if name, ok := expr.(*ast.Ident); ok {
		if at := slices.Index(params, name.Name); at >= 0 && at < len(args) {
			return r.modesOf(args[at])
		}
		if mode, ok := registryModes[name.Name]; ok {
			return []advisorystore.Mode{mode}, nil
		}
	}
	return nil, fmt.Errorf("a take in mode %s, which this test cannot read", types.ExprString(expr))
}

func (r *takeReader) modesOf(expr ast.Expr) ([]advisorystore.Mode, error) {
	switch expr := expr.(type) {
	case *ast.ParenExpr:
		return r.modesOf(expr.X)
	case *ast.SelectorExpr:
		if mode, ok := registryModes[expr.Sel.Name]; ok && isRegistryName(expr, r.registries, expr.Sel.Name) {
			return []advisorystore.Mode{mode}, nil
		}
	case *ast.Ident:
		values := assignedValues(r.body, expr.Name)
		if len(values) == 0 || slices.Contains(r.reading, expr.Name) {
			break
		}
		r.reading = append(r.reading, expr.Name)
		defer func() { r.reading = r.reading[:len(r.reading)-1] }()
		var modes []advisorystore.Mode
		for _, value := range values {
			more, err := r.modesOf(value)
			if err != nil {
				return nil, err
			}
			for _, mode := range more {
				if !slices.Contains(modes, mode) {
					modes = append(modes, mode)
				}
			}
		}
		return modes, nil
	}
	return nil, fmt.Errorf("a take in mode %s, which this test cannot read", types.ExprString(expr))
}

func assignedValues(body *ast.BlockStmt, name string) []ast.Expr {
	var values []ast.Expr
	names := func(target ast.Expr) bool {
		if index, ok := target.(*ast.IndexExpr); ok {
			target = index.X
		}
		ident, ok := target.(*ast.Ident)
		return ok && ident.Name == name
	}
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			if len(node.Lhs) != len(node.Rhs) {
				return true
			}
			for i, target := range node.Lhs {
				if names(target) {
					values = append(values, node.Rhs[i])
				}
			}
		case *ast.ValueSpec:
			for i, declared := range node.Names {
				if declared.Name == name && i < len(node.Values) {
					values = append(values, node.Values[i])
				}
			}
		case *ast.RangeStmt:
			if node.Value != nil && names(node.Value) {
				values = append(values, node.X)
			}
		}
		return true
	})
	return values
}
