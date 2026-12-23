// Package routes reads the route table of the Dispatch server's package api
// (internal/dispatch/api) from its route files' declarations, as the code rules about routes read
// it: each `var _ = declareRoute(routeDecl{…})`, a route of /api/v1 or a test hook, and each
// `var _ = declareRow(func(s *server) routeRow { …; return routeRow{…} })`, a routeRow that the
// function's last statement returns, its only return, whatever statements but a defer come
// before it (routes_table.go, routes_versions.go). Of each it reads the method (a constant of
// net/http), the pattern (a literal or a constant, through go/types), the handler, the scopes,
// the versions, the test-hook, INFRA-979 and fence-raise marks, the query and body types, and the
// write class (a routeDecl's WriteClass, a routeRow's Scope). The handler is the method of the
// package its Handler names, or, for a route declared with a Recovery binding, which the server
// serves in place of any Handler, the function that binding's writer factory returns, a method of
// the package or a function literal (Declared). The routes the server mounts with its test hooks
// in, which of them register keys, and which the rules of /api/v2 bind, are derived from them as
// routes(), keyedMethod (request_keys.go) and apiRoute.v2Bound (decode_v2.go) compute them
// (Table.Routes).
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

// The fields of a declaration the reader reads. An Unread names each but Recovery: a Recovery the
// reader cannot read leaves the route's handler unread, so its Unread names Handler.
// FieldWriteClass is routeDecl's name of the write class, and FieldScope routeRow's.
const (
	FieldMethod       = "Method"
	FieldPattern      = "Pattern"
	FieldHandler      = "Handler"
	FieldRecovery     = "Recovery"
	FieldOAuthScopes  = "OAuthScopes"
	FieldTestHook     = "TestHook"
	FieldVersions     = "Versions"
	FieldOfINFRA979   = "OfINFRA979"
	FieldQuery        = "Query"
	FieldBody         = "Body"
	FieldShape        = "Shape"
	FieldNoRequestKey = "NoRequestKey"
	FieldWriteClass   = "WriteClass"
	FieldScope        = "Scope"
	FieldRaisesFence  = "RaisesFence"
)

// readFields is each field of routeDecl and routeRow the reader reads into a declaration.
var readFields = map[string][]string{
	"routeDecl": {FieldMethod, FieldPattern, FieldHandler, FieldRecovery, FieldOAuthScopes, FieldShape, FieldTestHook, FieldWriteClass},
	"routeRow": {FieldMethod, FieldPattern, FieldHandler, FieldRecovery, FieldOAuthScopes, FieldShape, FieldVersions, FieldOfINFRA979, FieldQuery, FieldBody,
		FieldNoRequestKey, FieldScope, FieldRaisesFence},
}

// Unmodelled is each field of routeDecl and routeRow the reader leaves unread, by its struct, with
// why no rule about routes depends on it: none changes a route's method, pattern, handler or
// scopes, the versions that serve it, whether the decoder reads it, its query and body types,
// whether register keys it, its write class, or whether it is the raise of the Legion fence. The
// reader lists as unreadable each field of either struct that it neither reads nor names here, so
// a field that comes to decide one of those, as NoRequestKey decides keyedMethod, is reported by
// every rule about routes until the reader reads it.
var Unmodelled = map[string]map[string]string{
	"routeDecl": {
		"Auth":                "who may call the route, which its handler checks",
		"Description":         "the route's prose",
		"VariesOnAsks":        "that its answer depends on the Dispatch-Asks header",
		"Successor":           "the /api/v2 route its Link header names",
		"ID":                  "what the {id} of its pattern names",
		"Read":                "the read class of a GET route",
		"ResultsScope":        "that a results token may call it",
		"CreatesCredential":   "that a box sign-in with approve cannot call it",
		"ApproveOnly":         "that an approve-only token may call it",
		"ApproveState":        "the state an approve-only token may send its successor",
		"ApproveApprovalAsks": "that an approve-only token may answer an approval request",
		"Sight":               "what a caller that does not see a row the route names reaches, which the sight gate holds and register checks (sightClassRefusals)",
		"Delegation":          "the one text answer operation a delegated token may call on it, and on its successor",
		"DelegationState":     "the one state of a successor with several that a delegated token may send",
		"DelegationRead":      "that a delegated token may call this computation, which stores nothing",
	},
	"routeRow": {
		"Auth":                    "who may call the route, which its handler checks",
		"Description":             "the route's prose",
		"VariesOnAsks":            "that its answer depends on the Dispatch-Asks header",
		"Resource":                "the noun its path names",
		"Kind":                    "what its resource is",
		"Key":                     "the path segments that name one item",
		"TimeFields":              "the time fields a windowed read takes",
		"Position":                "the field a log's after and before read",
		"CrossProject":            "that it reads across projects",
		"Refusals":                "the refusals it answers",
		"List":                    "a list's limit bounds",
		"Authorities":             "the scopes one value of a request needs beside OAuthScopes",
		"CreatesCredential":       "that a box sign-in with approve cannot call it",
		"CreatesCredentialStates": "the states of it a box sign-in with approve cannot call",
		"DelegationRead":          "that a delegated token may call this computation, which stores nothing, at each version that mounts the row",
		"ProjectOf":               "the path object whose project its write belongs to",
		"SessionPath":             "the path value that names the session its write belongs to",
		"IDs":                     "what the {id} of its pattern names",
		"Read":                    "the read class of a GET route",
		"CallerIntrospection":     "that every credential class reaches it",
		"CLI":                     "the commands that call it",
		"NoCommand":               "why no command calls it",
		"DataChecks":              "the checks its handler makes on the data, for clients",
		"BodyLimit":               "the largest body it reads",
		"RefusesClosedOwner":      "that an owner's closed state refuses its upload",
		"Replay":                  "how a repeat of its keyed write is answered",
		"Reread":                  "how a repeat of its keyed write is read again",
		"Resumes":                 "that its keyed write commits its steps one by one",
		"RefuseKey":               "how its keyed write refuses a key",
		"KeyedFor":                "the recovery a body variant of its keyed write selects",
		"AnswerHoldsSecret":       "that its answer carries a credential, which no key keeps",
		"DocumentOwner":           "whose documents its path looks a slug up among",
		"Sight":                   "what a caller that does not see a row the route names reaches, which the sight gate holds and register checks (sightClassRefusals)",
		"ProjectScopedCallers":    "that every caller holds a project-scoped credential, which the route tour reads",
	},
}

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
	// Unreadable is each call of declareRoute or declareRow the reader could not read as a
	// declaration at all, each of the two functions the package does not declare, and each field of
	// routeDecl and routeRow the reader neither reads nor names in Unmodelled.
	Unreadable []Unread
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
	// Site is the declareRoute or declareRow call.
	Site report.Site
	// Row is a routeRow of declareRow; false for a routeDecl of declareRoute.
	Row bool
	// Method is the HTTP method, the value of the net/http constant the declaration names.
	Method string
	// Pattern is the pattern as the declaration writes it: a routeDecl's whole /api/v1 pattern, a
	// routeRow's version-free one ("" for the index at /api/v2 itself).
	Pattern string
	// Handler is the full name (types.Func.FullName) of the package's method that serves the
	// route: the one its Handler names, or the one its Recovery binding's writer factory returns.
	// It is empty where that factory returns a function literal, which HandlerAt names.
	Handler string
	// HandlerAt is the func keyword of the function literal that serves a route whose Recovery
	// binding's writer factory returns one; the zero Site for every other route.
	HandlerAt report.Site
	// RecoverySite is the call of bindRecoveryRoute that a route's Recovery binding makes, which is
	// handed the binding's writer factory, its replay and its refusal; the zero Site for a route
	// declared with no Recovery and for one whose binding the reader cannot read.
	RecoverySite report.Site
	// Scopes are the OAuthScopes the declaration names, in its order.
	Scopes []string
	// TestHook is a routeDecl that the server mounts only with Deps.TestHooksEnabled.
	TestHook bool
	// OfINFRA979 marks a routeRow of the INFRA-979 tree, which neither path decodes.
	OfINFRA979 bool
	// OnlyV2 is a routeRow whose Versions is onlyV2, served at /api/v2 alone.
	OnlyV2 bool
	// NoRequestKey is a routeRow declared with NoRequestKey, which register never keys.
	NoRequestKey bool
	// RaisesFence is a routeRow declared with RaisesFence: the raise of a project's Legion fence,
	// which the fence's first check passes over.
	RaisesFence bool
	// Scope is the write class the declaration names, the value of its writeScope constant: a
	// routeDecl's WriteClass, a routeRow's Scope; "" for none.
	Scope string
	// Query is the type of the struct the route's query keys are declared by, as
	// types.TypeString writes it: a routeDecl's Shape.Params, a routeRow's Query; "" for none.
	Query string
	// BodyKind is the name of the bodyKind constant a routeRow's Body.Kind names; "" where the
	// declaration names none.
	BodyKind string
	// Request is the type of the request body as apiRoute.shape gives it: a routeDecl's
	// Shape.Request, and a routeRow's Body.Type for a bodyJSON or a bodyUpload body and its
	// Shape.Request for any other; "" for none, and for a routeRow whose Body is unread.
	Request string
	// Multipart is what apiRoute.shape says of multipart/form-data: a routeDecl's
	// Shape.Multipart, and for a routeRow whether its body is bodyUpload where it is bodyJSON or
	// bodyUpload, and its Shape.Multipart otherwise; false for a routeRow whose Body is unread.
	Multipart bool
	// Arms are a union body's arms (bodyStateUnion, bodyKindUnion), sorted by the value of the
	// member that picks one; nil for every other body.
	Arms []Arm
	// Unread is each field of the declaration the reader could not read, whose value above is
	// left at its zero.
	Unread []Unread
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

// HandlerName names the function that serves the route in a rule's message: Handler, or "the
// function literal at <HandlerAt>"; empty where the reader could not read it.
func (d *Declaration) HandlerName() string {
	if d.HandlerAt != (report.Site{}) {
		return "the function literal at " + d.HandlerAt.String()
	}
	return d.Handler
}

// Unread is each call of declareRoute or declareRow the reader could not read as a declaration at
// all, each of the two functions the package does not declare and each field of routeDecl and
// routeRow it neither reads nor names in Unmodelled (Table.Unreadable), then each field it could
// not read of each declaration of the table that is one of fields, in the table's order and then
// each declaration's: what a rule that reads those fields reports, never passing a row over.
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
	fmt.Fprintf(&text, "%s %q %s", d.Method, d.Pattern, short(d.HandlerName()))
	for _, mark := range []struct {
		on   bool
		name string
	}{{d.TestHook, "hook"}, {d.OfINFRA979, "979"}, {d.OnlyV2, "onlyV2"}, {d.NoRequestKey, "nokey"}, {d.Multipart, "multipart"}, {d.RaisesFence, "raises"}} {
		if mark.on {
			text.WriteString(" " + mark.name)
		}
	}
	for _, named := range []struct{ name, value string }{{"query", d.Query}, {"body", d.BodyKind}, {"request", d.Request}, {"scope", d.Scope}} {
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

// packagePath is the path of a package as a type or a function's full name writes it, which short
// leaves out.
var packagePath = regexp.MustCompile(`(?:[\w.\-]+/)+`)

// short is name with the directories of each package path left out: "(*api.server).listUsers".
func short(name string) string {
	return packagePath.ReplaceAllString(name, "")
}

// Unread is a declaration, or one field of one, in a form the reader does not know.
type Unread struct {
	// Site is where it is: the field's value, or the call of a declaration read not at all. It is
	// the zero Site for a function of the two the package does not declare.
	Site report.Site
	// Field is the field the reader could not read (FieldMethod and the rest), or "" for a
	// declaration it could not read at all.
	Field string
	// Why says what the reader found and what it knows instead.
	Why string
	// pos is Site as a position of the pass of package api, the one that read the table (Pos).
	// It is unexported because it means nothing in another pass's file set, and a package fact
	// carries no unexported field.
	pos token.Pos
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
	// Method and Pattern are what the server mounts the route at, the whole pattern.
	Method  string
	Pattern string
	// V2 is a route mounted under /api/v2 (apiRoute.Version).
	V2 bool
	// Columns is the mount of a routeRow (apiRoute.columns).
	Columns bool
	// Declaration is the declaration the route is mounted from.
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

// testHookV2Pattern is api's testHookV2Pattern: the /api/v2 path of a hook at pattern,
// /api/v2/_test and the hook's /api/v1 path without /api/v1 and without its /_test segment.
func testHookV2Pattern(pattern string) string {
	rest := strings.TrimPrefix(pattern, "/api/v1")
	rest = strings.Replace(rest, "/_test", "", 1)
	return "/api/v2/_test" + rest
}

// Result is what the reader gives the rules of one pass.
type Result struct {
	// Table is the table the pass sees: on the pass of package api, the one it read; on any other,
	// the one a package it imports carries; nil where none does.
	Table *Table
	// Declared is each declaration of Table with its syntax and what go/types says of it, one per
	// Table.Declarations in its order: on the pass of package api alone.
	Declared []Declared
}

// Declared is one declaration of the pass's own files.
type Declared struct {
	Declaration *Declaration
	// Call is the declareRoute or declareRow call.
	Call *ast.CallExpr
	// File is the name of the file that holds it.
	File string
	// Fields are the fields of its routeDecl or routeRow literal, by name.
	Fields map[string]ast.Expr
	// Handler is the method that serves the route, and Literal the function literal that does
	// where its Recovery binding's writer factory returns one; both nil where the reader could not
	// read it.
	Handler *types.Func
	Literal *ast.FuncLit
	// Query and Request are the types Declaration.Query and Declaration.Request name; nil for
	// none.
	Query   types.Type
	Request types.Type
}

// HandlerPos is where the function that serves the route is declared: its literal's func keyword,
// or its method's name; token.NoPos where the reader could not read it.
func (d *Declared) HandlerPos() token.Pos {
	switch {
	case d.Literal != nil:
		return d.Literal.Pos()
	case d.Handler != nil:
		return d.Handler.Pos()
	}
	return token.NoPos
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != APIPackage {
		return &Result{Table: carried(pass)}, nil
	}
	read := &reader{pass: pass, result: &Result{Table: &Table{}}, values: map[*types.Var]ast.Expr{}, bodies: map[*types.Func]*ast.BlockStmt{}}
	read.table()
	pass.ExportPackageFact(read.result.Table)
	return read.result, nil
}

// carried is the table a package the pass's package imports carries, which the pass carries in
// turn; nil where none does.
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

// reader reads the declarations of the pass of package api.
type reader struct {
	pass   *analysis.Pass
	result *Result
	// values is the value of each package-level variable of the package's non-test files that is
	// declared one name to one value, which a declaration may name for its scopes or its arms.
	values map[*types.Var]ast.Expr
	// bodies is the body of each function and method of the package's non-test files, by its
	// object: what the reader reads a Recovery binding's writer factory from.
	bodies map[*types.Func]*ast.BlockStmt
}

// declaredForm is how a route file writes each kind of declaration, which an Unread of a whole
// declaration names.
const declaredForm = "the reader knows a route as `var _ = declareRoute(routeDecl{…})` and `var _ = declareRow(func(s *server) routeRow { …; return routeRow{…} })`, " +
	"the function's last statement its only return and no statement of it a defer, each literal's fields named"

// table reads every declaration of the pass's non-test files.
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
		for _, declaration := range file.Decls {
			if function, ok := declaration.(*ast.FuncDecl); ok && function.Body != nil {
				if object, ok := r.pass.TypesInfo.Defs[function.Name].(*types.Func); ok {
					r.bodies[object] = function.Body
				}
			}
		}
	}
	for _, file := range files {
		// Each call that is a package-level variable's value is one the package initializes
		// before any of its functions runs; any other call is no declaration the reader knows.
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
			// A call inside this one's argument, such as one in a row's function, is no
			// package-level variable's value, and the walk goes on to list it.
			return true
		})
	}
	// Each Declared points at its own entry of the table, which is whole once every declaration
	// is read.
	for index := range r.result.Declared {
		r.result.Declared[index].Declaration = &r.result.Table.Declarations[index]
	}
	for _, name := range []string{"routeDecl", "routeRow"} {
		r.coverFields(name)
	}
}

// coverFields lists as unreadable each field of the package's struct name that the reader neither
// reads (readFields) nor names in Unmodelled, at the field. A package that declares no such
// struct lists nothing here: its declare function's absence, or its declarations', says so.
func (r *reader) coverFields(name string) {
	declared, ok := r.pass.Pkg.Scope().Lookup(name).(*types.TypeName)
	if !ok {
		return
	}
	shape, ok := declared.Type().Underlying().(*types.Struct)
	if !ok {
		return
	}
	for index := range shape.NumFields() {
		field := shape.Field(index)
		if _, unmodelled := Unmodelled[name][field.Name()]; unmodelled || slices.Contains(readFields[name], field.Name()) {
			continue
		}
		r.unreadable(field.Pos(), fmt.Sprintf("%s's field %s is one the route reader neither reads nor names in routes.Unmodelled: "+
			"read it into the declaration where it changes what a rule about routes reads of a route, as NoRequestKey decides whether register keys it, "+
			"or name it in routes.Unmodelled with why no such rule depends on it", name, field.Name()))
	}
}

// unreadable lists what the reader could not read at all: a declaration, a declare function the
// package lacks, or a field of routeDecl or routeRow it neither reads nor names in Unmodelled.
func (r *reader) unreadable(at token.Pos, why string) {
	r.result.Table.Unreadable = append(r.result.Table.Unreadable, Unread{Site: r.site(at), Why: why, pos: at})
}

// site is at as a report.Site, the zero Site where at is token.NoPos.
func (r *reader) site(at token.Pos) report.Site {
	site, _ := report.SiteOf(r.pass, at)
	return site
}

// literal is the routeDecl or routeRow literal call declares, or nil where call writes it in a
// form the reader does not know.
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

// returnsOnly reports whether last is the only way body's function gives its row: no other return
// and no defer, outside the function literals body holds, whose returns and defers end those
// functions alone. Another return would declare a row the reader never reads whenever the function
// takes it, and a deferred call runs after last, where it can change a named result or recover a
// panic into a zero row.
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

// declaration reads the declaration call makes in file.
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
	// The server serves a route declared with a Recovery binding with what the binding gives,
	// whatever Handler names (routeRow.handler, v1Route).
	recovery, recovered := fields[FieldRecovery]
	handler, handled := fields[FieldHandler]
	switch {
	case recovered:
		var binding *ast.CallExpr
		if read.Handler, read.Literal, binding = r.recovery(recovery); read.Handler == nil && read.Literal == nil {
			unread(FieldHandler, recovery, recoveryForm)
		} else {
			declaration.RecoverySite = r.site(binding.Pos())
		}
	case !handled:
		unread(FieldHandler, nil, "a declaration that names neither a Handler nor a Recovery")
	default:
		if read.Handler = r.handler(handler); read.Handler == nil {
			unread(FieldHandler, handler, "a Handler that is no method of package api, as (*server).name or s.name writes one")
		}
	}
	switch {
	case read.Literal != nil:
		declaration.HandlerAt = r.site(read.Literal.Pos())
	case read.Handler != nil:
		declaration.Handler = read.Handler.FullName()
	}
	if scopes, ok := fields[FieldOAuthScopes]; ok {
		if declaration.Scopes, ok = r.scopes(scopes); !ok {
			unread(FieldOAuthScopes, scopes, "OAuthScopes that are neither a literal of string constants nor a package-level variable holding one")
		}
	}
	scopeField := FieldScope
	if !row {
		scopeField = FieldWriteClass
	}
	if class, ok := fields[scopeField]; ok {
		if declaration.Scope, ok = r.stringConstant(class); !ok {
			unread(scopeField, class, "a "+scopeField+" that is no string constant")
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
		if raises, ok := fields[FieldRaisesFence]; ok {
			if declaration.RaisesFence, ok = r.boolean(raises); !ok {
				unread(FieldRaisesFence, raises, "a RaisesFence that is no constant")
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
		// An unreadable Body leaves what it decides at its zero: its kind, its arms, and the
		// request and multipart its kind picks.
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

// routeShape is what the reader reads of a routeShape: the request it declares.
type routeShape struct {
	params, request types.Type
	multipart       bool
}

// shape reads a routeShape literal, and is false where it cannot.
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

// keyed is each field of literal by its name, and false where an element names no field.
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

// constantOf is the constant expression names, a name or a qualified name, or nil.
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

// httpMethod is the method a Method constant of net/http names.
func (r *reader) httpMethod(expression ast.Expr) (string, bool) {
	object := r.constantOf(expression)
	if object == nil || object.Pkg() == nil || object.Pkg().Path() != "net/http" || !strings.HasPrefix(object.Name(), "Method") || object.Val().Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(object.Val()), true
}

// pattern is the value of a string literal or of a string constant.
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

// handler is the method of the package that a method expression or a method value names, or
// nil.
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

// recoveryForm is why the reader could not read the handler of a route declared with a Recovery
// binding, which an Unread of its Handler gives.
const recoveryForm = "a Recovery the reader cannot read: it knows a Recovery as a call of bindRecoveryRoute, or a function literal whose body is a single return of one, " +
	"either perhaps ending in .onlyWhen(…), whose writer factory, bindRecoveryRoute's second argument, is a function literal or a function or method of package api " +
	"whose body is a single return of a function literal or of a method of package api"

// recovery reads the function a Recovery binding serves its route with: what its writer factory,
// bindRecoveryRoute's second argument, returns, a method of the package or a function literal, and
// the call of bindRecoveryRoute. All are nil where the binding, its factory or what the factory
// returns is in a form the reader does not know (recoveryForm).
func (r *reader) recovery(expression ast.Expr) (*types.Func, *ast.FuncLit, *ast.CallExpr) {
	binding := ast.Unparen(expression)
	if wrapper, ok := binding.(*ast.FuncLit); ok {
		binding = returned(wrapper.Body)
	}
	call, ok := binding.(*ast.CallExpr)
	if !ok {
		return nil, nil, nil
	}
	onlyWhen := r.method("recoveryRoute", "onlyWhen")
	for {
		selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok {
			break
		}
		if onlyWhen == nil || r.function(selector) != onlyWhen {
			return nil, nil, nil
		}
		if call, ok = ast.Unparen(selector.X).(*ast.CallExpr); !ok {
			return nil, nil, nil
		}
	}
	bind, _ := r.pass.Pkg.Scope().Lookup("bindRecoveryRoute").(*types.Func)
	if bind == nil || r.function(call.Fun) != bind || len(call.Args) != 4 {
		return nil, nil, nil
	}
	var body *ast.BlockStmt
	if factory, ok := ast.Unparen(call.Args[1]).(*ast.FuncLit); ok {
		body = factory.Body
	} else if factory := r.function(call.Args[1]); factory != nil {
		body = r.bodies[factory]
	}
	if body == nil {
		return nil, nil, nil
	}
	switch served := returned(body).(type) {
	case nil:
		return nil, nil, nil
	case *ast.FuncLit:
		return nil, served, call
	default:
		if method := r.handler(served); method != nil {
			return method, nil, call
		}
		return nil, nil, nil
	}
}

// returned is the one value the single statement of body returns, without its parentheses; nil
// for a body of any other form.
func returned(body *ast.BlockStmt) ast.Expr {
	if len(body.List) != 1 {
		return nil
	}
	statement, ok := body.List[0].(*ast.ReturnStmt)
	if !ok || len(statement.Results) != 1 {
		return nil
	}
	return ast.Unparen(statement.Results[0])
}

// function is the function or method of the package that expression names: a function by its
// name, instantiated or not, or a method value; nil for any other expression.
func (r *reader) function(expression ast.Expr) *types.Func {
	expression = ast.Unparen(expression)
	switch generic := expression.(type) {
	case *ast.IndexExpr:
		expression = ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		expression = ast.Unparen(generic.X)
	}
	var object types.Object
	switch name := expression.(type) {
	case *ast.Ident:
		object = r.pass.TypesInfo.Uses[name]
	case *ast.SelectorExpr:
		if selection := r.pass.TypesInfo.Selections[name]; selection != nil && selection.Kind() == types.MethodVal {
			object = selection.Obj()
		}
	}
	function, ok := object.(*types.Func)
	if !ok || function.Pkg() != r.pass.Pkg {
		return nil
	}
	return function.Origin()
}

// method is the method name of the package's type typeName, nil where the package declares no
// such type or the type no such method.
func (r *reader) method(typeName, name string) *types.Func {
	declared, ok := r.pass.Pkg.Scope().Lookup(typeName).(*types.TypeName)
	if !ok {
		return nil
	}
	object, _, _ := types.LookupFieldOrMethod(declared.Type(), true, r.pass.Pkg, name)
	method, _ := object.(*types.Func)
	return method
}

// stringConstant is the value of a string constant expression, a typed one's included.
func (r *reader) stringConstant(expression ast.Expr) (string, bool) {
	value := r.pass.TypesInfo.Types[expression].Value
	if value == nil || value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(value), true
}

// boolean is the value of a boolean constant expression.
func (r *reader) boolean(expression ast.Expr) (bool, bool) {
	value := r.pass.TypesInfo.Types[expression].Value
	if value == nil || value.Kind() != constant.Bool {
		return false, false
	}
	return constant.BoolVal(value), true
}

// onlyV2 is whether a constant Versions is the package's onlyV2; false where Versions is no
// constant or the package declares no constant onlyV2 to compare it with.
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

// typeOf is the type of the value expression holds, nil for the literal nil, and false where its
// type is an interface, whose value's own type the reader cannot tell.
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

// literalValue is expression as a composite literal: itself, or the value of the package-level
// variable it names.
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

// scopes is the string constants of a scope set: a literal, or a package-level variable holding
// one.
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

// body reads a routeRow's Body: the name of the bodyKind constant its Kind names, its arms, and
// the type its Type holds; ok is false where it cannot read one of them.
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
