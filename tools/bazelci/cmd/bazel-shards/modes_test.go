package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

// plannedOutputs are the six outputs of the changes job that each start one job.
var plannedOutputs = []string{"shard_planned", "browser_planned", "lint_planned", "browser_report_planned", "priority_conflicts_planned", "pr_title_planned"}

// quietSet is the modes file's pattern set whose query gives only a manual target no pattern
// names: a request of quiet has nothing to run.
var quietSet = configurations.PatternSet{From: "quiet/unit", Patterns: []string{"//quiet/..."}}

// modesFixture is a checkout and a configuration file with each kind of work a run can plan:
// shard configurations on both architectures, one of them arm64-envoy, whose database skips
// browser-report counts (report.go's skipSuites); dispatch-two-builds' set, which the release
// comparison plans beside lint's; the embedder with the full lane's and the preview's sets, and
// an alone configuration; lint; and quiet's set. envoy-go, dispatch-browser, dispatch-browser-pr
// and dispatch-two-builds are held back. With two shards an architecture, a full plan's arm64-1
// holds arm64-envoy's labels and arm64-2 arm64's. The checkout's commits are older, floor
// (legion-envoy-v30.11.0), previous (legion-envoy-v30.12.0) and head; a server stands in for
// GitHub's archives. cold is the file's evenColdSeconds, which every run of configs takes.
type modesFixture struct {
	root    string
	commits []string
	file    configurations.File
	configs string
	cold    string
	server  *httptest.Server
}

func newModesFixture(t *testing.T) *modesFixture {
	t.Helper()
	root, commits := gitRepo(t, "older", "floor", "previous", "head")
	git(t, root, "tag", "legion-envoy-v30.11.0", commits[1])
	git(t, root, "tag", "-a", "-m", "release", "legion-envoy-v30.12.0", commits[2])
	writePreviousPin(t, root, commits[0])
	set := func(from string, patterns ...string) configurations.PatternSet {
		return configurations.PatternSet{From: from, Patterns: patterns, DispatchAdmission: from == "dispatch-two-builds/pair"}
	}
	f := &modesFixture{root: root, commits: commits, configs: filepath.Join(root, "configurations.json")}
	f.file = configurations.File{
		HeldBackSuites: map[string]string{"envoy-go": "envoy_go", "dispatch-browser": "dispatch_browser", "dispatch-browser-pr": "dispatch_browser_pr", "dispatch-two-builds": "dispatch_two_builds"},
		Configurations: []configurations.Configuration{
			{Name: "x86-64", Architecture: "x86-64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=300"},
				PatternSets: []configurations.PatternSet{set("fast/unit", "//fast/..."), set("dispatch-two-builds/pair", "//pair:go_test"), quietSet}},
			{Name: "arm64-envoy", Architecture: "arm64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=900"},
				DatabaseSkips: configurations.BrokerSkips, Restores: []string{"airlock-fuzz"}, GitReads: []string{"order", "stamp"},
				PatternSets: []configurations.PatternSet{set("envoy-go/legs", "//envoy/...")}},
			{Name: "arm64", Architecture: "arm64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=300"},
				PatternSets: []configurations.PatternSet{set("fast/arm", "//zarm/...")}},
			{Name: "browser-embedder", Architecture: "x86-64", Job: "browser", BrowserJob: "embedder", Command: "test", Flags: []string{"--test_env=LANG=C.UTF-8"},
				PatternSets: []configurations.PatternSet{set("dispatch-browser/embedder", "//web:embedder"), set("dispatch-browser-pr/embedder", "//web:preview_steps", "//web:embedder")}},
			{Name: "browser-alone", Architecture: "x86-64", Job: "browser", BrowserJob: "alone", Command: "test", Flags: []string{},
				PatternSets: []configurations.PatternSet{set("dispatch-browser/alone", "//web:alone")}},
			{Name: "lint", Architecture: "arm64", Job: "lint", Command: "test", Flags: []string{},
				PatternSets: []configurations.PatternSet{set("lint/steps", "//lint:all"), set("claude/private", "//claude:check")}},
		},
	}
	writeJSON(t, f.configs, f.file)
	f.cold = evenColdSeconds(t, f.file)
	f.server = httptest.NewServer(&archiveServer{hits: map[string]int{}, bodyf: func(commit string) string { return "the archive of " + commit + "\n" }})
	t.Cleanup(f.server.Close)
	return f
}

// query is a setQuery over the modes file, with quiet's set giving only a manual target.
func (f *modesFixture) query() *setQuery {
	q := newSetQuery(&f.file)
	q.answers[setExpression(quietSet)] = []target{{Label: "//quiet:manual_test", Manual: true}}
	return q
}

// deps are the stand-ins of one run: q, Bazel's input graph and GitHub's archives.
func (f *modesFixture) deps(q *setQuery) deps {
	return deps{
		query:  q.query,
		inputs: noInputs,
		archiveURL: func(commit string) string {
			return f.server.URL + "/cybermonklabs/legion/archive/" + commit + ".tar.gz"
		},
		retryWait: 1,
	}
}

// run plans the modes file over q with two shards an architecture and the base older.
func (f *modesFixture) run(t *testing.T, q *setQuery, outputs bool, flags ...string) planRun {
	t.Helper()
	return f.runFile(t, f.configs, q, outputs, flags...)
}

// runFile is run over the configuration file configs: with the fixture's cold seconds where
// configs is the fixture's file, and with runPlanCommand's evenColdSeconds of configs elsewhere.
func (f *modesFixture) runFile(t *testing.T, configs string, q *setQuery, outputs bool, flags ...string) planRun {
	t.Helper()
	cold := ""
	if configs == f.configs {
		cold = f.cold
	}
	return runPlanCommand(t, planArgs{root: f.root, configs: configs, base: f.commits[0], cold: cold, x64: 2, arm64: 2, outputs: outputs, flags: flags}, f.deps(q))
}

// dispatch is the flags of a workflow_dispatch in the given mode, then the others.
func dispatch(mode string, flags ...string) []string {
	return append([]string{"--event-name", "workflow_dispatch", "--dispatch-mode", mode}, flags...)
}

// replacement is the flags of a replacement of a unit of the run whose plan original is.
func replacement(unit, original string) []string {
	flags := dispatch("replacement", "--requested-job", unit)
	if original != "" {
		flags = append(flags, "--replaces-plan", original)
	}
	return flags
}

// entryOf is the entry of a plan's matrix the given name names.
func entryOf(t *testing.T, p *shardPlan, job, name string) entry {
	t.Helper()
	e, ok := p.entry(job, name)
	if !ok {
		t.Fatalf("the plan holds no %s entry %s", job, name)
	}
	return e
}

// sameEntry says whether a replayed entry is the original's: its name, runner and groups, each
// group's configuration, command, flags, wrapper and labels.
func sameEntry(replayed, original entry) bool {
	strip := func(e entry) entry {
		e.Groups = slices.Clone(e.Groups)
		for i := range e.Groups {
			e.Groups[i].LabelsFile = ""
		}
		return e
	}
	return reflect.DeepEqual(strip(replayed), strip(original))
}

// TestDispatchModeSelection: a workflow_dispatch plans by the normalized mode its --dispatch-mode
// names, which it requires, exactly one of all, request, release, replacement, deep and refused:
// all plans every target; request plans only the --requested-job's pattern sets; release, with
// --two-builds-previous, plans only dispatch-two-builds' and lint's sets and records that build;
// replacement replays the one entry --requested-job names from the replaced run's plan
// (--replaces-plan), as it was, with no new query of its labels; deep and refused plan nothing. A
// dispatch with no mode or an unknown one, a request without a job, a job beside all or release,
// a release without a previous build or a request beside one, a mode or a job on another event or
// none, and a replacement of an entry the replaced plan lacks are refused before any work. A local
// plan with no event keeps its full plan, whatever GitHub variables its environment holds.
func TestDispatchModeSelection(t *testing.T) {
	f := newModesFixture(t)
	full := f.query().wantPairs(&f.file, every)

	refused := []struct {
		why   string
		flags []string
	}{
		{"a dispatch with no mode", []string{"--event-name", "workflow_dispatch"}},
		{"a mode that is none of the six", dispatch("full")},
		{"a mode in another case", dispatch("Request", "--requested-job", "fast")},
		{"a request with no job", dispatch("request")},
		{"a job beside all", dispatch("all", "--requested-job", "fast")},
		{"a release with no previous build", dispatch("release")},
		{"a release beside a job", dispatch("release", "--requested-job", "fast", "--two-builds-previous", "legion-envoy-v30.12.0")},
		{"a request beside a previous build", dispatch("request", "--requested-job", "fast", "--two-builds-previous", "legion-envoy-v30.12.0")},
		{"a mode on a merge group", []string{"--event-name", "merge_group", "--dispatch-mode", "request", "--requested-job", "fast"}},
		{"a job on the schedule", []string{"--event-name", "schedule", "--requested-job", "fast"}},
		{"a mode with no event", []string{"--dispatch-mode", "all"}},
	}
	for _, c := range refused {
		t.Run(c.why, func(t *testing.T) {
			q := f.query()
			r := f.run(t, q, false, c.flags...)
			if r.status != 2 || q.calls != 0 || r.wrote {
				t.Errorf("%s: %s after %d queries, plan written %t; want exit 2 before any query and no plan", c.why, r, q.calls, r.wrote)
			}
		})
	}

	t.Run("all", func(t *testing.T) {
		r := f.run(t, f.query(), false, dispatch("all")...)
		if r.status != 0 {
			t.Fatalf("a dispatch of all: %s", r)
		}
		if diff := pairsDiffer(plannedPairs(r.plan), full); diff != "" {
			t.Errorf("a dispatch of all: %s", diff)
		}
	})
	t.Run("request", func(t *testing.T) {
		q := f.query()
		r := f.run(t, q, false, dispatch("request", "--requested-job", "fast")...)
		if r.status != 0 {
			t.Fatalf("a request of fast: %s", r)
		}
		checkRequestedPlan(t, &f.file, "fast", r.plan, q.wantLabels(&f.file, only("fast")), nil, map[string]int{"x86-64": 2, "arm64": 2})
	})
	t.Run("release", func(t *testing.T) {
		r := f.run(t, f.query(), false, dispatch("release", "--two-builds-previous", "legion-envoy-v30.12.0")...)
		if r.status != 0 {
			t.Fatalf("the release comparison: %s", r)
		}
		if diff := pairsDiffer(plannedPairs(r.plan), f.query().wantPairs(&f.file, only("dispatch-two-builds", "lint"))); diff != "" {
			t.Errorf("the release comparison: %s", diff)
		}
		if p := r.plan.TwoBuildsPrevious; p == nil || p.Commit != f.commits[2] {
			t.Errorf("the release comparison records the previous build %+v, want the commit %s", p, f.commits[2])
		}
	})
	t.Run("replacement", func(t *testing.T) {
		original := f.run(t, f.query(), false, "--event-name", "merge_group")
		if original.status != 0 {
			t.Fatalf("the replaced merge group: %s", original)
		}
		lost := entryOf(t, original.plan, "shard", "arm64-2")
		// A new query of arm64's set would give another label: the replay reads none.
		moved := f.query()
		moved.answers[setExpression(f.file.Configurations[2].PatternSets[0])] = []target{{Label: "//zarm:moved_test"}}
		r := f.run(t, moved, false, replacement("shard:arm64-2", original.out)...)
		if r.status != 0 {
			t.Fatalf("a replacement of shard:arm64-2: %s", r)
		}
		if len(r.plan.Shard) != 1 || !sameEntry(r.plan.Shard[0], lost) || len(r.plan.Browser) != 0 || len(r.plan.Lint) != 0 {
			t.Errorf("a replacement of shard:arm64-2 plans %+v; want the replaced run's entry %+v alone", r.plan.entries(), lost)
		}
		unknown := f.run(t, f.query(), false, replacement("shard:arm64-9", original.out)...)
		if unknown.status == 0 || unknown.wrote {
			t.Errorf("a replacement of an entry the replaced plan lacks: %s, plan written %t; want a refusal and no plan", unknown, unknown.wrote)
		}
	})
	for _, mode := range []string{"deep", "refused"} {
		t.Run(mode, func(t *testing.T) {
			r := f.run(t, f.query(), false, dispatch(mode)...)
			if r.status != 0 {
				t.Fatalf("a dispatch of %s: %s", mode, r)
			}
			if len(r.plan.entries()) != 0 {
				t.Errorf("a dispatch of %s plans %+v; want nothing", mode, r.plan.entries())
			}
		})
	}
	t.Run("a local plan with no event", func(t *testing.T) {
		quiet := f.run(t, f.query(), false)
		if quiet.status != 0 {
			t.Fatalf("a local plan: %s", quiet)
		}
		payload := filepath.Join(t.TempDir(), "event.json")
		writeJSON(t, payload, map[string]any{"inputs": map[string]any{"job": "fast", "replaces-run": "1", "reconcile": "true"}})
		for name, value := range map[string]string{
			"GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_EVENT_PATH": payload, "GITHUB_REF": "refs/heads/feature",
			"GITHUB_SHA": f.commits[0], "GITHUB_RUN_ID": "7", "INPUT_JOB": "fast", "INPUT_REPLACES-RUN": "1",
			"INPUT_RECONCILE": "true", "DISPATCH_MODE": "request", "REQUESTED_JOB": "fast",
		} {
			t.Setenv(name, value)
		}
		ambient := f.run(t, f.query(), false)
		if ambient.status != 0 {
			t.Fatalf("a local plan under a dispatch's GitHub variables: %s", ambient)
		}
		quiet.plan.QuerySeconds, ambient.plan.QuerySeconds = 0, 0
		if diff := pairsDiffer(plannedPairs(ambient.plan), full); diff != "" || !reflect.DeepEqual(ambient.plan, quiet.plan) {
			t.Errorf("a local plan under a dispatch's GitHub variables differs from the full plan: %s", diff)
		}
	})
}

// TestFormalModelsDispatchDepth uses the repository's supplied source sets: an ordinary request
// plans their ci-depth targets only, while both deep routes query and plan none. Main's deep
// dispatch names no requested job and retains its ancillary jobs; the off-main request names
// formal-models and retains none. Each row also reads a copy routed to the wrong mode.
func TestFormalModelsDispatchDepth(t *testing.T) {
	file, configs := readRepositoryConfigurations(t)
	if !slices.Contains(sourcesOf(file), "formal-models") {
		t.Fatal("the supplied configuration has no formal-models source")
	}
	root, commits, _ := planCheckout(t, file, "base", "head")
	for _, row := range []struct {
		name, mode, job string
		controlMode     string
		controlJob      string
	}{
		{"ordinary formal-models request", "request", "formal-models", "request", "text-checks"},
		{"off-main deep request", "deep", "formal-models", "request", "formal-models"},
		{"main deep dispatch", "deep", "", "all", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := func(mode, job string) (planRun, int) {
				q := newSetQuery(file)
				r := runPlanCommand(t, planArgs{
					root: root, configs: configs, base: commits[0], outputs: true,
					flags: dispatch(mode, "--requested-job", job),
				}, deps{query: q.query, inputs: noInputs})
				return r, q.calls
			}
			problems := func(r planRun, queries int) []string {
				if r.status != 0 {
					return []string{r.String()}
				}
				found := outputProblems(r.outputs, r.plan, runKind{"workflow_dispatch", row.mode, row.job}, file)
				want := map[[2]string]bool{}
				if row.mode == "request" {
					want = newSetQuery(file).wantPairs(file, only("formal-models"))
				} else if queries != 0 {
					found = append(found, fmt.Sprintf("deep mode made %d queries", queries))
				}
				if diff := pairsDiffer(plannedPairs(r.plan), want); diff != "" {
					found = append(found, diff)
				}
				return found
			}
			r, queries := run(row.mode, row.job)
			if found := problems(r, queries); len(found) > 0 {
				t.Fatalf("the supplied formal-models route failed: %v", found)
			}
			broken, queries := run(row.controlMode, row.controlJob)
			if found := problems(broken, queries); len(found) == 0 {
				t.Fatal("negative control: the wrong route passed")
			} else {
				t.Logf("negative control rejected: %v", found)
			}
		})
	}
}

// runKind is what the projection reads beside the plan: the event, a dispatch's mode and a
// replacement's unit.
type runKind struct{ event, mode, unit string }

// matrixEntry is one element of a matrix output, as ci.yaml's matrix jobs read it.
type matrixEntry struct {
	Entry        string   `json:"entry"`
	Architecture string   `json:"architecture"`
	RunsOn       string   `json:"runs_on"`
	Restores     []string `json:"restores,omitempty"`
}

// wantPlanned is the six outputs an independent reading of p gives for a run of that kind. A
// matrix job is planned where its matrix holds an entry. browser-report is planned where the plan
// holds a browser entry or a group of a configuration skipSuites counts, and for a replacement of
// browser-report (a reconcile run's too). priority-conflicts and pr-title are planned on every
// event but a dispatch, and on a dispatch of all; a request plans neither, the release comparison
// priority-conflicts alone, a replacement priority-conflicts only for that unit or a lost
// changes. Main's deep dispatch names no job and retains priority-conflicts and pr-title; an
// off-main deep request names formal-models and plans neither. Refused plans nothing.
func wantPlanned(p *shardPlan, kind runKind, file *configurations.File) map[string]bool {
	counted := map[string]bool{}
	for _, c := range file.Configurations {
		if c.DatabaseSkips != "" {
			counted[c.Name] = true
		}
	}
	report := len(p.Browser) > 0
	for _, e := range p.Shard {
		for _, g := range e.Groups {
			report = report || counted[g.Configuration]
		}
	}
	priority, title := true, true
	if kind.event == "workflow_dispatch" {
		switch kind.mode {
		case "all":
		case "request":
			priority, title = false, false
		case "release":
			title = false
		case "replacement":
			title = false
			switch kind.unit {
			case "browser-report":
				report, priority = true, false
			case "priority-conflicts":
				priority = true
			case "changes":
			default:
				priority = false
			}
		case "deep":
			report = false
			priority, title = kind.unit == "", kind.unit == ""
		default:
			report, priority, title = false, false, false
		}
	}
	return map[string]bool{
		"shard_planned": len(p.Shard) > 0, "browser_planned": len(p.Browser) > 0, "lint_planned": len(p.Lint) > 0,
		"browser_report_planned": report, "priority_conflicts_planned": priority, "pr_title_planned": title,
	}
}

// outputProblems is each way outputs disagree with p, read as a run of that kind: each matrix
// output must be the JSON array of its matrix's entries, [] for none, and each _planned output
// true or false as wantPlanned reads the plan.
func outputProblems(outputs map[string]string, p *shardPlan, kind runKind, file *configurations.File) []string {
	var problems []string
	for _, matrix := range p.matrices() {
		want := matrixEntries(matrix.entries)
		var got []matrixEntry
		if err := json.Unmarshal([]byte(outputs[matrix.job]), &got); err != nil || got == nil {
			problems = append(problems, fmt.Sprintf("%s=%q is no JSON array of entries", matrix.job, outputs[matrix.job]))
		} else if !reflect.DeepEqual(got, want) {
			problems = append(problems, fmt.Sprintf("%s=%s, and the plan's %s matrix is %v", matrix.job, outputs[matrix.job], matrix.job, want))
		}
	}
	planned := wantPlanned(p, kind, file)
	for _, name := range plannedOutputs {
		if want := strconv.FormatBool(planned[name]); outputs[name] != want {
			problems = append(problems, fmt.Sprintf("%s=%q, and the plan gives %s", name, outputs[name], want))
		}
	}
	return problems
}

// mutants are copies of outputs that each disagree with the plan they were published from: each
// _planned output flipped, and a matrix with one entry fewer, or one more where every matrix is
// empty.
func mutants(outputs map[string]string, p *shardPlan) map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, name := range plannedOutputs {
		m := maps.Clone(outputs)
		m[name] = strconv.FormatBool(m[name] != "true")
		out[name+" flipped"] = m
	}
	m := maps.Clone(outputs)
	switch {
	case len(p.Shard) > 0:
		m["shard"] = matrixJSON(p.Shard[:len(p.Shard)-1])
	case len(p.Browser) > 0:
		m["browser"] = matrixJSON(p.Browser[:len(p.Browser)-1])
	case len(p.Lint) > 0:
		m["lint"] = matrixJSON(p.Lint[:len(p.Lint)-1])
	default:
		m["shard"] = matrixJSON([]entry{{Entry: "x86-64-1", Architecture: "x86-64", RunsOn: runners["x86-64"]}})
	}
	out["a matrix that is not the plan's"] = m
	return out
}

// matrixEntries is a matrix output's elements of the entries, in their order, [] for none.
func matrixEntries(entries []entry) []matrixEntry {
	list := []matrixEntry{}
	for _, e := range entries {
		list = append(list, matrixEntry{e.Entry, e.Architecture, e.RunsOn, e.Restores})
	}
	return list
}

func matrixJSON(entries []entry) string {
	raw, _ := json.Marshal(matrixEntries(entries))
	return string(raw)
}

// checkOutputs holds a run's --github-output to its own plan, and holds each mutant of it to
// disagreeing.
func checkOutputs(t *testing.T, r planRun, kind runKind, file *configurations.File) {
	t.Helper()
	for _, problem := range outputProblems(r.outputs, r.plan, kind, file) {
		t.Errorf("the outputs disagree with the plan: %s", problem)
	}
	for name, mutant := range mutants(r.outputs, r.plan) {
		if len(outputProblems(mutant, r.plan, kind, file)) == 0 {
			t.Errorf("a projection with %s agrees with the plan", name)
		}
	}
}

// TestSchedulingOutputsMatchPlan: in each mode, the matrices and the six _planned outputs the run
// writes to --github-output are what an independent reading of the plan it wrote gives (each
// empty matrix [] with its gate false), and a projection that disagrees with that plan in any one
// output fails the same reading. The modes: an ordinary push, a request of every source job of
// .github/ci/configurations.json, a refusal, the release comparison, a replacement of each unit
// form (shard, browser and lint entries, browser-report, priority-conflicts, changes) and a
// reconcile run, a dispatch of main, a deep run, the daily schedule, a merge group whose plan
// holds work for all six jobs and one whose plan holds no lint entry.
func TestSchedulingOutputsMatchPlan(t *testing.T) {
	f := newModesFixture(t)
	original := f.run(t, f.query(), false, "--event-name", "merge_group")
	if original.status != 0 {
		t.Fatalf("the merge group each replacement replaces: %s", original)
	}
	pullRequest := filepath.Join(t.TempDir(), "event.json")
	writeJSON(t, pullRequest, map[string]any{"pull_request": map[string]any{"labels": []any{}}})
	noLint := f.file
	noLint.Configurations = slices.DeleteFunc(slices.Clone(f.file.Configurations), func(c configurations.Configuration) bool { return c.Job == "lint" })
	noLintConfigs := filepath.Join(t.TempDir(), "configurations.json")
	writeJSON(t, noLintConfigs, noLint)
	// replays is the check of a replacement of the entry name of the job's matrix: the plan holds
	// that entry alone, as the replaced run had it.
	replays := func(job, name string) func(*testing.T, *shardPlan) {
		return func(t *testing.T, p *shardPlan) {
			e, ok := p.entry(job, name)
			if !ok || len(p.entries()) != 1 || !sameEntry(e, entryOf(t, original.plan, job, name)) {
				t.Errorf("the replacement plans %+v; want %s of the replaced run alone", p.entries(), name)
			}
		}
	}

	rows := []struct {
		name    string
		kind    runKind
		configs string
		flags   []string
		check   func(t *testing.T, p *shardPlan)
	}{
		{name: "an ordinary push", kind: runKind{event: "pull_request"}, flags: []string{"--event-name", "pull_request", "--event-path", pullRequest}},
		{name: "a refusal", kind: runKind{"workflow_dispatch", "request", ""}, flags: dispatch("request", "--requested-job", "quiet"),
			check: func(t *testing.T, p *shardPlan) {
				if len(p.entries()) != 0 {
					t.Errorf("the refusal plans %+v", p.entries())
				}
			}},
		{name: "the release comparison", kind: runKind{"workflow_dispatch", "release", ""}, flags: dispatch("release", "--two-builds-previous", "legion-envoy-v30.12.0")},
		{name: "a replacement of shard:arm64-1", kind: runKind{"workflow_dispatch", "replacement", "shard:arm64-1"}, flags: replacement("shard:arm64-1", original.out),
			check: replays("shard", "arm64-1")},
		{name: "a replacement of shard:arm64-2", kind: runKind{"workflow_dispatch", "replacement", "shard:arm64-2"}, flags: replacement("shard:arm64-2", original.out),
			check: replays("shard", "arm64-2")},
		{name: "a replacement of browser:alone", kind: runKind{"workflow_dispatch", "replacement", "browser:alone"}, flags: replacement("browser:alone", original.out),
			check: replays("browser", "alone")},
		{name: "a replacement of lint:lint", kind: runKind{"workflow_dispatch", "replacement", "lint:lint"}, flags: replacement("lint:lint", original.out),
			check: replays("lint", "lint")},
		{name: "a replacement of browser-report", kind: runKind{"workflow_dispatch", "replacement", "browser-report"}, flags: replacement("browser-report", original.out)},
		{name: "a reconcile replacement of browser-report", kind: runKind{"workflow_dispatch", "replacement", "browser-report"}, flags: replacement("browser-report", original.out)},
		{name: "a replacement of priority-conflicts", kind: runKind{"workflow_dispatch", "replacement", "priority-conflicts"}, flags: replacement("priority-conflicts", original.out)},
		{name: "a replacement of changes", kind: runKind{"workflow_dispatch", "replacement", "changes"}, flags: replacement("changes", ""),
			check: func(t *testing.T, p *shardPlan) {
				if diff := pairsDiffer(plannedPairs(p), f.query().wantPairs(&f.file, every)); diff != "" {
					t.Errorf("a replacement of a lost changes is no whole plan: %s", diff)
				}
			}},
		{name: "a dispatch of main", kind: runKind{"workflow_dispatch", "all", ""}, flags: dispatch("all")},
		{name: "a deep dispatch of main", kind: runKind{"workflow_dispatch", "deep", ""}, flags: dispatch("deep")},
		{name: "an off-main deep request", kind: runKind{"workflow_dispatch", "deep", "formal-models"}, flags: dispatch("deep", "--requested-job", "formal-models")},
		{name: "the daily schedule", kind: runKind{event: "schedule"}, flags: []string{"--event-name", "schedule"}},
		{name: "a merge group whose plan holds work for all six jobs", kind: runKind{event: "merge_group"}, flags: []string{"--event-name", "merge_group"},
			check: func(t *testing.T, p *shardPlan) {
				for name, planned := range wantPlanned(p, runKind{event: "merge_group"}, &f.file) {
					if !planned {
						t.Errorf("the merge group's plan gives %s false; this row holds work for all six jobs", name)
					}
				}
			}},
		{name: "a merge group whose plan holds no lint entry", kind: runKind{event: "merge_group"}, configs: noLintConfigs, flags: []string{"--event-name", "merge_group"},
			check: func(t *testing.T, p *shardPlan) {
				if len(p.Lint) != 0 || len(p.Shard) == 0 {
					t.Errorf("the merge group without lint plans %+v", p.entries())
				}
			}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := f.runFile(t, cmp.Or(row.configs, f.configs), f.query(), true, row.flags...)
			if r.status != 0 {
				t.Fatalf("%s: %s", row.name, r)
			}
			if row.check != nil {
				row.check(t, r.plan)
			}
			file := &f.file
			if row.configs == noLintConfigs {
				file = &noLint
			}
			checkOutputs(t, r, row.kind, file)
		})
	}

	t.Run("a request of each source job", func(t *testing.T) {
		file, configs := readRepositoryConfigurations(t)
		root, commits, _ := planCheckout(t, file, "base", "head")
		cold := evenColdSeconds(t, *file)
		for _, job := range sourcesOf(file) {
			t.Run(job, func(t *testing.T) {
				r := runPlanCommand(t, planArgs{root: root, configs: configs, base: commits[0], cold: cold, outputs: true, flags: requestFlags(job)}, deps{query: newSetQuery(file).query, inputs: noInputs})
				if r.status != 0 {
					t.Fatalf("a request of %s: %s", job, r)
				}
				checkOutputs(t, r, runKind{"workflow_dispatch", "request", ""}, file)
			})
		}
	})
}
