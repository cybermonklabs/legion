//go:build ignore

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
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
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// buildConstraint is the //go:build line of a file, or "".
func buildConstraint(file *ast.File) string {
	for _, group := range file.Comments {
		if group.Pos() > file.Package {
			break
		}
		for _, comment := range group.List {
			if constraint.IsGoBuild(comment.Text) {
				if expr, err := constraint.Parse(comment.Text); err == nil {
					return expr.String()
				}
			}
		}
	}
	return ""
}

// packageName is the name a file uses for an import with no alias: the package clause of the
// head tree's directory for one of its modules, and the last element of the path otherwise, less
// a major version element, a .go or .vN suffix and a go- prefix.
func (r *runner) packageName(importPath string) string {
	if name, ok := r.packageNames[importPath]; ok {
		return name
	}
	name := ""
	if dir, ok := r.dirOfImport(importPath); ok {
		entries, _ := os.ReadDir(filepath.Join(r.headTree, filepath.FromSlash(dir)))
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(r.headTree, filepath.FromSlash(dir), entry.Name()), nil, parser.PackageClauseOnly)
			if err == nil {
				name = parsed.Name.Name
				break
			}
		}
	}
	if name == "" {
		elements := strings.Split(importPath, "/")
		name = elements[len(elements)-1]
		if len(elements) > 1 && len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
			name = elements[len(elements)-2]
		}
		name = strings.TrimSuffix(name, ".go")
		if at := strings.Index(name, ".v"); at > 0 {
			name = name[:at]
		}
		name = strings.ReplaceAll(strings.TrimPrefix(name, "go-"), "-", "_")
	}
	r.packageNames[importPath] = name
	return name
}

func funcKey(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	return receiverName(fn.Recv.List[0].Type) + "." + fn.Name.Name
}

func receiverName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return receiverName(t.X)
	case *ast.IndexExpr:
		return receiverName(t.X)
	case *ast.IndexListExpr:
		return receiverName(t.X)
	case *ast.Ident:
		return t.Name
	}
	return "?"
}

// isTest reports whether a declaration is a top-level test go test runs: TestXxx, no receiver,
// one parameter, and not TestMain, which runs the tests.
func isTest(fn *ast.FuncDecl) bool {
	return fn.Recv == nil && testName(fn.Name.Name, "Test") && fn.Name.Name != "TestMain" && fn.Type.Params != nil && len(fn.Type.Params.List) == 1
}

type testEntry struct {
	Package            string   `json:"package"`
	File               string   `json:"file"`
	Name               string   `json:"name"`
	Line               int      `json:"line"`
	Constraint         string   `json:"build_constraint,omitempty"`
	Build              string   `json:"build"`
	Selected           []string `json:"selected_because"`
	LogicPackage       bool     `json:"logic_package"`
	BoundaryImport     []string `json:"package_boundary_imports"`
	Helpers            []string `json:"helpers"`
	RealNATS           []string `json:"real_nats"`
	Socket             []string `json:"socket"`
	SynctestSocket     []string `json:"synctest_socket"`
	Synctest           []string `json:"synctest"`
	ClocktestFake      []string `json:"clocktest_fake"`
	SynctestUnresolved []string `json:"synctest_unresolved"`
	LogicUnresolved    []string `json:"logic_unresolved"`
}

// testInventory reads the selected tests: every test of each test binary that links a package
// with a Go file the range adds, changes or deletes, in each module of the head tree and each
// build its test files declare. A changed _test.go file is in its own directory's test binary
// alone, and a changed file whose build constraint is ignore alone is read by no build and
// changes no package. Each module's selected directories are listed and type-checked in the
// default build, with the directory of each changed file the head holds, and again in each build
// that brings in test files the default build leaves out, whose tests alone that build
// inventories. Such a build lists each directory with a file it brings in whose test binary links
// a changed package in the default build, in any such build, or, where the directory's test files
// declare two or more builds with tags, in the build of all those tags together, unless the build
// cannot make the directory's binary on its operating system: a change one build's files reach
// can be what another's tests need, through the extension or through a package only the tags
// together link. A directory whose test files need test files of their package that their build
// leaves out is listed and type-checked once more, in the build extend finds, and its tests are
// inventoried there. For each test it walks what the test reaches and records what reaches real
// NATS, a socket, testing/synctest, clocktest.Fake and a call that does not resolve, and the
// boundary and clock evidence judgeTests judges.
func (r *runner) testInventory(changes []change) []testEntry {
	r.altered = map[string]map[string]bool{}
	r.alteredSpecs, r.alteredLits = map[string]map[string]bool{}, map[string]map[string]bool{}
	r.changedPkgs, r.changedTests = map[string]bool{}, map[string]bool{}
	changed := func(file string) {
		if strings.HasSuffix(file, "_test.go") {
			r.changedTests[path.Dir(file)] = true
		} else {
			r.changedPkgs[path.Dir(file)] = true
		}
	}
	headDirs := map[string]bool{}
	for _, c := range changes {
		if old := c.old; c.status[0] == 'D' || c.status[0] == 'R' {
			if c.status[0] == 'D' {
				old = c.path
			}
			if path.Ext(old) == ".go" && !noBuild(r.baseTree, old) {
				changed(old)
			}
		}
		if c.status[0] == 'D' || path.Ext(c.path) != ".go" || noBuild(r.headTree, c.path) {
			continue
		}
		changed(c.path)
		dir := path.Dir(c.path)
		headDirs[dir] = true
		old := ""
		switch c.status[0] {
		case 'M', 'T':
			old = c.path
		case 'R':
			old = c.old
		}
		funcs, specs, err := r.changedDecls(c.path, old)
		if err != nil && !strings.HasSuffix(c.path, "_test.go") {
			r.finding("boundary", "%s: cannot tell which of its functions changed: %v", c.path, err)
			r.finding("clock", "%s: cannot tell which of its functions changed: %v", c.path, err)
		}
		r.altered[c.path], r.alteredSpecs[c.path] = funcs, specs
		r.alteredLits[c.path] = r.changedLits(c.path, old)
	}
	changedRoots := map[module]map[string]string{}
	for _, dir := range slices.Sorted(maps.Keys(headDirs)) {
		mod, ok := r.moduleOf(dir)
		if !ok {
			r.logic[dir] = logicInfo{boundary: []string{}, problem: "it is in no Go module of the head tree"}
			r.finding("boundary", "%s: the test inventory is incomplete: it is in no Go module of the head tree", dir)
			r.finding("clock", "%s: the test inventory is incomplete: it is in no Go module of the head tree", dir)
			continue
		}
		if changedRoots[mod] == nil {
			changedRoots[mod] = map[string]string{}
		}
		changedRoots[mod][dir] = importPathOf(mod, dir)
	}
	fileBuilds := r.testFileBuilds()
	var entries []testEntry
	for _, mod := range r.tree.modules {
		builds := slices.SortedFunc(maps.Keys(fileBuilds[mod]), func(a, b goBuild) int { return strings.Compare(a.String(), b.String()) })
		roots, _ := r.linking(mod, goBuild{}, "rdeps", "./...")
		selected := maps.Clone(roots)
		maps.Copy(roots, changedRoots[mod])
		if len(roots) > 0 {
			l := r.list(mod, goBuild{}, slices.Sorted(maps.Values(roots)))
			r.readLogicPackages(l, roots)
			for _, dir := range slices.Sorted(maps.Keys(roots)) {
				l.leftOut(dir, roots[dir])
			}
			entries = append(entries, r.inventoryOf(l, roots, nil)...)
		}
		picked, excluded := map[goBuild]map[string]string{}, map[goBuild]map[string]bool{}
		tagSets := map[string]map[string]bool{}
		for _, build := range builds {
			picked[build], excluded[build] = r.linking(mod, build, "rdeps", "./...")
			maps.Copy(selected, picked[build])
			if build.tags == "" {
				continue
			}
			for dir := range fileBuilds[mod][build] {
				if tagSets[dir] == nil {
					tagSets[dir] = map[string]bool{}
				}
				tagSets[dir][build.tags] = true
			}
		}
		together := map[string][]string{}
		for dir, sets := range tagSets {
			if len(sets) < 2 {
				continue
			}
			tags := map[string]bool{}
			for set := range sets {
				for _, tag := range strings.Split(set, ",") {
					tags[tag] = true
				}
			}
			all := strings.Join(slices.Sorted(maps.Keys(tags)), ",")
			together[all] = append(together[all], importPathOf(mod, dir))
		}
		for _, all := range slices.Sorted(maps.Keys(together)) {
			linked, _ := r.linking(mod, goBuild{tags: all}, "rdeps-together", slices.Sorted(slices.Values(together[all]))...)
			maps.Copy(selected, linked)
		}
		extended := map[goBuild]*buildRoots{}
		for _, build := range builds {
			dirRoots := map[string]string{}
			only := map[string]bool{}
			for dir, importPath := range selected {
				if excluded[build][dir] {
					continue
				}
				for _, file := range fileBuilds[mod][build][dir] {
					dirRoots[dir] = importPath
					only[file] = true
				}
			}
			if len(dirRoots) == 0 {
				continue
			}
			extra := r.list(mod, build, slices.Sorted(maps.Values(dirRoots)))
			unread := map[string]string{}
			for dir, importPath := range dirRoots {
				if _, ok := r.logic[dir]; !ok {
					unread[dir] = importPath
				}
			}
			r.readLogicPackages(extra, unread)
			r.extend(extra, dirRoots, only, extended)
			if len(dirRoots) > 0 {
				entries = append(entries, r.inventoryOf(extra, dirRoots, only)...)
			}
		}
		for _, build := range slices.SortedFunc(maps.Keys(extended), func(a, b goBuild) int { return strings.Compare(a.String(), b.String()) }) {
			ext := extended[build]
			entries = append(entries, r.inventoryOf(r.list(mod, build, slices.Sorted(maps.Values(ext.roots))), ext.roots, ext.only)...)
		}
	}
	slices.SortFunc(entries, func(a, b testEntry) int {
		if n := strings.Compare(a.File, b.File); n != 0 {
			return n
		}
		return a.Line - b.Line
	})
	return entries
}

// buildRoots are the directories one listing reads, by their import paths, and the test files
// whose tests it inventories.
type buildRoots struct {
	roots map[string]string
	only  map[string]bool
}

// extend moves each root of a listing of a build that brings in test files the default build
// leaves out, whose test files need test files of their package that the build leaves out too,
// to the build extension finds for it: out of roots, only and the listing, and into extended,
// which one listing of each such build reads. A root extension finds no build for stays, and
// the listing's findings say why it does not type-check. A moved root whose test files use a name
// no test file of their package declares keeps the listing's finding of that name's errors.
func (r *runner) extend(l *listing, roots map[string]string, only map[string]bool, extended map[goBuild]*buildRoots) {
	if l.unlisted {
		return
	}
	started := time.Now()
	activity := r.activity("typecheck", l.where(), len(roots))
	defer activity.end()
	checked := 0
	for _, dir := range slices.Sorted(maps.Keys(roots)) {
		importPath := roots[dir]
		build, why, unresolved, ok := l.extension(importPath)
		checked++
		activity.advance(checked)
		if !ok {
			continue
		}
		r.progress("extension %s: %s is read in %s, as %s", l.where(), dir, build, why)
		if len(unresolved) > 0 {
			l.incomplete("%s: its test files use names no test file of its package declares: %s", dir, strings.Join(unresolved, "; "))
		}
		if extended[build] == nil {
			extended[build] = &buildRoots{roots: map[string]string{}, only: map[string]bool{}}
		}
		extended[build].roots[dir] = importPath
		for file := range only {
			if path.Dir(file) == dir {
				extended[build].only[file] = true
				delete(only, file)
			}
		}
		delete(roots, dir)
		l.drop(importPath)
	}
	r.lap("type check", started)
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
		rel := file
		if mod.dir != "." {
			rel = strings.TrimPrefix(file, mod.dir+"/")
		}
		if slices.ContainsFunc(strings.Split(rel, "/"), func(e string) bool {
			return e == "testdata" || e == "vendor" || strings.HasPrefix(e, ".") || strings.HasPrefix(e, "_")
		}) {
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
	decoder := json.NewDecoder(bytes.NewReader(stdout))
	for {
		pkg := &listedPkg{}
		if err := decoder.Decode(pkg); err != nil {
			if !errors.Is(err, io.EOF) {
				r.incompleteAt(where, fmt.Sprintf("go list wrote output that is no JSON stream (logs/%s): %v", r.logName(prefix, mod, "out"), err))
			}
			break
		}
		pkgs[pkg.ImportPath] = pkg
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

// noBuild reports whether a Go file of a tree has the build constraint ignore alone. A file it
// cannot read or parse is kept, so the step that reads it reports why.
func noBuild(tree, file string) bool {
	parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(tree, filepath.FromSlash(file)), nil, parser.PackageClauseOnly|parser.ParseComments)
	return err == nil && buildConstraint(parsed) == "ignore"
}

// importPathOf is the import path of a directory of a module.
func importPathOf(mod module, dir string) string {
	switch {
	case dir == mod.dir:
		return mod.path
	case mod.dir == ".":
		return path.Join(mod.path, dir)
	}
	return path.Join(mod.path, strings.TrimPrefix(dir, mod.dir+"/"))
}

// testFile is one _test.go file of a listing's test package, and the root it belongs to.
type testFile struct {
	dir, importPath string
	pkg             *typedPkg
	file            *ast.File
}

// inventoryOf type-checks the test packages of each root of a listing, the package with its own
// _test.go files and the external test package, and inventories the tests their _test.go files
// declare, one test binary at a time: every one, or with only set, those of the files it names.
// An unlisted listing has nothing to read beyond the finding that says why.
func (r *runner) inventoryOf(l *listing, roots map[string]string, only map[string]bool) []testEntry {
	if l.unlisted {
		return nil
	}
	rootIDs := map[string]bool{}
	for _, importPath := range roots {
		rootIDs[importPath] = true
	}
	l.reportErrors(rootIDs)
	started := time.Now()
	activity := r.activity("typecheck", l.where(), len(roots))
	checked := 0
	var files []testFile
	seen := map[string]bool{}
	for _, dir := range slices.Sorted(maps.Keys(roots)) {
		importPath := roots[dir]
		for _, id := range []string{importPath + " [" + importPath + ".test]", importPath + "_test [" + importPath + ".test]"} {
			if _, ok := l.pkgs[id]; !ok {
				continue
			}
			t := l.check(id)
			for _, f := range t.files {
				name := r.fset.Position(f.Package).Filename
				if !strings.HasSuffix(name, "_test.go") || (only != nil && !only[name]) {
					continue
				}
				seen[name] = true
				files = append(files, testFile{dir, importPath, t, f})
			}
		}
		checked++
		activity.advance(checked)
	}
	for _, file := range slices.Sorted(maps.Keys(only)) {
		if !seen[file] {
			l.incomplete("%s: the build that satisfies its constraint does not compile it either", file)
		}
	}
	l.reportTypeErrors()
	p := newProgram(l)
	p.markAltered(r.altered, r.alteredSpecs, r.alteredLits)
	r.progress("type check %s: %s in %s", l.where(), count(len(l.typed), "repository package", "repository packages"), r.lap("type check", started))
	activity.end()
	var entries []testEntry
	for first := 0; first < len(files); {
		end := first + 1
		for end < len(files) && files[end].importPath == files[first].importPath {
			end++
		}
		entries = append(entries, r.inventoryBinary(l, p, files[first:end])...)
		first = end
	}
	return entries
}

// inventoryBinary solves one test binary and inventories the tests of its files: every one where
// the binary links a changed package, and none otherwise. Each test's walk of the binary's call
// graph lists its helpers and reads its evidence; where the walk starts a bubble, or its evidence
// gives the boundary or the clock row a finding, the test's own fixpoint reads the evidence again,
// and the rows judge that. A bubble's verdict can shrink as the binary's fixpoint grows: a
// connection is in-process only while every option it is given is nats.InProcessServer's, and a
// callback another test fills holds a value in the binary alone. The boundary row's evidence and
// the clock row's findings outside a bubble only grow with it, so a test whose walk starts no
// bubble and gives no finding is clear. Where a test's evidence holds a piece outside the test's
// own reach, the binary's shared evidence, what every test of it runs with, is read too. A base
// pass's runner reads only the tests and the binaries it wants, and selects each of those tests.
// The tests' own fixpoints share nothing but what the binary and the program built before them,
// so they run at once, GOMAXPROCS at a time, and each answer is taken in the tests' order.
func (r *runner) inventoryBinary(l *listing, p *program, files []testFile) []testEntry {
	importPath := files[0].importPath
	main := l.pkgs[importPath+".test"]
	var links []string
	if main != nil {
		links = main.Deps
	}
	linksNATS := slices.ContainsFunc(links, func(dep string) bool { return strings.HasPrefix(dep, "github.com/nats-io/") })
	selected := "the head's boundary or clock evidence names it"
	if r.wanted == nil {
		changed := r.changedLinks(l, main)
		if len(changed) == 0 {
			return nil
		}
		selected = "its test binary links " + strings.Join(changed, ", ")
	}
	name := importPath + ".test"
	if build := l.build.String(); build != "" {
		name += " (" + build + ")"
	}
	unit := l.where() + " binary " + name
	bin := binaryUnit(importPath, l.build)
	var b *binary
	solve := func() {
		if b == nil {
			r.progress("binary %s: solving its fixpoint", name)
			started := time.Now()
			activity := r.activity("fixpoint", unit, 0)
			b = p.newBinary(importPath, links)
			activity.end()
			r.progress("binary %s: its fixpoint from %s reaches %s in %s", name, count(b.roots, "root", "roots"), count(len(b.state.order), "body", "bodies"), r.lap("fixpoint", started))
		}
	}
	// walkedTest is one test as its walk left it, and as its own fixpoint left it where it needs
	// one, whose groups then replace the walk's.
	type walkedTest struct {
		entry  testEntry
		key    testKey
		file   string
		dir    string
		info   logicInfo
		node   *funcNode
		groups []evidenceGroup
		refine bool
	}
	var reads []walkedTest
	walked := 0
	var walks, fixpoints time.Duration
	shared := r.wanted != nil && r.wanted[bin]
	walk := r.activity("walk", unit, 0)
	for _, tf := range files {
		info := r.logic[tf.dir]
		for _, declared := range tf.file.Decls {
			fn, ok := declared.(*ast.FuncDecl)
			if !ok || fn.Body == nil || !isTest(fn) {
				continue
			}
			obj, _ := tf.pkg.info.Defs[fn.Name].(*types.Func)
			node := p.decls[obj]
			if node == nil {
				continue
			}
			at := r.fset.Position(fn.Pos())
			pkgPath, _, _ := strings.Cut(tf.pkg.id, " ")
			key := testKey{pkg: pkgPath, build: l.build, name: fn.Name.Name}
			if r.wanted != nil && !r.wanted[key.unit()] {
				continue
			}
			solve()
			started := time.Now()
			found := b.walk(node)
			walks += time.Since(started)
			walked++
			entry := testEntry{
				Package:        tf.dir,
				File:           at.Filename,
				Name:           fn.Name.Name,
				Line:           at.Line,
				Constraint:     buildConstraint(tf.file),
				Build:          l.build.String(),
				Selected:       []string{selected},
				LogicPackage:   info.logic,
				BoundaryImport: info.boundary,
				Helpers:        sortedKeys(found.helpers),
			}
			entry.setEvidence(found, info.logic && linksNATS)
			groups := entry.evidence(info, found)
			needs := found.bubbles || len(groups) > 0
			if needs {
				groups = nil
			}
			reads = append(reads, walkedTest{entry: entry, key: key, file: at.Filename, dir: tf.dir, info: info, node: node,
				groups: groups, refine: needs})
			walk.advance(walked)
		}
	}
	walk.end()
	var refine []int
	for i := range reads {
		if reads[i].refine {
			refine = append(refine, i)
		}
	}
	if len(refine) > 0 {
		started := time.Now()
		b.prepareTestFixpoints()
		activity := r.activity("refinement", unit, len(refine))
		var next, done atomic.Int64
		var wg sync.WaitGroup
		for range min(runtime.GOMAXPROCS(0), len(refine)) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					i := int(next.Add(1)) - 1
					if i >= len(refine) {
						return
					}
					t := &reads[refine[i]]
					found := b.testFixpoint(t.node)
					t.entry.setEvidence(found, t.info.logic && linksNATS)
					t.groups = t.entry.evidence(t.info, found)
					activity.advance(int(done.Add(1)))
				}
			}()
		}
		wg.Wait()
		activity.end()
		fixpoints = time.Since(started)
	}
	var entries []testEntry
	for i := range reads {
		t := &reads[i]
		if !l.broken {
			r.read[t.key.unit()] = true
		}
		if len(t.groups) > 0 {
			rec := testRecord{key: t.key, bin: bin, pkg: importPath, file: t.file, dir: t.dir, groups: t.groups}
			r.records = append(r.records, rec)
			shared = shared || (r.wanted == nil && rec.holdsShared())
		}
		entries = append(entries, t.entry)
	}
	if shared {
		solve()
		info := r.logic[files[0].dir]
		found := b.sharedRead()
		var e testEntry
		e.setEvidence(found, info.logic && linksNATS)
		r.shared = append(r.shared, testRecord{bin: bin, pkg: importPath, groups: e.evidence(info, found)})
		if !l.broken {
			r.read[bin] = true
		}
	}
	r.phases["walks"] += walks
	r.phases["per-test fixpoints"] += fixpoints
	if b != nil {
		r.progress("binary %s: %s walked in %s, %d selected, %s in %s", name, count(walked, "test", "tests"), seconds(walks), len(entries), count(len(refine), "per-test fixpoint", "per-test fixpoints"), seconds(fixpoints))
	}
	return entries
}

// changedLinks names the changed packages a test binary of the listing links.
func (r *runner) changedLinks(l *listing, main *listedPkg) []string {
	if main == nil {
		return nil
	}
	return r.changedIn(main, func(id string) (string, bool) { return l.repoDir(l.pkgs[id]) })
}

// changedIn names the changed packages a test binary links, by the import path of each
// directory: its own, where a changed Go file is in it, and each of its dependencies', where a
// changed non-test Go file is, since a changed _test.go file is in its own directory's binary
// alone. dirOf is a listed package's directory in the head tree.
func (r *runner) changedIn(main *listedPkg, dirOf func(id string) (string, bool)) []string {
	names := map[string]bool{}
	name := func(dir string) {
		if mod, ok := r.moduleOf(dir); ok {
			names[importPathOf(mod, dir)] = true
		}
	}
	if dir, ok := dirOf(main.ImportPath); ok && (r.changedPkgs[dir] || r.changedTests[dir]) {
		name(dir)
	}
	for _, dep := range main.Deps {
		if dir, ok := dirOf(dep); ok && r.changedPkgs[dir] {
			name(dir)
		}
	}
	return slices.Sorted(maps.Keys(names))
}

// setEvidence fills a test's evidence from a reach. Its unresolved calls are the boundary row's
// only in a logic package whose test binary links NATS.
func (e *testEntry) setEvidence(found reached, logicNATS bool) {
	e.RealNATS = sortedKeys(found.nats)
	e.Socket = sortedKeys(found.socket)
	e.SynctestSocket = sortedKeys(found.bubbleSocket)
	e.Synctest = sortedKeys(found.synctest)
	e.ClocktestFake = sortedKeys(found.clock)
	e.SynctestUnresolved = sortedKeys(found.bubbleUnresolved)
	e.LogicUnresolved = []string{}
	if logicNATS {
		e.LogicUnresolved = sortedKeys(found.unresolved)
	}
}

// evidenceGroup is the evidence of a test that the boundary or the clock row writes findings of:
// the row, its items as the entry's list holds them, each item's keys and reason to fail whatever
// the base holds, a reason every item fails for, the findings the row writes of new items, and
// the one line it writes of the items of one key.
type evidenceGroup struct {
	row    string
	items  []string
	ev     map[string]*evidenceOf
	always string
	render func(items []string) []string
	line   func(items []string) string
}

// evidence groups a test's evidence by the findings the boundary and clock rows write of it, with
// what its reach found of each item's keys. A real NATS reach in a package whose logic status
// cannot be read fails whatever the base holds.
func (e *testEntry) evidence(info logicInfo, found reached) []evidenceGroup {
	where := fmt.Sprintf("%s:%d %s", e.File, e.Line, e.Name)
	if e.Build != "" {
		where += " (" + e.Build + ")"
	}
	pkg, synctest := e.Package, strings.Join(e.Synctest, "; ")
	group := func(row string, items []string, list, always string, line func([]string) string) evidenceGroup {
		return evidenceGroup{row: row, items: items, ev: found.ev[list], always: always, line: line, render: func(items []string) []string { return []string{line(items)} }}
	}
	each := func(row string, items []string, list, prefix string) evidenceGroup {
		return evidenceGroup{row: row, items: items, ev: found.ev[list], line: func(items []string) string { return prefix + strings.Join(items, "; ") }, render: func(items []string) []string {
			var out []string
			for _, it := range items {
				out = append(out, prefix+it)
			}
			return out
		}}
	}
	var out []evidenceGroup
	switch {
	case len(e.RealNATS) > 0 && info.problem != "":
		out = append(out, group("boundary", e.RealNATS, "real_nats", "the package's logic status cannot be read", func(items []string) string {
			return fmt.Sprintf("%s: reaches real NATS (%s), and whether %s is a logic package cannot be read: %s", where, strings.Join(items, "; "), pkg, info.problem)
		}))
	case info.logic && len(e.RealNATS) > 0:
		out = append(out, group("boundary", e.RealNATS, "real_nats", "", func(items []string) string {
			return fmt.Sprintf("%s: a test of the logic package %s reaches real NATS: %s", where, pkg, strings.Join(items, "; "))
		}))
	}
	if len(e.LogicUnresolved) > 0 {
		out = append(out, each("boundary", e.LogicUnresolved, "unresolved", where+": a test of the logic package "+pkg+", whose test binary links NATS, reaches a call that does not resolve: "))
	}
	if len(e.SynctestSocket) > 0 {
		out = append(out, group("clock", e.SynctestSocket, "synctest_socket", "", func(items []string) string {
			return fmt.Sprintf("%s: runs under testing/synctest (%s) and reaches a socket (%s); a socket deadline test uses clocktest.Fake", where, synctest, strings.Join(items, "; "))
		}))
	}
	if len(e.SynctestUnresolved) > 0 {
		out = append(out, each("clock", e.SynctestUnresolved, "synctest_unresolved", where+": the clock row cannot judge what a call reaches: "))
	}
	return out
}

// logicInfo is the boundary row's reading of one directory: whether it is a logic package, what
// makes it none, and why it could not be read.
type logicInfo struct {
	logic    bool
	boundary []string
	problem  string
}

// readLogicPackages applies the boundary row's definition to each root of a listing: a logic
// package has a non-test Go file, and its non-test build reaches no github.com/nats-io/...
// package, by its own import or through the repository's packages it imports, transitively.
func (r *runner) readLogicPackages(l *listing, roots map[string]string) {
	// natsVia names the github.com/nats-io/... package a package reaches through the
	// repository's packages, in the order go list sorts each package's imports, or "". Go's
	// imports form no cycle, so each package is read once.
	reached := map[string]string{}
	var natsVia func(importPath string) string
	natsVia = func(importPath string) string {
		if strings.HasPrefix(importPath, "github.com/nats-io/") {
			return importPath
		}
		if via, ok := reached[importPath]; ok {
			return via
		}
		via := ""
		if _, inRepository := r.dirOfImport(importPath); inRepository {
			if pkg := l.pkgs[importPath]; pkg != nil {
				for _, imported := range pkg.Imports {
					if via = natsVia(imported); via != "" {
						break
					}
				}
			}
		}
		reached[importPath] = via
		return via
	}
	for dir, importPath := range roots {
		has, problem := r.hasNonTestGoFile(dir)
		pkg := l.pkgs[importPath]
		switch {
		case problem != "":
			r.logic[dir] = logicInfo{boundary: []string{}, problem: problem}
			continue
		case !has:
			r.logic[dir] = logicInfo{boundary: []string{"(no non-test Go file)"}}
			continue
		case pkg == nil:
			r.logic[dir] = logicInfo{boundary: []string{}, problem: fmt.Sprintf("go list -deps gave no answer for %s (logs/%s)", importPath, r.logName(l.build.logPrefix("deps"), l.mod, "err"))}
			continue
		case pkg.Error != nil:
			r.logic[dir] = logicInfo{boundary: []string{}, problem: "go list -deps: " + strings.Join(strings.Fields(strings.ReplaceAll(pkg.Error.Err, r.headTree, r.treeMark)), " ")}
			continue
		}
		var boundary []string
		for _, imported := range slices.Sorted(slices.Values(pkg.Imports)) {
			switch via := natsVia(imported); {
			case via == imported:
				boundary = append(boundary, imported)
			case via != "":
				boundary = append(boundary, imported+" (reaches "+via+")")
			}
		}
		if boundary == nil {
			boundary = []string{}
		}
		r.logic[dir] = logicInfo{logic: len(boundary) == 0, boundary: boundary}
	}
}

// hasNonTestGoFile reports whether the head tree's directory holds a non-test Go file whose build
// constraint is not ignore alone, or why it cannot be read.
func (r *runner) hasNonTestGoFile(dir string) (bool, string) {
	entries, err := os.ReadDir(filepath.Join(r.headTree, filepath.FromSlash(dir)))
	if err != nil {
		return false, fmt.Sprintf("cannot read the directory %s: %v", dir, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || path.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(r.headTree, filepath.FromSlash(dir), name), nil, parser.PackageClauseOnly|parser.ParseComments)
		if err != nil || buildConstraint(parsed) != "ignore" {
			return true, ""
		}
	}
	return false, ""
}

// changedDecls names, by line and column, the declarations of a changed Go file that the head
// added or whose text matches no unused declaration of the same name in the base's file at old
// ("" for an added file), each base declaration matching once: functions and methods by funcKey,
// and package-level variable specifications by specKey.
func (r *runner) changedDecls(file, old string) (funcs, specs map[string]bool, err error) {
	head, err := declTexts(filepath.Join(r.headTree, filepath.FromSlash(file)))
	if err != nil {
		return nil, nil, err
	}
	base := map[string][]litText{}
	if old != "" {
		base, err = declTexts(filepath.Join(r.baseTree, filepath.FromSlash(old)))
		if err != nil {
			return nil, nil, fmt.Errorf("the base's %s: %w", old, err)
		}
	}
	funcs, specs = map[string]bool{}, map[string]bool{}
	for key, decls := range head {
		unused := map[string]int{}
		for _, d := range base[key] {
			unused[d.text]++
		}
		for _, d := range decls {
			switch {
			case unused[d.text] > 0:
				unused[d.text]--
			case strings.HasPrefix(key, "var "):
				specs[d.at] = true
			default:
				funcs[d.at] = true
			}
		}
	}
	return funcs, specs, nil
}

// declTexts lists, in source order, the line and column and the text of each function
// declaration of a file by funcKey, and of each package-level variable specification by specKey.
func declTexts(file string) (map[string][]litText, error) {
	src, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	decls := map[string][]litText{}
	add := func(key string, n ast.Node) {
		at := fset.Position(n.Pos())
		decls[key] = append(decls[key], litText{fmt.Sprintf("%d:%d", at.Line, at.Column), string(src[at.Offset:fset.Position(n.End()).Offset])})
	}
	for _, declared := range parsed.Decls {
		switch d := declared.(type) {
		case *ast.FuncDecl:
			add(funcKey(d), d)
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, spec := range d.Specs {
				vs := spec.(*ast.ValueSpec)
				add(specKey(vs), vs)
			}
		}
	}
	return decls, nil
}

// specKey names a package-level value specification by its names.
func specKey(vs *ast.ValueSpec) string {
	var names []string
	for _, name := range vs.Names {
		names = append(names, name.Name)
	}
	return "var " + strings.Join(names, ",")
}

// changedLits names, by line and column, each function literal of a changed Go file that matches
// no base literal. A literal matches an unused literal of identical text in its declaration's base
// version, and each base literal matches once, so the order of the literals counts for nothing
// and a change elsewhere in the declaration alters none of them. A file that does not parse names
// none: its functions' change is a finding of changedDecls.
func (r *runner) changedLits(file, old string) map[string]bool {
	head := litTexts(filepath.Join(r.headTree, filepath.FromSlash(file)))
	unused := map[string]map[string]int{}
	if old != "" {
		for key, lits := range litTexts(filepath.Join(r.baseTree, filepath.FromSlash(old))) {
			unused[key] = map[string]int{}
			for _, l := range lits {
				unused[key][l.text]++
			}
		}
	}
	changed := map[string]bool{}
	for key, lits := range head {
		for _, l := range lits {
			if unused[key][l.text] > 0 {
				unused[key][l.text]--
			} else {
				changed[l.at] = true
			}
		}
	}
	return changed
}

// litText is a function literal's line and column, and its text.
type litText struct {
	at, text string
}

// litTexts lists, in source order, the function literals of each declaration of a file: of each
// function declaration by funcKey, and of each package-level variable specification by its names.
func litTexts(file string) map[string][]litText {
	src, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	out := map[string][]litText{}
	collect := func(key string, n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			if lit, ok := n.(*ast.FuncLit); ok {
				at := fset.Position(lit.Pos())
				out[key] = append(out[key], litText{fmt.Sprintf("%d:%d", at.Line, at.Column), string(src[at.Offset:fset.Position(lit.End()).Offset])})
			}
			return true
		})
	}
	for _, declared := range parsed.Decls {
		switch d := declared.(type) {
		case *ast.FuncDecl:
			collect(funcKey(d), d)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					collect(specKey(vs), vs)
				}
			}
		}
	}
	return out
}
