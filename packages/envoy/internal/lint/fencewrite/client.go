package fencewrite

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"net/http"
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
// clientTransports; its HTTP method as net/http spells it, never GET; and the pattern its path
// builds, each wildcard written {} as Shape writes a route's.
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
// Go file under ClientDir, the directory of its package under root, the repository root, its
// subdirectories included but testdata and those whose name starts with . or _, which the go
// command ignores, in the order filepath.WalkDir visits them: each call of a transport method of
// clientTransports, on any receiver, whose method argument, at the transport's index, is
// http.Method<X> with X not Get, but in the bodies of those transports, which forward their
// callers' method and path; its pattern built from its path, the argument after the method
// (pathPattern: a + chain of string literals and operands, or a fmt.Sprintf of a literal format),
// each operand or verb standing for one wildcard, a query dropped. A path may be a call of a
// function of the same directory's package (pathHelpers) that returns one such expression. A
// transport call whose method is no http.Method* name or whose path it cannot read is a problem,
// named by its file and line, and so is each of these shapes of a send that no transport call
// shows: a request built or sent outside the bodies of the client's transports (sends, called or
// used as a value, and an http.Request literal), but a RoundTrip in a method named RoundTrip,
// through which a RoundTripper hands on a request; a method named like a transport on another type
// than clientType or outside ClientDir's own package; a transport used other than as the function
// of a call; and a dot import of net/http. It reads no route: a caller matches each call to the
// route whose Shape is the call's method and pattern.
func ReadClient(root string) ([]ClientCall, []string, error) {
	dir := filepath.Join(root, filepath.FromSlash(ClientDir))
	// WalkDir takes a directory given through a symbolic link for a file, so the walk starts where
	// the link leads.
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	fset := token.NewFileSet()
	var read []clientFile
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != dir && (name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		// Object resolution ties a path held in a local variable to the statement that declares
		// it (pathExpression).
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		read = append(read, clientFile{source: ClientDir + "/" + relative, pkg: filepath.ToSlash(filepath.Dir(relative)), file: file})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	packages := map[string][]*ast.File{}
	for _, each := range read {
		packages[each.pkg] = append(packages[each.pkg], each.file)
	}
	helpers := map[string]map[string]ast.Expr{}
	for pkg, files := range packages {
		helpers[pkg] = pathHelpers(files)
	}
	var calls []ClientCall
	var problems []string
	for _, each := range read {
		calls, problems = readClientFile(fset, each, helpers[each.pkg], calls, problems)
	}
	return calls, problems, nil
}

// clientFile is one parsed file of ReadClient: source names it relative to the repository root,
// and pkg is its directory relative to ClientDir, "." for the client's own package.
type clientFile struct {
	source string
	pkg    string
	file   *ast.File
}

// clientType is the type whose methods clientTransports names, in ClientDir's own package.
const clientType = "HTTPClient"

// pathHelpers is each function of one package of the client's directory, by name, whose body is
// one return statement of one value: a call of one as a transport call's path stands for that
// value, its parameters as operands, as outagePath builds a route's path from its project.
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

// readClientFile is ReadClient's reading of one parsed file, whose calls and problems it appends.
func readClientFile(fset *token.FileSet, read clientFile, helpers map[string]ast.Expr, calls []ClientCall, problems []string) ([]ClientCall, []string) {
	file, source := read.file, read.source
	at := func(node ast.Node) string {
		return fmt.Sprintf("%s:%d", source, fset.Position(node.Pos()).Line)
	}
	// httpNames are the names file imports net/http under. A name it does not import there is no
	// package of net/http in file, though another file of its package may declare a variable of
	// that name: http.Do there is a method, which sends reads by its name alone.
	httpNames := map[string]bool{}
	for _, spec := range file.Imports {
		if path, _ := strconv.Unquote(spec.Path.Value); path != "net/http" {
			continue
		}
		switch {
		case spec.Name == nil:
			httpNames["http"] = true
		case spec.Name.Name == ".":
			problems = append(problems, fmt.Sprintf("%s: a dot import of net/http, whose sends the rule cannot tell from other calls", at(spec)))
		case spec.Name.Name != "_":
			httpNames[spec.Name.Name] = true
		}
	}
	called := map[*ast.SelectorExpr]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
				called[selector] = true
			}
		}
		return true
	})
	for _, declaration := range file.Decls {
		// transport is whether declaration is the body of one of the client's transports, which
		// forwards its callers' method and path and may send; roundTrip is whether it is a method
		// named RoundTrip, as a RoundTripper's is, whose RoundTrip calls hand on a request.
		transport, roundTrip := false, false
		if function, ok := declaration.(*ast.FuncDecl); ok && function.Recv != nil {
			_, named := clientTransports[function.Name.Name]
			receiver := receiverName(function)
			switch {
			case named && receiver == clientType && read.pkg == ".":
				transport = true
			case named:
				problems = append(problems, fmt.Sprintf("%s: the method %s of %s is named like a transport of the client, which only %s of %s declares: the rule reads a call of that name as a call of the client's transport, and this method's body as no transport's", at(function), function.Name.Name, receiver, clientType, ClientDir))
			}
			roundTrip = function.Name.Name == "RoundTrip"
		}
		ast.Inspect(declaration, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SelectorExpr:
				if _, named := clientTransports[node.Sel.Name]; named {
					if !called[node] {
						problems = append(problems, fmt.Sprintf("%s: the transport %s is used other than as the function of a call, so the rule cannot read the method and path it sends", at(node), types.ExprString(node)))
					}
				} else if send, ok := sends(node, httpNames); ok && !transport && (!roundTrip || send != "RoundTrip") {
					if called[node] {
						problems = append(problems, fmt.Sprintf("%s: %s builds or sends a request outside the bodies of the client's transports (clientTransports), so the rule cannot read its method and path", at(node), types.ExprString(node)))
					} else {
						problems = append(problems, fmt.Sprintf("%s: the send %s is used other than as the function of a call, so the rule cannot read the method and path it sends", at(node), types.ExprString(node)))
					}
				}
			case *ast.CompositeLit:
				if name, ok := packageFunction(node.Type, httpNames); ok && name == "Request" && !transport {
					problems = append(problems, fmt.Sprintf("%s: an http.Request built outside the bodies of the client's transports, so the rule cannot read its method and path", at(node)))
				}
			case *ast.CallExpr:
				if !transport {
					calls, problems = readTransportCall(fset, file, source, helpers, httpNames, node, calls, problems)
				}
			}
			return true
		})
	}
	return calls, problems
}

// receiverName is the name of the type function is a method of, its pointer dropped, or its
// receiver as written where that is no plain type name.
func receiverName(function *ast.FuncDecl) string {
	receiver := function.Recv.List[0].Type
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver = star.X
	}
	return types.ExprString(receiver)
}

// packageFunction is the name expression selects through an identifier named one of pkgNames that
// the parser resolved to no declaration of its file, as it leaves a package's name, and false for
// any other expression, a selector of a local variable of such a name among them.
func packageFunction(expression ast.Expr, pkgNames map[string]bool) (string, bool) {
	selector, ok := expression.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	pkg, ok := selector.X.(*ast.Ident)
	if !ok || !pkgNames[pkg.Name] || pkg.Obj != nil {
		return "", false
	}
	return selector.Sel.Name, true
}

// sends is the name of the send that function names, where function is a call's function or a value
// and httpNames the names its file imports net/http under: a function of net/http that builds or
// sends a request (NewRequest, NewRequestWithContext, Get, Head, Post, PostForm), or a method that
// sends one, on whatever receiver (Do, Post and PostForm of *http.Client, RoundTrip of an
// http.RoundTripper). The rule reads no types, so a method of another type of one of those names,
// sync.Once's Do among them, is taken for a send too: a false report fails the vet where a missed
// send would pass it. The methods Get and Head of *http.Client are left out: they send no write,
// and a method named Get is as often a read of a header or a query, which the rule could not tell
// from them.
func sends(function ast.Expr, httpNames map[string]bool) (string, bool) {
	if name, ok := packageFunction(function, httpNames); ok {
		switch name {
		case "NewRequest", "NewRequestWithContext", "Get", "Head", "Post", "PostForm":
			return name, true
		}
		return "", false
	}
	selector, ok := function.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	switch selector.Sel.Name {
	case "Do", "Post", "PostForm", "RoundTrip":
		return selector.Sel.Name, true
	}
	return "", false
}

// readTransportCall reads call where it is a call of a transport of the client, appending the write
// it makes or the problem that keeps it from being read; httpNames are the names file imports
// net/http under.
func readTransportCall(fset *token.FileSet, file *ast.File, source string, helpers map[string]ast.Expr, httpNames map[string]bool, call *ast.CallExpr, calls []ClientCall, problems []string) ([]ClientCall, []string) {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return calls, problems
	}
	at, ok := clientTransports[selector.Sel.Name]
	if !ok {
		return calls, problems
	}
	line := fset.Position(call.Pos()).Line
	where := fmt.Sprintf("%s:%d: %s.%s", source, line, types.ExprString(selector.X), selector.Sel.Name)
	if len(call.Args) < at+2 {
		return calls, append(problems, fmt.Sprintf("%s with %d arguments, want its method as argument %d and its path after it", where, len(call.Args), at+1))
	}
	method, ok := methodName(call.Args[at], httpNames)
	if !ok {
		return calls, append(problems, where+"'s method is no http.Method* name")
	}
	if method == http.MethodGet {
		return calls, problems
	}
	expression, ok := pathExpression(file, call.Args[at+1])
	if !ok {
		return calls, append(problems, fmt.Sprintf("%s's %s path is no local variable that one := with one value for each name declares and nothing assigns again", where, method))
	}
	if helper, ok := ast.Unparen(expression).(*ast.CallExpr); ok {
		if name, ok := helper.Fun.(*ast.Ident); ok && helpers[name.Name] != nil {
			expression = helpers[name.Name]
		}
	}
	pattern, ok := pathPattern(expression)
	if !ok {
		return calls, append(problems, fmt.Sprintf("%s's %s path is no concatenation of string literals and operands, starting with a literal, nor a fmt.Sprintf of a literal format whose every %% starts a verb the rule reads, one for each argument, that builds a path starting with /", where, method))
	}
	return append(calls, ClientCall{File: source, Line: line, Transport: selector.Sel.Name, Method: method, Pattern: pattern}), problems
}

// methodName is the method an http.Method<X> selector names, net/http imported under one of
// httpNames, upper-cased as net/http spells it, and false for any other expression.
func methodName(expression ast.Expr, httpNames map[string]bool) (string, bool) {
	name, ok := packageFunction(ast.Unparen(expression), httpNames)
	if !ok || !strings.HasPrefix(name, "Method") {
		return "", false
	}
	return strings.ToUpper(strings.TrimPrefix(name, "Method")), true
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

// pathPattern is the pattern a path expression of the client builds: for a fmt.Sprintf call, its
// sprintfPattern, and for any other expression its concatenationPattern; up to a query's ?. It is
// false where either is, or for a pattern that does not start with /.
func pathPattern(expression ast.Expr) (string, bool) {
	built, ok, sprintf := sprintfPattern(expression)
	if !sprintf {
		built, ok = concatenationPattern(expression)
	}
	built, _, _ = strings.Cut(built, "?")
	return built, ok && strings.HasPrefix(built, "/")
}

// concatenationPattern is the pattern of a + chain: its string literals as written and each other
// operand as one wildcard ({}). It is false for a chain whose first operand is no string literal.
func concatenationPattern(expression ast.Expr) (string, bool) {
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
	return pattern.String(), true
}

// formatVerb is one verb of a fmt format, with flags and a width and precision written as numbers,
// or the escaped %%. A % it does not match, as one that starts a * width or an [n] index, is left
// in the format, and sprintfPattern refuses a format that keeps one.
var formatVerb = regexp.MustCompile(`%%|%[-+# 0]*[0-9]*(?:\.[0-9]+)?[a-zA-Z]`)

// fmtName is the one name sprintfPattern takes fmt under: a call of Sprintf through another name is
// no fmt.Sprintf to it, so its path is refused.
var fmtName = map[string]bool{"fmt": true}

// sprintfPattern reads expression where it is a call of fmt.Sprintf (sprintf true): its literal
// format with each verb written {} and %% written %, and ok false where the call has no format or
// spreads its arguments (args...), the format is no string literal or holds a % that starts no
// formatVerb, or its verbs are not one for each argument after it.
func sprintfPattern(expression ast.Expr) (pattern string, ok, sprintf bool) {
	call, isCall := ast.Unparen(expression).(*ast.CallExpr)
	if !isCall {
		return "", false, false
	}
	if name, ok := packageFunction(call.Fun, fmtName); !ok || name != "Sprintf" {
		return "", false, false
	}
	if len(call.Args) == 0 || call.Ellipsis.IsValid() {
		return "", false, true
	}
	literal, isLiteral := ast.Unparen(call.Args[0]).(*ast.BasicLit)
	if !isLiteral || literal.Kind != token.STRING {
		return "", false, true
	}
	format, err := strconv.Unquote(literal.Value)
	if err != nil || strings.Contains(formatVerb.ReplaceAllLiteralString(format, ""), "%") {
		return "", false, true
	}
	verbs := 0
	built := formatVerb.ReplaceAllStringFunc(format, func(verb string) string {
		if verb == "%%" {
			return "%"
		}
		verbs++
		return "{}"
	})
	return built, verbs == len(call.Args)-1, true
}
