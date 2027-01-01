package wirecheck

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"
)

// Finding is one value a party function encodes or decodes that its owners do not allow: a type
// that is not one of Owners.Packages' named types (a copy, a map, an anonymous struct, an
// interface), a named owner type that the route the function calls does not declare, or a route
// the function names that the owner table does not hold (Type Undeclared). Route names the
// routes the function calls, "" when the owner set declares no route.
type Finding struct {
	Pos   token.Position
	Type  string
	Call  string
	Route string
}

func (f Finding) String() string {
	switch {
	case f.Type == Undeclared:
		return fmt.Sprintf("%s: names %s, a route the owner table does not declare", f.Pos, f.Route)
	case f.Route != "":
		return fmt.Sprintf("%s: %s passed to %s, which %s does not declare", f.Pos, f.Type, f.Call, f.Route)
	}
	return fmt.Sprintf("%s: %s passed to %s", f.Pos, f.Type, f.Call)
}

const Untyped = "UNTYPED"

// Undeclared is a Finding's Type for a route a party function names that no Route declares.
const Undeclared = "UNDECLARED"

// Owners is where the bodies of the checked clients must come from. Packages are the import paths
// whose named types a body may be. Routes, when there are any, declare each route the clients call
// with the exact types of its request and response bodies, each "<import path>.<type name>"; a
// party function that names one or more routes may pass only a type one of them declares, and
// one that names none only an Unrouted type (an error envelope a transport decodes for every
// route, say). A value handed to a parameter that another function encodes or decodes is judged
// against the routes of that function when it is a party function that names any (a client
// method that sends the body its caller built), and else against the caller's. With no Routes,
// any named type of Packages passes anywhere, as a single-owner check of a package whose every
// type is every route's. A route is named by a string constant, or a + chain of them and other
// values, in the function's body that holds /v1/..., with each other value standing for one path
// segment, and by an HTTP method constant in the same body.
type Owners struct {
	Packages []string
	Routes   []Route
	Unrouted []string
}

// Route is one route of Owners: its method, its path with each variable segment written {name},
// and the exact types of the bodies it takes and answers, none for a route that carries none.
type Route struct {
	Method string
	Path   string
	Bodies []string
}

func (r Route) String() string { return r.Method + " " + r.Path }

// Config is what Check reads: the module directory (relative to the test's package under Bazel,
// testcheckout.Path), the packages to check, their owners, the names of the functions that send
// a request or read its answer for a caller (a caller of one is a party function), each as
// types.Func.FullName spells it with the package's import path, even a main package's
// ("(*example.com/cmd/tool.client).do"), and an overlay of file contents by path relative to Dir,
// which go list and the type check read in place of the files on disk.
type Config struct {
	Dir       string
	Packages  []string
	Owners    Owners
	Transport []string
	Overlay   map[string][]byte
}

var jsonCalls = map[string]int{
	"encoding/json.Marshal":           0,
	"encoding/json.MarshalIndent":     0,
	"encoding/json.Unmarshal":         1,
	"(*encoding/json.Decoder).Decode": 0,
	"(*encoding/json.Encoder).Encode": 0,
}

var requestBuilders = map[string]bool{
	"net/http.NewRequest":            true,
	"net/http.NewRequestWithContext": true,
}

// Check type-checks c.Packages over the export data of `go list -deps -export` in c.Dir and
// returns every Finding, sorted by position. It fails t, and returns nothing, where it could not
// see what it was asked to check: no package matched, a package holds no party function, a
// transport names no function, an owner table type is outside Owners.Packages, a route is declared
// twice, or a declared route or body no party function uses (UNKNOWN).
func Check(t testing.TB, c Config) []Finding {
	t.Helper()
	dir, err := testcheckout.Path(c.Dir)
	if err != nil {
		t.Fatalf("wirecheck: %v", err)
		return nil
	}
	if problem := c.Owners.refusal(); problem != "" {
		t.Fatalf("wirecheck: %s", problem)
		return nil
	}
	overlay := map[string][]byte{}
	for name, content := range c.Overlay {
		path := name
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, name)
		}
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		overlay[path] = content
		if real, err := filepath.EvalSymlinks(path); err == nil {
			overlay[real] = content
		}
	}
	listed, err := goList(t, dir, c.Packages, overlay)
	if err != nil {
		t.Fatalf("wirecheck: %v", err)
		return nil
	}
	fset := token.NewFileSet()
	exports := map[string]string{}
	var targets []listedPackage
	for _, p := range listed {
		exports[p.ImportPath] = p.Export
		if !p.DepOnly {
			targets = append(targets, p)
		}
	}
	if len(targets) == 0 {
		t.Fatalf("wirecheck: UNKNOWN: go list in %s matched no package of %v", dir, c.Packages)
		return nil
	}
	compiled := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		file := exports[path]
		if file == "" {
			return nil, fmt.Errorf("go list gave no export data for %s", path)
		}
		return os.Open(file)
	})
	a := &analysis{owners: c.Owners, transport: map[string]bool{}, helpers: map[string]map[int]bool{}, seen: map[string]bool{}, named: map[string]bool{}}
	for _, name := range c.Transport {
		a.transport[name] = true
	}
	for _, p := range targets {
		checked, err := typeCheck(fset, compiled, p, overlay)
		if err != nil {
			t.Fatalf("wirecheck: %v", err)
			return nil
		}
		a.packages = append(a.packages, checked)
	}
	a.collect()
	var missing []string
	for _, name := range c.Transport {
		if a.functions[name] == nil {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("wirecheck: transport %s names no function of %v in %s", strings.Join(missing, ", "), c.Packages, dir)
		return nil
	}
	var blind []string
	for _, p := range a.packages {
		if !slices.ContainsFunc(p.funcs, func(f *function) bool { return f.party }) {
			blind = append(blind, p.path)
		}
	}
	if len(blind) > 0 {
		t.Fatalf("wirecheck: UNKNOWN: %s holds no call that sends a request or reads an answer, so the check saw nothing there",
			strings.Join(blind, ", "))
		return nil
	}
	findings := a.findings(fset, dir)
	if unseen := a.unseen(); len(unseen) > 0 {
		t.Fatalf("wirecheck: UNKNOWN: no party function of %v %s, so the check cannot say they are held to their owners; its findings: %v",
			c.Packages, strings.Join(unseen, "; "), findings)
		return nil
	}
	slices.SortFunc(findings, func(x, y Finding) int {
		return cmp.Or(cmp.Compare(x.Pos.Filename, y.Pos.Filename), cmp.Compare(x.Pos.Line, y.Pos.Line), cmp.Compare(x.Pos.Column, y.Pos.Column))
	})
	return findings
}

func (o Owners) refusal() string {
	if len(o.Packages) == 0 {
		return "the owner set names no package"
	}
	owned := func(body string) bool {
		dot := strings.LastIndex(body, ".")
		return dot > 0 && slices.Contains(o.Packages, body[:dot])
	}
	routes := map[string]bool{}
	for _, route := range o.Routes {
		if _, err := routeSegments(route.Path); err != nil || route.Method == "" || strings.ToUpper(route.Method) != route.Method {
			return fmt.Sprintf("the route %s is no METHOD and /v1/ path of lowercase segments and {name} segments", route)
		}
		if routes[route.String()] {
			return fmt.Sprintf("the route %s is declared twice", route)
		}
		routes[route.String()] = true
		for _, body := range route.Bodies {
			if !owned(body) {
				return fmt.Sprintf("%s declares %s, which no owner package %v declares", route, body, o.Packages)
			}
		}
	}
	for _, body := range o.Unrouted {
		if !owned(body) {
			return fmt.Sprintf("the unrouted body %s is in no owner package %v", body, o.Packages)
		}
	}
	return ""
}

type listedPackage struct {
	ImportPath string
	Dir        string
	Export     string
	GoFiles    []string
	CgoFiles   []string
	ImportMap  map[string]string
	DepOnly    bool
	Error      *struct{ Err string }
}

func goList(t testing.TB, dir string, pkgs []string, overlay map[string][]byte) ([]listedPackage, error) {
	args := []string{"list", "-deps", "-export", "-json=ImportPath,Dir,Export,GoFiles,CgoFiles,ImportMap,DepOnly,Error"}
	if len(overlay) > 0 {
		replace := map[string]string{}
		scratch, err := os.MkdirTemp("", "wirecheck-overlay-")
		if err != nil {
			return nil, err
		}
		t.Cleanup(func() { _ = os.RemoveAll(scratch) })
		i := 0
		for path, content := range overlay {
			file := filepath.Join(scratch, fmt.Sprintf("%d.go", i))
			i++
			if err := os.WriteFile(file, content, 0o600); err != nil {
				return nil, err
			}
			replace[path] = file
		}
		encoded, err := json.Marshal(struct{ Replace map[string]string }{replace})
		if err != nil {
			return nil, err
		}
		file := filepath.Join(scratch, "overlay.json")
		if err := os.WriteFile(file, encoded, 0o600); err != nil {
			return nil, err
		}
		args = append(args, "-overlay="+file)
	}
	args = append(args, pkgs...)
	command := exec.Command("go", args...)
	command.Dir = dir
	out, err := testgo.Output(command)
	if err != nil {
		return nil, fmt.Errorf("go %s in %s: %w", strings.Join(args, " "), dir, err)
	}
	var listed []listedPackage
	decoder := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listedPackage
		if err := decoder.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("read go list's answer in %s: %v", dir, err)
		}
		if p.Error != nil {
			return nil, fmt.Errorf("go list in %s: %s: %s", dir, p.ImportPath, p.Error.Err)
		}
		listed = append(listed, p)
	}
	return listed, nil
}

type checkedPackage struct {
	path  string
	info  *types.Info
	funcs []*function
}

type function struct {
	pkg        *checkedPackage
	decl       *ast.FuncDecl
	name       string
	party      bool
	bodyReader bool
	parents    map[ast.Node]ast.Node
	params     map[*types.Var]int
	codec      []jsonUse
	calls      []call
	methods    map[string]bool
	literals   []routeLiteral
	routes     []Route
}

type routeLiteral struct {
	pos     token.Pos
	pattern string
}

type jsonUse struct {
	call  string
	value ast.Expr
}

type call struct {
	callee string
	args   []ast.Expr
}

func typeCheck(fset *token.FileSet, compiled types.Importer, p listedPackage, overlay map[string][]byte) (*checkedPackage, error) {
	if len(p.CgoFiles) > 0 {
		return nil, fmt.Errorf("%s uses cgo, which this check does not type-check", p.ImportPath)
	}
	var files []*ast.File
	for _, name := range p.GoFiles {
		path := filepath.Join(p.Dir, name)
		var src any
		if content, ok := overlay[path]; ok {
			src = content
		}
		file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %v", p.ImportPath, err)
		}
		files = append(files, file)
	}
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	config := types.Config{Importer: mappedImporter{compiled, p.ImportMap}}
	if _, err := config.Check(p.ImportPath, fset, files, info); err != nil {
		return nil, fmt.Errorf("type-check %s: %v", p.ImportPath, err)
	}
	checked := &checkedPackage{path: p.ImportPath, info: info}
	for _, file := range files {
		for _, decl := range file.Decls {
			if decl, ok := decl.(*ast.FuncDecl); ok && decl.Body != nil {
				if object, ok := info.Defs[decl.Name].(*types.Func); ok {
					checked.funcs = append(checked.funcs, &function{pkg: checked, decl: decl, name: object.FullName()})
				}
			}
		}
	}
	return checked, nil
}

type mappedImporter struct {
	compiled  types.Importer
	importMap map[string]string
}

func (m mappedImporter) Import(path string) (*types.Package, error) {
	if mapped, ok := m.importMap[path]; ok {
		path = mapped
	}
	return m.compiled.Import(path)
}

type analysis struct {
	owners    Owners
	seen      map[string]bool
	named     map[string]bool
	transport map[string]bool
	packages  []*checkedPackage
	functions map[string]*function
	helpers   map[string]map[int]bool
}

func (a *analysis) collect() {
	a.functions = map[string]*function{}
	for _, p := range a.packages {
		for _, f := range p.funcs {
			a.functions[f.name] = f
		}
	}
	for _, p := range a.packages {
		for _, f := range p.funcs {
			a.read(f)
		}
	}
	for changed := true; changed; {
		changed = false
		for _, p := range a.packages {
			for _, f := range p.funcs {
				if !f.party {
					continue
				}
				for _, c := range f.calls {
					if callee := a.functions[c.callee]; callee.bodyReader && !callee.party {
						callee.party = true
						changed = true
					}
				}
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, p := range a.packages {
			for _, f := range p.funcs {
				for _, index := range f.helperParams(a) {
					if a.helpers[f.name] == nil {
						a.helpers[f.name] = map[int]bool{}
					}
					if !a.helpers[f.name][index] {
						a.helpers[f.name][index] = true
						changed = true
					}
				}
			}
		}
	}
}

func (a *analysis) read(f *function) {
	info := f.pkg.info
	f.params = map[*types.Var]int{}
	signature := info.Defs[f.decl.Name].(*types.Func).Type().(*types.Signature)
	all := map[*types.Var]bool{}
	for i := range signature.Params().Len() {
		param := signature.Params().At(i)
		all[param] = true
		if isHTTP(param.Type(), "Request") || isHTTP(param.Type(), "Response") {
			f.party = true
		}
		if isEmptyInterface(param.Type()) {
			f.params[param] = i
		}
	}
	f.parents = parentsOf(f.decl.Body)
	f.readRoutes()
	ast.Inspect(f.decl.Body, func(node ast.Node) bool {
		expr, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if signature, ok := info.TypeOf(expr.Fun).(*types.Signature); ok && returnsResponse(signature) {
			f.party = true
		}
		callee := calleeOf(info, expr)
		if callee == nil {
			return true
		}
		name := callee.Origin().FullName()
		if requestBuilders[name] || a.transport[name] {
			f.party = true
		}
		if index, ok := jsonCalls[name]; ok && index < len(expr.Args) {
			if (name != "encoding/json.Marshal" && name != "encoding/json.MarshalIndent") || !a.carriedAsString(f, expr) {
				f.codec = append(f.codec, jsonUse{call: name, value: expr.Args[index]})
			}
		}
		if (name == "encoding/json.Unmarshal" || name == "encoding/json.NewDecoder") && len(expr.Args) > 0 && mentions(info, expr.Args[0], all) {
			f.bodyReader = true
		}
		if a.functions[name] != nil {
			f.calls = append(f.calls, call{callee: name, args: expr.Args})
		}
		return true
	})
}

var httpMethods = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true}

var hostPrefix = regexp.MustCompile(`^https?://[^/]+$`)

var literalSegment = regexp.MustCompile(`^(?:[a-z0-9_-]+|\{\})$`)

var tableSegment = regexp.MustCompile(`^(?:[a-z0-9_-]+|\{[a-z_]+\})$`)

func (f *function) readRoutes() {
	info := f.pkg.info
	f.methods = map[string]bool{}
	ast.Inspect(f.decl.Body, func(node ast.Node) bool {
		expr, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		tv, ok := info.Types[expr]
		if !ok || tv.Type == nil || !isString(tv.Type) {
			return true
		}
		if tv.Value != nil && tv.Value.Kind() == constant.String && httpMethods[constant.StringVal(tv.Value)] {
			f.methods[constant.StringVal(tv.Value)] = true
		}
		if parent, ok := f.parents[expr].(*ast.BinaryExpr); ok && parent.Op == token.ADD {
			return true
		}
		if pattern, ok := routePattern(info, expr); ok {
			f.literals = append(f.literals, routeLiteral{pos: expr.Pos(), pattern: pattern})
		}
		return true
	})
}

func flatten(info *types.Info, e ast.Expr) []ast.Expr {
	if sum, ok := e.(*ast.BinaryExpr); ok && sum.Op == token.ADD && isString(info.TypeOf(sum)) {
		return append(flatten(info, sum.X), flatten(info, sum.Y)...)
	}
	return []ast.Expr{e}
}

func routePattern(info *types.Info, e ast.Expr) (string, bool) {
	var text strings.Builder
	for _, part := range flatten(info, e) {
		if tv := info.Types[part]; tv.Value != nil && tv.Value.Kind() == constant.String {
			text.WriteString(constant.StringVal(tv.Value))
		} else {
			text.WriteString("{}")
		}
	}
	whole := text.String()
	at := strings.Index(whole, "/v1/")
	if at < 0 {
		return "", false
	}
	if prefix := whole[:at]; prefix != "" && !strings.HasSuffix(prefix, "{}") && !hostPrefix.MatchString(prefix) {
		return "", false
	}
	path, _, _ := strings.Cut(whole[at:], "?")
	for _, segment := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if !literalSegment.MatchString(segment) {
			return "", false
		}
	}
	return path, true
}

func routeSegments(path string) ([]string, error) {
	if !strings.HasPrefix(path, "/v1/") {
		return nil, fmt.Errorf("%s does not start with /v1/", path)
	}
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for _, segment := range segments {
		if !tableSegment.MatchString(segment) {
			return nil, fmt.Errorf("%s holds the segment %q", path, segment)
		}
	}
	return segments, nil
}

func (r Route) matches(pattern string) (int, bool) {
	want, err := routeSegments(r.Path)
	if err != nil {
		return 0, false
	}
	got := strings.Split(strings.TrimPrefix(pattern, "/"), "/")
	if len(got) != len(want) {
		return 0, false
	}
	exact := 0
	for i, segment := range want {
		switch {
		case strings.HasPrefix(segment, "{"):
		case segment == got[i]:
			exact++
		default:
			return 0, false
		}
	}
	return exact, true
}

func (a *analysis) resolve(f *function) []routeLiteral {
	if f.routes != nil || len(f.literals) == 0 {
		return nil
	}
	f.routes = []Route{}
	var undeclared []routeLiteral
	for _, literal := range f.literals {
		best, chosen := -1, []Route(nil)
		for _, route := range a.owners.Routes {
			exact, ok := route.matches(literal.pattern)
			if !ok || !f.methods[route.Method] {
				continue
			}
			switch {
			case exact > best:
				best, chosen = exact, []Route{route}
			case exact == best:
				chosen = append(chosen, route)
			}
		}
		if len(chosen) == 0 {
			undeclared = append(undeclared, literal)
			continue
		}
		for _, route := range chosen {
			a.named[route.String()] = true
			if !slices.ContainsFunc(f.routes, func(r Route) bool { return r.String() == route.String() }) {
				f.routes = append(f.routes, route)
			}
		}
	}
	return undeclared
}

func (f *function) methodNames() string {
	var names []string
	for method := range f.methods {
		names = append(names, method)
	}
	slices.Sort(names)
	if len(names) == 0 {
		return "no method"
	}
	return strings.Join(names, "|")
}

func (f *function) helperParams(a *analysis) []int {
	var indices []int
	for _, use := range f.codec {
		if index, ok := f.ownParam(use.value); ok {
			indices = append(indices, index)
		}
	}
	for _, c := range f.calls {
		for index := range a.helpers[c.callee] {
			if index < len(c.args) {
				if own, ok := f.ownParam(c.args[index]); ok {
					indices = append(indices, own)
				}
			}
		}
	}
	return indices
}

func (f *function) ownParam(value ast.Expr) (int, bool) {
	ident, ok := ast.Unparen(value).(*ast.Ident)
	if !ok {
		return 0, false
	}
	param, ok := f.pkg.info.Uses[ident].(*types.Var)
	if !ok {
		return 0, false
	}
	index, ok := f.params[param]
	return index, ok
}

func (a *analysis) findings(fset *token.FileSet, dir string) []Finding {
	var findings []Finding
	resolved := map[*function]bool{}
	routesOf := func(f *function) []Route {
		if !resolved[f] {
			resolved[f] = true
			if len(a.owners.Routes) > 0 {
				for _, literal := range a.resolve(f) {
					findings = append(findings, Finding{Pos: position(fset, dir, literal.pos), Type: Undeclared, Call: f.name,
						Route: f.methodNames() + " " + literal.pattern})
				}
			}
		}
		return f.routes
	}
	judge := func(f, sender *function, value ast.Expr, callName string) {
		if _, own := f.ownParam(value); own {
			return
		}
		valueType := f.pkg.info.TypeOf(value)
		if basic, ok := valueType.(*types.Basic); ok && basic.Kind() == types.UntypedNil {
			return
		}
		name, full, ok := a.owned(valueType)
		if !ok {
			findings = append(findings, Finding{Pos: position(fset, dir, value.Pos()), Type: name, Call: callName})
			return
		}
		if len(a.owners.Routes) == 0 {
			return
		}
		routes := routesOf(sender)
		if len(routes) == 0 && sender != f {
			routes = routesOf(f)
		}
		if len(routes) == 0 {
			if slices.Contains(a.owners.Unrouted, full) {
				a.seen["|"+full] = true
				return
			}
			findings = append(findings, Finding{Pos: position(fset, dir, value.Pos()), Type: full, Call: callName, Route: "a call that names no route"})
			return
		}
		var named []string
		for _, route := range routes {
			if slices.Contains(route.Bodies, full) {
				a.seen[route.String()+"|"+full] = true
				return
			}
			named = append(named, route.String())
		}
		findings = append(findings, Finding{Pos: position(fset, dir, value.Pos()), Type: full, Call: callName, Route: strings.Join(named, " and ")})
	}
	for _, p := range a.packages {
		for _, f := range p.funcs {
			if f.party {
				routesOf(f)
				for _, use := range f.codec {
					judge(f, f, use.value, use.call)
				}
			}
			for _, c := range f.calls {
				callee := a.functions[c.callee]
				if !f.party && (callee == nil || !callee.party) {
					continue
				}
				sender := f
				if callee != nil && callee.party {
					sender = callee
				}
				for index := range a.helpers[c.callee] {
					if index < len(c.args) {
						judge(f, sender, c.args[index], c.callee)
					}
				}
			}
		}
	}
	return findings
}

func (a *analysis) unseen() []string {
	var unseen []string
	for _, route := range a.owners.Routes {
		if !a.named[route.String()] {
			unseen = append(unseen, "names "+route.String())
			continue
		}
		for _, body := range route.Bodies {
			if !a.seen[route.String()+"|"+body] {
				unseen = append(unseen, "passes "+body+" on "+route.String())
			}
		}
	}
	if len(a.owners.Routes) > 0 {
		for _, body := range a.owners.Unrouted {
			if !a.seen["|"+body] {
				unseen = append(unseen, "passes "+body+" where it names no route")
			}
		}
	}
	return unseen
}

func (a *analysis) owned(t types.Type) (string, string, bool) {
	base := types.Unalias(t)
	if pointer, ok := base.(*types.Pointer); ok {
		base = types.Unalias(pointer.Elem())
	}
	if slice, ok := base.(*types.Slice); ok {
		base = types.Unalias(slice.Elem())
	}
	if pointer, ok := base.(*types.Pointer); ok {
		base = types.Unalias(pointer.Elem())
	}
	if types.IsInterface(base) {
		return Untyped, "", false
	}
	if named, ok := base.(*types.Named); ok && named.Obj().Pkg() != nil && slices.Contains(a.owners.Packages, named.Obj().Pkg().Path()) {
		return "", named.Obj().Pkg().Path() + "." + named.Obj().Name(), true
	}
	return types.TypeString(base, func(p *types.Package) string { return p.Name() }), "", false
}

func (a *analysis) carriedAsString(f *function, marshal *ast.CallExpr) bool {
	variable, target := f.assignedTo(marshal)
	if variable == nil {
		return false
	}
	return f.everyUse(variable, target, func(ident *ast.Ident) bool {
		conversion, ok := f.parents[ident].(*ast.CallExpr)
		if !ok || len(conversion.Args) != 1 || conversion.Args[0] != ident {
			return false
		}
		if tv, ok := f.pkg.info.Types[conversion.Fun]; !ok || !tv.IsType() || !isString(tv.Type) {
			return false
		}
		return a.intoWireField(f, conversion) || a.heldForWireField(f, conversion)
	})
}

func (f *function) assignedTo(expr ast.Expr) (types.Object, *ast.Ident) {
	var target *ast.Ident
	switch parent := f.parents[expr].(type) {
	case *ast.AssignStmt:
		for i, rhs := range parent.Rhs {
			if rhs != expr {
				continue
			}
			switch {
			case len(parent.Rhs) == 1 && len(parent.Lhs) > 0:
				target, _ = parent.Lhs[0].(*ast.Ident)
			case len(parent.Lhs) == len(parent.Rhs):
				target, _ = parent.Lhs[i].(*ast.Ident)
			}
		}
	case *ast.ValueSpec:
		for i, value := range parent.Values {
			if value != expr {
				continue
			}
			switch {
			case len(parent.Values) == 1 && len(parent.Names) > 0:
				target = parent.Names[0]
			case len(parent.Names) == len(parent.Values):
				target = parent.Names[i]
			}
		}
	}
	if target == nil || target.Name == "_" {
		return nil, nil
	}
	if object := f.pkg.info.Defs[target]; object != nil {
		return object, target
	}
	return f.pkg.info.Uses[target], target
}

func (f *function) everyUse(variable types.Object, target *ast.Ident, ok func(*ast.Ident) bool) bool {
	uses, passed := 0, true
	ast.Inspect(f.decl.Body, func(node ast.Node) bool {
		if ident, isIdent := node.(*ast.Ident); isIdent && ident != target && f.pkg.info.Uses[ident] == variable {
			uses++
			passed = passed && ok(ident)
		}
		return true
	})
	return uses > 0 && passed
}

func (a *analysis) intoWireField(f *function, expr ast.Expr) bool {
	switch parent := f.parents[expr].(type) {
	case *ast.KeyValueExpr:
		literal, ok := f.parents[parent].(*ast.CompositeLit)
		return ok && parent.Value == expr && a.isWire(f.pkg.info.TypeOf(literal))
	case *ast.AssignStmt:
		if len(parent.Lhs) != len(parent.Rhs) {
			return false
		}
		for i, rhs := range parent.Rhs {
			if rhs == expr {
				field, ok := parent.Lhs[i].(*ast.SelectorExpr)
				return ok && a.isWire(f.pkg.info.TypeOf(field.X))
			}
		}
	}
	return false
}

func (a *analysis) heldForWireField(f *function, expr ast.Expr) bool {
	variable, target := f.assignedTo(expr)
	if variable == nil {
		return false
	}
	return f.everyUse(variable, target, func(ident *ast.Ident) bool {
		if a.intoWireField(f, ident) {
			return true
		}
		address, ok := f.parents[ident].(*ast.UnaryExpr)
		return ok && address.Op == token.AND && a.intoWireField(f, address)
	})
}

func (a *analysis) isWire(t types.Type) bool {
	if t == nil {
		return false
	}
	_, _, ok := a.owned(t)
	return ok
}

func calleeOf(info *types.Info, call *ast.CallExpr) *types.Func {
	fun := ast.Unparen(call.Fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = generic.X
	case *ast.IndexListExpr:
		fun = generic.X
	}
	switch fun := fun.(type) {
	case *ast.Ident:
		callee, _ := info.Uses[fun].(*types.Func)
		return callee
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[fun]; ok {
			callee, _ := selection.Obj().(*types.Func)
			return callee
		}
		callee, _ := info.Uses[fun.Sel].(*types.Func)
		return callee
	}
	return nil
}

func parentsOf(root ast.Node) map[ast.Node]ast.Node {
	parents := map[ast.Node]ast.Node{}
	var stack []ast.Node
	ast.Inspect(root, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		if len(stack) > 0 {
			parents[node] = stack[len(stack)-1]
		}
		stack = append(stack, node)
		return true
	})
	return parents
}

func mentions(info *types.Info, expr ast.Expr, params map[*types.Var]bool) bool {
	found := false
	ast.Inspect(expr, func(node ast.Node) bool {
		if ident, ok := node.(*ast.Ident); ok {
			if variable, ok := info.Uses[ident].(*types.Var); ok && params[variable] {
				found = true
			}
		}
		return !found
	})
	return found
}

func returnsResponse(signature *types.Signature) bool {
	for i := range signature.Results().Len() {
		if isHTTP(signature.Results().At(i).Type(), "Response") {
			return true
		}
	}
	return false
}

func isHTTP(t types.Type, name string) bool {
	pointer, ok := types.Unalias(t).(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := types.Unalias(pointer.Elem()).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "net/http" && named.Obj().Name() == name
}

func isEmptyInterface(t types.Type) bool {
	iface, ok := t.Underlying().(*types.Interface)
	return ok && iface.NumMethods() == 0
}

func isString(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

func position(fset *token.FileSet, dir string, pos token.Pos) token.Position {
	position := fset.Position(pos)
	if base, err := filepath.Abs(dir); err == nil {
		if relative, err := filepath.Rel(base, position.Filename); err == nil && filepath.IsLocal(relative) {
			position.Filename = relative
		}
	}
	return position
}
