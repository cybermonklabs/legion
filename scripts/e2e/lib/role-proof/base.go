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

// testKey is a test's identity across the head and the base: its package's import path, with
// _test for an external test package, the build it is read in, and its name. A test the range
// adds, renames or moves to another package has no base evidence.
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

// unit names a test as what a run reads and keys evidence by.
func (k testKey) unit() string { return "test " + k.String() }

// binaryUnit names a test binary, by its package's import path and its build, as what a run reads
// and keys evidence by.
func binaryUnit(importPath string, build goBuild) string {
	if b := build.String(); b != "" {
		return "binary " + importPath + ".test (" + b + ")"
	}
	return "binary " + importPath + ".test"
}

// testRecord is the boundary and clock evidence of one test, or of one binary's shared bodies
// with no test: the test, its binary's unit and its package's import path, the test's file and
// its package's directory in the head tree, and its groups.
type testRecord struct {
	key       testKey
	bin       string
	pkg       string
	file, dir string
	groups    []evidenceGroup
}

// unitOf is the unit a key of the record's evidence is keyed by: the test where the test's own
// reach holds the piece, and the binary otherwise.
func (rec testRecord) unitOf(k evidenceKey) string {
	if k.own {
		return rec.key.unit()
	}
	return rec.bin
}

// holdsShared reports whether a piece of the record's evidence lies outside the test's own reach.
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

// keyString is the text one key counts under: its row, its unit, and the rest of the key, none of
// which holds a position.
func keyString(row, unit string, k evidenceKey) string {
	return strings.Join([]string{row, unit, k.holder, k.bubble, k.callee, k.reason}, "\x1f")
}

// describeKey writes a key as a finding names it.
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

// occurrences adds each occurrence of each key of the records' evidence to occ, by key string.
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

// judgeTests gives the boundary and clock rows the evidence of each test the head's inventory
// recorded. The occurrences of a test's key are counted in that test's evidence, at the head and
// at the base. Those of a binary's key are counted at each end over that binary's own shared
// bodies, its TestMain and initializers, alone.
// A piece one of whose keys the base did not read, or holds no occurrence of, is new and fails as
// before. Each other key of a piece fails, on one line with its pieces, where the head holds more
// of its occurrences than the base, or where its piece or group says why it fails whatever the
// base holds; it is listed as pre-existing otherwise, with its counts. Where the base cannot be
// read at all, every piece is new.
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
						why[ks] = cmp.Or(g.always, e.always)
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

// binRef is a test binary the base pass reads the shared bodies of.
type binRef struct {
	importPath string
	build      goBuild
}

// basePass answers, for each test and binary the head recorded evidence of that the base was read
// for, the occurrences of each key the base holds there, and whether the base could be read at
// all. It reads each such test at the base as the head's inventory read it, keeping the test's own
// keys, and the shared bodies, its TestMain and initializers, of the binary of each such test
// whose evidence holds a key of the binary, keeping every key: the same listings, type checks,
// binary fixpoints, walks and per-test fixpoints, by a runner of its own over the base's tree,
// whose logs are named base-<step>. A test or a package the base does not hold holds no evidence
// there. A module and build whose base listing fails gives no base findings: each of its tests
// and binaries is left unread, so every head finding of it fails, and each row it has findings
// in gets one finding that says why. So does a test or a package the base holds that the pass
// reads nothing of. A base tree that holds no forced-order-prepare.sh is given a copy of the
// head's first, beside the base's own hooked patches, since a base can predate the script. With
// -base-cache, the answers are kept for each base, inventory program and the prepare script the
// base's odatrace build runs, and a later run on the same base reads only what no earlier run
// read.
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
	// missed fails closed where the base holds a test or a package the base pass reads nothing of:
	// its evidence there is not known to be none, so it is left unread and every head finding of
	// it fails.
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

// whereOf names the module and build of a record's test in the head tree, as a listing's
// findings do.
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

// baseModule is a module and build of the base that the base pass reads a test or a binary from,
// and the tree it reads it from: the base commit's root tree, since a module's go.mod or the
// go.work can make it read others, as the daemon's go.mod replaces ../envoy.
type baseModule struct {
	Module string `json:"module"`
	Build  string `json:"build"`
	Tree   string `json:"tree"`
}

// recordBaseModules records, from the base runner's tree, the module and build each test and
// binary the head recorded evidence of is read from at the base, for each whose package the base
// holds.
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

// keep adds to what the unit read holds the occurrences of each key of a record the base read that
// is the unit's: a test's own keys, and every key of a binary's shared bodies.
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

// baseCacheFile is the file -base-cache keeps the base's evidence in, for the base's tree, this
// inventory program and the forced-order-prepare.sh that prepares the base's odatrace build, the
// base's own or the copy of the head's, or "" where there is none.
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
	return filepath.Join(r.baseCache, r.baseTreeID+"-"+hex.EncodeToString(sum.Sum(nil))[:16]+".json")
}

// placePrepareScript copies the head's forced-order-prepare.sh into the base's tree where the base
// holds none, so the base's odatrace build is prepared by the script beside the base's own hooked
// patches, which the script reads from its own directory.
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

// hashFile adds a file's bytes to a hash, and reports whether it read them all.
func hashFile(sum io.Writer, file string) bool {
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	_, err = io.Copy(sum, f)
	return err == nil
}

// writeCache writes the base's evidence whole, so a reader never meets half of it.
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

// namedInventory reads each test it is given, which the runner's tree declares, and the shared
// bodies of each binary it is given: for each module, the logic status of each of their
// directories from the default build, as the head reads it, and a listing of each build a test or
// a binary is read in.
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
	for _, mod := range slices.SortedFunc(maps.Keys(roots), func(a, b module) int { return strings.Compare(a.dir, b.dir) }) {
		r.readLogicPackages(r.logicListing(mod, slices.Sorted(maps.Values(roots[mod])), goBuild{}.logPrefix("logic")), roots[mod])
		for _, build := range slices.SortedFunc(maps.Keys(builds[mod]), func(a, b goBuild) int { return strings.Compare(a.String(), b.String()) }) {
			r.inventoryOf(r.list(mod, build, "deps", slices.Sorted(maps.Values(builds[mod][build]))), builds[mod][build], nil)
		}
	}
}

// declaresTest reports whether a _test.go file of the test's package directory in the runner's
// tree declares a test of its name, whatever its build constraint, so a test the tree does not
// hold needs no listing to tell. A file that does not parse may declare it, and its listing says
// why it does not parse.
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

// fileDeclares reports whether a Go file of the runner's tree declares a function of the name,
// with no receiver; one that does not parse may.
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
