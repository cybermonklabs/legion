// Package daemonclient holds the rule that each write call of the Legion daemon's Dispatch client,
// a call of a client transport in a non-test Go file under Dir and outside the transports' own
// bodies, has a method and a path Read can read, else Read reports it, and that Read reports each
// request it finds built or sent there outside those bodies, but a RoundTrip call in a method named
// RoundTrip, which Read trusts to hand on the request it was handed.
package daemonclient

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
)

// Dir is the Legion daemon's Dispatch client package, relative to the repository root, whose
// directory packages/envoy is the module's: each write the daemon sends Dispatch is a call in one
// of its non-test files.
const Dir = "packages/daemon/internal/dispatch"

var clientTransports = map[string]int{"request": 1, "requestKeyed": 1, "call": 1, "callKeyed": 1, "requestThrough": 2, "callThrough": 2}

var wildcard = regexp.MustCompile(`\{[^}]*\}`)

// Call is one write call of the Legion daemon's client: the file of Dir that makes it,
// relative to the repository root, and its line there; the transport method it calls, one of
// clientTransports; its HTTP method as net/http spells it, never GET; and the pattern its path
// builds, each wildcard written {} as Shape writes a route's.
type Call struct {
	File      string
	Line      int
	Transport string
	Method    string
	Pattern   string
}

// Shape is a route's method and pattern as a Call spells the route it calls,
// "<method> <pattern>" with each wildcard of the pattern written {}: the routes whose Shape is a
// call's Method, a space and its Pattern serve the call.
func Shape(method, pattern string) string {
	return method + " " + wildcard.ReplaceAllString(pattern, "{}")
}

// Read is every write call the daemon's client makes, read from the source of each non-test
// Go file under Dir, the directory of its package under root, the repository root, its
// subdirectories included but testdata and those whose name starts with . or _, which the go
// command ignores, in the order filepath.WalkDir visits them: each call of a transport method of
// clientTransports, on any receiver, whose method argument, at the transport's index, is
// http.Method<X> with X not Get, but in the bodies of those transports, which forward their
// callers' method and path; its pattern built from its path, the argument after the method
// (pathPattern: a + chain of string literals and operands, or a fmt.Sprintf of a literal format),
// each operand or verb standing for one wildcard, a query dropped. A path may be a call of a
// function of the same directory's package (pathHelpers) that returns one such expression; a call
// of any identifier of a helper's name, a local or a parameter that shadows it included, is read
// as a call of that helper. A transport call whose method is no http.Method* name, and one with
// another method than Get whose path it cannot read, is a problem, named by its file and line, and
// so is each of these shapes of a send that no transport call shows: a request built or sent
// outside the bodies of the client's transports (sends, called or used as a value, and an
// http.Request literal), but a RoundTrip in a method named RoundTrip, through which a RoundTripper
// hands on a request; a method named like a transport on another type than clientType or outside
// Dir's own package; a transport used other than as the function of a call; and a dot import of
// net/http. It reads no route: a caller matches each call to the route whose Shape is the call's
// method and pattern. It reads no data flow either, so it trusts a send in a transport's body to go
// to the method and path the transport's callers give, and a RoundTrip method to hand on the
// request it is handed unchanged.
func Read(root string) ([]Call, []string, error) {
	dir := filepath.Join(root, filepath.FromSlash(Dir))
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
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		read = append(read, clientFile{source: Dir + "/" + relative, pkg: filepath.ToSlash(filepath.Dir(relative)), file: file})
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
	var calls []Call
	var problems []string
	for _, each := range read {
		calls, problems = readClientFile(fset, each, helpers[each.pkg], calls, problems)
	}
	return calls, problems, nil
}

type clientFile struct {
	source string
	pkg    string
	file   *ast.File
}

const clientType = "HTTPClient"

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

func readClientFile(fset *token.FileSet, read clientFile, helpers map[string]ast.Expr, calls []Call, problems []string) ([]Call, []string) {
	file, source := read.file, read.source
	at := func(node ast.Node) string {
		return fmt.Sprintf("%s:%d", source, fset.Position(node.Pos()).Line)
	}
	httpNames := map[string]bool{}
	for _, spec := range file.Imports {
		if path, _ := strconv.Unquote(spec.Path.Value); path != "net/http" {
			continue
		}
		switch {
		case spec.Name == nil:
			httpNames["http"] = true
		case spec.Name.Name == ".":
			problems = append(problems, fmt.Sprintf("%s: a dot import of net/http, whose sends the reader cannot tell from other calls", at(spec)))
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
		transport, roundTrip := false, false
		if function, ok := declaration.(*ast.FuncDecl); ok && function.Recv != nil {
			_, named := clientTransports[function.Name.Name]
			receiver := receiverName(function)
			switch {
			case named && receiver == clientType && read.pkg == ".":
				transport = true
			case named:
				problems = append(problems, fmt.Sprintf("%s: the method %s of %s is named like a transport of the client, which only %s of %s declares: the reader reads a call of that name as a call of the client's transport, and this method's body as no transport's", at(function), function.Name.Name, receiver, clientType, Dir))
			}
			roundTrip = function.Name.Name == "RoundTrip"
		}
		ast.Inspect(declaration, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SelectorExpr:
				if _, named := clientTransports[node.Sel.Name]; named {
					if !called[node] {
						problems = append(problems, fmt.Sprintf("%s: the transport %s is used other than as the function of a call, so the reader cannot read the method and path it sends", at(node), types.ExprString(node)))
					}
				} else if send, ok := sends(node, httpNames); ok && !transport && (!roundTrip || send != "RoundTrip") {
					if called[node] {
						problems = append(problems, fmt.Sprintf("%s: %s builds or sends a request outside the bodies of the client's transports (clientTransports), so the reader cannot read its method and path", at(node), types.ExprString(node)))
					} else {
						problems = append(problems, fmt.Sprintf("%s: the send %s is used other than as the function of a call, so the reader cannot read the method and path it sends", at(node), types.ExprString(node)))
					}
				}
			case *ast.CompositeLit:
				if name, ok := packageFunction(node.Type, httpNames); ok && name == "Request" && !transport {
					problems = append(problems, fmt.Sprintf("%s: an http.Request built outside the bodies of the client's transports, so the reader cannot read its method and path", at(node)))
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

func receiverName(function *ast.FuncDecl) string {
	receiver := function.Recv.List[0].Type
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver = star.X
	}
	return types.ExprString(receiver)
}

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

func readTransportCall(fset *token.FileSet, file *ast.File, source string, helpers map[string]ast.Expr, httpNames map[string]bool, call *ast.CallExpr, calls []Call, problems []string) ([]Call, []string) {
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
		return calls, append(problems, fmt.Sprintf("%s's %s path is no concatenation of string literals and operands, starting with a literal, nor a fmt.Sprintf of a literal format whose every %% starts a verb the reader reads, one for each argument, that builds a path starting with /", where, method))
	}
	return append(calls, Call{File: source, Line: line, Transport: selector.Sel.Name, Method: method, Pattern: pattern}), problems
}

func methodName(expression ast.Expr, httpNames map[string]bool) (string, bool) {
	name, ok := packageFunction(ast.Unparen(expression), httpNames)
	if !ok || !strings.HasPrefix(name, "Method") {
		return "", false
	}
	return strings.ToUpper(strings.TrimPrefix(name, "Method")), true
}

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

func pathPattern(expression ast.Expr) (string, bool) {
	built, ok, sprintf := sprintfPattern(expression)
	if !sprintf {
		built, ok = concatenationPattern(expression)
	}
	built, _, _ = strings.Cut(built, "?")
	return built, ok && strings.HasPrefix(built, "/")
}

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

var formatVerb = regexp.MustCompile(`%%|%[-+# 0]*[0-9]*(?:\.[0-9]+)?[a-zA-Z]`)

var fmtName = map[string]bool{"fmt": true}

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
