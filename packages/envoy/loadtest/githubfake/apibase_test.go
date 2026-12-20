package githubfake_test

import (
	"go/ast"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// apiBaseSetting is the setting the server reads GitHub's API base from, which names the fake in
// a load stack.
const apiBaseSetting = "DISPATCH_GITHUB_API_BASE"

// gitHubOrigin is GitHub's own API origin, where a client of the server sends when no API base is
// given.
const gitHubOrigin = "https://api.github.com"

// apiBaseFlow is where the server's code carries its GitHub API base: from each read of
// apiBaseSetting (a call whose one argument is the setting's name, as env.get and os.Getenv take
// it), through each local, parameter, struct field and function result that holds the base or
// text made of it, to each request whose URL is made of it. Its clients, the packages that build
// such a request, are the server's GitHub clients: the reading of the server's requests
// (derivation) reads every request they build as one to GitHub.
//
// A function's result holds the base where it returns the base, and holds a parameter's value
// where it returns text made of that parameter, so a call holds the base only where the argument
// it gives that parameter does (redact.URL of the base, and of no other URL); each result by its
// place, so an error made of the base gives the base to no other result. A call's result is read
// only where the reader can say which function it calls, not of each method of its name. Of the
// functions outside the server's code, the text and URL makers carry what their arguments hold
// (passesText); no other does. A field is held by its struct's type, or, where the reader cannot
// say the type, by its name among the fields of such structs; a call of a method of several
// types of the server's (reader.callees) gives the base to each.
//
// So a flow through a field or a result the reader cannot type is not followed: a package that
// builds requests on the base only through one is no client here.
// TestEachPackageHoldingGitHubsOriginBuildsItsRequestsOnTheAPIBase names each package that holds
// GitHub's origin, as a client holds it for where no base is given, and is no client here.
type apiBaseFlow struct {
	sources []string
	locals  map[*codeFunc]map[string]held
	params  map[*codeFunc]map[int]bool
	fields  map[typeRef]map[string]bool
	results map[*codeFunc][]held
	// clients is each request built on the base by package: "function at file:line".
	clients map[string][]string
	// builders are the outside packages whose request maker a client calls with a URL made of the
	// base: go-github.
	builders map[string]bool
	marks    int
}

// held is what a value holds: the base, and the value of each parameter of the function it is
// read in, by the parameter's index.
type held struct {
	base   bool
	params uint64
}

func (h held) or(other held) held {
	return held{base: h.base || other.base, params: h.params | other.params}
}

// readAPIBase follows the base through the server's code until nothing more holds it.
func readAPIBase(code *serverCode) *apiBaseFlow {
	f := &apiBaseFlow{
		locals: map[*codeFunc]map[string]held{}, params: map[*codeFunc]map[int]bool{},
		fields: map[typeRef]map[string]bool{}, results: map[*codeFunc][]held{},
		clients: map[string][]string{}, builders: map[string]bool{},
	}
	for range 50 {
		before := f.marks
		for _, fn := range code.funcs {
			f.read(code, fn)
		}
		if f.marks == before {
			break
		}
	}
	for _, at := range f.clients {
		slices.Sort(at)
	}
	slices.Sort(f.sources)
	return f
}

// read reads fn's body once: what it gives the base to, what its results hold, and each request
// it builds on the base.
func (f *apiBaseFlow) read(code *serverCode, fn *codeFunc) {
	base := &reader{code: code, fn: fn, file: fn.file, frames: []frame{{owner: fn.decl.Type, params: fn.params}}}
	walkBody(fn, base, func(node ast.Node, r *reader) {
		switch node := node.(type) {
		case *ast.AssignStmt:
			if node.Tok != token.DEFINE && node.Tok != token.ASSIGN {
				return
			}
			for i, lhs := range node.Lhs {
				switch {
				case len(node.Lhs) == len(node.Rhs):
					f.give(r, fn, lhs, f.value(r, fn, node.Rhs[i]))
				case len(node.Rhs) == 1:
					f.give(r, fn, lhs, f.valueAt(r, fn, node.Rhs[0], i))
				}
			}
		case *ast.ValueSpec:
			for i, name := range node.Names {
				switch {
				case len(node.Values) == len(node.Names):
					f.give(r, fn, name, f.value(r, fn, node.Values[i]))
				case len(node.Values) == 1:
					f.give(r, fn, name, f.valueAt(r, fn, node.Values[0], i))
				}
			}
		case *ast.CompositeLit:
			owner := typeIn(r.file, node.Type)
			for _, element := range node.Elts {
				kv, ok := element.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if key, ok := kv.Key.(*ast.Ident); ok && f.value(r, fn, kv.Value).base {
					f.giveField(owner, key.Name)
				}
			}
		case *ast.ReturnStmt:
			if len(r.frames) != 1 {
				return
			}
			if slots := resultCount(fn.decl.Type); len(node.Results) == 1 && slots > 1 {
				for i := range slots {
					f.giveResult(fn, i, f.valueAt(r, fn, node.Results[0], i))
				}
				return
			}
			for i, result := range node.Results {
				f.giveResult(fn, i, f.value(r, fn, result))
			}
		case *ast.CallExpr:
			if isSettingRead(node) {
				if at := code.position(node); !slices.Contains(f.sources, at) {
					f.sources = append(f.sources, at)
				}
			}
			funcs, external := r.callees(node, map[ast.Node]bool{})
			for i, arg := range node.Args {
				if !f.value(r, fn, arg).base {
					continue
				}
				for _, callee := range funcs {
					if index, ok := paramAt(callee, i); ok {
						if f.params[callee] == nil {
							f.params[callee] = map[int]bool{}
						}
						if !f.params[callee][index] {
							f.params[callee][index] = true
							f.marks++
						}
					}
				}
			}
			if arg := requestURLArg(external); arg >= 0 && arg < len(node.Args) && f.value(r, fn, node.Args[arg]).base {
				at := fn.key + " at " + code.position(node)
				if !slices.Contains(f.clients[fn.pkg.rel], at) {
					f.clients[fn.pkg.rel] = append(f.clients[fn.pkg.rel], at)
					f.marks++
				}
				if builder, ok := strings.CutSuffix(external, ".Client.NewRequest"); ok {
					f.builders[builder] = true
				}
			}
		}
	})
}

// paramAt is the index of fn's parameter that a call's argument i is given to: the last where it
// is variadic and i is past it.
func paramAt(fn *codeFunc, i int) (int, bool) {
	n := len(fn.params)
	if i < n {
		return i, true
	}
	if n > 0 {
		if _, variadic := fn.params[n-1].typ.(*ast.Ellipsis); variadic {
			return n - 1, true
		}
	}
	return 0, false
}

// isSettingRead is whether call reads apiBaseSetting: its one argument is the setting's name.
func isSettingRead(call *ast.CallExpr) bool {
	if len(call.Args) != 1 {
		return false
	}
	literal, ok := call.Args[0].(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return false
	}
	name, err := strconv.Unquote(literal.Value)
	return err == nil && name == apiBaseSetting
}

// give holds value in what target names: a local of fn, or a struct's field where value holds the
// base.
func (f *apiBaseFlow) give(r *reader, fn *codeFunc, target ast.Expr, value held) {
	if value == (held{}) {
		return
	}
	switch target := target.(type) {
	case *ast.Ident:
		if target.Name == "_" {
			return
		}
		if f.locals[fn] == nil {
			f.locals[fn] = map[string]held{}
		}
		if merged := f.locals[fn][target.Name].or(value); merged != f.locals[fn][target.Name] {
			f.locals[fn][target.Name] = merged
			f.marks++
		}
	case *ast.SelectorExpr:
		if value.base {
			f.giveField(r.typeOf(target.X, map[ast.Node]bool{}), target.Sel.Name)
		}
	}
}

func (f *apiBaseFlow) giveField(owner typeRef, name string) {
	if f.fields[owner] == nil {
		f.fields[owner] = map[string]bool{}
	}
	if !f.fields[owner][name] {
		f.fields[owner][name] = true
		f.marks++
	}
}

func (f *apiBaseFlow) giveResult(fn *codeFunc, index int, value held) {
	for len(f.results[fn]) <= index {
		f.results[fn] = append(f.results[fn], held{})
	}
	if merged := f.results[fn][index].or(value); merged != f.results[fn][index] {
		f.results[fn][index] = merged
		f.marks++
	}
}

// resultCount is how many results a function of typ returns.
func resultCount(typ *ast.FuncType) int {
	if typ.Results == nil {
		return 0
	}
	n := 0
	for _, field := range typ.Results.List {
		n += max(len(field.Names), 1)
	}
	return n
}

// passesText is whether a function outside the server's code, named by its package's path and
// its name, makes text or a URL of its arguments, so its result holds what they hold: strings',
// net/url's, path's, fmt.Sprintf and cmp.Or.
func passesText(external string) bool {
	pkg, name, _ := strings.Cut(external, ".")
	switch pkg {
	case "strings", "net/url", "path":
		return !strings.Contains(name, ".")
	case "fmt":
		return name == "Sprintf"
	case "cmp":
		return name == "Or"
	}
	return false
}

// textMethods are the methods of a URL or a text value whose result is made of it.
var textMethods = map[string]bool{"String": true, "JoinPath": true, "ResolveReference": true}

// fieldHeld is whether the field name of owner holds the base: a field of a struct whose type the
// reader cannot say is one of all such fields of that name.
func (f *apiBaseFlow) fieldHeld(owner typeRef, name string) bool {
	return f.fields[owner][name]
}

// value is what expr, read in fn, holds (valueAt its first value).
func (f *apiBaseFlow) value(r *reader, fn *codeFunc, expr ast.Expr) held {
	return f.valueAt(r, fn, expr, 0)
}

// valueAt is what value index of expr, read in fn, holds: the base where it is a read of the
// setting, a field that holds it, a parameter a caller gave it, or a local given it; a
// parameter's value where it is the parameter; and what its parts hold where it is a sum, a
// slice, a text method of a value (textMethods), a text maker outside the server's code
// (passesText), or a call of a function of the server whose result at index holds them.
func (f *apiBaseFlow) valueAt(r *reader, fn *codeFunc, expr ast.Expr, index int) held {
	call, isCall := expr.(*ast.CallExpr)
	if index > 0 && !isCall {
		return held{}
	}
	switch expr := expr.(type) {
	case *ast.ParenExpr:
		return f.value(r, fn, expr.X)
	case *ast.StarExpr:
		return f.value(r, fn, expr.X)
	case *ast.UnaryExpr:
		return f.value(r, fn, expr.X)
	case *ast.SliceExpr:
		return f.value(r, fn, expr.X)
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			return f.value(r, fn, expr.X).or(f.value(r, fn, expr.Y))
		}
	case *ast.Ident:
		var value held
		if frame, param, ok := r.paramOf(expr.Name); ok && frame.owner == fn.decl.Type && param < 64 {
			value = held{base: f.params[fn][param], params: 1 << param}
		}
		if r.isLocal(expr.Name) {
			value = value.or(f.locals[fn][expr.Name])
		}
		return value
	case *ast.SelectorExpr:
		if id, ok := expr.X.(*ast.Ident); ok && !r.isLocal(id.Name) {
			if _, imported := r.file.imports[id.Name]; imported {
				return held{}
			}
		}
		return held{base: f.fieldHeld(r.typeOf(expr.X, map[ast.Node]bool{}), expr.Sel.Name)}
	}
	if !isCall {
		return held{}
	}
	if isSettingRead(call) {
		return held{base: index == 0}
	}
	funcs, external := r.callees(call, map[ast.Node]bool{})
	var value held
	if method, ok := call.Fun.(*ast.SelectorExpr); ok && index == 0 && textMethods[method.Sel.Name] {
		value = f.value(r, fn, method.X)
	}
	if index == 0 && passesText(external) {
		for _, arg := range call.Args {
			value = value.or(f.value(r, fn, arg))
		}
	}
	if len(funcs) != 1 {
		return value
	}
	for _, callee := range funcs {
		if index >= len(f.results[callee]) {
			continue
		}
		result := f.results[callee][index]
		value.base = value.base || result.base
		for i, arg := range call.Args {
			if param, ok := paramAt(callee, i); ok && param < 64 && result.params&(1<<param) != 0 {
				value = value.or(f.value(r, fn, arg))
			}
		}
	}
	return value
}

// originHolders is each package of the server whose code holds GitHub's own API origin as a
// string of its own, by where.
func originHolders(code *serverCode) map[string][]string {
	holders := map[string][]string{}
	for _, pkg := range code.pkgs {
		for _, file := range pkg.files {
			ast.Inspect(file.file, func(node ast.Node) bool {
				literal, ok := node.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return true
				}
				if text, err := strconv.Unquote(literal.Value); err == nil && strings.TrimSuffix(text, "/") == gitHubOrigin {
					holders[pkg.rel] = append(holders[pkg.rel], code.position(literal))
				}
				return true
			})
		}
	}
	return holders
}

// The server's GitHub clients, whose requests every other test of the server's code reads, are
// the packages that build a request on the API base the server reads from
// DISPATCH_GITHUB_API_BASE: a package that took the base and built a request of its own is one of
// them by that alone. A package that holds GitHub's own API origin, as a client holds it for the
// base it uses when none is given, builds its requests on the base, or it would send them to
// GitHub past the fake.
func TestEachPackageHoldingGitHubsOriginBuildsItsRequestsOnTheAPIBase(t *testing.T) {
	t.Parallel()
	code := readingOf(t).code
	flow := code.apiBase
	if len(flow.sources) == 0 {
		t.Fatalf("UNKNOWN: the server's code reads no %s that this reading finds", apiBaseSetting)
	}
	for _, rel := range slices.Sorted(maps.Keys(flow.clients)) {
		t.Logf("%s builds requests on %s: %s", rel, apiBaseSetting, strings.Join(flow.clients[rel], ", "))
	}
	holders := originHolders(code)
	if len(holders) == 0 {
		t.Fatalf("UNKNOWN: no package of the server's code holds %s", gitHubOrigin)
	}
	for _, rel := range slices.Sorted(maps.Keys(holders)) {
		if _, ok := flow.clients[rel]; !ok {
			t.Errorf("%s holds GitHub's own API origin %s (%s) and builds no request on %s (read at %s): its requests go to GitHub past a load stack's fake, and no test of the fake reads them",
				rel, gitHubOrigin, strings.Join(holders[rel], ", "), apiBaseSetting, strings.Join(flow.sources, ", "))
		}
	}
}
