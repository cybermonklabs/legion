package sqllint

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
)

// Load reads the production SQL census, optionally restricted to named module owners.
func Load(ctx context.Context, root string, modules ...string) (*Census, error) {
	set, err := tables.Load(os.DirFS(root))
	if err != nil {
		return nil, err
	}
	dirs, err := packageDirs(set, modules...)
	if err != nil {
		return nil, err
	}
	if len(dirs) == 0 && len(modules) > 0 {
		return newCensus(os.DirFS(root), set), nil
	}
	patterns := make([]string, len(dirs))
	for i, dir := range dirs {
		rel, _ := tables.EnvoyRel(dir)
		patterns[i] = "./" + rel
	}
	fset := token.NewFileSet()
	imports, err := sqlsites.GoImporter(ctx, filepath.Join(root, tables.EnvoyTree), fset, patterns...)
	if err != nil {
		return nil, err
	}
	return load(root, set, fset, imports, modules...)
}

func loadCheckout(ctx context.Context, root string) (*Census, error) {
	return Load(ctx, root)
}

// LoadWithImporter reads the same census using already-built compiler export data.
func LoadWithImporter(root string, fset *token.FileSet, imports types.Importer, modules ...string) (*Census, error) {
	set, err := tables.Load(os.DirFS(root))
	if err != nil {
		return nil, err
	}
	return load(root, set, fset, imports, modules...)
}

func packageDirs(set *tables.Set, modules ...string) ([]string, error) {
	for _, module := range modules {
		if !slices.ContainsFunc(set.Modules, func(held tables.Module) bool { return held.ID == module }) {
			return nil, fmt.Errorf("unknown SQL inventory module %q", module)
		}
	}
	tree, err := set.TreePackages()
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, pkg := range tree {
		if tables.IsTestSupport(pkg.Dir) {
			continue
		}
		for _, name := range pkg.Files {
			if !tables.IsNonTestGo(name) {
				continue
			}
			module, err := set.ModuleOf(path.Join(pkg.Dir, name))
			if err != nil {
				return nil, err
			}
			if module != "" && (len(modules) == 0 || slices.Contains(modules, module)) {
				dirs = append(dirs, pkg.Dir)
				break
			}
		}
	}
	return dirs, nil
}

func load(root string, set *tables.Set, fset *token.FileSet, imports types.Importer, modules ...string) (*Census, error) {
	dirs, err := packageDirs(set, modules...)
	if err != nil {
		return nil, err
	}
	census := newCensus(os.DirFS(root), set)
	scanner := sqlsites.New(root, set, "untyped")
	scanner.SelectModules(modules...)
	for _, dir := range dirs {
		pkg, err := checkPackage(root, dir, fset, imports)
		if err != nil {
			return nil, err
		}
		census.OtherBuilds += pkg.ignored
		result, err := scanner.Scan(fset, pkg.files, pkg.info)
		if err != nil {
			return nil, err
		}
		census.add(result)
	}
	scanner.FinishInventory(census.Inventory)
	if census.Packages == 0 && len(modules) == 0 {
		return nil, fmt.Errorf("the module notes of %s hold no Go package", root)
	}
	if len(modules) == 0 {
		return census, census.addFunctions(scanner.FunctionBaseline())
	}
	return census, nil
}

type checkedPackage struct {
	files   []*ast.File
	info    *types.Info
	ignored int
}

func checkPackage(root, dir string, fset *token.FileSet, imports types.Importer) (checkedPackage, error) {
	target := build.Default
	target.GOOS = "linux"
	match, err := target.ImportDir(filepath.Join(root, dir), 0)
	ignored := len(slices.DeleteFunc(slices.Clone(match.IgnoredGoFiles), func(name string) bool {
		return !tables.IsNonTestGo(name)
	}))
	var none *build.NoGoError
	if errors.As(err, &none) {
		return checkedPackage{ignored: ignored}, nil
	}
	if err != nil {
		return checkedPackage{}, err
	}
	pkg := checkedPackage{ignored: ignored, info: &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}}
	for _, name := range match.GoFiles {
		file, err := parser.ParseFile(fset, filepath.Join(root, dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return checkedPackage{}, err
		}
		pkg.files = append(pkg.files, file)
	}
	rel, _ := tables.EnvoyRel(dir)
	config := types.Config{Importer: imports}
	if _, err := config.Check(path.Join("github.com/sjawhar/envoy", rel), fset, pkg.files, pkg.info); err != nil {
		return checkedPackage{}, fmt.Errorf("type-check %s: %w", dir, err)
	}
	return pkg, nil
}
