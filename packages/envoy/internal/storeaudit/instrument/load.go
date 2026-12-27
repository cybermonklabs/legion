package instrument

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/types/typeutil"

	register "github.com/sjawhar/envoy/internal/storesites"
)

const loadMode = packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
	packages.NeedDeps | packages.NeedModule | packages.NeedTypesSizes

type sourceFile struct {
	path    string
	data    []byte
	syntax  *ast.File
	token   *token.File
	imports map[string]string

	edits []edit
	next  int
}

type sourcePackage struct {
	path     string
	dir      string
	types    *types.Package
	info     *types.Info
	files    []*sourceFile
	excluded []File
}

type program struct {
	fset        *token.FileSet
	module      string
	packages    []*sourcePackage
	byPath      map[string]*sourcePackage
	closures    map[string]map[string]bool
	bodies      map[string]*ast.File
	nats        *types.Package
	identifiers map[string]bool
	objectCalls []register.NativeCall
}

func load(config Config) (*program, error) {
	module, err := filepath.Abs(config.ModuleDir)
	if err != nil {
		return nil, err
	}
	roots := slices.Clone(config.Roots)
	slices.Sort(roots)
	loaded, err := packages.Load(&packages.Config{
		Mode: loadMode, Dir: module, Env: config.Env, BuildFlags: []string{"-tags=" + buildTag},
	}, roots...)
	if err != nil {
		return nil, fmt.Errorf("instrument: load %s: %w", strings.Join(roots, ", "), err)
	}
	if len(loaded) != len(roots) {
		return nil, fmt.Errorf("instrument: loaded %d packages for %d roots", len(loaded), len(roots))
	}
	p := &program{
		fset: token.NewFileSet(), module: module, byPath: map[string]*sourcePackage{},
		closures: map[string]map[string]bool{}, bodies: map[string]*ast.File{},
	}
	checked := map[*packages.Package]*types.Package{}
	for _, root := range loaded {
		if root.Name != "main" {
			return nil, fmt.Errorf("instrument: root %s is no main package", root.PkgPath)
		}
		if _, err := p.check(config, root, checked); err != nil {
			return nil, err
		}
		closure := map[string]bool{}
		packages.Visit([]*packages.Package{root}, nil, func(pkg *packages.Package) {
			closure[pkg.PkgPath] = true
		})
		p.closures[root.PkgPath] = closure
	}
	slices.SortFunc(p.packages, func(a, b *sourcePackage) int { return cmp.Compare(a.path, b.path) })
	return p, nil
}

func inModule(config Config, pkg *packages.Package) bool {
	return pkg.Module != nil && pkg.Module.Path == config.ModulePath
}

type importMap map[string]*types.Package

func (m importMap) Import(path string) (*types.Package, error) {
	if path == "unsafe" {
		return types.Unsafe, nil
	}
	if pkg := m[path]; pkg != nil {
		return pkg, nil
	}
	return nil, fmt.Errorf("no package for import %q", path)
}

func (p *program) check(config Config, pkg *packages.Package, checked map[*packages.Package]*types.Package) (*types.Package, error) {
	if done := checked[pkg]; done != nil {
		return done, nil
	}
	if pkg.PkgPath == "unsafe" {
		checked[pkg] = types.Unsafe
		return types.Unsafe, nil
	}
	if len(pkg.Errors) != 0 {
		return nil, fmt.Errorf("instrument: load %s: %w", pkg.PkgPath, pkg.Errors[0])
	}
	imports := importMap{}
	paths := make([]string, 0, len(pkg.Imports))
	for path := range pkg.Imports {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		imported, err := p.check(config, pkg.Imports[path], checked)
		if err != nil {
			return nil, err
		}
		imports[path] = imported
	}
	own := inModule(config, pkg)
	native := pkg.PkgPath == natsGo || pkg.PkgPath == natsGo+"/jetstream"
	source := &sourcePackage{path: pkg.PkgPath}
	names := slices.Clone(pkg.CompiledGoFiles)
	slices.Sort(names)
	var files []*ast.File
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			return nil, fmt.Errorf("instrument: read %s: %w", name, err)
		}
		mode := parser.SkipObjectResolution
		if own {
			mode |= parser.ParseComments
		}
		syntax, err := parser.ParseFile(p.fset, name, data, mode)
		if err != nil {
			return nil, fmt.Errorf("instrument: parse %s: %w", name, err)
		}
		if bytes.Contains(data, []byte("storeaudit")) || bytes.Contains(data, []byte("Storeaudit")) {
			if p.identifiers == nil {
				p.identifiers = map[string]bool{}
			}
			ast.Inspect(syntax, func(node ast.Node) bool {
				if name, ok := node.(*ast.Ident); ok && (strings.HasPrefix(name.Name, "storeaudit") || strings.HasPrefix(name.Name, "Storeaudit")) {
					p.identifiers[name.Name] = true
				}
				return true
			})
		}
		if native {
			for _, declaration := range syntax.Decls {
				if fn, ok := declaration.(*ast.FuncDecl); ok && !objectRead(pkg.PkgPath, fn) {
					fn.Body = nil
				}
			}
		}
		files = append(files, syntax)
		if !own {
			continue
		}
		path, err := p.modulePath(name)
		if err != nil {
			return nil, err
		}
		file := p.fset.File(syntax.FileStart)
		source.files = append(source.files, &sourceFile{path: path, data: data, syntax: syntax, token: file, next: file.LineCount() + 1})
		source.dir = filepath.ToSlash(filepath.Dir(path))
	}
	var problems []error
	settings := &types.Config{
		Importer: imports, Sizes: pkg.TypesSizes, IgnoreFuncBodies: !own && !native,
		Error: func(err error) { problems = append(problems, err) },
	}
	if pkg.Module != nil && pkg.Module.GoVersion != "" {
		settings.GoVersion = "go" + pkg.Module.GoVersion
	}
	var info *types.Info
	if own || native {
		info = &types.Info{
			Types: map[ast.Expr]types.TypeAndValue{}, Instances: map[*ast.Ident]types.Instance{},
			Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		}
	}
	typed, _ := settings.Check(pkg.PkgPath, p.fset, files, info)
	if own && len(problems) != 0 {
		return nil, fmt.Errorf("instrument: typecheck %s: %w", pkg.PkgPath, errors.Join(problems...))
	}
	if native {
		if err := p.readObjectCalls(typed, info, files, problems); err != nil {
			return nil, err
		}
	}
	checked[pkg] = typed
	if pkg.PkgPath == natsGo {
		p.nats = typed
	}
	if !own {
		return typed, nil
	}
	for _, name := range pkg.IgnoredFiles {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path, err := p.modulePath(name)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return nil, fmt.Errorf("instrument: read %s: %w", name, err)
		}
		source.excluded = append(source.excluded, File{Path: path, Data: data})
	}
	source.types, source.info = typed, info
	p.packages = append(p.packages, source)
	p.byPath[source.path] = source
	return typed, nil
}

func (p *program) modulePath(name string) (string, error) {
	path, err := filepath.Rel(p.module, name)
	if err != nil || !filepath.IsLocal(path) {
		return "", fmt.Errorf("instrument: source %s is outside the module", name)
	}
	return filepath.ToSlash(path), nil
}

func (p *program) position(pos token.Pos) token.Position { return p.fset.PositionFor(pos, false) }

func (p *program) names() *strings.Replacer {
	for prefix, i := "storeaudit", 1; ; prefix, i = fmt.Sprintf("storeaudit%d", i), i+1 {
		exported, taken := "S"+prefix[1:], false
		for name := range p.identifiers {
			taken = taken || strings.HasPrefix(name, prefix) || strings.HasPrefix(name, exported)
		}
		if !taken {
			return strings.NewReplacer(freshExported, exported, fresh, prefix)
		}
	}
}

func objectRead(pkg string, fn *ast.FuncDecl) bool {
	if fn.Recv == nil || len(fn.Recv.List) != 1 {
		return false
	}
	receiver := ast.Unparen(fn.Recv.List[0].Type)
	if pointer, ok := receiver.(*ast.StarExpr); ok {
		receiver = ast.Unparen(pointer.X)
	}
	name, ok := receiver.(*ast.Ident)
	return ok && name.Name == "obs" && (fn.Name.Name == "Get" || pkg == natsGo+"/jetstream" && fn.Name.Name == "get")
}

func (p *program) readObjectCalls(pkg *types.Package, info *types.Info, files []*ast.File, problems []error) error {
	want := map[string]bool{"Get": false}
	if pkg.Path() == natsGo+"/jetstream" {
		want["get"] = false
	}
	type site struct {
		function, file string
		line           int
	}
	calls := map[site][]register.Source{}
	for _, file := range files {
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || !objectRead(pkg.Path(), fn) || fn.Body == nil {
				continue
			}
			for _, problem := range problems {
				if typed, ok := problem.(types.Error); ok && fn.Body.Pos() <= typed.Pos && typed.Pos <= fn.Body.End() {
					return fmt.Errorf("instrument: typecheck native read %s %s: %w", pkg.Path(), fn.Name.Name, problem)
				}
			}
			target, ok := info.Defs[fn.Name].(*types.Func)
			if !ok {
				return fmt.Errorf("instrument: native read %s %s has no typed declaration", pkg.Path(), fn.Name.Name)
			}
			want[fn.Name.Name] = true
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if _, literal := node.(*ast.FuncLit); literal {
					return false
				}
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				called, ok := typeutil.Callee(info, call).(*types.Func)
				if !ok || called.Pkg() != pkg {
					return true
				}
				targets := nativeTargets(pkg, called)
				if len(targets) == 0 {
					return true
				}
				start, end := p.position(call.Lparen), p.position(call.End()-1)
				for line := start.Line; line <= end.Line; line++ {
					key := site{runtimeName(target), filepath.Base(start.Filename), line}
					calls[key] = append(calls[key], targets...)
				}
				return true
			})
		}
	}
	for name, found := range want {
		if !found {
			return fmt.Errorf("instrument: selected native package %s has no original (*obs).%s body", pkg.Path(), name)
		}
	}
	var added []register.NativeCall
	compare := func(a, b register.Source) int {
		return cmp.Or(strings.Compare(a.Package, b.Package), strings.Compare(a.Function, b.Function))
	}
	for at, targets := range calls {
		slices.SortFunc(targets, compare)
		added = append(added, register.NativeCall{Package: pkg.Path(), Function: at.function, File: at.file, Line: at.line, Targets: slices.CompactFunc(targets, func(a, b register.Source) bool { return compare(a, b) == 0 })})
	}
	slices.SortFunc(added, func(a, b register.NativeCall) int {
		return cmp.Or(strings.Compare(a.Function, b.Function), strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line))
	})
	p.objectCalls = append(p.objectCalls, added...)
	return nil
}

func runtimeName(fn *types.Func) string {
	name := fn.Name()
	if receiver := fn.Signature().Recv(); receiver != nil {
		name = types.TypeString(receiver.Type(), func(*types.Package) string { return "" }) + "." + name
		if strings.HasPrefix(name, "*") {
			name = "(" + strings.TrimSuffix(name, "."+fn.Name()) + ")." + fn.Name()
		}
	}
	return name
}

func nativeTargets(pkg *types.Package, fn *types.Func) []register.Source {
	if !abstract(fn) {
		return []register.Source{{Package: pkg.Path(), Function: runtimeName(fn)}}
	}
	iface := fn.Signature().Recv().Type().Underlying().(*types.Interface)
	var targets []register.Source
	for _, name := range pkg.Scope().Names() {
		object, ok := pkg.Scope().Lookup(name).(*types.TypeName)
		if !ok {
			continue
		}
		t := types.Unalias(object.Type())
		if _, isInterface := t.Underlying().(*types.Interface); isInterface {
			continue
		}
		if named, ok := t.(*types.Named); ok && named.TypeParams().Len() > 0 {
			continue
		}
		for _, t := range []types.Type{t, types.NewPointer(t)} {
			if !types.Implements(t, iface) {
				continue
			}
			method, _, _ := types.LookupFieldOrMethod(t, false, pkg, fn.Name())
			if concrete, ok := method.(*types.Func); ok && concrete.Pkg() == pkg && !abstract(concrete) {
				targets = append(targets, register.Source{Package: pkg.Path(), Function: runtimeName(concrete)})
			}
		}
	}
	return targets
}
