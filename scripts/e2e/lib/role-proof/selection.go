//go:build ignore

package main

import (
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// extendedRoots are the directories extend moves to one extended build, by their import paths,
// the test files whose tests its listing inventories, and, for each directory, the names its test
// files use that no test file of its package declares, in each listing it moved from.
type extendedRoots struct {
	roots      map[string]string
	only       map[string]bool
	undeclared map[string][]undeclaredNames
}

// undeclaredNames are the type checker's errors, in one listing, of the names a directory's test
// files use that no test file of its package declares.
type undeclaredNames struct {
	from *listing
	errs []string
}

// extensible reports whether a directory with test files a declared build brings in holds a test
// file of another declared build that sets a tag the build does not, which an extension of the
// build can add.
func extensible(builds map[goBuild]map[string][]string, build goBuild, dir string) bool {
	set := strings.Split(build.tags, ",")
	for other, dirs := range builds {
		if other.tags == "" || len(dirs[dir]) == 0 {
			continue
		}
		for _, tag := range strings.Split(other.tags, ",") {
			if !slices.Contains(set, tag) {
				return true
			}
		}
	}
	return false
}

// Local replacements can give repository directories import prefixes that no module declares.
func (r *runner) linkable() map[string]bool {
	pkgImports, testImports := map[string]map[string]bool{}, map[string]map[string]bool{}
	reaches, out := maps.Clone(r.changedPkgs), maps.Clone(r.changedTests)
	modules, resolved := r.linkableModules()
	for _, file := range r.tree.sources {
		dir := path.Dir(file)
		mod, ok := r.moduleOf(dir)
		if path.Ext(file) != ".go" || !ok || goToolSkips(mod, file) {
			continue
		}
		if !resolved {
			out[dir] = true
			continue
		}
		test := strings.HasSuffix(file, "_test.go")
		parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(r.headTree, filepath.FromSlash(file)), nil, parser.ImportsOnly)
		switch {
		case err != nil && test:
			out[dir] = true
			continue
		case err != nil:
			reaches[dir] = true
			continue
		}
		imports := pkgImports
		if test {
			imports = testImports
		}
		if imports[dir] == nil {
			imports[dir] = map[string]bool{}
		}
		for _, spec := range parsed.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			for _, m := range modules {
				if rest, ok := strings.CutPrefix(importPath, m.path); ok && m.path != "" && (rest == "" || rest[0] == '/') {
					imports[dir][path.Join(m.dir, rest)] = true
				}
			}
		}
	}
	importers := map[string][]string{}
	for dir, targets := range pkgImports {
		for target := range targets {
			importers[target] = append(importers[target], dir)
		}
	}
	queue := slices.Collect(maps.Keys(reaches))
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		for _, importer := range importers[dir] {
			if !reaches[importer] {
				reaches[importer] = true
				queue = append(queue, importer)
			}
		}
	}
	maps.Copy(out, reaches)
	for dir, targets := range testImports {
		for target := range targets {
			if reaches[target] {
				out[dir] = true
				break
			}
		}
	}
	return out
}

func (r *runner) linkableModules() ([]module, bool) {
	modules := slices.Clone(r.tree.modules)
	read := func(stdout []byte, exit int, base string) bool {
		var edited struct {
			Replace []struct {
				Old, New struct{ Path, Version string }
			}
		}
		if exit != 0 || json.Unmarshal(stdout, &edited) != nil {
			return false
		}
		for _, replace := range edited.Replace {
			if replace.Old.Path == "" || replace.New.Path == "" {
				return false
			}
			if replace.New.Version != "" {
				continue
			}
			dir := replace.New.Path
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(base, dir)
			}
			rel, err := filepath.Rel(r.headTree, dir)
			if err != nil {
				return false
			}
			if rel != ".." && !strings.HasPrefix(rel, "../") {
				modules = append(modules, module{dir: filepath.ToSlash(rel), path: replace.Old.Path})
			}
		}
		return true
	}
	for _, mod := range r.tree.modules {
		stdout, exit := r.runLogged(mod, "go-mod-links-", []string{r.goWork(mod)}, "go", []string{"mod", "edit", "-json"})
		if !read(stdout, exit, filepath.Join(r.headTree, filepath.FromSlash(mod.dir))) {
			return nil, false
		}
	}
	if r.tree.hasWork {
		stdout, exit := r.runLogged(module{dir: "."}, "go-work-links-", nil, "go", []string{"work", "edit", "-json", filepath.Join(r.headTree, "go.work")})
		if !read(stdout, exit, r.headTree) {
			return nil, false
		}
	}
	return modules, true
}

// goToolSkips reports whether a go command skips a file of a module of the tree: one in a
// testdata or vendor directory, or under a directory or with a name that starts with . or _.
func goToolSkips(mod module, file string) bool {
	rel := file
	if mod.dir != "." {
		rel = strings.TrimPrefix(file, mod.dir+"/")
	}
	return slices.ContainsFunc(strings.Split(rel, "/"), func(e string) bool {
		return e == "testdata" || e == "vendor" || strings.HasPrefix(e, ".") || strings.HasPrefix(e, "_")
	})
}

// extend moves each root of a listing of a build that brings in test files the default build
// leaves out, whose test files need test files of their package that the build leaves out too,
// to the build extension finds for it: out of roots, only and the listing, and into extended,
// whose directories inventoryExtended selects. A root extension finds no build for leaves too
// where the build cannot make its binary on its operating system, as unmade says. Otherwise it
// stays where a build of its package selected it, and the listing's findings say why it does not
// type-check, and where the listing holds no package for it, since then its extension is unknown;
// it leaves where it was listed only to find an extension it does not have.
func (r *runner) extend(l *listing, roots map[string]string, only map[string]bool, selected map[string]string, unmade map[string]bool, extended map[goBuild]*extendedRoots) {
	started := time.Now()
	activity := r.activity("typecheck", l.where(), len(roots))
	defer activity.end()
	checked := 0
	for _, dir := range slices.Sorted(maps.Keys(roots)) {
		importPath := roots[dir]
		build, why, unresolved, ok := l.extension(importPath)
		checked++
		activity.advance(checked)
		if _, kept := selected[dir]; !ok && !unmade[dir] && (kept || !l.testsReadCleanly(importPath)) {
			continue
		}
		if ok {
			r.progress("extension %s: %s is read in %s, as %s", l.where(), dir, build, why)
			if extended[build] == nil {
				extended[build] = &extendedRoots{roots: map[string]string{}, only: map[string]bool{}, undeclared: map[string][]undeclaredNames{}}
			}
			extended[build].roots[dir] = importPath
			if len(unresolved) > 0 {
				extended[build].undeclared[dir] = append(extended[build].undeclared[dir], undeclaredNames{from: l, errs: unresolved})
			}
		}
		for file := range only {
			if path.Dir(file) == dir {
				if ok {
					extended[build].only[file] = true
				}
				delete(only, file)
			}
		}
		delete(roots, dir)
		l.drop(importPath)
	}
	r.lap("type check", started)
}

// inventoryExtended selects the directories extend moved to one extended build and inventories
// their tests there: each directory whose test binary a build of its package selected, or whose
// binary in the extended build itself links a changed package, by that build's own selection
// listing, unless the build cannot make it on its operating system. A selected directory whose
// test files use a name no test file of its package declares gets the finding of that name's
// errors, on each listing it moved from.
func (r *runner) inventoryExtended(mod module, build goBuild, ext *extendedRoots, selected map[string]string) []testEntry {
	linked, unmade := r.linking(mod, build, "rdeps-extended", slices.Sorted(maps.Values(ext.roots))...)
	roots, only := map[string]string{}, map[string]bool{}
	for _, dir := range slices.Sorted(maps.Keys(ext.roots)) {
		_, declared := selected[dir]
		_, links := linked[dir]
		if unmade[dir] || !declared && !links {
			continue
		}
		roots[dir] = ext.roots[dir]
		for _, names := range ext.undeclared[dir] {
			names.from.incomplete("%s: its test files use names no test file of its package declares: %s", dir, strings.Join(names.errs, "; "))
		}
		for file := range ext.only {
			if path.Dir(file) == dir {
				only[file] = true
			}
		}
	}
	if len(roots) == 0 {
		return nil
	}
	return r.inventoryOf(r.list(mod, build, "deps-extended", slices.Sorted(maps.Values(roots))), roots, only)
}

// testFileBuilds groups the _test.go files of each module of the head tree that the default build
// leaves out by the build that brings each in and by directory: each file a go command reads in
// some build of its module, outside testdata and vendor directories and directories and files
// whose names start with . or _, since ./... in the default build skips a directory that only a
// tag builds. A file whose constraint is ignore alone, one no build brings in and one that cannot
// be read are left to the default build's listing of its directory, which says why.
func (r *runner) testFileBuilds() map[module]map[goBuild]map[string][]string {
	out := map[module]map[goBuild]map[string][]string{}
	for _, file := range r.tree.sources {
		dir, name := path.Split(file)
		if !strings.HasSuffix(name, "_test.go") {
			continue
		}
		dir = path.Clean(dir)
		mod, ok := r.moduleOf(dir)
		if !ok {
			continue
		}
		if goToolSkips(mod, file) {
			continue
		}
		fb, err := readFileBuild(filepath.Join(r.headTree, filepath.FromSlash(file)), file)
		if err != nil || fb.ignore || !fb.ok || fb.build == (goBuild{}) {
			continue
		}
		if out[mod] == nil {
			out[mod] = map[goBuild]map[string][]string{}
		}
		if out[mod][fb.build] == nil {
			out[mod][fb.build] = map[string][]string{}
		}
		out[mod][fb.build][dir] = append(out[mod][fb.build][dir], file)
	}
	return out
}

// linking lists packages of one module of the head tree, by patterns, in one build with go list
// -deps -test, which compiles nothing, keeping its logs under step, and names, by directory, the
// import path of each test binary there that links a changed package, as changedIn reads it, and
// each directory whose test binary the build cannot make on its operating system, as
// excludesBinary reads it. The odatrace build is listed in forced-order-prepare.sh's workspace. A
// binary the listing gives an error that links none may link one the listing could not read,
// which is a finding, and so is a listing that fails.
func (r *runner) linking(mod module, build goBuild, step string, patterns ...string) (map[string]string, map[string]bool) {
	started := time.Now()
	picked, excluded := map[string]string{}, map[string]bool{}
	where := buildWhere(mod, build)
	activity := r.activity("selection", where, 0)
	defer activity.end()
	env := build.env()
	args := []string{"list", "-e", "-deps", "-test"}
	if slices.Contains(strings.Split(build.tags, ","), "odatrace") {
		prepared := r.forcedOrder(mod)
		if prepared.problem != "" {
			r.incompleteAt(where, prepared.problem)
			r.progress("selection %s: not run, as its workspace is not ready, in %s", where, r.lap("selection", started))
			return picked, excluded
		}
		env = append(env, prepared.env...)
		args = append(args, prepared.flags...)
	}
	if build.tags != "" {
		args = append(args, "-tags="+build.tags)
	}
	args = append(append(args, "-json=ImportPath,Dir,Deps,Error,DepsErrors"), patterns...)
	prefix := build.logPrefix(step)
	stdout, exit := r.runLogged(mod, prefix, append([]string{r.goWork(mod)}, env...), "go", args)
	if exit != 0 {
		r.incompleteAt(where, fmt.Sprintf("go list -deps -test, which selects the tests, exited %d (logs/%s)", exit, r.logName(prefix, mod, "err")))
	}
	pkgs := map[string]*listedPkg{}
	if err := readListed(stdout, func(pkg *listedPkg) { pkgs[pkg.ImportPath] = pkg }); err != nil {
		r.incompleteAt(where, fmt.Sprintf("go list wrote output that is no JSON stream (logs/%s): %v", r.logName(prefix, mod, "out"), err))
	}
	dirOf := func(id string) (string, bool) { return r.treeDir(pkgs[id]) }
	binaries := 0
	for _, id := range slices.Sorted(maps.Keys(pkgs)) {
		importPath, isBinary := strings.CutSuffix(id, ".test")
		if !isBinary || strings.Contains(id, " ") {
			continue
		}
		binaries++
		activity.advance(binaries)
		main := pkgs[id]
		if build.excludesBinary(main) {
			if dir, inTree := r.treeDir(main); inTree {
				excluded[dir] = true
			}
			continue
		}
		dir, inTree := r.treeDir(main)
		links := len(r.changedIn(main, dirOf)) > 0
		var errs []string
		if main.Error != nil {
			errs = append(errs, main.Error.Err)
		}
		for _, e := range main.DepsErrors {
			errs = append(errs, e.Err)
		}
		switch {
		case links && inTree:
			picked[dir] = importPath
		case len(errs) > 0:
			r.incompleteAt(where, fmt.Sprintf("go list cannot tell whether %s links a changed package: %s", id, strings.Join(errs, "; ")))
		}
	}
	r.progress("selection %s: %s, %d linking a changed package, in %s", where, count(binaries, "test binary", "test binaries"), len(picked), r.lap("selection", started))
	return picked, excluded
}
