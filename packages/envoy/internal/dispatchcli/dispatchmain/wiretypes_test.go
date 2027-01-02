package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

const (
	dispatchcliPath    = envoyModule + "/internal/dispatchcli"
	dispatchclientPath = envoyModule + "/dispatchclient"
	dispatchwirePath   = envoyModule + "/dispatchwire"
	listenerclientPath = envoyModule + "/listenerclient"
	listenerwirePath   = envoyModule + "/listenerwire"
	rawExecutor        = dispatchcliPath + "/corecmd.runAPI"
)

var sendCalls = map[string]bool{
	"(" + dispatchcliPath + ".Exec).Step":         true,
	"(*" + dispatchcliPath + ".commandExec).Step": true,
	"(" + dispatchclientPath + ".Client).Send":    true,
	"(*" + dispatchclientPath + ".client).Send":   true,
	"(" + dispatchcliPath + ".Exec).Raw":          true,
	"(*" + dispatchcliPath + ".commandExec).Raw":  true,
	"(" + dispatchclientPath + ".Client).Raw":     true,
	"(*" + dispatchclientPath + ".client).Raw":    true,
}

type listedPackage struct {
	ImportPath string
	Dir        string
	GoFiles    []string
	Imports    []string
	ImportMap  map[string]string
	Module     *struct{ Path, Dir string }
	Error      *struct{ Err string }
}

func goListDeps(t *testing.T, target string) []*listedPackage {
	t.Helper()
	command := exec.Command("go", "list", "-deps", "-json=ImportPath,Dir,GoFiles,Imports,ImportMap,Module,Error", target)
	command.Dir = testcheckout.Dir(t)
	command.Env = append(os.Environ(), "CGO_ENABLED=0")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		t.Fatalf("go list -deps %s in %s: %v\n%s: UNKNOWN", target, command.Dir, err, stderr.String())
	}
	var listed []*listedPackage
	for decoder := json.NewDecoder(bytes.NewReader(out)); decoder.More(); {
		p := new(listedPackage)
		if err := decoder.Decode(p); err != nil {
			t.Fatalf("read go list -deps %s: %v: UNKNOWN", target, err)
		}
		if p.Error != nil {
			t.Fatalf("go list -deps %s: %s: %s: UNKNOWN", target, p.ImportPath, p.Error.Err)
		}
		listed = append(listed, p)
	}
	if len(listed) == 0 {
		t.Fatalf("go list -deps %s listed no package: UNKNOWN", target)
	}
	return listed
}

func importPaths(listed []*listedPackage) []string {
	paths := make([]string, len(listed))
	for i, p := range listed {
		paths[i] = p.ImportPath
	}
	return paths
}

type wireLint struct {
	fset      *token.FileSet
	root      string
	listed    map[string]*listedPackage
	checked   map[string]*types.Package
	examined  []*examinedPackage
	owners    map[*types.TypeParam]*types.Func
	instances map[*types.Func][][]types.Type
	calls     map[*types.Func][]callSite
	findings  []string
	sites     []string
	transport int
	raw       int
}

type examinedPackage struct {
	path  string
	files []*ast.File
	info  *types.Info
}

type callSite struct {
	pkg  *examinedPackage
	fn   *ast.FuncDecl
	call *ast.CallExpr
}

func loadWireLint(t *testing.T, target string) *wireLint {
	t.Helper()
	listed := goListDeps(t, target)
	l := &wireLint{
		fset: token.NewFileSet(), listed: map[string]*listedPackage{}, checked: map[string]*types.Package{},
		owners: map[*types.TypeParam]*types.Func{}, instances: map[*types.Func][][]types.Type{}, calls: map[*types.Func][]callSite{},
	}
	for _, p := range listed {
		l.listed[p.ImportPath] = p
		if p.ImportPath == dispatchclientPath && p.Module != nil {
			l.root = p.Module.Dir
		}
	}
	if l.root == "" {
		t.Fatalf("go list -deps %s lists no %s: UNKNOWN", target, dispatchclientPath)
	}
	for _, p := range listed {
		if _, err := l.load(p.ImportPath); err != nil {
			t.Fatalf("%v: UNKNOWN", err)
		}
	}
	return l
}

func examines(p *listedPackage) bool {
	if p.Module == nil || p.Module.Path != envoyModule || p.ImportPath == dispatchclientPath || isUnder(p.ImportPath, dispatchwirePath) {
		return false
	}
	return slices.Contains(p.Imports, dispatchcliPath) || slices.Contains(p.Imports, dispatchclientPath)
}

func (l *wireLint) load(path string) (*types.Package, error) {
	if path == "unsafe" {
		return types.Unsafe, nil
	}
	if pkg, ok := l.checked[path]; ok {
		return pkg, nil
	}
	p := l.listed[path]
	if p == nil {
		return nil, fmt.Errorf("go list -deps lists no package %s", path)
	}
	examined := examines(p)
	var files []*ast.File
	for _, name := range p.GoFiles {
		file, err := parser.ParseFile(l.fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	var info *types.Info
	if examined {
		info = &types.Info{
			Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{},
		}
	}
	config := types.Config{
		IgnoreFuncBodies: !examined,
		Sizes:            types.SizesFor("gc", runtime.GOARCH),
		Importer: importerFunc(func(imported string) (*types.Package, error) {
			if mapped, ok := p.ImportMap[imported]; ok {
				imported = mapped
			}
			return l.load(imported)
		}),
	}
	pkg, err := config.Check(path, l.fset, files, info)
	if err != nil {
		return nil, fmt.Errorf("type-check %s: %w", path, err)
	}
	l.checked[path] = pkg
	if examined {
		l.examined = append(l.examined, &examinedPackage{path: path, files: files, info: info})
	}
	return pkg, nil
}

type importerFunc func(string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

func isUnder(path, root string) bool { return path == root || strings.HasPrefix(path, root+"/") }

func (l *wireLint) finding(pos token.Pos, format string, args ...any) {
	l.findings = append(l.findings, l.where(pos)+": "+fmt.Sprintf(format, args...))
}

func (l *wireLint) where(pos token.Pos) string {
	at := l.fset.Position(pos)
	if rel, err := filepath.Rel(l.root, at.Filename); err == nil {
		at.Filename = filepath.ToSlash(rel)
	}
	return at.Filename + ":" + strconv.Itoa(at.Line)
}

func calleeOf(info *types.Info, call *ast.CallExpr) *types.Func {
	fun := ast.Unparen(call.Fun)
	switch index := fun.(type) {
	case *ast.IndexExpr:
		fun = index.X
	case *ast.IndexListExpr:
		fun = index.X
	}
	var obj types.Object
	switch fun := fun.(type) {
	case *ast.Ident:
		obj = info.Uses[fun]
	case *ast.SelectorExpr:
		if selection := info.Selections[fun]; selection != nil {
			obj = selection.Obj()
		} else {
			obj = info.Uses[fun.Sel]
		}
	}
	if fn, ok := obj.(*types.Func); ok {
		return fn.Origin()
	}
	return nil
}

func funcObject(info *types.Info, decl *ast.FuncDecl) *types.Func {
	fn, _ := info.Defs[decl.Name].(*types.Func)
	return fn
}

func (l *wireLint) run() {
	for _, p := range l.examined {
		for ident, instance := range p.info.Instances {
			if fn, ok := p.info.Uses[ident].(*types.Func); ok {
				l.instances[fn.Origin()] = append(l.instances[fn.Origin()], slices.Collect(instance.TypeArgs.Types()))
			}
		}
		l.eachFunc(p, func(decl *ast.FuncDecl, fn *types.Func) {
			if signature, ok := fn.Type().(*types.Signature); ok {
				for tp := range signature.TypeParams().TypeParams() {
					l.owners[tp] = fn
				}
			}
			ast.Inspect(decl.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if callee := calleeOf(p.info, call); callee != nil {
						l.calls[callee] = append(l.calls[callee], callSite{p, decl, call})
					}
				}
				return true
			})
		})
	}
	for _, p := range l.examined {
		sends := 0
		l.eachFunc(p, func(decl *ast.FuncDecl, fn *types.Func) {
			ast.Inspect(decl.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				callee := calleeOf(p.info, call)
				if callee == nil {
					return true
				}
				if sends += l.judgeCall(p, decl, fn, call, callee); callee.Pkg() != nil && isUnder(callee.Pkg().Path(), listenerclientPath) {
					l.judgeListener(call, callee)
				}
				return true
			})
		})
		if sends > 0 {
			l.decodes(p)
		}
		l.copies(p)
	}
}

func (l *wireLint) eachFunc(p *examinedPackage, visit func(*ast.FuncDecl, *types.Func)) {
	for _, file := range p.files {
		for _, decl := range file.Decls {
			if decl, ok := decl.(*ast.FuncDecl); ok && decl.Body != nil {
				if fn := funcObject(p.info, decl); fn != nil {
					visit(decl, fn)
				}
			}
		}
	}
}

func (l *wireLint) judgeCall(p *examinedPackage, decl *ast.FuncDecl, fn *types.Func, call *ast.CallExpr, callee *types.Func) int {
	name := callee.FullName()
	judged, known := sendCalls[name]
	if !known || !judged {
		return 0
	}
	inside, _ := sendCalls[fn.FullName()]
	if inside {
		l.transport++
		return 0
	}
	if callee.Name() == "Raw" {
		if fn.FullName() != rawExecutor {
			l.finding(call.Pos(), "%s sends a declared call through the raw path of dispatch api (%s); only %s may", fn.Name(), callee.Name(), rawExecutor)
		} else {
			l.raw++
		}
		return 0
	}
	input, answer := 1, 2
	if callee.Name() == "Step" {
		input, answer = 2, 3
	}
	if len(call.Args) <= answer {
		l.finding(call.Pos(), "%s has %d arguments: UNKNOWN", name, len(call.Args))
		return 0
	}
	step := types.ExprString(call.Args[input-1])
	l.sites = append(l.sites, fmt.Sprintf("%s: %s %s", l.where(call.Pos()), callee.Name(), step))
	l.judgeInput(p, decl, step, call.Args[input], map[types.Object]bool{})
	l.judgeAnswer(p, step, call.Args[answer])
	return 1
}

func (l *wireLint) judgeInput(p *examinedPackage, decl *ast.FuncDecl, step string, expr ast.Expr, seen map[types.Object]bool) {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.UnaryExpr:
		l.judgeInput(p, decl, step, expr.X, seen)
	case *ast.CompositeLit:
		for _, element := range expr.Elts {
			kv, ok := element.(*ast.KeyValueExpr)
			if !ok {
				l.finding(element.Pos(), "step %s gives its input by position: UNKNOWN", step)
				continue
			}
			switch key, _ := kv.Key.(*ast.Ident); {
			case key == nil:
			case key.Name == "Query":
				l.judgeQuery(p, decl, step, kv.Value, map[types.Object]bool{})
			case key.Name == "Body":
				l.judgeBody(p, step, kv.Value)
			}
		}
	case *ast.Ident:
		obj := p.info.Uses[expr]
		values, fields := assignments(p, decl, obj)
		if obj == nil || seen[obj] || len(values)+len(fields) == 0 {
			l.finding(expr.Pos(), "step %s takes its input from %s, which the lint cannot follow", step, expr.Name)
			return
		}
		seen[obj] = true
		for _, value := range values {
			l.judgeInput(p, decl, step, value, seen)
		}
		for field, value := range fields {
			switch field {
			case "Query":
				l.judgeQuery(p, decl, step, value, map[types.Object]bool{})
			case "Body":
				l.judgeBody(p, step, value)
			}
		}
	default:
		l.finding(expr.Pos(), "step %s takes its input from %s, which the lint cannot follow", step, types.ExprString(expr))
	}
}

func assignments(p *examinedPackage, decl *ast.FuncDecl, obj types.Object) ([]ast.Expr, map[string]ast.Expr) {
	var values []ast.Expr
	fields := map[string]ast.Expr{}
	if obj == nil {
		return nil, fields
	}
	ast.Inspect(decl, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				if len(node.Rhs) != len(node.Lhs) {
					break
				}
				switch lhs := lhs.(type) {
				case *ast.Ident:
					if p.info.Defs[lhs] == obj || p.info.Uses[lhs] == obj {
						values = append(values, node.Rhs[i])
					}
				case *ast.SelectorExpr:
					if x, ok := lhs.X.(*ast.Ident); ok && p.info.Uses[x] == obj {
						fields[lhs.Sel.Name] = node.Rhs[i]
					}
				}
			}
		case *ast.ValueSpec:
			for i, name := range node.Names {
				if p.info.Defs[name] == obj && len(node.Values) == len(node.Names) {
					values = append(values, node.Values[i])
				}
			}
		}
		return true
	})
	return values, fields
}

func (l *wireLint) judgeQuery(p *examinedPackage, decl *ast.FuncDecl, step string, expr ast.Expr, seen map[types.Object]bool) {
	expr = ast.Unparen(expr)
	if isNil(p.info, expr) {
		return
	}
	switch value := expr.(type) {
	case *ast.CallExpr:
		if callee := calleeOf(p.info, value); callee != nil && callee.Pkg() != nil && isUnder(callee.Pkg().Path(), dispatchwirePath) {
			return
		}
	case *ast.Ident:
		obj := p.info.Uses[value]
		if obj == nil || seen[obj] {
			break
		}
		seen[obj] = true
		if fn, index, ok := parameterOf(p, decl, obj); ok {
			sites := l.calls[fn]
			if len(sites) == 0 {
				l.finding(value.Pos(), "step %s takes its query from the parameter %s of %s, which nothing here calls", step, value.Name, fn.Name())
			}
			for _, site := range sites {
				if index < len(site.call.Args) {
					l.judgeQuery(site.pkg, site.fn, step, site.call.Args[index], seen)
				}
			}
			return
		}
		values, _ := assignments(p, decl, obj)
		if len(values) == 0 {
			l.finding(value.Pos(), "step %s takes its query from %s, which the lint cannot follow", step, value.Name)
			return
		}
		for _, assigned := range values {
			l.judgeQuery(p, decl, step, assigned, seen)
		}
		l.queryEdits(p, decl, step, obj)
		return
	}
	l.finding(expr.Pos(), "step %s builds its query by hand (%s), not from a dispatchwire query type", step, types.ExprString(expr))
}

func (l *wireLint) queryEdits(p *examinedPackage, decl *ast.FuncDecl, step string, obj types.Object) {
	ast.Inspect(decl, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			if selector, ok := node.Fun.(*ast.SelectorExpr); ok {
				if x, ok := selector.X.(*ast.Ident); ok && p.info.Uses[x] == obj && slices.Contains([]string{"Set", "Add", "Del"}, selector.Sel.Name) {
					l.finding(node.Pos(), "step %s changes its query by hand (%s), not through a dispatchwire query type", step, types.ExprString(node))
				}
			}
		case *ast.AssignStmt:
			for _, lhs := range node.Lhs {
				if index, ok := lhs.(*ast.IndexExpr); ok {
					if x, ok := index.X.(*ast.Ident); ok && p.info.Uses[x] == obj {
						l.finding(node.Pos(), "step %s changes its query by hand (%s), not through a dispatchwire query type", step, types.ExprString(lhs))
					}
				}
			}
		}
		return true
	})
}

func parameterOf(p *examinedPackage, decl *ast.FuncDecl, obj types.Object) (*types.Func, int, bool) {
	fn := funcObject(p.info, decl)
	if fn == nil {
		return nil, 0, false
	}
	params := fn.Type().(*types.Signature).Params()
	for i := range params.Len() {
		if params.At(i) == obj {
			return fn, i, true
		}
	}
	return nil, 0, false
}

func isNil(info *types.Info, expr ast.Expr) bool {
	return info.Types[expr].IsNil()
}

func (l *wireLint) judgeBody(p *examinedPackage, step string, expr ast.Expr) {
	expr = ast.Unparen(expr)
	if isNil(p.info, expr) {
		return
	}
	typ := p.info.TypeOf(expr)
	if pointer, ok := types.Unalias(typ).(*types.Pointer); ok {
		typ = pointer.Elem()
	}
	if isMultipart(typ) {
		return
	}
	if problem := l.judgeType(typ, true, dispatchwirePath); problem != "" {
		l.finding(expr.Pos(), "step %s sends a body of %s", step, problem)
	}
}

func isMultipart(typ types.Type) bool {
	named, ok := types.Unalias(typ).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Name() != "Multipart" {
		return false
	}
	path := named.Obj().Pkg().Path()
	return path == dispatchcliPath || path == dispatchclientPath
}

func (l *wireLint) judgeAnswer(p *examinedPackage, step string, expr ast.Expr) {
	expr = ast.Unparen(expr)
	if isNil(p.info, expr) {
		return
	}
	pointer, ok := types.Unalias(p.info.TypeOf(expr)).(*types.Pointer)
	if !ok {
		l.finding(expr.Pos(), "step %s decodes its answer into %s, which is not a pointer", step, types.ExprString(expr))
		return
	}
	if problem := l.judgeType(pointer.Elem(), true, dispatchwirePath); problem != "" {
		l.finding(expr.Pos(), "step %s decodes its answer into %s", step, problem)
	}
}

func (l *wireLint) judgeType(typ types.Type, top bool, wire string) string {
	return l.judge(typ, top, wire, map[*types.TypeParam]bool{})
}

func (l *wireLint) stdType(typ types.Type, path, name string) bool {
	pkg := l.checked[path]
	if pkg == nil {
		return false
	}
	obj, ok := pkg.Scope().Lookup(name).(*types.TypeName)
	return ok && types.Identical(types.Unalias(typ), types.Unalias(obj.Type()))
}

func (l *wireLint) judge(typ types.Type, top bool, wire string, seen map[*types.TypeParam]bool) string {
	if !top && (l.stdType(typ, "encoding/json", "RawMessage") || l.stdType(typ, "time", "Time")) {
		return ""
	}
	switch t := types.Unalias(typ).(type) {
	case *types.Named:
		obj := t.Obj()
		path := ""
		if obj.Pkg() != nil {
			path = obj.Pkg().Path()
		}
		switch {
		case isUnder(path, wire) || path == listenerclientPath && wire == listenerwirePath && !top:
			for arg := range t.TypeArgs().Types() {
				if problem := l.judge(arg, false, wire, seen); problem != "" {
					return problem
				}
			}
			return ""
		}
		return fmt.Sprintf("%s, a type of %s, not of %s", typeString(typ), cmpOr(path, "no package"), wire)
	case *types.Pointer:
		return l.judge(t.Elem(), top, wire, seen)
	case *types.Slice:
		return l.judge(t.Elem(), top, wire, seen)
	case *types.Array:
		return l.judge(t.Elem(), top, wire, seen)
	case *types.Basic:
		if !top {
			return ""
		}
	case *types.Struct:
		if !top && t.NumFields() == 0 {
			return ""
		}
		embedded := t.NumFields() > 0
		for field := range t.Fields() {
			if !field.Embedded() || l.judge(field.Type(), true, wire, seen) != "" {
				embedded = false
			}
		}
		if embedded {
			return ""
		}
	case *types.TypeParam:
		if seen[t] {
			return ""
		}
		seen[t] = true
		owner := l.owners[t]
		instances := l.instances[owner]
		if owner == nil || len(instances) == 0 {
			return fmt.Sprintf("the type parameter %s, which no instantiation the lint sees fixes", t)
		}
		for _, args := range instances {
			if t.Index() < len(args) {
				if problem := l.judge(args[t.Index()], top, wire, seen); problem != "" {
					return fmt.Sprintf("%s (as %s of %s)", problem, t, owner.Name())
				}
			}
		}
		return ""
	}
	return fmt.Sprintf("%s, not a type of %s", typeString(typ), wire)
}

func typeString(typ types.Type) string {
	return types.TypeString(typ, func(p *types.Package) string { return p.Name() })
}

func cmpOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func (l *wireLint) judgeListener(call *ast.CallExpr, callee *types.Func) {
	signature, ok := callee.Type().(*types.Signature)
	if !ok || signature.Recv() == nil || signature.Results().Len() == 0 {
		return
	}
	result := signature.Results().At(0).Type()
	named, ok := types.Unalias(result).(*types.Named)
	if !ok || named.TypeArgs().Len() == 0 {
		return
	}
	if problem := l.judgeType(result, false, listenerwirePath); problem != "" {
		l.finding(call.Pos(), "%s answers with %s", callee.Name(), problem)
	}
}

func (l *wireLint) decodes(p *examinedPackage) {
	l.eachFunc(p, func(decl *ast.FuncDecl, fn *types.Func) {
		if fn.FullName() == rawExecutor {
			return
		}
		ast.Inspect(decl.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			callee := calleeOf(p.info, call)
			if callee == nil || callee.FullName() != "encoding/json.Unmarshal" || len(call.Args) != 2 {
				return true
			}
			if !l.answerBytes(p, decl, call.Args[0], map[types.Object]bool{}) {
				return true
			}
			target := p.info.TypeOf(call.Args[1])
			if pointer, ok := types.Unalias(target).(*types.Pointer); ok {
				target = pointer.Elem()
			}
			if basic, ok := types.Unalias(target).Underlying().(*types.Basic); ok && basic.Info()&types.IsConstType != 0 {
				return true
			}
			if problem := l.judgeType(target, true, dispatchwirePath); problem != "" {
				l.finding(call.Pos(), "json.Unmarshal decodes part of a Dispatch answer (%s) into %s", types.ExprString(call.Args[0]), problem)
			}
			return true
		})
	})
}

func (l *wireLint) answerBytes(p *examinedPackage, decl *ast.FuncDecl, expr ast.Expr, seen map[types.Object]bool) bool {
	expr = ast.Unparen(expr)
	if l.stdType(p.info.TypeOf(expr), "encoding/json", "RawMessage") {
		return true
	}
	switch expr := expr.(type) {
	case *ast.SelectorExpr:
		if named, ok := types.Unalias(p.info.TypeOf(expr.X)).(*types.Named); ok && expr.Sel.Name == "Body" && named.Obj().Pkg() != nil &&
			named.Obj().Pkg().Path() == dispatchclientPath && named.Obj().Name() == "Answer" {
			return true
		}
	case *ast.Ident:
		obj := p.info.Uses[expr]
		if obj == nil || seen[obj] {
			return false
		}
		seen[obj] = true
		if fn, index, ok := parameterOf(p, decl, obj); ok {
			return slices.ContainsFunc(l.calls[fn], func(site callSite) bool {
				return index < len(site.call.Args) && l.answerBytes(site.pkg, site.fn, site.call.Args[index], seen)
			})
		}
		values, _ := assignments(p, decl, obj)
		return slices.ContainsFunc(values, func(value ast.Expr) bool { return l.answerBytes(p, decl, value, seen) })
	}
	return false
}

func (l *wireLint) copies(p *examinedPackage) {
	wire := map[string]string{}
	for _, path := range slices.Sorted(maps.Keys(l.checked)) {
		pkg := l.checked[path]
		if !isUnder(path, dispatchwirePath) {
			continue
		}
		for _, name := range pkg.Scope().Names() {
			obj, ok := pkg.Scope().Lookup(name).(*types.TypeName)
			if !ok || obj.IsAlias() {
				continue
			}
			if structType, ok := obj.Type().Underlying().(*types.Struct); ok {
				for _, key := range structKeys(structType) {
					if _, taken := wire[key]; !taken {
						wire[key] = strings.TrimPrefix(path, envoyModule+"/") + "." + name
					}
				}
			}
		}
	}
	for _, file := range p.files {
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.StructType)
			if !ok {
				return true
			}
			structType, ok := p.info.TypeOf(literal).(*types.Struct)
			if !ok {
				return true
			}
			for _, key := range structKeys(structType) {
				if name, copied := wire[key]; copied {
					l.finding(literal.Pos(), "a struct copies %s (%s)", name, key)
				}
			}
			return true
		})
	}
}

func structKeys(structType *types.Struct) []string {
	if structType.NumFields() < 2 {
		return nil
	}
	var tags, names []string
	for i := range structType.NumFields() {
		field := structType.Field(i)
		tag := field.Name()
		if json, _, _ := strings.Cut(reflect.StructTag(structType.Tag(i)).Get("json"), ","); json != "" {
			tag = json
		}
		names = append(names, field.Name())
		tags = append(tags, tag)
	}
	slices.Sort(tags)
	slices.Sort(names)
	return []string{"json " + strings.Join(tags, ","), "fields " + strings.Join(names, ",")}
}

// TestDispatchCallsUseWireTypes is c-types parts (1) and (2) over the dispatch binary: it
// type-checks each package the binary links, finds each Dispatch call that a command sends through
// Exec.Step or dispatchclient.Client.Send, and fails on a query built by hand, a body or an answer
// whose type is not of dispatchwire, a JSON decode of part of an answer into another type, a
// struct that copies a dispatchwire struct, a listener answer not of listenerwire, and a call
// through the raw path of dispatch api from anywhere but its own executor. It fails UNKNOWN when
// it finds no call site, no raw call in dispatch api, or no call the frame makes for them.
func TestDispatchCallsUseWireTypes(t *testing.T) {
	l := loadWireLint(t, ".")
	l.run()
	t.Logf("%d call sites in %d packages:\n%s", len(l.sites), len(l.examined), strings.Join(l.sites, "\n"))
	for _, want := range []string{dispatchcliPath, dispatchcliPath + "/corecmd"} {
		if !slices.ContainsFunc(l.examined, func(p *examinedPackage) bool { return p.path == want }) {
			t.Fatalf("the lint examined no package %s: UNKNOWN", want)
		}
	}
	if len(l.sites) == 0 || l.transport == 0 || l.raw == 0 {
		t.Fatalf("the lint found %d command call sites, %d calls of the frame and %d raw calls of dispatch api: UNKNOWN", len(l.sites), l.transport, l.raw)
	}
	for _, finding := range slices.Compact(slices.Sorted(slices.Values(l.findings))) {
		t.Error(finding)
	}
}

// TestDispatchWireLintFindsEachFault runs the lint over testdata/wireprobe, a package that makes
// each fault the lint refuses once beside calls it accepts, and checks that it names exactly the
// faults.
func TestDispatchWireLintFindsEachFault(t *testing.T) {
	l := loadWireLint(t, "./testdata/wireprobe")
	l.run()
	var got []string
	for _, finding := range slices.Compact(slices.Sorted(slices.Values(l.findings))) {
		if strings.Contains(finding, "/testdata/wireprobe/") {
			got = append(got, finding[strings.Index(finding, "wireprobe/"):])
		}
	}
	probe := envoyModule + "/internal/dispatchcli/dispatchmain/testdata/wireprobe"
	want := []string{
		"wireprobe/probe.go:13: a struct copies dispatchwire.Page (fields Items,Limit,Offset,Total)",
		"wireprobe/probe.go:20: step \"list\" builds its query by hand (url.Values{…}), not from a dispatchwire query type",
		"wireprobe/probe.go:20: step \"list\" decodes its answer into wireprobe.copiedPage, a type of " + probe + ", not of " + dispatchwirePath,
		"wireprobe/probe.go:24: step \"read\" sends a body of map[string]any, not a type of " + dispatchwirePath,
		"wireprobe/probe.go:24: step \"read\" decodes its answer into map[string]any, not a type of " + dispatchwirePath,
		"wireprobe/probe.go:28: step \"read\" changes its query by hand (query.Set(\"ref\", \"x\")), not through a dispatchwire query type",
		"wireprobe/probe.go:34: json.Unmarshal decodes part of a Dispatch answer (answer.Body) into map[string]any, not a type of " + dispatchwirePath,
		"wireprobe/probe.go:35: Run sends a declared call through the raw path of dispatch api (Raw); only " + rawExecutor + " may",
		"wireprobe/probe.go:48: step \"page\" decodes its answer into wireprobe.copiedPage, a type of " + probe + ", not of " + dispatchwirePath + " (as T of readPage)",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the lint found in the probe:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
