package summary

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
)

// Registrar is a declaration of another module by which code of that module can register a subtest.
// Why says so, for a sentence that starts with its ID and "which". Items are the constant names that
// a function registers with the test it is given, each with those below it.
//
// What gives a test to that code, and how, does not matter: the code runs only where code of our own
// uses a declaration that leads to it, and a key holds every declaration that its test can reach. So
// a test that reaches no Registrar gets no subtest from another module, whatever holds the test.
//
// Code calls Run by naming it, or by a value of its type that other code made. The first is what
// Registrars reads. The second starts where some code takes Run as a value: in another module that
// code is a Registrar, and in our own it counts as a use of one (runValues).
type Registrar struct {
	Why   string `json:"why"`
	Items []Item `json:"items,omitempty"`
}

// initializes ends the ID of the Registrar that stands for the initialization of a package.
const initializes = " initialization"

const usesRun = "uses the method Run of a test"

// MayHoldRegistrars reports whether the source of a package that does not import testing can still
// declare a Registrar: generic code names Run as a method of an interface, with its own type
// parameters for the types that testing declares.
func MayHoldRegistrars(files []*ast.File) bool {
	found := false
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			i, ok := n.(*ast.InterfaceType)
			if !ok {
				return !found
			}
			for _, m := range i.Methods.List {
				// A function type in a constraint is an element with no name.
				sig, ok := m.Type.(*ast.FuncType)
				found = found || ok && len(m.Names) == 1 && m.Names[0].Name == "Run" && sig.Params.NumFields() == 2 && sig.Results.NumFields() == 1
			}
			return !found
		})
	}
	return found
}

// Registrars are the Registrars that p, a package outside the repository's own modules, declares, by
// ID.
//
// A declaration is one where its code names the type of Run, which any use of the method does, or a
// method Run of an interface that a test can have, or uses another Registrar, of p or of a package
// that p imports (p.Registrars). A type is one where a method of it is, since whoever holds the
// value can call that by an interface. The initialization of p is one where it uses one: it can give
// that to any other code before a test runs.
func Registrars(p *Package) map[string]Registrar {
	alone := *p
	alone.Own = func(path string) bool { return path == p.Path }
	a := newAnalysis(&alone)
	uses, why, names := map[string]map[string]bool{}, map[string]string{}, map[string][]Item{}
	read := func(id string, root ast.Node) {
		if uses[id] == nil {
			uses[id] = map[string]bool{}
		}
		ast.Inspect(root, func(n ast.Node) bool {
			e, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			name, isName := e.(*ast.Ident)
			if why[id] == "" && (isRun(p.Info.TypeOf(e)) || isName && (runOfInterface(p.Info.Defs[name]) || runOfInterface(p.Info.Uses[name]))) {
				why[id] = usesRun
			}
			if isName {
				used := declID(p.Info.Uses[name])
				uses[id][used] = true
				if r, ok := p.Registrars[used]; ok && why[id] == "" {
					why[id] = "uses " + used + ", which " + r.Why
				}
			}
			return true
		})
	}
	for _, f := range p.Files {
		for _, d := range f.AST.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				id := declID(p.Info.Defs[d.Name])
				if id == "" {
					id = p.Path + initializes
				}
				read(id, d)
				if t := a.testingT(d.Type); t != nil && d.Body != nil {
					names[id] = a.scope(scope{decl: d, node: d, body: d.Body, t: t, dry: true}).Items
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						id := declID(p.Info.Defs[s.Name])
						read(id, s)
						if named, ok := p.Info.Defs[s.Name].Type().(*types.Named); ok {
							for m := range named.Methods() {
								uses[id][declID(m)] = true
							}
						}
					case *ast.ValueSpec:
						if d.Tok != token.VAR {
							continue
						}
						for _, name := range s.Names {
							read(declID(p.Info.Defs[name]), s)
						}
						if slices.ContainsFunc(s.Values, func(v ast.Expr) bool { return !inert(p.Info, v) }) {
							read(p.Path+initializes, s)
						}
					}
				}
			}
		}
	}
	// "" stands for whatever is no declaration of a package.
	delete(why, "")
	for again := true; again; {
		again = false
		for _, id := range slices.Sorted(maps.Keys(uses)) {
			if why[id] != "" || id == "" {
				continue
			}
			for _, used := range slices.Sorted(maps.Keys(uses[id])) {
				if why[used] != "" {
					why[id], again = "uses "+used+", which "+why[used], true
					break
				}
			}
		}
	}
	out := map[string]Registrar{}
	for id, w := range why {
		if w != "" {
			out[id] = Registrar{Why: w, Items: namesOf(names[id], names, []string{id})}
		}
	}
	return out
}

// Unread is what Registrars gives for a package whose code cannot be read.
func Unread(path, why string) map[string]Registrar {
	return map[string]Registrar{path + initializes: {Why: why}}
}

// initRegistrar is why another module can register a subtest with any test of a binary that links
// these, if its initialization is among them.
func initRegistrar(all map[string]Registrar) string {
	for _, id := range slices.Sorted(maps.Keys(all)) {
		if strings.HasSuffix(id, initializes) {
			return "the binary runs the " + strings.TrimPrefix(initializes, " ") + " of " + strings.TrimSuffix(id, initializes) + ", which " + all[id].Why
		}
	}
	return ""
}

// namesOf are the constant names that items register, with those of the functions of their own
// package that they hand the test to or run, by the IDs of those functions. within are the
// functions around items, none of which is read again inside itself.
func namesOf(items []Item, registered map[string][]Item, within []string) []Item {
	var out []Item
	for _, item := range items {
		below, around := item.Items, within
		if id := item.Call + item.Sub; slices.Contains(within, id) {
			below = nil
		} else if id != "" {
			below, around = registered[id], append(slices.Clone(within), id)
		}
		below = namesOf(below, registered, around)
		if item.Call != "" {
			out = append(out, below...)
		} else {
			out = append(out, Item{Name: item.Name, Scope: Scope{Items: below}})
		}
	}
	return out
}

func (a *analysis) outside(obj types.Object) bool {
	return obj.Pkg() != nil && obj.Pkg().Path() != "testing" && !a.p.Own(obj.Pkg().Path())
}

// registrarAt is the use of a Registrar that the node n of our own code is, with why it is one.
func (a *analysis) registrarAt(n ast.Node) string {
	if a.taken[n] {
		return "takes the method Run of a test as a value, which any code that gets it can call"
	}
	id, ok := n.(*ast.Ident)
	if !ok || a.p.Info.Uses[id] == nil || !a.outside(a.p.Info.Uses[id]) {
		return ""
	}
	used := declID(a.p.Info.Uses[id])
	if r, ok := a.p.Registrars[used]; ok {
		return "uses " + used + ", which " + r.Why
	}
	return ""
}

// runValues are the expressions by which the code of p has the method Run of a test, or another
// function of its type, as a value. Code can have the method only where a selector names it, so each
// such selector is one, unless the code calls it there or gives it to a local variable of the type of
// Run that it does nothing with but call.
func runValues(p *Package) map[ast.Node]bool {
	each := func(visit func(n ast.Node)) {
		for _, f := range p.Files {
			ast.Inspect(f.AST, func(n ast.Node) bool {
				visit(n)
				return true
			})
		}
	}
	called := map[ast.Expr]bool{}
	each(func(n ast.Node) {
		if call, ok := n.(*ast.CallExpr); ok {
			unwrap(call.Fun, func(e ast.Expr) { called[e] = true })
		}
	})
	values := map[ast.Node]bool{}
	each(func(n ast.Node) {
		if e, ok := n.(ast.Expr); ok && !called[e] {
			if tv := p.Info.Types[e]; tv.IsValue() && (isRun(tv.Type) || namesRun(p.Info, e)) {
				values[e] = true
			}
		}
	})
	// Each use of such a variable other than to call it is a value of its own above. One of another
	// type, as in `var run any = t.Run`, does not say what it holds.
	local := func(to, from ast.Expr) {
		id, _ := to.(*ast.Ident)
		v := p.Info.Defs[id]
		if v != nil && isRun(v.Type()) && v.Parent() != v.Pkg().Scope() {
			unwrap(from, func(e ast.Expr) { delete(values, e) })
		}
	}
	each(func(n ast.Node) {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i := range min(len(n.Lhs), len(n.Rhs)) {
				local(n.Lhs[i], n.Rhs[i])
			}
		case *ast.ValueSpec:
			for i := range min(len(n.Names), len(n.Values)) {
				local(n.Names[i], n.Values[i])
			}
		}
	})
	return values
}

// unwrap visits an expression and what stands in its parentheses.
func unwrap(e ast.Expr, visit func(e ast.Expr)) {
	visit(e)
	if p, ok := e.(*ast.ParenExpr); ok {
		unwrap(p.X, visit)
	}
}

// namesRun reports whether an expression is a selector of the method Run of a test, or of an
// interface that a test can have. The type of the expression is not always that of Run: in generic
// code it has type parameters, and that of (*testing.T).Run has the test as a further parameter.
func namesRun(info *types.Info, e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || info.Uses[sel.Sel] == nil {
		return false
	}
	return isRun(info.Uses[sel.Sel].Type()) || runOfInterface(info.Uses[sel.Sel])
}

// isRun reports whether a type is that of the method Run of a *testing.T.
func isRun(t types.Type) bool {
	return runShape(t, func(t, want types.Type) bool { return want != nil && types.Identical(t, want) }, func(t types.Type) bool { return isTesting(t, "T") })
}

// runOfInterface reports whether an object is a method Run of an interface that a *testing.T can
// have. In generic code, a type parameter can stand for any part of its type.
func runOfInterface(obj types.Object) bool {
	fn, ok := obj.(*types.Func)
	if !ok || fn.Name() != "Run" || !ofInterface(fn) {
		return false
	}
	param := func(t types.Type) bool {
		_, ok := types.Unalias(t).(*types.TypeParam)
		return ok
	}
	return runShape(fn.Type(), func(t, want types.Type) bool { return param(t) || want != nil && types.Identical(t, want) }, func(t types.Type) bool {
		p, ok := types.Unalias(t).(*types.Pointer)
		return param(t) || isTesting(t, "T") || ok && param(p.Elem())
	})
}

// runShape reports whether t is a function of a string and a function of a test that returns a
// bool. is compares a part with its type, and with nil where the part is the whole function of a
// test, and isTest says whether a type is that of a test.
func runShape(t types.Type, is func(t, want types.Type) bool, isTest func(t types.Type) bool) bool {
	if t == nil {
		return false
	}
	sig, ok := t.Underlying().(*types.Signature)
	if !ok || sig.Params().Len() != 2 || sig.Results().Len() != 1 || sig.Variadic() ||
		!is(sig.Params().At(0).Type(), types.Typ[types.String]) || !is(sig.Results().At(0).Type(), types.Typ[types.Bool]) {
		return false
	}
	body := sig.Params().At(1).Type()
	of, ok := body.Underlying().(*types.Signature)
	return ok && of.Params().Len() == 1 && of.Results().Len() == 0 && isTest(of.Params().At(0).Type()) || !ok && is(body, nil)
}
