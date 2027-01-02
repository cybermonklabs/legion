package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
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

// apiPackage is one package that the server's routes, their queries and their handlers are written in,
// by the name its own files give it. server is its type of the server, whose methods the handlers are,
// and empty for a package that has none.
type apiPackage struct{ name, dir, server string }

var (
	apiPackages = []apiPackage{
		{name: "api", dir: "../internal/dispatch/api", server: "server"},
		{name: "core", dir: "../internal/dispatch/api/core", server: "Server"},
		{name: "github", dir: "../internal/dispatch/api/github", server: "Server"},
		{name: "routes", dir: "../internal/dispatch/asks/routes", server: "Routes"},
		{name: "asking", dir: "../internal/dispatch/usecases/asking", server: "Asks"},
		{name: "routing", dir: "../internal/dispatch/platform/routing"},
	}
	// apiServers are the types whose methods the reading follows: the server of each package, and the
	// types through which the packages of the asks call it.
	apiServers = append(slices.Clone(apiPackages),
		apiPackage{name: "api", server: "askKit"},
		apiPackage{name: "core", server: "AskKit"},
		apiPackage{name: "core", server: "askServer"},
		apiPackage{name: "routes", server: "Written"},
	)
)

// apiFile is one file of a package of apiPackages. imports gives the package of apiPackages that a
// name stands for in it, so that a name another package or a variable has there is never read as one.
type apiFile struct {
	apiPackage
	syntax  *ast.File
	imports map[string]string
}

type apiValue struct {
	file     *apiFile
	expr     ast.Expr
	constant bool
}

type apiFunction struct {
	file *apiFile
	decl *ast.FuncDecl
}

// apiScope is what a stretch of the source can name: its file, and its variables of a server's type,
// each with the package of that type.
type apiScope struct {
	file    *apiFile
	servers map[string]apiPackage
}

type apiDeclaration struct {
	method   string
	patterns []string
	handler  string
	idKind   string
	compacts bool
	at       string
}

// apiSource is the source of apiPackages, read as one. Each name in it has its package before it, and
// a method or a field of a server that server's type too: core.AsOfParameter, core.Server.GetArtifact.
// calls holds what each function calls, and what each field that holds a function is set to. holds gives
// the server that a field of another holds, and embeds the servers whose methods another has as its own.
type apiSource struct {
	fset         *token.FileSet
	files        []*apiFile
	values       map[string]apiValue
	types        map[string]ast.Expr
	funcs        map[string]apiFunction
	fields       map[string]bool
	holds        map[string]apiPackage
	embeds       map[apiPackage][]apiPackage
	declarations []apiDeclaration
	calls        map[string]map[string]bool
	modifiers    map[string]string
}

var theAPISource = sync.OnceValues(readAPISource)

func readAPISource() (*apiSource, error) {
	src := &apiSource{fset: token.NewFileSet(), values: map[string]apiValue{}, types: map[string]ast.Expr{}, funcs: map[string]apiFunction{},
		fields: map[string]bool{}, holds: map[string]apiPackage{}, embeds: map[apiPackage][]apiPackage{}, calls: map[string]map[string]bool{}, modifiers: map[string]string{}}
	for _, pkg := range apiPackages {
		files, err := gosource.ParseDir(src.fset, pkg.dir, gosource.AllNonTest)
		if err != nil {
			return nil, err
		}
		for _, syntax := range files {
			file, err := newAPIFile(pkg, syntax)
			if err != nil {
				return nil, err
			}
			src.files = append(src.files, file)
			src.declare(file)
		}
	}
	for _, server := range apiServers {
		src.readFields(server, server.server)
	}
	for _, file := range src.files {
		src.readHeld(file)
	}
	var unread []error
	for _, name := range slices.Sorted(maps.Keys(src.funcs)) {
		unread = append(unread, src.readCalls(name))
	}
	if asOf, ok := src.str(src.values["core.AsOfParameter"]); ok {
		src.modifiers[asOf] = "reads at a past time (AsOfParameter)"
	}
	for _, file := range src.files {
		ast.Inspect(file.syntax, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok && len(call.Args) == 1 {
				unread = append(unread, src.readDeclaration(file, call))
			}
			return true
		})
	}
	return src, errors.Join(unread...)
}

func newAPIFile(pkg apiPackage, syntax *ast.File) (*apiFile, error) {
	file := &apiFile{apiPackage: pkg, syntax: syntax, imports: map[string]string{}}
	for _, spec := range syntax.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, err
		}
		for _, imported := range apiPackages {
			if !strings.HasSuffix(path, strings.TrimPrefix(imported.dir, "..")) {
				continue
			}
			name := imported.name
			if spec.Name != nil {
				name = spec.Name.Name
			}
			file.imports[name] = imported.name
		}
	}
	return file, nil
}

func (src *apiSource) declare(file *apiFile) {
	for _, decl := range file.syntax.Decls {
		switch decl := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.ValueSpec:
					for i, name := range spec.Names {
						value := apiValue{file: file, constant: decl.Tok == token.CONST}
						if i < len(spec.Values) {
							value.expr = spec.Values[i]
						}
						src.values[file.name+"."+name.Name] = value
					}
				case *ast.TypeSpec:
					src.types[file.name+"."+spec.Name.Name] = spec.Type
					src.readQueryModifiers(file, spec)
				}
			}
		case *ast.FuncDecl:
			name := file.name + "." + decl.Name.Name
			if decl.Recv != nil {
				server, ok := src.serverType(file, decl.Recv.List[0].Type)
				if !ok {
					continue
				}
				name = server.member(decl.Name.Name)
			}
			src.funcs[name] = apiFunction{file: file, decl: decl}
		}
	}
}

func (pkg apiPackage) member(name string) string { return pkg.name + "." + pkg.server + "." + name }

func (src *apiSource) readFields(server apiPackage, typeName string) {
	structure, ok := src.types[server.name+"."+typeName].(*ast.StructType)
	if !ok {
		return
	}
	for _, field := range structure.Fields.List {
		for _, name := range field.Names {
			src.fields[server.member(name.Name)] = true
		}
		if embedded, ok := field.Type.(*ast.Ident); ok && len(field.Names) == 0 {
			src.readFields(server, embedded.Name)
		}
	}
}

// readHeld reads which server each field of a server holds: from the field's type, or from the
// literal that fills it where that type is an interface.
func (src *apiSource) readHeld(file *apiFile) {
	ast.Inspect(file.syntax, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.TypeSpec:
			holder, ok := src.serverType(file, node.Name)
			structure, isStruct := node.Type.(*ast.StructType)
			if !ok || !isStruct {
				break
			}
			for _, field := range structure.Fields.List {
				held, ok := src.serverType(file, field.Type)
				if !ok {
					continue
				}
				for _, name := range field.Names {
					src.holds[holder.member(name.Name)] = held
				}
				if len(field.Names) == 0 {
					src.holds[holder.member(held.server)] = held
					src.embeds[holder] = append(src.embeds[holder], held)
				}
			}
		case *ast.CompositeLit:
			holder, ok := src.serverType(file, node.Type)
			if !ok {
				break
			}
			for _, elt := range node.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				field, named := kv.Key.(*ast.Ident)
				if held, ok := src.server(apiScope{file: file}, kv.Value); ok && named {
					src.holds[holder.member(field.Name)] = held
				}
			}
		}
		return true
	})
}

// promoted is server, then the servers it embeds, in the order in which Go looks a member up.
func (src *apiSource) promoted(server apiPackage) []apiPackage {
	servers := []apiPackage{server}
	for i := 0; i < len(servers); i++ {
		servers = append(servers, src.embeds[servers[i]]...)
	}
	return servers
}

func (src *apiSource) readQueryModifiers(file *apiFile, spec *ast.TypeSpec) {
	structure, ok := spec.Type.(*ast.StructType)
	if !ok {
		return
	}
	for _, field := range structure.Fields.List {
		if field.Tag == nil {
			continue
		}
		tag, err := strconv.Unquote(field.Tag.Value)
		if err != nil {
			continue
		}
		key, _, _ := strings.Cut(reflect.StructTag(tag).Get("query"), ",")
		switch {
		case key == "":
		case src.name(file, spec.Name) == "routing.PageQuery":
			src.modifiers[key] = "pages a list (PageQuery)"
		case src.name(file, field.Type) == "core.QuerySort", src.name(file, field.Type) == "routing.QuerySort":
			src.modifiers[key] = "orders a list (QuerySort)"
		}
	}
}

// name is the name in the source of the identifier that expr is, and "" where it is one of no package
// of apiPackages.
func (src *apiSource) name(file *apiFile, expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.Ident:
		return file.name + "." + expr.Name
	case *ast.SelectorExpr:
		if x, ok := expr.X.(*ast.Ident); ok && file.imports[x.Name] != "" {
			return file.imports[x.Name] + "." + expr.Sel.Name
		}
	}
	return ""
}

func (src *apiSource) serverType(file *apiFile, expr ast.Expr) (apiPackage, bool) {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	name := src.name(file, expr)
	for _, server := range apiServers {
		if name == server.name+"."+server.server {
			return server, true
		}
	}
	return apiPackage{}, false
}

// server is the server that expr is: a variable of one, one built in place, the type of one before a
// method's name, one that a field of another holds, or one that a function of the source returns.
func (src *apiSource) server(scope apiScope, expr ast.Expr) (apiPackage, bool) {
	switch expr := expr.(type) {
	case *ast.ParenExpr:
		return src.server(scope, expr.X)
	case *ast.UnaryExpr:
		return src.server(scope, expr.X)
	case *ast.StarExpr:
		return src.serverType(scope.file, expr)
	case *ast.CompositeLit:
		return src.serverType(scope.file, expr.Type)
	case *ast.Ident:
		server, ok := scope.servers[expr.Name]
		return server, ok
	case *ast.SelectorExpr:
		if holder, ok := src.server(scope, expr.X); ok {
			for _, server := range src.promoted(holder) {
				if held, ok := src.holds[server.member(expr.Sel.Name)]; ok {
					return held, true
				}
			}
		}
	case *ast.CallExpr:
		if name, err := src.function(scope, expr.Fun); err == nil {
			if made := src.funcs[name]; made.decl != nil && made.decl.Type.Results != nil {
				return src.serverType(made.file, made.decl.Type.Results.List[0].Type)
			}
		}
	}
	return apiPackage{}, false
}

// function is the name of the function that expr is, and "" where it is none of the source's: a
// variable, a type, or one of another package. A member no server has, or a name its package does not
// declare, is an error.
func (src *apiSource) function(scope apiScope, expr ast.Expr) (string, error) {
	switch expr := expr.(type) {
	case *ast.ParenExpr:
		return src.function(scope, expr.X)
	case *ast.IndexExpr:
		return src.function(scope, expr.X)
	case *ast.IndexListExpr:
		return src.function(scope, expr.X)
	case *ast.Ident:
		if name := src.name(scope.file, expr); src.funcs[name].decl != nil {
			return name, nil
		}
	case *ast.SelectorExpr:
		if server, ok := src.server(scope, expr.X); ok {
			for _, holder := range src.promoted(server) {
				if name := holder.member(expr.Sel.Name); src.funcs[name].decl != nil || src.fields[name] {
					return name, nil
				}
			}
			return "", fmt.Errorf("%s: %s.%s has no method or field %s", src.fset.Position(expr.Pos()), server.name, server.server, expr.Sel.Name)
		}
		name := src.name(scope.file, expr)
		if name == "" {
			return "", nil
		}
		if src.funcs[name].decl != nil {
			return name, nil
		}
		_, value := src.values[name]
		if _, typed := src.types[name]; !value && !typed {
			return "", fmt.Errorf("%s: no file declares %s", src.fset.Position(expr.Pos()), name)
		}
	}
	return "", nil
}

func (src *apiSource) within(outer apiScope, lists ...*ast.FieldList) apiScope {
	inner := apiScope{file: outer.file, servers: map[string]apiPackage{}}
	maps.Copy(inner.servers, outer.servers)
	for _, list := range lists {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			server, ok := src.serverType(outer.file, field.Type)
			for _, name := range field.Names {
				delete(inner.servers, name.Name)
				if ok {
					inner.servers[name.Name] = server
				}
			}
		}
	}
	return inner
}

// inspect visits each node of a function's body with the scope it is in: a variable that a server is
// put in is of that server from there on, and a function literal's parameters are in its body's scope.
func (src *apiSource) inspect(fn apiFunction, visit func(scope apiScope, node ast.Node)) {
	var walk func(scope apiScope, body *ast.BlockStmt)
	walk = func(scope apiScope, body *ast.BlockStmt) {
		if body == nil {
			return
		}
		ast.Inspect(body, func(node ast.Node) bool {
			if literal, ok := node.(*ast.FuncLit); ok {
				walk(src.within(scope, literal.Type.Params), literal.Body)
				return false
			}
			if assigned, ok := node.(*ast.AssignStmt); ok && len(assigned.Lhs) == 1 && len(assigned.Rhs) == 1 {
				if variable, ok := assigned.Lhs[0].(*ast.Ident); ok {
					if server, ok := src.server(scope, assigned.Rhs[0]); ok {
						scope.servers[variable.Name] = server
					}
				}
			}
			visit(scope, node)
			return true
		})
	}
	walk(src.within(apiScope{file: fn.file}, fn.decl.Recv, fn.decl.Type.Params), fn.decl.Body)
}

func (src *apiSource) readCalls(function string) error {
	var unread []error
	called := map[string]bool{}
	src.calls[function] = called
	src.inspect(src.funcs[function], func(scope apiScope, node ast.Node) {
		switch node := node.(type) {
		case *ast.CallExpr:
			callee, err := src.function(scope, node.Fun)
			if unread = append(unread, err); callee != "" {
				called[callee] = true
			}
		case *ast.AssignStmt:
			if len(node.Lhs) != 1 || len(node.Rhs) != 1 {
				return
			}
			field, ok := node.Lhs[0].(*ast.SelectorExpr)
			if !ok {
				return
			}
			if _, ok := src.server(scope, field.X); !ok {
				return
			}
			name, err := src.function(scope, field)
			held, heldErr := src.function(scope, node.Rhs[0])
			if unread = append(unread, err, heldErr); name == "" || held == "" {
				return
			}
			if src.calls[name] == nil {
				src.calls[name] = map[string]bool{}
			}
			src.calls[name][held] = true
		}
	})
	return errors.Join(unread...)
}

// readDeclaration reads the route that call declares, where it declares one. A part of the
// declaration that it cannot read is an error, never an empty part.
func (src *apiSource) readDeclaration(file *apiFile, call *ast.CallExpr) error {
	var row *ast.CompositeLit
	scope, versions := apiScope{file: file}, []string{""}
	switch src.name(file, call.Fun) {
	case "core.DeclareRoute":
		row, _ = call.Args[0].(*ast.CompositeLit)
	case "core.DeclareRow":
		versions = []string{"/api/v1", "/api/v2"}
		build, ok := call.Args[0].(*ast.FuncLit)
		if !ok {
			break
		}
		scope = src.within(scope, build.Type.Params)
		ast.Inspect(build.Body, func(node ast.Node) bool {
			if ret, ok := node.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
				if lit, ok := ret.Results[0].(*ast.CompositeLit); ok && src.name(file, lit.Type) == "core.RouteRow" {
					row = lit
				}
			}
			return row == nil
		})
	default:
		return nil
	}
	decl := apiDeclaration{at: src.fset.Position(call.Pos()).String()}
	if row == nil {
		return fmt.Errorf("%s: the route is declared by no literal of its row", decl.at)
	}
	var pattern string
	var patterned bool
	var unread []error
	for _, elt := range row.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		var err error
		switch key, _ := kv.Key.(*ast.Ident); {
		case key == nil:
		case key.Name == "Method":
			decl.method = src.method(file, kv.Value)
		case key.Name == "Pattern":
			pattern, patterned = src.str(apiValue{file: file, expr: kv.Value})
		case key.Name == "Handler":
			decl.handler, err = src.handler(scope, kv.Value)
		case key.Name == "ID" || key.Name == "IDs":
			decl.idKind, err = src.idKind(apiValue{file: file, expr: kv.Value})
		case key.Name == "Read":
			ast.Inspect(kv.Value, func(node ast.Node) bool {
				if expr, ok := node.(ast.Expr); ok && src.name(file, expr) == "core.DocsCompactionNote" {
					decl.compacts = true
				}
				return !decl.compacts
			})
		case key.Name == "Versions":
			if versions = []string{"/api/v2"}; src.origin(file, kv.Value) != "core.OnlyV2" {
				err = errors.New("its versions are not core.OnlyV2")
			}
		}
		unread = append(unread, err)
	}
	if decl.method == "" {
		unread = append(unread, errors.New("its method is written as this reading does not read"))
	}
	if !patterned {
		unread = append(unread, errors.New("its pattern is written as this reading does not read"))
	}
	if src.calls[decl.handler] == nil {
		unread = append(unread, fmt.Errorf("its handler reads as %q, no function of the source", decl.handler))
	}
	if err := errors.Join(unread...); err != nil {
		return fmt.Errorf("%s: the route %s %s: %w", decl.at, decl.method, pattern, err)
	}
	for _, prefix := range versions {
		decl.patterns = append(decl.patterns, prefix+pattern)
	}
	src.declarations = append(src.declarations, decl)
	return nil
}

// handler is the function that serves a route: the one expr names, the one a function literal's
// single statement calls, or the one expr gives to a function of the source that adapts it, whose own
// calls are then the handler's too.
func (src *apiSource) handler(scope apiScope, expr ast.Expr) (string, error) {
	if call, ok := expr.(*ast.CallExpr); ok && len(call.Args) == 1 {
		adapter, err := src.function(scope, call.Fun)
		if adapter == "" {
			return "", err
		}
		adapted, err := src.function(scope, call.Args[0])
		if calls := src.calls[adapted]; calls != nil {
			calls[adapter] = true
		}
		return adapted, err
	}
	if literal, ok := expr.(*ast.FuncLit); ok && len(literal.Body.List) == 1 {
		if stmt, ok := literal.Body.List[0].(*ast.ExprStmt); ok {
			if call, ok := stmt.X.(*ast.CallExpr); ok {
				return src.function(src.within(scope, literal.Type.Params), call.Fun)
			}
		}
	}
	return src.function(scope, expr)
}

// origin is the name that expr stands for once each constant that only renames another is followed.
func (src *apiSource) origin(file *apiFile, expr ast.Expr) string {
	name := src.name(file, expr)
	value := src.values[name]
	if value.expr == nil {
		return name
	}
	if _, renamed := src.values[src.name(value.file, value.expr)]; !renamed {
		return name
	}
	return src.origin(value.file, value.expr)
}

func (src *apiSource) str(value apiValue) (string, bool) {
	switch expr := value.expr.(type) {
	case *ast.BasicLit:
		s, err := strconv.Unquote(expr.Value)
		return s, err == nil
	case *ast.Ident, *ast.SelectorExpr:
		return src.str(src.values[src.name(value.file, expr)])
	case *ast.BinaryExpr:
		x, okX := src.str(apiValue{file: value.file, expr: expr.X})
		y, okY := src.str(apiValue{file: value.file, expr: expr.Y})
		return x + y, okX && okY && expr.Op == token.ADD
	case *ast.ParenExpr:
		return src.str(apiValue{file: value.file, expr: expr.X})
	}
	return "", false
}

func (src *apiSource) method(file *apiFile, expr ast.Expr) string {
	if sel, ok := expr.(*ast.SelectorExpr); ok && isIdent(sel.X, "http") {
		return strings.ToUpper(strings.TrimPrefix(sel.Sel.Name, "Method"))
	}
	method, _ := src.str(apiValue{file: file, expr: expr})
	return method
}

// idKind is the kind of row that a route's {id} names, and "" where the route gives a reason that it
// names none.
func (src *apiSource) idKind(value apiValue) (string, error) {
	switch expr := value.expr.(type) {
	case *ast.UnaryExpr:
		return src.idKind(apiValue{file: value.file, expr: expr.X})
	case *ast.CompositeLit:
		reasoned := false
		for _, elt := range expr.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if isIdent(kv.Key, "Kind") {
				if kind, ok := src.str(apiValue{file: value.file, expr: kv.Value}); ok {
					return kind, nil
				}
			}
			reasoned = reasoned || isIdent(kv.Key, "Reason")
		}
		if reasoned {
			return "", nil
		}
	case *ast.Ident, *ast.SelectorExpr:
		if named := src.values[src.name(value.file, expr)]; named.expr != nil {
			return src.idKind(named)
		}
	case *ast.CallExpr:
		if fn := src.funcs[src.name(value.file, expr.Fun)]; fn.decl != nil && fn.decl.Body != nil {
			for _, stmt := range fn.decl.Body.List {
				if ret, ok := stmt.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
					return src.idKind(apiValue{file: fn.file, expr: ret.Results[0]})
				}
			}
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
		for _, pattern := range decl.patterns {
			name := decl.method + " " + pattern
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

// TestTheReadingFollowsAnAskRouteIntoTheServer: the handlers of the asks are in a package of their
// own, which calls the server through interfaces, from its handlers and from its use cases. A call
// that the reading loses is no error of it, and a test of which routes reach the broker or the file
// store would then pass for a route it never followed.
func TestTheReadingFollowsAnAskRouteIntoTheServer(t *testing.T) {
	t.Parallel()
	declarations, calls := serverDeclarations(t), serverAPISource(t).calls
	for _, c := range []struct{ route, handler, reaches string }{
		{"GET /api/v1/asks/open", "routes.Routes.ListOpen", "core.Server.ReadDisplayTrees"},
		{"POST /api/v1/asks/{id}/answer", "routes.Routes.Answer", "core.askServer.HoldAsk"},
		{"PUT /api/v2/asks/{id}/state", "routes.Routes.PutStateV2", "core.askServer.HoldAsk"},
		{"POST /api/v2/asks/{id}/rewrites", "routes.Routes.Rewrite", "api.server.runAskRewrite"},
		{"POST /api/v1/issues/{key}/asks", "api.server.openIssueAsk", "core.askServer.HoldOwner"},
	} {
		decl := declarations[c.route]
		if decl.handler != c.handler {
			t.Errorf("the handler of %s (%s) reads as %q, want %s", c.route, decl.at, decl.handler, c.handler)
		}
		reached, pending := map[string]bool{decl.handler: true}, []string{decl.handler}
		for len(pending) > 0 {
			caller := pending[0]
			pending = pending[1:]
			for callee := range calls[caller] {
				if !reached[callee] {
					reached[callee] = true
					pending = append(pending, callee)
				}
			}
		}
		if !reached[c.reaches] {
			t.Errorf("the handler of %s reads as calling %v, and never %s", c.route, slices.Sorted(maps.Keys(reached)), c.reaches)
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
