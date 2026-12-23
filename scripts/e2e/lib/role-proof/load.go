//go:build ignore

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// goBuild is the build one listing reads: the default build, or the platform and tags that bring
// in test files the default build leaves out. An empty field is the default's.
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

// env is what the build sets beside the default's environment. A cross-platform build has no C
// toolchain for its target.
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

// logPrefix names the logs of a go list step in the build: rdeps, which selects the tests, and
// deps, which lists and type-checks them, and rdeps-extended and deps-extended, which do so in a
// build extension finds, which can be a declared build too.
func (b goBuild) logPrefix(step string) string {
	if b == (goBuild{}) {
		return "go-list-" + step + "-"
	}
	return "go-list-" + step + "-" + strings.NewReplacer("=", "-", ",", "-", " ", "-").Replace(strings.ToLower(b.String())) + "-"
}

// listFields are the fields of go list's JSON the inventory reads.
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

// excludesBinary reports whether each error go list gives a test binary of a build on another
// operating system names a package whose every file that build's constraints leave out, and which
// the default operating system's build, with the same architecture and tags, brings files of. No
// such binary can be made on that system, so none of its tests runs there and the listing read
// all it links. A build on the default operating system excludes none: there an excluded package
// fails a binary that does run.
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

// listing is one go list -test -deps -export -compiled of directories of a module in one build,
// those of its selected test binaries and, in a build test files declare, those whose extension
// only a type check finds: every package the test binaries link, the repository's type-checked
// from source and the rest read from the export data go list wrote, with one importer for the
// listing, and the prefix of its logs. An unlisted listing ran no go list, as the build's
// workspace could not be prepared; its finding says why. A broken listing's inventory is
// incomplete, so no test of it counts as read.
type listing struct {
	r        *runner
	mod      module
	build    goBuild
	logs     string
	goarch   string
	pkgs     map[string]*listedPkg
	typed    map[string]*typedPkg
	gc       types.Importer
	unlisted bool
	broken   bool
	problem  string
}

// typedPkg is one repository package of a listing, type-checked from its compiled Go files, with
// the errors of each name the type checker finds undefined in its _test.go files, by name.
type typedPkg struct {
	id        string
	files     []*ast.File
	types     *types.Package
	info      *types.Info
	errs      []string
	undefined map[string][]string
}

// parsedFile is one Go file of the head tree as the inventory parsed it, shared by every listing
// that compiles it.
type parsedFile struct {
	file *ast.File
	err  error
}

// list runs go list over the import paths in the module in the build, with its logs named for the
// step as logPrefix names them, and reads its JSON stream.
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

// readListed hands each package of go list's JSON stream to each, in order, and answers why the
// rest is no JSON stream.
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

// prepared is the workspace forced-order-prepare.sh prepares for a module's odatrace build, in
// which the hooked nats-server those files build against replaces the module's own: what a go
// command there needs beside its environment and before its -tags, or why it is not ready.
type prepared struct {
	env, flags []string
	problem    string
}

// prepareScript is the script that prepares a module's odatrace workspace, in the tree.
const prepareScript = "packages/envoy/scripts/forced-order-prepare.sh"

// forcedOrder runs the runner's tree's forced-order-prepare.sh once for a module, with the GOWORK
// the module's default listing has, into a new directory beside the tree that the run removes,
// and reads the go.env and go.flags it writes there.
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

// incomplete adds the finding that this listing's inventory is incomplete to the boundary and
// clock rows and, in a runner that keeps them, records the listing's module and build as failed.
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

// incompleteAt adds the finding that the test inventory of a module and build is incomplete to
// the boundary and clock rows, with the head tree and the run's scratch directory beside it named
// alike in every run, and answers the problem as the findings name it.
func (r *runner) incompleteAt(where, problem string) string {
	problem = strings.ReplaceAll(problem, r.headTree, r.treeMark)
	problem = strings.ReplaceAll(problem, filepath.Dir(r.headTree), "<scratch>")
	r.finding("boundary", "%s: the test inventory is incomplete: %s", where, problem)
	r.finding("clock", "%s: the test inventory is incomplete: %s", where, problem)
	return problem
}

// where names the listing's module and build, as its findings and progress lines do.
func (l *listing) where() string { return buildWhere(l.mod, l.build) }

func buildWhere(mod module, build goBuild) string {
	where := mod.dir
	if b := build.String(); b != "" {
		where += " (" + b + ")"
	}
	return where
}

// reportErrors adds a finding for each root go list gave no answer for, each package the roots'
// builds link that the listing could not read, and each error a root's dependencies carry. A root
// whose every file the build's constraints leave out is the extra builds' to read, not an error.
func (l *listing) reportErrors(roots map[string]bool) {
	for _, root := range slices.Sorted(maps.Keys(roots)) {
		if l.pkgs[root] == nil {
			l.incomplete("go list gave no answer for %s (logs/%s)", root, l.r.logName(l.logs, l.mod, "err"))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(l.linked(roots))) {
		pkg := l.pkgs[id]
		if pkg == nil {
			l.incomplete("go list gave no answer for %s (logs/%s)", id, l.r.logName(l.logs, l.mod, "err"))
			continue
		}
		if pkg.Error != nil && !(roots[id] && strings.HasPrefix(pkg.Error.Err, "build constraints exclude all Go files")) {
			l.incomplete("go list: %s: %s", id, pkg.Error.Err)
		}
		if roots[id] {
			for _, dep := range pkg.DepsErrors {
				l.incomplete("go list: a dependency of %s: %s", id, dep.Err)
			}
		}
		if pkg.Incomplete && pkg.Error == nil && len(pkg.DepsErrors) == 0 {
			l.incomplete("go list: %s: its dependency listing is incomplete", id)
		}
	}
}

// linked are the packages the roots' builds link: each root, its test packages and test binary,
// and every package any of them links. A package that only a root extend moved or dropped brought
// in is none of them.
func (l *listing) linked(roots map[string]bool) map[string]bool {
	ids := map[string]bool{}
	for root := range roots {
		for _, id := range []string{root, root + " [" + root + ".test]", root + "_test [" + root + ".test]", root + ".test"} {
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

// repoDir is the head tree's directory of a listed package, when the head tree holds it.
func (l *listing) repoDir(pkg *listedPkg) (string, bool) { return l.r.treeDir(pkg) }

// treeDir is the runner's tree's directory of a listed package, when the tree holds it.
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

// check type-checks one repository package of the listing, and through its imports each
// repository package it imports, once.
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
			if te, ok := err.(types.Error); ok {
				name, undefined := strings.CutPrefix(te.Msg, "undefined: ")
				if undefined && token.IsIdentifier(name) && strings.HasSuffix(te.Fset.Position(te.Pos).Filename, "_test.go") {
					if t.undefined == nil {
						t.undefined = map[string][]string{}
					}
					t.undefined[name] = append(t.undefined[name], err.Error())
				}
			}
		},
	}
	t.info = &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Implicits:  map[ast.Node]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
		Instances:  map[*ast.Ident]types.Instance{},
	}
	pkgPath, _, _ := strings.Cut(lp.ImportPath, " ")
	t.types, _ = conf.Check(pkgPath, l.r.fset, t.files, t.info)
	return t
}

// reportTypeErrors adds a finding for each repository package of the listing that the roots'
// builds link and that did not type-check.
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

// Discovery may discard an unselected root only after reading its test packages without errors;
// otherwise discarding it would discard the only evidence that its inventory is incomplete.
func (l *listing) testsReadCleanly(importPath string) bool {
	pkg := l.pkgs[importPath]
	if pkg == nil || pkg.Incomplete || pkg.Error != nil || len(pkg.DepsErrors) > 0 {
		return false
	}
	found := false
	for _, id := range []string{importPath + " [" + importPath + ".test]", importPath + "_test [" + importPath + ".test]"} {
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

// extension is the build that reads a root's test files where the build that brings them in
// leaves out test files of their own package that they need: that build, with the tags of the
// build that brings in each _test.go file of the root's directory, of the same package clause,
// that it leaves out and that declares at package level a name the type checker finds undefined
// in the root's test packages. It answers which names the test files use and which files declare
// them, and the type checker's errors of each name no such file declares, which adds no tag and
// leaves the root's inventory incomplete whatever the extended build reads. It reports false
// where the root's test packages leave no name undefined and where those files' builds add no
// tag.
func (l *listing) extension(importPath string) (goBuild, string, []string, bool) {
	pkg := l.pkgs[importPath]
	if pkg == nil {
		return goBuild{}, "", nil, false
	}
	undefined := map[string][]string{}
	for _, id := range []string{importPath + " [" + importPath + ".test]", importPath + "_test [" + importPath + ".test]"} {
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
		return goBuild{}, "", nil, false
	}
	tags := map[string]bool{}
	if l.build.tags != "" {
		for _, tag := range strings.Split(l.build.tags, ",") {
			tags[tag] = true
		}
	}
	added := false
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
		fb := fileBuildOf(parsed.file, file)
		if !fb.ok {
			continue
		}
		for _, key := range declares {
			declarers[key] = append(declarers[key], file)
		}
		if fb.build.tags == "" {
			continue
		}
		for _, tag := range strings.Split(fb.build.tags, ",") {
			added = added || !tags[tag]
			tags[tag] = true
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
		return goBuild{}, "", nil, false
	}
	why := fmt.Sprintf("its test files use %s, declared in %s", strings.Join(slices.Compact(slices.Sorted(slices.Values(names))), ", "), strings.Join(slices.Compact(slices.Sorted(slices.Values(files))), ", "))
	if len(undeclared) > 0 {
		why += fmt.Sprintf(", and %s, which no test file of its package declares", strings.Join(slices.Compact(slices.Sorted(slices.Values(undeclared))), ", "))
	}
	return goBuild{goos: l.build.goos, goarch: l.build.goarch, tags: strings.Join(slices.Sorted(maps.Keys(tags)), ",")}, why, unresolved, true
}

// drop takes a root's test binary out of the listing: the binary and each package go list
// compiled for it, with their type checks.
func (l *listing) drop(importPath string) {
	binary := importPath + ".test"
	for id := range l.pkgs {
		if id == binary || strings.HasSuffix(id, " ["+binary+"]") {
			delete(l.pkgs, id)
			delete(l.typed, id)
		}
	}
}

// parse reads one Go file once, named by its path in the head tree where the head tree holds it.
func (r *runner) parse(file string) parsedFile {
	if parsed, ok := r.parsed[file]; ok {
		return parsed
	}
	name := file
	if rel, err := filepath.Rel(r.headTree, file); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		name = filepath.ToSlash(rel)
	}
	var parsed parsedFile
	src, err := os.ReadFile(file)
	if err != nil {
		parsed.err = fmt.Errorf("cannot read %s: %w", name, err)
	} else {
		parsed.file, parsed.err = parser.ParseFile(r.fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
	}
	r.parsed[file] = parsed
	return parsed
}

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

// The operating systems and architectures go/build reads from a file name and a build constraint
// (go/build's syslist.go), and the order another one is tried in, the ports most builds support
// first, so a constraint such as !linux lands on a pair go list can build.
var (
	knownOS   = strings.Fields("aix android darwin dragonfly freebsd hurd illumos ios js linux nacl netbsd openbsd plan9 solaris wasip1 windows zos")
	unixOS    = strings.Fields("aix android darwin dragonfly freebsd hurd illumos ios linux netbsd openbsd solaris")
	knownArch = strings.Fields("386 amd64 amd64p32 arm armbe arm64 arm64be loong64 mips mipsle mips64 mips64le mips64p32 mips64p32le ppc ppc64 ppc64le riscv riscv64 s390 s390x sparc sparc64 wasm")
	otherOS   = strings.Fields("darwin windows linux freebsd openbsd netbsd dragonfly illumos solaris android ios aix plan9 js wasip1 hurd zos nacl")
	otherArch = strings.Fields("amd64 arm64 386 arm riscv64 ppc64le ppc64 s390x loong64 mips64le mips64 mipsle mips wasm amd64p32 armbe arm64be mips64p32 mips64p32le ppc riscv s390 sparc sparc64")
)

// fileNameTags are the operating system and architecture a file's name restricts it to, as
// go/build reads them: name_GOOS, name_GOARCH or name_GOOS_GOARCH, before _test.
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

// buildFor finds the build that brings in a test file the default build leaves out: the default
// platform where any set of tags satisfies the file's constraint, the fewest tags first, and
// another operating system, then another architecture, only where none does. It reports false
// when no build satisfies it; the tag ignore is never set.
func buildFor(expr constraint.Expr, nameTags []string) (goBuild, bool) {
	var custom []string
	var collect func(constraint.Expr)
	collect = func(e constraint.Expr) {
		switch e := e.(type) {
		case *constraint.TagExpr:
			if !platformTag(e.Tag) && e.Tag != "ignore" && !slices.Contains(custom, e.Tag) {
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
		return goBuild{}, false
	}
	goos, goarch := defaultGOOS(), defaultGOARCH()
	type platform struct{ goos, goarch string }
	platforms := []platform{{goos, goarch}}
	for _, system := range otherOS {
		platforms = append(platforms, platform{system, goarch})
	}
	for _, arch := range otherArch {
		platforms = append(platforms, platform{goos, arch})
		for _, system := range otherOS {
			platforms = append(platforms, platform{system, arch})
		}
	}
	for _, p := range platforms {
		for size := 0; size <= len(custom); size++ {
			for _, tags := range subsets(custom, size) {
				ok := func(tag string) bool {
					switch {
					case slices.Contains(tags, tag), tag == p.goos, tag == p.goarch, tag == "gc":
						return true
					case tag == "unix":
						return slices.Contains(unixOS, p.goos)
					case tag == "linux":
						return p.goos == "android"
					case tag == "darwin":
						return p.goos == "ios"
					case tag == "solaris":
						return p.goos == "illumos"
					}
					return releaseTag(tag)
				}
				if !slices.ContainsFunc(nameTags, func(tag string) bool { return !ok(tag) }) && (expr == nil || expr.Eval(ok)) {
					b := goBuild{tags: strings.Join(tags, ",")}
					if p.goos != goos {
						b.goos = p.goos
					}
					if p.goarch != goarch {
						b.goarch = p.goarch
					}
					return b, true
				}
			}
		}
	}
	return goBuild{}, false
}

// platformTag reports whether a tag is set by the platform, the compiler or the release rather
// than by -tags.
func platformTag(tag string) bool {
	if slices.Contains(knownOS, tag) || slices.Contains(knownArch, tag) {
		return true
	}
	switch tag {
	case "unix", "cgo", "gc", "gccgo":
		return true
	}
	return strings.HasPrefix(tag, "go1.")
}

// releaseTag reports whether a go1.N tag holds for the toolchain that built this program, which
// architecture.sh takes from the head.
func releaseTag(tag string) bool {
	minor, ok := strings.CutPrefix(tag, "go1.")
	if !ok {
		return false
	}
	want, err := strconv.Atoi(minor)
	if err != nil {
		return false
	}
	version, ok := strings.CutPrefix(runtime.Version(), "go1.")
	if !ok {
		return true
	}
	have, err := strconv.Atoi(strings.FieldsFunc(version, func(c rune) bool { return c < '0' || c > '9' })[0])
	return err != nil || want <= have
}

// subsets lists the subsets of size n of sorted items, in order.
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

// fileBuild is the build that brings in a _test.go file: its //go:build line, whether it is
// ignore alone, which no build reads, and otherwise the build, where one does.
type fileBuild struct {
	line   string
	ignore bool
	build  goBuild
	ok     bool
}

// readFileBuild reads the build that brings in a _test.go file from its constraint and its name,
// rel naming it in a parser's errors.
func readFileBuild(file, rel string) (fileBuild, error) {
	src, err := os.ReadFile(file)
	var header *ast.File
	if err == nil {
		header, err = parser.ParseFile(token.NewFileSet(), rel, src, parser.PackageClauseOnly|parser.ParseComments)
	}
	if err != nil {
		return fileBuild{}, err
	}
	return fileBuildOf(header, path.Base(rel)), nil
}

// fileBuildOf is the build that brings in a parsed _test.go file of the name, from its
// constraint and its name.
func fileBuildOf(file *ast.File, name string) fileBuild {
	fb := fileBuild{line: buildConstraint(file)}
	if fb.line == "ignore" {
		fb.ignore = true
		return fb
	}
	var expr constraint.Expr
	if fb.line != "" {
		expr, _ = constraint.Parse("//go:build " + fb.line)
	}
	fb.build, fb.ok = buildFor(expr, fileNameTags(name))
	return fb
}

// leftOut adds a finding for each test file of a root the default build leaves out that no other
// build reads: one that cannot be read, one no build satisfies, and one whose constraint holds in
// the default build. A file whose constraint is ignore alone is read by no build.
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
		fb, err := readFileBuild(filepath.Join(pkg.Dir, name), rel)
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
