//go:build ignore

package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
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

func isTest(fn *ast.FuncDecl) bool {
	return fn.Recv == nil && testName(fn.Name.Name, "Test") && !setupMain(fn) && fn.Type.Params != nil && len(fn.Type.Params.List) == 1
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

func (r *runner) testInventory(changes []change) []testEntry {
	r.altered = map[string]map[string]bool{}
	r.alteredSpecs, r.alteredLits = map[string]map[string]bool{}, map[string]map[string]bool{}
	r.changedPkgs, r.changedTests = map[string]bool{}, map[string]bool{}
	r.diffPaths = map[string]bool{}
	changed := func(file string) {
		if strings.HasSuffix(file, "_test.go") {
			r.changedTests[path.Dir(file)] = true
		} else {
			r.changedPkgs[path.Dir(file)] = true
		}
	}
	headDirs := map[string]bool{}
	var headChanged []string
	for _, c := range changes {
		r.diffPaths[c.path] = true
		if c.old != "" {
			r.diffPaths[c.old] = true
		}
		if old := c.old; c.status[0] == 'D' || c.status[0] == 'R' {
			if c.status[0] == 'D' {
				old = c.path
			}
			if path.Ext(old) == ".go" && !noBuild(r.baseTree, old) {
				changed(old)
			}
		}
		if c.status[0] == 'M' && path.Ext(c.path) == ".go" && noBuild(r.headTree, c.path) && !noBuild(r.baseTree, c.path) {
			changed(c.path)
		}
		if c.status[0] == 'D' || path.Ext(c.path) != ".go" || noBuild(r.headTree, c.path) {
			continue
		}
		changed(c.path)
		headDirs[path.Dir(c.path)] = true
		headChanged = append(headChanged, c.path)
	}
	r.compareDecls(headChanged)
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
	r.declared = fileBuilds
	var entries []testEntry
	for _, mod := range r.tree.modules {
		builds := slices.SortedFunc(maps.Keys(fileBuilds[mod]), func(a, b goBuild) int { return strings.Compare(a.String(), b.String()) })
		roots, _ := r.linking(mod, goBuild{}, "rdeps", "./...")
		selected := maps.Clone(roots)
		maps.Copy(roots, changedRoots[mod])
		excluded := map[goBuild]map[string]bool{}
		for _, build := range builds {
			var picked map[string]string
			picked, excluded[build] = r.linking(mod, build, "rdeps", "./...")
			maps.Copy(selected, picked)
		}
		if len(roots) > 0 {
			l := r.list(mod, goBuild{}, "deps", slices.Sorted(maps.Values(roots)))
			for _, dir := range slices.Sorted(maps.Keys(roots)) {
				l.leftOut(dir, roots[dir])
			}
			entries = append(entries, r.inventoryOf(l, roots, nil)...)
		}
		extended := map[goBuild]*extendedRoots{}
		for _, build := range builds {
			dirRoots := map[string]string{}
			only := map[string]bool{}
			for dir, files := range fileBuilds[mod][build] {
				if _, ok := selected[dir]; !ok && !extensible(fileBuilds[mod], build, dir) {
					continue
				}
				dirRoots[dir] = importPathOf(mod, dir)
				for _, file := range files {
					only[file] = true
				}
			}
			if len(dirRoots) == 0 {
				continue
			}
			extra := r.list(mod, build, "deps", slices.Sorted(maps.Values(dirRoots)))
			r.extend(extra, dirRoots, only, selected, excluded[build], extended)
			if len(dirRoots) > 0 {
				entries = append(entries, r.inventoryOf(extra, dirRoots, only)...)
			}
		}
		for _, build := range slices.SortedFunc(maps.Keys(extended), func(a, b goBuild) int { return strings.Compare(a.String(), b.String()) }) {
			entries = append(entries, r.inventoryExtended(mod, build, extended[build], selected)...)
		}
	}
	if os.Getenv("RT_DIAG_PREFIX") != "" {
		daemonDiagnosticFail("daemon-only diagnostic did not encounter %s.test; no architecture result", daemonDiagnosticImport)
	}
	slices.SortFunc(entries, func(a, b testEntry) int {
		if n := strings.Compare(a.File, b.File); n != 0 {
			return n
		}
		return a.Line - b.Line
	})
	return entries
}

func noBuild(tree, file string) bool {
	parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(tree, filepath.FromSlash(file)), nil, parser.PackageClauseOnly|parser.ParseComments)
	return err == nil && buildConstraint(parsed) == "ignore"
}

func importPathOf(mod module, dir string) string {
	switch {
	case dir == mod.dir:
		return mod.path
	case mod.dir == ".":
		return path.Join(mod.path, dir)
	}
	return path.Join(mod.path, strings.TrimPrefix(dir, mod.dir+"/"))
}

type testFile struct {
	dir, importPath string
	pkg             *typedPkg
	file            *ast.File
}

type declaration struct {
	files    map[string][]string
	origins  map[goBuild]bool
	bringers []string
}

func (r *runner) declaringFiles(l *listing, roots map[string]string) declaration {
	d := declaration{files: r.declared[l.mod][l.build], origins: map[goBuild]bool{}}
	if d.files != nil {
		d.origins[l.build] = true
	}
	from := r.extendedFrom[l.mod][l.build]
	if len(from) == 0 {
		return d
	}
	merged := maps.Clone(d.files)
	if merged == nil {
		merged = map[string][]string{}
	}
	for dir, exts := range from {
		if _, ok := roots[dir]; !ok {
			continue
		}
		for _, ext := range exts {
			merged[dir] = append(merged[dir], r.declared[l.mod][ext.from][dir]...)
			d.origins[ext.from] = true
			d.bringers = append(d.bringers, ext.bringers...)
		}
	}
	if len(merged) == 0 {
		return declaration{origins: d.origins}
	}
	slices.Sort(d.bringers)
	d.files, d.bringers = merged, slices.Compact(d.bringers)
	return d
}

func (r *runner) inventoryOf(l *listing, roots map[string]string, only map[string]bool) []testEntry {
	if l.unlisted {
		l.reportUndeclared()
		return nil
	}
	rootIDs := map[string]bool{}
	for _, importPath := range roots {
		rootIDs[importPath] = true
	}
	decl := r.declaringFiles(l, roots)
	problems := l.listProblems(rootIDs)
	if decl.files == nil {
		l.report(problems)
	}
	logicRoots := map[string]string{}
	for dir, importPath := range roots {
		if r.wanted != nil || len(r.changedLinks(l, l.pkgs[importPath+".test"])) > 0 {
			logicRoots[dir] = importPath
		}
	}
	missing := map[string]string{}
	for dir, importPath := range logicRoots {
		if _, ok := r.logic[dir]; !ok {
			missing[dir] = importPath
		}
	}
	if len(missing) > 0 {
		logs := strings.Replace(l.logs, "go-list-deps-", "go-list-logic-", 1)
		r.readLogicPackages(r.logicListing(l.mod, slices.Sorted(maps.Values(missing)), logs), missing)
	}
	for _, dir := range slices.Sorted(maps.Keys(logicRoots)) {
		if info := r.logic[dir]; info.problem != "" {
			l.incomplete("%s: its default-build logic status cannot be read: %s", logicRoots[dir], info.problem)
		}
	}
	started := time.Now()
	activity := r.activity("typecheck", l.where(), len(roots))
	checked := 0
	var files []testFile
	seen := map[string]bool{}
	for _, dir := range slices.Sorted(maps.Keys(roots)) {
		importPath := roots[dir]
		for _, id := range testVariants(importPath) {
			if _, ok := l.pkgs[id]; !ok {
				continue
			}
			t := l.check(id)
			for _, f := range t.files {
				name := r.fset.PositionFor(f.Package, false).Filename
				if !strings.HasSuffix(name, "_test.go") || (only != nil && !only[name]) {
					continue
				}
				seen[name] = true
				files = append(files, testFile{dir, importPath, t, f})
			}
			for _, name := range t.unparsed {
				seen[name] = true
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
	r.progress("type check %s: %s in %s", l.where(), count(len(l.typed), "repository package", "repository packages"), r.lap("type check", started))
	activity.end()
	if decl.files != nil {
		if r.incompleteAtBase(l, rootIDs, decl, problems) {
			return nil
		}
		l.report(problems)
	}
	l.reportUndeclared()
	l.reportTypeErrors(rootIDs)
	started = time.Now()
	building := r.activity("ssa", l.where(), 0)
	p := newProgram(l)
	building.end()
	p.markAltered(r.altered, r.alteredSpecs, r.alteredLits)
	r.progress("ssa %s: %s of %s in %s", l.where(), count(len(p.bodies), "body", "bodies"), count(len(p.pkgs), "repository package", "repository packages"), r.lap("ssa", started))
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

func (r *runner) inventoryBinary(l *listing, p *program, files []testFile) []testEntry {
	importPath := files[0].importPath
	var diagnostic *daemonHeapProbe
	if os.Getenv("RT_DIAG_PREFIX") != "" {
		if importPath != daemonDiagnosticImport {
			return nil
		}
		diagnostic = newDaemonHeapProbe(r)
		daemonDiagnostic = diagnostic
		defer func() { daemonDiagnostic = nil }()
		defer diagnostic.finish()
		r.progress("daemon-only heap diagnostic; analysis selection within this binary is unchanged; forced GC/profile/checkpoint timing is not benchmark time; no architecture result will be produced")
	}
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
			if diagnostic != nil {
				daemonDiagnosticFail("daemon test binary links no changed package in the supplied range; no architecture result")
			}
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
			if diagnostic != nil {
				diagnostic.owner("daemon_entry_program", "daemon-entry caches before newBinary; preceding binary analyses skipped; existing locks only", daemonProgramCounts(p))
				diagnostic.snapshot("before-newBinary", 0, nil)
			}
			b = p.newBinary(importPath, links)
			b.diagnostic = diagnostic
			if diagnostic != nil {
				diagnostic.captureBinary(b, "after-binary-fixpoint-candidateState")
				diagnostic.snapshot("after-binary-fixpoint-candidateState", 0, b)
			}
			activity.end()
			none := b.noCallee()
			r.noCallee += none
			r.progress("binary %s: its fixpoint from %s reaches %s in %s; %s reach no callee", name, count(b.roots, "root", "roots"), count(len(b.state.order), "body", "bodies"), r.lap("fixpoint", started), count(none, "call", "calls"))
		}
	}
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
	var walks, fixpoints time.Duration
	shared := r.wanted != nil && r.wanted[bin]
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
			at := r.fset.PositionFor(fn.Pos(), false)
			pkgPath, _, _ := strings.Cut(tf.pkg.id, " ")
			key := testKey{pkg: pkgPath, build: l.build, name: fn.Name.Name}
			if r.wanted != nil && !r.wanted[key.unit()] {
				continue
			}
			reads = append(reads, walkedTest{entry: testEntry{
				Package:        tf.dir,
				File:           at.Filename,
				Name:           fn.Name.Name,
				Line:           at.Line,
				Constraint:     buildConstraint(tf.file),
				Build:          l.build.String(),
				Selected:       []string{selected},
				LogicPackage:   info.logic,
				BoundaryImport: info.boundary,
			}, key: key, file: at.Filename, dir: tf.dir, info: info, node: node})
		}
	}
	walked := len(reads)
	if walked > 0 {
		solve()
		started := time.Now()
		walk := r.activity("walk", unit, walked)
		parallel(walked, walk, func() []bool { return make([]bool, p.funcs+1) }, func(_, i int, marks []bool) {
			t := &reads[i]
			found, bodies := b.walk(t.node, marks)
			t.entry.Helpers = sortedKeys(found.helpers)
			logicNATS := t.info.logic && linksNATS
			t.entry.setEvidence(found, logicNATS)
			t.groups = t.entry.evidence(t.info, found)
			t.refine = b.refines(found, len(t.groups) > 0, bodies, logicNATS)
			if t.refine {
				t.groups = nil
			}
		})
		walks = time.Since(started)
	}
	if diagnostic != nil && b != nil {
		c := map[string]uint64{"walked_tests": uint64(len(reads))}
		for i := range reads {
			if reads[i].refine {
				c["refined_tests"]++
			}
			for key, value := range daemonEvidenceCounts(&reads[i].entry) {
				c[key] += value
				if reads[i].refine {
					c["refined_"+key] += value
				}
			}
		}
		diagnostic.provisional(c)
		diagnostic.boundary("after-walks", b)
	}
	var refine []int
	for i := range reads {
		if reads[i].refine {
			refine = append(refine, i)
		}
	}
	if len(refine) > 0 {
		started := time.Now()
		b.prepareTestFixpoints()
		nodes := make([]*funcNode, len(refine))
		for i, at := range refine {
			nodes[i] = reads[at].node
		}
		order := b.layer(nodes)
		activity := r.activity("refinement", unit, len(order))
		if diagnostic != nil {
			diagnostic.total = len(order)
			diagnostic.captureBinary(b, "before-refinement-workers")
			diagnostic.snapshot("before-refinement-workers", 0, b)
			diagnostic.start(b)
		}
		parallel(len(order), activity, func() struct{} { return struct{}{} }, func(worker, i int, _ struct{}) {
			t := &reads[refine[order[i]]]
			began := time.Now()
			r.progress("per-test fixpoint start worker=%d binary=%s test=%s", worker, name, t.key.name)
			found := b.testFixpoint(t.node)
			t.entry.setEvidence(found, t.info.logic && linksNATS)
			t.groups = t.entry.evidence(t.info, found)
			r.progress("per-test fixpoint end worker=%d binary=%s test=%s elapsed=%s", worker, name, t.key.name, seconds(time.Since(began)))
			if diagnostic != nil {
				diagnostic.complete(b)
			}
		})
		if diagnostic != nil {
			diagnostic.finish()
		}
		if summary := b.layerSummary(len(refine)); summary != "" {
			r.progress("binary %s: %s", name, summary)
		}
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
		r.progress("binary %s: %s walked in %s, %d selected, %s in %s, body reads taken from the seed %d, made in the tests %d", name, count(walked, "test", "tests"), seconds(walks), len(entries), count(len(refine), "per-test fixpoint", "per-test fixpoints"), seconds(fixpoints), b.reused.Load(), b.reread.Load())
	}
	if diagnostic != nil {
		if b != nil {
			diagnostic.captureBinary(b, "end")
		}
		diagnostic.snapshot("end", diagnostic.completed.Load(), b)
		diagnostic.finish()
		r.progress("daemon-only heap diagnostic finished %d/%d refinements; exit=3; intentionally no full architecture result", diagnostic.completed.Load(), diagnostic.total)
		os.Exit(3)
	}
	return entries
}

func parallel[S any](n int, activity *activity, scratch func() S, work func(worker, i int, s S)) {
	var next, done atomic.Int64
	var wg sync.WaitGroup
	var failed sync.Mutex
	var first runnerDefect
	for worker := range min(runtime.GOMAXPROCS(0), n) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := scratch()
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				guard(func(d runnerDefect) {
					failed.Lock()
					if first == "" {
						first = d
					}
					failed.Unlock()
				}, func() { work(worker, i, s) })
				activity.advance(int(done.Add(1)))
			}
		}()
	}
	wg.Wait()
	activity.end()
	if first != "" {
		panic(first)
	}
}

func (r *runner) changedLinks(l *listing, main *listedPkg) []string {
	if main == nil {
		return nil
	}
	return r.changedIn(main, func(id string) (string, bool) { return l.repoDir(l.pkgs[id]) })
}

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

type evidenceGroup struct {
	row    string
	items  []string
	ev     map[string]*evidenceOf
	always string
	render func(items []string) []string
	line   func(items []string) string
}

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
	if len(found.defect) > 0 {
		out = append(out, each("clock", sortedKeys(found.defect), "unresolved", where+": the clock row cannot judge what a call reaches, since a callee is "+bodylessReason+": "))
	}
	return out
}

type logicInfo struct {
	logic    bool
	boundary []string
	problem  string
}

func (r *runner) logicListing(mod module, importPaths []string, logs string) *listing {
	started := time.Now()
	l := &listing{r: r, mod: mod, logs: logs, pkgs: map[string]*listedPkg{}}
	args := append([]string{"list", "-e", "-deps", "-json=ImportPath,Dir,Standard,GoFiles,CgoFiles,Imports,Error,DepsErrors,Incomplete"}, importPaths...)
	stdout, exit := r.runLogged(mod, l.logs, []string{r.goWork(mod)}, "go", args)
	if exit != 0 {
		l.incomplete("go list -deps, which reads the logic packages, exited %d (logs/%s)", exit, r.logName(l.logs, mod, "err"))
	}
	if err := readListed(stdout, func(pkg *listedPkg) { l.pkgs[pkg.ImportPath] = pkg }); err != nil {
		l.incomplete("go list wrote output that is no JSON stream (logs/%s): %v", r.logName(l.logs, mod, "out"), err)
	}
	if len(l.pkgs) == 0 {
		l.incomplete("go list wrote no package stream (logs/%s)", r.logName(l.logs, mod, "out"))
	}
	r.progress("logic listing %s: %s in %s", l.where(), count(len(l.pkgs), "package", "packages"), r.lap("listing", started))
	return l
}

func (r *runner) readLogicPackages(l *listing, roots map[string]string) {
	streamProblem := l.problem
	problemOf := func(importPath string, pkg *listedPkg) string {
		switch {
		case pkg == nil:
			return fmt.Sprintf("go list -deps gave no answer for %s (logs/%s)", importPath, r.logName(l.logs, l.mod, "err"))
		case pkg.Error != nil:
			return fmt.Sprintf("go list -deps: %s: %s", importPath, pkg.Error.Err)
		case len(pkg.DepsErrors) > 0:
			var problems []string
			for _, dep := range pkg.DepsErrors {
				problems = append(problems, dep.Err)
			}
			return fmt.Sprintf("go list -deps: a dependency of %s: %s", importPath, strings.Join(problems, "; "))
		case pkg.Incomplete:
			return fmt.Sprintf("go list -deps: %s: its dependency listing is incomplete", importPath)
		case !pkg.Standard && pkg.Dir == "":
			return fmt.Sprintf("go list -deps: %s: it has no source directory", importPath)
		}
		return ""
	}
	type logicReach struct{ via, problem string }
	reached := map[string]logicReach{}
	visiting := map[string]bool{}
	var natsVia func(importPath string) logicReach
	natsVia = func(importPath string) logicReach {
		if importPath == "C" {
			return logicReach{}
		}
		if found, ok := reached[importPath]; ok {
			return found
		}
		if visiting[importPath] {
			return logicReach{problem: "go list -deps: import cycle not allowed through " + importPath}
		}
		pkg := l.pkgs[importPath]
		found := logicReach{problem: problemOf(importPath, pkg)}
		if found.problem == "" {
			switch {
			case strings.HasPrefix(importPath, "github.com/nats-io/"):
				found.via = importPath
			default:
				if _, inRepository := l.repoDir(pkg); inRepository {
					visiting[importPath] = true
					for _, imported := range pkg.Imports {
						next := natsVia(imported)
						if next.problem != "" {
							found.problem = next.problem
							break
						}
						if found.via == "" {
							found.via = next.via
						}
					}
					delete(visiting, importPath)
				}
			}
		}
		reached[importPath] = found
		return found
	}
	for _, dir := range slices.Sorted(maps.Keys(roots)) {
		importPath := roots[dir]
		pkg := l.pkgs[importPath]
		info := logicInfo{boundary: []string{}, problem: streamProblem}
		if info.problem == "" {
			noFiles := pkg != nil && pkg.Dir != "" && len(pkg.GoFiles)+len(pkg.CgoFiles) == 0 && len(pkg.DepsErrors) == 0 &&
				(pkg.Error == nil && !pkg.Incomplete || pkg.Error != nil && strings.HasPrefix(pkg.Error.Err, "build constraints exclude all Go files"))
			switch {
			case noFiles:
				info.boundary = []string{"(no non-test Go file)"}
			default:
				info.problem = problemOf(importPath, pkg)
				if info.problem != "" {
					break
				}
				for _, imported := range slices.Sorted(slices.Values(pkg.Imports)) {
					found := natsVia(imported)
					if found.problem != "" {
						info.problem = found.problem
						break
					}
					switch {
					case found.via == imported:
						info.boundary = append(info.boundary, imported)
					case found.via != "":
						info.boundary = append(info.boundary, imported+" (reaches "+found.via+")")
					}
				}
				info.logic = info.problem == "" && len(info.boundary) == 0
			}
		}
		if info.problem != "" {
			info.problem = strings.Join(strings.Fields(strings.ReplaceAll(info.problem, r.headTree, r.treeMark)), " ")
		}
		r.logic[dir] = info
	}
}

func (r *runner) compareDecls(files []string) {
	byDir := map[string]map[string]bool{}
	for _, file := range files {
		dir := path.Dir(file)
		if byDir[dir] == nil {
			byDir[dir] = map[string]bool{}
		}
		byDir[dir][file] = true
	}
	for _, dir := range slices.Sorted(maps.Keys(byDir)) {
		r.compareDir(dir, byDir[dir])
	}
}

type fileTexts struct {
	pkg         string
	decls, lits map[string][]litText
}

func (r *runner) compareDir(dir string, changed map[string]bool) {
	base := map[string]*matcher{}
	var baseErr error
	for _, file := range goFiles(r.baseTree, dir) {
		texts, err := readTexts(r.baseTree, file)
		if err != nil {
			if baseErr == nil {
				baseErr = fmt.Errorf("the base's %s: %w", file, err)
			}
			continue
		}
		m := base[texts.pkg]
		if m == nil {
			m = &matcher{decls: map[string]map[string]int{}, lits: map[string]map[string]int{}}
			base[texts.pkg] = m
		}
		m.add(texts)
	}
	head := goFiles(r.headTree, dir)
	slices.SortStableFunc(head, func(a, b string) int {
		switch {
		case changed[a] == changed[b]:
			return 0
		case changed[a]:
			return 1
		}
		return -1
	})
	for _, file := range head {
		texts, err := readTexts(r.headTree, file)
		if err == nil && changed[file] {
			err = baseErr
		}
		if err != nil && changed[file] && !strings.HasSuffix(file, "_test.go") {
			r.finding("boundary", "%s: cannot tell which of its functions changed: %v", file, err)
			r.finding("clock", "%s: cannot tell which of its functions changed: %v", file, err)
		}
		if texts == nil {
			continue
		}
		m := base[texts.pkg]
		if m == nil {
			m = &matcher{decls: map[string]map[string]int{}, lits: map[string]map[string]int{}}
			base[texts.pkg] = m
		}
		funcs, specs, lits := m.take(texts)
		if changed[file] {
			r.altered[file], r.alteredSpecs[file], r.alteredLits[file] = funcs, specs, lits
		}
	}
}

type matcher struct {
	decls, lits map[string]map[string]int
}

func (m *matcher) add(texts *fileTexts) {
	for _, set := range []struct {
		from map[string][]litText
		to   map[string]map[string]int
	}{{texts.decls, m.decls}, {texts.lits, m.lits}} {
		for key, list := range set.from {
			if set.to[key] == nil {
				set.to[key] = map[string]int{}
			}
			for _, l := range list {
				set.to[key][l.text]++
			}
		}
	}
}

func (m *matcher) take(texts *fileTexts) (funcs, specs, lits map[string]bool) {
	funcs, specs, lits = map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(texts.decls)) {
		for _, d := range texts.decls[key] {
			switch {
			case m.decls[key][d.text] > 0:
				m.decls[key][d.text]--
			case strings.HasPrefix(key, "var "):
				specs[d.at] = true
			default:
				funcs[d.at] = true
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(texts.lits)) {
		for _, l := range texts.lits[key] {
			if m.lits[key][l.text] > 0 {
				m.lits[key][l.text]--
			} else {
				lits[l.at] = true
			}
		}
	}
	return funcs, specs, lits
}

func goFiles(tree, dir string) []string {
	entries, err := os.ReadDir(filepath.Join(tree, filepath.FromSlash(dir)))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		file := path.Join(dir, e.Name())
		if e.Type().IsRegular() && path.Ext(e.Name()) == ".go" && !noBuild(tree, file) {
			out = append(out, file)
		}
	}
	return out
}

func readTexts(tree, file string) (*fileTexts, error) {
	src, err := os.ReadFile(filepath.Join(tree, filepath.FromSlash(file)))
	if err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		return nil, err
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	out := &fileTexts{pkg: parsed.Name.Name, decls: map[string][]litText{}, lits: map[string][]litText{}}
	text := func(n ast.Node) litText {
		at := fset.PositionFor(n.Pos(), false)
		return litText{fmt.Sprintf("%d:%d", at.Line, at.Column), string(src[at.Offset:fset.Position(n.End()).Offset])}
	}
	collect := func(key string, n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			if lit, ok := n.(*ast.FuncLit); ok {
				out.lits[key] = append(out.lits[key], text(lit))
			}
			return true
		})
	}
	for _, declared := range parsed.Decls {
		switch d := declared.(type) {
		case *ast.FuncDecl:
			out.decls[funcKey(d)] = append(out.decls[funcKey(d)], text(d))
			collect(funcKey(d), d)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				if d.Tok == token.VAR {
					out.decls[specKey(vs)] = append(out.decls[specKey(vs)], text(vs))
				}
				collect(specKey(vs), vs)
			}
		}
	}
	return out, nil
}

func specKey(vs *ast.ValueSpec) string {
	var names []string
	for _, name := range vs.Names {
		names = append(names, name.Name)
	}
	return "var " + strings.Join(names, ",")
}

type litText struct {
	at, text string
}
