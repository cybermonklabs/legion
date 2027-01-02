package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const listFields = "Dir,ImportPath,Name,Export,GoFiles,CgoFiles,Imports,ImportMap,ForTest,Standard,DepOnly,Module,Error,DepsErrors"

type listedPackage struct {
	Dir        string
	ImportPath string
	Name       string
	Export     string
	GoFiles    []string
	CgoFiles   []string
	Imports    []string
	ImportMap  map[string]string
	ForTest    string
	Standard   bool
	DepOnly    bool
	Module     *struct{ Path, Dir string }
	Error      *struct{ Err string }
	DepsErrors []*struct{ Err string }
}

func (c *census) listErrors(p *listedPackage) {
	if p.Error != nil {
		c.unknownf("%s: %s", p.ImportPath, p.Error.Err)
	}
	for _, e := range p.DepsErrors {
		c.unknownf("%s: %s", p.ImportPath, e.Err)
	}
}

func (c *census) load(args, env []string) {
	module, err := modulePath(c.root)
	if err != nil {
		c.unknownf("%s: %v", c.root, err)
		return
	}
	c.module = module
	c.list(args, env)
}

func (c *census) list(args, env []string) {
	command := exec.Command("go", args...)
	command.Dir = c.root
	if env != nil {
		command.Env = append(env, "PWD="+c.root)
	}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		c.unknownf("go %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	c.exports = map[string]string{}
	c.variants = map[string][]*listedPackage{}
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		p := new(listedPackage)
		if err := decoder.Decode(p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			c.unknownf("go %s: read its answer: %v", strings.Join(args, " "), err)
			break
		}
		switch {
		case p.ForTest != "":
			c.variants[p.ForTest] = append(c.variants[p.ForTest], p)
		case isTestMain(p):
		default:
			c.exports[p.ImportPath] = p.Export
			if p.Module != nil && p.Module.Path == natsModule {
				c.nats = append(c.nats, p)
			}
			switch {
			case p.Module != nil && under(p.ImportPath, c.module) && !p.Standard && (!p.DepOnly || c.dependencies):
				c.packages = append(c.packages, p)
				if c.dir == "" {
					c.dir = filepath.Join(p.Module.Dir, strings.TrimPrefix(c.module, p.Module.Path))
				}
			case !p.DepOnly:
				c.listErrors(p)
			}
		}
	}
	if c.dir == "" {
		c.dir = c.root
	}
	slices.SortFunc(c.packages, func(a, b *listedPackage) int { return cmp.Compare(a.ImportPath, b.ImportPath) })
}

func isTestMain(p *listedPackage) bool {
	return p.Name == "main" && strings.HasSuffix(p.ImportPath, ".test") && slices.Contains(p.Imports, "testing/internal/testdeps")
}

// modulePath gives the import path of the packages at root: the path of the module that holds root,
// and the path from that module's root to it.
func modulePath(root string) (string, error) {
	command := exec.Command("go", "list", "-m", "-json")
	command.Dir = root
	command.Env = append(os.Environ(), "GOWORK=off", "PWD="+root)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("go list -m -json: %v: %s", err, stderr.String())
	}
	var mod struct{ Path, Dir string }
	if err := json.Unmarshal(output, &mod); err != nil {
		return "", fmt.Errorf("go list -m -json: %v", err)
	}
	below, err := filepath.Rel(mod.Dir, root)
	if err != nil {
		return "", err
	}
	return path.Join(mod.Path, filepath.ToSlash(below)), nil
}

func under(importPath, tree string) bool {
	return importPath == tree || strings.HasPrefix(importPath, tree+"/")
}

func (c *census) leftOut() map[string]bool {
	module := map[string]*listedPackage{}
	for _, p := range c.packages {
		module[p.ImportPath] = p
	}
	left := map[string]bool{}
	done := map[string]bool{}
	var visit func(p *listedPackage) bool
	visit = func(p *listedPackage) bool {
		if done[p.ImportPath] {
			return left[p.ImportPath]
		}
		done[p.ImportPath] = true
		for _, path := range p.Imports {
			if imported := module[path]; path == "testing" || imported != nil && visit(imported) {
				left[p.ImportPath] = true
			}
		}
		return left[p.ImportPath]
	}
	for _, p := range c.packages {
		visit(p)
	}
	return left
}

func nonTestFiles(p *listedPackage) []string {
	return slices.Concat(p.GoFiles, p.CgoFiles)
}

type world struct {
	fset    *token.FileSet
	overlay map[string]string
	gc      types.Importer
}

func (c *census) newWorld(fset *token.FileSet, overlay map[string]string) *world {
	w := &world{fset: fset, overlay: overlay}
	w.gc = importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		file, ok := w.overlay[path]
		if !ok {
			file = c.exports[path]
		}
		if file == "" {
			return nil, fmt.Errorf("go list gave no export data for %s", path)
		}
		return os.Open(file)
	})
	return w
}

func (w *world) importer(importMap map[string]string, sources map[string]*types.Package) types.Importer {
	return packageImporter{world: w, importMap: importMap, sources: sources}
}

type packageImporter struct {
	world     *world
	importMap map[string]string
	sources   map[string]*types.Package
}

func (i packageImporter) Import(path string) (*types.Package, error) {
	if mapped, ok := i.importMap[path]; ok {
		path = mapped
	}
	path = withoutVariant(path)
	if pkg := i.sources[path]; pkg != nil {
		return pkg, nil
	}
	return i.world.gc.Import(path)
}

func withoutVariant(path string) string {
	if i := strings.Index(path, " ["); i >= 0 {
		return path[:i]
	}
	return path
}

type checked struct {
	fset  *token.FileSet
	files []*ast.File
	info  *types.Info
	pkg   *types.Package
}

func (c *census) typeCheck(fset *token.FileSet, p *listedPackage, path string, names []string, imports types.Importer) *checked {
	checked, err := c.check(fset, p, path, names, imports)
	if err != nil {
		c.unknownf("%s: %v", p.ImportPath, err)
	}
	return checked
}

func (c *census) check(fset *token.FileSet, p *listedPackage, path string, names []string, imports types.Importer) (*checked, error) {
	var files []*ast.File
	for _, name := range names {
		if !filepath.IsAbs(name) {
			name = filepath.Join(p.Dir, name)
		}
		var src any
		if replacement, ok := c.replaced[name]; ok {
			content, err := os.ReadFile(replacement)
			if err != nil {
				return nil, err
			}
			src = content
		}
		file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	info := &types.Info{
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	var errs []error
	config := types.Config{
		Importer:    imports,
		FakeImportC: len(p.CgoFiles) > 0,
		Sizes:       types.SizesFor("gc", cmp.Or(c.goarch, runtime.GOARCH)),
		Error:       func(err error) { errs = append(errs, err) },
	}
	pkg, _ := config.Check(path, fset, files, info)
	result := &checked{fset: fset, files: files, info: info, pkg: pkg}
	switch len(errs) {
	case 0:
		return result, nil
	case 1:
		return result, errs[0]
	}
	return result, fmt.Errorf("%w (and %d more errors)", errs[0], len(errs)-1)
}
