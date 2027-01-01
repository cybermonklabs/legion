package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// file is one Go file of the package, with the source its declarations are cut from.
type file struct {
	name string // base name
	src  []byte
	ast  *ast.File
	kind string // lib, test or xtest
	pkg  *pkg
}

func (f *file) stem() string { return strings.TrimSuffix(f.name, "_test.go") }

// pkg is one type-checked package: the library with its inside tests, or the outside tests.
type pkg struct {
	path  string
	dir   string // absolute directory of the package, where known
	types *types.Package
	info  *types.Info
	files []*file
	decls []*decl // in file and source order
	byPos []*decl
	// leftOut names the files of the directory that the build tags leave out.
	leftOut []string
}

// home is the label of the package that the move starts from: "api", or "core" for api/core.
func (p *pkg) home() string {
	if strings.HasSuffix(p.path, "/api/core") {
		return "core"
	}
	return "api"
}

// apiPath is the import path of the api package that every label stands under.
func (p *pkg) apiPath() string {
	if p.home() == "core" {
		return strings.TrimSuffix(p.path, "/core")
	}
	return p.path
}

// apiDir is the directory of the api package that every label stands under.
func (p *pkg) apiDir() string {
	if p.home() == "core" {
		return filepath.Dir(p.dir)
	}
	return p.dir
}

// serverName is the name of the source package's server type. A method of that type moves without
// the type: it becomes a method of its destination's own Server.
func (p *pkg) serverName() string {
	if p.home() == "core" {
		return "Server"
	}
	return "server"
}

// loader reads one package directory of a checkout and type-checks it against the export data of
// what it imports. It compiles neither the package nor its tests.
type loader struct {
	fset    *token.FileSet
	dir     string // absolute
	path    string // import path
	ctx     build.Context
	exports map[string]string
	// module says that exports holds every package of the module, so checkOutput can read them all.
	module bool
	// imports holds what each package that checkOutput read imports after the move.
	imports map[string][]string
}

func newLoader(dir string, tags []string) (*loader, error) {
	l := &loader{fset: token.NewFileSet(), dir: dir, ctx: build.Default}
	l.ctx.BuildTags = tags
	out, err := l.golist("-f", "{{.ImportPath}}", ".")
	l.path = strings.TrimSpace(string(out))
	return l, err
}

func (l *loader) golist(args ...string) ([]byte, error) {
	args = append([]string{"list", "-tags", strings.Join(l.ctx.BuildTags, ",")}, args...)
	cmd := exec.Command("go", args...)
	cmd.Dir = l.dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w\n%s", strings.Join(args[:min(len(args), 8)], " "), err, stderr.String())
	}
	return out, nil
}

// read parses every Go file of the directory that the build tags admit. A file they leave out is
// returned by name: the caller refuses to go on where it holds something to move.
func (l *loader) read() (files []*file, out []string, err error) {
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(l.dir, n))
		if err != nil {
			return nil, nil, err
		}
		ok, err := l.ctx.MatchFile(l.dir, n)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			out = append(out, n)
			continue
		}
		f, err := l.parse(n, src)
		if err != nil {
			return nil, nil, err
		}
		files = append(files, f)
	}
	return files, out, nil
}

func (l *loader) parse(name string, src []byte) (*file, error) {
	parsed, err := parser.ParseFile(l.fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	f := &file{name: name, src: src, ast: parsed, kind: "lib"}
	if strings.HasSuffix(name, "_test.go") {
		f.kind = "test"
		if strings.HasSuffix(parsed.Name.Name, "_test") {
			f.kind = "xtest"
		}
	}
	return f, nil
}

// loadExports builds the packages the files import and records where their export data is.
func (l *loader) loadExports(files []*file) error {
	imports := map[string]bool{}
	for _, f := range files {
		for _, i := range f.ast.Imports {
			imports[importPath(i)] = true
		}
	}
	delete(imports, "unsafe")
	delete(imports, "C")
	return l.loadExportPaths(sorted(imports))
}

func (l *loader) loadExportPaths(paths []string) error {
	args := append([]string{"-export", "-deps", "-f", "{{.ImportPath}}\t{{.Export}}"}, paths...)
	out, err := l.golist(args...)
	if err != nil {
		return err
	}
	if l.exports == nil {
		l.exports = map[string]string{}
	}
	for line := range strings.Lines(string(out)) {
		if p, f, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t"); ok && f != "" {
			l.exports[p] = f
		}
	}
	return nil
}

func (l *loader) importer() types.Importer {
	return importer.ForCompiler(l.fset, "gc", func(p string) (io.ReadCloser, error) {
		f, ok := l.exports[p]
		if !ok {
			return nil, fmt.Errorf("no export data of %s", p)
		}
		return os.Open(f)
	})
}

// check type-checks files as one package and returns its errors in full.
func (l *loader) check(path string, files []*file, imp types.Importer) (*pkg, []error) {
	var errs []error
	conf := types.Config{Importer: imp, Error: func(err error) { errs = append(errs, err) }}
	info := &types.Info{
		Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{},
		Types: map[ast.Expr]types.TypeAndValue{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
		Implicits: map[ast.Node]types.Object{}, Scopes: map[ast.Node]*types.Scope{},
		Instances: map[*ast.Ident]types.Instance{},
	}
	p := &pkg{path: path, info: info, files: files}
	parsed := make([]*ast.File, len(files))
	for i, f := range files {
		parsed[i] = f.ast
		f.pkg = p
	}
	p.types, _ = conf.Check(path, l.fset, parsed, info)
	return p, errs
}

func importPath(i *ast.ImportSpec) string { return strings.Trim(i.Path.Value, "`\"") }

func sorted[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func (p *pkg) at(pos token.Pos) *decl {
	i := sort.Search(len(p.byPos), func(i int) bool { return p.byPos[i].node.Pos() > pos }) - 1
	if i >= 0 && pos <= p.byPos[i].node.End() {
		return p.byPos[i]
	}
	return nil
}
