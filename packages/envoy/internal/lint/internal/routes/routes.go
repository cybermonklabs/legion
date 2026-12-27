// Package routes reads the route table of the Dispatch server's package api
// (internal/dispatch/api) from its route files' declarations, as the code rules about routes read
// it: each `var _ = declareRoute(routeDecl{…})`, a route of /api/v1 or a test hook, and each
// `var _ = declareRow(func(s *server) routeRow { …; return routeRow{…} })`, a routeRow that the
// function's last statement returns, its only return, whatever statements but a defer come
// before it (routes_table.go, routes_versions.go). Of each it reads the method (a constant of
// net/http), the pattern (a literal or a constant, through go/types), the handler (a method of
// the package), the scopes, the versions, the test-hook and INFRA-979 marks, and the query and
// body types. The routes the server mounts with its test hooks in, which of them register keys,
// and which the rules of /api/v2 bind, are derived from them as routes(), keyedMethod
// (request_keys.go) and apiRoute.v2Bound (decode_v2.go) compute them (Table.Routes).
//
// A declaration, or a field of one, in a form the reader does not know is never a row it passes
// over: the table lists it (Table.Unread), and each rule that reads the table reports it.
//
// Analyzer holds no rule and reports nothing. Its pass of package api exports the table as a
// package fact, and the pass of every package that imports a package carrying the table carries it
// in turn, so a rule judged in a root package (cmd/dispatch, a test package) reads it there
// (Result.Table). It stays out of lint.Analyzers: the multichecker runs it because the rules that
// read routes require it.
package routes

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"iter"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// APIPackage is the package whose route files declare the server's routes.
const APIPackage = report.ModulePath + "/internal/dispatch/api"

// The fields of a declaration the reader reads, which an Unread names.
const (
	FieldMethod       = "Method"
	FieldPattern      = "Pattern"
	FieldHandler      = "Handler"
	FieldOAuthScopes  = "OAuthScopes"
	FieldTestHook     = "TestHook"
	FieldVersions     = "Versions"
	FieldOfINFRA979   = "OfINFRA979"
	FieldQuery        = "Query"
	FieldBody         = "Body"
	FieldShape        = "Shape"
	FieldNoRequestKey = "NoRequestKey"
)

var readFields = map[string][]string{
	"routeDecl": {FieldMethod, FieldPattern, FieldHandler, FieldOAuthScopes, FieldShape, FieldTestHook},
	"routeRow":  {FieldMethod, FieldPattern, FieldHandler, FieldOAuthScopes, FieldShape, FieldVersions, FieldOfINFRA979, FieldQuery, FieldBody, FieldNoRequestKey},
}

// ExemptionFile is package api's table of each field of routeDecl and routeRow the reader leaves
// unread: a //routes:exempt row names the struct, the field and why no rule about routes depends
// on it, since none changes a route's method, pattern, handler or scopes, the versions that serve
// it, whether the decoder reads it, its query and body types, or whether register keys it. The
// reader lists as unreadable each field of either struct that it neither reads nor finds a row
// for, so a field that comes to decide one of those, as NoRequestKey decides keyedMethod, is
// reported by every rule about routes until the reader reads it. It lists as unreadable, too, a
// table the typed build leaves out or the reader cannot read, and a row that is invalid, repeats
// another, names a field the reader reads, or names no field of its struct.
const ExemptionFile = "routes_exemptions.go"

const exemptionDirective = "//routes:exempt"

// Analyzer reads the route table of package api, and carries it to every package that imports
// one carrying it.
var Analyzer = &analysis.Analyzer{
	Name:       "routes",
	Doc:        "reads the route table of package internal/dispatch/api from its route files' declarations for the code rules about routes; it holds no rule and reports nothing",
	Run:        run,
	FactTypes:  []analysis.Fact{new(Table)},
	ResultType: reflect.TypeFor[*Result](),
}

// Table is the route table of package api: every declaration of its non-test files, in the order
// of the pass's files and of each file's source. It is the package fact the pass of api exports,
// and the pass of each package that imports a package carrying it carries it in turn.
type Table struct {
	Declarations []Declaration
	Unreadable   []Unread
}

func (*Table) AFact() {}

// String lists the table's declarations and its unreadable calls, one after another, so a fact
// row of a test names what the table holds.
func (t *Table) String() string {
	parts := make([]string, 0, len(t.Declarations)+len(t.Unreadable))
	for index := range t.Declarations {
		parts = append(parts, t.Declarations[index].String())
	}
	for _, unread := range t.Unreadable {
		parts = append(parts, "unreadable at "+unread.Site.String())
	}
	return fmt.Sprintf("%d declarations: %s", len(t.Declarations), strings.Join(parts, "; "))
}

// Declaration is one route as its file declares it.
type Declaration struct {
	Site         report.Site
	Row          bool
	Method       string
	Pattern      string
	Handler      string
	Scopes       []string
	TestHook     bool
	OfINFRA979   bool
	OnlyV2       bool
	NoRequestKey bool
	Query        string
	BodyKind     string
	Request      string
	Multipart    bool
	Arms         []Arm
	Unread       []Unread
}

// Arm is one arm of a union body: the value of the member that picks it, and the type it is
// decoded into. The arms are a slice, not a map, so the fact that carries them encodes to the
// same bytes on every run, which the vet driver's cached fact files and the analysis checker's
// check of a fact's encoding both need.
type Arm struct {
	Value string
	Type  string
}

// Unknown reports whether the reader could not read field of the declaration.
func (d *Declaration) Unknown(field string) bool {
	return slices.ContainsFunc(d.Unread, func(unread Unread) bool { return unread.Field == field })
}

// Unread is each call of declareRoute or declareRow the reader could not read as a declaration at
// all, each of the two functions the package does not declare, each field of routeDecl and
// routeRow it neither reads nor names in package api's ExemptionFile and each fault of that table
// (Table.Unreadable), then each field it could not read of each declaration of the table that is
// one of fields, in the table's order and then each declaration's: what a rule that reads those
// fields reports, never passing a row over.
func (t *Table) Unread(fields ...string) iter.Seq[Unread] {
	return func(yield func(Unread) bool) {
		for _, unread := range t.Unreadable {
			if !yield(unread) {
				return
			}
		}
		for index := range t.Declarations {
			for _, unread := range t.Declarations[index].Unread {
				if slices.Contains(fields, unread.Field) && !yield(unread) {
					return
				}
			}
		}
	}
}

// String names the declaration as a fact row of a test reads it: "row " for a routeRow, the
// method, the pattern, the handler, and each mark and type it names, with the paths of packages
// left out.
func (d *Declaration) String() string {
	var text strings.Builder
	if d.Row {
		text.WriteString("row ")
	}
	fmt.Fprintf(&text, "%s %q %s", d.Method, d.Pattern, short(d.Handler))
	for _, mark := range []struct {
		on   bool
		name string
	}{{d.TestHook, "hook"}, {d.OfINFRA979, "979"}, {d.OnlyV2, "onlyV2"}, {d.NoRequestKey, "nokey"}, {d.Multipart, "multipart"}} {
		if mark.on {
			text.WriteString(" " + mark.name)
		}
	}
	for _, named := range []struct{ name, value string }{{"query", d.Query}, {"body", d.BodyKind}, {"request", d.Request}} {
		if named.value != "" {
			fmt.Fprintf(&text, " %s=%s", named.name, short(named.value))
		}
	}
	if len(d.Arms) > 0 {
		arms := make([]string, 0, len(d.Arms))
		for _, arm := range d.Arms {
			arms = append(arms, arm.Value+":"+short(arm.Type))
		}
		text.WriteString(" arms=" + strings.Join(arms, ","))
	}
	if len(d.Scopes) > 0 {
		text.WriteString(" scopes=" + strings.Join(d.Scopes, ","))
	}
	for _, unread := range d.Unread {
		text.WriteString(" unread=" + unread.Field)
	}
	return text.String()
}

var packagePath = regexp.MustCompile(`(?:[\w.\-]+/)+`)

func short(name string) string {
	return packagePath.ReplaceAllString(name, "")
}

// Unread is a declaration, or one field of one, in a form the reader does not know.
type Unread struct {
	Site  report.Site
	Field string
	Why   string
	pos   token.Pos
}

// Pos is where the unread declaration or field is in the pass of package api, which reads the
// table, token.NoPos for a function the package does not declare: what a rule judged in that pass
// reports at. A rule judged in another pass reports at Site.
func (u Unread) Pos() token.Pos {
	return u.pos
}

// Route is one route the server mounts with its test hooks in, as routes() builds the table of a
// server whose Deps.TestHooksEnabled is true: a routeDecl at its pattern (v1Route), a test hook
// at its /api/v1 pattern and at its /api/v2/_test pattern (testHookRoutes), a routeRow at
// /api/v1, but where its Versions is onlyV2, and at /api/v2 (mountRow).
type Route struct {
	Method      string
	Pattern     string
	V2          bool
	Columns     bool
	Declaration *Declaration
}

// Name is the route as the server's tables key it, "<method> <pattern>".
func (r Route) Name() string {
	return r.Method + " " + r.Pattern
}

// Decoded is apiRoute.decoded: the mount of a routeRow outside the INFRA-979 tree.
func (r Route) Decoded() bool {
	return r.Columns && !r.Declaration.OfINFRA979
}

// V2Bound is apiRoute.v2Bound: a decoded route mounted under /api/v2.
func (r Route) V2Bound() bool {
	return r.V2 && r.Decoded()
}

// Keyed is keyedMethod: never a routeRow declared with NoRequestKey; otherwise a POST or a PATCH,
// and a PUT or a DELETE of a route the rules of /api/v2 bind.
func (r Route) Keyed() bool {
	if r.Declaration.NoRequestKey {
		return false
	}
	switch r.Method {
	case http.MethodPost, http.MethodPatch:
		return true
	case http.MethodPut, http.MethodDelete:
		return r.V2Bound()
	}
	return false
}

// Routes is every route the server mounts with its test hooks in, in the order of the
// declarations, a routeRow's /api/v1 mount before its /api/v2 one. A declaration whose method or
// pattern the reader could not read mounts none.
func (t *Table) Routes() []Route {
	var routes []Route
	for index := range t.Declarations {
		declaration := &t.Declarations[index]
		if declaration.Unknown(FieldMethod) || declaration.Unknown(FieldPattern) {
			continue
		}
		mount := func(pattern string, v2 bool) {
			routes = append(routes, Route{Method: declaration.Method, Pattern: pattern, V2: v2, Columns: declaration.Row, Declaration: declaration})
		}
		switch {
		case declaration.Row:
			if !declaration.OnlyV2 {
				mount("/api/v1"+declaration.Pattern, false)
			}
			mount("/api/v2"+declaration.Pattern, true)
		default:
			mount(declaration.Pattern, false)
			if declaration.TestHook {
				mount(testHookV2Pattern(declaration.Pattern), true)
			}
		}
	}
	return routes
}

func testHookV2Pattern(pattern string) string {
	rest := strings.TrimPrefix(pattern, "/api/v1")
	rest = strings.Replace(rest, "/_test", "", 1)
	return "/api/v2/_test" + rest
}

// Result is what the reader gives the rules of one pass.
type Result struct {
	Table    *Table
	Declared []Declared
}

// Declared is one declaration of the pass's own files.
type Declared struct {
	Declaration *Declaration
	Call        *ast.CallExpr
	File        string
	Fields      map[string]ast.Expr
	Handler     *types.Func
	Query       types.Type
	Request     types.Type
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != APIPackage {
		return &Result{Table: carried(pass)}, nil
	}
	read := &reader{pass: pass, result: &Result{Table: &Table{}}, values: map[*types.Var]ast.Expr{}}
	read.table()
	pass.ExportPackageFact(read.result.Table)
	return read.result, nil
}

func carried(pass *analysis.Pass) *Table {
	for _, imported := range pass.Pkg.Imports() {
		table := new(Table)
		if pass.ImportPackageFact(imported, table) {
			pass.ExportPackageFact(table)
			return table
		}
	}
	return nil
}

type reader struct {
	pass   *analysis.Pass
	result *Result
	values map[*types.Var]ast.Expr
}

const declaredForm = "the reader knows a route as `var _ = declareRoute(routeDecl{…})` and `var _ = declareRow(func(s *server) routeRow { …; return routeRow{…} })`, " +
	"the function's last statement its only return and no statement of it a defer, each literal's fields named"

func (r *reader) table() {
	var files []*ast.File
	for _, file := range r.pass.Files {
		name := r.pass.Fset.File(file.Pos()).Name()
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			files = append(files, file)
		}
	}
	declare := map[string]*types.Func{}
	for _, name := range []string{"declareRoute", "declareRow"} {
		function, ok := r.pass.Pkg.Scope().Lookup(name).(*types.Func)
		if !ok {
			r.unreadable(token.NoPos, fmt.Sprintf("package api declares no function %s, so the reader finds none of the routes it would declare; %s", name, declaredForm))
			continue
		}
		declare[name] = function
	}
	for name, value := range astread.Vars(files) {
		if object, ok := r.pass.TypesInfo.Defs[name].(*types.Var); ok {
			r.values[object] = value
		}
	}
	for _, file := range files {
		atPackageLevel := map[*ast.CallExpr]bool{}
		for _, declaration := range file.Decls {
			if general, ok := declaration.(*ast.GenDecl); ok && general.Tok == token.VAR {
				for _, spec := range general.Specs {
					for _, value := range spec.(*ast.ValueSpec).Values {
						if call, ok := ast.Unparen(value).(*ast.CallExpr); ok {
							atPackageLevel[call] = true
						}
					}
				}
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			name, ok := ast.Unparen(call.Fun).(*ast.Ident)
			if !ok {
				return true
			}
			called := r.pass.TypesInfo.Uses[name]
			kind := ""
			for _, declared := range []string{"declareRoute", "declareRow"} {
				if function := declare[declared]; function != nil && called == function {
					kind = declared
				}
			}
			switch {
			case kind == "":
				return true
			case !atPackageLevel[call]:
				r.unreadable(call.Pos(), fmt.Sprintf("a call of %s that is no package-level variable's value, which the server's registry holds only once the call runs; %s", kind, declaredForm))
			case len(call.Args) != 1:
				r.unreadable(call.Pos(), fmt.Sprintf("a call of %s with %d arguments; %s", kind, len(call.Args), declaredForm))
			default:
				r.declaration(r.pass.Fset.File(file.Pos()).Name(), call, kind == "declareRow")
			}
			return true
		})
	}
	for index := range r.result.Declared {
		r.result.Declared[index].Declaration = &r.result.Table.Declarations[index]
	}
	unmodelled := r.unmodelled()
	for _, name := range []string{"routeDecl", "routeRow"} {
		r.coverFields(name, unmodelled[name])
	}
}

// structOf is the struct type package api declares as name, or nil.
func (r *reader) structOf(name string) *types.Struct {
	declared, ok := r.pass.Pkg.Scope().Lookup(name).(*types.TypeName)
	if !ok {
		return nil
	}
	shape, _ := declared.Type().Underlying().(*types.Struct)
	return shape
}

// unmodelled reads package api's ExemptionFile into the fields of routeDecl and routeRow its rows
// name, by struct. Each fault it finds is unreadable, and a table it cannot read names no field.
func (r *reader) unmodelled() map[string]map[string]bool {
	rows, problem := astread.ReadPackageTable(r.pass, ExemptionFile, exemptionDirective, 3)
	if problem != nil {
		r.unreadable(problem.At, problem.Message)
		return nil
	}
	if len(rows) == 0 {
		return nil
	}
	if table := r.site(rows[0].At); table.Path != strings.TrimPrefix(APIPackage, report.ModulePath+"/")+"/"+ExemptionFile {
		r.unreadable(rows[0].At, fmt.Sprintf("%s must be in package api's own directory", ExemptionFile))
		return nil
	}
	unmodelled := map[string]map[string]bool{}
	seen := map[[2]string]bool{}
	for _, row := range rows {
		name, field := row.Fields[0], row.Fields[1]
		read, known := readFields[name]
		switch {
		case !known:
			r.unreadable(row.At, fmt.Sprintf("a row of %s names %q, which is neither routeDecl nor routeRow", ExemptionFile, name))
			continue
		case slices.Contains(read, field):
			r.unreadable(row.At, fmt.Sprintf("a row of %s names %s's field %s, which the route reader reads: take the row out", ExemptionFile, name, field))
			continue
		case seen[[2]string{name, field}]:
			r.unreadable(row.At, fmt.Sprintf("%s repeats its row for %s's field %s", ExemptionFile, name, field))
			continue
		}
		seen[[2]string{name, field}] = true
		declared := false
		if shape := r.structOf(name); shape != nil {
			for index := range shape.NumFields() {
				declared = declared || shape.Field(index).Name() == field
			}
		}
		if !declared {
			r.unreadable(row.At, fmt.Sprintf("a row of %s names %s's field %s, which package api's %s does not declare: take the row out, or name the field it means",
				ExemptionFile, name, field, name))
			continue
		}
		if unmodelled[name] == nil {
			unmodelled[name] = map[string]bool{}
		}
		unmodelled[name][field] = true
	}
	return unmodelled
}

func (r *reader) coverFields(name string, unmodelled map[string]bool) {
	shape := r.structOf(name)
	if shape == nil {
		return
	}
	for index := range shape.NumFields() {
		field := shape.Field(index)
		if unmodelled[field.Name()] || slices.Contains(readFields[name], field.Name()) {
			continue
		}
		r.unreadable(field.Pos(), fmt.Sprintf("%s's field %s is one the route reader neither reads nor names in %s: "+
			"read it into the declaration where it changes what a rule about routes reads of a route, as NoRequestKey decides whether register keys it, "+
			"or name it in %s with why no such rule depends on it", name, field.Name(), ExemptionFile, ExemptionFile))
	}
}

func (r *reader) unreadable(at token.Pos, why string) {
	r.result.Table.Unreadable = append(r.result.Table.Unreadable, Unread{Site: r.site(at), Why: why, pos: at})
}

func (r *reader) site(at token.Pos) report.Site {
	site, _ := report.SiteOf(r.pass, at)
	return site
}

func (r *reader) literal(call *ast.CallExpr, row bool) *ast.CompositeLit {
	argument := ast.Unparen(call.Args[0])
	if row {
		function, ok := argument.(*ast.FuncLit)
		if !ok || len(function.Body.List) == 0 {
			return nil
		}
		returned, ok := function.Body.List[len(function.Body.List)-1].(*ast.ReturnStmt)
		if !ok || len(returned.Results) != 1 || !returnsOnly(function.Body, returned) {
			return nil
		}
		argument = ast.Unparen(returned.Results[0])
	}
	literal, ok := argument.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	want := "routeDecl"
	if row {
		want = "routeRow"
	}
	if named, ok := r.pass.TypesInfo.TypeOf(literal).(*types.Named); !ok || named.Obj().Pkg() != r.pass.Pkg || named.Obj().Name() != want {
		return nil
	}
	return literal
}

func returnsOnly(body *ast.BlockStmt, last *ast.ReturnStmt) bool {
	only := true
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			only = only && node == last
		case *ast.DeferStmt:
			only = false
		}
		return only
	})
	return only
}

func (r *reader) declaration(file string, call *ast.CallExpr, row bool) {
	literal := r.literal(call, row)
	if literal == nil {
		r.unreadable(call.Pos(), "a declaration whose argument the reader cannot read; "+declaredForm)
		return
	}
	fields, ok := keyed(literal)
	if !ok {
		r.unreadable(call.Pos(), "a declaration whose literal does not name each of its fields; "+declaredForm)
		return
	}
	read := &Declared{Declaration: &Declaration{Site: r.site(call.Pos()), Row: row}, Call: call, File: file, Fields: fields}
	declaration := read.Declaration
	unread := func(field string, at ast.Node, why string) {
		pos := call.Pos()
		if at != nil {
			pos = at.Pos()
		}
		declaration.Unread = append(declaration.Unread, Unread{Site: r.site(pos), Field: field, Why: why, pos: pos})
	}

	if method, ok := fields[FieldMethod]; !ok {
		unread(FieldMethod, nil, "a declaration that names no Method")
	} else if declaration.Method, ok = r.httpMethod(method); !ok {
		unread(FieldMethod, method, "a Method that is no Method constant of net/http")
	}
	if pattern, ok := fields[FieldPattern]; !ok {
		unread(FieldPattern, nil, "a declaration that names no Pattern")
	} else if declaration.Pattern, ok = r.pattern(pattern); !ok {
		unread(FieldPattern, pattern, "a Pattern that is neither a string literal nor a string constant")
	}
	if handler, ok := fields[FieldHandler]; !ok {
		unread(FieldHandler, nil, "a declaration that names no Handler")
	} else if read.Handler = r.handler(handler); read.Handler == nil {
		unread(FieldHandler, handler, "a Handler that is no method of package api, as (*server).name or s.name writes one")
	} else {
		declaration.Handler = read.Handler.FullName()
	}
	if scopes, ok := fields[FieldOAuthScopes]; ok {
		if declaration.Scopes, ok = r.scopes(scopes); !ok {
			unread(FieldOAuthScopes, scopes, "OAuthScopes that are neither a literal of string constants nor a package-level variable holding one")
		}
	}

	var shape routeShape
	if value, ok := fields[FieldShape]; ok {
		if shape, ok = r.shape(value); !ok {
			unread(FieldShape, value, "a Shape that is no routeShape literal naming each field, whose Params and Request hold values of a type that is no interface and whose Multipart is a constant")
		}
	}

	if !row {
		if hook, ok := fields[FieldTestHook]; ok {
			if declaration.TestHook, ok = r.boolean(hook); !ok {
				unread(FieldTestHook, hook, "a TestHook that is no constant")
			}
		}
		read.Query, read.Request, declaration.Multipart = shape.params, shape.request, shape.multipart
	} else {
		if versions, ok := fields[FieldVersions]; ok {
			if declaration.OnlyV2, ok = r.onlyV2(versions); !ok {
				unread(FieldVersions, versions, "Versions that are no constant, or a package api that declares no constant onlyV2 to compare them with")
			}
		}
		if marked, ok := fields[FieldOfINFRA979]; ok {
			if declaration.OfINFRA979, ok = r.boolean(marked); !ok {
				unread(FieldOfINFRA979, marked, "an OfINFRA979 that is no constant")
			}
		}
		if exempt, ok := fields[FieldNoRequestKey]; ok {
			if declaration.NoRequestKey, ok = r.boolean(exempt); !ok {
				unread(FieldNoRequestKey, exempt, "a NoRequestKey that is no constant")
			}
		}
		if query, ok := fields[FieldQuery]; ok {
			if read.Query, ok = r.typeOf(query); !ok {
				unread(FieldQuery, query, "a Query holding a value of an interface type, whose own type the reader cannot tell")
			}
		}
		var body types.Type
		bodyRead := true
		if value, ok := fields[FieldBody]; ok {
			var kind string
			var arms []Arm
			if kind, arms, body, bodyRead = r.body(value); bodyRead {
				declaration.BodyKind, declaration.Arms = kind, arms
			} else {
				unread(FieldBody, value, "a Body that is no requestBody literal naming each field, whose Kind is a constant, whose Type holds a value of a type that is no interface, "+
					"and whose Arms are a map literal, or a package-level variable holding one, of string constants to such values")
			}
		}
		if bodyRead {
			switch declaration.BodyKind {
			case "bodyJSON", "bodyUpload":
				read.Request, declaration.Multipart = body, declaration.BodyKind == "bodyUpload"
			default:
				read.Request, declaration.Multipart = shape.request, shape.multipart
			}
		}
	}
	if read.Query != nil {
		declaration.Query = types.TypeString(read.Query, nil)
	}
	if read.Request != nil {
		declaration.Request = types.TypeString(read.Request, nil)
	}
	r.result.Declared = append(r.result.Declared, *read)
	r.result.Table.Declarations = append(r.result.Table.Declarations, *declaration)
}

type routeShape struct {
	params, request types.Type
	multipart       bool
}

func (r *reader) shape(expression ast.Expr) (shape routeShape, ok bool) {
	literal, ok := ast.Unparen(expression).(*ast.CompositeLit)
	if !ok {
		return shape, false
	}
	fields, ok := keyed(literal)
	if !ok {
		return shape, false
	}
	if params, named := fields["Params"]; named {
		if shape.params, ok = r.typeOf(params); !ok {
			return shape, false
		}
	}
	if request, named := fields["Request"]; named {
		if shape.request, ok = r.typeOf(request); !ok {
			return shape, false
		}
	}
	if multipart, named := fields["Multipart"]; named {
		if shape.multipart, ok = r.boolean(multipart); !ok {
			return shape, false
		}
	}
	return shape, true
}

func keyed(literal *ast.CompositeLit) (map[string]ast.Expr, bool) {
	fields := make(map[string]ast.Expr, len(literal.Elts))
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			return nil, false
		}
		key, ok := pair.Key.(*ast.Ident)
		if !ok {
			return nil, false
		}
		fields[key.Name] = pair.Value
	}
	return fields, true
}

func (r *reader) constantOf(expression ast.Expr) *types.Const {
	switch name := ast.Unparen(expression).(type) {
	case *ast.Ident:
		object, _ := r.pass.TypesInfo.Uses[name].(*types.Const)
		return object
	case *ast.SelectorExpr:
		object, _ := r.pass.TypesInfo.Uses[name.Sel].(*types.Const)
		return object
	}
	return nil
}

func (r *reader) httpMethod(expression ast.Expr) (string, bool) {
	object := r.constantOf(expression)
	if object == nil || object.Pkg() == nil || object.Pkg().Path() != "net/http" || !strings.HasPrefix(object.Name(), "Method") || object.Val().Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(object.Val()), true
}

func (r *reader) pattern(expression ast.Expr) (string, bool) {
	expression = ast.Unparen(expression)
	if literal, ok := expression.(*ast.BasicLit); ok && literal.Kind == token.STRING {
		text, err := strconv.Unquote(literal.Value)
		return text, err == nil
	}
	if object := r.constantOf(expression); object != nil && object.Val().Kind() == constant.String {
		return constant.StringVal(object.Val()), true
	}
	return "", false
}

func (r *reader) handler(expression ast.Expr) *types.Func {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	selection := r.pass.TypesInfo.Selections[selector]
	if selection == nil || (selection.Kind() != types.MethodVal && selection.Kind() != types.MethodExpr) {
		return nil
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok || method.Pkg() != r.pass.Pkg {
		return nil
	}
	return method
}

func (r *reader) boolean(expression ast.Expr) (bool, bool) {
	value := r.pass.TypesInfo.Types[expression].Value
	if value == nil || value.Kind() != constant.Bool {
		return false, false
	}
	return constant.BoolVal(value), true
}

func (r *reader) onlyV2(expression ast.Expr) (bool, bool) {
	value := r.pass.TypesInfo.Types[expression].Value
	if value == nil {
		return false, false
	}
	only, ok := r.pass.Pkg.Scope().Lookup("onlyV2").(*types.Const)
	if !ok {
		return false, false
	}
	return constant.Compare(value, token.EQL, only.Val()), true
}

func (r *reader) typeOf(expression ast.Expr) (types.Type, bool) {
	held := r.pass.TypesInfo.TypeOf(expression)
	switch {
	case held == nil:
		return nil, false
	case types.Identical(held, types.Typ[types.UntypedNil]):
		return nil, true
	case types.IsInterface(held):
		return nil, false
	}
	return held, true
}

func (r *reader) literalValue(expression ast.Expr) (*ast.CompositeLit, bool) {
	expression = ast.Unparen(expression)
	if name, ok := expression.(*ast.Ident); ok {
		if object, ok := r.pass.TypesInfo.Uses[name].(*types.Var); ok {
			expression = ast.Unparen(r.values[object])
		}
	}
	literal, ok := expression.(*ast.CompositeLit)
	return literal, ok
}

func (r *reader) scopes(expression ast.Expr) ([]string, bool) {
	literal, ok := r.literalValue(expression)
	if !ok {
		return nil, false
	}
	scopes := make([]string, 0, len(literal.Elts))
	for _, element := range literal.Elts {
		value := r.pass.TypesInfo.Types[element].Value
		if value == nil || value.Kind() != constant.String {
			return nil, false
		}
		scopes = append(scopes, constant.StringVal(value))
	}
	return scopes, true
}

func (r *reader) body(expression ast.Expr) (kind string, arms []Arm, held types.Type, ok bool) {
	literal, ok := ast.Unparen(expression).(*ast.CompositeLit)
	if !ok {
		return "", nil, nil, false
	}
	fields, ok := keyed(literal)
	if !ok {
		return "", nil, nil, false
	}
	if value, named := fields["Kind"]; named {
		object := r.constantOf(value)
		if object == nil {
			return "", nil, nil, false
		}
		kind = object.Name()
	}
	if value, named := fields["Type"]; named {
		if held, ok = r.typeOf(value); !ok {
			return "", nil, nil, false
		}
	}
	if value, named := fields["Arms"]; named {
		listed, ok := r.literalValue(value)
		if !ok {
			return "", nil, nil, false
		}
		arms = make([]Arm, 0, len(listed.Elts))
		for _, element := range listed.Elts {
			pair, ok := element.(*ast.KeyValueExpr)
			if !ok {
				return "", nil, nil, false
			}
			key := r.pass.TypesInfo.Types[pair.Key].Value
			arm, ok := r.typeOf(pair.Value)
			if key == nil || key.Kind() != constant.String || !ok || arm == nil {
				return "", nil, nil, false
			}
			arms = append(arms, Arm{Value: constant.StringVal(key), Type: types.TypeString(arm, nil)})
		}
		slices.SortFunc(arms, func(a, b Arm) int { return strings.Compare(a.Value, b.Value) })
	}
	return kind, arms, held, true
}
