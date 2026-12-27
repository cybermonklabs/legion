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
type Registrar struct {
	Why   string `json:"why"`
	Items []Item `json:"items,omitempty"`
}

// initializes ends the ID of the Registrar that stands for the initialization of a package.
const initializes = " initialization"

const usesRun = "uses the method Run of a test"

// Registrars are the Registrars that p declares, by ID. p is a package outside the repository's own
// modules that imports testing, itself or through another package: no other one has a name for the
// type of the function that Run takes, and so none can call Run but as generic code (runGivenTo).
//
// A declaration is one where its code has any use for a value of the type of Run, or uses another
// Registrar, of p or of a package that p imports (p.Registrars). A type is one where a method of it
// is, since whoever holds the value can call that by an interface. The initialization of p is one
// where it uses one: it can give that to any other code before a test runs.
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
			if why[id] == "" && canBeRun(p.Info.TypeOf(e)) {
				why[id] = usesRun
			}
			if name, ok := e.(*ast.Ident); ok {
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
	id, ok := n.(*ast.Ident)
	if !ok {
		return a.runGivenTo(n)
	}
	obj := a.p.Info.Uses[id]
	if obj == nil || !a.outside(obj) {
		return ""
	}
	if r, ok := a.p.Registrars[declID(obj)]; ok {
		return "uses " + declID(obj) + ", which " + r.Why
	}
	var params *types.TypeParamList
	switch obj := obj.(type) {
	case *types.Func:
		params = obj.Origin().Signature().TypeParams()
	case *types.TypeName:
		if named, ok := obj.Type().(*types.Named); ok {
			params = named.TypeParams()
		}
	case *types.Var:
		if isRun(obj.Type()) {
			return "keeps the method Run of a test in " + obj.Name() + " of " + obj.Pkg().Path()
		}
	}
	for param := range params.TypeParams() {
		for m := range param.Underlying().(*types.Interface).Methods() {
			if m.Name() == "Run" {
				return "uses " + declID(obj) + ", which can call the method Run of a value that it is given"
			}
		}
	}
	return ""
}

// runGivenTo is the use that n makes of generic code of another module, or of code that the source
// does not name, by giving it a function of the type of Run. Such code can call it without a name for
// that type, as maps.DeleteFunc(m, t.Run) does. Code of our own that gets it is in the key.
func (a *analysis) runGivenTo(n ast.Node) string {
	info := a.p.Info
	switch n := n.(type) {
	case *ast.CallExpr:
		if _, isLit := ast.Unparen(n.Fun).(*ast.FuncLit); isLit || info.Types[n.Fun].IsType() {
			return ""
		}
		switch fn := info.Uses[calleeIdent(n.Fun)].(type) {
		case *types.Builtin:
			return ""
		case *types.Func:
			if !a.outside(fn) && !ofInterface(fn) {
				return ""
			}
		}
		sig, ok := info.TypeOf(n.Fun).Underlying().(*types.Signature)
		if ok && holdsRun(sig.Params()) {
			return "gives " + types.ExprString(n.Fun) + " the method Run of a test, which it can call"
		}
	case *ast.CompositeLit:
		if named, ok := types.Unalias(info.TypeOf(n)).(*types.Named); ok && a.outside(named.Obj()) && holdsRun(named) {
			return "gives a " + types.ExprString(n.Type) + " the method Run of a test, which it can call"
		}
	}
	return ""
}

// holdsRun reports whether the type of a value says that it holds a function of the type of Run. It
// reads a named type only where that has type arguments: another module's code cannot look into a
// type of ours that it gets as a type argument, and a type of its own that names the type of Run is
// a Registrar.
func holdsRun(t types.Type) bool { return holdsRunIn(t, map[types.Object]bool{}) }

// holdsRunIn is holdsRun inside the generic types of seen, none of which holds more by itself.
func holdsRunIn(t types.Type, seen map[types.Object]bool) bool {
	if isRun(t) {
		return true
	}
	if named, ok := types.Unalias(t).(*types.Named); ok {
		if named.TypeArgs().Len() == 0 || seen[named.Obj()] {
			return false
		}
		seen[named.Obj()] = true
	}
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		return holdsRunIn(u.Elem(), seen)
	case *types.Slice:
		return holdsRunIn(u.Elem(), seen)
	case *types.Array:
		return holdsRunIn(u.Elem(), seen)
	case *types.Chan:
		return holdsRunIn(u.Elem(), seen)
	case *types.Map:
		return holdsRunIn(u.Key(), seen) || holdsRunIn(u.Elem(), seen)
	case *types.Signature:
		return holdsRunIn(u.Params(), seen) || holdsRunIn(u.Results(), seen)
	case *types.Tuple:
		for v := range u.Variables() {
			if holdsRunIn(v.Type(), seen) {
				return true
			}
		}
	case *types.Struct:
		for f := range u.Fields() {
			if holdsRunIn(f.Type(), seen) {
				return true
			}
		}
	}
	return false
}

// isRun reports whether a type is that of the method Run of a *testing.T.
func isRun(t types.Type) bool {
	name, body, result := runShape(t)
	return name != nil && types.Identical(name, types.Typ[types.String]) && types.Identical(result, types.Typ[types.Bool]) && isTestFunc(body)
}

// canBeRun is isRun for generic code as well: a type parameter can be any part of that type.
func canBeRun(t types.Type) bool {
	name, body, result := runShape(t)
	if name == nil {
		return false
	}
	param := func(t types.Type) bool {
		_, ok := types.Unalias(t).(*types.TypeParam)
		return ok
	}
	return (param(name) || types.Identical(name, types.Typ[types.String])) && (param(result) || types.Identical(result, types.Typ[types.Bool])) &&
		(param(body) && !types.Identical(name, body) && !types.Identical(result, body) || isTestFunc(body))
}

func runShape(t types.Type) (name, body, result types.Type) {
	if t == nil {
		return nil, nil, nil
	}
	sig, ok := t.Underlying().(*types.Signature)
	if !ok || sig.Params().Len() != 2 || sig.Results().Len() != 1 || sig.Variadic() {
		return nil, nil, nil
	}
	return sig.Params().At(0).Type(), sig.Params().At(1).Type(), sig.Results().At(0).Type()
}

// isTestFunc reports whether a type is that of the functions that a test runs as a subtest.
func isTestFunc(t types.Type) bool {
	sig, ok := t.Underlying().(*types.Signature)
	return ok && sig.Params().Len() == 1 && sig.Results().Len() == 0 && isTesting(sig.Params().At(0).Type(), "T")
}
