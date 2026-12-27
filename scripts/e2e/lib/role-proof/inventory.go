//go:build ignore

// Command role-proof-inventory builds the inventory of RoleChangeArchitectureCoverage, the
// roles-v-architecture check of scripts/e2e/envoy-role-proof.sh, and judges its six rows.
// lib/role-proof/architecture.sh copies these files, with go.mod.txt and go.sum.txt as the module's
// go.mod and go.sum, into a module of their own, which imports the standard library and
// golang.org/x/tools, builds them, and runs the binary once the head tree, the base tree's notes
// and changed Go and TypeScript files, the committed diff and the existing architecture-check's
// answer are on disk. scripts/e2e/docs/envoy-role-proof.md says what each row means and how each
// inventory is read.
//
// Usage:
//
//	role-proof-inventory -base SHA -head SHA -head-tree DIR -base-tree DIR -base-tree-id TREE \
//	    -diff FILE -checker-exit N -checker-stdout FILE -checker-stderr FILE \
//	    -head-notes FILE -base-notes FILE -out DIR [-base-cache DIR]
//
// -base-tree-id is the base commit's root tree id. -head-notes and -base-notes are each tree's
// architecture notes as lib/role-proof/notes-model.go.txt, built from the head's notes package,
// writes them.
//
// It writes DIR/architecture.json and, under DIR/logs, the arguments, output and exit status of
// each go list it runs. It prints each finding as "<row>: <finding>" and exits 0 when every row
// passes, 1 when a row fails, and 2 when it cannot read its inputs at all or meets a fault of its
// own, a form its analysis has no rule for or SSA it cannot build, which it names as a runner
// defect. The same inputs give the same bytes: every list is sorted, and no time or scratch path
// enters the file. Standard error has the test inventory's progress, a line for each listing,
// type check, SSA build and test binary, and the time each of its phases took.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	checkID      = "roles-v-architecture"
	scenario     = "RoleChangeArchitectureCoverage"
	fixtureRoot  = "packages/contracts/fixtures"
	listenerRoot = "packages/envoy/cmd/listener"
)

var rowNames = []string{"path", "dependency", "schema", "boundary", "clock", "engine"}

type report struct {
	Check                 string             `json:"check"`
	Scenario              string             `json:"scenario"`
	Base                  string             `json:"base"`
	BaseTree              string             `json:"base_tree"`
	Head                  string             `json:"head"`
	BaseModules           []baseModule       `json:"base_modules"`
	Paths                 []pathEntry        `json:"paths"`
	Edges                 []edge             `json:"edges"`
	Tests                 []testEntry        `json:"tests"`
	PreexistingIncomplete []preexistingBuild `json:"preexisting_incomplete"`
	Consumers             []consumer         `json:"consumers"`
	Deliveries            []delivery         `json:"deliveries"`
	Checker               checkerEntry       `json:"checker"`
	Rows                  rows               `json:"rows"`
	Verdict               string             `json:"verdict"`
}

type row struct {
	Verdict     string   `json:"verdict"`
	Findings    []string `json:"findings"`
	Preexisting []string `json:"preexisting"`
}

type rows struct {
	Path       row `json:"path"`
	Dependency row `json:"dependency"`
	Schema     row `json:"schema"`
	Boundary   row `json:"boundary"`
	Clock      row `json:"clock"`
	Engine     row `json:"engine"`
}

type checkerEntry struct {
	Command    string `json:"command"`
	Exit       int    `json:"exit"`
	OutputFile string `json:"output_file"`
	ErrorFile  string `json:"error_file"`
}

type runner struct {
	ctx                       context.Context
	headTree, baseTree, out   string
	headNotes, baseNotes      string
	head, base                *noteSet
	tree                      *treeIndex
	findings                  map[string][]string
	preexisting               map[string][]string
	basePaths                 map[string]string
	fset                      *token.FileSet
	parsed                    map[string]parsedFile
	packageNames              map[string]string
	logic                     map[string]logicInfo
	prepared                  map[module]*prepared
	contexts                  map[module]*goContext
	phases                    map[string]time.Duration
	side, logPrefix           string
	treeMark                  string
	wanted                    map[string]bool
	read                      map[string]bool
	altered, alteredSpecs     map[string]map[string]bool
	alteredLits               map[string]map[string]bool
	changedPkgs, changedTests map[string]bool
	records, shared           []testRecord
	basePhases                map[string]time.Duration
	noCallee, baseNoCallee    int
	baseCache                 string
	baseTreeID                string
	goEnv                     []string
	baseModules               []baseModule
	failed                    map[string]string
	declared                  map[module]map[goBuild]map[string][]string
	extendedFrom              map[module]map[goBuild]map[string][]extensionOf
	diffPaths                 map[string]bool
	compareBase               *runner
	preexistingBuilds         []preexistingBuild
}

var phaseNames = []string{"selection", "listing", "type check", "ssa", "fixpoint", "walks", "per-test fixpoints"}

func newRunner(ctx context.Context, tree string) *runner {
	return &runner{ctx: ctx, headTree: tree, treeMark: "<head>", findings: map[string][]string{}, preexisting: map[string][]string{}, fset: token.NewFileSet(), parsed: map[string]parsedFile{}, packageNames: map[string]string{}, logic: map[string]logicInfo{}, prepared: map[module]*prepared{}, contexts: map[module]*goContext{}, phases: map[string]time.Duration{}, read: map[string]bool{}}
}

func (r *runner) progress(format string, args ...any) {
	side := "head "
	if r.side != "" {
		side = r.side + " "
	}
	line := strings.ReplaceAll(fmt.Sprintf(format, args...), "\n", "\\n")
	fmt.Fprintf(os.Stderr, "inventory: %s %s%s\n", time.Now().UTC().Format(time.RFC3339Nano), side, line)
}

type activity struct {
	r           *runner
	phase, unit string
	total       int
	completed   atomic.Int64
	started     time.Time
	stop, ended chan struct{}
}

func (r *runner) activity(phase, unit string, total int) *activity {
	a := &activity{r: r, phase: phase, unit: unit, total: total, started: time.Now(), stop: make(chan struct{}), ended: make(chan struct{})}
	a.log("start")
	go func() {
		defer close(a.ended)
		tick := time.NewTicker(15 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-a.stop:
				return
			case <-tick.C:
				a.log("progress")
			}
		}
	}()
	return a
}

func (a *activity) advance(completed int) {
	if a == nil {
		return
	}
	a.completed.Store(int64(completed))
	if completed == 1 {
		a.log("progress")
	}
}

func (a *activity) log(event string) {
	total := "unknown"
	if a.total > 0 {
		total = fmt.Sprint(a.total)
	}
	a.r.progress("phase=%s event=%s unit=%q completed=%d total=%s elapsed=%s", a.phase, event, a.unit, a.completed.Load(), total, seconds(time.Since(a.started)))
}

func (a *activity) end() {
	if a == nil {
		return
	}
	close(a.stop)
	<-a.ended
	a.log("end")
	if peak := peakResident(); peak != "" {
		a.r.progress("phase=%s event=memory unit=%q vmhwm=%s", a.phase, a.unit, peak)
	}
}

func memoryLimit() string {
	for _, file := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		limit := strings.TrimSpace(string(data))
		if n, err := strconv.ParseInt(limit, 10, 64); err == nil {
			return fmt.Sprintf("%dkB", n/1024)
		}
		return limit
	}
	return "unknown"
}

func peakResident() string {
	if data, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if value, ok := strings.CutPrefix(line, "VmHWM:"); ok {
				return strings.Join(strings.Fields(value), "")
			}
		}
	}
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil || usage.Maxrss == 0 {
		return ""
	}
	return fmt.Sprintf("%dkB", usage.Maxrss)
}

func (r *runner) lap(phase string, started time.Time) string {
	took := time.Since(started)
	r.phases[phase] += took
	return seconds(took)
}

func seconds(d time.Duration) string { return fmt.Sprintf("%.2fs", d.Seconds()) }

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func main() { os.Exit(run()) }

func run() (code int) {
	defer func() {
		if r := recover(); r != nil {
			d, ok := r.(runnerDefect)
			if !ok {
				panic(r)
			}
			fmt.Fprintf(os.Stderr, "role-proof-inventory: runner defect: %s\n", d)
			code = 2
		}
	}()
	stopping := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		stopping = append(stopping, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), stopping...)
	defer stop()
	return inventory(ctx)
}

func inventory(ctx context.Context) int {
	var (
		base, head, headTree, baseTree, diffFile string
		baseTreeID                               string
		checkerStdout, checkerStderr, out        string
		headNotes, baseNotes                     string
		baseCache                                string
		checkerExit                              int
	)
	flags := flag.NewFlagSet("role-proof-inventory", flag.ContinueOnError)
	flags.StringVar(&base, "base", "", "the full base commit")
	flags.StringVar(&head, "head", "", "the full head commit")
	flags.StringVar(&headTree, "head-tree", "", "the head commit's tree, taken with git archive")
	flags.StringVar(&baseTree, "base-tree", "", "the base commit's tree, taken with git archive")
	flags.StringVar(&baseTreeID, "base-tree-id", "", "the base commit's root tree id")
	flags.StringVar(&diffFile, "diff", "", "the output of git diff -z --name-status -M BASE HEAD")
	flags.IntVar(&checkerExit, "checker-exit", -1, "the exit status of architecture-check at the head")
	flags.StringVar(&checkerStdout, "checker-stdout", "", "architecture-check's standard output, a file under -out")
	flags.StringVar(&checkerStderr, "checker-stderr", "", "architecture-check's standard error, a file under -out")
	flags.StringVar(&headNotes, "head-notes", "", "the head's architecture notes as notes-model reads them")
	flags.StringVar(&baseNotes, "base-notes", "", "the base's architecture notes as notes-model reads them")
	flags.StringVar(&out, "out", "", "the directory architecture.json and logs/ go to")
	flags.StringVar(&baseCache, "base-cache", "", "a directory that keeps each base tree's evidence for later runs on that tree")
	if err := flags.Parse(os.Args[1:]); err != nil {
		return 2
	}
	for name, value := range map[string]string{"base": base, "head": head, "head-tree": headTree, "base-tree": baseTree, "base-tree-id": baseTreeID, "diff": diffFile, "checker-stdout": checkerStdout, "checker-stderr": checkerStderr, "head-notes": headNotes, "base-notes": baseNotes, "out": out} {
		if value == "" {
			fmt.Fprintf(os.Stderr, "role-proof-inventory: -%s is required\n", name)
			return 2
		}
	}
	if checkerExit < 0 {
		fmt.Fprintln(os.Stderr, "role-proof-inventory: -checker-exit is required")
		return 2
	}
	r := newRunner(ctx, headTree)
	r.baseTree, r.out, r.baseCache, r.baseTreeID = baseTree, out, baseCache, baseTreeID
	r.headNotes, r.baseNotes = headNotes, baseNotes
	r.progress("runtime=%s GOMAXPROCS=%d available_cpus=%d GOMEMLIMIT=%d head=%s base=%s base_tree=%s cache=%q", runtime.Version(), runtime.GOMAXPROCS(0), runtime.NumCPU(), debug.SetMemoryLimit(-1), head, base, baseTreeID, baseCache)
	rep, err := r.build(base, head, diffFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "role-proof-inventory: %v\n", err)
		return 2
	}
	rep.BaseTree = baseTreeID
	rep.Checker, err = r.checker(checkerExit, checkerStdout, checkerStderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "role-proof-inventory: %v\n", err)
		return 2
	}
	rep.Rows, rep.Verdict = r.judge()
	if err := writeReport(filepath.Join(out, "architecture.json"), rep); err != nil {
		fmt.Fprintf(os.Stderr, "role-proof-inventory: %v\n", err)
		return 2
	}
	fmt.Printf("inventory: %d paths, %d edges, %d tests, %d consumers, %d delivery files\n",
		len(rep.Paths), len(rep.Edges), len(rep.Tests), len(rep.Consumers), len(rep.Deliveries))
	for _, name := range rowNames {
		found := r.findings[name]
		verdict := "pass"
		if len(found) > 0 {
			verdict = "fail"
		}
		fmt.Printf("row %s: %s\n", name, verdict)
		for _, finding := range found {
			fmt.Printf("%s: %s\n", name, finding)
		}
		for _, finding := range r.preexisting[name] {
			fmt.Printf("%s pre-existing: %s\n", name, finding)
		}
	}
	fmt.Printf("verdict: %s\n", rep.Verdict)
	if rep.Verdict != "pass" {
		return 1
	}
	return 0
}

func (r *runner) finding(rowName, format string, args ...any) {
	r.findings[rowName] = append(r.findings[rowName], strings.Join(strings.Fields(fmt.Sprintf(format, args...)), " "))
}

func (r *runner) build(base, head, diffFile string) (*report, error) {
	changes, err := readDiff(diffFile)
	if err != nil {
		return nil, err
	}
	if len(changes) == 0 {
		return nil, fmt.Errorf("%s holds no changed path", diffFile)
	}
	r.tree, err = indexTree(r.headTree)
	if err != nil {
		return nil, err
	}
	if err := r.pinGoEnv(); err != nil {
		return nil, err
	}
	r.head = loadNotes("head", r.headNotes)
	r.base = loadNotes("base", r.baseNotes)
	for _, set := range []*noteSet{r.base, r.head} {
		for _, problem := range set.problems {
			r.finding("path", "%s", problem)
		}
	}
	rep := &report{Check: checkID, Scenario: scenario, Base: base, Head: head}
	rep.Paths = r.pathInventory(changes)
	present := presentPaths(changes)
	r.basePaths = map[string]string{}
	for _, c := range changes {
		switch c.status[0] {
		case 'M', 'T':
			r.basePaths[c.path] = c.path
		case 'R':
			r.basePaths[c.path] = c.old
		}
	}
	rep.Edges = append(rep.Edges, r.goEdges(present)...)
	rep.Edges = append(rep.Edges, r.tsEdges(present)...)
	rep.Edges = append(rep.Edges, r.wireEdges(changes, present)...)
	r.judgeEdges(rep.Edges)
	sortEdges(rep.Edges)
	rep.Tests = r.testInventory(changes)
	r.dropParsed()
	r.judgeTests()
	rep.BaseModules = r.baseModules
	if rep.BaseModules == nil {
		rep.BaseModules = []baseModule{}
	}
	rep.PreexistingIncomplete = slices.SortedStableFunc(slices.Values(r.preexistingBuilds), func(a, b preexistingBuild) int {
		return cmp.Or(strings.Compare(a.Module, b.Module), strings.Compare(a.Build, b.Build))
	})
	if rep.PreexistingIncomplete == nil {
		rep.PreexistingIncomplete = []preexistingBuild{}
	}
	r.progress("calls the binaries' fixpoints reach that reach no callee: %d (base %d)", r.noCallee, r.baseNoCallee)
	var phases []string
	for _, phase := range phaseNames {
		phases = append(phases, fmt.Sprintf("%s %s (base %s)", phase, seconds(r.phases[phase]), seconds(r.basePhases[phase])))
	}
	r.progress("phases: %s; peak resident %s, of a memory limit of %s", strings.Join(phases, ", "), cmp.Or(peakResident(), "unknown"), memoryLimit())
	rep.Consumers, rep.Deliveries = r.engineInventory(present)
	if rep.Edges == nil {
		rep.Edges = []edge{}
	}
	if rep.Tests == nil {
		rep.Tests = []testEntry{}
	}
	return rep, nil
}

func (r *runner) checker(exit int, stdout, stderr string) (checkerEntry, error) {
	entry := checkerEntry{
		Command:    "architecture-check ../../.dispatch/architecture (built from ./cmd/architecture-check and run in packages/envoy of the head tree)",
		Exit:       exit,
		OutputFile: r.relOut(stdout),
		ErrorFile:  r.relOut(stderr),
	}
	if exit == 0 {
		return entry, nil
	}
	r.finding("schema", "architecture-check exited %d at the head (%s, %s)", exit, entry.OutputFile, entry.ErrorFile)
	data, err := os.ReadFile(stderr)
	if err != nil {
		return entry, fmt.Errorf("read architecture-check's standard error: %w", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			r.finding("schema", "%s", strings.ReplaceAll(line, r.headTree, "<head>"))
		}
	}
	return entry, nil
}

func (r *runner) relOut(file string) string {
	rel, err := filepath.Rel(r.out, file)
	if err != nil || strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(file)
	}
	return filepath.ToSlash(rel)
}

func (r *runner) judge() (rows, string) {
	judged := map[string]row{}
	verdict := "pass"
	for _, name := range rowNames {
		found := slices.Compact(slices.Sorted(slices.Values(r.findings[name])))
		r.findings[name] = found
		pre := slices.Compact(slices.Sorted(slices.Values(r.preexisting[name])))
		r.preexisting[name] = pre
		if pre == nil {
			pre = []string{}
		}
		each := row{Verdict: "pass", Findings: []string{}, Preexisting: pre}
		if len(found) > 0 {
			each.Verdict, each.Findings = "fail", found
			verdict = "fail"
		}
		judged[name] = each
	}
	return rows{
		Path:       judged["path"],
		Dependency: judged["dependency"],
		Schema:     judged["schema"],
		Boundary:   judged["boundary"],
		Clock:      judged["clock"],
		Engine:     judged["engine"],
	}, verdict
}

func writeReport(file string, rep *report) error {
	f, err := os.Create(file)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(f, 1<<20)
	err = encodeReport(w, rep)
	if err == nil {
		err = w.Flush()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write architecture.json: %w", err)
	}
	return nil
}

func encodeReport(w *bufio.Writer, rep *report) error {
	v := reflect.ValueOf(rep).Elem()
	w.WriteString("{\n")
	for i := range v.NumField() {
		name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("json"), ",")
		fmt.Fprintf(w, "  %q: ", name)
		field := v.Field(i)
		if field.Kind() == reflect.Slice && field.Len() > 0 {
			w.WriteString("[\n")
			for j := range field.Len() {
				w.WriteString("    ")
				if err := encodeIndented(w, field.Index(j).Interface(), "    "); err != nil {
					return err
				}
				if j < field.Len()-1 {
					w.WriteString(",")
				}
				w.WriteString("\n")
			}
			w.WriteString("  ]")
		} else if err := encodeIndented(w, field.Interface(), "  "); err != nil {
			return err
		}
		if i < v.NumField()-1 {
			w.WriteString(",")
		}
		w.WriteString("\n")
	}
	_, err := w.WriteString("}\n")
	return err
}

func encodeIndented(w *bufio.Writer, value any, prefix string) error {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent(prefix, "  ")
	if err := encoder.Encode(value); err != nil {
		return err
	}
	_, err := w.Write(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
	return err
}

func (r *runner) writeLog(name string, data []byte) {
	if err := os.WriteFile(filepath.Join(r.out, "logs", name), data, 0o644); err != nil {
		r.finding("dependency", "cannot write the log %s: %v", name, err)
	}
}

type treeIndex struct {
	modules      []module
	workUses     map[string]bool
	hasWork      bool
	packageJSONs []string
	sources      []string
	fixtures     map[string]bool
}

type module struct {
	dir, path string
}

func indexTree(root string) (*treeIndex, error) {
	index := &treeIndex{workUses: map[string]bool{}, fixtures: map[string]bool{}}
	err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		name := entry.Name()
		if entry.IsDir() {
			switch name {
			case ".git", ".jj", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		inTestdata := slices.Contains(strings.Split(rel, "/"), "testdata")
		switch {
		case name == "go.mod" && !inTestdata:
			modulePath, err := readModulePath(file)
			if err != nil {
				return err
			}
			index.modules = append(index.modules, module{dir: path.Dir(rel), path: modulePath})
		case name == "package.json" && !inTestdata:
			index.packageJSONs = append(index.packageJSONs, rel)
		}
		if strings.HasPrefix(rel, fixtureRoot+"/") {
			index.fixtures[rel] = true
		}
		switch path.Ext(name) {
		case ".go", ".ts", ".tsx", ".mts", ".cts":
			index.sources = append(index.sources, rel)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk the head tree: %w", err)
	}
	slices.SortFunc(index.modules, func(a, b module) int { return strings.Compare(a.dir, b.dir) })
	slices.Sort(index.packageJSONs)
	slices.Sort(index.sources)
	if data, err := os.ReadFile(filepath.Join(root, "go.work")); err == nil {
		index.hasWork = true
		for _, use := range workUses(string(data)) {
			index.workUses[path.Clean(use)] = true
		}
	}
	return index, nil
}

func readModulePath(file string) (string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "module" {
			return strings.Trim(fields[1], `"`), nil
		}
	}
	return "", fmt.Errorf("%s names no module", file)
}

func workUses(text string) []string {
	var uses []string
	inBlock := false
	for _, line := range strings.Split(text, "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		switch {
		case inBlock && len(fields) == 1 && fields[0] == ")":
			inBlock = false
		case inBlock && len(fields) == 1:
			uses = append(uses, strings.TrimPrefix(fields[0], "./"))
		case len(fields) == 2 && fields[0] == "use" && fields[1] == "(":
			inBlock = true
		case len(fields) == 2 && fields[0] == "use":
			uses = append(uses, strings.TrimPrefix(fields[1], "./"))
		}
	}
	return uses
}

func (r *runner) moduleOf(dir string) (module, bool) {
	var best module
	found := false
	for _, m := range r.tree.modules {
		if under(dir, m.dir) && (!found || len(m.dir) > len(best.dir)) {
			best, found = m, true
		}
	}
	return best, found
}

func (r *runner) dirOfImport(importPath string) (string, bool) {
	var matches []module
	for _, m := range r.tree.modules {
		if importPath != m.path && !strings.HasPrefix(importPath, m.path+"/") {
			continue
		}
		switch {
		case len(matches) == 0 || len(m.path) > len(matches[0].path):
			matches = []module{m}
		case len(m.path) == len(matches[0].path):
			matches = append(matches, m)
		}
	}
	if len(matches) == 0 {
		return "", false
	}
	dirOf := func(m module) string { return path.Join(m.dir, strings.TrimPrefix(importPath, m.path)) }
	for _, m := range matches {
		if r.tree.workUses[m.dir] {
			return dirOf(m), true
		}
	}
	for _, m := range matches {
		if r.isDir(dirOf(m)) {
			return dirOf(m), true
		}
	}
	return dirOf(matches[0]), true
}

func sortedKeys(set map[string]bool) []string {
	keys := slices.Sorted(maps.Keys(set))
	if keys == nil {
		return []string{}
	}
	return keys
}

func under(p, dir string) bool {
	return dir == "." || p == dir || strings.HasPrefix(p, dir+"/")
}

func (r *runner) exists(rel string) bool {
	info, err := os.Stat(filepath.Join(r.headTree, filepath.FromSlash(rel)))
	return err == nil && info.Mode().IsRegular()
}

func (r *runner) isDir(rel string) bool {
	info, err := os.Stat(filepath.Join(r.headTree, filepath.FromSlash(rel)))
	return err == nil && info.IsDir()
}
