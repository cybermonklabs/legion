package sourcetest

import (
	"go/ast"
	"path/filepath"
	"strconv"
	"strings"
)

// RequestFunctions is a conservative source-only reachability read for inventories outside
// package api. API uses its existing typed lockGraph. This read shares the parsed module and
// follows calls and function values, passed or stored (a field, an element, an assignment, a
// return); the conditional owner wrappers (QueueAsOwner, AsOwnerIn) do not stop it, since they
// keep the request role on the fast path, so a statement inside one is a request statement. An
// unresolved receiver method reaches every module method of that name, never no method.
func RequestFunctions(sources []Source) map[string]bool {
	type function struct {
		source   Source
		decl     *ast.FuncDecl
		key, dir string
		imports  map[string]string
	}
	byName := map[string][]*function{}
	var functions []*function
	for _, source := range sources {
		dir := filepath.ToSlash(filepath.Dir(source.Path))
		imports := map[string]string{}
		for _, decl := range source.File.Imports {
			path, err := strconv.Unquote(decl.Path.Value)
			if err != nil {
				continue
			}
			name := filepath.Base(path)
			if decl.Name != nil {
				name = decl.Name.Name
			}
			imports[name] = path
		}
		for _, decl := range source.File.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			f := &function{source: source, decl: fn, key: filepath.ToSlash(source.Path) + " " + fn.Name.Name, dir: dir, imports: imports}
			functions = append(functions, f)
			byName[fn.Name.Name] = append(byName[fn.Name.Name], f)
		}
	}
	targets := func(from *function, expression ast.Expr) []*function {
		var name, dir string
		method := false
		switch expression := expression.(type) {
		case *ast.Ident:
			if expression.Obj != nil && expression.Obj.Kind != ast.Fun {
				return nil
			}
			name = expression.Name
			dir = from.dir
		case *ast.SelectorExpr:
			name = expression.Sel.Name
			method = true
			if qualifier, ok := expression.X.(*ast.Ident); ok && qualifier.Obj == nil {
				if imported := from.imports[qualifier.Name]; imported != "" {
					dir = strings.TrimPrefix(imported, "github.com/sjawhar/envoy/")
					method = false
				}
			}
		default:
			return nil
		}
		var out []*function
		for _, candidate := range byName[name] {
			// A receiver selection cannot name a package-level function, even when a field
			// happens to share its name.
			if (candidate.decl.Recv != nil) != method {
				continue
			}
			if dir == "" || candidate.dir == dir || strings.HasSuffix(candidate.dir, "/"+dir) {
				out = append(out, candidate)
			}
		}
		return out
	}
	reached := map[string]bool{}
	seen := map[*function]bool{}
	var walk func(*function)
	walk = func(fn *function) {
		if seen[fn] {
			return
		}
		seen[fn] = true
		reached[fn.key] = true
		ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
			var values []ast.Expr
			switch n := n.(type) {
			case *ast.CallExpr:
				if selector, ok := n.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "QueueSwitchedToOwner" {
					return false
				}
				values = append([]ast.Expr{n.Fun}, n.Args...)
			case *ast.KeyValueExpr:
				values = []ast.Expr{n.Value}
			case *ast.CompositeLit:
				values = n.Elts
			case *ast.AssignStmt:
				values = n.Rhs
			case *ast.ValueSpec:
				values = n.Values
			case *ast.ReturnStmt:
				values = n.Results
			}
			for _, value := range values {
				for _, callee := range targets(fn, value) {
					walk(callee)
				}
			}
			return true
		})
	}
	// A mounted handler's method expression is in its routeDecl or routeRow. Read both forms,
	// as API's tableRowsInSource does; method and path mounts do not change handler reachability.
	for _, source := range sources {
		from := &function{dir: filepath.ToSlash(filepath.Dir(source.Path))}
		ast.Inspect(source.File, func(n ast.Node) bool {
			literal, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			name := ""
			switch typ := literal.Type.(type) {
			case *ast.Ident:
				name = typ.Name
			case *ast.SelectorExpr:
				name = typ.Sel.Name
			}
			if name != "routeDecl" && name != "routeRow" {
				return true
			}
			for _, element := range literal.Elts {
				field, ok := element.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := field.Key.(*ast.Ident)
				if !ok || key.Name != "Handler" {
					continue
				}
				for _, handler := range targets(from, field.Value) {
					walk(handler)
				}
			}
			return true
		})
	}
	return reached
}
