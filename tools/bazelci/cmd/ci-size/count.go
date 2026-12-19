package main

import (
	"bytes"
	"go/build/constraint"
	"maps"
	"os"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/ciruns"
)

// counter assembles the count: (1) every tracked file under .github/ that is not release code and
// no test runner selects, (2) every file outside .github/ that a pull-request or merge-group step
// runs, (3) code of another repository, which this count cannot read; with each compiled program
// that a step runs counted by its main package and the packages only CI programs import.
type counter struct {
	g                  *ciruns.Graph
	graph              *ruleGraph
	inv                *inventory
	w                  *ciruns.Walk
	prRuns             map[string]string
	release, shared    map[string]string
	unchecked          []string
	rows, notCounted   []row
	counted            map[string]bool
	unresolvedPrograms []string
	extra              []ciruns.Unresolved
	own                testOwn
	stepTestFiles      map[string]bool
	lineCache          map[string]int
}

func (c *counter) lines(f string) int {
	if n, ok := c.lineCache[f]; ok {
		return n
	}
	n := strings.Count(c.g.Text(f), "\n")
	c.lineCache[f] = n
	return n
}

var testKind = regexp.MustCompile(`(\.test\.[a-z]+$)|(_test\.[a-z]+$)|(/testdata/)|(/fixtures?/)`)

func (c *counter) kind(f string) string {
	switch {
	case !strings.HasPrefix(f, ".github/"):
		return "outside"
	case strings.HasPrefix(f, ".github/workflows/"):
		return "workflow"
	case strings.HasPrefix(f, ".github/actions/"):
		return "action"
	case testKind.MatchString(f):
		return "test"
	case strings.HasSuffix(f, ".md"):
		return "notes"
	case hasSuffix(f, ".sh", ".py", ".jq", ".ts", ".js", ".bzl") || path.Base(f) == "BUILD" || path.Base(f) == "BUILD.bazel":
		return "script"
	case strings.HasPrefix(c.g.Text(f), "#!"):
		return "script"
	}
	return "data"
}

func hasSuffix(s string, suffixes ...string) bool {
	for _, x := range suffixes {
		if strings.HasSuffix(s, x) {
			return true
		}
	}
	return false
}

// test says whether a test runner selects f as a test: a _test.go file that a go_test or a harness's
// go test runs, or another file that the inventory, a test rule or a step_test holds.
func (c *counter) test(f string) bool {
	if strings.HasSuffix(f, "_test.go") {
		return c.own.goTests[f]
	}
	return c.inv.test(f) || c.own.files[f] || c.stepTestFiles[f]
}

func (c *counter) add(kind, f, reason string) {
	c.counted[f] = true
	c.rows = append(c.rows, row{kind, c.lines(f), f, reason})
}

func (c *counter) skip(f, label, reason string) {
	n := 0
	if f != "" {
		n = c.lines(f)
	} else {
		f = label
	}
	c.notCounted = append(c.notCounted, row{"not-counted", n, f, reason})
}

func (c *counter) count() error {
	ciruns.Thirds = map[string][]string{}
	for owner, entry := range thirdPartyOwners {
		ciruns.Thirds[owner] = entry.variables
	}
	c.lineCache = map[string]int{}
	c.counted = map[string]bool{}
	g := c.g
	c.w = ciruns.NewWalk(g, nil)
	var roots []string
	for _, wf := range g.Workflows {
		if g.IsPR(wf) {
			roots = append(roots, wf)
		}
	}
	c.prRuns = map[string]string{}
	for _, root := range roots {
		for f, src := range g.Runs(root, nil) {
			if _, ok := c.prRuns[f]; !ok {
				c.prRuns[f] = src
			}
		}
	}
	c.own = c.graph.tests(g)
	var testPrograms map[string]bool
	c.stepTestFiles, testPrograms = c.stepTests()
	c.walkSteps(c.w, func(u ciruns.Use) {
		if why := otherCode(u); why != "" {
			file, _, _ := strings.Cut(u.Where, "#")
			file, _, _ = strings.Cut(file, " step ")
			c.extra = append(c.extra, ciruns.Unresolved{Why: "a step of " + file, Path: u.Ref, Reason: why})
		}
	})
	c.release, c.shared, c.unchecked = releaseCode(g, c.prRuns, c.w.Found)
	// A step that names a test without running it does not make it CI code.
	ran := func(f string) bool {
		_, pr := c.prRuns[f]
		return pr && !c.test(f) || c.w.Found[f] != nil
	}
	for _, f := range g.Files {
		if !strings.HasPrefix(f, ".github/") {
			continue
		}
		if _, rel := c.release[f]; rel {
			continue
		}
		switch {
		case ran(f):
			c.add(c.kind(f), f, "under .github/")
		case c.test(f):
			c.skip(f, "", "test")
		case f == ".github/scripts/with-legion-base.sh":
			c.skip(f, "", "runner")
		default:
			c.add(c.kind(f), f, "under .github/")
		}
	}
	setB := map[string]string{}
	tests := maps.Clone(c.stepTestFiles)
	for f, src := range c.prRuns {
		switch {
		case strings.HasPrefix(f, ".github/") || strings.Contains(f, "/node_modules/") || !c.w.Runnable(f):
		case c.w.Found[f] != nil || !c.w.Selected[f] && !c.test(f):
			setB[f] = "runs <- " + src
		case c.test(f):
			tests[f] = true
		}
	}
	for f, r := range c.w.Found {
		if _, ok := setB[f]; !strings.HasPrefix(f, ".github/") && !ok && g.Tracked[f] {
			if r.Why != "" {
				setB[f] = "entry point <- " + r.Why
			} else {
				setB[f] = r.New
			}
		}
	}
	for f, why := range c.productModules(setB) {
		delete(setB, f)
		c.skip(f, "", "product: "+why)
	}
	for _, f := range sortedMap(setB) {
		c.add("outside", f, setB[f])
	}
	for _, f := range sortedMap(tests) {
		if !c.counted[f] && !strings.HasPrefix(f, ".github/") {
			c.skip(f, "", "test")
		}
	}
	return c.programs(testPrograms)
}

// walkSteps follows, in w, the steps of the workflows that run on pull requests and merge groups
// and of the workflows and actions they run, then each shell file under .github/ that a step runs
// and their text did not reach, but no test: their text only names it, so what it runs is the
// test's.
func (c *counter) walkSteps(w *ciruns.Walk, use func(ciruns.Use)) {
	code := map[string]bool{}
	for _, wf := range c.g.Workflows {
		if c.g.IsPR(wf) {
			code[wf] = true
		}
	}
	action := regexp.MustCompile(`/action\.ya?ml$`)
	for f := range c.prRuns {
		if strings.HasPrefix(f, ".github/workflows/") && hasSuffix(f, ".yaml", ".yml") || action.MatchString(f) {
			code[f] = true
		}
	}
	for _, src := range sortedMap(code) {
		for _, u := range w.Steps(src) {
			use(u)
		}
	}
	for _, f := range sortedMap(c.prRuns) {
		if strings.HasPrefix(f, ".github/") && w.IsShell(f) && !w.Followed(f) && !c.test(f) {
			w.Add(f, "run by a step ("+c.prRuns[f]+")")
		}
	}
}

// invocations walks the steps again and each test target that reaches e2e_data, decided, and gives
// each test-runner invocation they make.
func (c *counter) invocations() []ciruns.Invocation {
	w := ciruns.NewWalk(c.g, nil)
	w.Decide = true
	c.walkSteps(w, func(ciruns.Use) {})
	return append(w.Invocations, c.targetInvocations()...)
}

// stepTests follows each step_test's command by the step rules, each in a walk of its own: its
// files and its programs are a test's.
func (c *counter) stepTests() (map[string]bool, map[string]bool) {
	files, programs := map[string]bool{}, map[string]bool{}
	for _, st := range c.own.stepTests {
		var argv []string
		for _, a := range st.argv {
			if m := rootpath.FindStringSubmatch(a); m != nil {
				programs[relLabel(pkgOf(st.label), m[2])] = true
			}
			argv = append(argv, a)
		}
		if len(argv) > 0 {
			tw := ciruns.NewWalk(c.g, nil)
			tw.Command(argv, strings.Trim(st.dir, "/."), st.env, st.label, "the step_test "+st.label)
			for f := range tw.Found {
				files[f] = true
			}
		}
	}
	return files, programs
}

// programs counts the compiled programs that steps run, through the dump or `go list -deps`.
func (c *counter) programs(testPrograms map[string]bool) error {
	mods := goMods(c.g)
	type resolved struct {
		label string
		p     ciruns.Program
	}
	var byGraph []resolved
	var byList []ciruns.Program
	stepRun := map[string]bool{}
	seen := map[string]bool{}
	for _, p := range c.w.Programs {
		key := p.Kind + "\x00" + p.Target
		if seen[key] {
			continue
		}
		seen[key] = true
		if c.graph != nil {
			if l := c.graph.resolve(c.g, p, mods); l != "" {
				byGraph = append(byGraph, resolved{l, p})
				stepRun[l] = true
				continue
			}
		}
		if p.Kind == "go" {
			byList = append(byList, p)
			continue
		}
		c.unresolvedPrograms = append(c.unresolvedPrograms, label(p.Target)+"\t"+p.Where)
	}
	if c.graph != nil {
		var ci []string
		for l := range stepRun {
			ci = append(ci, l)
		}
		for name, r := range c.graph.rules {
			if r.class == "go_binary" && strings.HasPrefix(fileOf(name), ".github/") {
				ci = append(ci, name)
			}
		}
		sort.Strings(ci)
		only := c.graph.ciOnly(ci, stepRun)
		for _, r := range byGraph {
			files, external := c.graph.programFiles(c.g, r.label, only)
			if len(files) == 0 && len(external) == 0 {
				c.unresolvedPrograms = append(c.unresolvedPrograms, r.label+"\t"+r.p.Where)
				continue
			}
			if len(external) > 0 {
				c.rows = append(c.rows, row{"program", 0, r.label, "external: " + strings.Join(external, " ") + ", run by " + r.p.Where})
				continue
			}
			for _, f := range files {
				if !c.counted[f] {
					c.add("program", f, "program "+r.label+", run by "+r.p.Where)
				}
			}
		}
		for _, name := range sortedMap(testPrograms) {
			if _, ok := c.graph.rules[name]; !ok || stepRun[name] {
				continue
			}
			files, _ := c.graph.programFiles(c.g, name, c.graph.mainPackage(name))
			n := 0
			for _, f := range files {
				n += c.lines(f)
			}
			c.notCounted = append(c.notCounted, row{"not-counted", n, strings.TrimSuffix(name, ":"+path.Base(pkgOf(name))), "test"})
		}
	}
	if len(byList) > 0 {
		return c.goListPrograms(byList, mods)
	}
	return nil
}

// mainPackage gives the go_library rules a go_binary holds in its own package: its main package.
func (rg *ruleGraph) mainPackage(name string) map[string]bool {
	out := map[string]bool{}
	for _, in := range rg.rules[name].inputs {
		if r := rg.rules[in]; r != nil && r.class == "go_library" && pkgOf(in) == pkgOf(name) {
			out[in] = true
		}
	}
	return out
}

// goListPrograms resolves programs with no Bazel target through `go list -deps -json`, with the
// product importers from `go list -deps -json ./...` over each module.
func (c *counter) goListPrograms(progs []ciruns.Program, mods map[string]string) error {
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	tags := gazelleTags(c.g)
	modDir := func(dir string) string {
		best := ""
		for d := range mods {
			if (d == "" || dir == d || strings.HasPrefix(dir, d+"/")) && len(d) > len(best) {
				best = d
			}
		}
		return best
	}
	all := map[string]goListPackage{}
	for _, d := range sortedMap(mods) {
		pkgs, err := goList(root, d, "./...")
		if err != nil {
			return err
		}
		for _, p := range pkgs {
			if inRoot(root, p.Dir) && !p.Standard {
				all[p.ImportPath] = p
			}
		}
	}
	closure := map[string]bool{}
	type prog struct {
		p    ciruns.Program
		deps []string
		main string
	}
	var resolved []prog
	for _, p := range progs {
		dir := p.Target
		if dir == "." {
			dir = ""
		}
		md := modDir(dir)
		rel := strings.TrimPrefix(strings.TrimPrefix(dir, md), "/")
		pattern := "./" + rel
		if rel == "" {
			pattern = "."
		}
		pkgs, err := goList(root, md, pattern)
		if err != nil || len(pkgs) == 0 {
			c.unresolvedPrograms = append(c.unresolvedPrograms, p.Target+"\t"+p.Where)
			continue
		}
		main := pkgs[len(pkgs)-1]
		var deps []string
		for _, q := range pkgs {
			if inRoot(root, q.Dir) && !q.Standard {
				deps = append(deps, q.ImportPath)
				closure[q.ImportPath] = true
				if _, ok := all[q.ImportPath]; !ok {
					all[q.ImportPath] = q
				}
			}
		}
		resolved = append(resolved, prog{p, deps, main.ImportPath})
	}
	for ip, p := range all {
		if p.Name == "main" && strings.HasPrefix(relTo(root, p.Dir), ".github/") {
			for _, q := range append([]string{ip}, p.Deps...) {
				if _, ok := all[q]; ok {
					closure[q] = true
				}
			}
		}
	}
	importers := map[string][]string{}
	for ip, p := range all {
		for _, imp := range p.Imports {
			importers[imp] = append(importers[imp], ip)
		}
	}
	helper := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for ip, p := range all {
			if closure[ip] || helper[ip] || p.Name == "main" {
				continue
			}
			only := true
			for _, by := range importers[ip] {
				if !helper[by] {
					only = false
				}
			}
			if only {
				helper[ip] = true
				changed = true
			}
		}
	}
	product := map[string]bool{}
	var queue []string
	for ip, p := range all {
		if closure[ip] || helper[ip] {
			continue
		}
		for _, imp := range p.Imports {
			if closure[imp] && !product[imp] {
				product[imp] = true
				queue = append(queue, imp)
			}
		}
	}
	for len(queue) > 0 {
		ip := queue[0]
		queue = queue[1:]
		for _, imp := range all[ip].Imports {
			if closure[imp] && !product[imp] {
				product[imp] = true
				queue = append(queue, imp)
			}
		}
	}
	for _, r := range resolved {
		for _, ip := range r.deps {
			if product[ip] && ip != r.main {
				continue
			}
			for _, f := range goListFiles(root, all[ip], tags) {
				if c.g.Tracked[f] && !c.counted[f] {
					c.add("program", f, "program "+r.p.Target+" (go list), run by "+r.p.Where)
				}
			}
		}
	}
	return nil
}

func inRoot(root, dir string) bool {
	return dir == root || strings.HasPrefix(dir, root+string(os.PathSeparator))
}

func relTo(root, dir string) string {
	return strings.TrimPrefix(strings.TrimPrefix(dir, root), "/")
}

var buildTagsLine = regexp.MustCompile(`(?m)^#\s*gazelle:build_tags\s+(\S+)`)

func gazelleTags(g *ciruns.Graph) []string {
	if m := buildTagsLine.FindStringSubmatch(g.Text("BUILD.bazel")); m != nil {
		return strings.Split(m[1], ",")
	}
	return nil
}

var platforms [][2]string

// heldOnSomePlatform reads a file's build constraint as Gazelle does: held when it holds for one
// GOOS and GOARCH pair Go knows, with unix true for the Unix systems, the tree's gazelle build_tags
// true and every other tag false.
func heldOnSomePlatform(file string, tags []string) bool {
	data, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	if platforms == nil {
		out, _ := exec.Command("go", "tool", "dist", "list").Output()
		for _, line := range strings.Fields(string(out)) {
			if goos, goarch, ok := strings.Cut(line, "/"); ok {
				platforms = append(platforms, [2]string{goos, goarch})
			}
		}
	}
	var expr constraint.Expr
	for _, line := range bytes.Split(data, []byte("\n")) {
		text := strings.TrimSpace(string(line))
		if constraint.IsGoBuild(text) {
			expr, _ = constraint.Parse(text)
			break
		}
		if text != "" && !strings.HasPrefix(text, "//") {
			break
		}
	}
	unix := map[string]bool{"aix": true, "android": true, "darwin": true, "dragonfly": true, "freebsd": true, "hurd": true,
		"illumos": true, "ios": true, "linux": true, "netbsd": true, "openbsd": true, "solaris": true}
	base := strings.TrimSuffix(path.Base(file), ".go")
	for _, p := range platforms {
		goos, goarch := p[0], p[1]
		if !nameHolds(base, goos, goarch, platforms) {
			continue
		}
		ok := func(tag string) bool {
			if tag == goos || tag == goarch || tag == "unix" && unix[goos] || tag == "gc" || strings.HasPrefix(tag, "go1.") {
				return true
			}
			for _, t := range tags {
				if t == tag {
					return true
				}
			}
			return false
		}
		if expr == nil || expr.Eval(ok) {
			return true
		}
	}
	return false
}

// nameHolds reads a file name's _GOOS, _GOARCH and _GOOS_GOARCH suffixes.
func nameHolds(base, goos, goarch string, platforms [][2]string) bool {
	parts := strings.Split(base, "_")
	isOS, isArch := map[string]bool{}, map[string]bool{}
	for _, p := range platforms {
		isOS[p[0]], isArch[p[1]] = true, true
	}
	n := len(parts)
	if n >= 3 && isOS[parts[n-2]] && isArch[parts[n-1]] {
		return parts[n-2] == goos && parts[n-1] == goarch
	}
	if n >= 2 && isOS[parts[n-1]] {
		return parts[n-1] == goos
	}
	if n >= 2 && isArch[parts[n-1]] {
		return parts[n-1] == goarch
	}
	return true
}

// productModules gives each module of a Python, JavaScript or TypeScript program's import closure,
// outside .github/ and run by no step itself, that another program imports, with that importer.
// Only the importers that can decide are read: no test, no test-only helper, and no CI program but
// the modules themselves; JavaScript and TypeScript only for a module that is no Python module. A
// test-only helper is a Playwright config or a file that one loads by name, such as a reporter:
// only test runs load it, so its imports keep no module out.
func (c *counter) productModules(setB map[string]string) map[string]string {
	candidates := map[string]bool{}
	scanPy, scanJS := false, false
	for f := range c.w.Imported {
		if _, ok := setB[f]; ok && !strings.HasPrefix(f, ".github/") && c.w.Found[f] != nil && c.w.Found[f].Why == "" {
			candidates[f] = true
			scanPy = scanPy || strings.HasSuffix(f, ".py")
			scanJS = scanJS || !strings.HasSuffix(f, ".py")
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	named := mentions(candidates)
	configs, loads := c.g.TestConfigLoads()
	importers := map[string][]string{}
	var readers, js []string
	for _, f := range c.g.Files {
		if c.inv.test(f) || c.own.files[f] || configs[f] || loads[f] || c.ciProgram(f) && !candidates[f] || strings.Contains(f, "/node_modules/") {
			continue
		}
		readers = append(readers, f)
		if ciruns.IsJS(f) && scanJS {
			js = append(js, f)
		}
	}
	c.g.JSPrefetch(js)
	for _, f := range readers {
		var imports, unread, computed []string
		switch {
		case strings.HasSuffix(f, ".py") && scanPy:
			imports, unread, computed = c.w.PythonImports(f, c.g.Text(f))
		case ciruns.IsJS(f) && scanJS:
			imports, computed = c.g.JSImports(f)
		case hasSuffix(f, ".sh", ".bash") || c.g.Modes[f] == "100755" && c.w.IsShell(f):
			imports, unread, computed = c.w.InlineImports(f)
		default:
			continue
		}
		hits := false
		for _, m := range imports {
			if candidates[m] && m != f {
				importers[m] = append(importers[m], f)
				hits = true
			}
		}
		if forms := append(unread, computed...); len(forms) > 0 && !c.ciProgram(f) && named.MatchString(c.g.Text(f)) {
			for _, u := range forms {
				c.extra = append(c.extra, ciruns.Unresolved{Why: "an importer outside a step-run program's closure", Path: f, Reason: u})
			}
		}
		// A search path the reader cannot read leaves where each of the file's imports resolves
		// unknown, so its edges neither make a module count nor keep it out.
		if len(unread) > 0 && hits {
			for m, list := range importers {
				importers[m] = remove(list, f)
			}
		}
	}
	product := map[string]string{}
	for changed := true; changed; {
		changed = false
		for m := range candidates {
			if _, done := product[m]; done {
				continue
			}
			for _, by := range importers[m] {
				_, byProduct := product[by]
				if c.ciProgram(by) && !candidates[by] || c.inv.test(by) || c.own.files[by] || candidates[by] && !byProduct {
					continue
				}
				product[m] = by
				changed = true
				break
			}
		}
	}
	return product
}

func remove(list []string, x string) []string {
	var out []string
	for _, y := range list {
		if y != x {
			out = append(out, y)
		}
	}
	return out
}

// ciProgram says whether a file is a CI program: a step runs it, or it is in a step-run program's
// closure, or it lives under .github/.
func (c *counter) ciProgram(f string) bool {
	return c.w.Found[f] != nil || c.w.Imported[f] || strings.HasPrefix(f, ".github/")
}

// mentions matches a text that names a module the closure holds, so that a form the reader cannot
// read in it could hide an import of that module.
func mentions(candidates map[string]bool) *regexp.Regexp {
	var names []string
	for m := range candidates {
		name := strings.TrimSuffix(path.Base(m), path.Ext(m))
		if name == "__init__" || name == "index" {
			name = path.Base(path.Dir(m))
		}
		names = append(names, regexp.QuoteMeta(name))
	}
	sort.Strings(names)
	return regexp.MustCompile(`\b(?:` + strings.Join(names, "|") + `)\b`)
}

func (c *counter) totals() (int, int) {
	lines, files := 0, 0
	for _, r := range c.rows {
		lines += r.lines
		files++
	}
	return lines, files
}

func (c *counter) unresolved() []ciruns.Unresolved {
	all := append([]ciruns.Unresolved(nil), c.extra...)
	for u := range c.w.Unresolved {
		all = append(all, u)
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.Why != b.Why {
			return a.Why < b.Why
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Reason < b.Reason
	})
	var out []ciruns.Unresolved
	for i, u := range all {
		if i == 0 || u != all[i-1] {
			out = append(out, u)
		}
	}
	return out
}

// targetInvocations follows, decided, the command of each test rule of the dump that reaches
// //packages/dispatch:e2e_data through its data, deps and filegroups' srcs. Each target has a walk of
// its own: the walk reads one script a bounded number of times, and every target runs the same
// wrapper scripts.
func (c *counter) targetInvocations() []ciruns.Invocation {
	if c.graph == nil {
		return nil
	}
	const data = "//packages/dispatch:e2e_data"
	reaches := map[string]bool{data: true}
	var queue = []string{data}
	for len(queue) > 0 {
		l := queue[0]
		queue = queue[1:]
		for _, d := range c.graph.dependents[l] {
			if !reaches[d] && strings.HasPrefix(d, "//") {
				reaches[d] = true
				queue = append(queue, d)
			}
		}
	}
	var out []ciruns.Invocation
	for _, name := range sortedMap(reaches) {
		r := c.graph.rules[name]
		if r == nil || !strings.HasSuffix(r.class, "_test") {
			continue
		}
		argv, dir := c.graph.testCommand(r)
		if len(argv) == 0 {
			continue
		}
		tw := ciruns.NewWalk(c.g, nil)
		tw.Decide = true
		tw.Command(argv, dir, r.dict("env"), name, "test target "+name)
		out = append(out, tw.Invocations...)
	}
	return out
}

// testCommand is the command a test rule runs and its working directory: its first srcs file with
// its args, split into words and expanded as Bazel does; with-tools.sh's LEGION_WRAPPED_TEST and
// deadline.sh's program in their place; and checkout.sh's command run from its --in directory,
// since checkout.sh names the program from the runfiles' root, which the walk cannot read.
func (rg *ruleGraph) testCommand(r *rule) ([]string, string) {
	pkg := pkgOf(r.name)
	srcs := r.list("srcs")
	if len(srcs) == 0 {
		return nil, ""
	}
	program := rg.runfile(pkg, srcs[0])
	var args []string
	for _, a := range r.list("args") {
		for _, w := range argWords(a) {
			args = append(args, rg.expand(pkg, w))
		}
	}
	if w := r.dict("env")["LEGION_WRAPPED_TEST"]; program == "bazel/tools/with-tools.sh" && w != "" {
		program = rg.expand(pkg, w)
	}
	if program == "bazel/sh/deadline.sh" && len(args) >= 2 {
		program, args = args[1], args[2:]
	}
	if program != "bazel/sh/checkout.sh" {
		return append([]string{program}, args...), ""
	}
	dir := ""
	if len(args) >= 2 && args[0] == "--in" {
		if dir = path.Clean(args[1]); dir == "." {
			dir = ""
		}
		args = args[2:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	return args, dir
}

var makeVariable = regexp.MustCompile(`\$\$|\$\((rootpath|rlocationpath|location|execpath) ([^)]+)\)`)

// expand reads an attribute value as Bazel expands it: $$ is $, and a location form is its label's
// file, kept as written for a label of another repository.
func (rg *ruleGraph) expand(pkg, v string) string {
	return makeVariable.ReplaceAllStringFunc(v, func(m string) string {
		if m == "$$" {
			return "$"
		}
		if f := rg.runfile(pkg, makeVariable.FindStringSubmatch(m)[2]); f != "" {
			return f
		}
		return m
	})
}

// runfile is the file of the main repository that a label names as a runfile: an sh_binary's or
// sh_test's executable is its first srcs file. "" for a label of another repository.
func (rg *ruleGraph) runfile(pkg, l string) string {
	l = relLabel(pkg, strings.TrimSpace(l))
	if r := rg.rules[l]; r != nil && (r.class == "sh_binary" || r.class == "sh_test") {
		if srcs := r.list("srcs"); len(srcs) > 0 {
			return fileOf(relLabel(pkgOf(l), srcs[0]))
		}
	}
	return fileOf(l)
}

// shellWords splits a value into words as Bazel splits args (ShellUtils.tokenize): blanks separate
// words, quotes join them, a single quote keeps its text as written, and a backslash escapes the
// next character, inside double quotes only a " or a \.
func shellWords(s string) []string {
	var words []string
	var b strings.Builder
	word := false
	var quote byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case quote != 0 && ch == quote:
			quote = 0
		case quote == '"' && ch == '\\' && i+1 < len(s):
			i++
			if s[i] != '\\' && s[i] != '"' {
				b.WriteByte('\\')
			}
			b.WriteByte(s[i])
		case quote != 0:
			b.WriteByte(ch)
		case ch == '\'' || ch == '"':
			quote, word = ch, true
		case ch == ' ' || ch == '\t':
			if word {
				words = append(words, b.String())
				b.Reset()
				word = false
			}
		case ch == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
			word = true
		default:
			b.WriteByte(ch)
			word = true
		}
	}
	if word {
		words = append(words, b.String())
	}
	return words
}

var placeholder = regexp.MustCompile("\x00[0-9]+\x00")

// argWords splits one args value into words as Bazel does, each location form whole and as
// written, so that a reader of the words can still take its label.
func argWords(v string) []string {
	var forms []string
	v = makeVariable.ReplaceAllStringFunc(v, func(m string) string {
		if m == "$$" {
			return m
		}
		forms = append(forms, m)
		return "\x00" + strconv.Itoa(len(forms)-1) + "\x00"
	})
	words := shellWords(v)
	for i, w := range words {
		words[i] = placeholder.ReplaceAllStringFunc(w, func(m string) string {
			n, _ := strconv.Atoi(m[1 : len(m)-1])
			return forms[n]
		})
	}
	return words
}
