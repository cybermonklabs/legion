package main

import (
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

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/go/packages"
)

type function struct {
	decl *ast.FuncDecl
	pkg  *packages.Package
}

type testFile struct {
	name string
	path string
	src  []byte
	ast  *ast.File
	pkg  *packages.Package
}

type program struct {
	fset  *token.FileSet
	funcs map[string]*function
	files []*testFile
	short map[string]string
}

func load(dir string, in input, patterns []string) (*program, error) {
	root, module, err := moduleOf(dir)
	if err != nil {
		return nil, err
	}
	var whole []func(string) bool
	var targets []func(string) bool
	for _, pattern := range patterns {
		folder, below := strings.CutSuffix(filepath.Join(root, pattern), string(filepath.Separator)+"...")
		target := func(dir string) bool {
			return dir == folder || below && strings.HasPrefix(dir, folder+string(filepath.Separator))
		}
		whole, targets = append(whole, target), append(targets, target)
	}
	short := map[string]string{}
	for name, path := range in.Packages {
		short[path] = name
		inside, found := strings.CutPrefix(path, module+"/")
		if !found {
			return nil, fmt.Errorf("the package %s is not of the module %s", path, module)
		}
		folder := filepath.Join(root, inside)
		whole = append(whole, func(dir string) bool { return dir == folder })
		if !slices.ContainsFunc(targets, func(target func(string) bool) bool { return target(folder) }) {
			patterns = append(patterns, "./"+inside)
		}
	}
	holds := func(sets []func(string) bool, name string) bool {
		return slices.ContainsFunc(sets, func(set func(string) bool) bool { return set(filepath.Dir(name)) })
	}
	fset := token.NewFileSet()
	loaded, err := packages.Load(&packages.Config{
		Dir: root, Fset: fset, Tests: true, Env: append(os.Environ(), "CGO_ENABLED=0"),
		BuildFlags: []string{"-tags=" + strings.Join(in.Tags, ",")},
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports | packages.NeedDeps |
			packages.NeedTypes | packages.NeedTypesSizes | packages.NeedSyntax | packages.NeedTypesInfo,
		ParseFile: func(fset *token.FileSet, name string, src []byte) (*ast.File, error) {
			file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
			if file != nil && !holds(whole, name) {
				for _, decl := range file.Decls {
					if f, ok := decl.(*ast.FuncDecl); ok {
						f.Body = nil
					}
				}
			}
			return file, err
		},
	}, patterns...)
	if err != nil {
		return nil, err
	}
	loaded = slices.DeleteFunc(loaded, func(pkg *packages.Package) bool { return strings.HasSuffix(pkg.ID, ".test") })
	var faults []error
	for _, pkg := range loaded {
		for _, fault := range pkg.Errors {
			faults = append(faults, fault)
		}
	}
	if err := errors.Join(faults...); err != nil {
		return nil, err
	}
	prog := &program{fset: fset, funcs: map[string]*function{}, short: short}
	slices.SortStableFunc(loaded, func(a, b *packages.Package) int { return len(b.ID) - len(a.ID) })
	seen := map[string]bool{}
	for _, pkg := range loaded {
		for _, file := range pkg.Syntax {
			path := fset.Position(file.FileStart).Filename
			if !holds(whole, path) {
				continue
			}
			for _, decl := range file.Decls {
				if f, ok := decl.(*ast.FuncDecl); ok && f.Body != nil {
					object, _ := pkg.TypesInfo.Defs[f.Name].(*types.Func)
					if key := object.FullName(); prog.funcs[key] == nil {
						prog.funcs[key] = &function{decl: f, pkg: pkg}
					}
				}
			}
			if seen[path] || !holds(targets, path) || !strings.HasSuffix(path, "_test.go") && short[pkg.PkgPath] == "" {
				continue
			}
			seen[path] = true
			src, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			name, err := filepath.Rel(root, path)
			if err != nil {
				return nil, err
			}
			prog.files = append(prog.files, &testFile{name: name, path: path, src: src, ast: file, pkg: pkg})
		}
	}
	slices.SortFunc(prog.files, func(a, b *testFile) int { return strings.Compare(a.name, b.name) })
	return prog, nil
}

func moduleOf(dir string) (root, module string, err error) {
	for root = dir; ; root = filepath.Dir(root) {
		raw, err := os.ReadFile(filepath.Join(root, "go.mod"))
		if err == nil {
			return root, modfile.ModulePath(raw), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
		if root == filepath.Dir(root) {
			return "", "", fmt.Errorf("no go.mod above %s", dir)
		}
	}
}
