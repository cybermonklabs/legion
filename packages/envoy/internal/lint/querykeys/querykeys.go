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

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/routes"
)

var Analyzer = &analysis.Analyzer{
	Name:     "querykeys",
	Doc:      "reports a key a non-test file of internal/dispatch/api reads from the query, or with FormValue or PostFormValue, that no parameters struct of the routes it serves names (for a key read only with FormValue or PostFormValue, nor the body of a multipart route it serves) and querykeys.Exceptions does not list",
	Requires: []*analysis.Analyzer{routes.Analyzer},
	Run:      run,
}

var Exceptions = map[string]string{
	"session": "the global parameter openapi.go adds to every operation (actingPerson)",
	"cursor":  "read only to refuse it, 400 INVALID_QUERY (parseIssuePage)",

	"component":    deliveryViewKey,
	"deployed":     deliveryViewKey,
	"parent_agent": deliveryViewKey,
	"rework":       deliveryViewKey,
}

const deliveryViewKey = "a key of a delivery live view's query, which no route takes (parseDeliverySelection)"

var ReadsThroughAHelper = []string{
	`artifacts.go: FormValue(field)`,
	`delivery.go: Get(name)`,
	`delivery.go: Has(name)`,
	`server.go: query[field]`,
	`server.go: query[field]`,
	`issue_as_of.go: Has(parameter)`,
	`server.go: query[asOfParameter]`,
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

type named struct{ params, bodies map[string]bool }

func newNamed() named { return named{params: map[string]bool{}, bodies: map[string]bool{}} }

func (n named) add(other named) {
	maps.Copy(n.params, other.params)
	maps.Copy(n.bodies, other.bodies)
}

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

type reads struct {
	query   map[string]token.Pos
	form    map[string]formRead
	dynamic []dynamicRead
}

type formRead struct {
	method string
	at     token.Pos
}

type dynamicRead struct {
	site string
	at   token.Pos
}

type element struct {
	text string
	at   token.Pos
}

func readsOf(file *ast.File) reads {
	read := reads{query: map[string]token.Pos{}, form: map[string]formRead{}}
	add := func(into map[string]token.Pos, key string, at token.Pos) {
		if !into[key].IsValid() {
			into[key] = at
		}
	}
	values := queryValueNames(file)
	slicesByName, rangedOver := stringSlices(file)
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

func isQueryCall(expression ast.Expr) bool {
	call, ok := expression.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "Query"
}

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

func unquoted(literal *ast.BasicLit) (string, bool) {
	if literal.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(literal.Value)
	return text, err == nil
}
