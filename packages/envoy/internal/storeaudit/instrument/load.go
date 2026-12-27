package instrument

import (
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
	fset     *token.FileSet
	module   string
	packages []*sourcePackage
	byPath   map[string]*sourcePackage
	closures map[string]map[string]bool
	bodies   map[string]*ast.File
	nats     *types.Package
}

// load typechecks the tagged selection of the roots. Dependencies outside the module contribute
// their declarations alone, so a serving closure stays within the producer's memory.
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
			if inModule(config, pkg) {
				closure[pkg.PkgPath] = true
			}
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
		Importer: imports, Sizes: pkg.TypesSizes, IgnoreFuncBodies: !own,
		Error: func(err error) { problems = append(problems, err) },
	}
	if pkg.Module != nil && pkg.Module.GoVersion != "" {
		settings.GoVersion = "go" + pkg.Module.GoVersion
	}
	var info *types.Info
	if own {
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

// position is where an original token is, without the source's own line directives.
func (p *program) position(pos token.Pos) token.Position { return p.fset.PositionFor(pos, false) }
