package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/token"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/routefile"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWholeDurationUnits(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		duration  time.Duration
		want      int
		wantPanic bool
	}{
		{name: "whole minutes", duration: 2 * time.Minute, want: 2},
		{name: "fractional minutes", duration: 90 * time.Second, wantPanic: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if tt.wantPanic {
				defer func() {
					if recover() == nil {
						t.Error("wholeDurationUnits did not panic for a fractional unit")
					}
				}()
			}
			if got := wholeDurationUnits(tt.duration, time.Minute); !tt.wantPanic && got != tt.want {
				t.Errorf("wholeDurationUnits(%s, %s) = %d, want %d", tt.duration, time.Minute, got, tt.want)
			}
		})
	}
}

func TestRouteIndexListsEveryRouteSortedByPathThenMethod(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	Register(mux, t.Context(), Deps{AgentTokens: sharedAgentTokens(t, "agent-token")})

	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	index := decodeBody[routeIndex](t, response)
	if index.Docs != "skills/using-dispatch/SKILL.md" {
		t.Fatalf("docs = %q", index.Docs)
	}
	if !sort.SliceIsSorted(index.Routes, func(left, right int) bool {
		if index.Routes[left].Path != index.Routes[right].Path {
			return index.Routes[left].Path < index.Routes[right].Path
		}
		return index.Routes[left].Method < index.Routes[right].Method
	}) {
		t.Fatalf("routes are not sorted by path then method: %+v", index.Routes)
	}
	found := false
	for _, entry := range index.Routes {
		if entry.Method == http.MethodGet && entry.Path == "/api/v1/issues/{key}" {
			found = true
			if entry.Auth != "any" {
				t.Fatalf("GET /api/v1/issues/{key} auth = %q, want any", entry.Auth)
			}
			if entry.Description == "" {
				t.Fatal("GET /api/v1/issues/{key} has no description")
			}
		}
	}
	if !found {
		t.Fatalf("GET /api/v1/issues/{key} missing from the index: %+v", index.Routes)
	}
	// GET /api/v1 lists the routes /api/v1 serves.
	if served := servedAt(apiV1, (&server{}).routes()); len(index.Routes) != len(served) {
		t.Fatalf("index lists %d routes, /api/v1 serves %d", len(index.Routes), len(served))
	}

}

// WriteRouteIndex is what `envoy-dispatch routes` prints and the docs site's API reference is
// generated from: every route of one version, as GET /api/v1 or GET /api/v2 serves it, and no test
// hook. Each index lists its own version's routes alone, and GET /api/v2 answers them all on one
// page.
func TestWriteRouteIndexCarriesEveryRouteTheTableHas(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	Register(mux, t.Context(), Deps{AgentTokens: sharedAgentTokens(t, "agent-token")})
	for _, version := range []apiVersion{apiV1, apiV2} {
		prefix := versionPrefix(version)
		t.Run(prefix, func(t *testing.T) {
			var output bytes.Buffer
			if err := WriteRouteIndex(&output, int(version)); err != nil {
				t.Fatal(err)
			}
			type printedEntry struct {
				Method      string `json:"method"`
				Path        string `json:"path"`
				Auth        string `json:"auth"`
				Description string `json:"description"`
			}
			var printed struct {
				Routes []printedEntry `json:"routes"`
				Items  []printedEntry `json:"items"`
				Total  int            `json:"total"`
				Limit  int            `json:"limit"`
				Offset int            `json:"offset"`
			}
			if err := json.Unmarshal(output.Bytes(), &printed); err != nil {
				t.Fatalf("decode %q: %v", output.String(), err)
			}
			entries := printed.Routes
			if version == apiV2 {
				entries = printed.Items
				if printed.Routes != nil || printed.Total != len(entries) || printed.Limit != len(entries) || printed.Offset != 0 {
					t.Errorf("GET /api/v2 answers routes %v, total %d, limit %d, offset %d over %d items; want every route on one page",
						printed.Routes, printed.Total, printed.Limit, printed.Offset, len(entries))
				}
			}
			table := servedAt(version, (&server{}).routes())
			if len(entries) != len(table) {
				t.Fatalf("printed %d routes, %s serves %d", len(entries), prefix, len(table))
			}
			byKey := make(map[string]printedEntry, len(entries))
			for _, entry := range entries {
				byKey[entry.Method+" "+entry.Path] = entry
			}
			for _, route := range table {
				entry, ok := byKey[route.Method+" "+route.Pattern]
				if !ok {
					t.Errorf("%s %s missing from the printed index", route.Method, route.Pattern)
					continue
				}
				if entry.Auth != route.Caller.auth() || entry.Description != route.Description {
					t.Errorf("%s %s printed as auth %q, description %q; the table says %q, %q", route.Method, route.Pattern, entry.Auth, entry.Description, route.Caller.auth(), route.Description)
				}
			}
			for _, entry := range entries {
				if strings.Contains(entry.Path, "/_test") {
					t.Errorf("printed index carries test hook %s %s", entry.Method, entry.Path)
				}
				if entry.Path != prefix && !strings.HasPrefix(entry.Path, prefix+"/") {
					t.Errorf("the %s index lists %s %s", prefix, entry.Method, entry.Path)
				}
			}

			response := httptest.NewRecorder()
			mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, prefix, nil))
			if served := response.Body.String(); served != output.String() {
				t.Fatalf("printed index differs from GET %s:\nprinted %s\nserved  %s", prefix, output.String(), served)
			}
		})
	}
	if err := WriteRouteIndex(io.Discard, 3); err == nil {
		t.Error("WriteRouteIndex printed an index of version 3, which the API does not have")
	}
}

// The table is the registration: every row is mounted, every row is described, and no row is
// listed twice.
//
// No count is pinned. A count is one number two branches cannot both be right about: a branch
// that adds a route updates it, and the base that added one first then makes that branch's
// merge red for a reason that is not the branch's change
// (docs/solutions/github/a-base-gate-arrives-in-the-merge-and-the-job-your-branch-alone-adds-is-the-line-it-refuses-pr2517.md:63-67
// records that failure: "routes() has 147 rows, want 146: the base had added a route"). A route
// added or removed is a file added or removed, which a diff shows by its name, and two branches
// that each add one merge two new files.
func TestRoutesTablePinsEveryRegisteredRoute(t *testing.T) {
	t.Parallel()
	routes := (&server{}).routes()
	seen := make(map[string]struct{}, len(routes))
	for _, route := range routes {
		key := route.Method + " " + route.Pattern
		if _, duplicate := seen[key]; duplicate {
			t.Fatalf("route %q listed twice", key)
		}
		seen[key] = struct{}{}
		if route.Description == "" {
			t.Fatalf("route %q has no description", key)
		}
		if route.Handler == nil {
			t.Fatalf("route %q has no handler", key)
		}
		if refused := callerRuleRefusals([]apiRoute{route}, nil); len(refused) > 0 {
			t.Fatalf("route %q has a caller rule register cannot mount: %s", key, strings.Join(refused, "; "))
		}
	}
	// The table with the test hooks is this one and the hooks, each by name at its /api/v1 path
	// and at its /api/v2/_test path, so a table that loses one row and gains another fails naming
	// both, where a count of its rows would pass.
	hooked := map[string]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		hooked[route.Method+" "+route.Pattern] = true
	}
	want := slices.Concat(slices.Collect(maps.Keys(seen)), testHookNamesAt(apiV1), testHookNamesAt(apiV2))
	requireRouteNames(t, "the table mounted with Deps.TestHooksEnabled", hooked, want)
}

// requireRouteNames fails t naming each route of want that got, the routes what names, does not
// hold, and each route got holds that want does not, so a set that loses one route and gains
// another fails naming both.
func requireRouteNames(t *testing.T, what string, got map[string]bool, want []string) {
	t.Helper()
	wanted := make(map[string]bool, len(want))
	for _, name := range want {
		wanted[name] = true
		if !got[name] {
			t.Errorf("%s: no %s", what, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if !wanted[name] {
			t.Errorf("%s: %s, which the list does not name", what, name)
		}
	}
}

// duplicateRoutes names, sorted, every "<method> <pattern>" that more than one of routes
// declares. Each route has one file, so a second declaration of one is a file copied and left
// unchanged, or two changes that each added the route under a name of their own; either way the
// table would hold two rows of one route, and ServeMux refuses the second. The walk is a test's:
// the file-name rule is what stops the second declaration from being written
// (TestEachRouteIsDeclaredInTheFileItsNameNames), and this is what fails where one was.
func duplicateRoutes(routes []routeDecl) []string {
	seen := make(map[string]int, len(routes))
	for _, route := range routes {
		seen[route.Method+" "+route.Pattern]++
	}
	var duplicates []string
	for name, count := range seen {
		if count > 1 {
			duplicates = append(duplicates, fmt.Sprintf("%s is declared %d times", name, count))
		}
	}
	sort.Strings(duplicates)
	return duplicates
}

// No route is declared twice: a route file copied and left unchanged, or two branches that each
// added one route under a file name of their own, would leave two declarations of one method and
// pattern, which merge with no conflict since they are two files. The walk is over the registry
// itself, test hooks included, because routes() and the index each hold whatever the registry
// holds. The sub-test is the negative control: the same walk over the registry with one
// declaration planted a second time names it, and names nothing else.
func TestNoRouteIsDeclaredTwice(t *testing.T) {
	t.Parallel()
	if len(routeRegistry) == 0 {
		t.Fatal("the registry holds no route, so this walk read nothing")
	}
	if duplicates := duplicateRoutes(routeRegistry); len(duplicates) > 0 {
		t.Fatalf("routes declared more than once:\n%s", strings.Join(duplicates, "\n"))
	}

	t.Run("a route declared a second time fails this walk", func(t *testing.T) {
		planted, declared := declaredRoute("POST /api/v1/issues/{key}/comments")
		if !declared {
			t.Fatal("no route declares POST /api/v1/issues/{key}/comments")
		}
		planted.Description = "a second declaration, written in another file"
		duplicates := duplicateRoutes(append(slices.Clone(routeRegistry), planted))
		want := []string{"POST /api/v1/issues/{key}/comments is declared 2 times"}
		if !slices.Equal(duplicates, want) {
			t.Fatalf("the walk answered %q, want %q", duplicates, want)
		}
	})
}

// Each route is declared in the file routefile.Name gives its method and pattern, and that file
// declares that route alone. The name is what makes two branches that add one route meet as one
// file added twice, which git refuses to merge, rather than as two files that merge cleanly and
// leave the route declared twice. The walk reads the package's own source, so a file whose name
// nobody held to the rule fails here rather than at a merge.
func TestEachRouteIsDeclaredInTheFileItsNameNames(t *testing.T) {
	t.Parallel()
	declaredIn := map[string][]string{}
	for _, file := range goFilesOfThisPackage(t) {
		name := filepath.Base(file)
		if !routefile.Is(name) {
			continue
		}
		for _, route := range routesDeclaredIn(t, file) {
			declaredIn[name] = append(declaredIn[name], route)
		}
	}
	wantFiles := len(routeRegistry) + len(rowRegistry)
	if len(declaredIn) != wantFiles {
		t.Fatalf("%d route files declare routes and the registries hold %d", len(declaredIn), wantFiles)
	}
	check := func(method, pattern string) {
		want, err := routefile.Name(method, pattern)
		if err != nil {
			t.Errorf("%s %s: %v", method, pattern, err)
			return
		}
		declared := declaredIn[want]
		if len(declared) != 1 || declared[0] != method+" "+pattern {
			t.Errorf("%s %s is declared in %v, want %s alone", method, pattern, declared, want)
		}
	}
	for _, route := range routeRegistry {
		check(route.Method, route.Pattern)
	}
	for _, row := range (&server{}).routeRows() {
		check(row.Method, "/api/v2"+row.Pattern)
	}
}

// routesDeclaredIn is every "<method> <pattern>" a file of this package declares, read from its
// source: the Method and Pattern of each declareRoute(routeDecl{...}) it holds, and the Method
// and "/api/v2"+Pattern of each routeRow literal inside a declareRow(...) call it holds.
func routesDeclaredIn(t *testing.T, file string) []string {
	t.Helper()
	var routes []string
	ast.Inspect(parseAPIFile(t, file), func(node ast.Node) bool {
		call, isCall := node.(*ast.CallExpr)
		if !isCall || len(call.Args) != 1 {
			return true
		}
		fun, named := call.Fun.(*ast.Ident)
		if !named {
			return true
		}
		switch fun.Name {
		case "declareRoute":
			literal, isLiteral := call.Args[0].(*ast.CompositeLit)
			if !isLiteral {
				return true
			}
			method, pattern, hasPattern := routeLiteralMethodPattern(t, file, literal)
			if method != "" && hasPattern && pattern != "" {
				routes = append(routes, method+" "+pattern)
			}
			return false
		case "declareRow":
			ast.Inspect(call.Args[0], func(inner ast.Node) bool {
				literal, isLiteral := inner.(*ast.CompositeLit)
				if !isLiteral {
					return true
				}
				kind, ok := literal.Type.(*ast.Ident)
				if !ok || kind.Name != "routeRow" {
					return true
				}
				method, pattern, hasPattern := routeLiteralMethodPattern(t, file, literal)
				if method != "" && hasPattern {
					routes = append(routes, method+" /api/v2"+pattern)
				}
				return false
			})
			return false
		}
		return true
	})
	return routes
}

// routeLiteralMethodPattern reads the Method and Pattern fields of a routeDecl or routeRow
// composite literal in file.
func routeLiteralMethodPattern(t *testing.T, file string, literal *ast.CompositeLit) (method, pattern string, hasPattern bool) {
	t.Helper()
	for _, element := range literal.Elts {
		pair, keyed := element.(*ast.KeyValueExpr)
		if !keyed {
			continue
		}
		key, named := pair.Key.(*ast.Ident)
		if !named {
			continue
		}
		switch key.Name {
		case "Method":
			selector, isSelector := pair.Value.(*ast.SelectorExpr)
			if !isSelector {
				t.Fatalf("%s: its Method is no http.Method constant", file)
			}
			method = strings.ToUpper(strings.TrimPrefix(selector.Sel.Name, "Method"))
		case "Pattern":
			switch value := pair.Value.(type) {
			case *ast.BasicLit:
				unquoted, err := strconv.Unquote(value.Value)
				if err != nil {
					t.Fatalf("%s: %v", file, err)
				}
				pattern = unquoted
				hasPattern = true
			case *ast.Ident:
				// A pattern another file declares a constant for, such as goingCataloguePath.
				pattern = patternOfConstant(t, value.Name)
				hasPattern = true
			default:
				t.Fatalf("%s: its Pattern is neither a string nor a constant", file)
			}
		}
	}
	return method, pattern, hasPattern
}

// patternOfConstant is the value of a package-level string constant a route's Pattern names.
func patternOfConstant(t *testing.T, name string) string {
	t.Helper()
	for _, file := range goFilesOfThisPackage(t) {
		for _, declared := range parseAPIFile(t, file).Decls {
			general, isGeneral := declared.(*ast.GenDecl)
			if !isGeneral || general.Tok != token.CONST {
				continue
			}
			for _, spec := range general.Specs {
				value := spec.(*ast.ValueSpec)
				for index, ident := range value.Names {
					if ident.Name != name || index >= len(value.Values) {
						continue
					}
					literal, isLiteral := value.Values[index].(*ast.BasicLit)
					if !isLiteral {
						t.Fatalf("the constant %s is no string literal", name)
					}
					unquoted, err := strconv.Unquote(literal.Value)
					if err != nil {
						t.Fatal(err)
					}
					return unquoted
				}
			}
		}
	}
	t.Fatalf("no file of this package declares the constant %s", name)
	return ""
}

// POST /api/v1/projects's description names the body's fields as its body clause lists them,
// {key, name, default_assignee} (createProjectInput's JSON fields but actor, which it names
// apart), and the code the route refuses a login nobody has signed in with, ASSIGNEE_NOT_ALLOWED.
// default_assignee stands four times in the description, so it is held in the body clause's
// form, which only that clause writes. This is a test of its own because the two route tests
// above read every description and assert no word of one: the index test reads one description
// alone and the pin only holds each row to having one.
func TestTheProjectCreateRouteNamesItsDefaultAssigneeFieldAndRefusal(t *testing.T) {
	t.Parallel()
	var description string
	mounted := false
	for _, route := range (&server{}).routes() {
		if route.Method == http.MethodPost && route.Pattern == "/api/v1/projects" {
			description, mounted = route.Description, true
		}
	}
	if !mounted {
		t.Fatal("the table mounts no POST /api/v1/projects")
	}
	for _, name := range []string{"{key, name, default_assignee}", "ASSIGNEE_NOT_ALLOWED"} {
		if !strings.Contains(description, name) {
			t.Errorf("POST /api/v1/projects does not name %q: %s", name, description)
		}
	}
}

// The Inbox route's description states the rule the person a question reaches is resolved by —
// the explicit recipient, then the issue's assignee, then the project's default assignee —
// and that the read filters by no caller unless it asks for the caller's own (R10.1 of
// dispatch://INFRA-2946/spec), at GET /api/v1/inbox and at GET /api/v2/asks alike; the /api/v1
// descriptions of the default assignee's create, list and write state their side of the rule; and
// none of the descriptions the rule narrowed says what the rule makes false. This is a test of
// its own because the two route tests above read every description and assert no word of one: the
// index test reads one description alone and the pin only holds each row to having one.
func TestTheInboxRouteDescriptionStatesTheRule(t *testing.T) {
	t.Parallel()
	descriptions := map[string]string{}
	for _, route := range (&server{}).routes() {
		descriptions[route.Method+" "+route.Pattern] = route.Description
	}
	for _, want := range []struct{ route, says string }{
		// The steps, in the order the read resolves them.
		{"GET /api/v1/inbox", "named at creation"},
		{"GET /api/v1/inbox", "handed to"},
		{"GET /api/v1/inbox", "the issue's assignee"},
		{"GET /api/v1/inbox", "the project's default assignee"},
		{"GET /api/v2/asks", "named at creation"},
		{"GET /api/v2/asks", "handed to"},
		{"GET /api/v2/asks", "the issue's assignee"},
		{"GET /api/v2/asks", "the project's default assignee"},
		// With no filter the read lists an open ask, whoever it waits on.
		{"GET /api/v1/inbox", "filters by no caller unless ?assignee=me"},
		{"GET /api/v2/asks", "with no filter, every open ask of every project the caller reads, whoever it waits on"},
		// A create names the person, and says what happens when it names nobody.
		{"POST /api/v1/projects", "default_assignee"},
		{"POST /api/v1/projects", "ASSIGNEE_NOT_ALLOWED"},
		// The settings list holds every project, not only the ones that named somebody.
		{"GET /api/v1/settings/project-default-assignees", "every project"},
		// The write moves a default and refuses to clear it.
		{"PUT /api/v1/projects/{key}/default-assignee", "cannot be cleared"},
	} {
		description, mounted := descriptions[want.route]
		if !mounted {
			t.Fatalf("the table mounts no %s", want.route)
		}
		if !strings.Contains(description, want.says) {
			t.Errorf("%s does not say %q: %s", want.route, want.says, description)
		}
	}
	for _, stale := range []struct{ route, says string }{
		// A null no longer clears a default, so the write's description cannot offer one.
		{"PUT /api/v1/projects/{key}/default-assignee", "null to clear"},
		// Every project names a default, so the list leaves none out.
		{"GET /api/v1/settings/project-default-assignees", "that names a default assignee"},
		// The default create chain's last step lands unless unassigned was requested.
		{"POST /api/v1/issues", "still names a person who has signed in"},
		// The inbox resolves steps and stops at none of them.
		{"GET /api/v1/inbox", "until somebody hands it on"},
		{"GET /api/v1/inbox", "the person it was handed to"},
		{"GET /api/v2/asks", "the person it was handed to"},
		// Neither read lists only the asks waiting on the caller unless it is asked to.
		{"GET /api/v1/inbox", "waiting on the caller"},
		{"GET /api/v2/asks", "waiting on the caller"},
	} {
		description, mounted := descriptions[stale.route]
		if !mounted {
			t.Fatalf("the table mounts no %s", stale.route)
		}
		if strings.Contains(description, stale.says) {
			t.Errorf("%s says %q, which the three-step rule makes false: %s", stale.route, stale.says, description)
		}
	}
}

// TestEveryIDRouteIsNamed: every route whose pattern carries {id} or {block_id} says in its ID
// what that id names — a kind whose prefix is resolved into it and the 404 that route answers for
// an id it does not hold, or a reason it resolves none — and no route whose pattern carries no id
// states one. The sub-tests are the negative control, as TestEveryMutatingRouteIsClassed's are:
// the same walk over a fixture holding a route that states no ID, one that resolves nothing and
// says why not at once, one that resolves an id without naming that 404, and one that states an
// ID with no id to name, fails on each.
func TestEveryIDRouteIsNamed(t *testing.T) {
	t.Parallel()
	routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	if undecided := undecidedIDRoutes(routes); len(undecided) > 0 {
		t.Fatalf("%d route(s) whose id the prefix layer cannot decide:\n%s", len(undecided), strings.Join(undecided, "\n"))
	}
	withID := func(pattern string, entry *idRoute) apiRoute {
		return apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: pattern, Caller: callerRule{Kind: callerSignedIn}, IDs: entry}}
	}

	t.Run("a route that states no ID fails this walk", func(t *testing.T) {
		undecided := undecidedIDRoutes([]apiRoute{withID("/api/v1/widgets", nil), withID("/api/v1/widgets/{id}", nil)})
		if len(undecided) != 1 || !strings.HasPrefix(undecided[0], "GET /api/v1/widgets/{id}:") {
			t.Fatalf("the walk answered %q, want the unnamed id route named and the other left alone", undecided)
		}
	})

	t.Run("a row that resolves nothing and gives no reason fails it too", func(t *testing.T) {
		undecided := undecidedIDRoutes([]apiRoute{withID("/api/v1/widgets/{block_id}", &idRoute{})})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "gives no reason") {
			t.Fatalf("the walk answered %q, want the reasonless row named", undecided)
		}
	})

	t.Run("a row that resolves a kind and gives a reason fails it too", func(t *testing.T) {
		undecided := undecidedIDRoutes([]apiRoute{
			withID("/api/v1/widgets/{id}", &idRoute{Kind: "ask", NotFound: apicode.NotFound, Reason: "and also not"}),
		})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "a reason not to") {
			t.Fatalf("the walk answered %q, want the contradictory row named", undecided)
		}
	})

	t.Run("a row that resolves an id and names no 404 of its own fails it too", func(t *testing.T) {
		undecided := undecidedIDRoutes([]apiRoute{withID("/api/v1/widgets/{id}", &idRoute{Kind: "ask"})})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "what 404 the route answers") {
			t.Fatalf("the walk answered %q, want the row with no not-found answer named", undecided)
		}
	})

	t.Run("a row that resolves a block and names no 404 for it fails it too", func(t *testing.T) {
		undecided := undecidedIDRoutes([]apiRoute{
			withID("/api/v1/widgets/{id}/blocks/{block_id}", &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound, Blocks: true}),
		})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "the document does not hold") {
			t.Fatalf("the walk answered %q, want the row with no block not-found answer named", undecided)
		}
	})

	t.Run("a route with no id that states an ID fails it too", func(t *testing.T) {
		undecided := undecidedIDRoutes([]apiRoute{withID("/api/v1/widgets", &idRoute{Reason: "a widget id"})})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "its pattern carries no id") {
			t.Fatalf("the walk answered %q, want the route with no id to name named", undecided)
		}
	})

	t.Run("every row names a kind the prefix resolver reads and a 404 that is one", func(t *testing.T) {
		for _, route := range routes {
			if route.IDs == nil {
				continue
			}
			name, entry := route.Method+" "+route.Pattern, *route.IDs
			switch entry.Kind {
			case "", "ask", "comment", "message", "artifact":
			default:
				t.Errorf("%s states the kind %q, which refs.ResolvePrefix does not read", name, entry.Kind)
			}
			if entry.WithinIssue && !strings.Contains(name, "{key}") {
				t.Errorf("%s looks within the issue its pattern names, and it names none", name)
			}
			if entry.Blocks && !strings.Contains(name, "{block_id}") {
				t.Errorf("%s reads a block, and its pattern carries no {block_id}", name)
			}
			// A {block_id} under a document's {id} is a block of that document, which the prefix
			// layer resolves within it. A route whose path names no document, such as an issue's
			// decision under {key}, gives its reason (the walk above).
			if strings.Contains(name, "{block_id}") && strings.Contains(name, "{id}") && !entry.Blocks {
				t.Errorf("%s leaves its {block_id} unresolved", name)
			}
			for column, code := range map[string]apicode.Code{"NotFound": entry.NotFound, "BlockNotFound": entry.BlockNotFound} {
				if spelled, _, _ := codePair(route.Version, code); !code.IsZero() && !strings.HasSuffix(spelled, "NOT_FOUND") {
					t.Errorf("%s states the %s code %q, which is no not-found code", name, column, spelled)
				}
			}
		}
	})
}

// routeProbePath fills a mux pattern's wildcards with well-formed placeholders so the request
// reaches the route's caller gate rather than a pattern mismatch.
func routeProbePath(pattern string) string {
	replacements := []struct{ from, to string }{
		{"/projects/{key}", "/projects/TEST"},
		{"/issues/{key}", "/issues/TEST-1"},
		{"/me/issues/{key}", "/me/issues/TEST-1"},
		{"{id}", "00000000-0000-0000-0000-000000000001"},
		{"{session_id}", "s1"},
		{"{block_id}", "b1"},
		{"{login}", "alice"},
		{"{owner}", "owner"},
		{"{repo}", "repo"},
		{"{slug}", "spec"},
		{"{number}", "1"},
		{"{attempt}", "1"},
		{"{phase}", "plan"},
	}
	path := pattern
	for _, replacement := range replacements {
		path = strings.ReplaceAll(path, replacement.from, replacement.to)
	}
	return path
}

// asTheRuleAdmits is the credential header a walk of the table sends a row's probe with, so the
// probe reaches the layers behind the caller gate that the walk holds: the shared agent token on a
// row whose caller rule refuses a person at a browser (callerBearer, and the Legion daemon's
// rules, which refuse every credential that holds person), and the person alice by the test
// identity's header on every other row. A daemon's row also needs its body to name the daemon
// (routeProbeBodyAs with legionDaemonSessionOf), and the results write a results token, which
// only a walk on a rig with a broker presents.
func asTheRuleAdmits(route apiRoute) (header, value string) {
	switch route.Caller.Kind {
	case callerBearer, callerLegionDaemon, callerRoleHolderDaemon:
		return "Authorization", "Bearer agent-token"
	}
	return "X-Dispatch-User", "alice"
}

// routeProbeBody is the JSON body a probe sends, naming the session s1 as its actor
// (routeProbeBodyAs).
func routeProbeBody(route apiRoute) string {
	return routeProbeBodyAs(route, "s1")
}

// routeProbeBodyAs is the JSON body a probe sends, naming session as its actor. Every mutation
// that decodes before it authenticates accepts `actor` (a bearer's self-identification). Kinds of
// route need more: a review route refuses a body without a valid state (400 INVALID_REVIEW) before
// it reads the document, so its probe is an approval; a reply route answers REPLY_FORBIDDEN, the
// refusal its caller rule names, to a malformed reply as well as to the wrong caller, so its probe
// must be a complete reply for a bearer the caller gate admits to read as admitted; and a /api/v2
// route whose body is a union is decoded before its handler runs, and its decoder refuses a body
// naming no arm 400 before the authority gate judges the scope an arm needs (gateV2Authorities),
// so its probe is an arm its decoder reads that no authority rule gates (unionProbe).
func routeProbeBodyAs(route apiRoute, session string) string {
	id, _ := json.Marshal(session)
	actor := `{"kind":"session","id":` + string(id) + `}`
	switch route.Method + " " + route.Pattern {
	case "POST /api/v1/artifacts/{id}/reviews", "POST /api/v1/artifacts/{id}/versions/{number}/reviews":
		return `{"state":"approved"}`
	case "POST /api/v1/messages/{id}/reply", "POST /api/v1/comments/{id}/reply":
		return `{"actor":` + actor + `,"attempt":1,"body":"probe"}`
	}
	if probe, _, _, union := unionProbe(route, map[string]any{"actor": map[string]any{"kind": "session", "id": session}}); union {
		return probe
	}
	return `{"actor":` + actor + `}`
}

// authRefusal reports whether a response is the server turning the caller away for what its
// credential is, under the route's caller rule: 401; a 403 OAUTH_SCOPE_REQUIRED, a credential
// that holds none of the scopes the row needs, or a session's removal of another session's
// subscription on a subscription remover's route; a 403 under the rule's own code
// (callerRule.refusalCode), which the caller gate answers a caller the rule does not admit
// (route_callers.go): a person at a browser on a bearer route (REPLY_FORBIDDEN, ACCEPT_FORBIDDEN,
// HANDOFF_FORBIDDEN), a credential that holds person, or a writer that is no daemon of the path's
// issue, on a Legion daemon's route (STEP_WRITER, ROLE_HOLDER_FORBIDDEN), a credential that is no
// CI job's results token (RESULTS_SCOPE_REQUIRED), one that names no author
// (GOING_ASKER_NAMES_NOBODY), a session that follows or unfollows for another (FOLLOWER_FORBIDDEN),
// a credential that is no browser's on a browser's row (BROWSER_SIGN_IN_REQUIRED), one that is no
// listed service account's on the read of a project's repositories
// (PROJECT_REPOSITORY_READER_REQUIRED), and one that names a person or a project on the read of
// the covered repositories (SERVICE_CALLER_REQUIRED); and, on a callerOwnSession route, a 403
// SESSION_SCOPE, a credential that proved a session other than the path's. The same code from a
// route whose rule names none of them is a handler's check of a value of the request, not a
// refusal of the caller, and so are other 4xx/5xx: the handler proceeding past the gate on
// placeholder input.
func authRefusal(response *httptest.ResponseRecorder, rule callerRule) (bool, string) {
	switch response.Code {
	case http.StatusUnauthorized:
		return true, "401"
	case http.StatusForbidden:
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		if code := rule.refusalCode(); answersCode(body.Code, apicode.OAuthScopeRequired) ||
			!code.IsZero() && answersCode(body.Code, code) ||
			rule.Kind == callerOwnSession && answersCode(body.Code, apicode.SessionScope) {
			return true, "403 " + body.Code
		}
	}
	return false, ""
}

// answersCode is whether name, the code a refusal's body carries, is code under the name either
// version answers it by.
func answersCode(name string, code apicode.Code) bool {
	return name != "" && (name == code.Name() || name == code.V1Name())
}

// personalTokenHolding mints a personal agent token of alice's on the test store holding exactly
// the scopes named, and answers its plaintext: the credential a scoped row admits.
func personalTokenHolding(t *testing.T, database *store.Store, scopes ...string) string {
	t.Helper()
	return personalTokenOwnedBy(t, database, "alice", scopes...)
}

// personalTokenOwnedBy mints one person's personal agent token holding exactly the scopes named.
// The row is written straight to the table rather than minted through POST
// /api/v1/me/agent-tokens, which is itself one of the rows under test and needs a credential of
// this kind to call. The owner is a parameter because two owners' tokens are what tells a route
// comparing whole identities from one comparing kind and id alone: every personal token resolves
// with an empty id (agent_tokens.go), so only the owner tells them apart.
func personalTokenOwnedBy(t *testing.T, database *store.Store, owner string, scopes ...string) string {
	t.Helper()
	plaintext, hash, err := newAgentToken()
	if err != nil {
		t.Fatalf("mint a personal token: %v", err)
	}
	if scopes == nil {
		// A caller that names no scope wants a token holding none, and the column is not null:
		// an empty set, as the shared token's credential holds, rather than a null one.
		scopes = []string{}
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into agent_tokens (owner, name, token_hash, prefix, scopes)
		values ($1, $2, $3, $4, $5)
	`, owner, "probe", hash[:], plaintext[len("dsp_"):len("dsp_")+agentTokenPrefixLength], scopes); err != nil {
		t.Fatalf("insert a personal token: %v", err)
	}
	return plaintext
}

// Every row's caller rule is checked against what the server does to an anonymous request, a
// person's sign-in cookie, the deployment's shared bearer token and a person's own tokens, so
// neither the declaration nor GET /api/v1 can describe a route the server refuses (or admits)
// differently. Every rule but callerNone refuses the anonymous request, and each kind is held to
// what its caller gate does (gateCallerScopes, gateCallerRule, gateCallerRuleLate), each refusal
// of a caller of a kind the rule does not admit under the rule's own code (callerRule.refusalCode):
//
//   - callerNone admits the anonymous request.
//   - callerSignedIn and callerOwnSession admit the cookie, the shared token and a token holding
//     person, approve and p0. No probe's credential proves a session, so none meets the
//     callerOwnSession gate's refusal of a session other than the path's (403 SESSION_SCOPE,
//     refusesSessionOtherThanProved). A row whose authority rule holds on the probe itself - one
//     that holds where a query key names no value, which the probe never sends (GET
//     /api/v2/agents/{session_id}/artifacts's list form) - refuses the shared token 403
//     OAUTH_SCOPE_REQUIRED and admits a person's token holding person and approve.
//   - callerPerson and callerPersonApprove admit the cookie and a person's token holding person
//     and approve, and refuse the shared token, which holds no scope, 403 OAUTH_SCOPE_REQUIRED.
//     callerPersonApprove refuses a token of that person holding person alone the same. That
//     last probe is what holds the gate to the table: without it a row whose rule implies approve
//     and whose gate asked only for person would pass every test here.
//   - callerBearer refuses the cookie with its route's code and admits the shared token.
//   - callerLegionDaemon and callerRoleHolderDaemon refuse the cookie and each of the person's
//     tokens with their code, since each holds person, and admit the shared token, which acts for
//     no person, naming in its body the daemon of the path's project.
//   - callerResultsToken refuses the cookie, the shared token and the person's tokens with its
//     code: none is a CI job's results token.
//   - callerAuthor refuses the shared token, which names nobody, with its code, and admits the
//     cookie and the person's tokens.
//   - callerFollower admits the cookie and the person's tokens, and the shared token naming the
//     path's session in its body; it refuses the shared token naming another session with its
//     code.
//   - callerSubscriptionRemover admits the cookie and the person's tokens, and the shared token
//     naming the path's session in its body. It refuses the shared token naming another session
//     with its code on a document's removal; an issue's removal holds that caller to the issue it
//     sees first, and the walk's TEST-1 is no issue, so the probe meets that issue's 404 there.
//   - callerBrowser refuses the shared token and the person's tokens with its code. Its admission
//     of the cookie is the router test's to show (TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit):
//     this walk's sign-in verifies no principal, and the one handler behind the rule refuses such a
//     deployment with the rule's own code.
//   - callerProjectRepositoryReader and callerServiceAlone refuse the cookie, the shared token and
//     the person's tokens with their code: none is a listed service account's token, and none is
//     the service-account token or the account entry's broker token the covered repositories admit.
//   - callerUnscoped admits the cookie, the shared token and the person's tokens: none names one
//     project.
//   - callerProjectController admits the cookie and the person's tokens, each holding person, and
//     refuses the shared token with its code, also where its body names the daemon of the path's
//     project: no shared token proves that daemon's session.
//
// A token holding `person`, `approve` and `p0`, the widest set a person's token may hold, keeps
// every route the others reach: it is admitted on every row that admits the token holding
// `person` and `approve`, and on every callerSignedIn row that names no scope, where the shared
// token is admitted. No probe body names a priority (routeProbeBody), so no probe meets the check a
// priority of 0 makes.
func TestRoutesTableAuthCellsMatchHandlers(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	anonymous := authProbe{name: "anonymous caller"}
	cookie := authProbe{name: "cookie caller", header: "X-Dispatch-User", value: "alice"}
	bearer := authProbe{name: "shared bearer", header: "Authorization", value: "Bearer agent-token", personless: true}
	// The daemon of the project of TEST-1, the issue routeProbePath puts in every /issues/{key}.
	daemon := bearer
	daemon.name, daemon.session = "shared bearer naming the daemon of the path's project", legionDaemonSessionOf("TEST-1")
	// s1 is the session routeProbePath puts in every {session_id}.
	another := bearer
	another.name, another.session = "shared bearer naming a session other than the path's", "s2"
	token := func(name string, scopes ...string) authProbe {
		return authProbe{name: name, header: "Authorization", value: "Bearer " + personalTokenHolding(t, database, scopes...)}
	}
	personal := token("token holding person and approve", model.ScopePerson, model.ScopeApprove)
	personOnly := token("token holding person alone", model.ScopePerson)
	withP0 := token("token holding person, approve and p0", model.ScopePerson, model.ScopeApprove, model.ScopeP0)
	// A probe ends on its route's answer, waited for through the shared wait, whose one bound is
	// the test binary's deadline: a fixed deadline on the request ended a probe whose token read a
	// loaded machine held past it, and the route then answered 5xx where it would have refused.
	probe := func(t *testing.T, route apiRoute, caller authProbe) *httptest.ResponseRecorder {
		t.Helper()
		body := routeProbeBody(route)
		if caller.session != "" {
			body = routeProbeBodyAs(route, caller.session)
		}
		request := httptest.NewRequest(route.Method, routeProbePath(route.Pattern), strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if caller.header != "" {
			request.Header.Set(caller.header, caller.value)
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answered <- response
		}()
		return testwait.Receive(t, fmt.Sprintf("the %s's probe of %s %s to answer", caller.name, route.Method, route.Pattern), answered)
	}
	// expectAdmitted holds the caller admitted. A caller whose credential holds no person scope (the
	// shared bearer) is held to no 500 either: a handler that reads a person the route's rule does
	// not promise (actingPerson behind a rule that implies no scope) answers it 500, which no refusal
	// code names. A caller that holds person is not, since a probe's placeholder issue answers 500 on
	// a route that writes the caller's own state of it.
	expectAdmitted := func(t *testing.T, route apiRoute, caller authProbe) {
		t.Helper()
		response := probe(t, route, caller)
		if refused, why := authRefusal(response, route.Caller); refused {
			t.Fatalf("%s %s states %s but refuses the %s with %s: %s", route.Method, route.Pattern, route.Caller.Kind, caller.name, why, response.Body.String())
		}
		if caller.personless && response.Code == http.StatusInternalServerError {
			t.Fatalf("%s %s states %s and answers the %s 500: %s", route.Method, route.Pattern, route.Caller.Kind, caller.name, response.Body.String())
		}
	}
	expectRefused := func(t *testing.T, route apiRoute, caller authProbe) {
		t.Helper()
		response := probe(t, route, caller)
		if refused, _ := authRefusal(response, route.Caller); !refused {
			t.Fatalf("%s %s states %s but admits the %s: %d %s", route.Method, route.Pattern, route.Caller.Kind, caller.name, response.Code, response.Body.String())
		}
	}
	// expectRefusedWith holds the probe to the one 403 code the route's caller gate answers it.
	expectRefusedWith := func(t *testing.T, route apiRoute, caller authProbe, code apicode.Code) {
		t.Helper()
		response := probe(t, route, caller)
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		if refused, _ := authRefusal(response, route.Caller); !refused || response.Code != http.StatusForbidden || !answersCode(body.Code, code) {
			t.Fatalf("%s %s states %s but answers the %s %d %s, want 403 %s", route.Method, route.Pattern, route.Caller.Kind, caller.name,
				response.Code, response.Body.String(), code)
		}
	}
	for _, route := range (&server{}).routes() {
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			rule := route.Caller
			if rule.Kind == callerNone {
				expectAdmitted(t, route, anonymous)
				return
			}
			expectRefused(t, route, anonymous)
			switch rule.Kind {
			case callerSignedIn, callerOwnSession:
				expectAdmitted(t, route, cookie)
				if slices.ContainsFunc(route.Authorities, func(rule authorityRule) bool { return rule.Absent }) {
					expectRefusedWith(t, route, bearer, apicode.OAuthScopeRequired)
					expectAdmitted(t, route, personal)
					expectAdmitted(t, route, withP0)
					return
				}
				expectAdmitted(t, route, bearer)
				expectAdmitted(t, route, withP0)
			case callerPerson, callerPersonApprove:
				expectAdmitted(t, route, cookie)
				expectRefusedWith(t, route, bearer, apicode.OAuthScopeRequired)
				if rule.Kind == callerPersonApprove {
					expectRefusedWith(t, route, personOnly, apicode.OAuthScopeRequired)
				}
				expectAdmitted(t, route, personal)
				expectAdmitted(t, route, withP0)
			case callerBearer:
				expectRefusedWith(t, route, cookie, rule.refusalCode())
				expectAdmitted(t, route, bearer)
			case callerLegionDaemon, callerRoleHolderDaemon:
				for _, caller := range []authProbe{cookie, personal, personOnly, withP0} {
					expectRefusedWith(t, route, caller, rule.refusalCode())
				}
				expectAdmitted(t, route, daemon)
			case callerResultsToken:
				for _, caller := range []authProbe{cookie, bearer, personal, withP0} {
					expectRefusedWith(t, route, caller, rule.refusalCode())
				}
			case callerAuthor:
				expectRefusedWith(t, route, bearer, rule.refusalCode())
				expectAdmitted(t, route, cookie)
				expectAdmitted(t, route, personal)
				expectAdmitted(t, route, withP0)
			case callerFollower, callerSubscriptionRemover:
				expectAdmitted(t, route, cookie)
				expectAdmitted(t, route, personal)
				expectAdmitted(t, route, withP0)
				expectAdmitted(t, route, bearer)
				if rule.Kind == callerFollower || !patternNames(route.Pattern, "key") {
					expectRefusedWith(t, route, another, rule.refusalCode())
				}
			case callerBrowser:
				for _, caller := range []authProbe{bearer, personal, withP0} {
					expectRefusedWith(t, route, caller, rule.refusalCode())
				}
			case callerProjectRepositoryReader, callerServiceAlone:
				for _, caller := range []authProbe{cookie, bearer, personal, withP0} {
					expectRefusedWith(t, route, caller, rule.refusalCode())
				}
			case callerUnscoped:
				for _, caller := range []authProbe{cookie, bearer, personal, withP0} {
					expectAdmitted(t, route, caller)
				}
			case callerProjectController:
				for _, caller := range []authProbe{cookie, personal, withP0} {
					expectAdmitted(t, route, caller)
				}
				for _, caller := range []authProbe{bearer, daemon} {
					expectRefusedWith(t, route, caller, rule.refusalCode())
				}
			default:
				t.Fatalf("%s %s states the caller rule %s, which this walk holds to nothing", route.Method, route.Pattern, rule.Kind)
			}
		})
	}
}

// authProbe is one caller TestRoutesTableAuthCellsMatchHandlers probes a route as: the header
// that carries its credential, none for an anonymous caller, the session its body names as its
// actor, s1 where it names none (routeProbeBody), and whether its credential holds no person scope.
type authProbe struct {
	name, header, value, session string
	personless                   bool
}

// Every route that only a browser reached before Dispatch had the `person` scope has a caller rule
// that implies that scope (callerPerson or callerPersonApprove, callerRule.scopes), and so does
// each other row the list below names with its reason; no other route of the /api/v1 table has
// one: the routes whose rule implies a scope are exactly the list's, read from the declarations
// alone with nothing mounted. The exceptions are the writes that record the writer
// correctionActor resolves, which a session reaches by naming itself: `PATCH /api/v1/comments/{id}`,
// whose author is a session for an agent's comment, so a person scope would shut
// every author of one out of its own edit, and the route holds the caller to that author instead
// (editComment); and a document's title correction, a suggestion's accept and reject and a
// thread's reopen, which record the session or the person that made them. Three reads are
// exceptions too, open to every authenticated caller: the people list and the sessions Dispatch
// holds a record of, which belong to no project, and the subscriber lists of an issue and of a
// document, which their handlers hold to the projects the caller sees. So is a subscription's
// removal: a session removes its own with no scope, and its caller rule holds the removal of
// another session's to the person scope (callerSubscriptionRemover).
func TestEveryRouteThatWasABrowsersAloneNamesThePersonScope(t *testing.T) {
	t.Parallel()
	browserOnly := []string{
		"GET /api/v1/settings/project-default-assignees",
		"PUT /api/v1/projects/{key}/default-assignee",
		// Turning a project's proven-sessions setting off is the person's, as the default assignee
		// above is: it weakens a check, which no credential the deployment configured may do.
		"DELETE /api/v1/projects/{key}/proven-sessions",
		// Removing a project's spec source is #6380's own row, and the person's as turning the
		// proven-sessions setting off is: it can take a repository's issues out of the person
		// gate, which no credential the deployment configured may do.
		"DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}",
		"GET /api/v1/me/agent-tokens",
		"POST /api/v1/me/agent-tokens",
		"DELETE /api/v1/me/agent-tokens/{id}",
		// A person's own page names the scope too: it reads what one person wrote and what reached
		// them, so a credential that proves no person has no business on it.
		"GET /api/v1/people/{login}/nodes",
		"GET /api/v1/inbox",
		"GET /api/v1/me/answers",
		// A person's agree marks are INFRA-8121's own rows, and the person's as the answers
		// above them are: a mark is the person's word on an answer given for them, and only that
		// person writes or reads their own marks.
		"GET /api/v1/me/agreements",
		"PUT /api/v1/asks/{id}/agreement",
		"GET /api/v1/me/replies",
		"GET /api/v1/me/reviews",
		"PUT /api/v1/me/threads/{id}/read",
		// The Inbox's Mark all read writes the person's own read marks, so it is theirs as the two
		// rows above it are.
		"POST /api/v1/me/inbox/read",
		// The Dismiss beside it writes the person's own dismissal marks, so it is theirs too.
		"POST /api/v1/me/inbox/dismiss",
		// The two by type are those two presses under the Inbox's Type filter, so they are the
		// person's as those two are.
		"POST /api/v1/me/inbox/read-by-type",
		"POST /api/v1/me/inbox/dismiss-by-type",
		"GET /api/v1/agents/{session_id}/messages",
		// The conversation's files are part of the conversation the read above shows, so the list
		// admits the callers that read admits and needs its scope.
		"GET /api/v1/agents/{session_id}/artifacts",
		"POST /api/v1/agents/{session_id}/messages",
		"POST /api/v1/broadcasts",
		"GET /api/v1/broadcasts",
		"GET /api/v1/broadcasts/{id}",
		"POST /api/v1/asks/{id}/answer",
		// A decline is the person's own word that they will not answer, which nobody may give
		// for them: no agent and no deployment credential declines a question on their behalf.
		"POST /api/v1/asks/{id}/decline",
		// Handing an ask to another person is the person's, as the answer above it is: Dispatch
		// takes who hands the question on from the credential, and a credential the deployment
		// configured is nobody to hand one on.
		"PUT /api/v1/asks/{id}/asked-of",
		"POST /api/v1/artifacts/{id}/rebuild",
		"POST /api/v1/artifacts/{id}/reviews",
		// The review that names the version its caller read is the person's, as the review above
		// it is: it records the same review in the person's name.
		"POST /api/v1/artifacts/{id}/versions/{number}/reviews",
		// A document made by mistake is removed by the person whose credential it is.
		"DELETE /api/v1/artifacts/{id}",
		"GET /api/v1/me/state",
		"PUT /api/v1/me/issues/{key}/state",
		"GET /api/v1/me/agents/state",
		"PUT /api/v1/me/agents/{session_id}/state",
		"GET /api/v1/me/documents/{id}/read",
		"PUT /api/v1/me/documents/{id}/read",
		"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep",
		"PUT /api/v1/me/asks/{id}/snooze",
		"DELETE /api/v1/me/asks/{id}/snooze",
		"GET /api/v1/credential-requests",
		"POST /api/v1/credential-requests/{id}/approve",
		"POST /api/v1/credential-requests/{id}/deny",
		// The dismissal of an expired request is the person's for the reason the decisions above
		// it are: Dispatch names the caller as the one who dismissed.
		"POST /api/v1/credential-requests/{id}/dismiss",
		"POST /api/v1/credential-requests/machine-lookup",
		"GET /api/v1/credential-grants",
		"POST /api/v1/credential-grants/{id}/revoke",
		"GET /api/v1/machine-logins",
		"POST /api/v1/machine-logins/{id}/revoke",
		// The sign-in rows and the capabilities read need the scope for the reason the credential
		// rows above them do: each names the calling person, whom Dispatch takes from the
		// credential and never from the request.
		"GET /api/v1/signins",
		"POST /api/v1/signins/{id}/revoke",
		"GET /api/v1/credentials/capabilities",
		"POST /api/v1/agents/{session_id}/stream/_test/publish",
		// The scope edit is the person's own, as the mint and the revoke beside it are.
		"PATCH /api/v1/me/agent-tokens/{id}",
	}
	for _, name := range browserOnly {
		route, declared := declaredRoute(name)
		if !declared || !slices.Contains(route.Caller.scopes(), model.ScopePerson) {
			t.Errorf("%s names %v (declared=%t), want the %s scope among them", name, route.Caller.scopes(), declared, model.ScopePerson)
		}
	}
	scoped := 0
	for _, route := range routeRegistry {
		if len(route.Caller.scopes()) > 0 {
			scoped++
		}
	}
	if scoped != len(browserOnly) {
		t.Errorf("%d routes' caller rules imply a scope, want exactly the %d above", scoped, len(browserOnly))
	}
}
