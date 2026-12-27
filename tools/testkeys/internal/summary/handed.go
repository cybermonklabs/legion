package summary

import (
	"cmp"
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strconv"
)

// Handing is what a function of another module does with a test that its caller gives it: why the
// names beside the call have no key, if anything, and the constant names that the function
// registers with the test itself, each an Item with a name and those below it alone.
type Handing struct {
	Why   string `json:"why,omitempty"`
	Items []Item `json:"items,omitempty"`
}

// Handed says what the functions of a package outside the repository's own modules do with a test
// that a caller gives them. It has an entry for each parameter of a function that can take one, by
// HandedKey. Its Why is empty where the function never calls Run on the test, and gives the test
// to no code but functions of which the same holds. Such a function registers no subtest with it,
// at once or later, also where a cleanup or a goroutine of its own holds the test, and no other
// code can get the test from it. Every other Why says the first thing that the function does
// beyond that, for a sentence that starts with its name and "which".
//
// The function follows the value of the parameter, and not its type: an interface without the
// method Run can hold a *testing.T, and an assertion takes it back out. So a variable that the
// value is assigned or asserted to is followed as the parameter is.
func Handed(p *Package) map[string]Handing {
	h := &handing{info: p.Info, path: p.Path, other: p.Handed, results: map[types.Object]bool{}, why: map[string]string{}, gives: map[string]map[string]string{}}
	alone := *p
	alone.Own = func(path string) bool { return path == p.Path }
	a := &analysis{p: &alone, named: map[*ast.CallExpr]bool{}}
	// registered holds what each function registers with its *testing.T, by its ID, and whole the
	// call of the function for the parameter that takes that test.
	registered, whole := map[string][]Item{}, map[string][]Item{}
	for _, f := range p.Files {
		ast.Inspect(f.AST, func(n ast.Node) bool {
			if fn, ok := n.(*ast.FuncType); ok && fn.Results != nil {
				for _, field := range fn.Results.List {
					for _, name := range field.Names {
						h.results[p.Info.Defs[name]] = true
					}
				}
			}
			return true
		})
		for _, d := range f.AST.Decls {
			d, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			fn, ok := p.Info.Defs[d.Name].(*types.Func)
			if !ok {
				continue
			}
			params := fn.Signature().Params()
			for i := range params.Len() {
				if !takesTest(params.At(i).Type()) {
					continue
				}
				key := HandedKey(fn, i)
				h.why[key], h.gives[key] = "", map[string]string{}
				if d.Body == nil {
					h.why[key] = "has no Go code to read"
					continue
				}
				h.follow(key, d.Body, params.At(i))
				if t := a.testingT(d.Type); t == params.At(i) {
					id := declID(fn)
					registered[id] = a.scope(scope{decl: d, node: d, body: d.Body, t: t, dry: true}).Items
					whole[key] = []Item{{Call: id}}
				}
			}
		}
	}
	// What a function does with the test, each function that gives it the test does as well.
	for again := true; again; {
		again = false
		for _, key := range slices.Sorted(maps.Keys(h.gives)) {
			for _, to := range slices.Sorted(maps.Keys(h.gives[key])) {
				why, read := h.why[to]
				if !read {
					why = notATest
				}
				if why != "" && h.why[key] == "" {
					h.why[key], again = "gives it to "+h.gives[key][to]+", which "+why, true
				}
			}
		}
	}
	out := map[string]Handing{}
	for key, why := range h.why {
		out[key] = Handing{Why: why, Items: names(whole[key], registered, nil)}
	}
	return out
}

// names are the constant names that items register, with those of the functions of their own
// package that they hand the test to or run, by the IDs of those functions. within are the
// functions around items, none of which is read again inside itself.
func names(items []Item, registered map[string][]Item, within []string) []Item {
	var out []Item
	for _, item := range items {
		below, around := item.Items, within
		if id := cmp.Or(item.Call, item.Sub); slices.Contains(within, id) {
			below = nil
		} else if id != "" {
			below, around = registered[id], append(slices.Clone(within), id)
		}
		below = names(below, registered, around)
		if item.Call != "" {
			out = append(out, below...)
		} else {
			out = append(out, Item{Name: item.Name, Scope: Scope{Items: below}})
		}
	}
	return out
}

const notATest = "takes it as another type than a test's"

// HandedKey names a parameter of a function in what Handed gives.
func HandedKey(fn *types.Func, param int) string {
	return fn.Origin().FullName() + " " + strconv.Itoa(param)
}

// TakesTest reports whether a function or a method of a package has a parameter that Handed has an
// entry for.
func TakesTest(pkg *types.Package) bool {
	takes := func(fn *types.Func) bool {
		params := fn.Signature().Params()
		for i := range params.Len() {
			if takesTest(params.At(i).Type()) {
				return true
			}
		}
		return false
	}
	for _, name := range pkg.Scope().Names() {
		switch obj := pkg.Scope().Lookup(name).(type) {
		case *types.Func:
			if takes(obj) {
				return true
			}
		case *types.TypeName:
			if named, ok := obj.Type().(*types.Named); ok && !obj.IsAlias() && slices.ContainsFunc(slices.Collect(named.Methods()), takes) {
				return true
			}
		}
	}
	return false
}

// takesTest reports whether a parameter of this type is one for a test: a *testing.T, or an
// interface with a method by which a test reports. A parameter that can hold a test for another
// reason, such as one of type any, is not read.
func takesTest(t types.Type) bool {
	if isTesting(t, "T") {
		return true
	}
	i, ok := t.Underlying().(*types.Interface)
	if _, generic := types.Unalias(t).(*types.TypeParam); generic || !ok {
		return false
	}
	for m := range i.Methods() {
		switch m.Name() {
		case "Errorf", "Fail", "FailNow", "Fatal", "Fatalf", "Helper", "Cleanup":
			return true
		}
	}
	return false
}

// handing reads the functions of one package. results holds the named results of its functions and
// function literals, which a return without a value returns. gives holds, for each parameter, those
// of the package's own functions that its value reaches, with the function's name.
type handing struct {
	info    *types.Info
	path    string
	other   func(fn *types.Func, param int) Handing
	results map[types.Object]bool
	why     map[string]string
	gives   map[string]map[string]string
}

func (h *handing) follow(key string, body *ast.BlockStmt, test types.Object) {
	holds := map[types.Object]bool{test: true}
	for again := true; again; {
		again = false
		ast.PreorderStack(body, nil, func(n ast.Node, stack []ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok || !holds[h.info.Uses[id]] {
				return true
			}
			into, why := h.use(key, id, stack)
			if h.why[key] == "" {
				h.why[key] = why
			}
			for _, v := range into {
				if !holds[v] {
					holds[v], again = true, true
				}
			}
			return true
		})
	}
}

// use reads what the code does with the test that e holds, at the top of stack: the variables that
// hold the test after it, or why nothing can follow it further.
func (h *handing) use(key string, e ast.Expr, stack []ast.Node) (into []types.Object, why string) {
	for i := len(stack) - 1; i >= 0; i-- {
		switch p := stack[i].(type) {
		case *ast.ParenExpr:
			e = p
			continue
		case *ast.TypeAssertExpr:
			if p.Type == nil {
				return h.clauses(stack[:i]), ""
			}
			e = p
			continue
		case *ast.CallExpr:
			at := slices.Index(p.Args, e)
			if at >= 0 && h.info.Types[p.Fun].IsType() {
				e = p
				continue
			}
			if at < 0 {
				return nil, "calls it"
			}
			if why := givenTo(h.info, p, at, func(fn *types.Func, param int) string {
				if fn.Pkg().Path() != h.path {
					return h.other(fn, param).Why
				}
				h.gives[key][HandedKey(fn, param)] = fn.FullName()
				return ""
			}); why != "" {
				return nil, "gives it to " + why
			}
			return nil, ""
		case *ast.SelectorExpr:
			if sel := h.info.Selections[p]; sel == nil || sel.Kind() != types.MethodVal {
				return nil, "reads a field of it"
			}
			if p.Sel.Name == "Run" {
				return nil, "calls its method Run"
			}
			return nil, ""
		case *ast.BinaryExpr, *ast.SwitchStmt, *ast.CaseClause:
			return nil, ""
		case *ast.AssignStmt:
			if slices.Contains(p.Lhs, e) {
				return nil, ""
			}
			return h.assigned(p.Lhs[max(0, slices.Index(p.Rhs, e))])
		case *ast.ValueSpec:
			return h.assigned(p.Names[max(0, slices.Index(p.Values, e))])
		case *ast.ReturnStmt:
			return nil, "returns it"
		case *ast.CompositeLit, *ast.KeyValueExpr:
			return nil, "keeps it in a value"
		}
		break
	}
	return nil, "does something with it that the analysis does not follow"
}

// assigned is the variable that an assignment gives the test, where that is a variable of the
// function itself.
func (h *handing) assigned(to ast.Expr) ([]types.Object, string) {
	id, ok := ast.Unparen(to).(*ast.Ident)
	if ok && id.Name == "_" {
		return nil, ""
	}
	if ok {
		v, isVar := cmp.Or(h.info.Defs[id], h.info.Uses[id]).(*types.Var)
		if isVar && h.results[v] {
			return nil, "returns it"
		}
		if isVar && v.Parent() != v.Pkg().Scope() {
			return []types.Object{v}, ""
		}
	}
	return nil, "keeps it in " + types.ExprString(to)
}

// clauses are the variables that the clauses of the type switch around the top of stack declare.
func (h *handing) clauses(stack []ast.Node) []types.Object {
	var out []types.Object
	for _, n := range slices.Backward(stack) {
		s, ok := n.(*ast.TypeSwitchStmt)
		if !ok {
			continue
		}
		for _, clause := range s.Body.List {
			if v := h.info.Implicits[clause]; v != nil {
				out = append(out, v)
			}
		}
		break
	}
	return out
}

// givenTo is empty where the function that a call names takes the argument arg as a parameter of
// which of says nothing. Otherwise it is the function's name and why, joined by "which", or what
// the call names where that is no function whose code can be read.
func givenTo(info *types.Info, call *ast.CallExpr, arg int, of func(fn *types.Func, param int) string) string {
	fn, ok := info.Uses[calleeIdent(call.Fun)].(*types.Func)
	if !ok {
		return types.ExprString(call.Fun) + ", which is no function that the source names"
	}
	if ofInterface(fn) {
		return fn.FullName() + ", which is a method of an interface"
	}
	params := fn.Signature().Params().Len()
	if sig, ok := info.TypeOf(call.Fun).Underlying().(*types.Signature); !ok || sig.Params().Len() != params {
		return fn.FullName() + ", which is called by the name of its type"
	}
	if why := of(fn, min(arg, params-1)); why != "" {
		return fn.FullName() + ", which " + why
	}
	return ""
}
