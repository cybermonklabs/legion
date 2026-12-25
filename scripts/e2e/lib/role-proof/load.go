//go:build ignore

package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/importer"
	"go/parser"
	"go/scanner"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

type goBuild struct {
	goos, goarch, tags string
}

func (b goBuild) String() string {
	var parts []string
	if b.goos != "" {
		parts = append(parts, "GOOS="+b.goos)
	}
	if b.goarch != "" {
		parts = append(parts, "GOARCH="+b.goarch)
	}
	if b.tags != "" {
		parts = append(parts, "tags="+b.tags)
	}
	return strings.Join(parts, " ")
}

func (b goBuild) env() []string {
	var env []string
	if b.goos != "" {
		env = append(env, "GOOS="+b.goos)
	}
	if b.goarch != "" {
		env = append(env, "GOARCH="+b.goarch)
	}
	if len(env) > 0 {
		env = append(env, "CGO_ENABLED=0")
	}
	return env
}

func (b goBuild) logPrefix(step string) string {
	if b == (goBuild{}) {
		return "go-list-" + step + "-"
	}
	return "go-list-" + step + "-" + strings.NewReplacer("=", "-", ",", "-", " ", "-").Replace(b.String()) + "-"
}

const listFields = "ImportPath,Name,Dir,ForTest,Export,Standard,GoFiles,CgoFiles,CompiledGoFiles,IgnoredGoFiles,Imports,ImportMap,Deps,Module,Error,DepsErrors,Incomplete"

type listedPkg struct {
	ImportPath, Name, Dir, ForTest, Export string
	Standard, Incomplete                   bool
	GoFiles, CgoFiles                      []string
	CompiledGoFiles, IgnoredGoFiles        []string
	Imports, Deps                          []string
	ImportMap                              map[string]string
	Module                                 *struct{ GoVersion string }
	Error                                  *struct{ Err string }
	DepsErrors                             []struct{ Err string }
}

func (b goBuild) excludesBinary(main *listedPkg) bool {
	if b.goos == "" || b.goos == defaultGOOS() || (main.Error == nil && len(main.DepsErrors) == 0) {
		return false
	}
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = b.goos, defaultGOARCH(), false
	if b.goarch != "" {
		ctx.GOARCH = b.goarch
	}
	if b.tags != "" {
		ctx.BuildTags = strings.Split(b.tags, ",")
	}
	excluded := func(text string) bool {
		dir, ok := strings.CutPrefix(text, "build constraints exclude all Go files in ")
		if !ok || !filepath.IsAbs(dir) {
			return false
		}
		target, err := ctx.ImportDir(dir, 0)
		var noGo *build.NoGoError
		if !errors.As(err, &noGo) || target == nil || len(target.IgnoredGoFiles) == 0 {
			return false
		}
		same := ctx
		same.GOOS = defaultGOOS()
		pkg, err := same.ImportDir(dir, 0)
		return err == nil && len(pkg.GoFiles)+len(pkg.CgoFiles) > 0
	}
	if main.Error != nil && !excluded(main.Error.Err) {
		return false
	}
	for _, dep := range main.DepsErrors {
		if !excluded(dep.Err) {
			return false
		}
	}
	return true
}

type listing struct {
	r          *runner
	mod        module
	build      goBuild
	logs       string
	goarch     string
	pkgs       map[string]*listedPkg
	typed      map[string]*typedPkg
	gc         types.Importer
	unlisted   bool
	broken     bool
	problem    string
	undeclared []undeclaredNames
}

type typedPkg struct {
	id        string
	files     []*ast.File
	types     *types.Package
	info      *types.Info
	errs      []string
	located   []typeError
	unparsed  []string
	undefined map[string][]string
}

type typeError struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Message string `json:"message"`
}

type parsedFile struct {
	file *ast.File
	name string
	err  error
}

func (r *runner) list(mod module, build goBuild, step string, importPaths []string) *listing {
	started := time.Now()
	goarch := build.goarch
	if goarch == "" {
		goarch = defaultGOARCH()
	}
	l := &listing{r: r, mod: mod, build: build, logs: build.logPrefix(step), goarch: goarch, pkgs: map[string]*listedPkg{}, typed: map[string]*typedPkg{}}
	activity := r.activity("loading", l.where(), 0)
	defer activity.end()
	env := build.env()
	args := []string{"list", "-e", "-test", "-deps", "-export", "-compiled"}
	if slices.Contains(strings.Split(build.tags, ","), "odatrace") {
		prepared := r.forcedOrder(mod)
		if prepared.problem != "" {
			l.incomplete("%s", prepared.problem)
			l.unlisted = true
			r.progress("listing %s: not run, as its workspace is not ready, in %s", l.where(), r.lap("listing", started))
			return l
		}
		env = append(env, prepared.env...)
		args = append(args, prepared.flags...)
	}
	if build.tags != "" {
		args = append(args, "-tags="+build.tags)
	}
	args = append(append(args, "-json="+listFields), importPaths...)
	stdout, exit := r.runLogged(mod, l.logs, append([]string{r.goWork(mod)}, env...), "go", args)
	if exit != 0 {
		l.incomplete("go list -test -deps -export -compiled, which lists the tests, exited %d (logs/%s)", exit, r.logName(l.logs, mod, "err"))
	}
	if err := readListed(stdout, func(pkg *listedPkg) {
		l.pkgs[pkg.ImportPath] = pkg
		activity.advance(len(l.pkgs))
	}); err != nil {
		l.incomplete("go list wrote output that is no JSON stream (logs/%s): %v", l.r.logName(l.logs, mod, "out"), err)
	}
	if len(l.pkgs) == 0 {
		l.incomplete("go list wrote no package stream (logs/%s)", r.logName(l.logs, mod, "out"))
	}
	l.gc = importer.ForCompiler(r.fset, "gc", func(id string) (io.ReadCloser, error) {
		pkg := l.pkgs[id]
		switch {
		case pkg == nil:
			return nil, fmt.Errorf("go list did not list %s", id)
		case pkg.Export == "":
			return nil, fmt.Errorf("go list wrote no export data for %s", id)
		}
		return os.Open(pkg.Export)
	})
	r.progress("listing %s: %s in %s", l.where(), count(len(l.pkgs), "package", "packages"), r.lap("listing", started))
	return l
}

func readListed(stdout []byte, each func(*listedPkg)) error {
	decoder := json.NewDecoder(bytes.NewReader(stdout))
	for {
		pkg := &listedPkg{}
		if err := decoder.Decode(pkg); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		each(pkg)
	}
}

type prepared struct {
	env, flags []string
	problem    string
}

const prepareScript = "packages/envoy/scripts/forced-order-prepare.sh"

func (r *runner) forcedOrder(mod module) *prepared {
	if p, ok := r.prepared[mod]; ok {
		return p
	}
	p := &prepared{}
	r.prepared[mod] = p
	prefix := "forced-order-prepare-"
	out := filepath.Join(filepath.Dir(r.headTree), r.logName(prefix, mod, "workspace"))
	if err := os.Mkdir(out, 0o755); err != nil {
		p.problem = fmt.Sprintf("the odatrace build needs forced-order-prepare.sh's workspace, and its directory cannot be made: %v", err)
		return p
	}
	if _, exit := r.runLogged(mod, prefix, []string{r.goWork(mod)}, "bash", []string{filepath.Join(r.headTree, filepath.FromSlash(prepareScript)), "-C", filepath.Join(r.headTree, filepath.FromSlash(mod.dir)), "-out", out}); exit != 0 {
		p.problem = fmt.Sprintf("the odatrace build needs forced-order-prepare.sh's workspace, and it exited %d (logs/%s)", exit, r.logName(prefix, mod, "err"))
		return p
	}
	for _, file := range []struct {
		name string
		into *[]string
	}{{"go.env", &p.env}, {"go.flags", &p.flags}} {
		data, err := os.ReadFile(filepath.Join(out, file.name))
		if err != nil {
			p.problem = fmt.Sprintf("forced-order-prepare.sh wrote no readable %s: %v", file.name, err)
			return p
		}
		for _, line := range strings.Split(string(data), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				*file.into = append(*file.into, line)
			}
		}
	}
	return p
}

func (l *listing) incomplete(format string, args ...any) {
	l.broken = true
	problem := l.r.incompleteAt(l.where(), fmt.Sprintf(format, args...))
	if l.problem == "" {
		l.problem = problem
	}
	if l.r.failed != nil && l.r.failed[l.where()] == "" {
		l.r.failed[l.where()] = problem
	}
}

func (r *runner) incompleteAt(where, problem string) string {
	problem = strings.ReplaceAll(problem, r.headTree, r.treeMark)
	problem = strings.ReplaceAll(problem, filepath.Dir(r.headTree), "<scratch>")
	r.finding("boundary", "%s: the test inventory is incomplete: %s", where, problem)
	r.finding("clock", "%s: the test inventory is incomplete: %s", where, problem)
	return problem
}

func (l *listing) where() string { return buildWhere(l.mod, l.build) }

func buildWhere(mod module, build goBuild) string {
	where := mod.dir
	if b := build.String(); b != "" {
		where += " (" + b + ")"
	}
	return where
}

type listProblem struct {
	text     string
	compiled string
}

func (l *listing) report(problems []listProblem) {
	for _, p := range problems {
		l.incomplete("%s", p.text)
	}
}

func (l *listing) reportUndeclared() {
	for _, names := range l.undeclared {
		names.from.incomplete("%s: its test files use names no test file of its package declares: %s", names.dir, strings.Join(names.errs, "; "))
	}
}

func (l *listing) listProblems(roots map[string]bool) []listProblem {
	var problems []listProblem
	add := func(text, err string) {
		p := listProblem{text: text}
		if header, _, ok := strings.Cut(err, "\n"); ok {
			if id, ok := strings.CutPrefix(header, "# "); ok {
				p.compiled = id
			}
		}
		problems = append(problems, p)
	}
	for _, root := range slices.Sorted(maps.Keys(roots)) {
		if l.pkgs[root] == nil {
			add(fmt.Sprintf("go list gave no answer for %s (logs/%s)", root, l.r.logName(l.logs, l.mod, "err")), "")
		}
	}
	for _, id := range slices.Sorted(maps.Keys(l.linked(roots))) {
		pkg := l.pkgs[id]
		if pkg == nil {
			add(fmt.Sprintf("go list gave no answer for %s (logs/%s)", id, l.r.logName(l.logs, l.mod, "err")), "")
			continue
		}
		if pkg.Error != nil && !(roots[id] && strings.HasPrefix(pkg.Error.Err, "build constraints exclude all Go files")) {
			add(fmt.Sprintf("go list: %s: %s", id, pkg.Error.Err), pkg.Error.Err)
		}
		if roots[id] {
			for _, dep := range pkg.DepsErrors {
				add(fmt.Sprintf("go list: a dependency of %s: %s", id, dep.Err), dep.Err)
			}
		}
		if pkg.Incomplete && pkg.Error == nil && len(pkg.DepsErrors) == 0 {
			add(fmt.Sprintf("go list: %s: its dependency listing is incomplete", id), "")
		}
	}
	return problems
}

func (l *listing) otherProblem(problems []listProblem) (string, bool) {
	for _, p := range problems {
		if t := l.typed[p.compiled]; p.compiled == "" || t == nil || len(t.errs) == 0 {
			return p.text, true
		}
	}
	return "", false
}

func testVariants(importPath string) []string {
	return []string{importPath + " [" + importPath + ".test]", importPath + "_test [" + importPath + ".test]"}
}

func (l *listing) linked(roots map[string]bool) map[string]bool {
	ids := map[string]bool{}
	for root := range roots {
		for _, id := range append([]string{root, root + ".test"}, testVariants(root)...) {
			if pkg := l.pkgs[id]; pkg != nil {
				ids[id] = true
				for _, dep := range pkg.Deps {
					ids[dep] = true
				}
			}
		}
	}
	return ids
}

func (l *listing) repoDir(pkg *listedPkg) (string, bool) { return l.r.treeDir(pkg) }

func (r *runner) treeDir(pkg *listedPkg) (string, bool) {
	if pkg == nil || pkg.Standard || pkg.Dir == "" {
		return "", false
	}
	rel, err := filepath.Rel(r.headTree, pkg.Dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

func checkOpaque(fset *token.FileSet, files []*ast.File, packageName func(importPath string) string) *types.Info {
	var selected []string
	for _, file := range files {
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if _, ok := sel.X.(*ast.Ident); ok {
					selected = append(selected, sel.Sel.Name)
				}
			}
			return true
		})
	}
	slices.Sort(selected)
	selected = slices.Compact(selected)
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	conf := types.Config{
		Importer: importerFunc(func(importPath string) (*types.Package, error) {
			pkg := types.NewPackage(importPath, packageName(importPath))
			for _, name := range selected {
				obj := types.NewTypeName(token.NoPos, pkg, name, nil)
				types.NewNamed(obj, types.NewStruct(nil, nil), nil)
				pkg.Scope().Insert(obj)
			}
			pkg.MarkComplete()
			return pkg, nil
		}),
		Error: func(error) {},
	}
	_, _ = conf.Check(files[0].Name.Name, fset, files, info)
	return info
}

func packageFiles(fset *token.FileSet, tree, file, name string, mode parser.Mode) []*ast.File {
	dir := path.Dir(file)
	entries, err := os.ReadDir(filepath.Join(tree, filepath.FromSlash(dir)))
	if err != nil {
		return nil
	}
	test := strings.HasSuffix(file, "_test.go")
	var files []*ast.File
	for _, entry := range entries {
		sibling := path.Join(dir, entry.Name())
		if sibling == file || !entry.Type().IsRegular() || path.Ext(sibling) != ".go" || !test && strings.HasSuffix(sibling, "_test.go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(tree, filepath.FromSlash(sibling)))
		if err != nil {
			continue
		}
		parsed, err := parser.ParseFile(fset, sibling, src, mode|parser.ParseComments)
		if err == nil && parsed.Name.Name == name && buildConstraint(parsed) != "ignore" {
			files = append(files, parsed)
		}
	}
	return files
}

func (l *listing) check(id string) *typedPkg {
	if t, ok := l.typed[id]; ok {
		return t
	}
	lp := l.pkgs[id]
	t := &typedPkg{id: id}
	l.typed[id] = t
	for _, name := range lp.CompiledGoFiles {
		file := name
		if !filepath.IsAbs(file) {
			file = filepath.Join(lp.Dir, file)
		}
		parsed := l.r.parse(file)
		if parsed.err != nil {
			t.errs = append(t.errs, parsed.err.Error())
			t.unparsed = append(t.unparsed, parsed.name)
			var list scanner.ErrorList
			if !errors.As(parsed.err, &list) {
				t.located = append(t.located, typeError{File: parsed.name, Message: parsed.err.Error()})
			}
			for _, e := range list {
				t.located = append(t.located, typeError{File: e.Pos.Filename, Line: e.Pos.Line, Message: e.Msg})
			}
			continue
		}
		t.files = append(t.files, parsed.file)
	}
	goVersion := ""
	if lp.Module != nil && lp.Module.GoVersion != "" {
		goVersion = "go" + lp.Module.GoVersion
	}
	conf := types.Config{
		GoVersion: goVersion,
		Sizes:     types.SizesFor("gc", l.goarch),
		Importer: importerFunc(func(importPath string) (*types.Package, error) {
			dep := importPath
			if mapped, ok := lp.ImportMap[importPath]; ok {
				dep = mapped
			}
			if _, inRepository := l.repoDir(l.pkgs[dep]); inRepository {
				if checked := l.check(dep); checked.types != nil {
					return checked.types, nil
				}
				return nil, fmt.Errorf("%s did not type-check", dep)
			}
			return l.gc.Import(dep)
		}),
		Error: func(err error) {
			t.errs = append(t.errs, err.Error())
			te := err.(types.Error)
			at := te.Fset.PositionFor(te.Pos, false)
			t.located = append(t.located, typeError{File: at.Filename, Line: at.Line, Message: te.Msg})
			name, undefined := strings.CutPrefix(te.Msg, "undefined: ")
			if undefined && token.IsIdentifier(name) && strings.HasSuffix(at.Filename, "_test.go") {
				if t.undefined == nil {
					t.undefined = map[string][]string{}
				}
				t.undefined[name] = append(t.undefined[name], err.Error())
			}
		},
	}
	t.info = &types.Info{
		Types:        map[ast.Expr]types.TypeAndValue{},
		Defs:         map[*ast.Ident]types.Object{},
		Uses:         map[*ast.Ident]types.Object{},
		Implicits:    map[ast.Node]types.Object{},
		Selections:   map[*ast.SelectorExpr]*types.Selection{},
		Instances:    map[*ast.Ident]types.Instance{},
		FileVersions: map[*ast.File]string{},
	}
	pkgPath, _, _ := strings.Cut(lp.ImportPath, " ")
	t.types, _ = conf.Check(pkgPath, l.r.fset, t.files, t.info)
	return t
}

func (l *listing) reportTypeErrors(roots map[string]bool) {
	linked := l.linked(roots)
	for _, id := range slices.Sorted(maps.Keys(l.typed)) {
		t := l.typed[id]
		if len(t.errs) == 0 || !linked[id] {
			continue
		}
		shown := t.errs
		more := ""
		if len(shown) > 3 {
			more = fmt.Sprintf(" (and %d more)", len(shown)-3)
			shown = shown[:3]
		}
		l.incomplete("%s does not type-check: %s%s", id, strings.Join(shown, "; "), more)
	}
}

func (l *listing) typeErrors(roots map[string]bool) []typeError {
	linked := l.linked(roots)
	var errs []typeError
	for id, t := range l.typed {
		if linked[id] {
			errs = append(errs, t.located...)
		}
	}
	slices.SortFunc(errs, func(a, b typeError) int {
		return cmp.Or(strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), strings.Compare(a.Message, b.Message))
	})
	return errs
}

func (l *listing) testsReadCleanly(importPath string) bool {
	pkg := l.pkgs[importPath]
	if pkg == nil || pkg.Incomplete || pkg.Error != nil || len(pkg.DepsErrors) > 0 {
		return false
	}
	found := false
	for _, id := range testVariants(importPath) {
		test := l.pkgs[id]
		if test == nil {
			continue
		}
		found = true
		if test.Incomplete || test.Error != nil || len(test.DepsErrors) > 0 || len(l.check(id).errs) > 0 {
			return false
		}
	}
	return found
}

func (l *listing) extension(importPath string) (goBuild, string, []string, []string, bool) {
	pkg := l.pkgs[importPath]
	if pkg == nil {
		return goBuild{}, "", nil, nil, false
	}
	undefined := map[string][]string{}
	for _, id := range testVariants(importPath) {
		if l.pkgs[id] == nil {
			continue
		}
		if t := l.check(id); t.types != nil {
			for name, errs := range t.undefined {
				key := t.types.Name() + "." + name
				undefined[key] = append(undefined[key], errs...)
			}
		}
	}
	if len(undefined) == 0 {
		return goBuild{}, "", nil, nil, false
	}
	tags := map[string]bool{}
	if l.build.tags != "" {
		for _, tag := range strings.Split(l.build.tags, ",") {
			tags[tag] = true
		}
	}
	own := maps.Clone(tags)
	added := false
	var bringers []string
	declarers := map[string][]string{}
	for _, file := range pkg.IgnoredGoFiles {
		if !strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed := l.r.parse(filepath.Join(pkg.Dir, file))
		if parsed.err != nil {
			continue
		}
		var declares []string
		declare := func(name string) {
			if key := parsed.file.Name.Name + "." + name; len(undefined[key]) > 0 {
				declares = append(declares, key)
			}
		}
		for _, decl := range parsed.file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					declare(d.Name.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.ValueSpec:
						for _, ident := range s.Names {
							declare(ident.Name)
						}
					case *ast.TypeSpec:
						declare(s.Name.Name)
					}
				}
			}
		}
		if len(declares) == 0 {
			continue
		}
		fb, err := l.r.readFileBuild(l.mod, filepath.Join(pkg.Dir, file), file)
		if err != nil || !fb.ok {
			continue
		}
		for _, key := range declares {
			declarers[key] = append(declarers[key], file)
		}
		if fb.build.tags == "" {
			continue
		}
		brings := false
		for _, tag := range strings.Split(fb.build.tags, ",") {
			added = added || !tags[tag]
			brings = brings || !own[tag]
			tags[tag] = true
		}
		if brings {
			bringers = append(bringers, file)
		}
	}
	var names, files, undeclared, unresolved []string
	for _, key := range slices.Sorted(maps.Keys(undefined)) {
		_, name, _ := strings.Cut(key, ".")
		if len(declarers[key]) == 0 {
			undeclared = append(undeclared, name)
			unresolved = append(unresolved, undefined[key]...)
			continue
		}
		names = append(names, name)
		files = append(files, declarers[key]...)
	}
	if !added {
		return goBuild{}, "", nil, nil, false
	}
	why := fmt.Sprintf("its test files use %s, declared in %s", strings.Join(slices.Compact(slices.Sorted(slices.Values(names))), ", "), strings.Join(slices.Compact(slices.Sorted(slices.Values(files))), ", "))
	if len(undeclared) > 0 {
		why += fmt.Sprintf(", and %s, which no test file of its package declares", strings.Join(slices.Compact(slices.Sorted(slices.Values(undeclared))), ", "))
	}
	return goBuild{goos: l.build.goos, goarch: l.build.goarch, tags: strings.Join(slices.Sorted(maps.Keys(tags)), ",")}, why, unresolved, bringers, true
}

func (l *listing) drop(importPath string) {
	binary := importPath + ".test"
	for id := range l.pkgs {
		if id == binary || strings.HasSuffix(id, " ["+binary+"]") {
			delete(l.pkgs, id)
			delete(l.typed, id)
		}
	}
}

func (r *runner) parse(file string) parsedFile {
	if parsed, ok := r.parsed[file]; ok {
		return parsed
	}
	name := file
	if rel, err := filepath.Rel(r.headTree, file); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		name = filepath.ToSlash(rel)
	}
	parsed := parsedFile{name: name}
	src, err := os.ReadFile(file)
	if err != nil {
		parsed.err = fmt.Errorf("cannot read %s: %w", name, err)
	} else {
		parsed.file, parsed.err = parser.ParseFile(r.fset, name, src, parser.ParseComments|parser.SkipObjectResolution|parser.AllErrors)
	}
	r.parsed[file] = parsed
	return parsed
}

func (r *runner) dropParsed() { r.parsed = map[string]parsedFile{} }

func defaultGOOS() string {
	if goos := os.Getenv("GOOS"); goos != "" {
		return goos
	}
	return runtime.GOOS
}

func defaultGOARCH() string {
	if goarch := os.Getenv("GOARCH"); goarch != "" {
		return goarch
	}
	return runtime.GOARCH
}

var (
	knownOS   = strings.Fields("aix android darwin dragonfly freebsd hurd illumos ios js linux nacl netbsd openbsd plan9 solaris wasip1 windows zos")
	knownArch = strings.Fields("386 amd64 amd64p32 arm armbe arm64 arm64be loong64 mips mipsle mips64 mips64le mips64p32 mips64p32le ppc ppc64 ppc64le riscv riscv64 s390 s390x sparc sparc64 wasm")
	otherOS   = strings.Fields("darwin windows linux freebsd openbsd netbsd dragonfly illumos solaris android ios aix plan9 js wasip1 hurd zos nacl")
	otherArch = strings.Fields("amd64 arm64 386 arm riscv64 ppc64le ppc64 s390x loong64 mips64le mips64 mipsle mips wasm amd64p32 armbe arm64be mips64p32 mips64p32le ppc riscv s390 sparc sparc64")
)

func fileNameTags(name string) []string {
	name, _, _ = strings.Cut(name, ".")
	i := strings.Index(name, "_")
	if i < 0 {
		return nil
	}
	l := strings.Split(name[i:], "_")
	if n := len(l); n > 0 && l[n-1] == "test" {
		l = l[:n-1]
	}
	n := len(l)
	if n >= 2 && slices.Contains(knownOS, l[n-2]) && slices.Contains(knownArch, l[n-1]) {
		return []string{l[n-2], l[n-1]}
	}
	if n >= 1 && (slices.Contains(knownOS, l[n-1]) || slices.Contains(knownArch, l[n-1])) {
		return []string{l[n-1]}
	}
	return nil
}

func buildFor(c build.Context, expr constraint.Expr, name string, src []byte) (goBuild, bool, error) {
	var custom []string
	var collect func(constraint.Expr)
	collect = func(e constraint.Expr) {
		switch e := e.(type) {
		case *constraint.TagExpr:
			if !contextTag(c, e.Tag) && e.Tag != "ignore" && !slices.Contains(custom, e.Tag) {
				custom = append(custom, e.Tag)
			}
		case *constraint.NotExpr:
			collect(e.X)
		case *constraint.AndExpr:
			collect(e.X)
			collect(e.Y)
		case *constraint.OrExpr:
			collect(e.X)
			collect(e.Y)
		}
	}
	if expr != nil {
		collect(expr)
	}
	slices.Sort(custom)
	if len(custom) > 10 {
		return goBuild{}, false, nil
	}
	type platform struct{ goos, goarch string }
	own := platform{c.GOOS, c.GOARCH}
	platforms := []platform{own}
	for _, system := range otherOS {
		platforms = append(platforms, platform{system, c.GOARCH})
	}
	for _, arch := range otherArch {
		platforms = append(platforms, platform{c.GOOS, arch})
		for _, system := range otherOS {
			platforms = append(platforms, platform{system, arch})
		}
	}
	for i, p := range platforms {
		if i > 0 && p == own {
			continue
		}
		at := c
		at.GOOS, at.GOARCH = p.goos, p.goarch
		at.CgoEnabled = c.CgoEnabled && p == own
		if p.goarch != c.GOARCH {
			at.ToolTags = slices.DeleteFunc(slices.Clone(c.ToolTags), func(tag string) bool { return strings.HasPrefix(tag, c.GOARCH+".") })
		}
		at.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(src)), nil }
		for size := 0; size <= len(custom); size++ {
			for _, tags := range subsets(custom, size) {
				at.BuildTags = append(slices.Clip(c.BuildTags), tags...)
				match, err := at.MatchFile(".", name)
				if err != nil {
					return goBuild{}, false, err
				}
				if !match {
					continue
				}
				b := goBuild{tags: strings.Join(tags, ",")}
				if p.goos != c.GOOS {
					b.goos = p.goos
				}
				if p.goarch != c.GOARCH {
					b.goarch = p.goarch
				}
				return b, true, nil
			}
		}
	}
	return goBuild{}, false, nil
}

func contextTag(c build.Context, tag string) bool {
	if slices.Contains(knownOS, tag) || slices.Contains(knownArch, tag) || slices.Contains(c.ToolTags, tag) || slices.Contains(c.ReleaseTags, tag) {
		return true
	}
	switch tag {
	case "unix", "cgo", "gc", "gccgo":
		return true
	}
	return strings.HasPrefix(tag, "go1.")
}

func subsets(items []string, n int) [][]string {
	if n == 0 {
		return [][]string{nil}
	}
	var out [][]string
	for i := range items {
		for _, rest := range subsets(items[i+1:], n-1) {
			out = append(out, append([]string{items[i]}, rest...))
		}
	}
	return out
}

type fileBuild struct {
	line   string
	ignore bool
	build  goBuild
	ok     bool
}

func (r *runner) readFileBuild(mod module, file, rel string) (fileBuild, error) {
	src, err := os.ReadFile(file)
	var header *ast.File
	if err == nil {
		header, err = parser.ParseFile(token.NewFileSet(), rel, src, parser.PackageClauseOnly|parser.ParseComments)
	}
	if err != nil {
		return fileBuild{}, err
	}
	fb := fileBuild{line: buildConstraint(header)}
	if fb.line == "ignore" {
		fb.ignore = true
		return fb, nil
	}
	c := r.defaultContext(mod)
	if c.problem != "" {
		return fileBuild{}, errors.New(c.problem)
	}
	var expr constraint.Expr
	if fb.line != "" {
		expr, _ = constraint.Parse("//go:build " + fb.line)
	}
	fb.build, fb.ok, err = buildFor(c.ctx, expr, path.Base(rel), src)
	return fb, err
}

var goEnvNames = strings.Fields("GO111MODULE GOFLAGS GOOS GOARCH CGO_ENABLED GOEXPERIMENT GOFIPS140 GOAMD64 GO386 GOARM GOARM64 GOMIPS GOMIPS64 GOPPC64 GORISCV64 GOWASM GOTOOLCHAIN GOVERSION")

func (r *runner) pinGoEnv() error {
	prefix, root := "go-env-", module{dir: "."}
	stdout, exit := r.runLogged(root, prefix, []string{"GOWORK=off"}, "go", append([]string{"env", "-json"}, goEnvNames...))
	if exit != 0 {
		return fmt.Errorf("go env, which reads the go environment the run pins, exited %d (logs/%s)", exit, r.logName(prefix, root, "err"))
	}
	values := map[string]string{}
	if err := json.Unmarshal(stdout, &values); err != nil {
		return fmt.Errorf("go env wrote no JSON object of the go environment (logs/%s): %w", r.logName(prefix, root, "out"), err)
	}
	r.goEnv = nil
	for _, name := range goEnvNames {
		if name != "GOVERSION" {
			if err := os.Setenv(name, values[name]); err != nil {
				return fmt.Errorf("the go environment's %s cannot be pinned: %w", name, err)
			}
		}
		r.goEnv = append(r.goEnv, name+"="+values[name])
	}
	r.progress("go environment: %s", strings.Join(r.goEnv, " "))
	return nil
}

type goContext struct {
	ctx     build.Context
	problem string
}

const contextFields = `{{context.GOOS}}|{{context.GOARCH}}|{{context.CgoEnabled}}|{{context.Compiler}}|{{join context.BuildTags ","}}|{{join context.ToolTags ","}}|{{join context.ReleaseTags ","}}`

func (r *runner) defaultContext(mod module) *goContext {
	if c, ok := r.contexts[mod]; ok {
		return c
	}
	c := &goContext{}
	r.contexts[mod] = c
	prefix := goBuild{}.logPrefix("context")
	stdout, exit := r.runLogged(mod, prefix, []string{r.goWork(mod)}, "go", []string{"list", "-e", "-f", contextFields, "unsafe"})
	fields := strings.Split(strings.TrimSpace(string(stdout)), "|")
	switch {
	case exit != 0:
		c.problem = fmt.Sprintf("go list, which reads the default build's context, exited %d (logs/%s)", exit, r.logName(prefix, mod, "err"))
	case len(fields) != 7:
		c.problem = fmt.Sprintf("go list wrote no default build's context (logs/%s)", r.logName(prefix, mod, "out"))
	}
	if c.problem != "" {
		r.incompleteAt(buildWhere(mod, goBuild{}), c.problem)
		return c
	}
	tags := func(field string) []string {
		if field == "" {
			return nil
		}
		return strings.Split(field, ",")
	}
	c.ctx = build.Default
	c.ctx.GOOS, c.ctx.GOARCH, c.ctx.CgoEnabled, c.ctx.Compiler = fields[0], fields[1], fields[2] == "true", fields[3]
	c.ctx.BuildTags, c.ctx.ToolTags, c.ctx.ReleaseTags = tags(fields[4]), tags(fields[5]), tags(fields[6])
	return c
}

func (r *runner) defaultExcludes(mod module, file string) (bool, string) {
	if !filepath.IsLocal(filepath.FromSlash(file)) {
		return false, ""
	}
	c := r.defaultContext(mod)
	if c.problem != "" {
		return false, c.problem
	}
	match, err := c.ctx.MatchFile(filepath.Join(r.headTree, filepath.FromSlash(path.Dir(file))), path.Base(file))
	return err == nil && !match, ""
}

func (l *listing) leftOut(dir, importPath string) {
	pkg := l.pkgs[importPath]
	if pkg == nil {
		return
	}
	for _, name := range pkg.IgnoredGoFiles {
		if !strings.HasSuffix(name, "_test.go") {
			continue
		}
		rel := path.Join(dir, name)
		fb, err := l.r.readFileBuild(l.mod, filepath.Join(pkg.Dir, name), rel)
		switch {
		case err != nil:
			l.incomplete("%s: the default build leaves it out, and it cannot be read: %v", rel, err)
		case fb.ignore:
		case !fb.ok:
			l.incomplete("%s: no build on this toolchain satisfies its build constraint (%s), so its tests cannot be type-checked", rel, describeConstraint(fb.line, name))
		case fb.build == (goBuild{}):
			l.incomplete("%s: the default build leaves it out, though its build constraint (%s) holds there", rel, describeConstraint(fb.line, name))
		}
	}
}

func describeConstraint(line, name string) string {
	parts := []string{}
	if line != "" {
		parts = append(parts, "//go:build "+line)
	}
	if tags := fileNameTags(name); len(tags) > 0 {
		parts = append(parts, "file name _"+strings.Join(tags, "_"))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}
