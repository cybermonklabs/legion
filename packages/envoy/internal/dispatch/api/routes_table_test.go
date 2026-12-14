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
				Method      string    `json:"method"`
				Path        string    `json:"path"`
				Auth        routeAuth `json:"auth"`
				Description string    `json:"description"`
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
				if entry.Auth != route.Auth || entry.Description != route.Description {
					t.Errorf("%s %s printed as auth %q, description %q; the table says %q, %q", route.Method, route.Pattern, entry.Auth, entry.Description, route.Auth, route.Description)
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
		switch route.Auth {
		case authPublic, authAny, authBearer:
		default:
			t.Fatalf("route %q has auth %q", key, route.Auth)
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

// testHookNames is every route the table mounts only with Deps.TestHooksEnabled, by its name at
// its /api/v1 path.
var testHookNames = []string{
	"POST /api/v1/live/_test/disconnect",
	"POST /api/v1/live/_test/rotate",
	"POST /api/v1/artifacts/_test/quiesce",
	"POST /api/v1/artifacts/{id}/_test/outside-schema",
	"POST /api/v1/artifacts/{id}/_test/newer-content",
	"POST /api/v1/artifacts/{id}/_test/emptied-task",
	"POST /api/v1/agents/{session_id}/stream/_test/publish",
	"GET /api/v1/artifacts/_test/rooms",
	"GET /api/v1/artifacts/{id}/_test/ask-attributes",
	"GET /api/v1/artifacts/{id}/_test/room-counters",
	"POST /api/v1/artifacts/{id}/_test/hold-persistence",
	"PUT /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"DELETE /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"POST /api/v1/writes/_test/slow",
	"POST /api/v1/settings/new-issue/_test",
	"GET /api/v1/messages/_test/queued",
	"POST /api/v1/issues/{key}/_test/ask-repair",
}

// testHookNamesAt is each hook of testHookNames by its name where version mounts it: at its
// /api/v1 path, or at its /api/v2/_test path (testHookV2Pattern).
func testHookNamesAt(version apiVersion) []string {
	names := slices.Clone(testHookNames)
	if version == apiV1 {
		return names
	}
	for index, name := range names {
		method, pattern, _ := strings.Cut(name, " ")
		names[index] = method + " " + testHookV2Pattern(pattern)
	}
	return names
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
		return apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: pattern, Auth: authAny, IDs: entry}}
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
// reaches the handler's auth gate rather than a pattern mismatch.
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

// routeProbeBody is the JSON body a probe sends. Every mutation that decodes before it
// authenticates accepts `actor` (a bearer's self-identification). Kinds of route need more:
// a review route refuses a body without a valid state (400 INVALID_REVIEW) before it reads the
// document, so its probe is an approval; a reply route answers REPLY_FORBIDDEN to a malformed
// reply as well as to the wrong caller, so its probe must be a complete reply to reach the caller
// check; and a /api/v2 route whose body is a union is decoded before its handler runs, and its
// decoder refuses a body naming no arm 400 before the authority gate judges the scope an arm needs
// (gateV2Authorities), so its probe is an arm its decoder reads that no scope gates (unionProbe).
func routeProbeBody(route apiRoute) string {
	switch route.Method + " " + route.Pattern {
	case "POST /api/v1/artifacts/{id}/reviews", "POST /api/v1/artifacts/{id}/versions/{number}/reviews":
		return `{"state":"approved"}`
	case "POST /api/v1/messages/{id}/reply", "POST /api/v1/comments/{id}/reply":
		return `{"actor":{"kind":"session","id":"s1"},"attempt":1,"body":"probe"}`
	}
	if probe, _, _, union := unionProbe(route, map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}}); union {
		return probe
	}
	return `{"actor":{"kind":"session","id":"s1"}}`
}

// authRefusal classifies authentication-kind refusals on placeholder requests, not successful
// route admission. Scoped probes use valid fixtures and exact successful statuses instead.
// Callers using this classifier also reject 5xx; a decoder or lookup error is no admission proof.
func authRefusal(response *httptest.ResponseRecorder) (bool, string) {
	switch response.Code {
	case http.StatusUnauthorized:
		return true, "401"
	case http.StatusForbidden:
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		switch body.Code {
		case apicode.OAuthScopeRequired.V1Name(), "REPLY_FORBIDDEN", "ACCEPT_FORBIDDEN", "HANDOFF_FORBIDDEN":
			return true, "403 " + body.Code
		}
	}
	return false, ""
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

// Scoped rows use fresh domain fixtures and exact successful answers. The remaining rows keep
// the authentication-kind walk; its placeholder requests are not scoped admission evidence.
func TestRoutesTableAuthCellsMatchHandlers(t *testing.T) {
	t.Parallel()
	// Each group fails alone: a fatal setup in one leaves the others and the walk below running.
	t.Run("scoped-admission", testScopedRouteAdmission)
	t.Run("handler-checks", testScopeHandlerChecks)
	t.Run("freed", testFreedRouteAdmission)
	handler, database := newTestHandlerWithStore(t)
	withP0 := personalTokenHolding(t, database, scopeProbeWords()...)
	// A probe ends on its route's answer, waited for through the shared wait, whose one bound is
	// the test binary's deadline: a fixed deadline on the request ended a probe whose token read a
	// loaded machine held past it, and the route then answered 5xx where it would have refused.
	probe := func(t *testing.T, route apiRoute, credential string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(route.Method, routeProbePath(route.Pattern), bytes.NewReader([]byte(routeProbeBody(route))))
		request.Header.Set("Content-Type", "application/json")
		switch credential {
		case "cookie":
			request.Header.Set("X-Dispatch-User", "alice")
		case "anonymous":
		case "bearer":
			request.Header.Set("Authorization", "Bearer agent-token")
		default:
			// A personal token's plaintext, presented as the person's own credential.
			request.Header.Set("Authorization", "Bearer "+credential)
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answered <- response
		}()
		return testwait.Receive(t, fmt.Sprintf("the %s caller's probe of %s %s to answer", credential, route.Method, route.Pattern), answered)
	}
	expectAdmitted := func(t *testing.T, route apiRoute, credential string) {
		t.Helper()
		response := probe(t, route, credential)
		if refused, why := authRefusal(response); refused || response.Code >= http.StatusInternalServerError {
			t.Fatalf("%s %s is %q but refuses a %s caller with %s: %s", route.Method, route.Pattern, route.Auth, credential, why, response.Body.String())
		}
	}
	expectRefused := func(t *testing.T, route apiRoute, credential string) {
		t.Helper()
		response := probe(t, route, credential)
		if refused, _ := authRefusal(response); !refused {
			t.Fatalf("%s %s is %q but admits a %s caller: %d %s", route.Method, route.Pattern, route.Auth, credential, response.Code, response.Body.String())
		}
	}
	// Valid credential-request states and the absent-slug list have value authorities, proved
	// with real requests in TestV2DeclaredAuthority rather than the generic union probe.
	policy := scopedRouteExpectations()
	for _, route := range (&server{}).routes() {
		if _, scoped := policy[route.Method+" "+route.Pattern]; scoped ||
			route.Pattern == "/api/v2/credential-requests/{id}/state" ||
			slices.ContainsFunc(route.Authorities, func(rule authorityRule) bool { return rule.Absent }) {
			continue
		}
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			switch route.Auth {
			case authPublic:
				expectAdmitted(t, route, "anonymous")
			case authAny:
				expectRefused(t, route, "anonymous")
				expectAdmitted(t, route, "cookie")
				expectAdmitted(t, route, "bearer")
				expectAdmitted(t, route, withP0)
			case authBearer:
				expectRefused(t, route, "anonymous")
				expectRefused(t, route, "cookie")
				expectAdmitted(t, route, "bearer")
			}
		})
	}
}

// Each scoped route needs exactly its one scope. These expected rows are literal policy,
// independent of the declarations, so a missing gate cannot remove its own assertion. Test
// hooks are enabled: their scoped publish route must appear at both versioned paths too.
// A comment edit has no whole-route scope; its handler holds the caller to the author.
func scopedRouteExpectations() map[string]string {
	return map[string]string{
		"GET /api/v1/inbox":                                         "inbox",
		"GET /api/v1/me/answers":                                    "inbox",
		"GET /api/v1/me/replies":                                    "inbox",
		"GET /api/v1/me/reviews":                                    "inbox",
		"PUT /api/v1/me/threads/{id}/read":                          "inbox",
		"GET /api/v1/me/documents/{id}/read":                        "inbox",
		"PUT /api/v1/me/documents/{id}/read":                        "inbox",
		"POST /api/v1/me/inbox/read":                                "inbox",
		"POST /api/v1/me/inbox/dismiss":                             "inbox",
		"POST /api/v1/me/inbox/read-by-type":                        "inbox",
		"POST /api/v1/me/inbox/dismiss-by-type":                     "inbox",
		"GET /api/v1/me/state":                                      "inbox",
		"PUT /api/v1/me/issues/{key}/state":                         "inbox",
		"GET /api/v1/me/agents/state":                               "inbox",
		"PUT /api/v1/me/agents/{session_id}/state":                  "inbox",
		"PUT /api/v1/me/asks/{id}/snooze":                           "inbox",
		"DELETE /api/v1/me/asks/{id}/snooze":                        "inbox",
		"GET /api/v1/credential-requests":                           "inbox",
		"POST /api/v1/credential-requests/{id}/dismiss":             "inbox",
		"GET /api/v1/me/asks/waiting-count":                         "inbox",
		"GET /api/v1/projects/{key}/asks/waiting-count":             "inbox",
		"GET /api/v1/me/asks/by-session":                            "inbox",
		"POST /api/v1/asks/{id}/answer":                             "asks",
		"POST /api/v1/asks/{id}/decline":                            "asks",
		"PUT /api/v1/asks/{id}/asked-of":                            "asks",
		"POST /api/v1/asks/{id}/rewrites":                           "asks",
		"POST /api/v1/definitions":                                  "asks",
		"GET /api/v1/definitions/{id}":                              "asks",
		"GET /api/v1/me/definitions":                                "asks",
		"GET /api/v1/agents/{session_id}/messages":                  "messages",
		"POST /api/v1/agents/{session_id}/messages":                 "messages",
		"POST /api/v1/agents/{session_id}/interrupts":               "messages",
		"GET /api/v1/agents/{session_id}/stream/history":            "messages",
		"GET /api/v1/broadcasts":                                    "messages",
		"POST /api/v1/broadcasts":                                   "messages",
		"GET /api/v1/broadcasts/{id}":                               "messages",
		"GET /api/v1/agents/{session_id}/artifacts":                 "messages",
		"POST /api/v1/agents/{session_id}/stream/_test/publish":     "messages",
		"GET /api/v1/people/{login}/nodes":                          "people",
		"GET /api/v1/settings/project-default-assignees":            "people",
		"PUT /api/v1/projects/{key}/default-assignee":               "people",
		"DELETE /api/v1/projects/{key}/proven-sessions":             "people",
		"DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}": "people",
		"POST /api/v1/artifacts/{id}/rebuild":                       "documents",
		"GET /api/v1/credential-grants":                             "credentials",
		"GET /api/v1/machine-logins":                                "credentials",
		"GET /api/v1/signins":                                       "credentials",
		"GET /api/v1/credentials/capabilities":                      "credentials",
		"GET /api/v1/me/agent-tokens":                               "credentials",
		"POST /api/v1/artifacts/{id}/reviews":                       "approve",
		"POST /api/v1/artifacts/{id}/versions/{number}/reviews":     "approve",
		"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":        "approve",
		"POST /api/v1/credential-requests/{id}/approve":             "approve",
		"POST /api/v1/credential-requests/{id}/deny":                "approve",
		"POST /api/v1/credential-requests/machine-lookup":           "approve",
		"POST /api/v1/credential-grants/{id}/revoke":                "approve",
		"POST /api/v1/machine-logins/{id}/revoke":                   "approve",
		"POST /api/v1/signins/{id}/revoke":                          "approve",
		"POST /api/v1/me/agent-tokens":                              "approve",
		"PATCH /api/v1/me/agent-tokens/{id}":                        "approve",
		"DELETE /api/v1/me/agent-tokens/{id}":                       "approve",

		"GET /api/v2/me/answers":                                "inbox",
		"GET /api/v2/me/threads":                                "inbox",
		"GET /api/v2/me/marks":                                  "inbox",
		"PATCH /api/v2/me/marks":                                "inbox",
		"GET /api/v2/me/marks/{kind}/{id}":                      "inbox",
		"PATCH /api/v2/me/marks/{kind}/{id}":                    "inbox",
		"GET /api/v2/credential-requests":                       "inbox",
		"GET /api/v2/me/asks/waiting-count":                     "inbox",
		"GET /api/v2/projects/{key}/asks/waiting-count":         "inbox",
		"GET /api/v2/me/asks/by-session":                        "inbox",
		"POST /api/v2/asks/{id}/rewrites":                       "asks",
		"POST /api/v2/definitions":                              "asks",
		"GET /api/v2/definitions/{id}":                          "asks",
		"GET /api/v2/me/definitions":                            "asks",
		"GET /api/v2/agents/{session_id}/messages":              "messages",
		"POST /api/v2/agents/{session_id}/messages":             "messages",
		"POST /api/v2/agents/{session_id}/interrupts":           "messages",
		"GET /api/v2/agents/{session_id}/stream/history":        "messages",
		"GET /api/v2/broadcasts":                                "messages",
		"POST /api/v2/broadcasts":                               "messages",
		"GET /api/v2/broadcasts/{id}":                           "messages",
		"POST /api/v2/_test/agents/{session_id}/stream/publish": "messages",
		"GET /api/v2/nodes":                                     "people",
		"POST /api/v2/artifacts/{id}/rebuilds":                  "documents",
		"GET /api/v2/credential-grants":                         "credentials",
		"GET /api/v2/machine-logins":                            "credentials",
		"GET /api/v2/me/signins":                                "credentials",
		"GET /api/v2/settings/credential-broker":                "credentials",
		"GET /api/v2/me/agent-tokens":                           "credentials",
		"POST /api/v2/artifacts/{id}/reviews":                   "approve",
		"PUT /api/v2/issues/{key}/decisions/{block_id}/state":   "approve",
		"POST /api/v2/machine-login-lookups":                    "approve",
		"DELETE /api/v2/credential-grants/{id}":                 "approve",
		"DELETE /api/v2/machine-logins/{id}":                    "approve",
		"DELETE /api/v2/me/signins/{id}":                        "approve",
		"POST /api/v2/me/agent-tokens":                          "approve",
		"PATCH /api/v2/me/agent-tokens/{id}":                    "approve",
		"DELETE /api/v2/me/agent-tokens/{id}":                   "approve",
	}
}

func TestEachScopedRouteNeedsTheScopeOfTheRootsTable(t *testing.T) {
	t.Parallel()
	wantScopes := scopedRouteExpectations()
	// These rows must exist without a whole-route gate. In particular, the subscription
	// remover's check belongs to the handler, so a session can remove its own subscription.
	wantNoScopes := []string{
		"PATCH /api/v1/artifacts/{id}",
		"POST /api/v1/comments/{id}/accept",
		"POST /api/v1/comments/{id}/reject",
		"POST /api/v1/comments/{id}/reopen",
		"GET /api/v1/users",
		"GET /api/v1/agents/known",
		"GET /api/v1/issues/{key}/subscribers",
		"GET /api/v1/artifacts/{id}/subscribers",
		"DELETE /api/v1/issues/{key}/subscribers/{session_id}",
		"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}",
		"PATCH /api/v2/artifacts/{id}",
		"PUT /api/v2/comments/{id}/state",
		"GET /api/v2/users",
		"GET /api/v2/known-sessions",
		"GET /api/v2/issues/{key}/subscribers",
		"GET /api/v2/artifacts/{id}/subscribers",
		"DELETE /api/v2/issues/{key}/subscribers/{session_id}",
		"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}",
		"PATCH /api/v1/comments/{id}",
		// A document's delete takes no scope: any credential that may write its owner deletes it.
		"DELETE /api/v1/artifacts/{id}",
		"DELETE /api/v2/artifacts/{id}",
		// Each valid credential-request state has its own authority below, not a shared gate.
		"PUT /api/v2/credential-requests/{id}/state",
	}
	// Authorities are pinned separately from whole-route scopes: a state, query value,
	// member's presence or key's absence must not lose its assertion with its declaration.
	wantAuthorities := map[string][]authorityRule{
		"GET /api/v2/asks": {
			{Where: authorityWhere{In: partQuery, Name: "waiting_on"}, Value: "me", Scopes: routeScopeSet{"inbox"}},
			{Where: authorityWhere{In: partQuery, Name: "include"}, Value: "mark", Scopes: routeScopeSet{"inbox"}},
		},
		"GET /api/v2/asks/{id}": {
			{Where: authorityWhere{In: partQuery, Name: "include"}, Value: "mark", Scopes: routeScopeSet{"inbox"}},
		},
		"GET /api/v2/artifacts/{id}/asks": {
			{Where: authorityWhere{In: partQuery, Name: "include"}, Value: "mark", Scopes: routeScopeSet{"inbox"}},
		},
		"GET /api/v2/issues/{key}/asks": {
			{Where: authorityWhere{In: partQuery, Name: "include"}, Value: "mark", Scopes: routeScopeSet{"inbox"}},
		},
		"PATCH /api/v2/asks/{id}": {
			{Where: authorityWhere{In: partBody, Name: "asked_of"}, Scopes: routeScopeSet{"asks"}},
		},
		"PUT /api/v2/asks/{id}/state": {
			{Where: authorityWhere{In: partBody, Name: "state"}, Value: "answered", Scopes: routeScopeSet{"asks"}},
			{Where: authorityWhere{In: partBody, Name: "state"}, Value: "declined", Scopes: routeScopeSet{"asks"}},
		},
		"GET /api/v2/agents/{session_id}/artifacts": {
			{Where: authorityWhere{In: partQuery, Name: "slug"}, Absent: true, Scopes: routeScopeSet{"messages"}},
		},
		"GET /api/v2/issues": {
			{Where: authorityWhere{In: partQuery, Name: "pinned"}, Value: "true", Scopes: routeScopeSet{"inbox"}},
		},
		"GET /api/v2/projects/{key}/issues": {
			{Where: authorityWhere{In: partQuery, Name: "pinned"}, Value: "true", Scopes: routeScopeSet{"inbox"}},
		},
		"GET /api/v2/projects": {
			{Where: authorityWhere{In: partQuery, Name: "include"}, Value: "default_assignee", Scopes: routeScopeSet{"people"}},
		},
		"PATCH /api/v2/projects/{key}": {
			{Where: authorityWhere{In: partBody, Name: "default_assignee"}, Scopes: routeScopeSet{"people"}},
			{Where: authorityWhere{In: partBody, Name: "proven_sessions"}, Value: "false", Scopes: routeScopeSet{"people"}},
		},
		"PUT /api/v2/credential-requests/{id}/state": {
			{Where: authorityWhere{In: partBody, Name: "state"}, Value: "approved", Scopes: routeScopeSet{"approve"}},
			{Where: authorityWhere{In: partBody, Name: "state"}, Value: "denied", Scopes: routeScopeSet{"approve"}},
			{Where: authorityWhere{In: partBody, Name: "state"}, Value: "dismissed", Scopes: routeScopeSet{"inbox"}},
		},
	}
	for _, scope := range model.Scopes {
		if scope == "person" {
			t.Error("model.Scopes still names person")
		}
	}
	checkScopes := func(name string, scopes routeScopeSet) {
		for _, scope := range scopes {
			if scope == "person" {
				t.Errorf("%s still names the person scope", name)
			} else if !slices.Contains(model.Scopes, scope) {
				t.Errorf("%s names the unknown scope %q, outside model.Scopes %v", name, scope, model.Scopes)
			}
		}
	}
	served := map[string]apiRoute{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		name := route.Method + " " + route.Pattern
		served[name] = route
		checkScopes(name, route.OAuthScopes)
		if scope, expected := wantScopes[name]; expected {
			if !slices.Equal(route.OAuthScopes, routeScopeSet{scope}) {
				t.Errorf("%s names scopes %v, want exactly [%s]", name, route.OAuthScopes, scope)
			}
		} else if len(route.OAuthScopes) != 0 {
			t.Errorf("%s names scopes %v, but is absent from the scoped inventory", name, route.OAuthScopes)
		}
		rules := wantAuthorities[name]
		if len(route.Authorities) != len(rules) {
			t.Errorf("%s declares authorities %+v, want exactly %+v", name, route.Authorities, rules)
		}
		for _, rule := range route.Authorities {
			checkScopes(fmt.Sprintf("%s authority %+v", name, rule.Where), rule.Scopes)
		}
		for _, want := range rules {
			if !slices.ContainsFunc(route.Authorities, func(got authorityRule) bool {
				return got.Where == want.Where && got.Value == want.Value && got.Absent == want.Absent &&
					slices.Equal(got.Scopes, want.Scopes)
			}) {
				t.Errorf("%s declares authorities %+v, missing the exact rule %+v", name, route.Authorities, want)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(wantScopes)) {
		if _, mounted := served[name]; !mounted {
			t.Errorf("the scoped inventory names %s, which the table does not mount", name)
		}
	}
	for _, name := range wantNoScopes {
		if scope, scoped := wantScopes[name]; scoped {
			t.Errorf("%s must be unscoped but the scoped inventory requires %s", name, scope)
		}
		route, mounted := served[name]
		if !mounted {
			t.Errorf("the unscoped inventory names %s, which the table does not mount", name)
		} else if len(route.OAuthScopes) != 0 {
			t.Errorf("%s names scopes %v, want no whole-route scope", name, route.OAuthScopes)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(wantAuthorities)) {
		if _, mounted := served[name]; !mounted {
			t.Errorf("the authority inventory names %s, which the table does not mount", name)
		}
	}
}
