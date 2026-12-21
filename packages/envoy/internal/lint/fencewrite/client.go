package fencewrite

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// ClientDir is the Legion daemon's Dispatch client package, relative to the repository root, whose
// directory packages/envoy is the module's: each write the daemon sends Dispatch is a call in one
// of its non-test files.
const ClientDir = "packages/daemon/internal/dispatch"

// clientTransports are the *HTTPClient methods through which the daemon's client sends a request,
// whose bodies forward their callers' method and path, each with the index of its method argument,
// which its path follows: requestThrough and callThrough take the *http.Client they send through
// before the method.
var clientTransports = map[string]int{"request": 1, "requestKeyed": 1, "call": 1, "callKeyed": 1, "requestThrough": 2, "callThrough": 2}

// wildcard is one wildcard of a mux pattern: a route the client's paths name is matched with each
// written `{}`.
var wildcard = regexp.MustCompile(`\{[^}]*\}`)

// ClientCall is one write call of the Legion daemon's client: the file of ClientDir that makes it,
// relative to the repository root, and its line there; the transport method it calls, one of
// clientTransports; its HTTP method as net/http spells it, never GET; and the
// pattern its path builds, each wildcard written {} as Shape writes a route's.
type ClientCall struct {
	File      string
	Line      int
	Transport string
	Method    string
	Pattern   string
}

// Shape is a route's method and pattern as a ClientCall spells the route it calls,
// "<method> <pattern>" with each wildcard of the pattern written {}: a call serves the routes whose
// Shape is its Method, a space and its Pattern.
func Shape(method, pattern string) string {
	return method + " " + wildcard.ReplaceAllString(pattern, "{}")
}

// reportClient reports each write route the daemon's client calls that the walk does not reach
// (walked holds each it does, by name), at the route's declaration, and each call of the client it
// cannot read or match to one route of table, at api's package clause.
func reportClient(pass *analysis.Pass, api *program.Package, table []routes.Route, walked map[string]bool) {
	root, ok := repositoryRoot(pass)
	if !ok {
		program.Report(pass, api.Site(api.Clause), "the rule cannot read the Legion daemon's client %s: the pass names no file of the module", ClientDir)
		return
	}
	calls, problems, err := ReadClient(root)
	if err != nil {
		program.Report(pass, api.Site(api.Clause), "the rule cannot read the Legion daemon's client %s, so cannot tell the write routes it calls: %v", ClientDir, err)
		return
	}
	mounted := map[string][]routes.Route{}
	for _, route := range table {
		shape := Shape(route.Method, route.Pattern)
		mounted[shape] = append(mounted[shape], route)
	}
	for _, call := range calls {
		fitting := mounted[call.Method+" "+call.Pattern]
		if len(fitting) != 1 {
			var names []string
			for _, route := range fitting {
				names = append(names, route.Name())
			}
			problems = append(problems, fmt.Sprintf("%s:%d: %s's %s %s is served by the mounted routes %v, want one", call.File, call.Line, call.Transport, call.Method, call.Pattern, names))
			continue
		}
		if route := fitting[0]; !walked[route.Name()] {
			program.Report(pass, route.Declaration.Site, "the Legion daemon's client writes through %s (%s:%d), which the rule does not walk: "+
				"a write route the daemon calls must be one its credential reaches the fence's wrapper on, its handler a method of package api", route.Name(), call.File, call.Line)
		}
	}
	for _, problem := range problems {
		program.Report(pass, api.Site(api.Clause), "the rule cannot read a write of the Legion daemon's client: %s", problem)
	}
}

// repositoryRoot is the directory that holds packages/envoy, read off a file of the pass that the
// module holds.
func repositoryRoot(pass *analysis.Pass) (string, bool) {
	for _, file := range pass.Files {
		site, ok := report.SiteOf(pass, file.Package)
		if !ok {
			continue
		}
		name := filepath.ToSlash(pass.Fset.PositionFor(file.Package, false).Filename)
		module, cut := strings.CutSuffix(name, "/"+site.Path)
		if !cut {
			continue
		}
		return filepath.Dir(filepath.Dir(filepath.FromSlash(module))), true
	}
	return "", false
}

// ReadClient is every write call the daemon's client makes, read from the source of each non-test
// Go file of ClientDir under root, the repository root, in the order of their names: each call
// <receiver>.<transport>(ctx, http.Method<X>, <path>, …) of a transport method (request,
// requestKeyed, call or callKeyed), or <receiver>.<transport>(ctx, <client>, http.Method<X>,
// <path>, …) of requestThrough or callThrough, on any receiver, whose X is not Get, but in the
// bodies of those six, which forward their callers' method and path; its pattern built from the
// path's string literals, each other operand of the path standing for one wildcard, a query
// dropped. A path may be a call of a function of the package (pathHelpers) that returns one such
// expression. A transport call whose method is no http.Method* name or whose path it cannot read is
// a problem, named by its file and line. It reads no route: a caller matches each call to the route
// whose Shape is the call's method and pattern.
func ReadClient(root string) ([]ClientCall, []string, error) {
	dir := filepath.Join(root, filepath.FromSlash(ClientDir))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	fset := token.NewFileSet()
	var sources []string
	var files []*ast.File
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		// Object resolution ties a path held in a local variable to the statement that declares
		// it (pathExpression).
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			return nil, nil, err
		}
		sources = append(sources, ClientDir+"/"+name)
		files = append(files, file)
	}
	helpers := pathHelpers(files)
	var calls []ClientCall
	var problems []string
	for index, file := range files {
		read, unread := readClientFile(fset, file, sources[index], helpers)
		calls = append(calls, read...)
		problems = append(problems, unread...)
	}
	return calls, problems, nil
}

// pathHelpers is each function of the client's package, by name, whose body is one return
// statement of one value: a call of one as a transport call's path stands for that value, its
// parameters as operands, as outagePath builds a route's path from its project.
func pathHelpers(files []*ast.File) map[string]ast.Expr {
	helpers := map[string]ast.Expr{}
	for _, file := range files {
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Recv != nil || function.Body == nil || len(function.Body.List) != 1 {
				continue
			}
			if returned, ok := function.Body.List[0].(*ast.ReturnStmt); ok && len(returned.Results) == 1 {
				helpers[function.Name.Name] = returned.Results[0]
			}
		}
	}
	return helpers
}

// readClientFile is ReadClient's reading of one parsed file, which its calls and problems name as
// source.
func readClientFile(fset *token.FileSet, file *ast.File, source string, helpers map[string]ast.Expr) ([]ClientCall, []string) {
	var calls []ClientCall
	var problems []string
	ast.Inspect(file, func(node ast.Node) bool {
		if function, ok := node.(*ast.FuncDecl); ok && function.Recv != nil {
			if _, transport := clientTransports[function.Name.Name]; transport {
				return false
			}
		}
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		at, ok := clientTransports[selector.Sel.Name]
		if !ok {
			return true
		}
		line := fset.Position(call.Pos()).Line
		where := fmt.Sprintf("%s:%d: %s.%s", source, line, types.ExprString(selector.X), selector.Sel.Name)
		if len(call.Args) < at+2 {
			problems = append(problems, fmt.Sprintf("%s with %d arguments, want a method at %d and a path after it", where, len(call.Args), at+1))
			return true
		}
		method, ok := methodName(call.Args[at])
		if !ok {
			problems = append(problems, where+"'s method is no http.Method* name")
			return true
		}
		if method == http.MethodGet {
			return true
		}
		expression, ok := pathExpression(file, call.Args[at+1])
		if !ok {
			problems = append(problems, fmt.Sprintf("%s's %s path is no local variable that one := with one value for each name declares and nothing assigns again", where, method))
			return true
		}
		if helper, ok := ast.Unparen(expression).(*ast.CallExpr); ok {
			if name, ok := helper.Fun.(*ast.Ident); ok && helpers[name.Name] != nil {
				expression = helpers[name.Name]
			}
		}
		pattern, ok := pathPattern(expression)
		if !ok {
			problems = append(problems, fmt.Sprintf("%s's %s path is no concatenation of string literals and operands, starting with a literal", where, method))
			return true
		}
		calls = append(calls, ClientCall{File: source, Line: line, Transport: selector.Sel.Name, Method: method, Pattern: pattern})
		return true
	})
	return calls, problems
}

// methodName is the method an http.Method<X> selector names, upper-cased as net/http spells it,
// and false for any other expression.
func methodName(expression ast.Expr) (string, bool) {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	if !ok || !strings.HasPrefix(selector.Sel.Name, "Method") {
		return "", false
	}
	if pkg, ok := selector.X.(*ast.Ident); !ok || pkg.Name != "http" {
		return "", false
	}
	return strings.ToUpper(strings.TrimPrefix(selector.Sel.Name, "Method")), true
}

// pathExpression is the expression a path argument stands for: the argument itself, or, for a
// local variable, the expression its one := declaration gives it. It is false for a variable
// declared otherwise, or assigned again anywhere in file, whose value at the call the declaration
// does not say.
func pathExpression(file *ast.File, argument ast.Expr) (ast.Expr, bool) {
	ident, ok := ast.Unparen(argument).(*ast.Ident)
	if !ok {
		return argument, true
	}
	if ident.Obj == nil || ident.Obj.Kind != ast.Var {
		return nil, false
	}
	declared, ok := ident.Obj.Decl.(*ast.AssignStmt)
	if !ok || declared.Tok != token.DEFINE || len(declared.Lhs) != len(declared.Rhs) {
		return nil, false
	}
	var value ast.Expr
	for index, left := range declared.Lhs {
		if name, ok := left.(*ast.Ident); ok && name.Obj == ident.Obj {
			value = declared.Rhs[index]
		}
	}
	reassigned := false
	ast.Inspect(file, func(node ast.Node) bool {
		assign, ok := node.(*ast.AssignStmt)
		if !ok || assign == declared {
			return true
		}
		for _, left := range assign.Lhs {
			if name, ok := left.(*ast.Ident); ok && name.Obj == ident.Obj {
				reassigned = true
			}
		}
		return true
	})
	return value, value != nil && !reassigned
}

// pathPattern is the pattern a path expression of the client builds: its string literals as
// written and each other operand of the + chain as one wildcard ({}), up to a query's ?. It is
// false for a path that is no + chain of operands whose first is a string literal.
func pathPattern(expression ast.Expr) (string, bool) {
	var operands []ast.Expr
	var flatten func(ast.Expr)
	flatten = func(expression ast.Expr) {
		if binary, ok := ast.Unparen(expression).(*ast.BinaryExpr); ok && binary.Op == token.ADD {
			flatten(binary.X)
			flatten(binary.Y)
			return
		}
		operands = append(operands, ast.Unparen(expression))
	}
	flatten(expression)
	var pattern strings.Builder
	for index, operand := range operands {
		literal, ok := operand.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			if index == 0 {
				return "", false
			}
			pattern.WriteString("{}")
			continue
		}
		text, err := strconv.Unquote(literal.Value)
		if err != nil {
			return "", false
		}
		pattern.WriteString(text)
	}
	built, _, _ := strings.Cut(pattern.String(), "?")
	return built, strings.HasPrefix(built, "/")
}
