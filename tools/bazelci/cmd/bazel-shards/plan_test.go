package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

// fakeQuery answers each expression from a table and counts the calls; an expression the table
// does not hold fails the run, so a test sees the exact expression the plan sends.
type fakeQuery struct {
	answers map[string][]target
	calls   int
}

func (f *fakeQuery) query(expr string) ([]target, error) {
	f.calls++
	answer, ok := f.answers[expr]
	if !ok {
		return nil, fmt.Errorf("the fake query holds no answer for %s", expr)
	}
	return answer, nil
}

// gitRepo makes a repository with one commit for each message, on one line of history, and
// returns its directory and the commits, oldest first. The global and system git configurations
// are left out, so the tests read no setting of the machine.
func gitRepo(t *testing.T, messages ...string) (string, []string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	var commits []string
	for i, message := range messages {
		if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte(fmt.Sprintf("%d %s\n", i, message)), 0o644); err != nil {
			t.Fatal(err)
		}
		git(t, dir, "add", "file.txt")
		git(t, dir, "commit", "-q", "-m", message)
		commits = append(commits, git(t, dir, "rev-parse", "HEAD"))
	}
	return dir, commits
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=bazel-shards", "-c", "user.email=bazel-shards@example.invalid", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE=2026-12-06T00:00:00Z", "GIT_COMMITTER_DATE=2026-12-06T00:00:00Z")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeWorkflow(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "workflow.yaml")
	if err := os.WriteFile(path, []byte("jobs:\n  shard:\n    timeout-minutes: 60\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func labels(prefix string, n int) []target {
	var out []target
	for i := range n {
		out = append(out, target{Label: fmt.Sprintf("%s:t%02d_test", prefix, i)})
	}
	return out
}

// writeColdSeconds writes a cold-seconds file of the rows, each "<configuration> <label>
// <seconds>" separated by tabs, under a comment, and returns its path.
func writeColdSeconds(t *testing.T, dir string, rows ...string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("# A test's cold seconds.\n" + coldSecondsHeader + "\n")
	for _, row := range rows {
		b.WriteString(row + "\ta test's fixture\n")
	}
	path := filepath.Join(dir, "cold-seconds.tsv")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// evenColdSeconds writes a cold-seconds file that gives every label of the file's configurations
// one cost: a row of each configuration, of a label no query gives, so each label costs its
// configuration's median row.
func evenColdSeconds(t *testing.T, file configurations.File) string {
	t.Helper()
	var rows []string
	for _, c := range file.Configurations {
		rows = append(rows, c.Name+"\t//cold:no_query_gives_it\t60")
	}
	return writeColdSeconds(t, t.TempDir(), rows...)
}

// sampleConfigurations is a configuration file of each kind: shards on both architectures, a
// label two configurations share, a tagged configuration, a build configuration whose compile-only
// target is manual, a test configuration with a manual test, the browser jobs and lint, a shard
// and the lint configuration declaring git_reads; a cold-seconds file that lists some of their
// labels; and answers, what the query gives each configuration.
func sampleConfigurations(t *testing.T, root string) (configs, cold string, answers map[string][]target) {
	t.Helper()
	goFile(t, filepath.Join(root, "pkg", "tagged", "memory_test.go"), "memory", "func TestUnderMemory(t *testing.T) {}")
	// A job's step files: a package of no Go test, whose target adds nothing to the tag's filter.
	if err := os.MkdirAll(filepath.Join(root, "ci", "jobs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ci", "jobs", "BUILD.bazel"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	file := configurations.File{Configurations: []configurations.Configuration{
		{Name: "x86-64", Architecture: "x86-64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=60,300,900,1800"},
			PatternSets: []configurations.PatternSet{{From: "a/a", Patterns: []string{"//pkg/a/...", "-//pkg/a/skip:all"}}, {From: "b/b", Patterns: []string{"//pkg/shared:shared_test"}}}},
		{Name: "x86-64-timeout-900", Architecture: "x86-64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=900"}, GitReads: []string{"order", "stamp"},
			PatternSets: []configurations.PatternSet{{From: "c/c", Patterns: []string{"//pkg/c/...", "//pkg/shared:shared_test"}}}},
		{Name: "x86-64-build", Architecture: "x86-64", Job: "shard", Command: "build", Flags: []string{"--test_timeout=60,300,900,1800"},
			PatternSets: []configurations.PatternSet{{From: "d/compile-only", Patterns: []string{"//pkg/d:d_benchdb_build", "//pkg/d"}}, {From: "d/wild", Patterns: []string{"//pkg/d2/..."}}}},
		{Name: "arm64-memory", Architecture: "arm64", Job: "shard", Command: "test", Flags: []string{"--config=memory", "--test_timeout=1800"}, Tag: "memory", StartupFlags: []string{"--host_jvm_args=-Xmx1g"},
			PatternSets: []configurations.PatternSet{{From: "e/e", Patterns: []string{"//pkg/tagged:tagged_test", "//ci/jobs:e_steps"}}}},
		{Name: "arm64", Architecture: "arm64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=60,300,900,1800"}, RunUnder: ".github/scripts/race_memory.py",
			PatternSets: []configurations.PatternSet{{From: "f/f", Patterns: []string{"//pkg/f/..."}}}},
		{Name: "browser-alone", Architecture: "x86-64", Job: "browser", BrowserJob: "alone", Command: "test", Flags: []string{"--test_env=LANG=C.UTF-8"},
			PatternSets: []configurations.PatternSet{{From: "dispatch-browser/alone", Patterns: []string{"//web:alone_a", "//web:alone_b"}}}},
		{Name: "browser-embedder", Architecture: "x86-64", Job: "browser", BrowserJob: "embedder", Command: "test", Flags: []string{},
			PatternSets: []configurations.PatternSet{{From: "dispatch-browser/embedder", Patterns: []string{"//web:embedder"}}, {From: "dispatch-browser-pr/embedder", Patterns: []string{"//web:embedder"}}}},
		{Name: "lint", Architecture: "arm64", Job: "lint", Command: "test", Flags: []string{}, GitReads: []string{"order"},
			PatternSets: []configurations.PatternSet{{From: "lint/go-notices", Patterns: []string{"//ci/jobs:lint_steps"}}, {From: "lint steps", Patterns: []string{"//ci/checks:all", "//ci/checks:named_check"}}}},
	}}
	configs = filepath.Join(root, "configurations.json")
	writeJSON(t, configs, file)
	cold = writeColdSeconds(t, root,
		"x86-64\t//pkg/a/one:t00_test\t100", "x86-64\t//pkg/a/one:t01_test\t10", "x86-64\t//pkg/a/one:t02_test\t10",
		"x86-64-timeout-900\t//pkg/c:t00_test\t300", "arm64\t//pkg/f:t00_test\t50", "lint\t//ci/jobs:lint_steps\t5",
		"browser-alone\t//web:alone_a\t30")

	answers = map[string][]target{}
	for _, c := range file.Configurations {
		var got []target
		switch c.Name {
		case "x86-64":
			got = append(labels("//pkg/a/one", 7), target{Label: "//pkg/shared:shared_test"}, target{Label: "//pkg/a/one:manual_test", Manual: true})
		case "x86-64-timeout-900":
			got = append(labels("//pkg/c", 5), target{Label: "//pkg/shared:shared_test"})
		case "x86-64-build":
			got = []target{{Label: "//pkg/d:d_benchdb_build", Manual: true}, {Label: "//pkg/d:d", Manual: true}, {Label: "//pkg/d2:wild_build", Manual: true}, {Label: "//pkg/d2:d2"}}
		case "arm64-memory":
			got = []target{{Label: "//pkg/tagged:tagged_test"}, {Label: "//ci/jobs:e_steps"}}
		case "arm64":
			got = labels("//pkg/f", 9)
		case "browser-alone":
			got = []target{{Label: "//web:alone_b"}, {Label: "//web:alone_a"}}
		case "browser-embedder":
			got = []target{{Label: "//web:embedder"}}
		case "lint":
			got = []target{{Label: "//ci/jobs:lint_steps"}, {Label: "//ci/checks:named_check", Manual: true}, {Label: "//ci/checks:other_check", Manual: true}}
		}
		answers[c.Expression()] = got
	}
	return configs, cold, answers
}

// placed is one label of one configuration in one entry of a job.
type placed struct{ job, entry, configuration, label string }

func everyPlaced(p *shardPlan) []placed {
	var out []placed
	for job, entries := range map[string][]entry{"shard": p.Shard, "browser": p.Browser, "lint": p.Lint} {
		for _, e := range entries {
			for _, g := range e.Groups {
				for _, label := range g.Labels {
					out = append(out, placed{job, e.Entry, g.Configuration, label})
				}
			}
		}
	}
	return out
}

// TestPlanListsEveryLabelOnce: each label a configuration's query gives is in exactly one entry,
// once, in that configuration's group, and no other label is: a manual target is left out unless
// a pattern of its configuration names it (a compile-only target, a lint check), as bazel test and
// bazel build leave out a manual target a wildcard matches; each architecture's labels are placed
// over its shard entries by their cold seconds, as place places them; the browser configurations
// are in their browser jobs and lint in lint; and each group's label file holds its labels.
func TestPlanListsEveryLabelOnce(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	configs, cold, answers := sampleConfigurations(t, root)
	out := filepath.Join(t.TempDir(), "shard-plan.json")
	q := &fakeQuery{answers: answers}
	var stdout, stderr bytes.Buffer
	status := runWith([]string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "3", "--shards-arm64", "2", "--base", "HEAD^", "--registry-mode", "head", "--out", out}, &stdout, &stderr, deps{query: q.query})
	if status != 0 {
		t.Fatalf("exit %d: %s", status, stderr.String())
	}
	if q.calls != len(answers) {
		t.Errorf("%d queries, want one for each of the %d configurations", q.calls, len(answers))
	}
	p, err := readPlan(out)
	if err != nil {
		t.Fatal(err)
	}

	// What the plan must hold: each configuration's labels, less the manual targets that only a
	// wildcard matches.
	file, err := configurations.Read(configs, writeWorkflow(t))
	if err != nil {
		t.Fatal(err)
	}
	wildcardManual := map[[2]string]bool{
		{"x86-64", "//pkg/a/one:manual_test"}:   true,
		{"x86-64-build", "//pkg/d2:wild_build"}: true,
		{"lint", "//ci/checks:other_check"}:     true,
	}
	want := map[[2]string]bool{}
	for _, c := range file.Configurations {
		for _, tg := range answers[c.Expression()] {
			if key := [2]string{c.Name, tg.Label}; !wildcardManual[key] {
				want[key] = true
			}
		}
	}
	seen := map[[2]string]int{}
	for _, pl := range everyPlaced(p) {
		seen[[2]string{pl.configuration, pl.label}]++
	}
	for key := range want {
		if seen[key] != 1 {
			t.Errorf("%s of %s is listed %d times, want once", key[1], key[0], seen[key])
		}
	}
	for key, n := range seen {
		if !want[key] {
			t.Errorf("%s of %s is listed %d times and is no label of that configuration", key[1], key[0], n)
		}
	}
	for key := range wildcardManual {
		if seen[key] != 0 {
			t.Errorf("%s of %s, a manual target only a wildcard matches, is listed", key[1], key[0])
		}
	}
	for _, key := range [][2]string{{"x86-64-build", "//pkg/d:d_benchdb_build"}, {"x86-64-build", "//pkg/d:d"}, {"lint", "//ci/checks:named_check"}} {
		if seen[key] != 1 {
			t.Errorf("%s of %s, a manual target a pattern names, is listed %d times, want once", key[1], key[0], seen[key])
		}
	}

	byName := map[string]configurations.Configuration{}
	for _, c := range file.Configurations {
		byName[c.Name] = c
	}
	for _, pl := range everyPlaced(p) {
		c := byName[pl.configuration]
		switch {
		case c.Job == "browser" && (pl.job != "browser" || pl.entry != c.BrowserJob):
			t.Errorf("%s of %s is in %s %s, want the browser job %s", pl.label, c.Name, pl.job, pl.entry, c.BrowserJob)
		case c.Job != "browser" && pl.job != c.Job:
			t.Errorf("%s of %s is in the job %s, want %s", pl.label, c.Name, pl.job, c.Job)
		}
	}

	// The shard entries: per architecture, the given count, numbered from 1, each holding what
	// place gives it of the architecture's (configuration, label) items at their cold seconds.
	costs, err := readColdSeconds(cold, file)
	if err != nil {
		t.Fatal(err)
	}
	for arch, count := range map[string]int{"x86-64": 3, "arm64": 2} {
		var entries []entry
		for _, e := range p.Shard {
			if e.Architecture == arch {
				entries = append(entries, e)
			}
		}
		if len(entries) != count {
			t.Fatalf("%d %s shard entries, want %d", len(entries), arch, count)
		}
		var items []item
		for key := range want {
			if c := byName[key[0]]; c.Job == "shard" && c.Architecture == arch {
				seconds, _ := costs.cost(c, key[1])
				items = append(items, item{label: key[1], configuration: key[0], seconds: seconds})
			}
		}
		placement := place(items, count)
		for i, e := range entries {
			if want := fmt.Sprintf("%s-%d", arch, i+1); e.Entry != want {
				t.Errorf("entry %d of %s is %s, want %s", i, arch, e.Entry, want)
			}
			if want := map[string]string{"x86-64": "ubuntu-24.04", "arm64": "ubuntu-24.04-arm"}[arch]; e.RunsOn != want {
				t.Errorf("%s runs on %s, want %s", e.Entry, e.RunsOn, want)
			}
			var mine, given [][2]string
			for _, g := range e.Groups {
				for _, label := range g.Labels {
					mine = append(mine, [2]string{g.Configuration, label})
				}
			}
			for _, it := range placement[i] {
				given = append(given, [2]string{it.configuration, it.label})
			}
			slices.SortFunc(mine, func(a, b [2]string) int { return slices.Compare(a[:], b[:]) })
			slices.SortFunc(given, func(a, b [2]string) int { return slices.Compare(a[:], b[:]) })
			if !slices.Equal(mine, given) {
				t.Errorf("%s holds %v, want what place gives it, %v", e.Entry, mine, given)
			}
		}
	}

	// The run prints each entry's labels' cold seconds summed, and how many labels have no row.
	for _, e := range p.entries() {
		labels, seconds := 0, 0.0
		for _, g := range e.Groups {
			for _, label := range g.Labels {
				cost, _ := costs.cost(byName[g.Configuration], label)
				labels, seconds = labels+1, seconds+cost
			}
		}
		if line := fmt.Sprintf("bazel-shards: %s (%s): %d labels in %d configuration groups, %.0f predicted cold Bazel seconds\n", e.Entry, e.RunsOn, labels, len(e.Groups), seconds); !strings.Contains(stderr.String(), line) {
			t.Errorf("the run did not print %q: %s", line, stderr.String())
		}
	}
	unlisted := 0
	for key := range want {
		if _, ok := costs.seconds[key]; !ok {
			unlisted++
		}
	}
	if line := fmt.Sprintf("bazel-shards: %d of the plan's %d labels have no row in %s;", unlisted, len(want), cold); unlisted == 0 || !strings.Contains(stderr.String(), line) {
		t.Errorf("the run did not print %q for its %d labels with no row: %s", line, unlisted, stderr.String())
	}

	// Each group carries its configuration's command, flags and git_reads, and its label file holds
	// its labels.
	for _, e := range append(append(slices.Clone(p.Shard), p.Browser...), p.Lint...) {
		for _, g := range e.Groups {
			c := byName[g.Configuration]
			if g.Command != c.Command || !slices.Equal(g.StartupFlags, nonNil(c.StartupFlags)) || g.RunUnder != c.RunUnder || !slices.Equal(g.GitReads, c.GitReads) {
				t.Errorf("%s/%s: command %s, startup %v, run-under %q, git reads %v; want those of its configuration", e.Entry, g.Configuration, g.Command, g.StartupFlags, g.RunUnder, g.GitReads)
			}
			wantFlags := nonNil(c.Flags)
			if c.Name == "arm64-memory" {
				wantFlags = append(slices.Clone(wantFlags), "--test_filter=^(TestUnderMemory)$")
			}
			if !slices.Equal(g.Flags, wantFlags) {
				t.Errorf("%s/%s: flags %v, want %v", e.Entry, g.Configuration, g.Flags, wantFlags)
			}
			raw, err := os.ReadFile(filepath.Join(filepath.Dir(out), g.LabelsFile))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Fields(string(raw)); !slices.Equal(got, g.Labels) || g.Count != len(g.Labels) || !slices.IsSorted(got) {
				t.Errorf("%s holds %v, count %d; want the group's sorted labels %v", g.LabelsFile, got, g.Count, g.Labels)
			}
		}
	}
	if !strings.Contains(stderr.String(), "bazel-shards: the queries took") {
		t.Errorf("the run did not print the time its queries took: %s", stderr.String())
	}
}

// TestPlanQualitySelectsCatalogProjection: --quality keeps exactly the marked sets' labels in
// their configurations and jobs. One shard per architecture makes the entries comparable to the
// full plan's projection. Unmarked configurations disappear, manual targets still require a
// selected pattern that names them, and a tagged configuration keeps its full-plan filter.
// An unmarked Dispatch admission set retains its complete evidence and previous-build pin.
// Without --quality, marks and an explicit --quality=false change no output bytes apart from
// measured query time.
func TestPlanQualitySelectsCatalogProjection(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	configs, cold, fullAnswers := sampleConfigurations(t, root)
	workflow := writeWorkflow(t)
	file, err := configurations.Read(configs, workflow)
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range [][2]int{{0, 0}, {2, 0}, {3, 0}, {5, 0}, {7, 1}} {
		file.Configurations[at[0]].PatternSets[at[1]].Quality = true
	}
	file.Configurations[1].PatternSets[0].DispatchAdmission = true
	writePreviousPin(t, root, strings.Repeat("a", 40))
	// A retained tagged group must keep the filter of the full configuration, not recompute it
	// from the quality sets alone.
	goFile(t, filepath.Join(root, "pkg", "unmarked", "memory_test.go"), "memory", "func TestUnmarkedMemory(t *testing.T) {}")
	memory := &file.Configurations[3]
	memoryExpression := memory.Expression()
	memory.PatternSets = append(memory.PatternSets, configurations.PatternSet{From: "behavior/unit", Patterns: []string{"//pkg/unmarked:unit_test"}})
	fullAnswers[memory.Expression()] = append(slices.Clone(fullAnswers[memoryExpression]), target{Label: "//pkg/unmarked:unit_test"})
	// Compatibility evidence is independent of requested membership, just as on a held-back
	// pull request. The quality queries must still read this unmarked admission set.
	admissionExpression := file.Configurations[1].Expression()
	qualityAnswers := map[string][]target{admissionExpression: fullAnswers[admissionExpression]}
	for _, c := range file.Configurations {
		selected := c
		selected.PatternSets = nil
		for _, set := range c.PatternSets {
			if set.Quality {
				selected.PatternSets = append(selected.PatternSets, set)
			}
		}
		if len(selected.PatternSets) == 0 {
			continue
		}
		var targets []target
		switch c.Name {
		case "x86-64":
			targets = append(labels("//pkg/a/one", 7), target{Label: "//pkg/a/one:manual_test", Manual: true})
		case "x86-64-build":
			targets = []target{{Label: "//pkg/d:d_benchdb_build", Manual: true}, {Label: "//pkg/d:d", Manual: true}}
		case "lint":
			targets = []target{{Label: "//ci/checks:named_check", Manual: true}, {Label: "//ci/checks:other_check", Manual: true}}
		default:
			targets = fullAnswers[selected.Expression()]
		}
		qualityAnswers[selected.Expression()] = targets
	}
	// Both forms of an unmarked set decode false. CI plans either form identically.
	marked := filepath.Join(t.TempDir(), "marked.json")
	writeJSON(t, marked, file)
	unmarked := *file
	unmarked.Configurations = slices.Clone(file.Configurations)
	for i := range unmarked.Configurations {
		c := &unmarked.Configurations[i]
		c.PatternSets = slices.Clone(c.PatternSets)
		for j := range c.PatternSets {
			c.PatternSets[j].Quality = false
		}
	}
	writeJSON(t, configs, unmarked)
	run := func(path string, answers map[string][]target, extra ...string) (*shardPlan, map[string]string) {
		t.Helper()
		out := filepath.Join(t.TempDir(), "plan.json")
		args := []string{"plan", "--root", root, "--configurations", path, "--workflow", workflow, "--cold-seconds", cold,
			"--shards-x64", "1", "--shards-arm64", "1", "--base", "HEAD^", "--registry-mode", "head", "--out", out}
		var stdout, stderr bytes.Buffer
		d := deps{query: (&fakeQuery{answers: answers}).query, inputs: func([]string) ([]string, error) {
			return []string{"file.txt"}, nil
		}}
		if status := runWith(append(args, extra...), &stdout, &stderr, d); status != 0 {
			t.Fatalf("exit %d: %s", status, &stderr)
		}
		p, err := readPlan(out)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		// Query duration is the only nondeterministic field. Keep all other written bytes,
		// including field order, whitespace and label-file content, in the comparison.
		before, timing, ok := strings.Cut(string(raw), `"query_seconds": `)
		if !ok {
			t.Fatal("the written plan holds no query_seconds")
		}
		_, after, ok := strings.Cut(timing, ",\n")
		if !ok {
			t.Fatal("the written query_seconds has no following field")
		}
		written := map[string]string{"plan.json": before + `"query_seconds": 0,` + "\n" + after}
		for _, e := range p.entries() {
			for _, g := range e.Groups {
				raw, err := os.ReadFile(filepath.Join(filepath.Dir(out), g.LabelsFile))
				if err != nil {
					t.Fatal(err)
				}
				written[g.LabelsFile] = string(raw)
			}
		}
		p.QuerySeconds = 0
		return p, written
	}
	full, before := run(configs, fullAnswers)
	for _, extra := range [][]string{nil, {"--quality=false"}} {
		if _, after := run(marked, fullAnswers, extra...); !reflect.DeepEqual(after, before) {
			t.Errorf("without the quality filter, flags %q changed the plan or label bytes:\n%v\nwant\n%v", extra, after, before)
		}
	}
	quality, _ := run(marked, qualityAnswers, "--quality")
	want := map[[2]string]bool{
		{"x86-64-build", "//pkg/d:d_benchdb_build"}:  true,
		{"x86-64-build", "//pkg/d:d"}:                true,
		{"arm64-memory", "//pkg/tagged:tagged_test"}: true,
		{"arm64-memory", "//ci/jobs:e_steps"}:        true,
		{"browser-alone", "//web:alone_a"}:           true,
		{"browser-alone", "//web:alone_b"}:           true,
		{"lint", "//ci/checks:named_check"}:          true,
	}
	for _, target := range labels("//pkg/a/one", 7) {
		want[[2]string{"x86-64", target.Label}] = true
	}
	seen := map[[2]string]int{}
	for _, pl := range everyPlaced(quality) {
		seen[[2]string{pl.configuration, pl.label}]++
	}
	if len(seen) != len(want) {
		t.Errorf("quality plan holds %v; want exactly %v", seen, want)
	}
	for pair := range want {
		if seen[pair] != 1 {
			t.Errorf("quality plan holds %v %d times; want once", pair, seen[pair])
		}
	}
	// Project the full plan's groups onto the marked sets' labels. Keep every group field and
	// label path, dropping only labels and groups/entries left empty.
	project := func(entries []entry) []entry {
		out := []entry{}
		for _, e := range entries {
			groups := []group{}
			for _, g := range e.Groups {
				g.Labels = slices.Clone(g.Labels)
				g.Labels = slices.DeleteFunc(g.Labels, func(label string) bool { return !want[[2]string{g.Configuration, label}] })
				if len(g.Labels) != 0 {
					g.Count = len(g.Labels)
					groups = append(groups, g)
				}
			}
			if len(groups) != 0 {
				e.Groups = groups
				out = append(out, e)
			}
		}
		return out
	}
	if quality.DispatchAdmission == nil || quality.TwoBuildsPrevious == nil {
		t.Fatal("the quality plan dropped the unmarked admission set's evidence or previous-build pin")
	}
	full.Shard, full.Browser, full.Lint = project(full.Shard), project(full.Browser), project(full.Lint)
	if !reflect.DeepEqual(quality, full) {
		t.Errorf("quality plan differs from the full plan's projection:\n%+v\nwant\n%+v", quality, full)
	}
	for _, e := range quality.entries() {
		for _, g := range e.Groups {
			if g.Configuration == "arm64-memory" && !slices.Equal(g.Flags, []string{"--config=memory", "--test_timeout=1800", "--test_filter=^(TestUnderMemory)$,^(TestUnmarkedMemory)$"}) {
				t.Errorf("quality plan changed the tagged filter: %v", g.Flags)
			}
		}
	}
}

// TestPlanQualityPreservesRunPolicy: quality marks do not enable a held-back suite or a
// full_runs_only set on a pull request. A lane enables only its held-back set, an approval still
// omits full_runs_only, and a local plan includes both. Unmarked sets before, between and after
// marked sets never enter any quality query.
func TestPlanQualityPreservesRunPolicy(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	c := configurations.Configuration{Name: "checks", Architecture: "x86-64", Job: "shard", Command: "test",
		Flags: []string{"--test_timeout=900", "--test_env=CI_BASE_SHA"}, PatternSets: []configurations.PatternSet{
			{From: "behavior/before", Patterns: []string{"//behavior:before"}},
			{From: "lint/fast", Quality: true, Patterns: []string{"//checks:fast"}},
			{From: "behavior/between", Patterns: []string{"//behavior:between"}},
			{From: "slow/quality", Quality: true, Patterns: []string{"//checks:slow"}},
			{From: "image/quality", Quality: true, FullRunsOnly: true, Patterns: []string{"//checks:image"}},
			{From: "lint/after", Quality: true, Patterns: []string{"//checks:after"}},
			{From: "behavior/after", Patterns: []string{"//behavior:after"}},
		}}
	file := configurations.File{HeldBackSuites: map[string]string{"slow": "slow_lane"}, Configurations: []configurations.Configuration{c}}
	configs := filepath.Join(t.TempDir(), "configurations.json")
	writeJSON(t, configs, file)
	cold := evenColdSeconds(t, file)
	for _, tc := range []struct {
		name, event    string
		lane, approval bool
		keep           []int
	}{
		{name: "local", keep: []int{1, 3, 4, 5}},
		{name: "pull request", event: "pull_request", keep: []int{1, 5}},
		{name: "lane", event: "pull_request", lane: true, keep: []int{1, 3, 5}},
		{name: "approval", event: "pull_request_review", approval: true, keep: []int{1, 3, 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected := c
			selected.PatternSets = nil
			var targets []target
			var want []string
			for _, i := range tc.keep {
				set := c.PatternSets[i]
				selected.PatternSets = append(selected.PatternSets, set)
				for _, label := range set.Patterns {
					targets = append(targets, target{Label: label})
					want = append(want, label)
				}
			}
			slices.Sort(want)
			payload := filepath.Join(t.TempDir(), "event.json")
			labels := []map[string]string{}
			if tc.lane {
				labels = append(labels, map[string]string{"name": "lane:slow_lane"})
			}
			if tc.approval {
				labels = append(labels, map[string]string{"name": "large-pr"})
			}
			writeJSON(t, payload, map[string]any{
				"pull_request": map[string]any{"labels": labels},
				"review":       map[string]any{"state": "approved", "author_association": "MEMBER"},
			})
			out := filepath.Join(t.TempDir(), "plan.json")
			var stdout, stderr bytes.Buffer
			q := &fakeQuery{answers: map[string][]target{selected.Expression(): targets}}
			status := runWith([]string{"plan", "--quality", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold,
				"--shards-x64", "1", "--shards-arm64", "1", "--base", "HEAD^", "--registry-mode", "head",
				"--event-name", tc.event, "--event-path", payload, "--out", out}, &stdout, &stderr, deps{query: q.query})
			if status != 0 || q.calls != 1 {
				t.Fatalf("exit %d after %d queries: %s", status, q.calls, &stderr)
			}
			p, err := readPlan(out)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Shard) != 1 || len(p.Shard[0].Groups) != 1 || len(p.Browser) != 0 || len(p.Lint) != 0 {
				t.Fatalf("quality plan entries: %+v; want one shard group", p)
			}
			g := p.Shard[0].Groups[0]
			if !slices.Equal(g.Labels, want) || !slices.Equal(g.Flags, c.Flags) {
				t.Errorf("labels %v, flags %v; want %v and %v", g.Labels, g.Flags, want, c.Flags)
			}
			if tc.event != "" && !strings.Contains(stderr.String(), "image/quality (checks) left out: it is full_runs_only") {
				t.Errorf("the plan does not explain the omitted full_runs_only set: %s", &stderr)
			}
			if tc.event == "pull_request" && !tc.lane && !strings.Contains(stderr.String(), "slow/quality (checks) held back; lane:slow_lane") {
				t.Errorf("the plan does not explain the held-back quality set: %s", &stderr)
			}
		})
	}
}

// TestPlanQualityRefusesCatalogWithoutMarks: omitted and false quality marks do not produce an
// empty successful plan. The refusal states the missing marks, runs no query and writes no plan.
func TestPlanQualityRefusesCatalogWithoutMarks(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	for _, mark := range []string{"", `, "quality": false`} {
		t.Run("mark="+mark, func(t *testing.T) {
			configs := filepath.Join(t.TempDir(), "configurations.json")
			raw := `{"configurations":[{"name":"checks","architecture":"x86-64","job":"shard","command":"test","flags":["--test_timeout=900"],"pattern_sets":[{"from":"lint/quality","patterns":["//checks:fast"]` + mark + `}]}]}`
			if err := os.WriteFile(configs, []byte(raw), 0o644); err != nil {
				t.Fatal(err)
			}
			cold := writeColdSeconds(t, t.TempDir(), "checks\t//checks:fast\t1")
			out := filepath.Join(t.TempDir(), "plan.json")
			q := &fakeQuery{}
			var stdout, stderr bytes.Buffer
			status := runWith([]string{"plan", "--quality", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold,
				"--shards-x64", "1", "--shards-arm64", "1", "--base", "HEAD^", "--registry-mode", "head", "--out", out}, &stdout, &stderr, deps{query: q.query})
			if status != 1 || q.calls != 0 || !strings.Contains(stderr.String(), `marks no pattern set "quality": true`) {
				t.Errorf("exit %d after %d queries: %s; want refusal explaining no quality marks", status, q.calls, &stderr)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("a catalog with no quality marks wrote a plan: %v", err)
			}
		})
	}
}

// TestPlacePlacesLongestFirst: place takes the items by seconds, the most first, then by label,
// then by configuration, and gives each to the entry with the fewest seconds so far, the
// lowest-numbered of those that tie, in whatever order it is given them; an entry past the items
// gets none.
func TestPlacePlacesLongestFirst(t *testing.T) {
	items := []item{
		{"//p:a", "c1", 5}, {"//p:b", "c1", 5}, {"//p:c", "c1", 4}, {"//p:d", "c2", 3}, {"//p:e", "c2", 3},
		{"//p:a", "c2", 2}, {"//p:f", "c1", 2}, {"//p:g", "c2", 1}, {"//p:g", "c1", 1},
	}
	want := [][]item{
		{{"//p:a", "c1", 5}, {"//p:e", "c2", 3}, {"//p:g", "c2", 1}},
		{{"//p:b", "c1", 5}, {"//p:a", "c2", 2}, {"//p:f", "c1", 2}},
		{{"//p:c", "c1", 4}, {"//p:d", "c2", 3}, {"//p:g", "c1", 1}},
	}
	for shift := range items {
		given := append(slices.Clone(items[shift:]), items[:shift]...)
		if got := place(given, 3); !reflect.DeepEqual(got, want) {
			t.Errorf("the items rotated by %d are placed\n%v\nwant\n%v", shift, got, want)
		}
		slices.Reverse(given)
		if got := place(given, 3); !reflect.DeepEqual(got, want) {
			t.Errorf("the items rotated by %d and reversed are placed\n%v\nwant\n%v", shift, got, want)
		}
	}
	if got, want := place(items[:2], 4), [][]item{{items[0]}, {items[1]}, nil, nil}; !reflect.DeepEqual(got, want) {
		t.Errorf("two items over four entries are placed %v, want %v", got, want)
	}
}

// TestPlaceIsWithinTheLPTBound: the largest entry place makes holds at most 4/3 - 1/(3m) times
// the seconds of the smallest largest entry any placement over m entries can make (Graham's bound
// for longest processing time first), found here by trying every placement. The first two
// fixtures are the bound's own worst cases, which place meets exactly; the others are cold
// seconds of the kind the cold-seconds file holds.
func TestPlaceIsWithinTheLPTBound(t *testing.T) {
	for _, c := range []struct {
		entries int
		seconds []float64
	}{
		{2, []float64{3, 3, 2, 2, 2}},
		{3, []float64{5, 5, 4, 4, 3, 3, 3}},
		{3, []float64{1093, 852.2, 811.3, 693.9, 684.6, 655.5, 645.8, 624.9, 612.3, 596.3}},
		{4, []float64{400.4, 391.5, 363.1, 339, 337.9, 333.1, 300, 279.3, 120.5, 42, 7.5}},
	} {
		var items []item
		for i, seconds := range c.seconds {
			items = append(items, item{label: fmt.Sprintf("//p:t%02d", i), configuration: "c", seconds: seconds})
		}
		placement := place(items, c.entries)
		var largest float64
		var placed []item
		for _, mine := range placement {
			total := 0.0
			for _, it := range mine {
				total += it.seconds
			}
			largest = max(largest, total)
			placed = append(placed, mine...)
		}
		if !reflect.DeepEqual(sortedItems(placed), sortedItems(items)) {
			t.Errorf("%v over %d entries: placed %v, want each item once", c.seconds, c.entries, placed)
		}
		least := smallestLargestEntry(c.seconds, c.entries)
		if bound := (4.0/3 - 1/(3*float64(c.entries))) * least; largest > bound+1e-9 {
			t.Errorf("%v over %d entries: the largest entry holds %.1f s, above the bound %.1f s of the best placement's %.1f s", c.seconds, c.entries, largest, bound, least)
		}
	}
}

func sortedItems(items []item) []item {
	return slices.SortedFunc(slices.Values(items), func(a, b item) int { return strings.Compare(a.label, b.label) })
}

// smallestLargestEntry is the smallest largest entry any placement of the seconds over the
// entries makes, found by trying them all.
func smallestLargestEntry(seconds []float64, entries int) float64 {
	totals := make([]float64, entries)
	best := math.Inf(1)
	var try func(i int)
	try = func(i int) {
		if i == len(seconds) {
			best = min(best, slices.Max(totals))
			return
		}
		for n := range totals {
			totals[n] += seconds[i]
			if totals[n] < best {
				try(i + 1)
			}
			totals[n] -= seconds[i]
		}
	}
	try(0)
	return best
}

// TestPlanPlacesShardLabelsByColdSeconds: the plan places each architecture's shard labels
// longest first by their rows of the cold-seconds file, gives a label with no row its
// configuration's median row and a label of a configuration with no row its architecture's, prints
// each entry's cold seconds summed and how many labels have no row, appends the entries' seconds
// to --summary, writes no field the plan file did not hold, and places the same labels the same
// way in whatever order the configurations and the query give them.
func TestPlanPlacesShardLabelsByColdSeconds(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	shard := func(name, architecture string) configurations.Configuration {
		return configurations.Configuration{Name: name, Architecture: architecture, Job: "shard", Command: "test", Flags: []string{"--test_timeout=900"},
			PatternSets: []configurations.PatternSet{{From: name + "/unit", Patterns: []string{"//" + name + "/..."}}}}
	}
	file := configurations.File{Configurations: []configurations.Configuration{
		shard("x", "x86-64"), shard("x-race", "x86-64"), shard("y", "arm64"), shard("y-new", "arm64"),
		{Name: "browser-alone", Architecture: "x86-64", Job: "browser", BrowserJob: "alone", Command: "test", Flags: []string{},
			PatternSets: []configurations.PatternSet{{From: "dispatch-browser/alone", Patterns: []string{"//web:a"}}}},
		{Name: "lint", Architecture: "arm64", Job: "lint", Command: "test", Flags: []string{},
			PatternSets: []configurations.PatternSet{{From: "lint/lint", Patterns: []string{"//lint:a"}}}},
	}}
	answers := map[string][]target{}
	for _, c := range file.Configurations {
		var got []target
		for _, label := range map[string][]string{
			"x": {"//x:a", "//x:b", "//x:c", "//x:d", "//x:e"}, "x-race": {"//x:a", "//xr:z"},
			"y": {"//y:a", "//y:b", "//y:c", "//y:d"}, "y-new": {"//yn:a"}, "browser-alone": {"//web:a"}, "lint": {"//lint:a"},
		}[c.Name] {
			got = append(got, target{Label: label})
		}
		answers[c.Expression()] = got
	}
	// //y:d costs y's median row, 40; //yn:a arm64's, the mean of 20 and 40; //web:a x86-64's, 50.
	cold := writeColdSeconds(t, t.TempDir(),
		"x\t//x:a\t100", "x\t//x:b\t60", "x\t//x:c\t50", "x\t//x:d\t40", "x\t//x:e\t10", "x-race\t//x:a\t70", "x-race\t//xr:z\t30",
		"y\t//y:a\t90", "y\t//y:b\t20", "y\t//y:c\t40", "lint\t//lint:a\t15")
	run := func(file configurations.File, answers map[string][]target) (*shardPlan, []byte, string, string) {
		t.Helper()
		configs := filepath.Join(t.TempDir(), "configurations.json")
		writeJSON(t, configs, file)
		dir := t.TempDir()
		out, summary := filepath.Join(dir, "shard-plan.json"), filepath.Join(dir, "summary.md")
		if err := os.WriteFile(summary, []byte("An earlier step's summary.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		if status := runWith([]string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "2", "--shards-arm64", "3", "--base", "HEAD^", "--registry-mode", "head", "--summary", summary, "--out", out}, &stdout, &stderr, deps{query: (&fakeQuery{answers: answers}).query}); status != 0 {
			t.Fatalf("exit %d: %s", status, &stderr)
		}
		p, err := readPlan(out)
		if err != nil {
			t.Fatal(err)
		}
		p.QuerySeconds = 0
		raw, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		written, err := os.ReadFile(summary)
		if err != nil {
			t.Fatal(err)
		}
		return p, raw, stderr.String(), string(written)
	}
	p, raw, log, summary := run(file, answers)

	got := map[string]map[string][]string{}
	for _, e := range p.entries() {
		got[e.Entry] = map[string][]string{}
		for _, g := range e.Groups {
			got[e.Entry][g.Configuration] = g.Labels
		}
	}
	want := map[string]map[string][]string{
		"x86-64-1": {"x": {"//x:a", "//x:c"}, "x-race": {"//xr:z"}},
		"x86-64-2": {"x": {"//x:b", "//x:d", "//x:e"}, "x-race": {"//x:a"}},
		"arm64-1":  {"y": {"//y:a"}},
		"arm64-2":  {"y": {"//y:c"}, "y-new": {"//yn:a"}},
		"arm64-3":  {"y": {"//y:b", "//y:d"}},
		"alone":    {"browser-alone": {"//web:a"}},
		"lint":     {"lint": {"//lint:a"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the plan places\n%v\nwant\n%v", got, want)
	}
	for _, line := range []string{
		"bazel-shards: x86-64-1 (ubuntu-24.04): 3 labels in 2 configuration groups, 180 predicted cold Bazel seconds\n",
		"bazel-shards: x86-64-2 (ubuntu-24.04): 4 labels in 2 configuration groups, 180 predicted cold Bazel seconds\n",
		"bazel-shards: arm64-1 (ubuntu-24.04-arm): 1 labels in 1 configuration groups, 90 predicted cold Bazel seconds\n",
		"bazel-shards: arm64-2 (ubuntu-24.04-arm): 2 labels in 2 configuration groups, 70 predicted cold Bazel seconds\n",
		"bazel-shards: arm64-3 (ubuntu-24.04-arm): 2 labels in 1 configuration groups, 60 predicted cold Bazel seconds\n",
		"bazel-shards: alone (ubuntu-24.04): 1 labels in 1 configuration groups, 50 predicted cold Bazel seconds\n",
		"bazel-shards: lint (ubuntu-24.04-arm): 1 labels in 1 configuration groups, 15 predicted cold Bazel seconds\n",
		"bazel-shards: 3 of the plan's 14 labels have no row in " + cold + ";",
	} {
		if !strings.Contains(log, line) {
			t.Errorf("the run did not print %q:\n%s", line, log)
		}
	}
	for _, part := range []string{
		"An earlier step's summary.\n### Each entry's predicted cold Bazel seconds\n",
		"3 of the plan's 14 labels have no row there",
		"| x86-64-1 | ubuntu-24.04 | 3 | 2 | 180 |\n| x86-64-2 | ubuntu-24.04 | 4 | 2 | 180 |\n| arm64-1 | ubuntu-24.04-arm | 1 | 1 | 90 |\n",
		"| lint | ubuntu-24.04-arm | 1 | 1 | 15 |\n",
	} {
		if !strings.Contains(summary, part) {
			t.Errorf("the summary does not hold %q:\n%s", part, summary)
		}
	}

	// The plan file holds the fields it held before, and no seconds of an entry.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if keys := slices.Sorted(maps.Keys(fields)); !slices.Equal(keys, []string{"browser", "ci_base_sha", "head", "lint", "query_seconds", "registry_mode", "shard"}) {
		t.Errorf("the plan file's fields are %v", keys)
	}
	var shards []map[string]json.RawMessage
	if err := json.Unmarshal(fields["shard"], &shards); err != nil {
		t.Fatal(err)
	}
	for _, e := range shards {
		if keys := slices.Sorted(maps.Keys(e)); !slices.Equal(keys, []string{"architecture", "entry", "groups", "runs_on"}) {
			t.Errorf("a shard entry's fields are %v", keys)
		}
	}

	// The same labels, given in another order, are placed the same way.
	reversed := file
	reversed.Configurations = slices.Clone(file.Configurations)
	slices.Reverse(reversed.Configurations)
	backwards := map[string][]target{}
	for expr, targets := range answers {
		backwards[expr] = slices.Clone(targets)
		slices.Reverse(backwards[expr])
	}
	if again, _, _, _ := run(reversed, backwards); !reflect.DeepEqual(again, p) {
		t.Errorf("the configurations and labels in reverse order give\n%+v\nwant\n%+v", again, p)
	}
}

// TestPlanCarriesRestoresIntoTheShardEntriesThatNeedThem: a shard entry carries the restores its
// groups' configurations declare, once however many of its groups declare them, and an entry
// none of whose groups declares one holds no restores field, so its matrix entry asks for
// nothing; the plan reads back with the field.
func TestPlanCarriesRestoresIntoTheShardEntriesThatNeedThem(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	shard := func(name, architecture string, restores ...string) configurations.Configuration {
		return configurations.Configuration{Name: name, Architecture: architecture, Job: "shard", Command: "test", Flags: []string{"--test_timeout=900"}, Restores: restores,
			PatternSets: []configurations.PatternSet{{From: name + "/unit", Patterns: []string{"//" + name + "/..."}}}}
	}
	file := configurations.File{Configurations: []configurations.Configuration{
		shard("corpus", "x86-64", "airlock-fuzz"), shard("corpus-too", "x86-64", "airlock-fuzz"), shard("x", "x86-64"), shard("y", "arm64"),
		{Name: "lint", Architecture: "arm64", Job: "lint", Command: "test", Flags: []string{},
			PatternSets: []configurations.PatternSet{{From: "lint/lint", Patterns: []string{"//lint:a"}}}},
	}}
	configs := filepath.Join(t.TempDir(), "configurations.json")
	writeJSON(t, configs, file)
	answers := map[string][]target{}
	for _, c := range file.Configurations {
		var got []target
		for _, label := range map[string][]string{
			"corpus": {"//n:a"}, "corpus-too": {"//n:b"}, "x": {"//x:a", "//x:b", "//x:c"}, "y": {"//y:a"}, "lint": {"//lint:a"},
		}[c.Name] {
			got = append(got, target{Label: label})
		}
		answers[c.Expression()] = got
	}
	// Longest first over two x86-64 entries: //n:a (100) goes to x86-64-1, //x:a (60) and //x:b
	// (50) to x86-64-2, then //n:b (10) and //x:c (5) to x86-64-1, so x86-64-1 holds both groups
	// that declare airlock-fuzz beside one that declares none, and x86-64-2 neither.
	cold := writeColdSeconds(t, t.TempDir(),
		"corpus\t//n:a\t100", "corpus-too\t//n:b\t10", "x\t//x:a\t60", "x\t//x:b\t50", "x\t//x:c\t5", "y\t//y:a\t20", "lint\t//lint:a\t15")
	out := filepath.Join(t.TempDir(), "shard-plan.json")
	var stdout, stderr bytes.Buffer
	if status := runWith([]string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "2", "--shards-arm64", "1", "--base", "HEAD^", "--registry-mode", "head", "--out", out}, &stdout, &stderr, deps{query: (&fakeQuery{answers: answers}).query}); status != 0 {
		t.Fatalf("exit %d: %s", status, &stderr)
	}
	p, err := readPlan(out)
	if err != nil {
		t.Fatal(err)
	}
	groups := map[string][]string{}
	for _, e := range p.entries() {
		for _, g := range e.Groups {
			groups[e.Entry] = append(groups[e.Entry], g.Configuration)
		}
	}
	if want := map[string][]string{"x86-64-1": {"corpus", "corpus-too", "x"}, "x86-64-2": {"x"}, "arm64-1": {"y"}, "lint": {"lint"}}; !reflect.DeepEqual(groups, want) {
		t.Fatalf("the entries' groups are %v, want %v", groups, want)
	}

	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var written struct {
		Shard []map[string]json.RawMessage `json:"shard"`
		Lint  []map[string]json.RawMessage `json:"lint"`
	}
	if err := json.Unmarshal(raw, &written); err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, e := range append(written.Shard, written.Lint...) {
		var name string
		if err := json.Unmarshal(e["entry"], &name); err != nil {
			t.Fatal(err)
		}
		got[name] = nil
		if held, ok := e["restores"]; ok {
			var restores []string
			if err := json.Unmarshal(held, &restores); err != nil {
				t.Fatal(err)
			}
			got[name] = append([]string{}, restores...)
		}
	}
	if want := map[string][]string{"x86-64-1": {"airlock-fuzz"}, "x86-64-2": nil, "arm64-1": nil, "lint": nil}; !reflect.DeepEqual(got, want) {
		t.Errorf("the plan file's entries hold the restores %v, want %v (nil: no restores field)", got, want)
	}
	for _, e := range p.entries() {
		if want := got[e.Entry]; !reflect.DeepEqual(e.Restores, want) {
			t.Errorf("%s reads back with the restores %v, want %v", e.Entry, e.Restores, want)
		}
	}
}

// TestPlanCarriesTheAirlockFuzzRestoreIntoTheEntryThatHoldsItsConfiguration: both arm64 entries
// hold other model labels, but only the entry holding the airlock configuration restores its
// corpus. The plan and label files are written and read through the plan CLI.
func TestPlanCarriesTheAirlockFuzzRestoreIntoTheEntryThatHoldsItsConfiguration(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	shard := func(name, architecture string, restores ...string) configurations.Configuration {
		return configurations.Configuration{Name: name, Architecture: architecture, Job: "shard", Command: "test", Flags: []string{"--test_timeout=1500"}, Restores: restores,
			PatternSets: []configurations.PatternSet{{From: name + "/unit", Patterns: []string{"//" + name + "/..."}}}}
	}
	file := configurations.File{Configurations: []configurations.Configuration{
		shard("formal-models", "arm64"), shard("formal-models-airlock", "arm64", "airlock-fuzz"), shard("y", "arm64"), shard("x", "x86-64"),
		{Name: "lint", Architecture: "arm64", Job: "lint", Command: "test", Flags: []string{},
			PatternSets: []configurations.PatternSet{{From: "lint/lint", Patterns: []string{"//lint:a"}}}},
	}}
	configs := filepath.Join(t.TempDir(), "configurations.json")
	writeJSON(t, configs, file)
	held := map[string][]string{
		"formal-models": {"//m:fixture", "//m:sim", "//m:validate"}, "formal-models-airlock": {"//tests/models:airlock_ci_test"},
		"y": {"//y:a", "//y:b"}, "x": {"//x:a"}, "lint": {"//lint:a"},
	}
	answers := map[string][]target{}
	for _, c := range file.Configurations {
		var got []target
		for _, label := range held[c.Name] {
			got = append(got, target{Label: label})
		}
		answers[c.Expression()] = got
	}
	// Longest first: the airlock (157) goes to arm64-1, //y:a (100) and //y:b (60) to arm64-2,
	// //m:fixture (17) to arm64-1, then //m:sim (3) and //m:validate (1) to arm64-2. Each entry
	// holds a formal-models group; arm64-1 alone holds the airlock's.
	cold := writeColdSeconds(t, t.TempDir(),
		"formal-models\t//m:fixture\t17", "formal-models\t//m:sim\t3", "formal-models\t//m:validate\t1",
		"formal-models-airlock\t//tests/models:airlock_ci_test\t157", "y\t//y:a\t100", "y\t//y:b\t60", "x\t//x:a\t10", "lint\t//lint:a\t15")
	out := filepath.Join(t.TempDir(), "shard-plan.json")
	var stdout, stderr bytes.Buffer
	if status := runWith([]string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "1", "--shards-arm64", "2", "--base", "HEAD^", "--registry-mode", "head", "--out", out}, &stdout, &stderr, deps{query: (&fakeQuery{answers: answers}).query}); status != 0 {
		t.Fatalf("exit %d: %s", status, &stderr)
	}
	p, err := readPlan(out)
	if err != nil {
		t.Fatal(err)
	}
	groups, restores := map[string][]string{}, map[string][]string{}
	for _, e := range p.Shard {
		for _, g := range e.Groups {
			groups[e.Entry] = append(groups[e.Entry], g.Configuration)
		}
		restores[e.Entry] = e.Restores
	}
	if want := map[string][]string{"arm64-1": {"formal-models", "formal-models-airlock"}, "arm64-2": {"formal-models", "y"}, "x86-64-1": {"x"}}; !reflect.DeepEqual(groups, want) {
		t.Fatalf("the shard entries' groups are %v, want %v", groups, want)
	}
	if want := map[string][]string{"arm64-1": {"airlock-fuzz"}, "arm64-2": nil, "x86-64-1": nil}; !reflect.DeepEqual(restores, want) {
		t.Errorf("the shard entries read back with the restores %v, want %v", restores, want)
	}
}

// TestColdSecondsCostAnUnlistedLabelItsConfigurationsMedian: a label with a row costs its row; one
// without costs its configuration's median row (the mean of the middle two of an even number), or
// its architecture's where the configuration has no row.
func TestColdSecondsCostAnUnlistedLabelItsConfigurationsMedian(t *testing.T) {
	shard := func(name string) configurations.Configuration {
		return configurations.Configuration{Name: name, Architecture: "x86-64", Job: "shard", Command: "test"}
	}
	file := &configurations.File{Configurations: []configurations.Configuration{shard("odd"), shard("even"), shard("none")}}
	costs, err := readColdSeconds(writeColdSeconds(t, t.TempDir(),
		"odd\t//p:a\t70", "odd\t//p:b\t10", "odd\t//p:c\t20", "even\t//p:a\t9", "even\t//p:b\t5"), file)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		configuration, label string
		seconds              float64
		listed               bool
	}{
		{"odd", "//p:a", 70, true},
		{"odd", "//p:z", 20, false},
		{"even", "//p:b", 5, true},
		{"even", "//p:z", 7, false},
		{"none", "//p:a", 10, false},
	} {
		if seconds, listed := costs.cost(shard(c.configuration), c.label); seconds != c.seconds || listed != c.listed {
			t.Errorf("%s of %s costs %v s, listed %t; want %v s, listed %t", c.label, c.configuration, seconds, listed, c.seconds, c.listed)
		}
	}
}

// TestPlanRefusesABadColdSecondsFile: a cold-seconds file the plan cannot read, or one with a row
// it cannot use, is refused before any query, with the reason, and no plan is written.
func TestPlanRefusesABadColdSecondsFile(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	configs, _, _ := sampleConfigurations(t, root)
	const header = coldSecondsHeader + "\n"
	const row = "x86-64\t//pkg/a/one:t00_test\t10\tsource\narm64\t//pkg/f:t00_test\t10\tsource\n"
	for _, c := range []struct {
		why, content, refusal string
	}{
		{"is empty", "", "holds no header"},
		{"holds comments alone", "# a comment\n", "holds no header"},
		{"has another header", "configuration\tlabel\tseconds\n" + row, "the first line that is no comment must be the header"},
		{"has a row of three fields", header + "x86-64\t//pkg/a/one:t00_test\t10\n" + row, "line 2 holds 3 tab-separated fields"},
		{"has a blank line", header + row + "\n", "line 4 holds 1 tab-separated fields"},
		{"names no configuration of the file", header + row + "x86-64-gone\t//pkg/a/one:t00_test\t10\tsource\n", `line 4 names the configuration "x86-64-gone"`},
		{"names no label", header + row + "x86-64\tpkg/a/one:t01_test\t10\tsource\n", `"pkg/a/one:t01_test", which is no label`},
		{"gives no number", header + row + "x86-64\t//pkg/a/one:t01_test\tfast\tsource\n", `"fast" seconds, not a number of 0 or more`},
		{"gives a negative number", header + row + "x86-64\t//pkg/a/one:t01_test\t-1\tsource\n", `"-1" seconds, not a number of 0 or more`},
		{"gives NaN", header + row + "x86-64\t//pkg/a/one:t01_test\tNaN\tsource\n", `"NaN" seconds, not a number of 0 or more`},
		{"gives an infinity", header + row + "x86-64\t//pkg/a/one:t01_test\t+Inf\tsource\n", `"+Inf" seconds, not a number of 0 or more`},
		{"names no source", header + row + "x86-64\t//pkg/a/one:t01_test\t10\t \n", "line 4 names no source"},
		{"lists a label twice", header + row + "x86-64\t//pkg/a/one:t00_test\t12\tsource\n", "line 4 is a second row of //pkg/a/one:t00_test of x86-64"},
		{"has no row of an arm64 configuration", header + "x86-64\t//pkg/a/one:t00_test\t10\tsource\n", "holds no row of an arm64 configuration"},
	} {
		cold := filepath.Join(t.TempDir(), "cold-seconds.tsv")
		if err := os.WriteFile(cold, []byte(c.content), 0o644); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(t.TempDir(), "shard-plan.json")
		q := &fakeQuery{}
		var stdout, stderr bytes.Buffer
		status := runWith([]string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "1", "--shards-arm64", "1", "--base", "HEAD^", "--registry-mode", "head", "--out", out}, &stdout, &stderr, deps{query: q.query})
		if status != 2 || q.calls != 0 || !strings.Contains(stderr.String(), c.refusal) {
			t.Errorf("a cold-seconds file that %s: exit %d after %d queries, stderr %q; want 2 before any, naming %q", c.why, status, q.calls, stderr.String(), c.refusal)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Errorf("a cold-seconds file that %s still wrote a plan: %v", c.why, err)
		}
	}
	for _, args := range [][]string{
		{"--cold-seconds", filepath.Join(t.TempDir(), "missing.tsv")},
		{},
	} {
		q := &fakeQuery{}
		var stdout, stderr bytes.Buffer
		status := runWith(append([]string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--shards-x64", "1", "--shards-arm64", "1", "--base", "HEAD^", "--registry-mode", "head", "--out", filepath.Join(t.TempDir(), "p.json")}, args...), &stdout, &stderr, deps{query: q.query})
		if status != 2 || q.calls != 0 {
			t.Errorf("flags %q: exit %d after %d queries, stderr %q; want 2 before any query", args, status, q.calls, stderr.String())
		}
		if len(args) != 0 && !strings.Contains(stderr.String(), args[1]) {
			t.Errorf("flags %q: stderr %q; want refusal naming the missing file %q", args, stderr.String(), args[1])
		}
	}
}

// TestPlanBaseAndPreviousUseExplicitInputs: event policy cannot override the checked-out commit
// or the base and registry mode given as flags. Ambient GitHub inputs do not affect those keys.
func TestPlanBaseAndPreviousUseExplicitInputs(t *testing.T) {
	root, commits := gitRepo(t, "older", "base", "head")
	configs, cold, answers := sampleConfigurations(t, root)
	event := filepath.Join(t.TempDir(), "event.json")
	writeJSON(t, event, map[string]any{
		"inputs":       map[string]any{"two-builds-previous": commits[0], "migration-base": commits[0]},
		"pull_request": map[string]any{"number": 7, "base": map[string]any{"sha": commits[0]}},
		"merge_group":  map[string]any{"base_sha": commits[0], "head_sha": commits[0]},
	})
	run := func(env map[string]string) *shardPlan {
		t.Helper()
		for _, name := range []string{"GITHUB_EVENT_PATH", "GITHUB_EVENT_NAME", "GITHUB_REF", "GITHUB_SHA", "GITHUB_BASE_REF", "GITHUB_HEAD_REF", "GITHUB_REF_NAME", "INPUT_TWO-BUILDS-PREVIOUS", "INPUT_MIGRATION-BASE"} {
			t.Setenv(name, env[name])
		}
		out := filepath.Join(t.TempDir(), "shard-plan.json")
		var stdout, stderr bytes.Buffer
		if status := runWith([]string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "2", "--shards-arm64", "2", "--base", commits[1], "--registry-mode", "head", "--out", out}, &stdout, &stderr, deps{query: (&fakeQuery{answers: answers}).query}); status != 0 {
			t.Fatalf("exit %d: %s", status, stderr.String())
		}
		p, err := readPlan(out)
		if err != nil {
			t.Fatal(err)
		}
		p.QuerySeconds = 0
		return p
	}
	quiet := run(nil)
	for _, env := range []map[string]string{
		{"GITHUB_EVENT_PATH": event, "GITHUB_EVENT_NAME": "pull_request", "GITHUB_REF": "refs/pull/7/merge", "GITHUB_SHA": commits[0], "GITHUB_BASE_REF": "main", "GITHUB_HEAD_REF": "feature"},
		{"GITHUB_EVENT_PATH": event, "GITHUB_EVENT_NAME": "merge_group", "GITHUB_REF": "refs/heads/gh-readonly-queue/main/pr-7-" + commits[0], "GITHUB_SHA": commits[1]},
		{"GITHUB_EVENT_PATH": event, "GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_REF": "refs/heads/feature", "GITHUB_SHA": commits[0], "INPUT_TWO-BUILDS-PREVIOUS": commits[0], "INPUT_MIGRATION-BASE": commits[0]},
	} {
		if got := run(env); !reflect.DeepEqual(got, quiet) {
			t.Errorf("under %v the plan is\n%+v\nand with no event it is\n%+v", env, got, quiet)
		}
	}
	if quiet.Head != commits[2] || quiet.CIBaseSHA != commits[1] {
		t.Errorf("head %s, base %s; want the checked-out commit %s and the base the flag names, %s", quiet.Head, quiet.CIBaseSHA, commits[2], commits[1])
	}
	if quiet.RegistryMode != "head" {
		t.Errorf("the normalized mode is %q, want head even under a merge-group event", quiet.RegistryMode)
	}
	if quiet.TwoBuildsPrevious != nil {
		t.Errorf("a plan no flag names a previous build for holds %+v", quiet.TwoBuildsPrevious)
	}

	// Another base and the manual-main mode come only through their flags, not the event.
	out := filepath.Join(t.TempDir(), "shard-plan.json")
	var stdout, stderr bytes.Buffer
	if status := runWith([]string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "2", "--shards-arm64", "2", "--base", commits[0][:12], "--registry-mode", "merged-range", "--out", out}, &stdout, &stderr, deps{query: (&fakeQuery{answers: answers}).query}); status != 0 {
		t.Fatalf("exit %d: %s", status, stderr.String())
	}
	p, err := readPlan(out)
	if err != nil {
		t.Fatal(err)
	}
	if p.CIBaseSHA != commits[0] {
		t.Errorf("with --base the base is %s, want %s", p.CIBaseSHA, commits[0])
	}
	if p.RegistryMode != "merged-range" {
		t.Errorf("registry mode is %q, want merged-range", p.RegistryMode)
	}
}

func TestPlanRequiresDeclaredBaseAndMode(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	configs, cold, _ := sampleConfigurations(t, root)
	for _, flags := range [][]string{
		{"--registry-mode", "head"},
		{"--base", "", "--registry-mode", "head"},
		{"--base", "HEAD^"},
		{"--base", "HEAD^", "--registry-mode", "event-name"},
	} {
		out := filepath.Join(t.TempDir(), "shard-plan.json")
		args := []string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "1", "--shards-arm64", "1", "--out", out}
		q := &fakeQuery{}
		var stdout, stderr bytes.Buffer
		status := runWith(append(args, flags...), &stdout, &stderr, deps{query: q.query})
		if status != 2 || q.calls != 0 {
			t.Errorf("flags %q: exit %d after %d queries, want 2 before any: %s", flags, status, q.calls, stderr.String())
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Errorf("flags %q wrote a plan without a declared base or mode: %v", flags, err)
		}
	}
}

// TestShardPlanRoundTrip: the plan a run writes, label files included, reads back as the same
// plan, and writing what was read gives the same bytes.
func TestShardPlanRoundTrip(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	configs, cold, answers := sampleConfigurations(t, root)
	out := filepath.Join(t.TempDir(), "shard-plan.json")
	var stdout, stderr bytes.Buffer
	if status := runWith([]string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "6", "--shards-arm64", "4", "--base", "HEAD^", "--registry-mode", "head", "--out", out}, &stdout, &stderr, deps{query: (&fakeQuery{answers: answers}).query}); status != 0 {
		t.Fatalf("exit %d: %s", status, stderr.String())
	}
	first, err := readPlan(out)
	if err != nil {
		t.Fatal(err)
	}
	first.TwoBuildsPrevious = &previousBuild{Named: "legion-envoy-v30.12.0", Commit: strings.Repeat("a", 40), SHA256: strings.Repeat("b", 64)}
	again := filepath.Join(t.TempDir(), "shard-plan.json")
	if err := writePlan(again, first); err != nil {
		t.Fatal(err)
	}
	second, err := readPlan(again)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Errorf("the plan read back differs:\n%+v\n%+v", first, second)
	}
	if len(everyPlaced(second)) == 0 {
		t.Errorf("the plan read back holds no label")
	}
	third := filepath.Join(t.TempDir(), "shard-plan.json")
	if err := writePlan(third, second); err != nil {
		t.Fatal(err)
	}
	a, _ := os.ReadFile(again)
	b, _ := os.ReadFile(third)
	if !bytes.Equal(a, b) {
		t.Errorf("writing the plan read back gives other bytes:\n%s\n%s", a, b)
	}
	// A label file that no longer holds its group's count is refused, not read as another plan.
	g := second.Shard[0].Groups[0]
	if err := os.WriteFile(filepath.Join(filepath.Dir(third), g.LabelsFile), []byte("//only:one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if g.Count != 1 {
		if _, err := readPlan(third); err == nil {
			t.Errorf("a label file that disagrees with its count was read")
		}
	}
}

// TestPlanRefusesABadConfiguration: a configuration file the plan cannot run as written is refused
// before any query, with the reason.
func TestPlanRefusesABadConfiguration(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	good := configurations.Configuration{Name: "arm64", Architecture: "arm64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=900"}, PatternSets: []configurations.PatternSet{{From: "a/a", Patterns: []string{"//a:all"}}}}
	cold := evenColdSeconds(t, configurations.File{Configurations: []configurations.Configuration{good}})
	for _, c := range []struct {
		why    string
		change func(*configurations.Configuration)
	}{
		{"names no architecture of a runner", func(c *configurations.Configuration) { c.Architecture = "riscv" }},
		{"runs bazel", func(c *configurations.Configuration) { c.Command = "run" }},
		{"is no job", func(c *configurations.Configuration) { c.Job = "nightly" }},
		{"is no browser job", func(c *configurations.Configuration) { c.Job, c.BrowserJob = "browser", "mobile" }},
		{"names no target", func(c *configurations.Configuration) { c.PatternSets = nil }},
		{"takes its value from the workflow", func(c *configurations.Configuration) { c.Flags = []string{"--test_env=X=${{ github.sha }}"} }},
		{"names a filter and a tag", func(c *configurations.Configuration) { c.Tag, c.Flags = "memory", []string{"--test_filter=^(TestA)$"} }},
		{"is no tag a configuration may run alone", func(c *configurations.Configuration) { c.Tag = "demo" }},
		{"starts with a subtraction", func(c *configurations.Configuration) { c.PatternSets[0].Patterns = []string{"-//a:b"} }},
	} {
		bad := good
		bad.PatternSets = []configurations.PatternSet{{From: "a/a", Patterns: []string{"//a:all"}}}
		c.change(&bad)
		path := filepath.Join(t.TempDir(), "configurations.json")
		writeJSON(t, path, configurations.File{Configurations: []configurations.Configuration{bad}})
		q := &fakeQuery{}
		var stdout, stderr bytes.Buffer
		status := runWith([]string{"plan", "--root", root, "--configurations", path, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "1", "--shards-arm64", "1", "--base", "HEAD^", "--registry-mode", "head", "--out", filepath.Join(t.TempDir(), "p.json")}, &stdout, &stderr, deps{query: q.query})
		if status != 2 || q.calls != 0 {
			t.Errorf("a configuration that %s: exit %d after %d queries, want 2 before any; stderr %s", c.why, status, q.calls, stderr.String())
		}
	}
	path := filepath.Join(t.TempDir(), "configurations.json")
	writeJSON(t, path, configurations.File{Configurations: []configurations.Configuration{good, good}})
	var stdout, stderr bytes.Buffer
	if status := runWith([]string{"plan", "--root", root, "--configurations", path, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "1", "--shards-arm64", "1", "--base", "HEAD^", "--registry-mode", "head", "--out", filepath.Join(t.TempDir(), "p.json")}, &stdout, &stderr, deps{query: (&fakeQuery{}).query}); status != 2 {
		t.Errorf("two configurations of one name: exit %d, want 2", status)
	}
	// A configuration whose query gives no target fails the run: a pattern that names nothing is a
	// mistake, never an empty job.
	writeJSON(t, path, configurations.File{Configurations: []configurations.Configuration{good}})
	q := &fakeQuery{answers: map[string][]target{good.Expression(): nil}}
	if status := runWith([]string{"plan", "--root", root, "--configurations", path, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "1", "--shards-arm64", "1", "--base", "HEAD^", "--registry-mode", "head", "--out", filepath.Join(t.TempDir(), "p.json")}, &stdout, &stderr, deps{query: q.query}); status != 1 {
		t.Errorf("a configuration of no target: exit %d, want 1", status)
	}
}

// TestPlanRefusesAShardTestTimeoutTheJobEndsFirst: a shard configuration that states no
// --test_timeout, or whose --test_timeout has a value at or above the fixture workflow's shard
// deadline, is refused before any query, and the refusal names the configuration and why.
// A configuration whose every value is under that deadline is taken.
func TestPlanRefusesAShardTestTimeoutTheJobEndsFirst(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	for _, c := range []struct {
		name  string
		flags []string
		// refusal is what the refusal says after the configuration's name; "" for one taken.
		refusal string
	}{
		{"arm64-race-3600", []string{"--config=race", "--test_timeout=3600"}, "has --test_timeout=3600"},
		{"arm64-race-3000", []string{"--config=race", "--test_timeout=3000"}, ""},
		{"arm64-eternal-3600", []string{"--test_timeout=60,300,900,3600"}, "has --test_timeout=60,300,900,3600"},
		{"arm64-eternal-1800", []string{"--test_timeout=60,300,900,1800"}, ""},
		{"arm64-no-timeout", []string{"--config=race"}, "runs in the job shard and states no --test_timeout"},
	} {
		t.Run(c.name, func(t *testing.T) {
			config := configurations.Configuration{Name: c.name, Architecture: "arm64", Job: "shard", Command: "test", Flags: c.flags,
				PatternSets: []configurations.PatternSet{{From: "a/a", Patterns: []string{"//a:a_test"}}}}
			file := configurations.File{Configurations: []configurations.Configuration{config}}
			path := filepath.Join(t.TempDir(), "configurations.json")
			writeJSON(t, path, file)
			q := &fakeQuery{answers: map[string][]target{config.Expression(): {{Label: "//a:a_test"}}}}
			var stdout, stderr bytes.Buffer
			status := runWith([]string{"plan", "--root", root, "--configurations", path, "--workflow", writeWorkflow(t), "--cold-seconds", evenColdSeconds(t, file), "--shards-x64", "1", "--shards-arm64", "1", "--base", "HEAD^", "--registry-mode", "head", "--out", filepath.Join(t.TempDir(), "p.json")}, &stdout, &stderr, deps{query: q.query})
			if c.refusal == "" {
				if status != 0 {
					t.Errorf("flags %q: exit %d, want 0; stderr %s", c.flags, status, stderr.String())
				}
				return
			}
			if want := fmt.Sprintf("configuration %q %s", c.name, c.refusal); status != 2 || q.calls != 0 || !strings.Contains(stderr.String(), want) {
				t.Errorf("flags %q: exit %d after %d queries, want 2 before any, saying %s; stderr %s", c.flags, status, q.calls, want, stderr.String())
			}
		})
	}
}

func writePreviousPin(t *testing.T, root, previous string) {
	t.Helper()
	file := filepath.Join(root, previousBuildPin)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(previous+"\n"+strings.Repeat("b", 64)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The real planner and query decoders consume the two native query envelopes. The suite metadata
// remains complete on a held-back pull request without adding any suite target to its jobs. The
// suite is the sets that declare dispatch_admission, of a job named pair-builds here; a set of a
// job named dispatch-two-builds that declares no dispatch_admission is no part of it, so the
// suite's query and its input graph name //pair:go_test alone.
func TestPlanRecordsDispatchAdmissionWithoutSelectingWork(t *testing.T) {
	root, commits := gitRepo(t, "previous", "head")
	writePreviousPin(t, root, commits[0])
	file := configurations.File{
		HeldBackSuites: map[string]string{"pair-builds": "pair_builds"},
		Configurations: []configurations.Configuration{
			{Name: "pair", Architecture: "x86-64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=1800"},
				PatternSets: []configurations.PatternSet{
					{From: "dispatch-two-builds/unit", Patterns: []string{"//fast:unit"}},
					{From: "pair-builds/previous", DispatchAdmission: true, Patterns: []string{"//pair:go_test"}},
				}},
			{Name: "pair-same", Architecture: "x86-64", Job: "shard", Command: "test", Flags: []string{"--config=twobuild-same", "--test_timeout=1800"},
				PatternSets: []configurations.PatternSet{{From: "pair-builds/same", DispatchAdmission: true, Patterns: []string{"//pair:go_test"}}}},
		},
	}
	configs := filepath.Join(root, "configurations.json")
	writeJSON(t, configs, file)
	cold := evenColdSeconds(t, file)
	bazel := filepath.Join(root, "bazel-fixture")
	// Fixed query replies, not labels echoed from the command line.
	script := `#!/usr/bin/env bash
set -euo pipefail
if [[ " $* " == *" --output=label "* ]]; then
  [[ "$*" == *'kind("source file", deps(set(//pair:go_test))) union buildfiles(deps(set(//pair:go_test))) union //:MODULE.bazel union //:MODULE.bazel.lock'* ]]
  printf '%s\n' '//pair:input.go' '//pair:data.txt' '//pair:BUILD.bazel' '//bazel:rules.bzl' '//:MODULE.bazel' '//:MODULE.bazel.lock' '@@external+//:source.go'
  exit 0
fi
query=''
for arg; do case "$arg" in --query_file=*) query=$(cat "${arg#*=}");; esac; done
if [[ "$query" == *'//fast:unit'* ]]; then
  printf '%s\n' '{"type":"RULE","rule":{"name":"//fast:unit"}}'
fi
if [[ "$query" == *'//pair:go_test'* ]]; then
  printf '%s\n' '{"type":"RULE","rule":{"name":"//pair:go_test"}}'
fi
`
	if err := os.WriteFile(bazel, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"merge_group", "pull_request"} {
		t.Run(event, func(t *testing.T) {
			payload := filepath.Join(t.TempDir(), "event.json")
			writeJSON(t, payload, map[string]any{"pull_request": map[string]any{"labels": []string{}}})
			out := filepath.Join(t.TempDir(), "shard-plan.json")
			var stdout, stderr bytes.Buffer
			status := runWith([]string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold,
				"--shards-x64", "2", "--shards-arm64", "1", "--base", commits[0], "--registry-mode", "head",
				"--event-name", event, "--event-path", payload, "--bazel", bazel, "--out", out}, &stdout, &stderr, deps{})
			if status != 0 {
				t.Fatalf("exit %d: %s", status, &stderr)
			}
			p, err := readPlan(out)
			if err != nil {
				t.Fatal(err)
			}
			a := p.DispatchAdmission
			if a == nil || a.SchemaVersion != 1 || len(a.Configurations) != 2 ||
				!slices.Equal(a.Inputs, []string{"MODULE.bazel", "MODULE.bazel.lock", "bazel/rules.bzl", "pair/BUILD.bazel", "pair/data.txt", "pair/input.go"}) {
				t.Fatalf("input graph or full configured suite lost: %+v", a)
			}
			if p.TwoBuildsPrevious == nil || p.TwoBuildsPrevious.Commit != commits[0] || p.TwoBuildsPrevious.SHA256 != strings.Repeat("b", 64) {
				t.Fatalf("effective previous build lost: %+v", p.TwoBuildsPrevious)
			}
			for i, want := range []string{"pair", "pair-same"} {
				c := a.Configurations[i]
				if c.Configuration != want || c.Architecture != "x86-64" || !slices.Equal(c.Labels, []string{"//pair:go_test"}) ||
					!slices.Equal(c.Flags, file.Configurations[i].Flags) {
					t.Fatalf("configured compatibility labels or flags lost: %+v", c)
				}
			}
			placed := everyPlaced(p)
			if event == "pull_request" {
				if len(placed) != 1 || placed[0].label != "//fast:unit" {
					t.Fatalf("admission metadata selected work: %+v", placed)
				}
			} else if len(placed) != 3 {
				t.Fatalf("full run lost configured work: %+v", placed)
			}
		})
	}
	if err := os.Remove(filepath.Join(root, previousBuildPin)); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	out := filepath.Join(t.TempDir(), "shard-plan.json")
	if status := runWith([]string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold,
		"--shards-x64", "2", "--shards-arm64", "1", "--base", commits[0], "--registry-mode", "head",
		"--bazel", bazel, "--out", out}, &stdout, &stderr, deps{}); status != 1 {
		t.Fatalf("missing effective previous pin: exit %d, %s", status, &stderr)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("a missing previous pin still wrote the plan: %v", err)
	}
}

func TestConfigurationCommandsRequireWorkflow(t *testing.T) {
	for _, args := range [][]string{
		{"plan", "--configurations", "configurations.json", "--cold-seconds", "cold.tsv", "--shards-x64", "1", "--shards-arm64", "1", "--base", "HEAD", "--registry-mode", "head", "--out", "plan.json"},
		{"report-skips", "--plan", "plan.json", "--configurations", "configurations.json", "--results", "results"},
	} {
		t.Run(args[0], func(t *testing.T) {
			q := &fakeQuery{}
			var stdout, stderr bytes.Buffer
			status := runWith(args, &stdout, &stderr, deps{query: q.query})
			if status != 2 || q.calls != 0 || !strings.Contains(stderr.String(), "--workflow") {
				t.Fatalf("exit %d after %d queries, stderr %q; want usage refusal naming --workflow", status, q.calls, stderr.String())
			}
		})
	}
}
