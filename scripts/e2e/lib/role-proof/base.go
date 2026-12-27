//go:build ignore

package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type testKey struct {
	pkg, name string
	build     goBuild
}

func (k testKey) String() string {
	if build := k.build.String(); build != "" {
		return k.pkg + " (" + build + ") " + k.name
	}
	return k.pkg + " " + k.name
}

func (k testKey) unit() string { return "test " + k.String() }

func binaryUnit(importPath string, build goBuild) string {
	if b := build.String(); b != "" {
		return "binary " + importPath + ".test (" + b + ")"
	}
	return "binary " + importPath + ".test"
}

type testRecord struct {
	key       testKey
	bin       string
	pkg       string
	file, dir string
	groups    []evidenceGroup
}

func (rec testRecord) unitOf(k evidenceKey) string {
	if k.own {
		return rec.key.unit()
	}
	return rec.bin
}

func (rec testRecord) holdsShared() bool {
	for _, g := range rec.groups {
		for _, e := range g.ev {
			for k := range e.keys {
				if !k.own {
					return true
				}
			}
		}
	}
	return false
}

func keyString(row, unit string, k evidenceKey) string {
	return strings.Join([]string{row, unit, k.holder, k.bubble, k.callee, k.reason}, "\x1f")
}

func describeKey(unit string, k evidenceKey) string {
	text := "key " + k.callee + " in " + k.holder
	if k.bubble != "" {
		text += " in the bubble " + k.bubble
	}
	if k.reason != "" {
		text += ": " + k.reason
	}
	if k.own {
		return text + ", of the test"
	}
	return text + ", of the " + unit
}

func occurrences(occ map[string]map[string]bool, recs []testRecord) {
	for _, rec := range recs {
		for _, g := range rec.groups {
			for _, it := range g.items {
				e := g.ev[it]
				if e == nil {
					continue
				}
				for k, at := range e.keys {
					ks := keyString(g.row, rec.unitOf(k), k)
					if occ[ks] == nil {
						occ[ks] = map[string]bool{}
					}
					maps.Copy(occ[ks], at)
				}
			}
		}
	}
}

func (r *runner) judgeTests() {
	r.basePhases = map[string]time.Duration{}
	if len(r.records) == 0 {
		return
	}
	head := map[string]map[string]bool{}
	occurrences(head, r.records)
	for ks := range head {
		if strings.HasPrefix(strings.Split(ks, "\x1f")[1], "binary ") {
			delete(head, ks)
		}
	}
	occurrences(head, r.shared)
	held, readable := r.basePass()
	r.judgeHeld(head, held, readable)
}

func (r *runner) judgeHeld(head map[string]map[string]bool, held map[string]map[string][]string, readable bool) {
	base := map[string]map[string]bool{}
	for _, keys := range held {
		for ks, at := range keys {
			if base[ks] == nil {
				base[ks] = map[string]bool{}
			}
			for _, a := range at {
				base[ks][a] = true
			}
		}
	}
	for _, rec := range r.records {
		for _, g := range rec.groups {
			var fresh []string
			byKey := map[string][]string{}
			described := map[string]string{}
			why := map[string]string{}
			for _, it := range g.items {
				e := g.ev[it]
				if e == nil || len(e.keys) == 0 {
					fresh = append(fresh, it)
					continue
				}
				isNew := false
				for k := range e.keys {
					unit := rec.unitOf(k)
					ks := keyString(g.row, unit, k)
					if _, read := held[unit]; !readable || !read || len(base[ks]) == 0 {
						isNew = true
						continue
					}
					byKey[ks] = append(byKey[ks], it)
					described[ks] = describeKey(unit, k)
					if why[ks] == "" {
						why[ks] = cmp.Or(g.always, e.always[k])
					}
				}
				if isNew {
					fresh = append(fresh, it)
				}
			}
			if len(fresh) > 0 {
				for _, f := range g.render(fresh) {
					r.finding(g.row, "%s", f)
				}
			}
			for _, ks := range slices.Sorted(maps.Keys(byKey)) {
				line := g.line(byKey[ks])
				counts := fmt.Sprintf("%s: head %d, base %d", described[ks], len(head[ks]), len(base[ks]))
				switch {
				case len(head[ks]) > len(base[ks]):
					r.finding(g.row, "%s (%s)", line, counts)
				case why[ks] != "":
					r.finding(g.row, "%s (%s; it fails whatever the base holds: %s)", line, counts, why[ks])
				default:
					r.preexisting[g.row] = append(r.preexisting[g.row], strings.Join(strings.Fields(line+" ("+counts+")"), " "))
				}
			}
		}
	}
}

type binRef struct {
	importPath string
	build      goBuild
}

func (r *runner) basePass() (map[string]map[string][]string, bool) {
	held := map[string]map[string][]string{}
	r.placePrepareScript()
	cache := r.baseCacheFile()
	if cache != "" {
		if data, err := os.ReadFile(cache); err == nil {
			r.progress("cache hit file=%q", cache)
			if err := json.Unmarshal(data, &held); err != nil {
				r.progress("cache miss file=%q reason=%q", cache, err)
				held = map[string]map[string][]string{}
			}
		} else {
			r.progress("cache miss file=%q reason=%q", cache, err)
		}
	}
	b := newRunner(r.baseTree)
	b.out, b.side, b.logPrefix, b.treeMark = r.out, "base", "base-", "<base>"
	b.wanted, b.failed = map[string]bool{}, map[string]string{}
	var tests []testKey
	bins := map[string]binRef{}
	files := map[testKey]string{}
	dirs := map[string]string{}
	rows := map[string][]string{}
	for _, rec := range r.records {
		files[rec.key], dirs[rec.bin] = rec.file, rec.dir
		for _, g := range rec.groups {
			rows[rec.key.unit()] = append(rows[rec.key.unit()], g.row)
			rows[rec.bin] = append(rows[rec.bin], g.row)
		}
		if _, ok := held[rec.key.unit()]; !ok && !b.wanted[rec.key.unit()] {
			b.wanted[rec.key.unit()] = true
			tests = append(tests, rec.key)
		}
		if _, ok := held[rec.bin]; !ok && rec.holdsShared() {
			b.wanted[rec.bin] = true
			bins[rec.bin] = binRef{rec.pkg, rec.key.build}
		}
	}
	r.progress("cache file=%q held=%d missing=%d", cache, len(held), len(b.wanted))
	defer func() { r.basePhases, r.baseNoCallee = b.phases, b.noCallee }()
	tree, err := indexTree(b.headTree)
	if err != nil {
		r.finding("boundary", "the base's tree cannot be read: %v", err)
		r.finding("clock", "the base's tree cannot be read: %v", err)
		return nil, false
	}
	b.tree = tree
	wheres := map[string]struct{ head, base string }{}
	for _, rec := range r.records {
		dir, ok := b.dirOfImport(rec.pkg)
		if !ok || !b.isDir(dir) {
			continue
		}
		if mod, ok := b.moduleOf(dir); ok {
			where := struct{ head, base string }{r.whereOf(rec), buildWhere(mod, rec.key.build)}
			wheres[rec.key.unit()], wheres[rec.bin] = where, where
		}
	}
	r.recordBaseModules(b)
	if len(b.wanted) == 0 {
		r.progress("base: every test's and binary's base evidence is in %s", cache)
		return held, true
	}
	missed := func(unit, why string) {
		for _, row := range slices.Compact(slices.Sorted(slices.Values(rows[unit]))) {
			r.finding(row, "%s", why)
		}
	}
	var declared []testKey
	for _, key := range tests {
		switch {
		case b.declaresTest(key):
			declared = append(declared, key)
		case b.fileDeclares(files[key], key.name):
			missed(key.unit(), fmt.Sprintf("the base's %s declares %s, but the base pass cannot find its package by its import path", files[key], key))
		default:
			held[key.unit()] = map[string][]string{}
		}
	}
	for unit, bin := range bins {
		if dir, ok := b.dirOfImport(bin.importPath); !ok || !b.isDir(dir) {
			if dirs[unit] != "" && b.isDir(dirs[unit]) {
				missed(unit, fmt.Sprintf("the base holds %s, but the base pass cannot find the package of %s by its import path", dirs[unit], unit))
			} else {
				held[unit] = map[string][]string{}
			}
			delete(bins, unit)
		}
	}
	b.namedInventory(declared, bins)
	for unit := range b.read {
		held[unit] = map[string][]string{}
	}
	for _, rec := range b.records {
		keep(held, rec.key.unit(), rec)
	}
	for _, rec := range b.shared {
		keep(held, rec.bin, rec)
	}
	failedUnit := map[string]bool{}
	for _, unit := range slices.Sorted(maps.Keys(wheres)) {
		if problem := b.failed[wheres[unit].base]; problem != "" {
			failedUnit[unit] = true
			delete(held, unit)
			for _, row := range slices.Compact(slices.Sorted(slices.Values(rows[unit]))) {
				r.finding(row, "every head finding of %s fails, since its base cannot be read: %s", wheres[unit].head, problem)
			}
		}
	}
	blind := false
	if len(b.failed) == 0 {
		for _, name := range rowNames {
			for _, f := range b.findings[name] {
				r.finding(name, "the base's %s", f)
				blind = true
			}
		}
	}
	for _, key := range declared {
		if !b.read[key.unit()] && !failedUnit[key.unit()] {
			missed(key.unit(), fmt.Sprintf("the base pass read no base for %s, which the base's tree declares", key))
		}
	}
	for unit := range bins {
		if !b.read[unit] && !failedUnit[unit] {
			missed(unit, fmt.Sprintf("the base pass read no base for %s, whose package the base's tree holds", unit))
		}
	}
	if !blind && cache != "" {
		if err := writeCache(cache, held); err != nil {
			r.progress("base: the base's evidence could not be kept in %s: %v", cache, err)
		}
	}
	return held, !blind
}

func (r *runner) whereOf(rec testRecord) string {
	where := rec.dir
	if mod, ok := r.moduleOf(rec.dir); ok {
		where = mod.dir
	}
	if b := rec.key.build.String(); b != "" {
		where += " (" + b + ")"
	}
	return where
}

type baseModule struct {
	Module string `json:"module"`
	Build  string `json:"build"`
	Tree   string `json:"tree"`
}

func (r *runner) recordBaseModules(b *runner) {
	seen := map[baseModule]bool{}
	for _, rec := range r.records {
		dir, ok := b.dirOfImport(rec.pkg)
		if !ok || !b.isDir(dir) {
			continue
		}
		if mod, ok := b.moduleOf(dir); ok {
			seen[baseModule{Module: mod.dir, Build: rec.key.build.String(), Tree: r.baseTreeID}] = true
		}
	}
	r.baseModules = slices.SortedFunc(maps.Keys(seen), func(a, b baseModule) int {
		return cmp.Or(strings.Compare(a.Module, b.Module), strings.Compare(a.Build, b.Build))
	})
}

type preexistingBuild struct {
	Module     string      `json:"module"`
	Build      string      `json:"build"`
	Declaring  []string    `json:"declaring_files"`
	HeadErrors []typeError `json:"head_type_errors"`
	BaseErrors []typeError `json:"base_type_errors"`
}

func (r *runner) incompleteAtBase(l *listing, roots map[string]bool, decl declaration, problems []listProblem) bool {
	head := l.typeErrors(roots)
	if len(head) == 0 {
		return false
	}
	found, why := r.preexistingAtBase(l, roots, decl, problems, head)
	if why != "" {
		r.progress("pre-existing incomplete %s: no, %s", l.where(), why)
		return false
	}
	r.preexistingBuilds = append(r.preexistingBuilds, found)
	for _, row := range []string{"boundary", "clock"} {
		r.preexisting[row] = append(r.preexisting[row], fmt.Sprintf("%s: the test inventory is incomplete at the base as at the head, with the same %s, each in a file the default build leaves out, and the range changes no file that declares the build, so none of its tests is judged", l.where(), count(len(head), "type error", "type errors")))
	}
	r.progress("pre-existing incomplete %s: yes, the same %s at the base and the head", l.where(), count(len(head), "type error", "type errors"))
	return true
}

func (r *runner) preexistingAtBase(l *listing, roots map[string]bool, decl declaration, problems []listProblem, head []typeError) (preexistingBuild, string) {
	no := func(format string, args ...any) (preexistingBuild, string) {
		return preexistingBuild{}, fmt.Sprintf(format, args...)
	}
	if l.broken {
		return no("its inventory is incomplete otherwise: %s", l.problem)
	}
	if problem, ok := l.otherProblem(problems); ok {
		return no("its listing fails otherwise: %s", problem)
	}
	var declaring []string
	for _, files := range decl.files {
		declaring = append(declaring, files...)
	}
	slices.Sort(declaring)
	for _, file := range declaring {
		if r.diffPaths[file] {
			return no("the range changes %s, which declares the build", file)
		}
	}
	for _, file := range decl.bringers {
		if r.diffPaths[file] {
			return no("the range changes %s, whose build brings a tag into the build", file)
		}
	}
	files := map[string]bool{}
	for _, e := range head {
		files[e.File] = true
	}
	if why := r.leftOutByDefault(l.mod, files, "the tree"); why != "" {
		return no("%s", why)
	}
	b, err := r.baseComparer()
	if err != nil {
		return no("the base's tree cannot be read: %v", err)
	}
	if !slices.Contains(b.tree.modules, l.mod) {
		return no("the base holds no module %s in %s", l.mod.path, l.mod.dir)
	}
	for _, file := range slices.Sorted(maps.Keys(r.diffPaths)) {
		if mod, build, ok := b.declaredBuild(file); ok && mod == l.mod && decl.origins[build] {
			return no("the range changes %s, which declares the build at the base", file)
		}
	}
	base, problem := b.baseTypeErrors(l.mod, l.build, roots)
	if problem != "" {
		return no("%s", problem)
	}
	if !slices.Equal(head, base) {
		return no("the base's type errors are not the head's: the base has %s, the head %s", count(len(base), "type error", "type errors"), count(len(head), "type error", "type errors"))
	}
	if why := b.leftOutByDefault(l.mod, files, "the base's tree"); why != "" {
		return no("%s", why)
	}
	return preexistingBuild{Module: l.mod.dir, Build: l.build.String(), Declaring: declaring, HeadErrors: head, BaseErrors: base}, ""
}

func (r *runner) leftOutByDefault(mod module, files map[string]bool, tree string) string {
	for _, file := range slices.Sorted(maps.Keys(files)) {
		excluded, problem := r.defaultExcludes(mod, file)
		switch {
		case problem != "":
			return fmt.Sprintf("whether the default build leaves out %q cannot be read: %s", file, problem)
		case !excluded:
			return fmt.Sprintf("%q holds a type error and is no file of %s that the default build leaves out", file, tree)
		}
	}
	return ""
}

func (r *runner) baseTypeErrors(mod module, build goBuild, roots map[string]bool) ([]typeError, string) {
	defer r.dropParsed()
	importPaths := slices.Sorted(maps.Keys(roots))
	bl := r.list(r.listRun(mod, build, "deps", importPaths))
	for _, importPath := range importPaths {
		for _, id := range testVariants(importPath) {
			if bl.pkgs[id] != nil {
				bl.check(id)
			}
		}
	}
	if bl.broken {
		return nil, "its listing at the base fails: " + bl.problem
	}
	if problem, ok := bl.otherProblem(bl.listProblems(roots)); ok {
		return nil, "its listing at the base fails otherwise: " + problem
	}
	return bl.typeErrors(roots), ""
}

func (r *runner) baseComparer() (*runner, error) {
	if r.compareBase != nil {
		return r.compareBase, nil
	}
	tree, err := indexTree(r.baseTree)
	if err != nil {
		return nil, err
	}
	r.placePrepareScript()
	b := newRunner(r.baseTree)
	b.out, b.side, b.logPrefix, b.treeMark, b.tree = r.out, "base", "base-compare-", "<base>", tree
	r.compareBase = b
	return b, nil
}

func keep(held map[string]map[string][]string, unit string, rec testRecord) {
	keys := held[unit]
	if keys == nil {
		return
	}
	occ := map[string]map[string]bool{}
	occurrences(occ, []testRecord{rec})
	for ks, at := range occ {
		if strings.Split(ks, "\x1f")[1] != unit {
			continue
		}
		for _, a := range keys[ks] {
			at[a] = true
		}
		keys[ks] = slices.Sorted(maps.Keys(at))
	}
}

func (r *runner) baseCacheFile() string {
	if r.baseCache == "" {
		return ""
	}
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	sum := sha256.New()
	if !hashFile(sum, self) {
		return ""
	}
	script := filepath.Join(r.baseTree, filepath.FromSlash(prepareScript))
	if _, err := os.Stat(script); err == nil && !hashFile(sum, script) {
		return ""
	}
	sum.Write([]byte(strings.Join(r.goEnv, "\n")))
	return filepath.Join(r.baseCache, r.baseTreeID+"-"+hex.EncodeToString(sum.Sum(nil))[:16]+".json")
}

func (r *runner) placePrepareScript() {
	base := filepath.Join(r.baseTree, filepath.FromSlash(prepareScript))
	if _, err := os.Stat(base); err == nil {
		return
	}
	data, err := os.ReadFile(filepath.Join(r.headTree, filepath.FromSlash(prepareScript)))
	if err != nil {
		return
	}
	err = os.MkdirAll(filepath.Dir(base), 0o755)
	if err == nil {
		err = os.WriteFile(base, data, 0o755)
	}
	if err != nil {
		r.progress("base: the head's forced-order-prepare.sh cannot be copied into the base's tree: %v", err)
	}
}

func hashFile(sum io.Writer, file string) bool {
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	_, err = io.Copy(sum, f)
	return err == nil
}

func writeCache(file string, held map[string]map[string][]string) error {
	data, err := json.MarshalIndent(held, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), filepath.Base(file)+".*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), file)
}

func (r *runner) namedInventory(tests []testKey, bins map[string]binRef) {
	roots := map[module]map[string]string{}
	builds := map[module]map[goBuild]map[string]string{}
	add := func(importPath string, build goBuild) {
		dir, ok := r.dirOfImport(importPath)
		if !ok {
			return
		}
		mod, ok := r.moduleOf(dir)
		if !ok {
			return
		}
		if roots[mod] == nil {
			roots[mod], builds[mod] = map[string]string{}, map[goBuild]map[string]string{}
		}
		if builds[mod][build] == nil {
			builds[mod][build] = map[string]string{}
		}
		roots[mod][dir] = importPathOf(mod, dir)
		builds[mod][build][dir] = roots[mod][dir]
	}
	for _, key := range tests {
		add(strings.TrimSuffix(key.pkg, "_test"), key.build)
	}
	for _, bin := range bins {
		add(bin.importPath, bin.build)
	}
	mods := slices.SortedFunc(maps.Keys(roots), func(a, b module) int { return strings.Compare(a.dir, b.dir) })
	started := time.Now()
	listings := map[module][]*goRun{}
	var ahead []*goRun
	for _, mod := range mods {
		for _, build := range inOrder(builds[mod]) {
			run := r.listRun(mod, build, "deps", slices.Sorted(maps.Values(builds[mod][build])))
			listings[mod] = append(listings[mod], run)
			if run.problem == "" {
				ahead = append(ahead, run)
			}
		}
	}
	r.lap("listing", started)
	defer r.runAhead(ahead, 1)()
	for _, mod := range mods {
		r.readLogicPackages(r.logicListing(mod, slices.Sorted(maps.Values(roots[mod])), goBuild{}.logPrefix("logic")), roots[mod])
		for _, run := range listings[mod] {
			r.inventoryOf(r.list(run), builds[mod][run.build], nil)
		}
	}
}

func (r *runner) declaresTest(key testKey) bool {
	dir, ok := r.dirOfImport(strings.TrimSuffix(key.pkg, "_test"))
	if !ok {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(r.headTree, filepath.FromSlash(dir)))
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), "_test.go") && r.fileDeclares(path.Join(dir, entry.Name()), key.name) {
			return true
		}
	}
	return false
}

func (r *runner) fileDeclares(rel, name string) bool {
	if rel == "" || !r.exists(rel) {
		return false
	}
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(r.headTree, filepath.FromSlash(rel)), nil, parser.SkipObjectResolution)
	if err != nil {
		return true
	}
	for _, declared := range file.Decls {
		if fn, ok := declared.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == name {
			return true
		}
	}
	return false
}
