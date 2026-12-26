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
	"go/token"
	"go/types"
	"iter"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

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

// Unmodelled is each field of routeDecl and routeRow the reader leaves unread, by its struct, with
// why no rule about routes depends on it: none changes a route's method, pattern, handler or
// scopes, the versions that serve it, whether the decoder reads it, its query and body types, or
// whether register keys it. The reader lists as unreadable each field of either struct that it
// neither reads nor names here, so a field that comes to decide one of those, as NoRequestKey
// decides keyedMethod, is reported by every rule about routes until the reader reads it.
var Unmodelled = map[string]map[string]string{
	"routeDecl": {
		"Auth":                  "who may call the route, which its handler checks",
		"OAuthAlternative":      "the rule a credential may meet instead of OAuthScopes (controllerRule), which gateRouteScopes applies",
		"Description":           "the route's prose",
		"VariesOnAsks":          "that its answer depends on the Dispatch-Asks header",
		"Successor":             "the /api/v2 route its Link header names",
		"WriteClass":            "the write class the project check reads",
		"ID":                    "what the {id} of its pattern names",
		"HidesRow":              "its answer to an id no row has, which its handler gives a row its caller may not read",
		"Reread":                "how a repeat of its keyed write is read again",
		"Read":                  "the read class of a GET route",
		"ResultsScope":          "that a results token may call it",
		"DeploysScope":          "that a deploy-only token may call it, which the limited-token gate checks",
		"CreatesCredential":     "that a box sign-in with approve cannot call it",
		"ApproveOnly":           "that an approve-only token may call it",
		"ApproveState":          "the state an approve-only token may send its successor",
		"ApproveApprovalAsks":   "that an approve-only token may answer an approval request",
		"WritesContent":         "that it writes a document's content, which the delete-count check and its tests read",
		"Sight":                 "what a caller that does not see a row the route names reaches, which the sight gate holds and register checks (sightClassRefusals)",
		"ResolvesQueryIDPrefix": "that its handler answers a short id its query names, which two items or more carry, 409 ID_AMBIGUOUS",
		"Delegation":            "the one text answer operation a delegated token may call on it, and on its successor",
		"DelegationState":       "the one state of a successor with several that a delegated token may send",
		"DelegationRead":        "that a delegated token may call this computation, which stores nothing",
	},
	"routeRow": {
		"Auth":                    "who may call the route, which its handler checks",
		"OAuthAlternative":        "the rule a credential may meet instead of OAuthScopes (controllerRule), which gateRouteScopes applies",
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
		"Scope":                   "the write class the project check reads",
		"ProjectOf":               "the path object whose project its write belongs to",
		"SessionPath":             "the path value that names the session its write belongs to",
		"NoSession":               "that the decoder refuses the implicit session query key and OpenAPI omits it; querykeys exempts the key independently of the route's query type",
		"IDs":                     "what the {id} of its pattern names",
		"HidesRow":                "its answer to an id no row has, which its handler gives a row its caller may not read",
		"Read":                    "the read class of a GET route",
		"CallerIntrospection":     "that every credential class reaches it",
		"DeploysScope":            "that a deploy-only token may call it, which the limited-token gate checks",
		"CLI":                     "the commands that call it",
		"NoCommand":               "why no command calls it",
		"DataChecks":              "the checks its handler makes on the data, for clients",
		"BodyLimit":               "the largest body it reads",
		"RefusesClosedOwner":      "that an owner's closed state refuses its upload",
		"AuthorizeRequestKey":     "the caller and request checks before the route judges a key",
		"AuthorizeStoredSuccess":  "the visibility check before releasing a kept keyed success",
		"Replay":                  "how a repeat of its keyed write is answered",
		"Reread":                  "how a repeat of its keyed write is read again",
		"Resumes":                 "that its keyed write commits its steps one by one",
		"RefuseKey":               "how its keyed write refuses a key",
		"KeyedFor":                "the recovery a body variant of its keyed write selects",
		"AnswerHoldsSecret":       "that its answer carries a credential, which no key keeps",
		"DocumentOwner":           "whose documents its path looks a slug up among",
		"WritesContent":           "that it writes a document's content, which the delete-count check and its tests read",
		"Sight":                   "what a caller that does not see a row the route names reaches, which the sight gate holds and register checks (sightClassRefusals)",
		"AdminsReach":             "that an administrator reaches whatever project its path names, which the sight gate holds and register checks (sightClassRefusals)",
		"AccessAccountsReach":     "that an access account reaches whatever project its path names, which the sight gate holds and register checks (sightClassRefusals)",
		"PrivacyStoresReach":      "that a listed store reaches the project its path names, which the sight gate holds and register checks (sightClassRefusals)",
		"ProjectScopedCallers":    "that every caller holds a project-scoped credential, which the route tour reads",
	},
}

// Analyzer reads the route table of package api, and carries it to every package that imports
// one carrying it.
var Analyzer = &analysis.Analyzer{
	Name:       "routes",
	Doc:        "reads the route table of package internal/dispatch/api from its route files' declarations for the code rules about routes; it holds no rule and reports nothing",
	Run:        run,
	FactTypes:  []analysis.Fact{new(Table), new(GoingBindings)},
	ResultType: reflect.TypeFor[*Result](),
}

// Table is the route table of package api: every declaration of its non-test files, in the order
// of the pass's files and of each file's source. It is the package fact the pass of api exports,
// and the pass of each package that imports a package carrying it carries it in turn.
type Table struct {
	Declarations []Declaration
	Unreadable   []Unread
	Judges       []string
	JudgeUnread  bool
	Bound        []string
	BoundUnread  bool
	Bindings     *GoingBindings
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
	Declaration  *Declaration
	Call         *ast.CallExpr
	File         string
	Fields       map[string]ast.Expr
	Handler      *types.Func
	Query        types.Type
	Request      types.Type
	Alternatives Alternatives
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() == GoingPackage {
		rows, faults := ReadGoingBindings(pass)
		fact := &GoingBindings{Rows: rows, Faults: faults}
		for index := range fact.Rows {
			fact.Rows[index].Site, _ = report.SiteOf(pass, fact.Rows[index].At)
			fact.Rows[index].At = token.NoPos
		}
		for index := range fact.Faults {
			fact.Faults[index].Site, _ = report.SiteOf(pass, fact.Faults[index].At)
			fact.Faults[index].At = token.NoPos
		}
		pass.ExportPackageFact(fact)
		return &Result{}, nil
	}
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
