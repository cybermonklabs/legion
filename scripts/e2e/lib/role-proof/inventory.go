//go:build ignore

// Command role-proof-inventory builds the inventory of RoleChangeArchitectureCoverage, the
// roles-v-architecture check of scripts/e2e/envoy-role-proof.sh, and judges its six rows.
// lib/role-proof/architecture.sh copies these files into a module of their own, which imports the
// standard library alone, builds them, and runs the binary once the head tree, the base tree's
// notes and changed Go and TypeScript files, the committed diff and the existing
// architecture-check's answer are on disk. scripts/e2e/docs/envoy-role-proof.md says what each
// row means and how each inventory is read.
//
// Usage:
//
//	role-proof-inventory -base SHA -head SHA -head-tree DIR -base-tree DIR -base-tree-id TREE \
//	    -diff FILE -checker-exit N -checker-stdout FILE -checker-stderr FILE -out DIR \
//	    [-base-cache DIR]
//
// -base-tree-id is the base commit's root tree id.
//
// It writes DIR/architecture.json and, under DIR/logs, the arguments, output and exit status of
// each go list it runs. It prints each finding as "<row>: <finding>" and exits 0 when every row
// passes, 1 when a row fails, and 2 when it cannot read its inputs at all. The same inputs give
// the same bytes: every list is sorted, and no time or scratch path enters the file. Standard
// error has the test inventory's progress, a line for each listing, type check and test binary,
// and the time each of its phases took.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const (
	checkID      = "roles-v-architecture"
	scenario     = "RoleChangeArchitectureCoverage"
	fixtureRoot  = "packages/contracts/fixtures"
	listenerRoot = "packages/envoy/cmd/listener"
)

// rowNames are the rows of the check, in the order the report prints them.
var rowNames = []string{"path", "dependency", "schema", "boundary", "clock", "engine"}

// report is architecture.json. BaseTree is the base commit's root tree id, and BaseModules each
// module and build the base pass reads a test or a binary from, with the tree it reads it from.
type report struct {
	Check       string       `json:"check"`
	Scenario    string       `json:"scenario"`
	Base        string       `json:"base"`
	BaseTree    string       `json:"base_tree"`
	Head        string       `json:"head"`
	BaseModules []baseModule `json:"base_modules"`
	Paths       []pathEntry  `json:"paths"`
	Edges       []edge       `json:"edges"`
	Tests       []testEntry  `json:"tests"`
	Consumers   []consumer   `json:"consumers"`
	Deliveries  []delivery   `json:"deliveries"`
	Checker     checkerEntry `json:"checker"`
	Rows        rows         `json:"rows"`
	Verdict     string       `json:"verdict"`
}

// row is one row's verdict, every finding that fails it, and the boundary and clock evidence the
// base already held, which is listed and fails nothing.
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

// runner holds the inputs of one run, the findings each row has gathered so far, the base path of
// each changed file the base held, what it has read of a tree's Go (each Go file it parsed, on one
// file set, each import's package name, each logic package and each module's odatrace
// workspace), and how long each phase of the test inventory has taken. headTree is the tree the
// runner reads: the head's, or the base's in the base pass's runner (side "base"), which names its
// logs with logPrefix, its tree in messages with treeMark, and reads only the tests and binaries
// in wanted. altered names, by file, the functions the range adds or alters, alteredSpecs and
// alteredLits by line and column its package-level variable specifications and function
// literals, changedPkgs each directory a non-test Go file the range adds, changes or
// deletes is in, and changedTests each such directory of a _test.go file; records are the
// boundary and clock evidence of each test read, shared that of each binary's shared bodies, read
// the tests and binaries whose listing was complete, and preexisting the findings judgeTests lists
// apart. baseTreeID is the base commit's root tree id, which keys baseCache, where set, that keeps
// the base pass's answers; baseModules is what the base pass read each module and build from.
type runner struct {
	headTree, baseTree, out   string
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
	// noCallee counts the calls the binaries' fixpoints reach that reach no callee, and
	// baseNoCallee the base pass's.
	noCallee, baseNoCallee int
	baseCache              string
	baseTreeID             string
	baseModules            []baseModule
	// failed names, in the base pass's runner, each module and build whose listing failed, with
	// the first problem.
	failed map[string]string
}

// phaseNames are the phases of the test inventory whose times the run writes to standard error.
var phaseNames = []string{"selection", "listing", "type check", "fixpoint", "walks", "per-test fixpoints"}

// newRunner is a runner that reads one tree, with nothing gathered yet.
func newRunner(tree string) *runner {
	return &runner{headTree: tree, treeMark: "<head>", findings: map[string][]string{}, preexisting: map[string][]string{}, fset: token.NewFileSet(), parsed: map[string]parsedFile{}, packageNames: map[string]string{}, logic: map[string]logicInfo{}, prepared: map[module]*prepared{}, phases: map[string]time.Duration{}, read: map[string]bool{}}
}

// progress writes one line of the test inventory's progress to standard error, which no byte of
// architecture.json depends on.
func (r *runner) progress(format string, args ...any) {
	side := "head "
	if r.side != "" {
		side = r.side + " "
	}
	fmt.Fprintf(os.Stderr, "inventory: %s %s"+format+"\n", append([]any{time.Now().UTC().Format(time.RFC3339Nano), side}, args...)...)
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
	close(a.stop)
	<-a.ended
	a.log("end")
}

// lap adds the time since started to a phase, and prints it as seconds does.
func (r *runner) lap(phase string, started time.Time) string {
	took := time.Since(started)
	r.phases[phase] += took
	return seconds(took)
}

func seconds(d time.Duration) string { return fmt.Sprintf("%.2fs", d.Seconds()) }

// count is n of a thing, by its singular or its plural.
func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func main() { os.Exit(run()) }

func run() int {
	var (
		base, head, headTree, baseTree, diffFile string
		baseTreeID                               string
		checkerStdout, checkerStderr, out        string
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
	flags.StringVar(&out, "out", "", "the directory architecture.json and logs/ go to")
	flags.StringVar(&baseCache, "base-cache", "", "a directory that keeps each base tree's evidence for later runs on that tree")
	if err := flags.Parse(os.Args[1:]); err != nil {
		return 2
	}
	for name, value := range map[string]string{"base": base, "head": head, "head-tree": headTree, "base-tree": baseTree, "base-tree-id": baseTreeID, "diff": diffFile, "checker-stdout": checkerStdout, "checker-stderr": checkerStderr, "out": out} {
		if value == "" {
			fmt.Fprintf(os.Stderr, "role-proof-inventory: -%s is required\n", name)
			return 2
		}
	}
	if checkerExit < 0 {
		fmt.Fprintln(os.Stderr, "role-proof-inventory: -checker-exit is required")
		return 2
	}
	r := newRunner(headTree)
	r.baseTree, r.out, r.baseCache, r.baseTreeID = baseTree, out, baseCache, baseTreeID
	r.progress("runtime=%s GOMAXPROCS=%d available_cpus=%d head=%s base=%s base_tree=%s cache=%q", runtime.Version(), runtime.GOMAXPROCS(0), runtime.NumCPU(), head, base, baseTreeID, baseCache)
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

// finding adds one finding to a row, on one line: a tool's message that spans lines, as go list's
// does, is joined with its runs of white space taken to one space.
func (r *runner) finding(rowName, format string, args ...any) {
	r.findings[rowName] = append(r.findings[rowName], strings.Join(strings.Fields(fmt.Sprintf(format, args...)), " "))
}

// build reads the diff, both note sets and the head tree, and fills every inventory.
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
	r.head = readNotes("head", r.headTree)
	r.base = readNotes("base", r.baseTree)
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
	r.judgeTests()
	rep.BaseModules = r.baseModules
	if rep.BaseModules == nil {
		rep.BaseModules = []baseModule{}
	}
	r.progress("calls the binaries' fixpoints reach that reach no callee: %d (base %d)", r.noCallee, r.baseNoCallee)
	var phases []string
	for _, phase := range phaseNames {
		phases = append(phases, fmt.Sprintf("%s %s (base %s)", phase, seconds(r.phases[phase]), seconds(r.basePhases[phase])))
	}
	r.progress("phases: %s", strings.Join(phases, ", "))
	rep.Consumers, rep.Deliveries = r.engineInventory(present)
	if rep.Edges == nil {
		rep.Edges = []edge{}
	}
	if rep.Tests == nil {
		rep.Tests = []testEntry{}
	}
	return rep, nil
}

// checker reads architecture-check's answer, which architecture.sh ran at the head tree.
func (r *runner) checker(exit int, stdout, stderr string) (checkerEntry, error) {
	entry := checkerEntry{
		Command:    "go run ./cmd/architecture-check ../../.dispatch/architecture (in packages/envoy of the head tree)",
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

// relOut names a file under the out directory as a path relative to it.
func (r *runner) relOut(file string) string {
	rel, err := filepath.Rel(r.out, file)
	if err != nil || strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(file)
	}
	return filepath.ToSlash(rel)
}

// judge sorts each row's findings and pre-existing findings, and gives each row and the run its
// verdict.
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

// writeReport writes rep as json.Encoder does with SetIndent("", "  ") and no HTML escaping, one
// top-level field and one element of each list at a time: the test inventory of a real range runs
// to gigabytes, and the whole file never has to be in memory.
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

// encodeReport writes each field of report under its json tag, at the depth Indent gives it in
// the whole object, and a list that holds an element one element to a line.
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

// encodeIndented writes one value as json.Encoder does with SetIndent(prefix, "  ") and no HTML
// escaping, without the newline Encode ends with.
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

// writeLog writes one log file under the out directory's logs/.
func (r *runner) writeLog(name string, data []byte) {
	if err := os.WriteFile(filepath.Join(r.out, "logs", name), data, 0o644); err != nil {
		r.finding("dependency", "cannot write the log %s: %v", name, err)
	}
}

// treeIndex is what one walk of the head tree finds: the Go modules, the package.json files,
// the source files a fixture reader may be among, and the committed fixtures.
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

// readModulePath reads the module line of a go.mod.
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

// workUses reads the use directives of a go.work, in its one-line and block forms.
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

// moduleOf names the module whose directory holds dir, the deepest one.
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

// dirOfImport names the directory of the runner's tree an import path of one of its modules names.
// The module is the one with the longest path the import path is in. Several modules can declare
// one path, as a copy of a module that a build tool keeps (bazel/tools/served-modules) does: the
// one the tree's go.work uses wins, then the first whose directory holds the package.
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

// sortedKeys lists a set's members in order, as an empty list for an empty set.
func sortedKeys(set map[string]bool) []string {
	keys := slices.Sorted(maps.Keys(set))
	if keys == nil {
		return []string{}
	}
	return keys
}

// under reports whether p is dir or lies below it; "." holds every path.
func under(p, dir string) bool {
	return dir == "." || p == dir || strings.HasPrefix(p, dir+"/")
}

// exists reports whether the head tree holds a regular file at rel.
func (r *runner) exists(rel string) bool {
	info, err := os.Stat(filepath.Join(r.headTree, filepath.FromSlash(rel)))
	return err == nil && info.Mode().IsRegular()
}

// isDir reports whether the head tree holds a directory at rel.
func (r *runner) isDir(rel string) bool {
	info, err := os.Stat(filepath.Join(r.headTree, filepath.FromSlash(rel)))
	return err == nil && info.IsDir()
}
