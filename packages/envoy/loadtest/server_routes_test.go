package main

//ci:reads packages/envoy/internal/dispatch/api/*.go TestTheResultsAndDeployFamiliesAreTheServersRoutesByHandler and TestEveryIDHoleOfTheServerNamesATable parse the api package's route declarations, the handler each names, the kind of item its {id} names, and the calls each handler makes

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/token"
	"math/rand/v2"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/gosource"
)

// The server's own reading of its routes, which the tests below hold the replay's and the judge's
// lists to: its workload mounts (api.DeclaredRoutes), the OpenAPI documents it renders of each
// version from its route rows (api.RenderOpenAPI), with each read's declared query and each write's
// declared body, and its route declarations read from the api package's source, with the handler
// each names.

// serverWorkloadRoutes are the workload routes the server mounts, by method, sorted by pattern.
func serverWorkloadRoutes(method string) []dispatchapi.MountedRoute {
	var out []dispatchapi.MountedRoute
	for _, route := range dispatchapi.DeclaredRoutes() {
		if isWorkload(route) && route.Method == method {
			out = append(out, route)
		}
	}
	return out
}

// serverWrites are the workload routes the server mounts with a method that writes.
func serverWrites() []dispatchapi.MountedRoute {
	var out []dispatchapi.MountedRoute
	for _, route := range dispatchapi.DeclaredRoutes() {
		if isWorkload(route) && route.Method != "" && route.Method != http.MethodGet {
			out = append(out, route)
		}
	}
	return out
}

// openAPIDocument is one rendered OpenAPI document and the compiler its schemas compile with.
type openAPIDocument struct {
	location string
	document map[string]any
	compiler *jsonschema.Compiler
}

// serverOpenAPI are the documents the server renders, /api/v1's then /api/v2's.
var serverOpenAPI = sync.OnceValues(func() ([]*openAPIDocument, error) {
	files, err := dispatchapi.RenderOpenAPI()
	if err != nil {
		return nil, err
	}
	var out []*openAPIDocument
	for _, file := range files {
		read, err := jsonschema.UnmarshalJSON(bytes.NewReader(file.Bytes))
		if err != nil {
			return nil, fmt.Errorf("read the /api/v%d document: %w", file.Version, err)
		}
		document, ok := read.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("the /api/v%d document is no JSON object", file.Version)
		}
		location := fmt.Sprintf("file:///dispatch-openapi-v%d.json", file.Version)
		compiler := jsonschema.NewCompiler()
		compiler.DefaultDraft(jsonschema.Draft2020)
		if err := compiler.AddResource(location, document); err != nil {
			return nil, fmt.Errorf("load the /api/v%d document: %w", file.Version, err)
		}
		out = append(out, &openAPIDocument{location: location, document: document, compiler: compiler})
	}
	return out, nil
})

// openAPIOperation is the operation of method at pattern in the document that holds it, and that
// document; nil for a route neither document describes (a socket, a sign-in route).
func openAPIOperation(t *testing.T, method, pattern string) (map[string]any, *openAPIDocument) {
	t.Helper()
	docs, err := serverOpenAPI()
	if err != nil {
		t.Fatalf("render the server's OpenAPI documents: %v", err)
	}
	for _, doc := range docs {
		paths, _ := doc.document["paths"].(map[string]any)
		item, _ := paths[pattern].(map[string]any)
		if op, ok := item[strings.ToLower(method)].(map[string]any); ok {
			return op, doc
		}
	}
	return nil, nil
}

// resolved is node with a "$ref" within doc followed.
func (doc *openAPIDocument) resolved(node map[string]any) map[string]any {
	for range 8 {
		ref, ok := node["$ref"].(string)
		if !ok {
			return node
		}
		next := any(doc.document)
		for _, token := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			token = strings.NewReplacer("~1", "/", "~0", "~").Replace(token)
			object, _ := next.(map[string]any)
			next = object[token]
		}
		node, _ = next.(map[string]any)
	}
	return node
}

// declaredQuery is each query field method at pattern declares, by name, with whether it is
// required; the session field every operation carries is left out.
func declaredQuery(t *testing.T, method, pattern string) map[string]bool {
	t.Helper()
	op, doc := openAPIOperation(t, method, pattern)
	out := map[string]bool{}
	if op == nil {
		return out
	}
	params, _ := op["parameters"].([]any)
	for _, raw := range params {
		param, _ := raw.(map[string]any)
		param = doc.resolved(param)
		name, _ := param["name"].(string)
		if param["in"] != "query" || name == "session" {
			continue
		}
		required, _ := param["required"].(bool)
		out[name] = required
	}
	return out
}

// multipartFields are the fields of the multipart/form-data body method at pattern declares; nil
// for a route that declares none.
func multipartFields(t *testing.T, method, pattern string) []string {
	t.Helper()
	op, doc := openAPIOperation(t, method, pattern)
	if op == nil {
		return nil
	}
	body, _ := op["requestBody"].(map[string]any)
	content, _ := doc.resolved(body)["content"].(map[string]any)
	media, ok := content["multipart/form-data"].(map[string]any)
	if !ok {
		return nil
	}
	node, _ := media["schema"].(map[string]any)
	properties, _ := doc.resolved(node)["properties"].(map[string]any)
	return sortedKeys(properties)
}

// requestBody is the schema of the JSON body method at pattern declares, compiled, and the fields
// it names; nil for a route that declares none.
func requestBody(t *testing.T, method, pattern string) (*jsonschema.Schema, []string) {
	t.Helper()
	op, doc := openAPIOperation(t, method, pattern)
	if op == nil {
		return nil, nil
	}
	body, _ := op["requestBody"].(map[string]any)
	content, _ := doc.resolved(body)["content"].(map[string]any)
	media, _ := content["application/json"].(map[string]any)
	node, ok := media["schema"].(map[string]any)
	if !ok {
		return nil, nil
	}
	var pointer strings.Builder
	for _, token := range []string{"paths", pattern, strings.ToLower(method), "requestBody", "content", "application/json", "schema"} {
		pointer.WriteString("/" + url.PathEscape(strings.NewReplacer("~", "~0", "/", "~1").Replace(token)))
	}
	schema, err := doc.compiler.Compile(doc.location + "#" + pointer.String())
	if err != nil {
		t.Fatalf("compile the body schema of %s %s: %v", method, pattern, err)
	}
	properties, _ := doc.resolved(node)["properties"].(map[string]any)
	return schema, sortedKeys(properties)
}

// apiDeclaration is one route declaration of the server's api package as its source reads: the
// method, the patterns it is mounted at, the method of *server that answers it, and the kind of
// item its {id} names where it states one (idRoute.Kind).
type apiDeclaration struct {
	method   string
	patterns []string
	handler  string
	idKind   string
	at       string
}

// apiSource is the server's api package read from its source: each route declaration, each
// method of *server with the methods of *server it calls on its own receiver, and the query keys
// its decoder reads as a page, an order or a cut of a read, with what each is.
type apiSource struct {
	declarations []apiDeclaration
	calls        map[string]map[string]bool
	modifiers    map[string]string
}

// apiPackageDir is the server's api package, from this one.
const apiPackageDir = "../internal/dispatch/api"

var theAPISource = sync.OnceValues(readAPISource)

// readAPISource reads every declareRoute (a /api/v1 route file or a test hook) and declareRow (a
// row of /api/v2, and of /api/v1 too unless it is onlyV2) of the api package's non-test files.
func readAPISource() (apiSource, error) {
	fset := token.NewFileSet()
	files, err := gosource.ParseDir(fset, apiPackageDir, gosource.AllNonTest)
	if err != nil {
		return apiSource{}, err
	}
	values := map[string]ast.Expr{}
	funcs := map[string]*ast.FuncDecl{}
	src := apiSource{calls: map[string]map[string]bool{}, modifiers: map[string]string{}}
	for _, file := range files {
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.ValueSpec:
						for i, name := range spec.Names {
							if i < len(spec.Values) {
								values[name.Name] = spec.Values[i]
							}
						}
					case *ast.TypeSpec:
						readQueryModifiers(spec, src.modifiers)
					}
				}
			case *ast.FuncDecl:
				receiver := serverReceiver(decl)
				if receiver == "" {
					funcs[decl.Name.Name] = decl
					continue
				}
				called := map[string]bool{}
				ast.Inspect(decl.Body, func(node ast.Node) bool {
					if call, ok := node.(*ast.CallExpr); ok {
						if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
							if x, ok := sel.X.(*ast.Ident); ok && x.Name == receiver {
								called[sel.Sel.Name] = true
							}
						}
					}
					return true
				})
				src.calls[decl.Name.Name] = called
			}
		}
	}
	read := apiReader{values: values, funcs: funcs}
	if asOf := read.str(values["asOfParameter"]); asOf != "" {
		src.modifiers[asOf] = "reads at a past time (asOfParameter)"
	}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			fun, ok := call.Fun.(*ast.Ident)
			if !ok {
				return true
			}
			var lit *ast.CompositeLit
			versions := []string{""}
			switch fun.Name {
			case "declareRoute":
				lit, _ = call.Args[0].(*ast.CompositeLit)
			case "declareRow":
				fn, _ := call.Args[0].(*ast.FuncLit)
				if fn == nil {
					return true
				}
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					if ret, ok := node.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
						if c, ok := ret.Results[0].(*ast.CompositeLit); ok && isIdent(c.Type, "routeRow") {
							lit = c
						}
					}
					return lit == nil
				})
				versions = []string{"/api/v1", "/api/v2"}
			default:
				return true
			}
			if lit == nil {
				return true
			}
			decl := apiDeclaration{at: fset.Position(call.Pos()).String()}
			var pattern string
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				switch key, _ := kv.Key.(*ast.Ident); {
				case key == nil:
				case key.Name == "Method":
					decl.method = read.method(kv.Value)
				case key.Name == "Pattern":
					pattern = read.str(kv.Value)
				case key.Name == "Handler":
					decl.handler = handlerName(kv.Value)
				case key.Name == "ID" || key.Name == "IDs":
					decl.idKind = read.idKind(kv.Value)
				case key.Name == "Versions" && isIdent(kv.Value, "onlyV2"):
					versions = []string{"/api/v2"}
				}
			}
			for _, prefix := range versions {
				decl.patterns = append(decl.patterns, prefix+pattern)
			}
			src.declarations = append(src.declarations, decl)
			return true
		})
	}
	return src, nil
}

// serverReceiver is the name of decl's receiver where it is a method of *server, "" otherwise.
func serverReceiver(decl *ast.FuncDecl) string {
	if decl.Recv == nil || len(decl.Recv.List) != 1 || len(decl.Recv.List[0].Names) != 1 {
		return ""
	}
	if star, ok := decl.Recv.List[0].Type.(*ast.StarExpr); ok && isIdent(star.X, "server") {
		return decl.Recv.List[0].Names[0].Name
	}
	return ""
}

// readQueryModifiers adds to modifiers each query key spec's struct declares that the decoder reads
// as a page or an order of a read: each key of pageQuery, which every list embeds, and the key of
// each querySort field.
func readQueryModifiers(spec *ast.TypeSpec, modifiers map[string]string) {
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
		case spec.Name.Name == "pageQuery":
			modifiers[key] = "pages a list (pageQuery)"
		case isIdent(field.Type, "querySort"):
			modifiers[key] = "orders a list (querySort)"
		}
	}
}

// serverQueryModifiers are the query keys the server reads as a page, an order or a cut of a read
// (apiSource.modifiers), none of which names what a read reads.
func serverQueryModifiers(t *testing.T) map[string]string {
	t.Helper()
	src, err := theAPISource()
	if err != nil {
		t.Fatalf("read the api package's source: %v", err)
	}
	if len(src.modifiers) < 4 {
		t.Fatalf("UNKNOWN: read %v as the server's page, order and cut keys, fewer than its limit, offset, sort and as_of", src.modifiers)
	}
	return src.modifiers
}

func isIdent(expr ast.Expr, name string) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Name == name
}

// handlerName is the method of *server a declaration's Handler names: (*server).X in a route file,
// s.X in a row.
func handlerName(expr ast.Expr) string {
	if sel, ok := expr.(*ast.SelectorExpr); ok {
		return sel.Sel.Name
	}
	return ""
}

// apiReader reads the values of a declaration's fields through the package's own declarations.
type apiReader struct {
	values map[string]ast.Expr
	funcs  map[string]*ast.FuncDecl
}

func (read apiReader) str(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if s, err := strconv.Unquote(expr.Value); err == nil {
			return s
		}
	case *ast.Ident:
		if value, ok := read.values[expr.Name]; ok {
			return read.str(value)
		}
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			return read.str(expr.X) + read.str(expr.Y)
		}
	case *ast.ParenExpr:
		return read.str(expr.X)
	}
	return ""
}

func (read apiReader) method(expr ast.Expr) string {
	if sel, ok := expr.(*ast.SelectorExpr); ok && isIdent(sel.X, "http") {
		return strings.ToUpper(strings.TrimPrefix(sel.Sel.Name, "Method"))
	}
	return read.str(expr)
}

// idKind is the Kind of the idRoute expr names: a literal, a package value, or what a function of
// the package returns.
func (read apiReader) idKind(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.UnaryExpr:
		return read.idKind(expr.X)
	case *ast.CompositeLit:
		for _, elt := range expr.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok && isIdent(kv.Key, "Kind") {
				return read.str(kv.Value)
			}
		}
	case *ast.Ident:
		if value, ok := read.values[expr.Name]; ok {
			return read.idKind(value)
		}
	case *ast.CallExpr:
		if fun, ok := expr.Fun.(*ast.Ident); ok {
			if decl := read.funcs[fun.Name]; decl != nil && decl.Body != nil {
				for _, stmt := range decl.Body.List {
					if ret, ok := stmt.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
						return read.idKind(ret.Results[0])
					}
				}
			}
		}
	}
	return ""
}

// serverDeclarations are the api package's route declarations by "<method> <pattern>", each
// workload route of the API read once: a route the reading misses or reads twice stops the test,
// since what it then derives would not be the server's.
func serverDeclarations(t *testing.T) map[string]apiDeclaration {
	t.Helper()
	src, err := theAPISource()
	if err != nil {
		t.Fatalf("read the api package's source: %v", err)
	}
	out := map[string]apiDeclaration{}
	for _, decl := range src.declarations {
		for _, pattern := range decl.patterns {
			name := decl.method + " " + pattern
			if _, twice := out[name]; twice {
				t.Fatalf("UNKNOWN: %s is declared twice in the api package's source (%s): the reading is wrong", name, decl.at)
			}
			out[name] = decl
		}
	}
	tabled := map[string]bool{}
	var buf bytes.Buffer
	if err := dispatchapi.WriteRouteIndex(&buf, 1); err != nil {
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
	if err := dispatchapi.WriteRouteIndex(&buf, 2); err != nil {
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
			t.Fatalf("UNKNOWN: the server serves %s, and the reading of the api package's source finds no declaration of it", name)
		}
	}
	return out
}

// Every read the server mounts whose declared query holds a field the server reads as no page,
// order or cut of the read (serverQueryModifiers) is classed in mixReadQueries, its Subject names
// each field the server requires, and a replay of every such read either leaves it out by name or
// sends it with only fields it declares, naming what it reads where its query names that. The
// fields come from the server's own route rows (the OpenAPI documents it renders), and the page,
// order and cut keys from its decoder's types, so a read the server adds, or a field it adds to
// one, fails here by name until it is classed.
func TestEveryReadOfTheServerSendsTheQueryItDeclares(t *testing.T) {
	t.Parallel()
	modifiers := serverQueryModifiers(t)
	t.Logf("the server's page, order and cut keys: %v", modifiers)
	var reads []dispatchapi.MountedRoute
	declared := map[string]map[string]bool{}
	for _, route := range serverWorkloadRoutes(http.MethodGet) {
		mount := route.Method + " " + route.Pattern
		fields := declaredQuery(t, route.Method, route.Pattern)
		declared[mount] = fields
		q, classed := mixReadQueries[mount]
		var named []string
		for _, field := range sortedKeys(fields) {
			if _, modifies := modifiers[field]; !modifies {
				named = append(named, field)
			}
		}
		if len(named) > 0 && !classed {
			t.Errorf("%s declares the query fields %v, and mixReadQueries does not class it", mount, named)
		}
		for _, field := range sortedKeys(fields) {
			if fields[field] && !slices.Contains(q.Subject, field) {
				t.Errorf("%s requires the query field %s, which its Subject in mixReadQueries does not name", mount, field)
			}
		}
		for _, field := range q.Subject {
			if _, ok := fields[field]; !ok {
				t.Errorf("mixReadQueries names %s's field %s as what it reads, and the route declares no such field", mount, field)
			}
		}
		if family := classifyRoute(route.Method, route.Pattern).Family; family != familyWebsockets {
			reads = append(reads, route)
		}
	}
	for mount := range mixReadQueries {
		if _, ok := declared[mount]; !ok {
			t.Errorf("mixReadQueries holds %s, which is no workload read the server mounts", mount)
		}
	}
	if len(reads) < 200 {
		t.Fatalf("UNKNOWN: the server mounts %d workload reads", len(reads))
	}

	s := planServerMix(t, serverRoutesMix(reads, mixRefuseAbove))
	sent := map[string]int{}
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(11, 13))
	for range 40 * len(s.entries) {
		req := d.draw(r)
		e := req.entry
		mount := e.Method + " " + e.Route
		sent[mount]++
		_, rawQuery, _ := strings.Cut(req.path, "?")
		query, err := url.ParseQuery(rawQuery)
		if err != nil {
			t.Fatalf("%s sent a query that does not parse, %q: %v", mount, rawQuery, err)
		}
		for field, values := range query {
			if _, ok := declared[mount][field]; !ok {
				t.Errorf("%s sent the query field %s, which it does not declare: %s", mount, field, req.path)
			}
			for _, value := range values {
				if strings.ContainsAny(value, "{}") {
					t.Errorf("%s sent a draw unfilled: %s", mount, req.path)
				}
			}
		}
		if subject := mixReadQueries[mount].Subject; len(subject) > 0 && !slices.ContainsFunc(subject, func(field string) bool { return query.Get(field) != "" }) {
			t.Errorf("%s went out with none of %v, which name what it reads: %s", mount, subject, req.path)
		}
	}
	for _, route := range reads {
		name := mixEntryName(route.Method, route.Pattern, "")
		if sent[route.Method+" "+route.Pattern] == 0 && leftOutWhy(s, name) == "" {
			t.Errorf("the replay neither sent %s nor left it out by name", name)
		}
	}
}

// Every id hole ({id}, {room}, {block_id}) of a workload route the server mounts names a row in
// mixUUIDTables, by the segment before it: a table the copy rules name, or a reason the copy holds
// no such row. Where a route of the server states the kind its {id} is, the table is that kind's,
// and where an item row of /api/v2 ends in the hole, its Resource is the segment. Every other id
// hole of a route the replay sends names a table the route's own statements name when a server
// at the head serves it (checkIDHoleReads), and held takes an id as one of its replicas exactly
// where the copy remaps it (checkHeldIsTheCopysRemap).
func TestEveryIDHoleOfTheServerNamesATable(t *testing.T) {
	t.Parallel()
	kindTables := map[string]string{"artifact": "artifacts", "ask": "asks", "comment": "comments", "message": "messages"}
	declarations := serverDeclarations(t)
	var buf bytes.Buffer
	if err := dispatchapi.WriteRouteIndex(&buf, 2); err != nil {
		t.Fatal(err)
	}
	var index struct {
		Items []struct{ Method, Path, Resource, Kind, Key string } `json:"items"`
	}
	if err := json.Unmarshal(buf.Bytes(), &index); err != nil {
		t.Fatal(err)
	}
	resources := map[string]string{}
	for _, item := range index.Items {
		if item.Kind == "item" && item.Key != "" && strings.HasSuffix(item.Path, "/"+item.Key) {
			resources[strings.TrimPrefix(item.Path, "/api/v2")] = item.Resource
		}
	}
	holes := 0
	var reads []idHoleRead
	for _, route := range dispatchapi.DeclaredRoutes() {
		if !isWorkload(route) {
			continue
		}
		name := mountPattern(mountedRoute{Method: route.Method, Pattern: route.Pattern})
		segments := strings.Split(strings.TrimPrefix(route.Pattern, "/"), "/")
		for i, segment := range segments {
			hole := strings.TrimSuffix(strings.TrimPrefix(segment, "{"), "}")
			if hole != "id" && hole != "room" && hole != "block_id" || i == 0 {
				continue
			}
			holes++
			prev := segments[i-1]
			table, classed := mixUUIDTables[prev]
			switch {
			case !classed:
				t.Errorf("%s's {%s} follows %q, which mixUUIDTables names no table for", name, hole, prev)
				continue
			case table.Table == "" && table.Why == "":
				t.Errorf("mixUUIDTables[%q] names neither a table nor why the copy holds no such row (%s)", prev, name)
			case table.Table != "":
				if _, ruled := copyRules[table.Table]; !ruled {
					t.Errorf("mixUUIDTables[%q] names %s, which no copy rule names (%s)", prev, table.Table, name)
				}
			}
			kindTable, stated := kindTables[declarations[name].idKind]
			if hole == "id" && stated && table.Table != kindTable {
				t.Errorf("%s states its {id} is an %s, which is a row of %s, and mixUUIDTables[%q] names %q", name, declarations[name].idKind, kindTable, prev, table.Table)
			}
			// A hole correlate fills is drawn with the item that holds it from the copy's own
			// index of such items (a block from its document's), not from this table's ids.
			correlated := mixCorrelationOf(route.Pattern, mixReadQueries[name]).fills(hole)
			if table.Table != "" && hole != "room" && (hole != "id" || !stated) && !correlated {
				if s := planServerMix(t, serverRoutesMix([]dispatchapi.MountedRoute{route}, 1)); s.entry(name) != nil {
					reads = append(reads, idHoleRead{route: route, hole: hole, table: table, kindTable: kindTable})
				}
			}
			prefix := "/" + strings.Join(segments[:i+1], "/")
			_, rest, _ := strings.Cut(strings.TrimPrefix(prefix, "/api/"), "/")
			if resource, ok := resources["/"+rest]; ok && strings.HasPrefix(prefix, "/api/") && resource != prev && !strings.HasPrefix(prev, "{") {
				t.Errorf("%s's {%s} names an item of %s by the server's route rows, and mixUUIDTables keys it by %q", name, hole, resource, prev)
			}
		}
	}
	if holes < 100 {
		t.Fatalf("UNKNOWN: the server's workload routes hold %d id holes", holes)
	}
	for segment, table := range mixUUIDTables {
		if table.Table != "" && table.Why != "" {
			t.Errorf("mixUUIDTables[%q] names %s and also why the copy holds no row", segment, table.Table)
		}
	}
	if len(reads) == 0 {
		t.Fatal("UNKNOWN: the replay sends no route of an id hole the server states no kind of")
	}
	checkIDHoleReads(t, reads)
	checkHeldIsTheCopysRemap(t)
}

// Every socket route the server mounts is in the websockets family, the one family mix-fetch
// describes the sockets of, and a replay of a mix holding it either holds sockets of it or leaves
// it out by name; so does a socket route the replay knows nothing of.
func TestEverySocketRouteOfTheServerIsHeldOrLeftOut(t *testing.T) {
	t.Parallel()
	var sockets []dispatchapi.MountedRoute
	for _, route := range dispatchapi.DeclaredRoutes() {
		if !isWorkload(route) {
			continue
		}
		name := mountPattern(mountedRoute{Method: route.Method, Pattern: route.Pattern})
		family := classifyRoute(route.Method, route.Pattern).Family
		if strings.HasPrefix(route.Pattern, "/ws/") != (family == familyWebsockets) {
			t.Errorf("%s is of family %s, and the server mounts it %s /ws/", name, family, map[bool]string{true: "under", false: "outside"}[strings.HasPrefix(route.Pattern, "/ws/")])
		}
		if family == familyWebsockets {
			sockets = append(sockets, route)
		}
	}
	if len(sockets) == 0 {
		t.Fatal("UNKNOWN: the server mounts no socket route")
	}
	var described []string
	for _, key := range mixSocketRoutes() {
		described = append(described, key.method+" "+key.route)
	}
	for _, route := range sockets {
		if name := route.Method + " " + route.Pattern; !slices.Contains(described, name) {
			t.Errorf("mix-fetch describes no sockets of %s", name)
		}
	}
	unknown := dispatchapi.MountedRoute{Method: http.MethodGet, Pattern: "/ws/unknown/{room}"}
	for _, route := range append(slices.Clone(sockets), unknown) {
		doc := serverRoutesMix([]dispatchapi.MountedRoute{route}, mixRefuseAbove)
		doc.Routes[0].Family, doc.Routes[0].Kind = familyWebsockets, kindRead
		doc.Sockets = []mixSocket{{Route: route.Pattern, EndedPerDay: mixRefuseAbove, MeanConcurrent: 10}}
		s := planServerMix(t, doc)
		name := mixEntryName(route.Method, route.Pattern, "")
		held := slices.ContainsFunc(s.sockets, func(p mixSocketPlan) bool { return p.Route == route.Pattern && p.Sockets > 0 }) ||
			s.liveOpens != nil && s.liveOpens.Route == route.Pattern && s.liveSockets > 0
		if !held && leftOutWhy(s, name) == "" {
			t.Errorf("the replay neither holds sockets of %s nor leaves it out by name", name)
		}
		if held && route == unknown {
			t.Errorf("the replay holds sockets of %s, a route it opens none of", name)
		}
	}
	// A route the replay holds sockets of whose sockets round to none at the run's session
	// multiple is left out by name, whatever its connections a day, and refuses no plan: the
	// session multiple is the run's to choose.
	held := 0
	for _, route := range sockets {
		if _, ok := (&mixSetup{}).heldSockets(route.Pattern); !ok {
			continue
		}
		held++
		name := mixEntryName(route.Method, route.Pattern, "")
		for _, perDay := range []float64{mixRefuseAbove, 20 * mixRefuseAbove} {
			doc := serverRoutesMix([]dispatchapi.MountedRoute{route}, perDay)
			doc.Routes[0].Family, doc.Routes[0].Kind = familyWebsockets, kindRead
			doc.Sockets = []mixSocket{{Route: route.Pattern, EndedPerDay: perDay, MeanConcurrent: 0.2}}
			s := planServerMix(t, doc)
			if slices.ContainsFunc(s.sockets, func(p mixSocketPlan) bool { return p.Route == route.Pattern }) || leftOutWhy(s, name) == "" {
				t.Errorf("a mix of %s at %.0f a day whose sockets round to none plans sockets %+v and leaves it out for %q, want it left out by name", name, perDay, s.sockets, leftOutWhy(s, name))
			}
		}
	}
	if held == 0 {
		t.Fatal("UNKNOWN: the replay holds sockets of no socket route the server mounts")
	}
}

// Every write the server mounts either has a body generator whose bodies its declared request
// body holds, each field one the route declares, or is left out by name; and every generator and
// body target is of a write the server mounts. The bodies are held to the server's own route rows
// (the OpenAPI documents it renders), not to a mix.
func TestEveryWriteOfTheServerHasABodyItsSchemaHoldsOrIsLeftOut(t *testing.T) {
	t.Parallel()
	s := mixTestSetup(t, mixReplayOptions{})
	writes := map[string]bool{}
	for _, route := range serverWrites() {
		mount := route.Method + " " + route.Pattern
		writes[mount] = true
		e := &mixEntry{Name: mount, Method: route.Method, Route: route.Pattern, Kind: kindWrite,
			Family: classifyRoute(route.Method, route.Pattern).Family,
			source: &mixRoute{Method: route.Method, Route: route.Pattern, AnswerBytes: mixBytes{P50: 200, P95: 4000}}}
		gen := mixBodyGens[mount]
		if gen == nil {
			if why := s.gap(e); why == "" {
				t.Errorf("the replay has no body for %s and does not leave it out", mount)
			}
			continue
		}
		form := multipartFields(t, route.Method, route.Pattern)
		if (form != nil) != mixUploads[mount] {
			t.Errorf("%s declares a multipart body with fields %v, and mixUploads holds it %v", mount, form, mixUploads[mount])
		}
		if mixUploads[mount] {
			body, _ := gen(s, e, rand.New(rand.NewPCG(17, 19)), markerTag(20261130, 1), sessionID(1))
			if up, ok := body.(mixUpload); !ok || up.Size <= 0 {
				t.Errorf("%s is an upload, and its generator draws %#v, no file of a size", mount, body)
			}
			for _, field := range []string{"name", "actor", "file"} {
				if !slices.Contains(form, field) {
					t.Errorf("%s's multipart form sends %s, a field the route does not declare (%v)", mount, field, form)
				}
			}
			continue
		}
		schema, fields := requestBody(t, route.Method, route.Pattern)
		if schema == nil {
			t.Errorf("mixBodyGens writes a body for %s, which declares no JSON body", mount)
			continue
		}
		r := rand.New(rand.NewPCG(17, 19))
		for i := range 20 {
			session := ""
			if i%2 == 1 {
				session = sessionID(i)
			}
			body, _ := gen(s, e, r, markerTag(20261130, int64(i+1)), session)
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("%s drew a body that does not marshal: %v", mount, err)
			}
			value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(value); err != nil {
				t.Errorf("%s's body %s is not one its declared body holds: %v", mount, raw, err)
				break
			}
			if object, ok := value.(map[string]any); ok && len(fields) > 0 {
				for _, field := range sortedKeys(object) {
					if !slices.Contains(fields, field) {
						t.Errorf("%s's body names %s, a field the route does not declare (%v)", mount, field, fields)
					}
				}
			}
		}
	}
	if len(writes) < 150 {
		t.Fatalf("UNKNOWN: the server mounts %d workload writes", len(writes))
	}
	for mount := range mixBodyGens {
		if !writes[mount] {
			t.Errorf("mixBodyGens holds %s, which is no workload write the server mounts", mount)
		}
	}
	for mount := range mixBodyTargets {
		if mixBodyGens[mount] == nil {
			t.Errorf("mixBodyTargets holds %s, which has no body generator", mount)
		}
	}
}

// The results family (R11) is every read whose handler reads an issue's checks with their results
// (readIssueChecks), and the deploy write family (R14) every write whose handler records a deploy
// (recordDeploy), read from the server's route declarations and handlers; resultsRoutes and
// deployRoutes are exactly those.
func TestTheResultsAndDeployFamiliesAreTheServersRoutesByHandler(t *testing.T) {
	t.Parallel()
	declarations := serverDeclarations(t)
	src, _ := theAPISource()
	workload := map[string]bool{}
	for _, route := range dispatchapi.DeclaredRoutes() {
		workload[route.Method+" "+route.Pattern] = isWorkload(route)
	}
	for _, family := range []struct {
		name, reads string
		listed      []struct{ method, pattern string }
	}{
		{"resultsRoutes", "readIssueChecks", resultsRoutes},
		{"deployRoutes", "recordDeploy", deployRoutes},
	} {
		want := map[string]bool{}
		for _, name := range sortedKeys(declarations) {
			if decl := declarations[name]; workload[name] && src.calls[decl.handler][family.reads] {
				want[name] = true
			}
		}
		if len(want) == 0 {
			t.Fatalf("UNKNOWN: no handler of a workload route calls %s", family.reads)
		}
		got := map[string]bool{}
		for _, r := range family.listed {
			got[r.method+" "+r.pattern] = true
		}
		for name := range want {
			if !got[name] {
				t.Errorf("%s's handler %s calls %s, and %s does not list it", name, declarations[name].handler, family.reads, family.name)
			}
		}
		for name := range got {
			if !want[name] {
				t.Errorf("%s lists %s, whose handler does not call %s", family.name, name, family.reads)
			}
		}
	}
}
