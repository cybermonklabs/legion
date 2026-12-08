package main

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

// repositoryConfigurations is the repository's .github/ci/configurations.json, from this
// package's directory, in a go test run and in Bazel's runfiles tree alike: the test target holds
// it in its data.
const repositoryConfigurations = "../../../../.github/ci/configurations.json"

// readRepositoryConfigurations reads that file as the plan reads it, and returns it with its
// absolute path.
func readRepositoryConfigurations(t *testing.T) (*configurations.File, string) {
	t.Helper()
	path, err := filepath.Abs(repositoryConfigurations)
	if err != nil {
		t.Fatal(err)
	}
	file, err := configurations.Read(path, writeWorkflow(t))
	if err != nil {
		t.Fatal(err)
	}
	return file, path
}

// sourceOf is a pattern set's source job: the part of its from before the first /.
func sourceOf(set configurations.PatternSet) string {
	job, _, _ := strings.Cut(set.From, "/")
	return job
}

// sourcesOf is every source job the file's pattern sets name, sorted, each once.
func sourcesOf(file *configurations.File) []string {
	var jobs []string
	for _, c := range file.Configurations {
		for _, set := range c.PatternSets {
			jobs = append(jobs, sourceOf(set))
		}
	}
	slices.Sort(jobs)
	return slices.Compact(jobs)
}

// only keeps the pattern sets of the given source jobs.
func only(jobs ...string) func(string) bool {
	return func(job string) bool { return slices.Contains(jobs, job) }
}

// every keeps every pattern set.
func every(string) bool { return true }

// restrict is c with only the pattern sets whose source keep says yes to, in their order.
func restrict(c configurations.Configuration, keep func(string) bool) configurations.Configuration {
	kept := c
	kept.PatternSets = nil
	for _, set := range c.PatternSets {
		if keep(sourceOf(set)) {
			kept.PatternSets = append(kept.PatternSets, set)
		}
	}
	return kept
}

// setQuery stands in for bazel query over the pattern sets of a configuration file. It answers
// the expression Configuration.Expression writes for any of a configuration's sets, in their
// order, with or without tests(): each set's answer joined, repeats kept. A set gives, for each
// positive pattern that names a target, that target as a manual one, which runs only because a
// pattern names it; for each wildcard, three tests and a manual target that only the wildcard
// matches, which no plan runs; for a subtraction, nothing. A set changed in any way (a
// subtraction dropped, two sets merged into one) is no expression it knows, and the query fails.
type setQuery struct {
	answers map[string][]target // by the set's own expression
	calls   int
}

func newSetQuery(file *configurations.File) *setQuery {
	q := &setQuery{answers: map[string][]target{}}
	for _, c := range file.Configurations {
		for _, set := range c.PatternSets {
			var targets []target
			for _, pattern := range set.Patterns {
				targets = append(targets, patternTargets(pattern)...)
			}
			q.answers[setExpression(set)] = targets
		}
	}
	return q
}

// setExpression is the expression of one pattern set, as a configuration's expression joins it.
func setExpression(set configurations.PatternSet) string {
	return configurations.Configuration{Command: "build", PatternSets: []configurations.PatternSet{set}}.Expression()
}

// patternTargets is what setQuery gives one pattern.
func patternTargets(pattern string) []target {
	if strings.HasPrefix(pattern, "-") {
		return nil
	}
	pkg, name, found := strings.Cut(strings.TrimPrefix(pattern, "//"), ":")
	if !found {
		name = path.Base(pkg)
		if name == "..." {
			pkg = strings.TrimSuffix(strings.TrimSuffix(pkg, "..."), "/")
		}
	}
	switch name {
	case "...", "all", "*", "all-targets":
		return []target{
			{Label: "//" + pkg + ":wild_a_test"},
			{Label: "//" + pkg + ":wild_b_test"},
			{Label: "//" + pkg + ":wild_c_test"},
			{Label: "//" + pkg + ":wild_manual", Manual: true},
		}
	}
	return []target{{Label: "//" + pkg + ":" + name, Manual: true}}
}

func (q *setQuery) query(expr string) ([]target, error) {
	q.calls++
	union := expr
	if inner, ok := strings.CutPrefix(expr, "tests("); ok && strings.HasSuffix(inner, ")") {
		union = strings.TrimSuffix(inner, ")")
	}
	var out []target
	for _, part := range splitUnion(union) {
		targets, ok := q.answers[part]
		if !ok {
			return nil, fmt.Errorf("the stand-in query knows no pattern set %s, in %s", part, expr)
		}
		out = append(out, targets...)
	}
	return out, nil
}

// splitUnion splits a configuration's union of sets at each " + " outside parentheses and quotes.
func splitUnion(union string) []string {
	var parts []string
	depth, quoted, start := 0, false, 0
	for i := 0; i < len(union); i++ {
		switch c := union[i]; {
		case quoted && c == '\\':
			i++
		case quoted:
			quoted = c != '"'
		case c == '"':
			quoted = true
		case c == '(':
			depth++
		case c == ')':
			depth--
		case depth == 0 && strings.HasPrefix(union[i:], " + "):
			parts = append(parts, union[start:i])
			start = i + 3
			i += 2
		}
	}
	return append(parts, union[start:])
}

// want is the labels a plan runs of configuration c when it keeps the pattern sets whose source
// keep says yes to, from q's answers: a manual target only where a kept pattern names it, each
// label once, sorted.
func (q *setQuery) want(c configurations.Configuration, keep func(string) bool) []string {
	kept := restrict(c, keep)
	named := kept.NamedLabels()
	var labels []string
	for _, set := range kept.PatternSets {
		for _, t := range q.answers[setExpression(set)] {
			if !t.Manual || named[t.Label] {
				labels = append(labels, t.Label)
			}
		}
	}
	slices.Sort(labels)
	return slices.Compact(labels)
}

// wantLabels is q.want of each configuration of the file that keeps a label.
func (q *setQuery) wantLabels(file *configurations.File, keep func(string) bool) map[string][]string {
	want := map[string][]string{}
	for _, c := range file.Configurations {
		if labels := q.want(c, keep); len(labels) > 0 {
			want[c.Name] = labels
		}
	}
	return want
}

// wantPairs is wantLabels as (configuration, label) pairs.
func (q *setQuery) wantPairs(file *configurations.File, keep func(string) bool) map[[2]string]bool {
	pairs := map[[2]string]bool{}
	for name, labels := range q.wantLabels(file, keep) {
		for _, label := range labels {
			pairs[[2]string{name, label}] = true
		}
	}
	return pairs
}

// plannedPairs is the (configuration, label) pairs a plan holds.
func plannedPairs(p *shardPlan) map[[2]string]bool {
	pairs := map[[2]string]bool{}
	for _, pl := range everyPlaced(p) {
		pairs[[2]string{pl.configuration, pl.label}] = true
	}
	return pairs
}

// pairsDiffer says which pairs one side holds and the other lacks, or "" where they agree.
func pairsDiffer(got, want map[[2]string]bool) string {
	var extra, missing [][2]string
	for pair := range got {
		if !want[pair] {
			extra = append(extra, pair)
		}
	}
	for pair := range want {
		if !got[pair] {
			missing = append(missing, pair)
		}
	}
	if len(extra) == 0 && len(missing) == 0 {
		return ""
	}
	slices.SortFunc(extra, func(a, b [2]string) int { return slices.Compare(a[:], b[:]) })
	slices.SortFunc(missing, func(a, b [2]string) int { return slices.Compare(a[:], b[:]) })
	return fmt.Sprintf("it plans %v, which it should not, and lacks %v", extra, missing)
}

// noInputs stands in for Bazel's input graph of the Dispatch compatibility evidence.
func noInputs([]string) ([]string, error) { return []string{"file.txt"}, nil }

// planCheckout is a checkout to plan file in: one commit for each message, the previous build's
// pin the Dispatch compatibility evidence reads, and for each tagged configuration a test file of
// its tag alone, declaring one test, in each directory its patterns name. It returns the checkout,
// its commits and each tagged configuration's --test_filter value, as go test runs that tag's
// tests of every directory the complete configuration names.
func planCheckout(t *testing.T, file *configurations.File, messages ...string) (string, []string, map[string]string) {
	t.Helper()
	root, commits := gitRepo(t, messages...)
	writePreviousPin(t, root, commits[0])
	filters := map[string]string{}
	for _, c := range file.Configurations {
		if c.Tag == "" {
			continue
		}
		test := "Test" + strings.ToUpper(c.Tag[:1]) + c.Tag[1:] + "Only"
		var dirs, parts []string
		for _, pattern := range c.Patterns() {
			dir, _, _ := strings.Cut(strings.TrimPrefix(pattern, "//"), ":")
			if slices.Contains(dirs, dir) {
				continue
			}
			dirs = append(dirs, dir)
			goFile(t, filepath.Join(root, filepath.FromSlash(dir), c.Tag+"_only_test.go"), c.Tag, "func "+test+"(t *testing.T) {}")
			parts = append(parts, "^("+test+")$")
		}
		filters[c.Name] = strings.Join(parts, ",")
	}
	return root, commits, filters
}

// planArgs is one run of `bazel-shards plan` as the changes job runs it, over a checkout and a
// configuration file, with --base, registry mode head, its shard counts (six x86-64 and four
// arm64 where zero), a cold-seconds file that costs every label of the configuration file the
// same (evenColdSeconds) where cold is empty, and the run's own flags last; outputs adds
// --github-output, a file of the run's own that is empty when the run starts, as GitHub's is.
type planArgs struct {
	root, configs, base, cold string
	x64, arm64                int
	outputs                   bool
	flags                     []string
}

// planRun is what one run left: its exit status and log, whether it wrote its plan, the plan read
// back where it exited 0, and the GitHub outputs it wrote.
type planRun struct {
	status  int
	log     string
	out     string
	wrote   bool
	plan    *shardPlan
	outputs map[string]string
}

// String is the exit status and, for a run that did not exit 0, its log, less the flag defaults a
// refused flag prints.
func (r planRun) String() string {
	if r.status == 0 {
		return "exit 0"
	}
	log, _, _ := strings.Cut(r.log, "Usage of ")
	return fmt.Sprintf("exit %d: %s", r.status, strings.TrimSpace(log))
}

func runPlanCommand(t *testing.T, a planArgs, d deps) planRun {
	t.Helper()
	dir := t.TempDir()
	r := planRun{out: filepath.Join(dir, "shard-plan.json")}
	workflow := writeWorkflow(t)
	if a.cold == "" {
		file, err := configurations.Read(a.configs, workflow)
		if err != nil {
			t.Fatal(err)
		}
		a.cold = evenColdSeconds(t, *file)
	}
	args := []string{"plan", "--root", a.root, "--configurations", a.configs, "--workflow", workflow, "--cold-seconds", a.cold,
		"--shards-x64", strconv.Itoa(cmp.Or(a.x64, 6)), "--shards-arm64", strconv.Itoa(cmp.Or(a.arm64, 4)),
		"--base", a.base, "--registry-mode", "head", "--out", r.out}
	output := filepath.Join(dir, "github-output")
	if a.outputs {
		if err := os.WriteFile(output, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		args = append(args, "--github-output", output)
	}
	var stdout, stderr bytes.Buffer
	r.status = runWith(append(args, a.flags...), &stdout, &stderr, d)
	r.log = stdout.String() + stderr.String()
	if _, err := os.Stat(r.out); err == nil {
		r.wrote = true
	}
	if r.status == 0 {
		p, err := readPlan(r.out)
		if err != nil {
			t.Fatalf("the plan a run that exited 0 wrote does not read back: %v\n%s", err, r)
		}
		r.plan = p
	}
	if a.outputs {
		r.outputs = readGitHubOutput(t, output)
	}
	return r
}

// readGitHubOutput reads a file of GitHub's output commands: `name=value` lines and
// `name<<delimiter` blocks that end at a line of the delimiter alone. An output written twice is
// refused, since a reader would see only one of the two.
func readGitHubOutput(t *testing.T, file string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	outputs := map[string]string{}
	set := func(name, value string) {
		if _, ok := outputs[name]; ok {
			t.Errorf("%s writes the output %s twice", file, name)
		}
		outputs[name] = value
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if line == "" {
			continue
		}
		equals, heredoc := strings.Index(line, "="), strings.Index(line, "<<")
		if equals >= 0 && (heredoc < 0 || equals < heredoc) {
			set(line[:equals], line[equals+1:])
			continue
		}
		if heredoc < 0 {
			t.Fatalf("line %q of %s is no output command", line, file)
		}
		name, delimiter := line[:heredoc], line[heredoc+2:]
		var value []string
		for i++; i < len(lines) && lines[i] != delimiter; i++ {
			value = append(value, lines[i])
		}
		if i == len(lines) {
			t.Fatalf("the output %s of %s never ends with its delimiter %q", name, file, delimiter)
		}
		set(name, strings.Join(value, "\n"))
	}
	return outputs
}

// requestFlags are the flags of a request of a source job, as the changes job passes them.
func requestFlags(job string) []string {
	return []string{"--event-name", "workflow_dispatch", "--dispatch-mode", "request", "--requested-job", job}
}

// split is labels in the given number of contiguous runs of equal count, the first ones one
// longer, none empty.
func split(labels []string, entries int) [][]string {
	used := min(entries, len(labels))
	var shares [][]string
	start := 0
	for i := range used {
		size := len(labels) / used
		if i < len(labels)%used {
			size++
		}
		shares = append(shares, labels[start:start+size])
		start += size
	}
	return shares
}

// checkRequestedPlan holds p, the plan of a request of job, to the labels want gives each
// configuration. Each entry is request_<job>_<configuration>_<n> in its configuration's matrix,
// on its configuration's architecture and runner, and holds that configuration's one group with
// its command, startup flags, flags (with filters' --test_filter for a tagged one), wrapper,
// git reads and restores.
// n counts from 1, in decimal with no padding, the contiguous shares of the configuration's
// sorted labels over its architecture's shard count, the first ones one longer, none empty; a
// browser or lint configuration is one entry, 1.
func checkRequestedPlan(t *testing.T, file *configurations.File, job string, p *shardPlan, want map[string][]string, filters map[string]string, shards map[string]int) {
	t.Helper()
	byName := configurationsByName(file)
	got := map[string]map[int][]string{}
	for _, matrix := range p.matrices() {
		for _, e := range matrix.entries {
			rest, ok := strings.CutPrefix(e.Entry, "request_"+job+"_")
			at := strings.LastIndex(rest, "_")
			if !ok || at < 0 {
				t.Errorf("%s entry %s is no request_%s_<configuration>_<n>", matrix.job, e.Entry, job)
				continue
			}
			name, index := rest[:at], rest[at+1:]
			c, known := byName[name]
			n, err := strconv.Atoi(index)
			if !known || err != nil || n < 1 || strconv.Itoa(n) != index {
				t.Errorf("%s entry %s names no configuration of the file and a one-based decimal index", matrix.job, e.Entry)
				continue
			}
			if c.Job != matrix.job || e.Architecture != c.Architecture || e.RunsOn != runners[c.Architecture] {
				t.Errorf("%s is in the %s matrix on %s (%s); its configuration runs in %s on %s", e.Entry, matrix.job, e.Architecture, e.RunsOn, c.Job, c.Architecture)
			}
			if len(e.Groups) != 1 || e.Groups[0].Configuration != name {
				t.Errorf("%s holds %d groups, want the one group of %s", e.Entry, len(e.Groups), name)
				continue
			}
			g := e.Groups[0]
			flags := slices.Clone(nonNil(c.Flags))
			if filter, ok := filters[name]; ok {
				flags = append(flags, "--test_filter="+filter)
			}
			if g.Command != c.Command || !slices.Equal(g.StartupFlags, nonNil(c.StartupFlags)) || !slices.Equal(g.Flags, flags) || g.RunUnder != c.RunUnder {
				t.Errorf("%s runs %s %v %v under %q; its configuration runs %s %v %v under %q", e.Entry, g.Command, g.StartupFlags, g.Flags, g.RunUnder, c.Command, nonNil(c.StartupFlags), flags, c.RunUnder)
			}
			restores := slices.Clone(c.Restores)
			slices.Sort(restores)
			if !slices.Equal(e.Restores, slices.Compact(restores)) || !slices.Equal(g.GitReads, c.GitReads) {
				t.Errorf("%s restores %v and reads git %v, want %v and %v", e.Entry, e.Restores, g.GitReads, restores, c.GitReads)
			}
			if got[name] == nil {
				got[name] = map[int][]string{}
			}
			if _, twice := got[name][n]; twice {
				t.Errorf("two entries are named %s", e.Entry)
			}
			got[name][n] = g.Labels
		}
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		shares := [][]string{want[name]}
		if byName[name].Job == "shard" {
			shares = split(want[name], shards[byName[name].Architecture])
		}
		for i, share := range shares {
			entry := fmt.Sprintf("request_%s_%s_%d", job, name, i+1)
			if labels, ok := got[name][i+1]; !ok {
				t.Errorf("no entry %s of %v", entry, share)
			} else if !slices.Equal(labels, share) {
				t.Errorf("%s holds %v, want %v", entry, labels, share)
			}
		}
		for n := range got[name] {
			if n > len(shares) {
				t.Errorf("request_%s_%s_%d is past the %d shares of %s's %d labels", job, name, n, len(shares), name, len(want[name]))
			}
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("the request of %s plans %s, which holds no target of it", job, name)
		}
	}
}

// requestedLabels is each entry of a plan with the labels of its groups.
func requestedLabels(p *shardPlan) map[string][]string {
	labels := map[string][]string{}
	for _, e := range p.entries() {
		for _, g := range e.Groups {
			labels[e.Entry] = append(labels[e.Entry], g.Labels...)
		}
	}
	return labels
}

// TestEveryConfiguredSourceRequest: for each source job of .github/ci/configurations.json, read
// from the file, a request of that job plans exactly its pattern sets, in each configuration that
// holds one: the labels its patterns give, a manual target only where one of them names it, each
// once, and no label of another source's set. The planner queries each configuration with only
// that job's sets, each whole with its own subtractions (the stand-in query knows no other
// expression). Each group keeps its configuration's command, startup flags, flags, the tagged
// filter of the complete configuration, wrapper and runner; the plan keeps the head, the base and
// the registry mode its flags give, and the complete Dispatch compatibility evidence.
func TestEveryConfiguredSourceRequest(t *testing.T) {
	file, configs := readRepositoryConfigurations(t)
	root, commits, filters := planCheckout(t, file, "base", "head")
	cold := evenColdSeconds(t, *file)
	var suite []string
	for _, c := range file.Configurations {
		if slices.ContainsFunc(c.PatternSets, func(set configurations.PatternSet) bool { return set.DispatchAdmission }) {
			suite = append(suite, c.Name)
		}
	}
	sources := sourcesOf(file)
	if len(sources) == 0 {
		t.Fatalf("%s names no source job", repositoryConfigurations)
	}
	for _, job := range sources {
		t.Run(job, func(t *testing.T) {
			q := newSetQuery(file)
			r := runPlanCommand(t, planArgs{root: root, configs: configs, base: commits[0], cold: cold, flags: requestFlags(job)}, deps{query: q.query, inputs: noInputs})
			if r.status != 0 {
				t.Fatalf("a request of %s: %s", job, r)
			}
			checkRequestedPlan(t, file, job, r.plan, q.wantLabels(file, only(job)), filters, map[string]int{"x86-64": 6, "arm64": 4})
			if r.plan.Head != commits[1] || r.plan.CIBaseSHA != commits[0] || r.plan.RegistryMode != "head" {
				t.Errorf("head %s, base %s, registry mode %s; want %s, %s and head", r.plan.Head, r.plan.CIBaseSHA, r.plan.RegistryMode, commits[1], commits[0])
			}
			var evidence []string
			if r.plan.DispatchAdmission != nil {
				for _, c := range r.plan.DispatchAdmission.Configurations {
					evidence = append(evidence, c.Configuration)
				}
			}
			if !slices.Equal(evidence, suite) {
				t.Errorf("the Dispatch compatibility evidence holds %v, want the complete suite %v", evidence, suite)
			}
		})
	}
}

// TestRequestedEntryNamesAreConfigurationLocal: a requested entry is
// request_<source job>_<configuration>_<n>, n one-based over the contiguous shares of that
// configuration's sorted, deduplicated labels, six x86-64 and four arm64, empty shares left out,
// and a browser or lint configuration whole as 1. Another configuration (first in the file, its
// labels sorting before theirs on the same architecture), another source's set in the same
// configuration, another head and another run's GitHub variables change no requested entry's
// name or labels, and the plan reads back and writes again with the same names and bytes.
func TestRequestedEntryNamesAreConfigurationLocal(t *testing.T) {
	root, commits := gitRepo(t, "base", "head")
	set := func(from string, patterns ...string) configurations.PatternSet {
		return configurations.PatternSet{From: from, Patterns: patterns}
	}
	shard := func(name, arch string, flags []string, sets ...configurations.PatternSet) configurations.Configuration {
		return configurations.Configuration{Name: name, Architecture: arch, Job: "shard", Command: "test", Flags: flags, PatternSets: sets}
	}
	x64 := shard("x86-64", "x86-64", []string{"--test_timeout=300"}, set("alpha/unit", "//alpha/..."), set("beta/unit", "//beta/..."))
	slow := shard("x86-64-timeout-900", "x86-64", []string{"--test_timeout=900"},
		set("alpha/slow", "//slow:a_test", "//slow:b_test", "//slow:c_test"), set("alpha/again", "//slow:b_test"))
	arm := shard("arm64", "arm64", []string{"--test_timeout=300"}, set("alpha/arm", "//arm/..."))
	web := configurations.Configuration{Name: "browser-embedder", Architecture: "x86-64", Job: "browser", BrowserJob: "embedder", Command: "test",
		Flags: []string{"--test_env=LANG=C.UTF-8"}, PatternSets: []configurations.PatternSet{set("alpha/web", "//web:one", "//web:two")}}
	lint := configurations.Configuration{Name: "lint", Architecture: "arm64", Job: "lint", Command: "test", Flags: []string{},
		PatternSets: []configurations.PatternSet{set("alpha/lint", "//lint:a", "//lint:b", "//lint:c")}}
	early := shard("x86-64-early", "x86-64", []string{"--test_timeout=300"}, set("alpha/early", "//aaa/..."))

	reversed := func(prefix string, n int) []target {
		out := labels(prefix, n)
		slices.Reverse(out)
		return out
	}
	answers := map[string][]target{
		restrict(x64, only("alpha")).Expression(): reversed("//alpha", 8),
		restrict(x64, only("beta")).Expression():  reversed("//beta", 3),
		slow.Expression():                         {{Label: "//slow:c_test"}, {Label: "//slow:a_test"}, {Label: "//slow:b_test"}, {Label: "//slow:b_test"}},
		arm.Expression():                          reversed("//arm", 5),
		web.Expression():                          {{Label: "//web:two"}, {Label: "//web:one"}},
		lint.Expression():                         {{Label: "//lint:c"}, {Label: "//lint:a"}, {Label: "//lint:b"}},
		early.Expression():                        reversed("//aaa", 4),
	}
	sorted := func(prefix string, n int) []string {
		var out []string
		for _, tg := range labels(prefix, n) {
			out = append(out, tg.Label)
		}
		return out
	}
	alpha := map[string][]string{
		"x86-64":             sorted("//alpha", 8),
		"x86-64-timeout-900": {"//slow:a_test", "//slow:b_test", "//slow:c_test"},
		"arm64":              sorted("//arm", 5),
		"browser-embedder":   {"//web:one", "//web:two"},
		"lint":               {"//lint:a", "//lint:b", "//lint:c"},
	}
	shards := map[string]int{"x86-64": 6, "arm64": 4}
	request := func(t *testing.T, job string, list ...configurations.Configuration) planRun {
		t.Helper()
		file := configurations.File{Configurations: list}
		configs := filepath.Join(t.TempDir(), "configurations.json")
		writeJSON(t, configs, file)
		r := runPlanCommand(t, planArgs{root: root, configs: configs, base: commits[0], flags: requestFlags(job)}, deps{query: (&fakeQuery{answers: answers}).query})
		if r.status != 0 {
			t.Fatalf("a request of %s: %s", job, r)
		}
		return r
	}
	base := []configurations.Configuration{x64, slow, arm, web, lint}
	first := request(t, "alpha", base...)
	baseFile := configurations.File{Configurations: base}
	checkRequestedPlan(t, &baseFile, "alpha", first.plan, alpha, nil, shards)
	same := func(t *testing.T, p *shardPlan) {
		t.Helper()
		got := requestedLabels(p)
		for name, labels := range requestedLabels(first.plan) {
			if !slices.Equal(got[name], labels) {
				t.Errorf("%s holds %v, and %v in the first plan", name, got[name], labels)
			}
		}
	}

	t.Run("another configuration on the same architecture", func(t *testing.T) {
		list := append([]configurations.Configuration{early}, base...)
		r := request(t, "alpha", list...)
		want := maps.Clone(alpha)
		want["x86-64-early"] = sorted("//aaa", 4)
		file := configurations.File{Configurations: list}
		checkRequestedPlan(t, &file, "alpha", r.plan, want, nil, shards)
		same(t, r.plan)
	})
	t.Run("another source's set in the same configuration", func(t *testing.T) {
		alone := restrict(x64, only("alpha"))
		r := request(t, "alpha", alone, slow, arm, web, lint)
		same(t, r.plan)
		beta := request(t, "beta", base...)
		checkRequestedPlan(t, &baseFile, "beta", beta.plan, map[string][]string{"x86-64": sorted("//beta", 3)}, nil, shards)
	})
	t.Run("another run's GitHub variables", func(t *testing.T) {
		for name, value := range map[string]string{"GITHUB_RUN_ID": "47314027746", "GITHUB_RUN_ATTEMPT": "2", "GITHUB_RUN_NUMBER": "9", "GITHUB_SHA": commits[0], "GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_REF": "refs/heads/other"} {
			t.Setenv(name, value)
		}
		same(t, request(t, "alpha", base...).plan)
	})
	t.Run("a plan read back and written again", func(t *testing.T) {
		again := filepath.Join(t.TempDir(), "shard-plan.json")
		if err := writePlan(again, first.plan); err != nil {
			t.Fatal(err)
		}
		read, err := readPlan(again)
		if err != nil {
			t.Fatal(err)
		}
		same(t, read)
		third := filepath.Join(t.TempDir(), "shard-plan.json")
		if err := writePlan(third, read); err != nil {
			t.Fatal(err)
		}
		a, _ := os.ReadFile(again)
		b, _ := os.ReadFile(third)
		if !bytes.Equal(a, b) {
			t.Errorf("writing the requested plan read back gives other bytes:\n%s\n%s", a, b)
		}
	})
	t.Run("another head", func(t *testing.T) {
		git(t, root, "commit", "-q", "--allow-empty", "-m", "another head")
		r := request(t, "alpha", base...)
		if r.plan.Head == first.plan.Head {
			t.Fatalf("the checkout's head did not move from %s", first.plan.Head)
		}
		same(t, r.plan)
	})
}

// TestRequestRefusesNoRunnableTargets: a request whose source's queries all succeed and give no
// target to run (only a manual target no pattern names, or none) is the planner's refusal, not a
// failure: the run exits 0 and writes the empty plan, with the head, the base and the registry
// mode of a plan; its GitHub outputs plan no job, and its refusal names the head, the base, the
// mode and the job. A query that fails, and a tagged configuration whose filter cannot be read
// after its query gave targets, are failures, exit 1, write no plan and are no refusal.
func TestRequestRefusesNoRunnableTargets(t *testing.T) {
	root, commits := gitRepo(t, "base", "head")
	set := func(from string, patterns ...string) configurations.PatternSet {
		return configurations.PatternSet{From: from, Patterns: patterns}
	}
	x64 := configurations.Configuration{Name: "x86-64", Architecture: "x86-64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=300"},
		PatternSets: []configurations.PatternSet{set("fast/unit", "//fast/..."), set("quiet/unit", "//quiet/..."), set("broken/unit", "//broken/...")}}
	arm := configurations.Configuration{Name: "arm64", Architecture: "arm64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=300"},
		PatternSets: []configurations.PatternSet{set("quiet/arm", "//quietarm/...")}}
	memory := configurations.Configuration{Name: "arm64-memory", Architecture: "arm64", Job: "shard", Command: "test", Tag: "memory", Flags: []string{"--config=memory", "--test_timeout=300"},
		PatternSets: []configurations.PatternSet{set("tagged/unit", "//tagged:tagged_test")}}
	file := configurations.File{Configurations: []configurations.Configuration{x64, arm, memory}}
	configs := filepath.Join(root, "configurations.json")
	writeJSON(t, configs, file)
	answers := map[string][]target{
		restrict(x64, only("quiet")).Expression(): {{Label: "//quiet:manual_test", Manual: true}},
		arm.Expression():    nil,
		memory.Expression(): {{Label: "//tagged:tagged_test"}},
	}
	run := func(t *testing.T, job string) planRun {
		t.Helper()
		return runPlanCommand(t, planArgs{root: root, configs: configs, base: commits[0], outputs: true, flags: requestFlags(job)}, deps{query: (&fakeQuery{answers: answers}).query})
	}

	t.Run("a source whose queries give nothing to run", func(t *testing.T) {
		r := run(t, "quiet")
		if r.status != 0 {
			t.Fatalf("the refusal of a request with no target to run: %s; want exit 0 with the empty plan", r)
		}
		if p := r.plan; len(p.entries()) != 0 || p.Head != commits[1] || p.CIBaseSHA != commits[0] || p.RegistryMode != "head" {
			t.Errorf("the refusal's plan is %+v; want no entry, head %s, base %s and registry mode head", p, commits[1], commits[0])
		}
		for _, name := range plannedOutputs {
			if r.outputs[name] != "false" {
				t.Errorf("the refusal publishes %s=%q, want false", name, r.outputs[name])
			}
		}
		for _, matrix := range []string{"shard", "browser", "lint"} {
			if r.outputs[matrix] != "[]" {
				t.Errorf("the refusal publishes %s=%q, want the empty matrix []", matrix, r.outputs[matrix])
			}
		}
		refusal := r.outputs["refusal"]
		for _, part := range []string{commits[1], commits[0], "request", "quiet"} {
			if !strings.Contains(refusal, part) {
				t.Errorf("the refusal %q does not name %s", refusal, part)
			}
		}
	})
	for _, c := range []struct{ why, job string }{
		{"a query that fails", "broken"},
		{"a tagged filter that cannot be read after the query gave targets", "tagged"},
	} {
		t.Run(c.why, func(t *testing.T) {
			r := run(t, c.job)
			if r.status != 1 || r.wrote || r.outputs["refusal"] != "" {
				t.Errorf("%s: %s, plan written %t, refusal %q; want exit 1, no plan and no refusal", c.why, r, r.wrote, r.outputs["refusal"])
			}
		})
	}
}

// checkNames is the check-run names of a plan's entries, as ci.yaml names its matrix jobs
// (`shard (<entry>)`, `browser (<entry>)`, `lint (<entry>)`), set against the fixed names.
func checkNames(t *testing.T, p *shardPlan, want []string) {
	t.Helper()
	var got []string
	for _, matrix := range p.matrices() {
		for _, e := range matrix.entries {
			got = append(got, matrix.job+" ("+e.Entry+")")
		}
	}
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		t.Errorf("the request reports as %q; want %q", got, want)
	}
}

// TestRequestPlansTheFullBrowserLane: a request of dispatch-browser plans every target of the
// full lane that .github/ci/configurations.json gives it (the six shard legs, the alone legs, the
// embedder, multiprocess and visual legs), each configuration with its own flags, under the fixed
// check names, and no target only the preview's pattern set names.
func TestRequestPlansTheFullBrowserLane(t *testing.T) {
	file, configs := readRepositoryConfigurations(t)
	root, commits, filters := planCheckout(t, file, "base", "head")
	q := newSetQuery(file)
	r := runPlanCommand(t, planArgs{root: root, configs: configs, base: commits[0], flags: requestFlags("dispatch-browser")}, deps{query: q.query, inputs: noInputs})
	if r.status != 0 {
		t.Fatalf("a request of dispatch-browser: %s", r)
	}
	checkNames(t, r.plan, []string{
		"shard (request_dispatch-browser_x86-64-browser-full_1)",
		"shard (request_dispatch-browser_x86-64-browser-full_2)",
		"shard (request_dispatch-browser_x86-64-browser-full_3)",
		"shard (request_dispatch-browser_x86-64-browser-full_4)",
		"shard (request_dispatch-browser_x86-64-browser-full_5)",
		"shard (request_dispatch-browser_x86-64-browser-full_6)",
		"browser (request_dispatch-browser_browser-alone_1)",
		"browser (request_dispatch-browser_browser-embedder_1)",
		"browser (request_dispatch-browser_browser-multiprocess_1)",
		"browser (request_dispatch-browser_browser-visual_1)",
	})
	checkRequestedPlan(t, file, "dispatch-browser", r.plan, q.wantLabels(file, only("dispatch-browser")), filters, map[string]int{"x86-64": 6, "arm64": 4})
	full := q.wantPairs(file, only("dispatch-browser"))
	planned := plannedPairs(r.plan)
	for pair := range q.wantPairs(file, only("dispatch-browser-pr")) {
		if !full[pair] && planned[pair] {
			t.Errorf("the request of the full lane plans %s of %s, which only the preview's pattern set names", pair[1], pair[0])
		}
	}
}

// TestRequestPlansOnlyThePreview: a request of dispatch-browser-pr plans the embedder preview's
// pattern set alone, in browser-embedder with its flags, as the one check
// `browser (request_dispatch-browser-pr_browser-embedder_1)`, and no target of the full lane's
// sets that the preview does not name.
func TestRequestPlansOnlyThePreview(t *testing.T) {
	file, configs := readRepositoryConfigurations(t)
	root, commits, filters := planCheckout(t, file, "base", "head")
	q := newSetQuery(file)
	r := runPlanCommand(t, planArgs{root: root, configs: configs, base: commits[0], flags: requestFlags("dispatch-browser-pr")}, deps{query: q.query, inputs: noInputs})
	if r.status != 0 {
		t.Fatalf("a request of dispatch-browser-pr: %s", r)
	}
	checkNames(t, r.plan, []string{"browser (request_dispatch-browser-pr_browser-embedder_1)"})
	want := q.wantLabels(file, only("dispatch-browser-pr"))
	if len(want) != 1 || want["browser-embedder"] == nil {
		t.Fatalf("the preview's pattern sets give %v; this case reads them in browser-embedder alone", want)
	}
	checkRequestedPlan(t, file, "dispatch-browser-pr", r.plan, want, filters, map[string]int{"x86-64": 6, "arm64": 4})
}

// TestRequestReportNeed: a request's browser_report_planned is true where its plan holds browser
// work or a group of a configuration whose database skips report.go's skipSuites counts, read
// from the plan and from no list of source jobs: requests of envoy-go and envoy-go-race-api (their
// arm64-envoy and arm64-race-3000 groups), dispatch-browser and dispatch-browser-pr plan it, and
// a request of text-checks does not. A renamed configuration with a renamed source and the report
// field plans it, while envoy-go feeding a configuration without that field does not.
func TestRequestReportNeed(t *testing.T) {
	file, configs := readRepositoryConfigurations(t)
	root, commits, _ := planCheckout(t, file, "base", "head")
	cold := evenColdSeconds(t, *file)
	for job, want := range map[string]string{"envoy-go": "true", "envoy-go-race-api": "true", "dispatch-browser": "true", "dispatch-browser-pr": "true", "text-checks": "false"} {
		t.Run(job, func(t *testing.T) {
			q := newSetQuery(file)
			r := runPlanCommand(t, planArgs{root: root, configs: configs, base: commits[0], cold: cold, outputs: true, flags: requestFlags(job)}, deps{query: q.query, inputs: noInputs})
			if r.status != 0 {
				t.Fatalf("a request of %s: %s", job, r)
			}
			if got := r.outputs["browser_report_planned"]; got != want {
				t.Errorf("a request of %s publishes browser_report_planned=%q, want %s", job, got, want)
			}
		})
	}

	t.Run("no list of source jobs", func(t *testing.T) {
		shard := func(name, from, pattern string) configurations.Configuration {
			return configurations.Configuration{Name: name, Architecture: "arm64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=300"},
				PatternSets: []configurations.PatternSet{{From: from, Patterns: []string{pattern}}}}
		}
		renamed := configurations.File{Configurations: []configurations.Configuration{
			shard("arm64-renamed", "envoy-renamed/legs", "//cipher/..."),
			shard("arm64-envoy", "envoy-go/legs", "//plain/..."),
		}}
		renamed.Configurations[0].DatabaseSkips = configurations.BrokerSkips
		configs := filepath.Join(t.TempDir(), "configurations.json")
		writeJSON(t, configs, renamed)
		for job, want := range map[string]string{"envoy-renamed": "true", "envoy-go": "false"} {
			q := newSetQuery(&renamed)
			r := runPlanCommand(t, planArgs{root: root, configs: configs, base: commits[0], outputs: true, flags: requestFlags(job)}, deps{query: q.query})
			if r.status != 0 {
				t.Fatalf("a request of %s: %s", job, r)
			}
			if got := r.outputs["browser_report_planned"]; got != want {
				t.Errorf("a request of %s, whose sets feed %v, publishes browser_report_planned=%q, want %s", job, slices.Sorted(maps.Keys(q.wantLabels(&renamed, only(job)))), got, want)
			}
		}
	})
}
