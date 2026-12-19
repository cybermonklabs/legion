// Package querykeys holds the rule that every query key a file of the Dispatch server's package
// api (internal/dispatch/api) reads is named by the parameters of the routes that file serves: a
// `query` tag of the query struct (routeShape.Params of a route file's declaration, Query of a
// routeRow) of a route whose handler the file declares, or of any route for a file that declares
// no handler. A key the file reads with FormValue or PostFormValue alone may be such a tag or a
// `json` tag of the body of a multipart route it serves: the rule holds the two reads to the same
// names, though PostFormValue reads the body alone. Exceptions are the keys no struct names on
// purpose, and every read whose key the walk cannot resolve is one ReadsThroughAHelper pins.
//
// The query-parameter structs of routes_shapes.go are declarations alone: no handler reads one,
// because r.URL.Query().Get and .Has differ on an absent key and moving forty handlers' reads onto
// a struct is the one change that could alter what a request means. Nothing else ties the two
// together (the mount guards hold routes to shapes, not query keys to structs), so a handler that
// starts reading a new ?foo= would leave the key out of the emitted OpenAPI document and out of
// every generated client, and nothing would fail. This rule is that tie.
//
// It is file-level, as the plan that asked for it says: a key read in a file is checked against
// the parameters of the routes that file's handlers serve, so it can admit a key the particular
// route does not read. It cannot admit a key no struct names at all, which is the drift that
// reaches a client. A file that declares no route handler is a shared helper (events.go,
// issue_page.go, answers.go and their kind), whose reads belong to whichever routes call it, so
// they are checked against every parameters struct.
//
// The walk reads, in each non-test file, Get and Has on the r.URL.Query() call or on a name that
// holds url.Values (a parameter of a function declared url.Values, or a name assigned the call),
// an index of either, and FormValue and PostFormValue on any request. FormValue reads the URL's
// query as well as the body, so a key it reads is a key a caller may send as ?key=; PostFormValue
// reads the body alone, so a key it reads is a field of the body. A key that is a string literal is
// read as it is; a key that is a name ranged over a string slice of the file, or over a literal of
// one, is each element of each such slice; any other name is a read the walk cannot resolve. It
// reads the routes as package routes reads them; a declaration whose handler or parameters it
// cannot read is reported, never passed over.
package querykeys

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports each key a non-test file of package api reads from the query, or with FormValue
// or PostFormValue, that no parameters struct of the routes it serves names (for a key read only
// with FormValue or PostFormValue, nor the body of a multipart route it serves) and Exceptions does
// not list, each read whose key the walk cannot resolve that ReadsThroughAHelper does not pin, or
// pins and no longer finds, and each route declaration whose handler or parameters it cannot read.
var Analyzer = &analysis.Analyzer{
	Name:     "querykeys",
	Doc:      "reports a key a non-test file of internal/dispatch/api reads from the query, or with FormValue or PostFormValue, that no parameters struct of the routes it serves names (for a key read only with FormValue or PostFormValue, nor the body of a multipart route it serves) and querykeys.Exceptions does not list",
	Requires: []*analysis.Analyzer{routes.Analyzer},
	Run:      run,
}

// Exceptions are the keys read by a handler and named by no parameters struct, each deliberate,
// with why. session is read by actingPerson on every route that resolves a person, so it belongs
// to the whole API rather than to one route, and openapi.go adds it to every operation. cursor is
// read by parseIssuePage only to refuse it (400 INVALID_QUERY), so naming it would offer a client
// a parameter that cannot work.
var Exceptions = map[string]string{
	"session": "the global parameter openapi.go adds to every operation (actingPerson)",
	"cursor":  "read only to refuse it, 400 INVALID_QUERY (parseIssuePage)",
}

// ReadsThroughAHelper are the reads the walk cannot resolve, each "<file of package api>: <read>",
// because the helper takes the key as a parameter and the literal is at the call rather than at
// the read. The list is pinned rather than described: a new unresolvable read changes it and is
// reported, so the hole stays named and small instead of growing quietly, and an entry whose read
// is gone is reported too.
//
// server.go holds two such helpers, parseQueryInt and parseQueryBool, and each reads its key as
// `query[field]`, so the pin carries that site twice. Every key either is called with is named by
// a parameters struct, checked by hand as this pin's own instruction says: parseQueryInt with
// `limit`, `offset` and `max_chars`, and parseQueryBool with `keywords_only`, which both
// searchResultsRouteQuery and the related route's query struct declare, with `planned_or_rated`,
// which GET /api/v1/projects/{key}/plans reads (parsePlansFilter) and projectPlansQuery declares,
// with `command_outcomes`, which sessionAnswersQuery declares for
// GET /api/v1/agents/{session_id}/answers, and with `include_deleted` (includeDeletedQuery),
// which issueArtifactsQuery and projectArtifactsQuery declare. searchRouteQuery, the other search
// route's, declares `keywords_only` no longer: the five members a build released before them drops
// are declared on GET /api/v1/search/results alone (routes_shapes.go). server.go also reads one
// key through a constant, asOfGate's `query[asOfParameter]`, which the last entry pins.
// issue_as_of.go holds refuseParameterAtCut, which reads its key as `Has(parameter)`: it is called
// with `route_status` and `pinned`, which issueListQuery declares, with `at`, which
// issueResultsQuery declares (results_as_of.go), and with `order`, which issueAsksQuery,
// issueCommentsQuery and issueMessagesQuery declare (refuseThreadPageAtCut).
var ReadsThroughAHelper = []string{
	// multipartJSONField reads one named JSON field of an upload's form: `actor` and
	// `precondition`, each a field of the multipart body the upload routes declare.
	`artifacts.go: FormValue(field)`,
	`delivery.go: Get(name)`,
	`delivery.go: Has(name)`,
	`server.go: query[field]`,
	`server.go: query[field]`,
	`issue_as_of.go: Has(parameter)`,
	// asOfGate reads as_of on every row through the constant asOfParameter. The query struct of
	// each GET route that answers as_of names it, but GET /api/v1/search's (searchRouteQuery), and
	// no other GET route's struct does, as TestEveryAnswersRouteDeclaresAsOfInTheOpenAPIDocument
	// holds.
	`server.go: query[asOfParameter]`,
	// loneCRV1UploadRule's firstValue reads `name` and `actor`, the multipart body fields of the
	// three /api/v1 upload routes, in r.FormValue's order, the query's value first, so the keyed
	// layer's rule sees the value those routes' handlers read.
	`lone_cr_keyed.go: query[key]`,
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != routes.APIPackage {
		return nil, nil
	}
	read := pass.ResultOf[routes.Analyzer].(*routes.Result)
	for unknown := range read.Table.Unread(routes.FieldHandler, routes.FieldQuery, routes.FieldShape, routes.FieldBody) {
		report.Absence(pass, unknown.Pos(), "a route declaration whose handler or parameters the rule cannot read: %s", unknown.Why)
	}
	namedByFile, namedAnywhere := namedByRoutes(pass, read.Declared)

	unresolved := map[string][]token.Pos{}
	files := map[string]*ast.File{}
	for _, file := range pass.Files {
		name := pass.Fset.File(file.Pos()).Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		base := filepath.Base(name)
		files[base] = file
		reads := readsOf(file)
		for _, dynamic := range reads.dynamic {
			site := base + ": " + dynamic.site
			unresolved[site] = append(unresolved[site], dynamic.at)
		}
		allowed, servesRoutes := namedByFile[base]
		if !servesRoutes {
			allowed = namedAnywhere
		}
		// A key read as a query parameter must be named by a parameters struct, whatever else the
		// file does with that name. A key the file reads only with FormValue or PostFormValue may
		// be named by the multipart body instead, since those are the reads the body reaches the
		// handler by; a Get or Has of the same name is a query parameter and nothing else, so a
		// body field does not excuse it.
		for _, key := range slices.Sorted(maps.Keys(reads.query)) {
			if _, excepted := Exceptions[key]; excepted || allowed.params[key] {
				continue
			}
			report.Reportf(pass, reads.query[key], "%s reads the query key %q, which no parameters struct of routes_shapes.go names: "+
				"add it to that route's query struct, or to querykeys.Exceptions with the reason it is not a parameter of the route", base, key)
		}
		for _, key := range slices.Sorted(maps.Keys(reads.form)) {
			if _, excepted := Exceptions[key]; excepted || reads.query[key].IsValid() || allowed.params[key] || allowed.bodies[key] {
				continue
			}
			form, from, fix := reads.form[key], "reads the URL's query as well as the body", "that route's query struct or to its request body"
			if form.method == "PostFormValue" {
				from, fix = "reads the body alone", "that route's request body"
			}
			report.Reportf(pass, form.at, "%s reads %q with %s, which %s, and neither a parameters struct nor the multipart body of a route this file serves names it: add it to %s",
				base, key, form.method, from, fix)
		}
	}

	pinned := map[string]int{}
	for _, entry := range ReadsThroughAHelper {
		pinned[entry]++
	}
	for _, site := range slices.Sorted(maps.Keys(unresolved)) {
		if reads := unresolved[site]; len(reads) > pinned[site] {
			for _, at := range reads {
				report.Reportf(pass, at, "%s is a read whose key is a parameter of the helper, which the walk cannot follow, and the file holds %d such reads where querykeys.ReadsThroughAHelper pins %d: "+
					"pin the new one there, and check by hand that every key its callers pass is named by a parameters struct", site, len(reads), pinned[site])
			}
		}
	}
	for _, entry := range slices.Sorted(maps.Keys(pinned)) {
		if found := len(unresolved[entry]); found < pinned[entry] {
			file, _, _ := strings.Cut(entry, ": ")
			at := token.NoPos
			if syntax, ok := files[file]; ok {
				at = syntax.Package
			}
			report.Absence(pass, at, "querykeys.ReadsThroughAHelper pins %d reads %q, and the walk finds %d: a read it now resolves, or one that is gone, leaves its entry naming nothing, so drop it",
				pinned[entry], entry, found)
		}
	}
	return nil, nil
}

// named is what a set of routes names: params are the keys their parameters structs declare,
// which any read may use, and bodies are the fields a multipart route's body declares, which only
// a FormValue or PostFormValue read may use, since those are the reads the body reaches the
// handler by.
type named struct{ params, bodies map[string]bool }

func newNamed() named { return named{params: map[string]bool{}, bodies: map[string]bool{}} }

func (n named) add(other named) {
	maps.Copy(n.params, other.params)
	maps.Copy(n.bodies, other.bodies)
}

// namedByRoutes is what the routes each file's handlers serve name, by the base name of the file
// that declares the handler, and what every route names together. Each declaration is mounted at
// least once by a server with its test hooks in, and its mounts name the same keys, so each
// declaration is read once. A multipart route reads its body's fields with r.FormValue, which also
// accepts them in the URL's query, so the walk sees them as query keys; they are no drift, since
// the document declares each on that route's own multipart body.
func namedByRoutes(pass *analysis.Pass, declarations []routes.Declared) (map[string]named, named) {
	byFile := map[string]named{}
	anywhere := newNamed()
	for _, declared := range declarations {
		if declared.Handler == nil {
			continue
		}
		file := filepath.Base(pass.Fset.File(declared.Handler.Pos()).Name())
		keys := newNamed()
		for _, key := range tagsOf(declared.Query, "query") {
			keys.params[key] = true
		}
		if declared.Declaration.Multipart {
			for _, key := range tagsOf(declared.Request, "json") {
				keys.bodies[key] = true
			}
		}
		if _, started := byFile[file]; !started {
			byFile[file] = newNamed()
		}
		byFile[file].add(keys)
		anywhere.add(keys)
	}
	return byFile, anywhere
}

// tagsOf is the name each field of a struct type carries under one tag, without the options a
// json tag may add after a comma. A type that is no struct names nothing.
func tagsOf(held types.Type, tag string) []string {
	if held == nil {
		return nil
	}
	structure, ok := held.Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	var keys []string
	for index := range structure.NumFields() {
		name, tagged := reflect.StructTag(structure.Tag(index)).Lookup(tag)
		if name, _, _ = strings.Cut(name, ","); tagged && name != "" && name != "-" {
			keys = append(keys, name)
		}
	}
	return keys
}

// reads is what one file reads of the query.
type reads struct {
	// query is each key the file reads as a query parameter (Get, Has, an index of url.Values),
	// at the first read the walk meets: a literal's own position, or the element of the slice a
	// ranged name reads.
	query map[string]token.Pos
	// form is each key the file reads with FormValue or PostFormValue, at the first such read.
	form map[string]formRead
	// dynamic is each read whose key is a name the walk cannot resolve, as "<Get|Has|FormValue|
	// PostFormValue>(<name>)" or "query[<name>]".
	dynamic []dynamicRead
}

// formRead is a read of a key with FormValue or PostFormValue: the method and the literal's
// position.
type formRead struct {
	method string
	at     token.Pos
}

// dynamicRead is a read whose key the walk cannot resolve.
type dynamicRead struct {
	site string
	at   token.Pos
}

// element is one string of a string slice of a file.
type element struct {
	text string
	at   token.Pos
}

// readsOf walks file for the query keys it reads.
func readsOf(file *ast.File) reads {
	read := reads{query: map[string]token.Pos{}, form: map[string]formRead{}}
	add := func(into map[string]token.Pos, key string, at token.Pos) {
		if !into[key].IsValid() {
			into[key] = at
		}
	}
	values := queryValueNames(file)
	slicesByName, rangedOver := stringSlices(file)
	// fromSlices adds every element of each slice variable ranged over as a query key, and
	// answers whether it ranged over any.
	fromSlices := func(variable string) bool {
		names, ranged := rangedOver[variable]
		for _, name := range names {
			for _, key := range slicesByName[name] {
				add(read.query, key.text, key.at)
			}
		}
		return ranged
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch expression := node.(type) {
		case *ast.CallExpr:
			selector, ok := expression.Fun.(*ast.SelectorExpr)
			if !ok || len(expression.Args) != 1 {
				return true
			}
			// FormValue and PostFormValue take the request itself, not a url.Values, so they are
			// read on whatever the request is named, as Get and Has are read on whatever holds the
			// values. They are recorded apart, with the method, because a body field names only
			// them and the two read a key from different parts of the request.
			onQuery, onForm := false, false
			switch selector.Sel.Name {
			case "Get", "Has":
				onQuery = isQueryCall(selector.X)
				if name, ok := selector.X.(*ast.Ident); ok && values[name.Name] {
					onQuery = true
				}
			case "FormValue", "PostFormValue":
				onForm = true
			}
			if !onQuery && !onForm {
				return true
			}
			switch argument := expression.Args[0].(type) {
			case *ast.BasicLit:
				text, ok := unquoted(argument)
				switch {
				case !ok:
				case onQuery:
					add(read.query, text, argument.Pos())
				case !read.form[text].at.IsValid():
					read.form[text] = formRead{method: selector.Sel.Name, at: argument.Pos()}
				}
			case *ast.Ident:
				if !fromSlices(argument.Name) {
					read.dynamic = append(read.dynamic, dynamicRead{site: selector.Sel.Name + "(" + argument.Name + ")", at: expression.Pos()})
				}
			}
		case *ast.IndexExpr:
			// The receiver is a name holding url.Values, or the r.URL.Query() call itself:
			// r.URL.Query()["since"] is as live in this package as query["since"] is (asks.go,
			// message_delivery.go, references.go).
			if name, ok := expression.X.(*ast.Ident); !ok || !values[name.Name] {
				if !isQueryCall(expression.X) {
					return true
				}
			}
			switch index := expression.Index.(type) {
			case *ast.BasicLit:
				if text, ok := unquoted(index); ok {
					add(read.query, text, index.Pos())
				}
			case *ast.Ident:
				if !fromSlices(index.Name) {
					read.dynamic = append(read.dynamic, dynamicRead{site: "query[" + index.Name + "]", at: expression.Pos()})
				}
			}
		}
		return true
	})
	return read
}

// isQueryCall reports whether an expression is the r.URL.Query() chain, whatever the request is
// named: a call of no argument of a method named Query. Without it the walk would take
// Header.Get("Authorization") for a query read.
func isQueryCall(expression ast.Expr) bool {
	call, ok := expression.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "Query"
}

// queryValueNames are the names of one file that hold url.Values: a parameter of a declared
// function written url.Values, since a helper takes them as a parameter
// (parseIssuePage(query url.Values)) as often as a handler assigns them, and a name assigned or
// declared with the r.URL.Query() call.
func queryValueNames(file *ast.File) map[string]bool {
	names := map[string]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		switch value := node.(type) {
		case *ast.FuncDecl:
			if value.Type.Params == nil {
				return true
			}
			for _, field := range value.Type.Params.List {
				selector, ok := field.Type.(*ast.SelectorExpr)
				if !ok || selector.Sel.Name != "Values" {
					continue
				}
				if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "url" {
					for _, name := range field.Names {
						names[name.Name] = true
					}
				}
			}
		case *ast.AssignStmt:
			for index, right := range value.Rhs {
				if index < len(value.Lhs) && isQueryCall(right) {
					if name, ok := value.Lhs[index].(*ast.Ident); ok {
						names[name.Name] = true
					}
				}
			}
		case *ast.ValueSpec:
			for index, right := range value.Values {
				if index < len(value.Names) && isQueryCall(right) {
					names[value.Names[index].Name] = true
				}
			}
		}
		return true
	})
	return names
}

// stringSlices are the string slices of one file by name, so a key read over one can be checked
// element by element: delivery.go reads its nine facets as query[facet] over deliveryFacets, and a
// tenth added there with no struct entry is exactly the drift this rule exists to catch. A slice
// is a declared name's value, a composite literal of string literals alone. Inline literals ranged
// over count too (block_links.go ranges over [2]string{"from", "to"}), under a name no source can
// collide with. A loop variable may range over several slices in one file (facet ranges over both
// deliveryFacets and deliveryColorFacets), so it collects every one of them.
func stringSlices(file *ast.File) (byName map[string][]element, rangedOver map[string][]string) {
	byName = map[string][]element{}
	rangedOver = map[string][]string{}
	elementsOf := func(literal *ast.CompositeLit) []element {
		var elements []element
		for _, each := range literal.Elts {
			basic, ok := each.(*ast.BasicLit)
			if !ok {
				return nil
			}
			text, ok := unquoted(basic)
			if !ok {
				return nil
			}
			elements = append(elements, element{text: text, at: basic.Pos()})
		}
		return elements
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if spec, ok := node.(*ast.ValueSpec); ok {
			for index, value := range spec.Values {
				literal, ok := value.(*ast.CompositeLit)
				if !ok || index >= len(spec.Names) {
					continue
				}
				if elements := elementsOf(literal); len(elements) > 0 {
					byName[spec.Names[index].Name] = elements
				}
			}
		}
		loop, ok := node.(*ast.RangeStmt)
		if !ok {
			return true
		}
		variable, named := loop.Value.(*ast.Ident)
		if !named {
			return true
		}
		switch over := loop.X.(type) {
		case *ast.Ident:
			rangedOver[variable.Name] = append(rangedOver[variable.Name], over.Name)
		case *ast.CompositeLit:
			if elements := elementsOf(over); len(elements) > 0 {
				inline := "\x00inline " + variable.Name
				byName[inline] = elements
				rangedOver[variable.Name] = append(rangedOver[variable.Name], inline)
			}
		}
		return true
	})
	return byName, rangedOver
}

// unquoted is the text of literal where it is a string literal, and false for any other.
func unquoted(literal *ast.BasicLit) (string, bool) {
	if literal.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(literal.Value)
	return text, err == nil
}
