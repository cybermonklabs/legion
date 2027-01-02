package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/gosource"
)

const apiModule = "github.com/sjawhar/envoy"

// apiPackage is one package of this module that the server's API is built of, type-checked. A package from
// outside the module is left empty, so an expression of its types has no type and its names stand for nothing.
type apiPackage struct {
	files []*ast.File
	types *types.Package
	info  types.Info
}

type apiValue struct {
	pkg  *apiPackage
	expr ast.Expr
}

// apiDeclaration is one route that the server's source declares, at each address that the server serves it at:
// GET /api/v2/asks/{id}.
type apiDeclaration struct {
	routes   []string
	idKind   string
	compacts bool
	at       string
}

// apiSource is the source of package api and of each package of this module that it imports, at any depth. Each
// name in it has the directory of its package before it, and a method the type that declares it too:
// api/core.Server.GetArtifact. calls holds the functions that each function names, to call them or to pass
// them on. An interface's method names each method that implements it, a field or a variable of a package the
// functions that it is set to, and a route the functions of its declaration.
type apiSource struct {
	fset         *token.FileSet
	packages     map[string]*apiPackage
	values       map[types.Object]apiValue
	returns      map[types.Object]apiValue
	having       map[string][]*types.MethodSet
	calls        map[string]map[string]bool
	declarations []apiDeclaration
	modifiers    map[string]string
	unread       []error
}

var theAPISource = sync.OnceValues(readAPISource)

func readAPISource() (*apiSource, error) {
	src := &apiSource{fset: token.NewFileSet(), packages: map[string]*apiPackage{}, values: map[types.Object]apiValue{}, returns: map[types.Object]apiValue{},
		having: map[string][]*types.MethodSet{}, calls: map[string]map[string]bool{}, modifiers: map[string]string{}}
	if _, err := src.Import(apiModule + "/internal/dispatch/api"); err != nil {
		return nil, err
	}
	packages := make([]*apiPackage, 0, len(src.packages))
	for _, path := range slices.Sorted(maps.Keys(src.packages)) {
		packages = append(packages, src.packages[path])
	}
	for _, pkg := range packages {
		src.readMethodSets(pkg)
		for _, file := range pkg.files {
			src.readFile(pkg, file)
		}
	}
	for _, pkg := range packages {
		for _, obj := range pkg.info.Uses {
			if method, ok := obj.(*types.Func); ok {
				src.readImplementers(method.Origin())
			}
		}
	}
	for _, pkg := range packages {
		src.readQueryModifiers(pkg)
		for _, file := range pkg.files {
			ast.Inspect(file, func(node ast.Node) bool {
				if call, row := src.declares(pkg, node); call != nil {
					if err := src.readDeclaration(pkg, call, row); err != nil {
						src.unread = append(src.unread, err)
					}
				}
				return true
			})
		}
	}
	return src, errors.Join(src.unread...)
}

// Import reads the package at path while the type checker checks a package that imports it.
func (src *apiSource) Import(path string) (*types.Package, error) {
	if !strings.HasPrefix(path, apiModule+"/") {
		outside := types.NewPackage(path, path[strings.LastIndex(path, "/")+1:])
		outside.MarkComplete()
		return outside, nil
	}
	if pkg := src.packages[path]; pkg != nil {
		return pkg.types, nil
	}
	files, err := gosource.ParseDir(src.fset, filepath.Join("..", strings.TrimPrefix(path, apiModule+"/")), gosource.BuildSelected)
	if err == nil && len(files) == 0 {
		err = fmt.Errorf("%s holds no Go that this platform builds", path)
	}
	if err != nil {
		src.unread = append(src.unread, err)
		return nil, err
	}
	pkg := &apiPackage{files: files, types: types.NewPackage(path, files[0].Name.Name), info: types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
	}}
	src.packages[path] = pkg
	// The checker reports each name of a package from outside the module, and reads on.
	config := types.Config{Importer: src, Error: func(error) {}}
	_ = types.NewChecker(&config, src.fset, pkg.types, &pkg.info).Files(files)
	return pkg.types, nil
}

// name is obj's name in calls, and "" for an object that is no function and holds none past the function that
// it is in.
func (src *apiSource) name(obj types.Object) string {
	if obj == nil || obj.Pkg() == nil || src.packages[obj.Pkg().Path()] == nil {
		return ""
	}
	dir := strings.TrimPrefix(strings.TrimPrefix(obj.Pkg().Path(), apiModule+"/"), "internal/dispatch/")
	switch held := obj.(type) {
	case *types.Func:
		obj = held.Origin()
		receiver := obj.Type().(*types.Signature).Recv()
		if receiver == nil {
			return dir + "." + obj.Name()
		}
		if named := namedType(receiver.Type()); named != nil {
			return dir + "." + named.Obj().Name() + "." + obj.Name()
		}
	case *types.Var:
		if held.Parent() == held.Pkg().Scope() {
			return dir + "." + obj.Name()
		}
		if !held.IsField() {
			return ""
		}
		obj = held.Origin()
	default:
		return ""
	}
	return fmt.Sprintf("%s.%s of %s", dir, obj.Name(), src.fset.Position(obj.Pos()))
}

func namedType(t types.Type) *types.Named {
	if pointer, ok := types.Unalias(t).(*types.Pointer); ok {
		t = pointer.Elem()
	}
	named, _ := types.Unalias(t).(*types.Named)
	return named
}

func (pkg *apiPackage) object(expr ast.Expr) types.Object {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return pkg.info.Uses[expr]
	case *ast.SelectorExpr:
		return pkg.info.Uses[expr.Sel]
	}
	return nil
}

func (pkg *apiPackage) text(expr ast.Expr) (string, bool) {
	value := pkg.info.Types[expr].Value
	if value == nil || value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(value), true
}

// readCalls adds each function, field and variable that node names to the calls of caller. It leaves out a
// route that is declared inside node, which calls what its declaration names as the route, not as caller, and the
// field that a key of a literal sets, which holds other functions in other literals.
func (src *apiSource) readCalls(caller string, pkg *apiPackage, node ast.Node) {
	if src.calls[caller] == nil {
		src.calls[caller] = map[string]bool{}
	}
	var read func(ast.Node) bool
	read = func(node ast.Node) bool {
		if call, _ := src.declares(pkg, node); call != nil {
			return false
		}
		switch node := node.(type) {
		case *ast.KeyValueExpr:
			if field, ok := pkg.object(node.Key).(*types.Var); ok && field.IsField() {
				ast.Inspect(node.Value, read)
				return false
			}
		case *ast.Ident:
			if name := src.name(pkg.info.Uses[node]); name != "" {
				src.calls[caller][name] = true
			}
		}
		return true
	}
	ast.Inspect(node, read)
}

func (src *apiSource) readFile(pkg *apiPackage, file *ast.File) {
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			fn := pkg.info.Defs[decl.Name]
			if fn == nil || decl.Body == nil {
				continue
			}
			src.readCalls(src.name(fn), pkg, decl.Body)
			for _, stmt := range decl.Body.List {
				if ret, ok := stmt.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
					src.returns[fn] = apiValue{pkg, ret.Results[0]}
				}
			}
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				values, ok := spec.(*ast.ValueSpec)
				if !ok || decl.Tok != token.VAR || len(values.Values) == 0 {
					continue
				}
				for i, id := range values.Names {
					variable, value := pkg.info.Defs[id], values.Values[min(i, len(values.Values)-1)]
					if name := src.name(variable); name != "" {
						src.values[variable] = apiValue{pkg, value}
						src.readCalls(name, pkg, value)
					}
				}
			}
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if call, _ := src.declares(pkg, node); call != nil {
			return false
		}
		switch node := node.(type) {
		case *ast.KeyValueExpr:
			src.readHeld(pkg, node.Key, node.Value)
		case *ast.AssignStmt:
			for i, held := range node.Lhs {
				src.readHeld(pkg, held, node.Rhs[min(i, len(node.Rhs)-1)])
			}
		}
		return true
	})
}

func (src *apiSource) readHeld(pkg *apiPackage, holder, value ast.Expr) {
	if name := src.name(pkg.object(holder)); name != "" && pkg.holdsFunction(value) {
		src.readCalls(name, pkg, value)
	}
}

// holdsFunction is whether expr is a function, a list or a map of functions, or a function that a package from
// outside the module has converted or wrapped.
func (pkg *apiPackage) holdsFunction(expr ast.Expr) bool {
	expr = ast.Unparen(expr)
	t := pkg.info.Types[expr].Type
	known := t != nil && t != types.Typ[types.Invalid]
	switch expr := expr.(type) {
	case *ast.KeyValueExpr:
		return pkg.holdsFunction(expr.Value)
	case *ast.CompositeLit:
		if known {
			if _, isStruct := t.Underlying().(*types.Struct); isStruct {
				return false
			}
		}
		return slices.ContainsFunc(expr.Elts, pkg.holdsFunction)
	case *ast.CallExpr:
		if !known {
			return slices.ContainsFunc(expr.Args, pkg.holdsFunction)
		}
	}
	if !known {
		return false
	}
	_, isFunction := t.Underlying().(*types.Signature)
	return isFunction
}

func (src *apiSource) readMethodSets(pkg *apiPackage) {
	for _, obj := range pkg.info.Defs {
		declared, ok := obj.(*types.TypeName)
		if !ok || declared.IsAlias() || types.IsInterface(declared.Type()) {
			continue
		}
		if _, named := declared.Type().(*types.Named); !named {
			continue
		}
		methods := types.NewMethodSet(types.NewPointer(declared.Type()))
		for method := range methods.Methods() {
			name := method.Obj().Name()
			src.having[name] = append(src.having[name], methods)
		}
	}
}

// readImplementers adds to the calls of method, where it is an interface's, the same method of each type that
// has every method of the interface.
func (src *apiSource) readImplementers(method *types.Func) {
	name := src.name(method)
	receiver := method.Type().(*types.Signature).Recv()
	if name == "" || receiver == nil || src.calls[name] != nil {
		return
	}
	iface, ok := receiver.Type().Underlying().(*types.Interface)
	if !ok {
		return
	}
	src.calls[name] = map[string]bool{}
	for _, methods := range src.having[method.Name()] {
		implements := true
		for wanted := range iface.Methods() {
			held := methods.Lookup(wanted.Pkg(), wanted.Name())
			implements = implements && held != nil && sameSignature(held.Obj(), wanted)
		}
		if !implements {
			continue
		}
		if held, ok := methods.Lookup(method.Pkg(), method.Name()).Obj().(*types.Func); ok {
			src.calls[name][src.name(held)] = true
			src.readImplementers(held.Origin())
		}
	}
}

// sameSignature takes every type from outside the module as one type, since none is read. A method of a generic
// type is compared by the number of what it takes and answers: its type parameters are those of no other type.
func sameSignature(a, b types.Object) bool {
	left, right := a.Type().(*types.Signature), b.Type().(*types.Signature)
	if ofGeneric(left) || ofGeneric(right) {
		return left.Params().Len() == right.Params().Len() && left.Results().Len() == right.Results().Len()
	}
	return types.Identical(left, right)
}

func ofGeneric(method *types.Signature) bool {
	named := namedType(method.Recv().Type())
	return named != nil && named.TypeParams().Len() > 0
}

func (src *apiSource) readQueryModifiers(pkg *apiPackage) {
	for _, obj := range pkg.info.Defs {
		switch obj := obj.(type) {
		case *types.Const:
			if obj.Name() == "AsOfParameter" && obj.Val().Kind() == constant.String {
				src.modifiers[constant.StringVal(obj.Val())] = "reads at a past time (AsOfParameter)"
			}
		case *types.TypeName:
			structure, ok := obj.Type().Underlying().(*types.Struct)
			if !ok {
				continue
			}
			for i := range structure.NumFields() {
				key, _, _ := strings.Cut(reflect.StructTag(structure.Tag(i)).Get("query"), ",")
				held := namedType(structure.Field(i).Type())
				switch {
				case key == "":
				case obj.Name() == "PageQuery":
					src.modifiers[key] = "pages a list (PageQuery)"
				case held != nil && held.Obj().Name() == "QuerySort":
					src.modifiers[key] = "orders a list (QuerySort)"
				}
			}
		}
	}
}

// declares is node as the call that declares a route, and whether it declares a row, which has an address in
// each version of the API.
func (src *apiSource) declares(pkg *apiPackage, node ast.Node) (declaration *ast.CallExpr, row bool) {
	call, ok := node.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil, false
	}
	switch src.name(pkg.object(call.Fun)) {
	case "api/core.DeclareRoute":
		return call, false
	case "api/core.DeclareRow":
		return call, true
	}
	return nil, false
}

// readDeclaration reads the route that call declares. A part of the declaration that it cannot read is an
// error, never an empty part.
func (src *apiSource) readDeclaration(pkg *apiPackage, call *ast.CallExpr, row bool) error {
	decl := apiDeclaration{at: src.fset.Position(call.Pos()).String()}
	var literal *ast.CompositeLit
	ast.Inspect(call.Args[0], func(node ast.Node) bool {
		if lit, ok := node.(*ast.CompositeLit); ok && literal == nil {
			if named := namedType(pkg.info.Types[lit].Type); named != nil && (named.Obj().Name() == "RouteRow" || named.Obj().Name() == "RouteDecl") {
				literal = lit
			}
		}
		return literal == nil
	})
	if literal == nil {
		return fmt.Errorf("%s: the route is declared by no literal of its row", decl.at)
	}
	fields := pkg.fields(literal)
	method, pattern := pkg.method(fields["Method"]), ""
	var unread []error
	if text, ok := pkg.text(fields["Pattern"]); ok {
		pattern = text
	} else {
		unread = append(unread, errors.New("its pattern is written as this reading does not read"))
	}
	if method == "" {
		unread = append(unread, errors.New("its method is written as this reading does not read"))
	}
	if fields["Handler"] == nil && fields["Recovery"] == nil && fields["Cases"] == nil {
		unread = append(unread, errors.New("it names no handler"))
	}
	if !row {
		decl.routes = []string{method + " " + pattern}
	} else {
		var err error
		decl.routes, err = src.addresses(pkg, fields, method, pattern)
		unread = append(unread, err)
	}
	if id := cmp.Or(fields["ID"], fields["IDs"]); id != nil {
		var err error
		decl.idKind, err = src.idKind(apiValue{pkg, id})
		unread = append(unread, err)
	}
	if fields["Read"] != nil {
		decl.compacts = src.notesCompaction(apiValue{pkg, fields["Read"]})
	}
	if err := errors.Join(unread...); err != nil {
		return fmt.Errorf("%s: the route %s %s: %w", decl.at, method, pattern, err)
	}
	for _, route := range decl.routes {
		src.readCalls(route, pkg, call.Args[0])
	}
	src.declarations = append(src.declarations, decl)
	return nil
}

func (pkg *apiPackage) fields(literal *ast.CompositeLit) map[string]ast.Expr {
	fields := map[string]ast.Expr{}
	for _, elt := range literal.Elts {
		if pair, ok := elt.(*ast.KeyValueExpr); ok {
			if key, ok := pair.Key.(*ast.Ident); ok {
				fields[key.Name] = pair.Value
			}
		}
	}
	return fields
}

func (pkg *apiPackage) method(expr ast.Expr) string {
	if sel, ok := expr.(*ast.SelectorExpr); ok && isIdent(sel.X, "http") {
		return strings.ToUpper(strings.TrimPrefix(sel.Sel.Name, "Method"))
	}
	method, _ := pkg.text(expr)
	return method
}

// addresses are the routes of a row: under /api/v1 and /api/v2, unless its versions say otherwise, and under
// /api/internal where they or an address of its own there say so.
func (src *apiSource) addresses(pkg *apiPackage, fields map[string]ast.Expr, method, pattern string) ([]string, error) {
	v1, v2, internal := true, true, false
	if fields["Versions"] != nil {
		stated := pkg.info.Types[fields["Versions"]].Value
		is := func(name string) bool {
			routing := src.packages[apiModule+"/internal/dispatch/platform/routing"]
			if routing == nil || stated == nil {
				return false
			}
			version, ok := routing.types.Scope().Lookup(name).(*types.Const)
			return ok && constant.Compare(stated, token.EQL, version.Val())
		}
		switch {
		case is("OnlyV2"):
			v1 = false
		case is("OnlyInternal"):
			v1, v2, internal = false, false, true
		default:
			return nil, errors.New("its versions are neither routing.OnlyV2 nor routing.OnlyInternal")
		}
	}
	internalMethod, internalPattern := method, pattern
	if fields["Internal"] != nil {
		address, ok := fields["Internal"].(*ast.CompositeLit)
		if !ok {
			return nil, errors.New("its internal address is no literal")
		}
		internal = true
		own := pkg.fields(address)
		if own["Method"] != nil {
			internalMethod = pkg.method(own["Method"])
		}
		if own["Pattern"] != nil {
			internalPattern, _ = pkg.text(own["Pattern"])
		}
		if internalMethod == "" || internalPattern == "" {
			return nil, errors.New("its internal address is written as this reading does not read")
		}
	}
	var routes []string
	if v1 {
		routes = append(routes, method+" /api/v1"+pattern)
	}
	if v2 {
		routes = append(routes, method+" /api/v2"+pattern)
	}
	if internal {
		routes = append(routes, internalMethod+" /api/internal"+internalPattern)
	}
	return routes, nil
}

// notesCompaction is whether value, a route's read class, holds core.DocsCompactionNote.
func (src *apiSource) notesCompaction(value apiValue) bool {
	noted := false
	ast.Inspect(value.expr, func(node ast.Node) bool {
		if id, ok := node.(*ast.Ident); ok {
			obj := value.pkg.info.Uses[id]
			if _, isConst := obj.(*types.Const); isConst && obj.Name() == "DocsCompactionNote" {
				noted = true
			} else if held, ok := src.values[obj]; ok {
				noted = noted || src.notesCompaction(held)
			}
		}
		return !noted
	})
	return noted
}

// idKind is the kind of row that a route's {id} names, and "" where the route gives a reason that it
// names none.
func (src *apiSource) idKind(value apiValue) (string, error) {
	switch expr := ast.Unparen(value.expr).(type) {
	case *ast.UnaryExpr:
		return src.idKind(apiValue{value.pkg, expr.X})
	case *ast.CompositeLit:
		fields := value.pkg.fields(expr)
		if kind, ok := value.pkg.text(fields["Kind"]); ok {
			return kind, nil
		}
		if fields["Kind"] == nil && fields["Reason"] != nil {
			return "", nil
		}
	case *ast.Ident, *ast.SelectorExpr:
		if held, ok := src.values[value.pkg.object(expr)]; ok {
			return src.idKind(held)
		}
	case *ast.CallExpr:
		if returned, ok := src.returns[value.pkg.object(expr.Fun)]; ok {
			return src.idKind(returned)
		}
	}
	return "", errors.New("its id states neither a kind nor a reason that this reading finds")
}

func isIdent(expr ast.Expr, name string) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Name == name
}

func serverAPISource(t *testing.T) *apiSource {
	t.Helper()
	src, err := theAPISource()
	if err != nil {
		t.Fatalf("UNKNOWN: the reading of the server's source is not whole: %v", err)
	}
	return src
}

func serverQueryModifiers(t *testing.T) map[string]string {
	t.Helper()
	src := serverAPISource(t)
	if len(src.modifiers) < 4 {
		t.Fatalf("UNKNOWN: read %v as the server's page, order and cut keys, fewer than its limit, offset, sort and as_of", src.modifiers)
	}
	return src.modifiers
}

func serverDeclarations(t *testing.T) map[string]apiDeclaration {
	t.Helper()
	src := serverAPISource(t)
	out := map[string]apiDeclaration{}
	for _, decl := range src.declarations {
		for _, name := range decl.routes {
			if _, twice := out[name]; twice {
				t.Fatalf("UNKNOWN: %s is declared twice in the server's source (%s): the reading is wrong", name, decl.at)
			}
			out[name] = decl
		}
	}
	tabled := map[string]bool{}
	var buf bytes.Buffer
	if err := app.WriteRouteIndex(&buf, 1); err != nil {
		t.Fatal(err)
	}
	var v1 struct {
		Routes []struct{ Method, Path string } `json:"routes"`
	}
	if err := json.Unmarshal(buf.Bytes(), &v1); err != nil {
		t.Fatal(err)
	}
	for _, route := range v1.Routes {
		tabled[route.Method+" "+route.Path] = true
	}
	buf.Reset()
	if err := app.WriteRouteIndex(&buf, 2); err != nil {
		t.Fatal(err)
	}
	var v2 struct {
		Items []struct{ Method, Path string } `json:"items"`
	}
	if err := json.Unmarshal(buf.Bytes(), &v2); err != nil {
		t.Fatal(err)
	}
	for _, route := range v2.Items {
		tabled[route.Method+" "+route.Path] = true
	}
	if len(tabled) < 400 {
		t.Fatalf("UNKNOWN: the server's route indexes list %d routes", len(tabled))
	}
	for name := range tabled {
		if _, read := out[name]; !read {
			t.Fatalf("UNKNOWN: the server serves %s, and the reading of the server's source finds no declaration of it", name)
		}
	}
	return out
}

// movedTo is whether the server no longer declares route, and the replay sends it as a route that takes holds for.
// A table keeps the row of such a route for the lines of a recorded day.
func movedTo(declarations map[string]apiDeclaration, route string, takes func(string) bool) bool {
	if _, declared := declarations[route]; declared {
		return false
	}
	return slices.ContainsFunc(mixAddresses[route], func(successor mixSuccessor) bool { return takes(successor.To) })
}

// reachedFrom is caller and each name that the calls lead to from it. It goes no further from a name that ends holds for.
func (src *apiSource) reachedFrom(caller string, ends func(string) bool) map[string]bool {
	reached, pending := map[string]bool{caller: true}, []string{caller}
	for len(pending) > 0 {
		next := pending[0]
		pending = pending[1:]
		if ends(next) {
			continue
		}
		for callee := range src.calls[next] {
			if !reached[callee] {
				reached[callee] = true
				pending = append(pending, callee)
			}
		}
	}
	return reached
}

// TestTheReadingFollowsAnAskRouteIntoTheServer: the handlers of the asks are in a package of their
// own, which calls the server through interfaces, from its handlers and from its use cases. A call
// that the reading loses is no error of it, and a test of which routes reach the broker or the file
// store would then pass for a route it never followed.
func TestTheReadingFollowsAnAskRouteIntoTheServer(t *testing.T) {
	t.Parallel()
	declarations, src := serverDeclarations(t), serverAPISource(t)
	for _, c := range []struct{ route, handler, reaches string }{
		{"GET /api/v1/asks/open", "asks/routes.Routes.ListOpen", "api/core.Server.ReadDisplayTrees"},
		{"POST /api/v1/asks/{id}/answer", "asks/routes.Routes.Answer", "api/core/conversationkit.askServer.HoldAsk"},
		{"PUT /api/v2/asks/{id}/state", "asks/routes.Routes.PutStateV2", "api/core/conversationkit.askServer.HoldAsk"},
		{"POST /api/v2/asks/{id}/rewrites", "asks/routes.Routes.Rewrite", "api/asks.Server.runAskRewrite"},
		{"POST /api/v1/issues/{key}/asks", "api/asks.Server.openIssueAsk", "api/core/conversationkit.askServer.HoldOwner"},
	} {
		reached := src.reachedFrom(c.route, func(string) bool { return false })
		for _, want := range []string{c.handler, c.reaches} {
			if !reached[want] {
				t.Errorf("%s (%s) reads as calling %v, and never %s", c.route, declarations[c.route].at, slices.Sorted(maps.Keys(reached)), want)
			}
		}
	}
}

type goPackage struct {
	fset   *token.FileSet
	files  []*ast.File
	consts map[string]string
}

func readGoPackage(t *testing.T, dir string) goPackage {
	t.Helper()
	pkg := goPackage{fset: token.NewFileSet(), consts: map[string]string{}}
	files, err := gosource.ParseDir(pkg.fset, dir, gosource.AllNonTest)
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go in %s: %v", dir, err)
	}
	pkg.files = files
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							pkg.consts[name.Name], _ = strconv.Unquote(lit.Value)
						}
					}
				}
			}
		}
	}
	return pkg
}

var timeUnits = map[string]time.Duration{"Nanosecond": time.Nanosecond, "Microsecond": time.Microsecond, "Millisecond": time.Millisecond,
	"Second": time.Second, "Minute": time.Minute, "Hour": time.Hour}

func serverDuration(ref string) (time.Duration, error) {
	cut := strings.LastIndex(ref, ".")
	if cut < 0 {
		return 0, fmt.Errorf("%q names no package and constant", ref)
	}
	dir, name := filepath.Join("..", ref[:cut]), ref[cut+1:]
	files, err := gosource.ParseDir(token.NewFileSet(), dir, gosource.AllNonTest)
	if err != nil {
		return 0, err
	}
	consts := map[string]ast.Expr{}
	for _, file := range files {
		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.CONST {
				for _, spec := range gen.Specs {
					for i, id := range spec.(*ast.ValueSpec).Names {
						if values := spec.(*ast.ValueSpec).Values; i < len(values) {
							consts[id.Name] = values[i]
						}
					}
				}
			}
		}
	}
	var eval func(expr ast.Expr, seen []string) (constant.Value, error)
	eval = func(expr ast.Expr, seen []string) (constant.Value, error) {
		switch e := expr.(type) {
		case *ast.BasicLit:
			return constant.MakeFromLiteral(e.Value, e.Kind, 0), nil
		case *ast.ParenExpr:
			return eval(e.X, seen)
		case *ast.Ident:
			value, ok := consts[e.Name]
			if !ok || slices.Contains(seen, e.Name) {
				return nil, fmt.Errorf("%s declares no constant %s with a value", dir, e.Name)
			}
			return eval(value, append(seen, e.Name))
		case *ast.SelectorExpr:
			if pkg, ok := e.X.(*ast.Ident); ok && pkg.Name == "time" {
				if unit, ok := timeUnits[e.Sel.Name]; ok {
					return constant.MakeInt64(int64(unit)), nil
				}
			}
		case *ast.CallExpr:
			if sel, ok := e.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Duration" && len(e.Args) == 1 {
				return eval(e.Args[0], seen)
			}
		case *ast.UnaryExpr:
			x, err := eval(e.X, seen)
			if err != nil {
				return nil, err
			}
			return constant.UnaryOp(e.Op, x, 0), nil
		case *ast.BinaryExpr:
			x, err := eval(e.X, seen)
			if err != nil {
				return nil, err
			}
			y, err := eval(e.Y, seen)
			if err != nil {
				return nil, err
			}
			return constant.BinaryOp(x, e.Op, y), nil
		}
		return nil, fmt.Errorf("%s: %s is written as %T, which this reading does not evaluate", ref, name, expr)
	}
	value, err := eval(&ast.Ident{Name: name}, nil)
	if err != nil {
		return 0, err
	}
	nanos, exact := constant.Int64Val(constant.ToInt(value))
	if !exact {
		return 0, fmt.Errorf("%s is %s, no whole number of nanoseconds", ref, value)
	}
	return time.Duration(nanos), nil
}
