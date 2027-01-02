package main

import (
	"bufio"
	"flag"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/gcexportdata"
	"honnef.co/go/tools/analysis/facts/directives"
	"honnef.co/go/tools/analysis/facts/generated"
	"honnef.co/go/tools/analysis/lint"
	"honnef.co/go/tools/unused"
)

type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, " ") }

func (l *listFlag) Set(value string) error {
	*l = append(*l, value)
	return nil
}

func expandParams(args []string) ([]string, error) {
	var out []string
	for _, arg := range args {
		name, ok := strings.CutPrefix(arg, "@")
		if !ok {
			out = append(out, arg)
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(string(data)) {
			if line = strings.TrimSuffix(line, "\n"); line != "" {
				out = append(out, line)
			}
		}
	}
	return out, nil
}

func buildContext(goos, goarch string) build.Context {
	ctxt := build.Default
	ctxt.GOOS, ctxt.GOARCH = goos, goarch
	ctxt.CgoEnabled = false
	ctxt.BuildTags = nil
	return ctxt
}

func builds(ctxt *build.Context, file string) (bool, error) {
	name := filepath.Base(file)
	if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
		return false, nil
	}
	ok, err := ctxt.MatchFile(filepath.Dir(file), name)
	if err != nil {
		return false, err
	}
	withCgo := *ctxt
	withCgo.CgoEnabled = true
	compiled, err := withCgo.MatchFile(filepath.Dir(file), name)
	if err != nil {
		return false, err
	}
	if compiled != ok {
		return false, fmt.Errorf("%s: its build constraint depends on cgo, which Bazel compiles the package with and this check reads it without", file)
	}
	if !ok {
		return false, nil
	}
	header, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
	if err != nil {
		return false, err
	}
	for _, spec := range header.Imports {
		if path, err := strconv.Unquote(spec.Path.Value); err == nil && path == "C" {
			return false, nil
		}
	}
	return true, nil
}

func goVersion(gomod string) (string, error) {
	data, err := os.ReadFile(gomod)
	if err != nil {
		return "", err
	}
	file, err := modfile.ParseLax(gomod, data, nil)
	if err != nil {
		return "", err
	}
	if file.Go == nil {
		return "", nil
	}
	return "go" + file.Go.Version, nil
}

func analyzePackage(args []string) error {
	fs := flag.NewFlagSet("unusedcheck package", flag.ContinueOnError)
	importPath := fs.String("importpath", "", "the package's import path")
	gomod := fs.String("gomod", "", "the go.mod of the package's module, for its Go version")
	stdlib := fs.String("stdlib", "", "the directory of the standard library's archives, <import path>.a")
	goos := fs.String("goos", "linux", "GOOS of the build constraints")
	goarch := fs.String("goarch", "amd64", "GOARCH of the build constraints and of the sizes of types")
	base := fs.String("base", ".", "the directory the report's paths are relative to")
	out := fs.String("out", "", "the report")
	var arcs, srcs listFlag
	fs.Var(&arcs, "arc", "<import path>[:<import path>...]=<export data> of a direct import; repeated")
	fs.Var(&srcs, "src", "a source file of the package, whatever its build constraints; repeated")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *importPath == "" || *stdlib == "" || *out == "" {
		return fmt.Errorf("package needs -importpath, -stdlib and -out")
	}

	ctxt := buildContext(*goos, *goarch)
	fset := token.NewFileSet()
	var files []*ast.File
	for _, src := range srcs {
		ok, err := builds(&ctxt, src)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		file, err := parser.ParseFile(fset, src, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		files = append(files, file)
	}

	outFile, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer outFile.Close()
	report := bufio.NewWriter(outFile)
	if len(files) == 0 {
		return report.Flush()
	}

	exports := map[string]string{}
	for _, arc := range arcs {
		paths, file, ok := strings.Cut(arc, "=")
		if !ok {
			return fmt.Errorf("-arc %q: want <import path>=<file>", arc)
		}
		for path := range strings.SplitSeq(paths, ":") {
			exports[path] = file
		}
	}
	imported := map[string]*types.Package{}
	importer := importerFunc(func(path string) (*types.Package, error) {
		if path == "unsafe" {
			return types.Unsafe, nil
		}
		if pkg := imported[path]; pkg != nil && pkg.Complete() {
			return pkg, nil
		}
		file, ok := exports[path]
		if !ok {
			file = filepath.Join(*stdlib, filepath.FromSlash(path)+".a")
		}
		f, err := os.Open(file)
		if err != nil {
			return nil, fmt.Errorf("no export data of %s: %w", path, err)
		}
		defer f.Close()
		r, err := gcexportdata.NewReader(bufio.NewReader(f))
		if err != nil {
			return nil, fmt.Errorf("export data of %s: %w", path, err)
		}
		return gcexportdata.Read(r, fset, imported, path)
	})

	version := ""
	if *gomod != "" {
		if version, err = goVersion(*gomod); err != nil {
			return err
		}
	}
	var typeErrors []error
	config := &types.Config{
		Importer:  importer,
		Sizes:     types.SizesFor("gc", *goarch),
		GoVersion: version,
		Error:     func(err error) { typeErrors = append(typeErrors, err) },
	}
	info := &types.Info{
		Types:        map[ast.Expr]types.TypeAndValue{},
		Defs:         map[*ast.Ident]types.Object{},
		Uses:         map[*ast.Ident]types.Object{},
		Implicits:    map[ast.Node]types.Object{},
		Instances:    map[*ast.Ident]types.Instance{},
		Scopes:       map[ast.Node]*types.Scope{},
		Selections:   map[*ast.SelectorExpr]*types.Selection{},
		FileVersions: map[*ast.File]string{},
	}
	pkg, _ := config.Check(*importPath, fset, files, info)
	if len(typeErrors) > 0 {
		for _, err := range typeErrors {
			if terr, ok := err.(types.Error); ok {
				position := terr.Fset.Position(terr.Pos)
				fmt.Fprintf(os.Stderr, "%s:%d:%d: %s (typecheck)\n", relative(*base, position.Filename), position.Line, position.Column, terr.Msg)
			} else {
				fmt.Fprintf(os.Stderr, "%v (typecheck)\n", err)
			}
		}
		return fmt.Errorf("%s does not type-check: %d errors", *importPath, len(typeErrors))
	}

	for _, finding := range findings(fset, files, pkg, info) {
		fmt.Fprintf(report, "%s:%d:%d: %s (unused)\n", relative(*base, finding.position.Filename), finding.position.Line, finding.position.Column, finding.text)
	}
	return report.Flush()
}

type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

func relative(base, path string) string {
	if rel, err := filepath.Rel(base, path); err == nil {
		return filepath.ToSlash(rel)
	}
	return path
}

type finding struct {
	position token.Position
	text     string
}

func findings(fset *token.FileSet, files []*ast.File, pkg *types.Package, info *types.Info) []finding {
	pass := &analysis.Pass{Fset: fset, Files: files, Pkg: pkg, TypesInfo: info}
	generatedFiles, _ := generated.Analyzer.Run(pass)
	fileDirectives, _ := directives.Analyzer.Run(pass)
	nodes := unused.Graph(fset, files, pkg, info,
		fileDirectives.([]lint.Directive),
		generatedFiles.(map[string]generated.Generator),
		unused.Options{
			FieldWritesAreUses:     true,
			PostStatementsAreReads: false,
			ExportedIsUsed:         true,
			ExportedFieldsAreUsed:  true,
			ParametersAreUsed:      true,
			LocalVariablesAreUsed:  true,
			GeneratedIsUsed:        true,
		})
	result := mergeQuietly(nodes)

	used := map[string]bool{}
	for _, object := range result.Used {
		used[fmt.Sprintf("%s %d %s", object.Position.Filename, object.Position.Line, object.Name)] = true
	}
	byName := map[string]*ast.File{}
	for _, file := range files {
		byName[fset.PositionFor(file.Pos(), false).Filename] = file
	}
	ignored := map[string][]ignoredRange{}
	var out []finding
	for _, object := range result.Unused {
		if object.Kind == "type param" || used[fmt.Sprintf("%s %d %s", object.Position.Filename, object.Position.Line, object.Name)] {
			continue
		}
		if filepath.Ext(object.Position.Filename) != ".go" {
			continue
		}
		file := byName[object.Position.Filename]
		if file != nil && ast.IsGenerated(file) {
			continue
		}
		ranges, ok := ignored[object.Position.Filename]
		if !ok && file != nil {
			ranges = ignoredRanges(fset, file)
			ignored[object.Position.Filename] = ranges
		}
		if slices.ContainsFunc(ranges, func(r ignoredRange) bool { return r.covers(object.Position.Line) }) {
			continue
		}
		out = append(out, finding{object.Position, fmt.Sprintf("%s %s is unused", object.Kind, object.Name)})
	}
	slices.SortStableFunc(out, func(a, b finding) int {
		if c := strings.Compare(a.position.Filename, b.position.Filename); c != 0 {
			return c
		}
		if a.position.Line != b.position.Line {
			return a.position.Line - b.position.Line
		}
		return a.position.Column - b.position.Column
	})
	return out
}

func mergeQuietly(nodes []unused.Node) unused.Result {
	stderr := os.Stderr
	defer func() { os.Stderr = stderr }()
	if null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0); err == nil {
		defer null.Close()
		os.Stderr = null
	}
	graph := unused.SerializedGraph{}
	graph.Merge(nodes)
	return graph.Results()
}
