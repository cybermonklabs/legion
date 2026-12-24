package wirecheck

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"
)

type Finding struct {
	Pos  token.Position
	Type string
	Call string
}

func (f Finding) String() string {
	return fmt.Sprintf("%s: %s passed to %s", f.Pos, f.Type, f.Call)
}

const Untyped = "UNTYPED"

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

const exportsVariable = "WIRECHECK_EXPORTS"

// Check type-checks pkgs, under dir, and answers each value whose type is no named type of wirePkg
// that a function sending a request or reading an answer encodes or decodes as JSON, or passes to a
// helper that does. Such a function takes an *http.Request or *http.Response, calls one that
// returns an *http.Response, builds a request, decodes a body such a function passes it, or calls
// a transport function: one of transport, or one that returns what a transport function's call
// answered, as a wrapper that returns the answer's body does.
func Check(t testing.TB, dir string, pkgs []string, wirePkg string, transport []string) []Finding {
	t.Helper()
	dir, listed, err := list(t, dir, pkgs)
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
		t.Fatalf("wirecheck: UNKNOWN: go list in %s matched no package of %v", dir, pkgs)
		return nil
	}
	compiled := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		file := exports[path]
		if file == "" {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(file)
	})
	a := &analysis{wirePkg: wirePkg, transport: map[string]bool{}, helpers: map[string]map[int]bool{}}
	for _, name := range transport {
		a.transport[name] = true
	}
	for _, p := range targets {
		checked, err := typeCheck(fset, compiled, p)
		if err != nil {
			t.Fatalf("wirecheck: %v", err)
			return nil
		}
		a.packages = append(a.packages, checked)
	}
	a.collect()
	var missing []string
	for _, name := range transport {
		if a.functions[name] == nil {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("wirecheck: transport %s names no function of %v in %s", strings.Join(missing, ", "), pkgs, dir)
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
	slices.SortFunc(findings, func(x, y Finding) int {
		return cmp.Or(cmp.Compare(x.Pos.Filename, y.Pos.Filename), cmp.Compare(x.Pos.Line, y.Pos.Line), cmp.Compare(x.Pos.Column, y.Pos.Column))
	})
	return findings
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

func list(t testing.TB, dir string, pkgs []string) (string, []listedPackage, error) {
	t.Helper()
	if manifest := os.Getenv(exportsVariable); manifest != "" {
		t.Logf("wirecheck: export data from %s=%s", exportsVariable, manifest)
		listed, err := readManifest(manifest, dir, pkgs)
		return dir, listed, err
	}
	dir, err := testcheckout.Path(dir)
	if err != nil {
		return "", nil, err
	}
	t.Logf("wirecheck: export data from go list -deps -export in %s", dir)
	listed, err := goList(dir, pkgs)
	return dir, listed, err
}

type exportManifest struct {
	Packages []struct {
		ImportPath string   `json:"import_path"`
		GoFiles    []string `json:"go_files"`
	} `json:"packages"`
	Exports map[string]string `json:"exports"`
	Stdlib  string            `json:"stdlib"`
}

func readManifest(manifest, dir string, pkgs []string) ([]listedPackage, error) {
	root := os.Getenv("TEST_SRCDIR")
	if root == "" {
		return nil, fmt.Errorf("%s=%s names a runfile, and TEST_SRCDIR is unset", exportsVariable, manifest)
	}
	runfile := func(path string) string { return filepath.Join(root, filepath.FromSlash(path)) }
	text, err := os.ReadFile(runfile(manifest))
	if err != nil {
		return nil, fmt.Errorf("read %s: %v", exportsVariable, err)
	}
	var m exportManifest
	if err := json.Unmarshal(text, &m); err != nil {
		return nil, fmt.Errorf("read %s=%s: %v", exportsVariable, manifest, err)
	}
	if m.Stdlib == "" {
		return nil, fmt.Errorf("%s=%s names no standard library", exportsVariable, manifest)
	}
	listed, err := stdlibExports(runfile(m.Stdlib))
	if err != nil {
		return nil, err
	}
	for path, file := range m.Exports {
		listed = append(listed, listedPackage{ImportPath: path, Export: runfile(file), DepOnly: true})
	}
	base, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	wanted := map[string]string{}
	for _, pattern := range pkgs {
		wanted[filepath.Join(base, filepath.FromSlash(pattern))] = pattern
	}
	for _, p := range m.Packages {
		target, err := sourcePackage(root, p.ImportPath, p.GoFiles)
		if err != nil {
			return nil, fmt.Errorf("%s=%s: %v", exportsVariable, manifest, err)
		}
		if _, ok := wanted[target.Dir]; !ok {
			return nil, fmt.Errorf("%s=%s holds %s, in %s, which is none of %v in %s", exportsVariable, manifest, p.ImportPath, target.Dir, pkgs, base)
		}
		delete(wanted, target.Dir)
		listed = append(listed, target)
	}
	if len(wanted) > 0 {
		missing := slices.Sorted(maps.Values(wanted))
		return nil, fmt.Errorf("%s=%s holds no package of %s in %s", exportsVariable, manifest, strings.Join(missing, ", "), base)
	}
	return listed, nil
}

func stdlibExports(dir string) ([]listedPackage, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("read the standard library's export data: %v", err)
	}
	var listed []listedPackage
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".a" {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		listed = append(listed, listedPackage{ImportPath: filepath.ToSlash(strings.TrimSuffix(relative, ".a")), Export: path, DepOnly: true})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the standard library's export data in %s: %v", dir, err)
	}
	if len(listed) == 0 {
		return nil, fmt.Errorf("the standard library's directory %s holds no archive", dir)
	}
	return listed, nil
}

func sourcePackage(root, importPath string, files []string) (listedPackage, error) {
	if len(files) == 0 {
		return listedPackage{}, fmt.Errorf("%s has no Go file", importPath)
	}
	dir := filepath.Join(root, filepath.Dir(filepath.FromSlash(files[0])))
	infos := make([]fs.FileInfo, 0, len(files))
	for _, file := range files {
		path := filepath.Join(root, filepath.FromSlash(file))
		if filepath.Dir(path) != dir {
			return listedPackage{}, fmt.Errorf("%s: %s is outside %s, the directory of its other files", importPath, file, dir)
		}
		info, err := os.Stat(path)
		if err != nil {
			return listedPackage{}, fmt.Errorf("%s: %v", importPath, err)
		}
		infos = append(infos, info)
	}
	slices.SortFunc(infos, func(x, y fs.FileInfo) int { return cmp.Compare(x.Name(), y.Name()) })
	ctxt := build.Default
	ctxt.ReadDir = func(string) ([]fs.FileInfo, error) { return infos, nil }
	p, err := ctxt.ImportDir(dir, 0)
	if err != nil {
		return listedPackage{}, fmt.Errorf("%s: %v", importPath, err)
	}
	return listedPackage{ImportPath: importPath, Dir: dir, GoFiles: p.GoFiles, CgoFiles: p.CgoFiles}, nil
}

func goList(dir string, pkgs []string) ([]listedPackage, error) {
	args := append([]string{"list", "-deps", "-export", "-json=ImportPath,Dir,Export,GoFiles,CgoFiles,ImportMap,DepOnly,Error"}, pkgs...)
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
	returned   []string
}

type jsonUse struct {
	call  string
	value ast.Expr
}

type call struct {
	callee string
	args   []ast.Expr
}

func typeCheck(fset *token.FileSet, compiled types.Importer, p listedPackage) (*checkedPackage, error) {
	if len(p.CgoFiles) > 0 {
		return nil, fmt.Errorf("%s uses cgo, which this check does not type-check", p.ImportPath)
	}
	var files []*ast.File
	for _, name := range p.GoFiles {
		file, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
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
	wirePkg   string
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
				if !a.transport[f.name] && slices.ContainsFunc(f.returned, func(name string) bool { return a.transport[name] }) {
					a.transport[f.name] = true
					changed = true
				}
			}
		}
	}
	for _, p := range a.packages {
		for _, f := range p.funcs {
			f.party = f.party || slices.ContainsFunc(f.calls, func(c call) bool { return a.transport[c.callee] })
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
	f.returned = a.returnedCalls(f)
}

func (a *analysis) returnedCalls(f *function) []string {
	info := f.pkg.info
	from := map[types.Object]map[string]bool{}
	sources := func(exprs ...ast.Expr) map[string]bool {
		names := map[string]bool{}
		for _, expr := range exprs {
			ast.Inspect(expr, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.CallExpr:
					if callee := calleeOf(info, node); callee != nil && a.functions[callee.Origin().FullName()] != nil {
						names[callee.Origin().FullName()] = true
					}
				case *ast.Ident:
					maps.Copy(names, from[info.Uses[node]])
				}
				return true
			})
		}
		return names
	}
	assign := func(ident *ast.Ident, values []ast.Expr) {
		object := info.Defs[ident]
		if object == nil {
			object = info.Uses[ident]
		}
		if object == nil {
			return
		}
		names := sources(values...)
		if from[object] == nil {
			from[object] = names
			return
		}
		maps.Copy(from[object], names)
	}
	returned := map[string]bool{}
	ast.Inspect(f.decl.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			for _, lhs := range node.Lhs {
				if ident, ok := lhs.(*ast.Ident); ok {
					assign(ident, node.Rhs)
				}
			}
		case *ast.ValueSpec:
			for _, name := range node.Names {
				assign(name, node.Values)
			}
		case *ast.ReturnStmt:
			maps.Copy(returned, sources(node.Results...))
		}
		return true
	})
	return slices.Sorted(maps.Keys(returned))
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
	judge := func(f *function, value ast.Expr, callName string) {
		if _, own := f.ownParam(value); own {
			return
		}
		if name, ok := a.judge(f.pkg.info.TypeOf(value)); !ok {
			findings = append(findings, Finding{Pos: position(fset, dir, value.Pos()), Type: name, Call: callName})
		}
	}
	for _, p := range a.packages {
		for _, f := range p.funcs {
			if f.party {
				for _, use := range f.codec {
					judge(f, use.value, use.call)
				}
			}
			for _, c := range f.calls {
				if !f.party && !a.functions[c.callee].party {
					continue
				}
				for index := range a.helpers[c.callee] {
					if index < len(c.args) {
						judge(f, c.args[index], c.callee)
					}
				}
			}
		}
	}
	return findings
}

func (a *analysis) judge(t types.Type) (string, bool) {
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
		return Untyped, false
	}
	if named, ok := base.(*types.Named); ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == a.wirePkg {
		return "", true
	}
	return types.TypeString(base, func(p *types.Package) string { return p.Name() }), false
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
	_, ok := a.judge(t)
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
