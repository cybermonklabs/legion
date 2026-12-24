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
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// listFields are the fields of go list's packages the census reads.
const listFields = "Dir,ImportPath,Name,Export,GoFiles,CgoFiles,Imports,ImportMap,ForTest,Standard,DepOnly,Module,Error,DepsErrors"

// listedPackage is what the census reads of one package go list names.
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

// listErrors records the errors go list reports for p and for its dependencies.
func (c *census) listErrors(p *listedPackage) {
	if p.Error != nil {
		c.unknownf("%s: %s", p.ImportPath, p.Error.Err)
	}
	for _, e := range p.DepsErrors {
		c.unknownf("%s: %s", p.ImportPath, e.Err)
	}
}

// load reads the root's module path, then lists its packages (list).
func (c *census) load(args, env []string) {
	module, err := modulePath(c.root)
	if err != nil {
		c.unknownf("%s: %v", c.root, err)
		return
	}
	c.module = module
	c.list(args, env)
}

// list runs go with args in the root, with env (nil for the census's own environment), and sorts
// the packages it names.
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
			if p.Module != nil && p.Module.Path == c.module && !p.Standard && (!p.DepOnly || c.dependencies) {
				c.packages = append(c.packages, p)
				if c.dir == "" {
					c.dir = p.Module.Dir
				}
			}
		}
	}
	if c.dir == "" {
		c.dir = c.root
	}
	slices.SortFunc(c.packages, func(a, b *listedPackage) int { return cmp.Compare(a.ImportPath, b.ImportPath) })
}

// isTestMain reports whether p is the main package go list -test generates for a test binary.
func isTestMain(p *listedPackage) bool {
	return p.Name == "main" && strings.HasSuffix(p.ImportPath, ".test") && slices.Contains(p.Imports, "testing/internal/testdeps")
}

// modulePath is the module path the go.mod of root declares.
func modulePath(root string) (string, error) {
	command := exec.Command("go", "mod", "edit", "-json", filepath.Join(root, "go.mod"))
	command.Dir = root
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("go mod edit -json: %v: %s", err, stderr.String())
	}
	var mod struct{ Module struct{ Path string } }
	if err := json.Unmarshal(output, &mod); err != nil {
		return "", fmt.Errorf("go mod edit -json: %v", err)
	}
	if mod.Module.Path == "" {
		return "", fmt.Errorf("%s names no module", filepath.Join(root, "go.mod"))
	}
	return mod.Module.Path, nil
}

// leftOut is the set of the module's packages the rule leaves out: each that imports testing in
// a non-test file, or imports a package of the module that is left out.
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

// nonTestFiles are the files of p's own build.
func nonTestFiles(p *listedPackage) []string {
	return slices.Concat(p.GoFiles, p.CgoFiles)
}

// world is one build's packages, each imported from the export data go list wrote for it: the
// plain build, or a test binary's, in which the packages go list built again for the test take the
// place of their plain builds. Each world has an importer of its own, whose packages are keyed by
// their path without go list's " [p.test]" suffix, as the compiler wrote them into export data,
// and the file set that importer and the sources checked in the world share: the importer adds a
// file to it for each source file its export data names, so a world, its cache and its file set go
// together, and a test binary's are dropped with it (readTests).
type world struct {
	fset    *token.FileSet
	overlay map[string]string
	gc      types.Importer
}

// newWorld is the plain build, with overlay's export data, by path, in place of the plain one's,
// over fset.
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

// importer imports for a package whose ImportMap is importMap; a package of sources, checked from
// its source, is taken before export data.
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

// withoutVariant is an import path without go list's suffix for a package built for a test
// binary ("p [p.test]").
func withoutVariant(path string) string {
	if i := strings.Index(path, " ["); i >= 0 {
		return path[:i]
	}
	return path
}

// checked is one package parsed and type-checked from its source, over fset.
type checked struct {
	fset  *token.FileSet
	files []*ast.File
	info  *types.Info
	pkg   *types.Package
}

// typeCheck is check, with its error recorded as UNKNOWN.
func (c *census) typeCheck(fset *token.FileSet, p *listedPackage, path string, names []string, imports types.Importer) *checked {
	checked, err := c.check(fset, p, path, names, imports)
	if err != nil {
		c.unknownf("%s: %v", p.ImportPath, err)
	}
	return checked
}

// check parses the files of p that names lists into fset, the file set of the world imports
// belongs to, and type-checks them as package path, for the census's GOARCH, and returns its first
// error, with how many more there are. It returns no package when a file does not parse.
func (c *census) check(fset *token.FileSet, p *listedPackage, path string, names []string, imports types.Importer) (*checked, error) {
	var files []*ast.File
	for _, name := range names {
		if !filepath.IsAbs(name) {
			name = filepath.Join(p.Dir, name)
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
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
