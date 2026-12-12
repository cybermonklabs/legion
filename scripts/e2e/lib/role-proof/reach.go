//go:build ignore

package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
)

// reached is what a test reaches: the helpers of its own directory, the changed functions among
// them, and the evidence of each boundary.
type reached struct {
	helpers, touched, nats, socket, synctest, clock map[string]bool
}

// facts is what one function's own body reaches: the functions and methods of its directory it
// names, and the evidence of each boundary its own calls cross, a call into another package of
// the repository included.
type facts struct {
	callees                       []*goFunc
	nats, socket, synctest, clock map[string]bool
}

func newFacts() *facts {
	return &facts{nats: map[string]bool{}, socket: map[string]bool{}, synctest: map[string]bool{}, clock: map[string]bool{}}
}

// clientKinds are the composite literal types whose values open a socket through a method.
var clientKinds = map[[2]string][]string{
	{"net/http", "Client"}:    {"Do", "Get", "Post", "Head", "PostForm"},
	{"net", "Dialer"}:         {"Dial", "DialContext"},
	{"net", "ListenConfig"}:   {"Listen", "ListenPacket"},
	{"net/http", "Server"}:    {"ListenAndServe", "ListenAndServeTLS"},
	{"net/http", "Transport"}: {"RoundTrip"},
}

// reachOf walks a test and every function and method of its directory it names, transitively.
// A function is followed by its name in its package, or through the import of the package under
// test. A method is followed through the type of its receiver where the walk can tell it (a
// receiver, a parameter, a variable built by a composite literal, new or a function or method of
// the directory, a field of such a type, an embedded type's method), and by its name where one
// method of the directory alone carries that name. A call into another package of the repository
// counts by what that function's own body calls, one package deep.
func (r *runner) reachOf(d *goDir, test *goFunc, changed map[string]string) reached {
	found := reached{helpers: map[string]bool{}, touched: map[string]bool{}, nats: map[string]bool{}, socket: map[string]bool{}, synctest: map[string]bool{}, clock: map[string]bool{}}
	seen := map[*goFunc]bool{test: true}
	queue := []*goFunc{test}
	for len(queue) > 0 {
		fn := queue[0]
		queue = queue[1:]
		own := r.factsOf(d, fn, fn == test)
		maps.Copy(found.nats, own.nats)
		maps.Copy(found.socket, own.socket)
		maps.Copy(found.synctest, own.synctest)
		maps.Copy(found.clock, own.clock)
		for _, callee := range own.callees {
			if seen[callee] {
				continue
			}
			seen[callee] = true
			queue = append(queue, callee)
			found.helpers[fmt.Sprintf("%s (%s:%d)", callee.key, callee.file.path, d.fset.Position(callee.decl.Pos()).Line)] = true
			if _, ok := changed[callee.key]; ok {
				found.touched[callee.key] = true
			}
		}
	}
	return found
}

// factsOf reads one function's own body once; a test's own body is read with no " in <helper>"
// in its evidence.
func (r *runner) factsOf(d *goDir, fn *goFunc, root bool) *facts {
	if own, ok := d.facts[fn]; ok && !root {
		return own
	}
	in := " in " + fn.key
	if root {
		in = ""
	}
	own := newFacts()
	seen := map[*goFunc]bool{}
	r.scanFunc(d, fn, in, own, func(callee *goFunc) {
		if callee != nil && callee != fn && !seen[callee] {
			seen[callee] = true
			own.callees = append(own.callees, callee)
		}
	}, true)
	if !root {
		d.facts[fn] = own
	}
	return own
}

// typeName is the name of the type an expression of a type spells, a pointer, a generic
// instance and a parenthesis taken off, or "" for a type of another package or no named type.
func typeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return typeName(t.X)
	case *ast.ParenExpr:
		return typeName(t.X)
	case *ast.IndexExpr:
		return typeName(t.X)
	case *ast.IndexListExpr:
		return typeName(t.X)
	}
	return ""
}

// methodOf finds the method name of type t in the directory, through embedded types too.
func (d *goDir) methodOf(t, name string, depth int) *goFunc {
	if t == "" || depth > 4 {
		return nil
	}
	if m := d.methodsByType[t][name]; m != nil {
		return m
	}
	for _, inner := range d.embedded[t] {
		if m := d.methodOf(inner, name, depth+1); m != nil {
			return m
		}
	}
	return nil
}

// fieldType finds the type of field name of type t in the directory, through embedded types too.
func (d *goDir) fieldType(t, name string, depth int) string {
	if t == "" || depth > 4 {
		return ""
	}
	if field, ok := d.fields[t][name]; ok {
		return field
	}
	for _, inner := range d.embedded[t] {
		if field := d.fieldType(inner, name, depth+1); field != "" {
			return field
		}
	}
	return ""
}

// firstResult is the type of a function's first result.
func firstResult(fn *goFunc) string {
	if fn == nil || fn.decl.Type.Results == nil || len(fn.decl.Type.Results.List) == 0 {
		return ""
	}
	return typeName(fn.decl.Type.Results.List[0].Type)
}

// typing reads the types of a function's variables in the order its text gives them.
type typing struct {
	d    *goDir
	f    *goFile
	vars map[string]string
}

func (t *typing) bind(name, typ string) {
	if name == "_" {
		return
	}
	if old, ok := t.vars[name]; ok && old != typ {
		typ = ""
	}
	t.vars[name] = typ
}

func (t *typing) bindFields(list *ast.FieldList) {
	if list == nil {
		return
	}
	for _, field := range list.List {
		for _, name := range field.Names {
			t.bind(name.Name, typeName(field.Type))
		}
	}
}

// exprType is the directory type an expression's value has, or "" where the walk cannot tell.
func (t *typing) exprType(expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.Ident:
		return t.vars[x.Name]
	case *ast.ParenExpr:
		return t.exprType(x.X)
	case *ast.StarExpr:
		return t.exprType(x.X)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return t.exprType(x.X)
		}
	case *ast.CompositeLit:
		return typeName(x.Type)
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok {
			if _, isImport := t.f.imports[id.Name]; isImport {
				if _, bound := t.vars[id.Name]; !bound {
					return ""
				}
			}
		}
		return t.d.fieldType(t.exprType(x.X), x.Sel.Name, 0)
	case *ast.CallExpr:
		switch fun := x.Fun.(type) {
		case *ast.Ident:
			if fun.Name == "new" && len(x.Args) == 1 {
				return typeName(x.Args[0])
			}
			if _, bound := t.vars[fun.Name]; !bound {
				return firstResult(t.d.funcs[t.f.pkg][fun.Name])
			}
		case *ast.SelectorExpr:
			if id, ok := fun.X.(*ast.Ident); ok {
				if _, isImport := t.f.imports[id.Name]; isImport {
					if _, bound := t.vars[id.Name]; !bound {
						return firstResult(t.d.funcs[t.d.underTest][fun.Sel.Name])
					}
				}
			}
			return firstResult(t.d.methodOf(t.exprType(fun.X), fun.Sel.Name, 0))
		}
	}
	return ""
}

// scanFunc records the boundary evidence of one function's body and gives add each function and
// method of its directory it reaches. With hop set, a call into another package of the repository
// is read one package deep.
func (r *runner) scanFunc(d *goDir, fn *goFunc, in string, found *facts, add func(*goFunc), hop bool) {
	body := fn.decl.Body
	if body == nil {
		return
	}
	f := fn.file
	types := &typing{d: d, f: f, vars: map[string]string{}}
	if fn.decl.Recv != nil {
		types.bindFields(fn.decl.Recv)
	}
	types.bindFields(fn.decl.Type.Params)
	types.bindFields(fn.decl.Type.Results)
	clients := map[string][]string{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.FuncLit:
			types.bindFields(s.Type.Params)
			types.bindFields(s.Type.Results)
		case *ast.AssignStmt:
			for i, target := range s.Lhs {
				id, ok := target.(*ast.Ident)
				if !ok {
					continue
				}
				switch {
				case len(s.Rhs) == len(s.Lhs):
					types.bind(id.Name, types.exprType(s.Rhs[i]))
					if methods := r.clientMethods(f, s.Rhs[i]); methods != nil {
						clients[id.Name] = methods
					}
				case i == 0 && len(s.Rhs) == 1:
					types.bind(id.Name, types.exprType(s.Rhs[0]))
				default:
					types.bind(id.Name, "")
				}
			}
		case *ast.ValueSpec:
			for i, name := range s.Names {
				switch {
				case s.Type != nil:
					types.bind(name.Name, typeName(s.Type))
				case i < len(s.Values):
					types.bind(name.Name, types.exprType(s.Values[i]))
				default:
					types.bind(name.Name, "")
				}
				if i < len(s.Values) {
					if methods := r.clientMethods(f, s.Values[i]); methods != nil {
						clients[name.Name] = methods
					}
				}
			}
		case *ast.RangeStmt:
			for _, target := range []ast.Expr{s.Key, s.Value} {
				if id, ok := target.(*ast.Ident); ok {
					types.bind(id.Name, "")
				}
			}
		}
		return true
	})
	at := func(node ast.Node) string {
		return fmt.Sprintf("%s:%d", f.path, d.fset.Position(node.Pos()).Line)
	}
	var visit func(ast.Node) bool
	visit = func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
				switch recv := sel.X.(type) {
				case *ast.Ident:
					if importPath, ok := f.imports[recv.Name]; ok && importPath == "os/exec" && (sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext") {
						for _, arg := range x.Args {
							if lit, ok := arg.(*ast.BasicLit); ok && lit.Kind == token.STRING {
								if value, err := strconv.Unquote(lit.Value); err == nil && (path.Base(value) == "natsd" || path.Base(value) == "nats-server") {
									found.nats[fmt.Sprintf("%s: exec.%s(%q)%s", at(x), sel.Sel.Name, value, in)] = true
								}
							}
						}
					}
					if methods, ok := clients[recv.Name]; ok && slices.Contains(methods, sel.Sel.Name) {
						found.socket[fmt.Sprintf("%s: %s.%s%s", at(x), recv.Name, sel.Sel.Name, in)] = true
					}
				case *ast.SelectorExpr:
					if pkg, ok := recv.X.(*ast.Ident); ok && f.imports[pkg.Name] == "net/http" && recv.Sel.Name == "DefaultClient" && slices.Contains(clientKinds[[2]string{"net/http", "Client"}], sel.Sel.Name) {
						found.socket[fmt.Sprintf("%s: http.DefaultClient.%s%s", at(x), sel.Sel.Name, in)] = true
					}
				default:
					if methods := r.clientMethods(f, sel.X); methods != nil && slices.Contains(methods, sel.Sel.Name) {
						found.socket[fmt.Sprintf("%s: a client literal's %s%s", at(x), sel.Sel.Name, in)] = true
					}
				}
			}
		case *ast.SelectorExpr:
			if pkg, ok := x.X.(*ast.Ident); ok {
				_, bound := types.vars[pkg.Name]
				if importPath, ok := f.imports[pkg.Name]; ok && !bound {
					name := x.Sel.Name
					label := fmt.Sprintf("%s: %s.%s%s", at(x), pkg.Name, name, in)
					markers(importPath, name, label, found)
					if dir, ok := r.dirOfImport(importPath); ok {
						switch {
						case dir == d.dir:
							if add != nil {
								add(d.funcs[d.underTest][name])
							}
						case hop:
							callee := r.hopFacts(dir, name)
							for _, pair := range []struct{ from, to map[string]bool }{{callee.nats, found.nats}, {callee.socket, found.socket}, {callee.synctest, found.synctest}, {callee.clock, found.clock}} {
								for evidence := range pair.from {
									pair.to[label+" -> "+evidence] = true
								}
							}
						}
					}
					return false
				}
			}
			if add != nil {
				receiver := types.exprType(x.X)
				switch method := d.methodOf(receiver, x.Sel.Name, 0); {
				case method != nil:
					add(method)
				case receiver == "" && len(d.methods[x.Sel.Name]) == 1:
					add(d.methods[x.Sel.Name][0])
				}
			}
			ast.Inspect(x.X, visit)
			return false
		case *ast.Ident:
			if _, bound := types.vars[x.Name]; !bound && add != nil {
				add(d.funcs[f.pkg][x.Name])
			}
		}
		return true
	}
	ast.Inspect(body, visit)
}

// markers records the boundary a reference to name of the package importPath crosses.
func markers(importPath, name, label string, found *facts) {
	switch {
	case strings.HasSuffix(importPath, "/testnats") && (strings.HasPrefix(name, "Start") || name == "URL" || name == "Connect" || name == "JetStream"):
		found.nats[label] = true
	case strings.HasSuffix(importPath, "/bustest") && name == "HeldClient":
		found.nats[label] = true
	case importPath == "github.com/nats-io/nats.go" && name == "Connect":
		found.nats[label] = true
	case importPath == "github.com/nats-io/nats-server/v2/server" && name == "NewServer":
		found.nats[label] = true
	case importPath == "github.com/nats-io/nats-server/v2/test" && strings.HasPrefix(name, "Run"):
		found.nats[label] = true
	case importPath == "net" && (strings.HasPrefix(name, "Dial") || strings.HasPrefix(name, "Listen")):
		found.socket[label] = true
	case importPath == "net/http/httptest" && (name == "NewServer" || name == "NewTLSServer" || name == "NewUnstartedServer"):
		found.socket[label] = true
	case importPath == "net/http" && (name == "Get" || name == "Post" || name == "Head" || name == "PostForm" || name == "ListenAndServe" || name == "ListenAndServeTLS"):
		found.socket[label] = true
	case importPath == "testing/synctest" && (name == "Test" || name == "Run"):
		found.synctest[label] = true
	case strings.HasSuffix(importPath, "/clock/clocktest") && (name == "New" || name == "Held" || name == "Fake"):
		found.clock[label] = true
	}
}

// hopFacts reads, once, what the own body of the function name of the repository's package in
// dir reaches, without following its calls further.
func (r *runner) hopFacts(dir, name string) *facts {
	key := dir + "\x00" + name
	if own, ok := r.hops[key]; ok {
		return own
	}
	own := newFacts()
	r.hops[key] = own
	target := r.loadDir(dir)
	for _, f := range target.files {
		if f.test {
			continue
		}
		if fn := target.funcs[f.pkg][name]; fn != nil && !fn.file.test {
			r.scanFunc(target, fn, "", own, nil, false)
			break
		}
	}
	return own
}

// clientMethods answers, for an expression that builds a value of one of clientKinds (a
// composite literal or its address), the methods of that value that open a socket.
func (r *runner) clientMethods(f *goFile, expr ast.Expr) []string {
	if unary, ok := expr.(*ast.UnaryExpr); ok && unary.Op == token.AND {
		expr = unary.X
	}
	if paren, ok := expr.(*ast.ParenExpr); ok {
		return r.clientMethods(f, paren.X)
	}
	lit, ok := expr.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	sel, ok := lit.Type.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return nil
	}
	return clientKinds[[2]string{f.imports[pkg.Name], sel.Sel.Name}]
}
