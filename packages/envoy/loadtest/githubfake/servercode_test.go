package githubfake_test

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// serverCode is the non-test Go of the Dispatch server: cmd/dispatch and every package of the
// module it imports, directly or through another, each file as go build compiles it for this
// platform with no tag of its own (go/build's MatchFile), so a file only a tagged build holds is
// left out. Its GitHub clients, each package whose client flag is set, are the packages that build
// requests on the API base the server reads (apiBase): every request the server sends to GitHub's
// API is one a function of theirs builds, through net/http or go-github.
type serverCode struct {
	fset    *token.FileSet
	module  string
	pkgs    map[string]*codePackage
	funcs   []*codeFunc
	methods map[string][]*codeFunc
	apiBase *apiBaseFlow
}

type codePackage struct {
	path, rel, name string
	client          bool
	files           []*codeFile
	values          map[string]valueDecl
	types           map[string]typeDecl
	funcs           map[string]*codeFunc
}

type valueDecl struct {
	expr ast.Expr
	file *codeFile
}

type typeDecl struct {
	spec *ast.TypeSpec
	file *codeFile
}

type codeFile struct {
	pkg     *codePackage
	file    *ast.File
	imports map[string]string
}

// codeFunc is one function or method: its key (the package under the module, the receiver's type
// and the name), its parameters, and each local name's assignments.
type codeFunc struct {
	key      string
	pkg      *codePackage
	file     *codeFile
	decl     *ast.FuncDecl
	recv     string
	recvName string
	params   []param
	locals   map[string][]local
	types    map[string]ast.Expr
}

type param struct {
	name string
	typ  ast.Expr
}

// local is one value a local name is given: an expression, or one value of a multi-value call or
// a range (opaque), which only the names it reads say anything of.
type local struct {
	expr   ast.Expr
	opaque bool
	index  int
}

// theServerCode is the reading of the server's code that every test of the binary shares, made
// once: the code itself, each request it sends, each site whose path it cannot read, each request
// whose method it cannot read, each place it makes a GraphQL query, and each path the GitHub proxy
// forwards.
var theServerCode = sync.OnceValue(func() serverReading {
	code, err := readServerCode()
	if err != nil {
		return serverReading{err: err}
	}
	reads, err := proxyReads(code)
	if err != nil {
		return serverReading{err: err}
	}
	calls, unread, problems := serverCalls(code)
	return serverReading{code: code, calls: calls, unread: unread, problems: problems, queries: serverQueries(code), proxyReads: reads}
})

// proxyPackage is the server's GitHub proxy, which forwards the web app's reads to GitHub.
const proxyPackage = "internal/dispatch/githubapi"

// proxyReads is a path of each read the GitHub proxy forwards, made from the proxy's own pattern,
// readable (internal/dispatch/githubapi/proxy.go): one path for each way through the pattern's
// alternatives, with the pattern's first two groups acme and widgets, its group checks the head
// headSHA, and each number 7.
func proxyReads(code *serverCode) ([]string, error) {
	const patternVar = "readable"
	pkg := code.pkgs[code.module+"/"+proxyPackage]
	if pkg == nil {
		return nil, fmt.Errorf("the server's code holds no %s, whose pattern names the proxy's reads", proxyPackage)
	}
	decl, ok := pkg.values[patternVar]
	call, isCall := decl.expr.(*ast.CallExpr)
	if !ok || !isCall || len(call.Args) != 1 {
		return nil, fmt.Errorf("%s declares no %s = regexp.MustCompile(<pattern>)", proxyPackage, patternVar)
	}
	literal, isLiteral := call.Args[0].(*ast.BasicLit)
	if !isLiteral {
		return nil, fmt.Errorf("%s's %s compiles no literal pattern", proxyPackage, patternVar)
	}
	pattern, err := strconv.Unquote(literal.Value)
	if err != nil {
		return nil, fmt.Errorf("unquote %s's %s: %w", proxyPackage, patternVar, err)
	}
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil, fmt.Errorf("parse %s's %s %q: %w", proxyPackage, patternVar, pattern, err)
	}
	var reads []string
	for _, path := range patternExamples(parsed, map[string]string{"1": "acme", "2": "widgets", "checks": headSHA}) {
		reads = append(reads, "/"+path)
	}
	return reads, nil
}

// patternExamples is one string re matches for each way through its alternatives: a group's text
// where groups names it, by its name or its number, and otherwise each literal, one character of
// each class (7 where it holds digits, a where it holds lower-case letters), a for any character,
// and each repeated part as often as its least count, or both not at all and once where that is 0.
func patternExamples(re *syntax.Regexp, groups map[string]string) []string {
	switch re.Op {
	case syntax.OpLiteral:
		return []string{string(re.Rune)}
	case syntax.OpCharClass:
		for _, want := range []rune{'7', 'a'} {
			for i := 0; i+1 < len(re.Rune); i += 2 {
				if re.Rune[i] <= want && want <= re.Rune[i+1] {
					return []string{string(want)}
				}
			}
		}
		return []string{string(re.Rune[0])}
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return []string{"a"}
	case syntax.OpCapture:
		if text, ok := groups[re.Name]; ok && re.Name != "" {
			return []string{text}
		}
		if text, ok := groups[strconv.Itoa(re.Cap)]; ok {
			return []string{text}
		}
		return patternExamples(re.Sub[0], groups)
	case syntax.OpConcat:
		examples := []string{""}
		for _, sub := range re.Sub {
			examples = followedBy(examples, patternExamples(sub, groups))
		}
		return examples
	case syntax.OpAlternate:
		var examples []string
		for _, sub := range re.Sub {
			examples = append(examples, patternExamples(sub, groups)...)
		}
		return examples
	case syntax.OpPlus, syntax.OpStar, syntax.OpQuest, syntax.OpRepeat:
		least := 1
		switch re.Op {
		case syntax.OpStar, syntax.OpQuest:
			least = 0
		case syntax.OpRepeat:
			least = re.Min
		}
		parts := patternExamples(re.Sub[0], groups)
		repeated := []string{""}
		for range max(least, 1) {
			repeated = followedBy(repeated, parts)
		}
		if least == 0 {
			return append([]string{""}, repeated...)
		}
		return repeated
	default:
		return []string{""}
	}
}

// followedBy is each of prefixes followed by each of parts.
func followedBy(prefixes, parts []string) []string {
	var out []string
	for _, prefix := range prefixes {
		for _, part := range parts {
			out = append(out, prefix+part)
		}
	}
	return out
}

type serverReading struct {
	err        error
	code       *serverCode
	calls      []serverCall
	unread     map[string][]string
	problems   []string
	queries    []serverQuery
	proxyReads []string
}

// readingOf is the shared reading of the server's code, which t cannot run without.
func readingOf(t *testing.T) serverReading {
	t.Helper()
	reading := theServerCode()
	if reading.err != nil {
		t.Fatalf("UNKNOWN: %v", reading.err)
	}
	return reading
}

// readServerCode parses the server's code from the module's directory, two levels up: the
// checkout under go test, the go_tree of packages/envoy under Bazel.
func readServerCode() (*serverCode, error) {
	module := strings.TrimSuffix(reflect.TypeFor[githubfake.Fake]().PkgPath(), "/loadtest/githubfake")
	code := &serverCode{fset: token.NewFileSet(), module: module, pkgs: map[string]*codePackage{}, methods: map[string][]*codeFunc{}}
	queue := []string{"cmd/dispatch"}
	seen := map[string]bool{"cmd/dispatch": true}
	for len(queue) > 0 {
		rel := queue[0]
		queue = queue[1:]
		dir := filepath.Join("..", "..", filepath.FromSlash(rel))
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("read %s, a package of the server: %w", rel, err)
		}
		pkg := &codePackage{
			path: module + "/" + rel, rel: rel,
			values: map[string]valueDecl{}, types: map[string]typeDecl{}, funcs: map[string]*codeFunc{},
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			built, err := build.Default.MatchFile(dir, name)
			if err != nil {
				return nil, fmt.Errorf("read the build constraints of %s/%s: %w", rel, name, err)
			}
			if !built {
				continue
			}
			parsed, err := parser.ParseFile(code.fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				return nil, fmt.Errorf("parse %s/%s: %w", rel, name, err)
			}
			pkg.name = parsed.Name.Name
			file := &codeFile{pkg: pkg, file: parsed, imports: map[string]string{}}
			for _, spec := range parsed.Imports {
				path, _ := strconv.Unquote(spec.Path.Value)
				if under, ok := strings.CutPrefix(path, module+"/"); ok && !seen[under] {
					seen[under] = true
					queue = append(queue, under)
				}
			}
			pkg.files = append(pkg.files, file)
		}
		if len(pkg.files) == 0 {
			return nil, fmt.Errorf("%s holds no file of the server's build", rel)
		}
		code.pkgs[pkg.path] = pkg
	}
	for _, pkg := range code.pkgs {
		for _, file := range pkg.files {
			code.index(file)
		}
	}
	code.apiBase = readAPIBase(code)
	if len(code.apiBase.clients) == 0 {
		return nil, fmt.Errorf("the server's code builds no request on %s that this reading finds (read at %v), so its GitHub clients were not read", apiBaseSetting, code.apiBase.sources)
	}
	for rel := range code.apiBase.clients {
		code.pkgs[module+"/"+rel].client = true
	}
	return code, nil
}

// index names file's imports, as its package names them, and holds its declarations.
func (code *serverCode) index(file *codeFile) {
	for _, spec := range file.file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		name := path[strings.LastIndex(path, "/")+1:]
		if parts := strings.Split(path, "/"); len(parts) > 1 && len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
			name = parts[len(parts)-2]
		}
		if pkg := code.pkgs[path]; pkg != nil {
			name = pkg.name
		}
		if spec.Name != nil {
			name = spec.Name.Name
		}
		file.imports[name] = path
	}
	pkg := file.pkg
	for _, decl := range file.file.Decls {
		switch decl := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.ValueSpec:
					if len(spec.Values) == len(spec.Names) {
						for i, name := range spec.Names {
							pkg.values[name.Name] = valueDecl{expr: spec.Values[i], file: file}
						}
					}
				case *ast.TypeSpec:
					pkg.types[spec.Name.Name] = typeDecl{spec: spec, file: file}
				}
			}
		case *ast.FuncDecl:
			if decl.Body == nil {
				continue
			}
			fn := &codeFunc{pkg: pkg, file: file, decl: decl, params: paramsOf(decl.Type), locals: map[string][]local{}, types: map[string]ast.Expr{}}
			name := decl.Name.Name
			if decl.Recv != nil && len(decl.Recv.List) == 1 {
				fn.recv = typeName(decl.Recv.List[0].Type)
				if names := decl.Recv.List[0].Names; len(names) == 1 {
					fn.recvName = names[0].Name
				}
				name = fn.recv + "." + name
				code.methods[decl.Name.Name] = append(code.methods[decl.Name.Name], fn)
			}
			fn.key = pkg.rel + "." + name
			collectLocals(fn, decl.Body)
			pkg.funcs[name] = fn
			code.funcs = append(code.funcs, fn)
		}
	}
}

func typeName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.StarExpr:
		return typeName(expr.X)
	case *ast.IndexExpr:
		return typeName(expr.X)
	case *ast.IndexListExpr:
		return typeName(expr.X)
	case *ast.Ident:
		return expr.Name
	}
	return ""
}

func paramsOf(fn *ast.FuncType) []param {
	var params []param
	for _, field := range fn.Params.List {
		if len(field.Names) == 0 {
			params = append(params, param{typ: field.Type})
		}
		for _, name := range field.Names {
			params = append(params, param{name: name.Name, typ: field.Type})
		}
	}
	return params
}

// collectLocals holds each value body gives a name, in every function literal of it too: one
// name in two scopes is read as one, which can only add alternatives.
func collectLocals(fn *codeFunc, body ast.Node) {
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			if node.Tok != token.DEFINE && node.Tok != token.ASSIGN {
				return true
			}
			for i, lhs := range node.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || id.Name == "_" {
					continue
				}
				if len(node.Lhs) == len(node.Rhs) {
					fn.locals[id.Name] = append(fn.locals[id.Name], local{expr: node.Rhs[i]})
				} else if len(node.Rhs) == 1 {
					fn.locals[id.Name] = append(fn.locals[id.Name], local{expr: node.Rhs[0], opaque: true, index: i})
				}
			}
		case *ast.ValueSpec:
			for i, name := range node.Names {
				if node.Type != nil {
					fn.types[name.Name] = node.Type
				}
				switch {
				case len(node.Values) == len(node.Names):
					fn.locals[name.Name] = append(fn.locals[name.Name], local{expr: node.Values[i]})
				case len(node.Values) == 1:
					fn.locals[name.Name] = append(fn.locals[name.Name], local{expr: node.Values[0], opaque: true, index: i})
				}
			}
		case *ast.RangeStmt:
			for _, expr := range []ast.Expr{node.Key, node.Value} {
				if id, ok := expr.(*ast.Ident); ok && id.Name != "_" {
					fn.locals[id.Name] = append(fn.locals[id.Name], local{expr: node.X, opaque: true, index: -1})
				}
			}
		}
		return true
	})
}

// part is a piece of what an expression's text can be: literal text, a hole the code fills at run
// time, or the value of a string parameter (owner's parameter at index param), which the
// function's callers give.
type part struct {
	text  string
	hole  bool
	owner *ast.FuncType
	param int
}

// alt is one text an expression can be.
type alt []part

// maxAlts bounds the texts one expression is read as, where assignments multiply them.
const maxAlts = 64

var holeAlt = []alt{{{hole: true}}}

// frame is a function or function literal whose body is being read: its parameters.
type frame struct {
	owner  *ast.FuncType
	params []param
}

// reader reads expressions of one function, inside the function literals of frames, or of a
// package's declarations where fn is nil. bound holds the values an inlined function's parameters
// were given.
type reader struct {
	code   *serverCode
	fn     *codeFunc
	file   *codeFile
	frames []frame
	bound  map[string][]alt
	depth  int
}

func (r *reader) enter(lit *ast.FuncLit) *reader {
	inner := *r
	inner.frames = append(slices.Clip(r.frames), frame{owner: lit.Type, params: paramsOf(lit.Type)})
	return &inner
}

// paramOf is the frame and index of the parameter name, the innermost that names it.
func (r *reader) paramOf(name string) (frame, int, bool) {
	for i := len(r.frames) - 1; i >= 0; i-- {
		for j, p := range r.frames[i].params {
			if p.name == name {
				return r.frames[i], j, true
			}
		}
	}
	return frame{}, 0, false
}

// isLocal is whether name is a value of the function rather than a package's name.
func (r *reader) isLocal(name string) bool {
	if _, _, ok := r.paramOf(name); ok {
		return true
	}
	if _, ok := r.bound[name]; ok {
		return true
	}
	if r.fn == nil {
		return false
	}
	_, assigned := r.fn.locals[name]
	return assigned || name == r.fn.recvName
}

func cross(left, right []alt) []alt {
	out := make([]alt, 0, min(len(left)*len(right), maxAlts))
	for _, l := range left {
		for _, rr := range right {
			if len(out) == maxAlts {
				return out
			}
			out = append(out, append(slices.Clip(l), rr...))
		}
	}
	return out
}

// eval is each text expr can be.
func (r *reader) eval(expr ast.Expr, visiting map[ast.Node]bool) []alt {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if expr.Kind == token.STRING {
			text, err := strconv.Unquote(expr.Value)
			if err == nil {
				return []alt{{{text: text}}}
			}
		}
	case *ast.ParenExpr:
		return r.eval(expr.X, visiting)
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			return cross(r.eval(expr.X, visiting), r.eval(expr.Y, visiting))
		}
	case *ast.Ident:
		return r.ident(expr.Name, visiting)
	case *ast.SelectorExpr:
		if id, ok := expr.X.(*ast.Ident); ok && !r.isLocal(id.Name) {
			if path, ok := r.file.imports[id.Name]; ok {
				if method, ok := strings.CutPrefix(expr.Sel.Name, "Method"); ok && path == "net/http" {
					return []alt{{{text: strings.ToUpper(method)}}}
				}
				if pkg := r.code.pkgs[path]; pkg != nil {
					if value, ok := pkg.values[expr.Sel.Name]; ok && !visiting[value.expr] {
						visiting[value.expr] = true
						defer delete(visiting, value.expr)
						return (&reader{code: r.code, file: value.file}).eval(value.expr, visiting)
					}
				}
				return holeAlt
			}
		}
	case *ast.CallExpr:
		if alts, ok := r.call(expr, 0, visiting); ok {
			return alts
		}
	}
	return holeAlt
}

// ident is each text the name can be: a bound parameter's value, a string parameter, each value
// the function gives a local name, or a package's constant or variable.
func (r *reader) ident(name string, visiting map[ast.Node]bool) []alt {
	if alts, ok := r.bound[name]; ok {
		return alts
	}
	if frame, index, ok := r.paramOf(name); ok {
		if id, isIdent := frame.params[index].typ.(*ast.Ident); isIdent && id.Name == "string" {
			return []alt{{{owner: frame.owner, param: index}}}
		}
		return holeAlt
	}
	if r.fn != nil {
		if locals, ok := r.fn.locals[name]; ok {
			var out []alt
			for _, l := range locals {
				if visiting[l.expr] {
					continue
				}
				visiting[l.expr] = true
				var alts []alt
				if call, isCall := l.expr.(*ast.CallExpr); isCall && l.opaque && l.index >= 0 {
					alts, _ = r.call(call, l.index, visiting)
				}
				switch {
				case alts != nil:
					out = append(out, alts...)
				case l.opaque:
					out = append(out, holeAlt...)
				default:
					out = append(out, r.eval(l.expr, visiting)...)
				}
				delete(visiting, l.expr)
			}
			if len(out) > maxAlts {
				out = out[:maxAlts]
			}
			if len(out) > 0 {
				return out
			}
			return holeAlt
		}
	}
	if value, ok := r.file.pkg.values[name]; ok && !visiting[value.expr] {
		visiting[value.expr] = true
		defer delete(visiting, value.expr)
		return (&reader{code: r.code, file: value.file}).eval(value.expr, visiting)
	}
	return holeAlt
}

// call is each text result index of a call can be, where the reader can say: fmt.Sprintf's;
// url.Parse's, which is its argument's; a String method's, which is its receiver's text; and that
// of a function of the server, each of its returns read with its parameters bound to the call's
// arguments.
func (r *reader) call(call *ast.CallExpr, index int, visiting map[ast.Node]bool) ([]alt, bool) {
	if fun, ok := call.Fun.(*ast.SelectorExpr); ok && fun.Sel.Name == "String" && len(call.Args) == 0 && index == 0 {
		return r.eval(fun.X, visiting), true
	}
	funcs, external := r.callees(call, visiting)
	switch {
	case external == "fmt.Sprintf" && len(call.Args) > 0 && index == 0:
		return r.sprintf(call, visiting)
	case external == "net/url.Parse" && len(call.Args) == 1 && index == 0:
		return r.eval(call.Args[0], visiting), true
	case len(funcs) != 1 || r.depth > 4:
		return nil, false
	}
	fn := funcs[0]
	if len(call.Args) != len(fn.params) || visiting[fn.decl] {
		return nil, false
	}
	var returns []ast.Expr
	ast.Inspect(fn.decl.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if index < len(node.Results) {
				returns = append(returns, node.Results[index])
			}
		}
		return true
	})
	if len(returns) == 0 {
		return nil, false
	}
	bound := map[string][]alt{}
	for i, p := range fn.params {
		bound[p.name] = r.eval(call.Args[i], visiting)
	}
	visiting[fn.decl] = true
	defer delete(visiting, fn.decl)
	inner := &reader{code: r.code, fn: fn, file: fn.file, bound: bound, depth: r.depth + 1}
	var out []alt
	for _, result := range returns {
		out = append(out, inner.eval(result, visiting)...)
	}
	if len(out) > maxAlts {
		out = out[:maxAlts]
	}
	return out, true
}

// sprintf reads fmt.Sprintf's text: its format, each %s and %v the text of its argument, and each
// other verb a hole.
func (r *reader) sprintf(call *ast.CallExpr, visiting map[ast.Node]bool) ([]alt, bool) {
	formats := r.eval(call.Args[0], visiting)
	if len(formats) != 1 || len(formats[0]) != 1 || formats[0][0].hole || formats[0][0].owner != nil {
		return nil, false
	}
	format, next := formats[0][0].text, 1
	out := []alt{{}}
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			out = cross(out, []alt{{{text: format[i : i+1]}}})
			continue
		}
		j := i + 1
		for j < len(format) && strings.IndexByte("+-# 0123456789.[]*", format[j]) >= 0 {
			j++
		}
		if j >= len(format) {
			return nil, false
		}
		verb, explicit := format[j], strings.Contains(format[i:j], "[")
		i = j
		if verb == '%' {
			out = cross(out, []alt{{{text: "%"}}})
			continue
		}
		value := holeAlt
		if !explicit && next < len(call.Args) && (verb == 's' || verb == 'v') {
			value = r.eval(call.Args[next], visiting)
		}
		next++
		out = cross(out, value)
	}
	return out, true
}

// typeRef is a named type: its package's import path and its name; empty where the reader cannot
// say.
type typeRef struct{ pkg, name string }

// typeOf is the named type of expr where its declarations say it: a receiver, a parameter, a local
// with a declared type or a composite literal, a struct's field, or a function's first result.
func (r *reader) typeOf(expr ast.Expr, visiting map[ast.Node]bool) typeRef {
	switch expr := expr.(type) {
	case *ast.ParenExpr:
		return r.typeOf(expr.X, visiting)
	case *ast.StarExpr:
		return r.typeOf(expr.X, visiting)
	case *ast.UnaryExpr:
		if expr.Op == token.AND {
			return r.typeOf(expr.X, visiting)
		}
	case *ast.CompositeLit:
		return typeIn(r.file, expr.Type)
	case *ast.Ident:
		if frame, index, ok := r.paramOf(expr.Name); ok {
			return typeIn(r.file, frame.params[index].typ)
		}
		if r.fn == nil {
			return typeRef{}
		}
		if expr.Name == r.fn.recvName {
			return typeRef{r.fn.pkg.path, r.fn.recv}
		}
		if typ, ok := r.fn.types[expr.Name]; ok {
			return typeIn(r.file, typ)
		}
		for _, l := range r.fn.locals[expr.Name] {
			if !l.opaque && !visiting[l.expr] {
				visiting[l.expr] = true
				found := r.typeOf(l.expr, visiting)
				delete(visiting, l.expr)
				if found.pkg != "" {
					return found
				}
			}
		}
	case *ast.SelectorExpr:
		if id, ok := expr.X.(*ast.Ident); ok && !r.isLocal(id.Name) {
			if _, ok := r.file.imports[id.Name]; ok {
				return typeRef{}
			}
		}
		return r.code.fieldType(r.typeOf(expr.X, visiting), expr.Sel.Name)
	case *ast.CallExpr:
		if funcs, _ := r.callees(expr, visiting); len(funcs) == 1 {
			if results := funcs[0].decl.Type.Results; results != nil && len(results.List) > 0 {
				return typeIn(funcs[0].file, results.List[0].Type)
			}
		}
	}
	return typeRef{}
}

func typeIn(file *codeFile, expr ast.Expr) typeRef {
	switch expr := expr.(type) {
	case *ast.StarExpr:
		return typeIn(file, expr.X)
	case *ast.IndexExpr:
		return typeIn(file, expr.X)
	case *ast.Ident:
		if _, ok := file.pkg.types[expr.Name]; ok {
			return typeRef{file.pkg.path, expr.Name}
		}
	case *ast.SelectorExpr:
		if id, ok := expr.X.(*ast.Ident); ok {
			if path, ok := file.imports[id.Name]; ok {
				return typeRef{path, expr.Sel.Name}
			}
		}
	}
	return typeRef{}
}

// fieldType is the type of the field name of the struct base, or of a struct it embeds.
func (code *serverCode) fieldType(base typeRef, name string) typeRef {
	pkg := code.pkgs[base.pkg]
	if pkg == nil {
		return typeRef{}
	}
	decl, ok := pkg.types[base.name]
	if !ok {
		return typeRef{}
	}
	st, ok := decl.spec.Type.(*ast.StructType)
	if !ok {
		return typeRef{}
	}
	for _, field := range st.Fields.List {
		for _, id := range field.Names {
			if id.Name == name {
				return typeIn(decl.file, field.Type)
			}
		}
	}
	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			if found := code.fieldType(typeIn(decl.file, field.Type), name); found.pkg != "" {
				return found
			}
		}
	}
	return typeRef{}
}

// callees is what a call calls: the server's functions it can be, or the key of a function or
// method outside the server's code (its package's import path, the receiver's type, the name). A
// method whose receiver's type the declarations do not say, or say is an interface, can be each
// method of the server of its name that takes as many arguments.
func (r *reader) callees(call *ast.CallExpr, visiting map[ast.Node]bool) ([]*codeFunc, string) {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if r.isLocal(fun.Name) {
			return nil, ""
		}
		if fn := r.file.pkg.funcs[fun.Name]; fn != nil {
			return []*codeFunc{fn}, ""
		}
	case *ast.SelectorExpr:
		if id, ok := fun.X.(*ast.Ident); ok && !r.isLocal(id.Name) {
			if path, ok := r.file.imports[id.Name]; ok {
				if pkg := r.code.pkgs[path]; pkg != nil {
					if fn := pkg.funcs[fun.Sel.Name]; fn != nil {
						return []*codeFunc{fn}, ""
					}
					return nil, ""
				}
				return nil, path + "." + fun.Sel.Name
			}
		}
		if visiting[fun] {
			return nil, ""
		}
		visiting[fun] = true
		recv := r.typeOf(fun.X, visiting)
		delete(visiting, fun)
		if recv.pkg != "" {
			pkg := r.code.pkgs[recv.pkg]
			if pkg == nil {
				return nil, recv.pkg + "." + recv.name + "." + fun.Sel.Name
			}
			if fn := pkg.funcs[recv.name+"."+fun.Sel.Name]; fn != nil {
				return []*codeFunc{fn}, ""
			}
		}
		var funcs []*codeFunc
		for _, fn := range r.code.methods[fun.Sel.Name] {
			// An unexported method is called from its own package alone.
			if takes(fn, len(call.Args)) && (token.IsExported(fun.Sel.Name) || fn.pkg == r.file.pkg) {
				funcs = append(funcs, fn)
			}
		}
		return funcs, ""
	}
	return nil, ""
}

func takes(fn *codeFunc, args int) bool {
	n := len(fn.params)
	if n > 0 {
		if _, variadic := fn.params[n-1].typ.(*ast.Ellipsis); variadic {
			return args >= n-1
		}
	}
	return args == n
}

// carrier is a function that sends a request whose text (URL, or GraphQL query) holds its own
// parameters, which each caller fills with what it gives them: sent with method, or the method its
// parameter methodArg gives.
type carrier struct {
	text      alt
	method    string
	methodArg int
}

func (c carrier) id() string {
	return fmt.Sprintf("%s %q %d", templateText(c.text), c.method, c.methodArg)
}

// callback is a function that calls its function parameter param with argument arg made of its
// own parameters (text), as walkPages hands each page's URL to the read its caller gives it.
type callback struct {
	param, arg int
	text       alt
}

func (c callback) id() string { return fmt.Sprintf("%d %d %s", c.param, c.arg, templateText(c.text)) }

// flow is a request a function literal sends whose text holds the literal's parameters.
type flow struct {
	text   alt
	method string
}

// use is one request a call sends: each text it can be, sent with method or the method methodExpr
// gives, through the function via.
type use struct {
	texts      []alt
	method     string
	methodExpr ast.Expr
	via        string
}

// derivation reads, from the server's code, each request it sends to GitHub (kind url: its method
// and path) or each GraphQL query it sends (kind query: its text). It starts at the requests the
// client packages build, net/http's and go-github's (url), and the "query" member of the GraphQL
// payload they encode (query), and follows each text back through every function that sends one
// made of its parameters (carriers), and every function that hands its parameters to a function
// literal it is given which sends them (callbacks), filling each parameter with what each caller
// gives, until the text holds no parameter: a site.
type derivation struct {
	code      *serverCode
	kind      string
	carriers  map[*codeFunc][]carrier
	callbacks map[*codeFunc][]callback
	sites     []site
	problems  []string
}

// site is one request whose text the server's code makes whole: where, in which function, through
// which function it is sent, its method (url) and each text it can be.
type site struct {
	fn     *codeFunc
	at     string
	via    string
	method string
	texts  []alt
}

func derive(code *serverCode, kind string) *derivation {
	d := &derivation{code: code, kind: kind, carriers: map[*codeFunc][]carrier{}, callbacks: map[*codeFunc][]callback{}}
	for round := 0; ; round++ {
		before := d.state()
		d.sites, d.problems = nil, nil
		for _, fn := range code.funcs {
			d.read(fn)
		}
		if d.state() == before || round > 30 {
			return d
		}
	}
}

func (d *derivation) state() string {
	var b strings.Builder
	for _, fn := range d.code.funcs {
		for _, c := range d.carriers[fn] {
			b.WriteString(fn.key + " " + c.id() + "\n")
		}
		for _, c := range d.callbacks[fn] {
			b.WriteString(fn.key + " cb " + c.id() + "\n")
		}
	}
	return b.String()
}

// read reads fn's body: the carriers and callbacks it is, and the sites it holds.
func (d *derivation) read(fn *codeFunc) {
	base := &reader{code: d.code, fn: fn, file: fn.file, frames: []frame{{owner: fn.decl.Type, params: fn.params}}}
	flows := map[*ast.FuncType][]flow{}
	for range 4 {
		before := len(flows)
		for _, f := range flows {
			before += len(f)
		}
		sites := len(d.sites)
		walkBody(fn, base, func(node ast.Node, r *reader) {
			switch node := node.(type) {
			case *ast.CallExpr:
				d.callback(fn, node, r)
				for _, u := range d.usesOf(node, r, flows) {
					d.place(fn, node, u, r, flows)
				}
			case *ast.CompositeLit:
				if d.kind != "query" || !fn.pkg.client {
					return
				}
				for _, element := range node.Elts {
					if kv, ok := element.(*ast.KeyValueExpr); ok {
						if key, ok := kv.Key.(*ast.BasicLit); ok && key.Value == `"query"` {
							d.place(fn, node, use{texts: r.eval(kv.Value, map[ast.Node]bool{}), via: "the GraphQL payload"}, r, flows)
						}
					}
				}
			}
		})
		after := len(flows)
		for _, f := range flows {
			after += len(f)
		}
		if after == before {
			return
		}
		d.sites = d.sites[:sites]
	}
}

// walkBody visits every node of fn's body with the reader of the function literals around it.
func walkBody(fn *codeFunc, base *reader, visit func(ast.Node, *reader)) {
	walkFrom(fn.decl.Body, base, visit)
}

// walkFrom visits every node of root, and of each function literal in it with the reader that
// enters the literal.
func walkFrom(root ast.Node, r *reader, visit func(ast.Node, *reader)) {
	ast.Inspect(root, func(node ast.Node) bool {
		if lit, ok := node.(*ast.FuncLit); ok && node != root {
			walkFrom(lit, r.enter(lit), visit)
			return false
		}
		if node != nil {
			visit(node, r)
		}
		return true
	})
}

// requestURLArg is the argument that names the URL of a request external, a function outside the
// server's code, makes: net/http's request makers' and go-github's, each with the method in the
// argument before it; -1 where external makes none.
func requestURLArg(external string) int {
	switch {
	case external == "net/http.NewRequestWithContext":
		return 2
	case external == "net/http.NewRequest":
		return 1
	case strings.Contains(external, "/go-github/") && strings.HasSuffix(external, ".Client.NewRequest"):
		return 2
	}
	return -1
}

// callback holds fn as a callback where call calls one of fn's function parameters with an
// argument made of fn's parameters.
func (d *derivation) callback(fn *codeFunc, call *ast.CallExpr, r *reader) {
	id, ok := call.Fun.(*ast.Ident)
	if !ok {
		return
	}
	frame, index, ok := r.paramOf(id.Name)
	if !ok || frame.owner != fn.decl.Type {
		return
	}
	if _, isFunc := frame.params[index].typ.(*ast.FuncType); !isFunc {
		return
	}
	for a, arg := range call.Args {
		for _, text := range r.eval(arg, map[ast.Node]bool{}) {
			if holds(text, fn.decl.Type) {
				d.addCallback(fn, callback{param: index, arg: a, text: text})
			}
		}
	}
}

// usesOf is each request call sends: through net/http's and go-github's request makers, where
// fn is a client package's; through a carrier it calls, its text filled with call's arguments;
// and through each flow of a function literal call hands a callback, its text filled with what
// the callback hands the literal.
func (d *derivation) usesOf(call *ast.CallExpr, r *reader, flows map[*ast.FuncType][]flow) []use {
	funcs, external := r.callees(call, map[ast.Node]bool{})
	arg := func(i int) ast.Expr {
		if i >= 0 && i < len(call.Args) {
			return call.Args[i]
		}
		return nil
	}
	args := func(i int) []alt {
		if a := arg(i); a != nil {
			return r.eval(a, map[ast.Node]bool{})
		}
		return holeAlt
	}
	var uses []use
	if d.kind == "url" && r.fn.pkg.client {
		if url := requestURLArg(external); arg(url) != nil {
			uses = append(uses, use{texts: args(url), methodExpr: arg(url - 1), via: external})
		}
	}
	for _, fn := range funcs {
		for _, c := range d.carriers[fn] {
			u := use{texts: fill(c.text, fn.decl.Type, args), method: c.method, via: fn.key}
			if c.method == "" && d.kind == "url" {
				u.methodExpr = arg(c.methodArg)
			}
			uses = append(uses, u)
		}
		for _, cb := range d.callbacks[fn] {
			lit, ok := arg(cb.param).(*ast.FuncLit)
			if !ok {
				continue
			}
			for _, f := range flows[lit.Type] {
				handed := fill(f.text, lit.Type, func(i int) []alt {
					if i == cb.arg {
						return []alt{cb.text}
					}
					return holeAlt
				})
				var texts []alt
				for _, text := range handed {
					texts = append(texts, fill(text, fn.decl.Type, args)...)
				}
				uses = append(uses, use{texts: texts, method: f.method, via: fn.key})
			}
		}
	}
	return uses
}

// fill is each text that text can be once the parameters of owner in it are given values.
func fill(text alt, owner *ast.FuncType, value func(int) []alt) []alt {
	out := []alt{{}}
	for _, p := range text {
		if p.owner == owner {
			out = cross(out, value(p.param))
		} else {
			out = cross(out, []alt{{p}})
		}
	}
	return out
}

// holds is whether text holds a parameter of owner.
func holds(text alt, owner *ast.FuncType) bool {
	return slices.ContainsFunc(text, func(p part) bool { return p.owner == owner })
}

// place reads a request u sends: a text that holds a function literal's parameters is a flow of
// that literal; one that holds fn's makes fn a carrier; and one that holds neither is a site.
func (d *derivation) place(fn *codeFunc, at ast.Node, u use, r *reader, flows map[*ast.FuncType][]flow) {
	method, methodArg := u.method, -1
	if d.kind == "url" && method == "" {
		if u.methodExpr == nil {
			d.problems = append(d.problems, fmt.Sprintf("%s (%s): a request whose method this test cannot find", d.code.position(at), fn.key))
			return
		}
		methods := r.eval(u.methodExpr, map[ast.Node]bool{})
		switch {
		case len(methods) == 1 && len(methods[0]) == 1 && methods[0][0].owner == fn.decl.Type:
			methodArg = methods[0][0].param
		case len(methods) == 1 && len(methods[0]) == 1 && !methods[0][0].hole && methods[0][0].owner == nil:
			method = methods[0][0].text
		default:
			d.problems = append(d.problems, fmt.Sprintf("%s (%s): a request whose method this test cannot read", d.code.position(at), fn.key))
			return
		}
	}
	var own []alt
	for _, text := range u.texts {
		literal := slices.IndexFunc(r.frames, func(f frame) bool { return f.owner != fn.decl.Type && holds(text, f.owner) })
		switch {
		case literal >= 0:
			owner := r.frames[literal].owner
			f := flow{text: text, method: method}
			if methodArg < 0 && !slices.ContainsFunc(flows[owner], func(g flow) bool {
				return templateText(g.text) == templateText(f.text) && g.method == f.method
			}) {
				flows[owner] = append(flows[owner], f)
			}
		case holds(text, fn.decl.Type):
			d.addCarrier(fn, carrier{text: text, method: method, methodArg: methodArg})
		default:
			own = append(own, text)
		}
	}
	if len(own) == 0 {
		return
	}
	if methodArg >= 0 {
		d.problems = append(d.problems, fmt.Sprintf("%s (%s): a request of the server's own text whose method its caller gives", d.code.position(at), fn.key))
		return
	}
	d.sites = append(d.sites, site{fn: fn, at: d.code.position(at), via: u.via, method: method, texts: own})
}

func (d *derivation) addCarrier(fn *codeFunc, c carrier) {
	if !slices.ContainsFunc(d.carriers[fn], func(o carrier) bool { return o.id() == c.id() }) && len(d.carriers[fn]) < maxAlts {
		d.carriers[fn] = append(d.carriers[fn], c)
	}
}

func (d *derivation) addCallback(fn *codeFunc, c callback) {
	if !slices.ContainsFunc(d.callbacks[fn], func(o callback) bool { return o.id() == c.id() }) && len(d.callbacks[fn]) < maxAlts {
		d.callbacks[fn] = append(d.callbacks[fn], c)
	}
}

func (code *serverCode) position(node ast.Node) string {
	position := code.fset.Position(node.Pos())
	file := filepath.ToSlash(position.Filename)
	if i := strings.Index(file, "/internal/dispatch/"); i >= 0 {
		file = file[i+1:]
	} else if i := strings.Index(file, "/cmd/dispatch/"); i >= 0 {
		file = file[i+1:]
	}
	return file + ":" + strconv.Itoa(position.Line)
}

// hole is how a text shows a part the code fills at run time.
const hole = "\x00"

func altText(text alt) string {
	var b strings.Builder
	for _, p := range text {
		if p.hole || p.owner != nil {
			b.WriteString(hole)
		} else {
			b.WriteString(p.text)
		}
	}
	return b.String()
}

// templateText is text with each parameter named by its place, to tell two carriers apart.
func templateText(text alt) string {
	var b strings.Builder
	for _, p := range text {
		switch {
		case p.owner != nil:
			fmt.Fprintf(&b, "{%p.%d}", p.owner, p.param)
		case p.hole:
			b.WriteString(hole)
		default:
			b.WriteString(p.text)
		}
	}
	return b.String()
}

// requestPath is text as a path of the fake's routes: the API base and the query left out, and
// each segment that holds a hole "{}"; false where text is no path under the API base.
func requestPath(text alt) (string, bool) {
	path := altText(text)
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	path = strings.TrimLeft(path, hole)
	if !strings.HasPrefix(path, "/") {
		return "", false
	}
	segments := strings.Split(path[1:], "/")
	for i, segment := range segments {
		if strings.Contains(segment, hole) {
			segments[i] = "{}"
		}
	}
	return "/" + strings.Join(segments, "/"), true
}

// serverCall is one request the server's code sends to GitHub: its method and path, and each
// function that makes it whole with where ("function at file:line").
type serverCall struct {
	method, path string
	sites        []string
}

// serverCalls is each request the server's code sends, sorted by path; each site whose path this
// reading cannot read, by its function's key; and each request whose method it cannot read.
func serverCalls(code *serverCode) (calls []serverCall, unread map[string][]string, problems []string) {
	d := derive(code, "url")
	unread = map[string][]string{}
	byCall := map[string]*serverCall{}
	for _, s := range d.sites {
		read := false
		for _, text := range s.texts {
			path, ok := requestPath(text)
			if !ok {
				continue
			}
			read = true
			key := s.method + " " + path
			if byCall[key] == nil {
				byCall[key] = &serverCall{method: s.method, path: path}
			}
			if at := s.fn.key + " at " + s.at; !slices.Contains(byCall[key].sites, at) {
				byCall[key].sites = append(byCall[key].sites, at)
			}
		}
		if !read && !slices.Contains(unread[s.fn.key], s.at) {
			unread[s.fn.key] = append(unread[s.fn.key], s.at)
		}
	}
	for _, call := range byCall {
		slices.Sort(call.sites)
		calls = append(calls, *call)
	}
	slices.SortFunc(calls, func(a, b serverCall) int { return strings.Compare(a.path+" "+a.method, b.path+" "+b.method) })
	return calls, unread, d.problems
}

// serverQuery is one place the server's code makes a GraphQL query's text: its function, where,
// and each text it can be, with hole where the code fills it at run time.
type serverQuery struct {
	fn, at string
	texts  []string
}

// serverQueries is each place the server's code makes a GraphQL query's text, sorted by place.
func serverQueries(code *serverCode) []serverQuery {
	d := derive(code, "query")
	var queries []serverQuery
	for _, s := range d.sites {
		q := serverQuery{fn: s.fn.key, at: s.at}
		for _, text := range s.texts {
			if t := altText(text); !slices.Contains(q.texts, t) {
				q.texts = append(q.texts, t)
			}
		}
		queries = append(queries, q)
	}
	slices.SortFunc(queries, func(a, b serverQuery) int { return strings.Compare(a.at, b.at) })
	return queries
}
