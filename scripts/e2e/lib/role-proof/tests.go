//go:build ignore

package main

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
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

// testInventory reads the affected tests: every top-level test of a changed _test.go file the
// head holds, and every test of a directory with a changed non-test Go file whose reach takes in
// a function or method that file's change added or altered. A changed file whose build
// constraint is ignore alone is read by no build, holds no test and no function a test reaches,
// and makes no directory affected. Each module's affected directories are listed and
// type-checked in the default build, and again in each build that brings in test files the
// default build leaves out, whose tests alone that build inventories. For each test it walks what
// the test reaches and records what reaches real NATS, a socket, testing/synctest,
// clocktest.Fake and a call that does not resolve, and the boundary and clock evidence judgeTests
// judges.
func (r *runner) testInventory(changes []change) []testEntry {
	changedTests := map[string]bool{}
	changedSymbols := map[string]map[string]string{}
	dirs := map[string]bool{}
	r.altered = map[string]map[string]bool{}
	r.alteredLits = map[string]map[string]bool{}
	for _, c := range changes {
		if c.status[0] == 'D' || path.Ext(c.path) != ".go" || r.readByNoBuild(c.path) {
			continue
		}
		dir := path.Dir(c.path)
		old := ""
		switch c.status[0] {
		case 'M', 'T':
			old = c.path
		case 'R':
			old = c.old
		}
		symbols, err := r.changedFuncs(c.path, old)
		if err != nil && !strings.HasSuffix(c.path, "_test.go") {
			r.finding("boundary", "%s: cannot tell which of its functions changed: %v", c.path, err)
			r.finding("clock", "%s: cannot tell which of its functions changed: %v", c.path, err)
		}
		r.altered[c.path] = map[string]bool{}
		for key := range symbols {
			r.altered[c.path][key] = true
		}
		r.alteredLits[c.path] = r.changedLits(c.path, old)
		if strings.HasSuffix(c.path, "_test.go") {
			changedTests[c.path] = true
			dirs[dir] = true
			continue
		}
		if len(symbols) == 0 {
			continue
		}
		if changedSymbols[dir] == nil {
			changedSymbols[dir] = map[string]string{}
		}
		maps.Copy(changedSymbols[dir], symbols)
		dirs[dir] = true
	}
	roots := map[module]map[string]string{}
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		mod, ok := r.moduleOf(dir)
		if !ok {
			r.logic[dir] = logicInfo{boundary: []string{}, problem: "it is in no Go module of the head tree"}
			r.finding("boundary", "%s: the test inventory is incomplete: it is in no Go module of the head tree", dir)
			r.finding("clock", "%s: the test inventory is incomplete: it is in no Go module of the head tree", dir)
			continue
		}
		if roots[mod] == nil {
			roots[mod] = map[string]string{}
		}
		roots[mod][dir] = importPathOf(mod, dir)
	}
	var entries []testEntry
	for _, mod := range slices.SortedFunc(maps.Keys(roots), func(a, b module) int { return strings.Compare(a.dir, b.dir) }) {
		l := r.list(mod, goBuild{}, slices.Sorted(maps.Values(roots[mod])))
		r.readLogicPackages(l, roots[mod])
		builds := map[goBuild]map[string][]string{}
		for _, dir := range slices.Sorted(maps.Keys(roots[mod])) {
			l.extraBuilds(dir, roots[mod][dir], builds)
		}
		entries = append(entries, r.inventoryOf(l, roots[mod], nil, changedTests, changedSymbols)...)
		for _, build := range slices.SortedFunc(maps.Keys(builds), func(a, b goBuild) int { return strings.Compare(a.String(), b.String()) }) {
			dirRoots := map[string]string{}
			only := map[string]bool{}
			for dir, files := range builds[build] {
				dirRoots[dir] = roots[mod][dir]
				for _, file := range files {
					only[file] = true
				}
			}
			extra := r.list(mod, build, slices.Sorted(maps.Values(dirRoots)))
			entries = append(entries, r.inventoryOf(extra, dirRoots, only, changedTests, changedSymbols)...)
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
func (r *runner) inventoryOf(l *listing, roots map[string]string, only map[string]bool, changedTests map[string]bool, changedSymbols map[string]map[string]string) []testEntry {
	if l.unlisted {
		return nil
	}
	rootIDs := map[string]bool{}
	for _, importPath := range roots {
		rootIDs[importPath] = true
	}
	l.reportErrors(rootIDs)
	started := time.Now()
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
	}
	for _, file := range slices.Sorted(maps.Keys(only)) {
		if !seen[file] {
			l.incomplete("%s: the build that satisfies its constraint does not compile it either", file)
		}
	}
	l.reportTypeErrors()
	p := newProgram(l)
	p.markAltered(r.altered, r.alteredLits)
	r.progress("type check %s: %s in %s", l.where(), count(len(l.typed), "repository package", "repository packages"), r.lap("type check", started))
	var entries []testEntry
	for first := 0; first < len(files); {
		end := first + 1
		for end < len(files) && files[end].importPath == files[first].importPath {
			end++
		}
		entries = append(entries, r.inventoryBinary(l, p, files[first:end], changedTests, changedSymbols)...)
		first = end
	}
	return entries
}

// inventoryBinary solves one test binary and inventories the tests of its files. Each test's walk
// of the binary's call graph selects it, lists its helpers and reads its evidence; where the walk
// starts a bubble, or its evidence gives the boundary or the clock row a finding, the test's own
// fixpoint reads the evidence again, and the rows judge that. A bubble's verdict can shrink as
// the binary's fixpoint grows: a connection is in-process only while every option it is given is
// nats.InProcessServer's, and a callback another test fills holds a value in the binary alone. The
// boundary row's evidence and the clock row's findings outside a bubble only grow with it, so a
// test whose walk starts no bubble and gives no finding is clear. Where a test's evidence holds a
// piece outside the test's own reach, the binary's shared evidence, what every test of it runs
// with, is read too. A base pass's runner reads only the tests and the binaries it wants, and
// selects each of those tests.
func (r *runner) inventoryBinary(l *listing, p *program, files []testFile, changedTests map[string]bool, changedSymbols map[string]map[string]string) []testEntry {
	importPath := files[0].importPath
	var links []string
	if main := l.pkgs[importPath+".test"]; main != nil {
		links = main.Deps
	}
	linksNATS := slices.ContainsFunc(links, func(dep string) bool { return strings.HasPrefix(dep, "github.com/nats-io/") })
	name := importPath + ".test"
	if build := l.build.String(); build != "" {
		name += " (" + build + ")"
	}
	bin := binaryUnit(importPath, l.build)
	var b *binary
	solve := func() {
		if b == nil {
			r.progress("binary %s: solving its fixpoint", name)
			started := time.Now()
			b = p.newBinary(importPath, links)
			r.progress("binary %s: its fixpoint from %s reaches %s in %s", name, count(b.roots, "root", "roots"), count(len(b.state.order), "body", "bodies"), r.lap("fixpoint", started))
		}
	}
	var entries []testEntry
	walked, refined := 0, 0
	var walks, fixpoints time.Duration
	shared := r.wanted != nil && r.wanted[bin]
	// writer names the code the range adds or alters that writes shared package state, held by
	// the binary's fixpoint; every test of such a binary is selected, as another test's or
	// TestMain's write of package state can change what a test reaches.
	writer := ""
	if r.wanted == nil && slices.ContainsFunc(p.altered, func(a *funcNode) bool {
		return slices.ContainsFunc(p.template(a).stores, storeTarget.mayBeShared)
	}) {
		solve()
		writer = b.stateWriter()
	}
	for _, tf := range files {
		info := r.logic[tf.dir]
		changed := changedSymbols[tf.dir]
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
			switch {
			case r.wanted != nil:
				if !r.wanted[key.unit()] {
					continue
				}
			case !changedTests[at.Filename] && len(changed) == 0 && writer == "":
				continue
			}
			solve()
			started := time.Now()
			found := b.walk(node, changed)
			walks += time.Since(started)
			walked++
			var because []string
			if r.wanted != nil {
				because = append(because, "the head's boundary or clock evidence names it")
			}
			if changedTests[at.Filename] {
				because = append(because, "declared in a changed test file")
			}
			if len(found.touched) > 0 {
				because = append(because, "reaches what the change altered: "+strings.Join(slices.Sorted(maps.Keys(found.touched)), ", "))
			}
			if writer != "" {
				because = append(because, "its binary's fixpoint holds "+writer+", which the change adds or alters and which writes shared package state")
			}
			if len(because) == 0 {
				continue
			}
			entry := testEntry{
				Package:        tf.dir,
				File:           at.Filename,
				Name:           fn.Name.Name,
				Line:           at.Line,
				Constraint:     buildConstraint(tf.file),
				Build:          l.build.String(),
				Selected:       because,
				LogicPackage:   info.logic,
				BoundaryImport: info.boundary,
				Helpers:        sortedKeys(found.helpers),
			}
			entry.setEvidence(found, info.logic && linksNATS)
			groups := entry.evidence(info, found)
			if found.bubbles || len(groups) > 0 {
				started := time.Now()
				found = b.testFixpoint(node, changed)
				entry.setEvidence(found, info.logic && linksNATS)
				fixpoints += time.Since(started)
				refined++
				groups = entry.evidence(info, found)
			}
			if !l.broken {
				r.read[key.unit()] = true
			}
			if len(groups) > 0 {
				rec := testRecord{key: key, bin: bin, pkg: importPath, file: at.Filename, dir: tf.dir, groups: groups}
				r.records = append(r.records, rec)
				shared = shared || (r.wanted == nil && rec.holdsShared())
			}
			entries = append(entries, entry)
		}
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
		r.progress("binary %s: %s walked in %s, %d selected, %s in %s", name, count(walked, "test", "tests"), seconds(walks), len(entries), count(refined, "per-test fixpoint", "per-test fixpoints"), seconds(fixpoints))
	}
	return entries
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

// readLogicPackages applies the boundary row's definition to each root of the module's default
// listing: a logic package has a non-test Go file, and its non-test build reaches no
// github.com/nats-io/... package, by its own import or through the repository's packages it
// imports, transitively.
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
			r.logic[dir] = logicInfo{boundary: []string{}, problem: fmt.Sprintf("go list -deps gave no answer for %s (logs/%s)", importPath, r.logName(l.build.logPrefix(), l.mod, "err"))}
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

// readByNoBuild reports whether a Go file of the head tree has the build constraint ignore alone.
// A file it cannot read or parse is kept, so the step that reads it reports why.
func (r *runner) readByNoBuild(file string) bool {
	parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(r.headTree, filepath.FromSlash(file)), nil, parser.PackageClauseOnly|parser.ParseComments)
	return err == nil && buildConstraint(parsed) == "ignore"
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

// changedFuncs names the functions and methods of a changed non-test Go file whose declaration
// the head added or whose text differs from the base's file at old ("" for an added file).
func (r *runner) changedFuncs(file, old string) (map[string]string, error) {
	head, err := funcTexts(filepath.Join(r.headTree, filepath.FromSlash(file)))
	if err != nil {
		return nil, err
	}
	base := map[string]string{}
	if old != "" {
		base, err = funcTexts(filepath.Join(r.baseTree, filepath.FromSlash(old)))
		if err != nil {
			return nil, fmt.Errorf("the base's %s: %w", old, err)
		}
	}
	changed := map[string]string{}
	for key, text := range head {
		if base[key] != text {
			changed[key] = file
		}
	}
	return changed, nil
}

func funcTexts(file string) (map[string]string, error) {
	src, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	texts := map[string]string{}
	for _, declared := range parsed.Decls {
		if fn, ok := declared.(*ast.FuncDecl); ok {
			texts[funcKey(fn)] = string(src[fset.Position(fn.Pos()).Offset:fset.Position(fn.End()).Offset])
		}
	}
	return texts, nil
}

// changedLits names, by line and column, each function literal of a changed Go file that matches
// no base literal. A literal matches an unused literal of identical text in its declaration's base
// version, and each base literal matches once, so the order of the literals counts for nothing
// and a change elsewhere in the declaration alters none of them. A file that does not parse names
// none: its functions' change is a finding of changedFuncs.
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
					var names []string
					for _, name := range vs.Names {
						names = append(names, name.Name)
					}
					collect("var "+strings.Join(names, ","), vs)
				}
			}
		}
	}
	return out
}
