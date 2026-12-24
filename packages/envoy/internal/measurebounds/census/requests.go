package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"
)

const natsModule = "github.com/nats-io/nats.go"

// seed is a method of nats.go that a set grows from: its package's path, the base type of its
// receiver and its name.
type seed struct{ pkg, recv, name string }

var requestSeeds = []seed{
	{natsModule, "Conn", "Request"},
	{natsModule, "Conn", "RequestWithContext"},
	{natsModule, "Conn", "RequestMsg"},
	{natsModule, "Conn", "RequestMsgWithContext"},
}

func (c *census) requestSet() map[string]string {
	calls := c.natsCalls()
	if calls == nil {
		return nil
	}
	return calls.grow(c, "REQ set", requestSeeds, nil)
}

// natsCalls is what a set of nats.go grows through: for each function or method of the module,
// the functions and methods that make it a member (joins), the callee its lines print (names),
// and whether the module declares it with a body (declared).
type natsCalls struct {
	joins    map[string][]string
	names    map[string]string
	declared map[string]bool
}

// natsCalls type-checks the packages of nats.go that go list names from their source, each
// package of the module imported as checked, and reads how its sets grow: a function or a method
// of the module joins a set when its body, its function literals included, calls a member and
// waits for that call (waitedCalls: the call a go statement starts runs on a goroutine of its
// own, as Connect's read loop and Subscribe's delivery loop do, and makes nothing a member), and
// a method of an interface of the module joins when a type of the module implements that
// interface with a method of the same name that is a member. It is nil when go list names no
// package of nats.go.
func (c *census) natsCalls() *natsCalls {
	if len(c.nats) == 0 {
		return nil
	}
	world := c.newWorld(token.NewFileSet(), nil)
	sources := map[string]*types.Package{}
	calls := &natsCalls{joins: map[string][]string{}, names: map[string]string{}, declared: map[string]bool{}}
	var declaredTypes []*types.Named
	for _, p := range c.nats {
		c.listErrors(p)
		checked := c.typeCheck(world.fset, p, p.ImportPath, nonTestFiles(p), world.importer(p.ImportMap, sources))
		if checked == nil || checked.pkg == nil {
			continue
		}
		sources[p.ImportPath] = checked.pkg
		for _, file := range checked.files {
			for _, decl := range file.Decls {
				decl, ok := decl.(*ast.FuncDecl)
				if !ok || decl.Body == nil {
					continue
				}
				fn, ok := checked.info.Defs[decl.Name].(*types.Func)
				if !ok {
					continue
				}
				k := funcKey(fn)
				calls.declared[k], calls.names[k] = true, calleeName(fn)
				waitedCalls(decl.Body, func(call *ast.CallExpr) {
					if callee, _ := calleeOf(checked.info, call); callee != nil && isNats(callee) {
						calls.joins[k] = append(calls.joins[k], funcKey(callee))
					}
				})
			}
		}
		scope := checked.pkg.Scope()
		for _, name := range scope.Names() {
			if typeName, ok := scope.Lookup(name).(*types.TypeName); ok && !typeName.IsAlias() {
				if named, ok := typeName.Type().(*types.Named); ok && named.TypeParams().Len() == 0 {
					declaredTypes = append(declaredTypes, named)
				}
			}
		}
	}
	if root := sources[natsModule]; root != nil {
		c.legacy = legacyInterfaces(root)
	}
	for _, named := range declaredTypes {
		iface, ok := named.Underlying().(*types.Interface)
		if !ok || iface.NumMethods() == 0 {
			continue
		}
		for _, concrete := range declaredTypes {
			if types.IsInterface(concrete) {
				continue
			}
			pointer := types.NewPointer(concrete)
			if !types.Implements(pointer, iface) {
				continue
			}
			for i := range iface.NumMethods() {
				method := iface.Method(i)
				if !isNats(method) {
					continue
				}
				object, _, _ := types.LookupFieldOrMethod(pointer, false, method.Pkg(), method.Name())
				if implementation, ok := object.(*types.Func); ok {
					k := funcKey(method)
					calls.joins[k], calls.names[k] = append(calls.joins[k], funcKey(implementation)), calleeName(method)
				}
			}
		}
	}
	return calls
}

// grow is the set that grows from seeds to a fixed point, each member's key to the callee its
// lines print, with no member of leftOut, through which nothing joins either. A seed whose package
// go list names and that the package does not declare is UNKNOWN, since the set would miss all it
// grows from it.
func (n *natsCalls) grow(c *census, set string, seeds []seed, leftOut []string) map[string]string {
	members := map[string]bool{}
	for _, s := range seeds {
		if _, ok := c.exports[s.pkg]; !ok {
			continue
		}
		k := keyOf(s.pkg, s.recv, s.name)
		if !n.declared[k] {
			c.unknownf("%s: declares no (*%s).%s, from which the %s grows", s.pkg, s.recv, s.name, set)
		}
		members[k] = true
	}
	for grew := true; grew; {
		grew = false
		for k, by := range n.joins {
			if !members[k] && !slices.Contains(leftOut, k) && slices.ContainsFunc(by, func(member string) bool { return members[member] }) {
				members[k], grew = true, true
			}
		}
	}
	result := map[string]string{}
	for k := range members {
		if n.names[k] != "" {
			result[k] = n.names[k]
		}
	}
	return result
}

func (c *census) natsSites(checked *checked, requests map[string]string, prefix string, keep func(file string) bool) []site {
	var sites []site
	add := func(pos token.Pos, kind, callee string) {
		file, line := c.position(checked.fset, pos)
		sites = append(sites, site{file: file, line: line, text: fmt.Sprintf("%s%s %s:%d %s", prefix, kind, file, line, callee)})
	}
	for _, file := range checked.files {
		if keep != nil && !keep(checked.fset.File(file.Pos()).Name()) {
			continue
		}
		called := map[ast.Expr]bool{}
		ast.Inspect(file, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				called[calledExpr(call)] = true
			}
			return true
		})
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				callee, name := calleeOf(checked.info, node)
				if callee == nil || !isNats(callee) {
					break
				}
				kind := "LOCAL"
				if _, ok := requests[funcKey(callee)]; ok {
					kind = "REQ"
				}
				add(name.Pos(), kind, calleeName(callee))
			case *ast.SelectorExpr:
				selection, ok := checked.info.Selections[node]
				if !ok || called[node] || selection.Kind() == types.FieldVal {
					break
				}
				if method, ok := selection.Obj().(*types.Func); ok && isNats(method) {
					add(node.Sel.Pos(), "VALUE", methodValueName(method))
				}
			}
			return true
		})
	}
	return sites
}

func waitedCalls(node ast.Node, visit func(*ast.CallExpr)) {
	waited(node, func(node ast.Node) {
		if call, ok := node.(*ast.CallExpr); ok {
			visit(call)
		}
	})
}

// waited calls visit for each node in node that the code holding it waits for: every node, those
// of its function literals included, but those of the call a go statement starts, which runs on
// a goroutine of its own; that call's receiver and arguments, which the go statement evaluates,
// are waited for.
func waited(node ast.Node, visit func(ast.Node)) {
	ast.Inspect(node, func(node ast.Node) bool {
		switch node := node.(type) {
		case nil:
		case *ast.GoStmt:
			if selector, ok := ast.Unparen(node.Call.Fun).(*ast.SelectorExpr); ok {
				waited(selector.X, visit)
			}
			for _, arg := range node.Call.Args {
				waited(arg, visit)
			}
			return false
		default:
			visit(node)
		}
		return true
	})
}

func calledExpr(call *ast.CallExpr) ast.Expr {
	fun := ast.Unparen(call.Fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		fun = ast.Unparen(generic.X)
	}
	return fun
}

func calleeOf(info *types.Info, call *ast.CallExpr) (*types.Func, *ast.Ident) {
	switch fun := calledExpr(call).(type) {
	case *ast.Ident:
		callee, _ := info.Uses[fun].(*types.Func)
		return callee, fun
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[fun]; ok {
			callee, _ := selection.Obj().(*types.Func)
			return callee, fun.Sel
		}
		callee, _ := info.Uses[fun.Sel].(*types.Func)
		return callee, fun.Sel
	}
	return nil, nil
}

func isNats(fn *types.Func) bool {
	if fn.Pkg() == nil {
		return false
	}
	path := fn.Pkg().Path()
	return path == natsModule || strings.HasPrefix(path, natsModule+"/")
}

func receiverOf(fn *types.Func) (string, bool) {
	recv := fn.Origin().Type().(*types.Signature).Recv()
	if recv == nil {
		return "", false
	}
	t := types.Unalias(recv.Type())
	pointer := false
	if p, ok := t.(*types.Pointer); ok {
		t, pointer = types.Unalias(p.Elem()), true
	}
	if named, ok := t.(*types.Named); ok {
		return named.Origin().Obj().Name(), pointer
	}
	return strings.ReplaceAll(types.TypeString(t, packageName), " ", ""), pointer
}

func packageName(pkg *types.Package) string { return pkg.Name() }

func keyOf(pkg, recv, name string) string {
	return pkg + " " + recv + " " + name
}

func funcKey(fn *types.Func) string {
	fn = fn.Origin()
	recv, _ := receiverOf(fn)
	path := ""
	if fn.Pkg() != nil {
		path = fn.Pkg().Path()
	}
	return keyOf(path, recv, fn.Name())
}

func calleeName(fn *types.Func) string {
	fn = fn.Origin()
	if recv, _ := receiverOf(fn); recv != "" {
		return fn.Pkg().Name() + "." + recv + "." + fn.Name()
	}
	return fn.Pkg().Name() + "." + fn.Name()
}

func methodValueName(fn *types.Func) string {
	fn = fn.Origin()
	recv, pointer := receiverOf(fn)
	star := ""
	if pointer {
		star = "*"
	}
	return fmt.Sprintf("(%s%s.%s).%s", star, fn.Pkg().Name(), recv, fn.Name())
}
