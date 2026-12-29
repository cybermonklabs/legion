package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

type fitMeter struct {
	mu                sync.Mutex
	commands          int
	slots, peakSlots  int
	heapGiB, peakHeap float64
	shorten           func(int, bool, time.Duration) time.Duration
	syntheticGit      bool
	appliedWithGit    int
}

func (fm *fitMeter) add(slots int, gib float64) {
	fm.mu.Lock()
	defer fm.mu.Unlock()
	fm.slots, fm.heapGiB = fm.slots+slots, fm.heapGiB+gib
	fm.peakSlots, fm.peakHeap = max(fm.peakSlots, fm.slots), max(fm.peakHeap, fm.heapGiB)
}

type meteredServer struct {
	Server
	meter *fitMeter
	gib   float64
	once  sync.Once
}

func (s *meteredServer) Stop() *time.Duration {
	s.once.Do(func() { s.meter.add(0, -s.gib) })
	return s.Server.Stop()
}

func xmxGiB(t *testing.T, args []string) float64 {
	t.Helper()
	for _, arg := range args {
		if size, ok := strings.CutPrefix(arg, "-Xmx"); ok {
			n, err := strconv.ParseFloat(size[:len(size)-1], 64)
			if err != nil || !strings.ContainsAny(size[len(size)-1:], "gG") {
				t.Fatalf("heap %q: want whole GiB", arg)
			}
			return n
		}
	}
	t.Fatalf("no -Xmx in %v", args)
	return 0
}

const fitRunNumber = 7

func fitTree(t *testing.T, root string, m manifest.Model) []fitFamily {
	t.Helper()
	var patchTarget, before, after string
	deep := m.Depths["deep"]
	if m.Kind == "quint" {
		files := map[string][]string{}
		add := func(name, module string) {
			path := filepath.Join(m.Dir, name)
			if !slices.Contains(files[path], module) {
				files[path] = append(files[path], module)
			}
		}
		add(m.Quint.Main, m.Quint.Module)
		for _, name := range m.Quint.Tests {
			add(name, m.Quint.Module)
		}
		for _, stage := range []struct {
			name   string
			bounds *manifest.Search
		}{{"simulate", deep.Simulate}, {"exhaustive", deep.Exhaustive}} {
			if stage.bounds != nil {
				for _, p := range m.Properties {
					e := stage.bounds.Entry(m.Quint, stage.name, p)
					add(e.Main, e.Module)
				}
			}
		}
		if deep.Inductive != nil {
			e := deep.Inductive.Entry(m.Quint)
			add(e.Main, e.Module)
		}
		if deep.Faults != nil {
			add(deep.Faults.Main, deep.Faults.Module)
		}
		var runs []string
		for _, f := range m.Faults {
			for _, run := range f.Tests {
				if !slices.Contains(runs, run) {
					runs = append(runs, run)
				}
			}
		}
		patchTarget = filepath.Join(m.Dir, m.Quint.Main)
		before, after = "  val catalogFit = 0", "  val catalogFit = 1"
		for path, modules := range files {
			var source strings.Builder
			for i, module := range modules {
				fmt.Fprintf(&source, "module %s {\n", module)
				if i == 0 {
					fmt.Fprintln(&source, before)
					for _, run := range runs {
						fmt.Fprintf(&source, "  run %s = true\n", run)
					}
				}
				fmt.Fprintln(&source, "}")
			}
			file(t, root, path, source.String())
		}
	} else {
		patchTarget = filepath.Join(m.Dir, m.Lean.Proofs)
		before, after = "def catalogFit := false", "def catalogFit := true"
		file(t, root, patchTarget, before+"\n")
		file(t, root, filepath.Join(m.Dir, "lean-toolchain"), "leanprover/lean4:test\n")
		file(t, root, m.Lean.AxiomsScript, "#!/bin/sh\n")
	}
	if len(m.Faults) != 0 {
		var hunk strings.Builder
		fmt.Fprintf(&hunk, "--- a/%s\n+++ b/%s\n", patchTarget, patchTarget)
		lines := strings.Split(strings.TrimSuffix(contents(t, filepath.Join(root, patchTarget)), "\n"), "\n")
		fmt.Fprintf(&hunk, "@@ -1,%d +1,%d @@\n", len(lines), len(lines))
		for _, line := range lines {
			if line == before {
				fmt.Fprintf(&hunk, "-%s\n+%s\n", before, after)
			} else {
				fmt.Fprintf(&hunk, " %s\n", line)
			}
		}
		for _, f := range m.Faults {
			file(t, root, f.Patch, hunk.String())
		}
	}
	for _, test := range m.GoTests {
		file(t, root, filepath.Join(test.Module, "go.mod"), "module example.com/catalogfit\n\ngo 1.27.3\n")
		file(t, root, filepath.Join(test.Module, test.Package, "fit_test.go"), "package catalogfit\n")
	}
	var families []fitFamily
	for _, in := range m.Inputs {
		switch {
		case in.Family != "" && manifest.InputAt(in.Depth, "deep"):
			shard := strconv.Itoa(fitRunNumber % in.Shards)
			path := filepath.Clean(strings.ReplaceAll(in.Path, manifest.ShardToken, shard))
			module := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
			var source strings.Builder
			fmt.Fprintf(&source, "module %s {\n", module)
			for _, p := range m.Properties {
				if selection.FamilyHold(p) {
					fmt.Fprintf(&source, "  val %s = true\n", p.Name)
				}
			}
			fmt.Fprintln(&source, "}")
			args := slices.Clone(in.Generate)
			for i := 1; i < len(args); i++ {
				args[i] = strings.ReplaceAll(args[i], manifest.ShardToken, shard)
				if manifest.RelativePath(args[i]) && args[i] != path && filepath.Ext(args[i]) != "" &&
					!manifest.RegularFile(filepath.Join(root, args[i])) {
					file(t, root, args[i], "// generator input\n")
				}
			}
			families = append(families, fitFamily{path, module, source.String(), args, parseBound(in.Timeout)})
			if len(args) == 0 {
				file(t, root, path, source.String())
			} else if !manifest.GeneratorIsTool(root, args[0]) {
				file(t, root, args[0], "#!/bin/sh\n")
			}
		case in.Use == "quint-test" && manifest.InputAt(in.Depth, "deep"):
			if !manifest.RegularFile(filepath.Join(root, in.Path)) {
				file(t, root, in.Path, "module catalogFitInput { run fitTest = true }\n")
			}
		case in.Use == "go-test-data" && manifest.InputAt(in.Depth, "deep"):
			file(t, root, filepath.Join(in.Path, "fit.input"), "catalog fit input\n")
		}
	}
	return families
}

func fitModels(t *testing.T) []manifest.Model {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", manifest.Path))
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct{ Models []json.RawMessage }
	if err := json.Unmarshal(data, &catalog); err != nil {
		t.Fatal(err)
	}
	if len(catalog.Models) == 0 {
		t.Fatal("the catalog has no models")
	}
	models := make([]manifest.Model, 0, len(catalog.Models))
	for _, raw := range catalog.Models {
		m, err := manifest.ModelOf(raw)
		if err != nil {
			t.Fatal(err)
		}
		models = append(models, m)
	}
	return models
}

func fitFixture(t *testing.T) manifest.Model {
	t.Helper()
	fixture, err := manifest.ModelOf([]byte(`{
		"id":"fit-fixture", "kind":"quint", "dir":"fit-fixture",
		"quint":{"main":"fixture.qnt","module":"fixture","tests":["fixture.qnt"]},
		"properties":[
			{"name":"mutex","kind":"hold"},
			{"name":"mutexProved","kind":"hold","stage":"inductive"},
			{"name":"bothEntered","kind":"witness"},
			{"name":"lockAgrees","kind":"hold","go_test":"replay"}
		],
		"go_tests":[{"name":"replay","module":"example","package":"./lock","run":"^TestLock$"}],
		"faults":[
			{"name":"without-guard","patch":"fit-fixture/without-guard.patch","violates":"mutex"},
			{"name":"without-guard-proved","patch":"fit-fixture/without-guard.patch","violates":"mutexProved"}
		],
		"depths":{"deep":{
			"simulate":{"samples":200000,"steps":30,"timeout":"5m"},
			"exhaustive":{"workers":2,"heap":"4G","view":"SymView"},
			"inductive":{"invariant":"mutexInductive","timeout":"5m"}
		}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := manifest.Fit(fixture, "deep", "", manifest.HostedRunner), (manifest.FitResult{Jobs: 4, WorstMinutes: 152.25, HeapGiB: 10.5, Fits: true}); got != want {
		t.Fatalf("fit fixture schedule = %+v, want %+v", got, want)
	}
	return fixture
}

func fitSelect(t *testing.T, root string, m manifest.Model, leg string, jobs int) selection.Model {
	t.Helper()
	models, err := selection.Select(t.Context(), root, []manifest.Model{m}, selection.Options{
		Models: []string{m.ID}, Depth: "deep", Jobs: jobs, Leg: leg,
	}, nil, io.Discard)
	if err != nil || len(models) != 1 {
		t.Fatalf("selecting deep leg %q returned %d models: %v", leg, len(models), err)
	}
	return models[0]
}

type fitRunOptions struct {
	syntheticGit bool
	shorten      func(int, bool, time.Duration) time.Duration
}

func fitRun(t *testing.T, root string, model selection.Model, families []fitFamily, jobs int, options ...fitRunOptions) (time.Duration, *fitMeter) {
	t.Helper()
	s := &session{Runner: Runner{Root: root, Stdout: io.Discard, Stderr: io.Discard}, work: t.TempDir(),
		options: Options{Depth: "deep", Jobs: jobs, RunNumber: fitRunNumber}, env: checker.Environment(), java: true, apalache: "0.62.4"}
	s.PrepareLean = func(context.Context, checker.Env, string) error { return nil }
	s.env["QUINT"], s.env["QUINT_HOME"] = "quint", "/quint-home"
	s.env["LEGION_TEST_PG_DSN"] = "fake"
	servers := withFakeServers(t, s)
	meter := &fitMeter{}
	if len(options) != 0 {
		meter.shorten = options[0].shorten
		meter.syntheticGit = options[0].syntheticGit
	}
	s.StartServer = func(ctx context.Context, c checker.Command, port int) (Server, error) {
		srv, err := servers.start(ctx, c, port)
		if err != nil {
			return nil, err
		}
		gib := xmxGiB(t, strings.Fields(c.Env["JVM_ARGS"]))
		meter.add(0, gib)
		return &meteredServer{Server: srv, meter: meter, gib: gib}, nil
	}
	s.Packages = func(_ context.Context, test manifest.GoTest) (map[string][]string, error) {
		return map[string][]string{filepath.Join(test.Module, test.Package): nil}, nil
	}
	capture := fitClockCapture(t, meter, jobs, func(c checker.Command) checker.Output {
		return catalogFitReply(t, c, model, families, s.work)
	})
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if family, _ := fitFamilyCommand(t, c, families); family != nil {
			bound := family.limit / 4
			if c.Timeout == 0 || c.Timeout > bound {
				c.Timeout = bound
			}
			if !c.Deadline.IsZero() && c.Deadline.After(time.Now().Add(bound)) {
				c.Deadline = time.Now().Add(bound)
			}
		}
		return capture(ctx, c)
	}
	end := timedFitRun(t, s, model)
	done := map[[2]string]bool{}
	completedFamilies := map[string]bool{}
	completedFaults, completedTestFiles := map[string]bool{}, map[string]bool{}
	for _, row := range s.results.Rows {
		if row.Elapsed == nil || row.Verdict.Status == verdict.NoResult || row.Verdict.Status == "" ||
			row.Verdict.Status == verdict.NotRun && !row.Verdict.Searched {
			t.Errorf("incomplete check: stage=%s property=%s fault=%s family=%s: %+v",
				row.Stage, row.Property, row.Fault, row.Family, row.Verdict)
			continue
		}
		if row.Fault == "" {
			done[[2]string{row.Stage, row.Property}] = true
			if row.Stage == "test" && row.Verdict.Status == verdict.Pass {
				path, _, _ := strings.Cut(strings.TrimPrefix(row.Bounds, "file="), " samples=")
				completedTestFiles[path] = true
			}
		} else {
			completedFaults[row.Fault] = true
		}
		if row.Family != "" && row.Verdict.Status == verdict.Pass {
			completedFamilies[row.Family] = true
		}
	}
	deep := model.Depths["deep"]
	for _, p := range model.Properties {
		for _, stage := range p.DecidingStages() {
			if stage == "fuzz" && !slices.ContainsFunc(model.GoTests, func(test manifest.GoTest) bool {
				return test.Name == p.GoTest && selection.FuzzApplies(test, deep.Fuzz)
			}) || stage == "simulate" && deep.Simulate == nil || stage == "exhaustive" && deep.Exhaustive == nil {
				continue
			}
			if slices.Contains(model.Stages, stage) && !done[[2]string{stage, p.Name}] {
				t.Errorf("no completed %s row for %s", stage, p.Name)
			}
		}
	}
	for _, stage := range []string{"typecheck", "build"} {
		if slices.Contains(model.Stages, stage) && !slices.ContainsFunc(s.results.Rows, func(row report.Row) bool {
			return row.Stage == stage && row.Fault == "" && row.Verdict.Status == verdict.Pass && row.Elapsed != nil
		}) {
			t.Errorf("no completed %s row", stage)
		}
	}
	if slices.Contains(model.Stages, "test") {
		for _, name := range model.Quint.Tests {
			path := filepath.Join(model.Dir, name)
			if !completedTestFiles[path] {
				t.Errorf("no completed Quint tests for %s", path)
			}
		}
		for _, in := range model.Inputs {
			if in.Use == "quint-test" && manifest.InputAt(in.Depth, "deep") && !completedTestFiles[filepath.Clean(in.Path)] {
				t.Errorf("no completed Quint tests for input %s", in.Path)
			}
		}
	}
	for _, f := range model.Faults {
		i := slices.IndexFunc(model.Properties, func(p manifest.Property) bool { return p.Name == f.Violates })
		if i < 0 {
			continue
		}
		p := model.Properties[i]
		selected := func(stage string) bool { return slices.Contains(model.Stages, stage) }
		var shouldRun bool
		switch {
		case f.InTest():
			shouldRun = selected("test")
		case p.GoTest != "":
			shouldRun = selected("go-tests")
		case p.Theorem != "":
			shouldRun = selected("axioms")
		default:
			shouldRun = selected("simulate") && deep.Simulate != nil && manifest.SimulatesFault(p, f) ||
				selected("exhaustive") && deep.Exhaustive != nil && manifest.SearchesFault(p, f, "exhaustive") ||
				selected("inductive") && deep.Inductive != nil && deep.Inductive.Faults && p.Stage == "inductive"
		}
		if shouldRun && !completedFaults[f.Name] {
			t.Errorf("no completed row for fault %s", f.Name)
		}
	}
	if model.RunsFamilies("deep") {
		for _, in := range model.Inputs {
			if in.Family != "" && !completedFamilies[in.Family] {
				t.Errorf("family %q did not complete", in.Family)
			}
		}
	}
	return end, meter
}

type fitFamily struct {
	path, module, source string
	generate             []string
	limit                time.Duration
}

func fitFamilyCommand(t *testing.T, c checker.Command, families []fitFamily) (*fitFamily, bool) {
	t.Helper()
	if len(families) == 0 {
		return nil, false
	}
	var tlcModule string
	if isTLC(c) {
		tlcModule = tlcModuleOf(t, c)
	}
	for i := range families {
		f := &families[i]
		if (isTranspile(c) && strings.HasSuffix(c.Args[len(c.Args)-1], "/"+f.path)) || tlcModule == f.module {
			return f, false
		}
		if len(f.generate) > 0 &&
			(c.Args[0] == f.generate[0] || c.Args[0] == filepath.Join(c.Dir, f.generate[0])) &&
			slices.Equal(c.Args[1:], f.generate[1:]) {
			return f, true
		}
	}
	return nil, false
}

func catalogFitReply(t *testing.T, c checker.Command, model selection.Model, families []fitFamily, cache string) checker.Output {
	t.Helper()
	if f, generate := fitFamilyCommand(t, c, families); generate {
		file(t, c.Dir, f.path, f.source)
		return checker.Output{}
	}
	requireFile := func(path string) {
		if !manifest.RegularFile(path) {
			t.Errorf("missing checker input %q for %v", path, c.Args)
		}
	}
	switch {
	case isTLC(c):
		check := tlcCheckOf(t, c)
		for _, p := range model.Properties {
			if p.Kind == "witness" && check == "q_noObservation0 == ~"+p.Name &&
				slices.ContainsFunc(model.Faults, func(f manifest.Fault) bool { return f.Violates == p.Name }) {
				return checker.Output{Text: tlcWitness, Code: 12}
			}
		}
		return checker.Output{Text: tlcOK}
	case isTranspile(c):
		requireFile(c.Args[len(c.Args)-1])
		return checker.Output{Text: transpiled}
	case isVerify(c):
		requireFile(c.Args[2])
		return checker.Output{Text: indOK}
	case slices.Equal(c.Args, []string{"lake", "build"}):
		requireFile(filepath.Join(c.Dir, "lean-toolchain"))
		file(t, c.Dir, filepath.Join(".lake", "build", "bin", model.Lean.Exe), "#!/bin/sh\n")
		return checker.Output{Text: "Build completed successfully.\n"}
	case c.Args[0] == "bash" && c.SplitStderr:
		requireFile(c.Args[1])
		var text strings.Builder
		for _, p := range model.Properties {
			if p.Theorem != "" {
				fmt.Fprintf(&text, "'%s' does not depend on any axioms\n", p.Theorem)
			}
		}
		return checker.Output{Text: text.String()}
	case c.Args[0] == "go":
		switch c.Args[1] {
		case "list":
			return checker.Output{Text: goPackage + "\n"}
		case "env":
			return checker.Output{Text: cache + "\n"}
		case "test":
			if i := slices.Index(c.Args, "-run"); i >= 0 && slices.Contains(c.Args, "-json") {
				if model.Kind == "lean" {
					requireFile(c.Env[model.Lean.ExeEnv])
				}
				if match := manifest.LiteralGoRun.FindStringSubmatch(c.Args[i+1]); match != nil {
					var text strings.Builder
					names := strings.Split(match[1]+match[2], "|")
					for i, name := range names {
						events := goEvents(name, "pass")
						if i != 0 {
							_, events, _ = strings.Cut(events, "\n")
						}
						if i != len(names)-1 {
							events = events[:strings.LastIndexByte(strings.TrimSuffix(events, "\n"), '\n')+1]
						}
						text.WriteString(events)
					}
					return checker.Output{Text: text.String()}
				}
			}
		}
	case c.Args[0] == "quint":
		switch c.Args[1] {
		case "typecheck":
			requireFile(c.Args[2])
			result := c.Args[len(c.Args)-1]
			file(t, filepath.Dir(result), filepath.Base(result), `{"stage":"typechecking","modules":[{}],"types":{}}`)
			return checker.Output{}
		case "test":
			requireFile(c.Args[2])
			return checker.Output{Text: "1 passing (2ms)\n"}
		case "run":
			for _, arg := range c.Args[2:] {
				if filepath.IsAbs(arg) && strings.HasSuffix(arg, ".qnt") {
					requireFile(arg)
				}
				if witness, ok := strings.CutPrefix(arg, "--observation="); ok {
					return checker.Output{Text: "[not observed] No trace reached " + witness + "\n"}
				}
			}
			text := simOK
			if i := slices.Index(c.Args, "--witnesses"); i >= 0 {
				for _, witness := range c.Args[i+1:] {
					if slices.ContainsFunc(model.Faults, func(f manifest.Fault) bool { return witness == manifest.FaultWitness(f.Name) }) {
						text += fmt.Sprintf("%s was observed in 1 trace(s) out of 1 explored\n", witness)
					}
				}
			}
			return checker.Output{Text: text}
		}
	}
	t.Errorf("unexpected catalog fit command: %v", c.Args)
	return checker.Output{Code: -1, Problem: "unexpected command"}
}

func fitClockCapture(t *testing.T, meter *fitMeter, jobs int, respond func(checker.Command) checker.Output) func(context.Context, checker.Command) checker.Output {
	t.Helper()
	return func(ctx context.Context, c checker.Command) checker.Output {
		meter.mu.Lock()
		meter.commands++
		index := meter.commands - 1
		meter.mu.Unlock()
		bound := c.Timeout
		if bound == 0 {
			bound = checker.Timeout
		}
		if !c.Deadline.IsZero() {
			bound = time.Until(c.Deadline)
		}
		if meter.shorten != nil {
			bound = meter.shorten(index, c.Args[0] == "git", bound)
		}
		slots, gib := 1, 0.0
		if isTLC(c) {
			workers, err := strconv.Atoi(c.Args[slices.Index(c.Args, "-workers")+1])
			if err != nil {
				t.Fatal(err)
			}
			slots, gib = min(workers, jobs), xmxGiB(t, c.Args)+manifest.TLCOverheadGiB
		}
		meter.add(slots, gib)
		defer meter.add(-slots, -gib)
		select {
		case <-ctx.Done():
			return checker.Output{Code: -1, Problem: ctx.Err().Error()}
		case <-time.After(bound):
		}
		var out checker.Output
		if c.Args[0] == "git" {
			if meter.syntheticGit {
				out = fitSyntheticPatch(t, c)
			} else {
				out = checker.Capture(ctx, c)
				if out.Code == 0 && !slices.Contains(c.Args, "--summary") {
					meter.mu.Lock()
					meter.appliedWithGit++
					meter.mu.Unlock()
				}
			}
		} else {
			out = respond(c)
		}
		out.Elapsed = new(bound)
		return out
	}
}

func fitSyntheticPatch(t *testing.T, c checker.Command) checker.Output {
	t.Helper()
	if slices.Contains(c.Args, "--summary") {
		return checker.Output{}
	}
	lines := strings.Split(contents(t, c.Args[len(c.Args)-1]), "\n")
	if len(lines) < 4 || !strings.HasPrefix(lines[1], "+++ b/") {
		t.Fatalf("invalid fixture patch: %v", c.Args)
	}
	path := filepath.Join(c.Dir, strings.TrimPrefix(lines[1], "+++ b/"))
	var before, after string
	for _, line := range lines[3:] {
		if text, ok := strings.CutPrefix(line, "-"); ok {
			before = text
		} else if text, ok := strings.CutPrefix(line, "+"); ok {
			after = text
		}
	}
	source := contents(t, path)
	if before == "" || after == "" || !strings.Contains(source, before) {
		t.Fatalf("fixture patch does not apply to %s", path)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(source, before, after, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	return checker.Output{}
}

func timedFitRun(t *testing.T, s *session, model selection.Model) time.Duration {
	t.Helper()
	var end time.Duration
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		s.model(t.Context(), model, nil)
		end = time.Since(start)
	})
	return end
}

func TestOrdinaryTLCFitMatchesRunner(t *testing.T) {
	m := fitFixture(t)
	const jobs = 4
	root := t.TempDir()
	families := fitTree(t, root, m)
	end, meter := fitRun(t, root, fitSelect(t, root, m, "", jobs), families, jobs)
	if meter.appliedWithGit == 0 {
		t.Fatal("the ordinary TLC witness applied no patch with real Git")
	}
	fit := manifest.FitAt(m, "deep", "", manifest.HostedRunner, jobs)
	if end.Minutes() > fit.WorstMinutes || meter.peakHeap != fit.HeapGiB || meter.peakSlots != jobs {
		t.Fatalf("ordinary TLC: runner %s, %.2f GiB and %d slots; fit %g minutes and %.2f GiB",
			end, meter.peakHeap, meter.peakSlots, fit.WorstMinutes, fit.HeapGiB)
	}
}

func TestHeavyTLCStopsTranspilerBeforeChecking(t *testing.T) {
	m := fitFixture(t)
	heavy := *m.Depths["deep"].Exhaustive
	heavy.Heap = "12G"
	d := m.Depths["deep"]
	d.Exhaustive = &heavy
	m.Depths["deep"] = d
	fit := manifest.FitAt(m, "deep", "", manifest.HostedRunner, 2)
	root := t.TempDir()
	families := fitTree(t, root, m)
	_, meter := fitRun(t, root, fitSelect(t, root, m, "", 2), families, 2, fitRunOptions{syntheticGit: true})
	if fit.HeapGiB != 12.25 || meter.peakHeap != 12.25 || meter.heapGiB != 0 {
		t.Fatalf("isolated TLC: fit peak %.2f GiB, runner peak %.2f GiB, remaining %.2f GiB", fit.HeapGiB, meter.peakHeap, meter.heapGiB)
	}
}

func TestWaitingJavaDoesNotBlockNonJavaChecks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		slots := newSlots(2)
		if err := slots.acquire(ctx, 1, true); err != nil {
			t.Fatal(err)
		}
		java, cpu := make(chan error, 1), make(chan error, 1)
		go func() { java <- slots.acquire(ctx, 1, true) }()
		synctest.Wait()
		go func() { cpu <- slots.acquire(ctx, 1, false) }()
		synctest.Wait()
		select {
		case err := <-cpu:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Error("a waiting Java check blocked the available CPU slot")
		}
		select {
		case <-java:
			t.Fatal("two Java checks acquired slots at once")
		default:
		}
		slots.release(1, true)
		if err := <-java; err != nil {
			t.Fatal(err)
		}
	})
}

// Each leg follows one legal schedule on the fake clock. The bound must cover
// that schedule exactly, with no allowance for the order of concurrent requests.
func TestFitMatchesRunnerOnAFakeClock(t *testing.T) {
	foundRoleEpoch := false
	for _, model := range fitModels(t) {
		deep, ok := model.Depths["deep"]
		if !ok {
			continue
		}
		foundRoleEpoch = foundRoleEpoch || model.ID == "role-epoch"
		t.Run(model.ID, func(t *testing.T) {
			root := t.TempDir()
			families := fitTree(t, root, model)
			legs := deep.Legs
			if len(legs) == 0 {
				legs = []manifest.Leg{{}}
			}
			for _, leg := range legs {
				name := leg.Name
				if name == "" {
					name = "whole"
				}
				best := manifest.Fit(model, "deep", leg.Name, manifest.HostedRunner)
				jobCounts := []int{4}
				switch model.ID {
				case "role-epoch":
					jobCounts = append(jobCounts, 2)
				case "agentsession":
					jobCounts = append(jobCounts, 3, 1)
				}
				for _, jobs := range jobCounts {
					t.Run(fmt.Sprintf("%s/jobs=%d", name, jobs), func(t *testing.T) {
						at := manifest.FitAt(model, "deep", leg.Name, manifest.HostedRunner, jobs)
						selected := fitSelect(t, root, model, leg.Name, jobs)
						end, meter := fitRun(t, root, selected, families, jobs, fitRunOptions{syntheticGit: true})
						t.Logf("catalog_fit model=%s leg=%s jobs=%d at_minutes=%g at_fits=%t fit_jobs=%d fits=%t end_ns=%d commands=%d peak_slots=%d peak_heap_gib=%g at_heap_gib=%g",
							model.ID, name, jobs, at.WorstMinutes, at.Fits, best.Jobs, best.Fits, end.Nanoseconds(), meter.commands, meter.peakSlots, meter.peakHeap, at.HeapGiB)
						if meter.commands == 0 || end <= 0 {
							t.Fatal("the fake clock ran no bounded commands")
						}
						if end.Minutes() > at.WorstMinutes {
							t.Errorf("runner ended at %s after bound of %g minutes", end, at.WorstMinutes)
						}
						if want := manifest.PeakSlots(model, "deep", leg.Name, jobs); meter.peakSlots > want {
							t.Errorf("runner used %d slots, above bound of %d", meter.peakSlots, want)
						}
						if meter.peakHeap > at.HeapGiB {
							t.Errorf("runner used %g GiB of heaps, above bound of %g GiB", meter.peakHeap, at.HeapGiB)
						}
					})
				}
			}
		})
	}
	if !foundRoleEpoch {
		t.Error("the manifest has no deep role-epoch model")
	}
}

func TestPublishOrderRootedFitMatchesRunnerOnAFakeClock(t *testing.T) {
	const jobs = 4
	models := fitModels(t)
	i := slices.IndexFunc(models, func(m manifest.Model) bool { return m.ID == "publish-order" })
	if i < 0 {
		t.Fatal("the manifest has no publish-order model")
	}
	source := filepath.Join("..", "..", "..", "..")
	root := t.TempDir()
	if err := copyPaths(t.Context(), source, root, []string{manifest.Path, models[i].Dir}, copyMode{}); err != nil {
		t.Fatal(err)
	}
	for _, test := range models[i].GoTests {
		file(t, root, filepath.Join(test.Module, "go.mod"), "module example.com/catalogfit\n\ngo 1.27.3\n")
	}
	catalog, err := manifest.Load(t.Context(), root, "publish-order")
	if err != nil {
		t.Fatal(err)
	}
	loaded := catalog.Models()
	if len(loaded) != 1 || loaded[0].ID != "publish-order" {
		t.Fatalf("named catalog contains %d models, want publish-order alone", len(loaded))
	}
	model := loaded[0]
	families := fitTree(t, root, model)
	var tests []string
	for _, name := range model.Quint.Tests {
		tests = append(tests, filepath.Join(model.Dir, name))
	}
	if err := copyPaths(t.Context(), source, root, tests, copyMode{}); err != nil {
		t.Fatal(err)
	}
	at := manifest.FitAt(model, "deep", "", manifest.HostedRunner, jobs)
	if !at.Fits || math.Round(at.WorstMinutes*100)/100 != 252.17 {
		t.Fatalf("rooted publish-order FitAt = %+v, want a fit at 252.17 minutes", at)
	}
	selected := fitSelect(t, root, model, "", jobs)
	end, meter := fitRun(t, root, selected, families, jobs, fitRunOptions{syntheticGit: true})
	t.Logf("rooted_catalog_fit model=%s jobs=%d at_minutes=%g at_fits=%t end_ns=%d commands=%d peak_slots=%d peak_heap_gib=%g at_heap_gib=%g",
		model.ID, jobs, at.WorstMinutes, at.Fits, end.Nanoseconds(), meter.commands, meter.peakSlots, meter.peakHeap, at.HeapGiB)
	if meter.commands == 0 || end <= 0 {
		t.Fatal("the fake clock ran no bounded commands")
	}
	if end.Minutes() > at.WorstMinutes {
		t.Errorf("runner ended at %s after rooted bound of %g minutes", end, at.WorstMinutes)
	}
	if want := manifest.PeakSlots(model, "deep", "", jobs); meter.peakSlots > want {
		t.Errorf("runner used %d slots, above bound of %d", meter.peakSlots, want)
	}
	if meter.peakHeap > at.HeapGiB {
		t.Errorf("runner used %g GiB of heaps, above bound of %g GiB", meter.peakHeap, at.HeapGiB)
	}
}

// Use MODELS_FIT_DURATION_SAMPLES and MODELS_FIT_ZERO_GIT_SAMPLES to choose trial counts.
// The second cohort runs every Git command at zero time and every other command at its cap.
// Neither cohort proves a bound on shorter runs.
func TestFitDurationAnomalies(t *testing.T) {
	samples := func(key string) int {
		t.Helper()
		text := os.Getenv(key)
		if text == "" {
			return 0
		}
		n, err := strconv.Atoi(text)
		if err != nil || n < 0 {
			t.Fatalf("%s must be a nonnegative sample count, got %q", key, text)
		}
		return n
	}
	count, zeroGit := samples("MODELS_FIT_DURATION_SAMPLES"), samples("MODELS_FIT_ZERO_GIT_SAMPLES")
	if count == 0 && zeroGit == 0 {
		t.Skip("set MODELS_FIT_DURATION_SAMPLES or MODELS_FIT_ZERO_GIT_SAMPLES to run the early-exit experiment")
	}
	const seed = 0xA24B
	for _, model := range fitModels(t) {
		deep, ok := model.Depths["deep"]
		if !ok {
			continue
		}
		t.Run(model.ID, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			families := fitTree(t, root, model)
			legs := deep.Legs
			if len(legs) == 0 {
				legs = []manifest.Leg{{}}
			}
			for _, leg := range legs {
				name := leg.Name
				if name == "" {
					name = "whole"
				}
				t.Run(name, func(t *testing.T) {
					jobs := manifest.HostedRunner.CPUs
					selected := fitSelect(t, root, model, leg.Name, jobs)
					full := manifest.FitAt(model, "deep", leg.Name, manifest.HostedRunner, jobs)
					_, baseline := fitRun(t, root, selected, families, jobs, fitRunOptions{syntheticGit: true})
					if baseline.commands == 0 {
						t.Fatal("the full-cap control ran no commands")
					}
					var longest time.Duration
					worstSample := -1
					for i := range count + zeroGit {
						shorten := func(index int, git bool, bound time.Duration) time.Duration {
							if i >= count {
								if git {
									return 0
								}
								return bound
							}
							if (i < 200 && i%2 == 1 || i >= 200 && i%4 == 0) && index != (i/2)%baseline.commands {
								return bound
							}
							if bound <= 0 {
								return bound
							}
							r := rand.New(rand.NewPCG(seed+uint64(i), uint64(index)))
							if i >= 200 {
								switch i % 4 {
								case 1:
									if r.IntN(3) != 0 {
										return bound
									}
								case 2:
									return max(1, time.Duration(float64(bound)*(0.97+0.03*r.Float64())))
								}
							}
							return max(1, time.Duration(float64(bound)*(0.1+0.9*r.Float64())))
						}
						end, meter := fitRun(t, root, selected, families, jobs, fitRunOptions{syntheticGit: true, shorten: shorten})
						if end > longest {
							longest, worstSample = end, i
						}
						if meter.commands != baseline.commands {
							t.Fatalf("sample %d ran %d commands, want %d", i, meter.commands, baseline.commands)
						}
					}
					estimate := time.Duration(math.Round(full.WorstMinutes * float64(time.Minute)))
					overshoot := max(0, longest-estimate)
					t.Logf("duration samples=%d zero_git_samples=%d seed=%d longest=%s cap=%s overshoot=%s longest_sample=%d", count, zeroGit, seed, longest, estimate, overshoot, worstSample)
					if overshoot > manifest.ScheduleAnomalyAllowance {
						t.Errorf("overshoot %s exceeds allowance %s", overshoot, manifest.ScheduleAnomalyAllowance)
					}
				})
			}
		})
	}
}

// This Lean fixture covers a cold build, axioms, a Go comparison, fuzzing, and two
// faults that both touch the Lean source. One fault reaches the axioms checker;
// the other must rebuild the executable before the Go comparison can catch it.
func TestLeanFitMatchesRunnerOnAFakeClock(t *testing.T) {
	for _, jobs := range []int{1, 2} {
		t.Run(fmt.Sprintf("jobs=%d", jobs), func(t *testing.T) {
			r, model, _ := leanFixture(t)
			model.Properties = []manifest.Property{
				{Name: "T1", Theorem: "Airlock.T1"},
				{Name: "goAgrees", GoTest: "comparison"},
			}
			model.GoTests = []manifest.GoTest{
				{Name: "comparison", Module: "mod", Package: "./checks", Run: "^TestComp$", Fuzz: "FuzzComp"},
			}
			model.Depths = map[string]manifest.Depth{"deep": {Fuzz: "30m"}}
			model.Stages = []string{"build", "axioms", "go-tests", "fuzz"}
			model.Faults = []manifest.Fault{
				{Name: "break-proof", Patch: "break.patch", Violates: "T1"},
				{Name: "break-replay", Patch: "break.patch", Violates: "goAgrees"},
			}
			file(t, r.Root, "mod/go.mod", "module example.com\n\ngo 1.27.3\n")
			file(t, r.Root, "lean/Input.lean", "def broken := false\n")
			file(t, r.Root, "break.patch", "--- a/lean/Input.lean\n+++ b/lean/Input.lean\n@@ -1 +1 @@\n-def broken := false\n+def broken := true\n")
			cache := t.TempDir()
			s := &session{Runner: r, work: t.TempDir(), options: Options{Depth: "deep", Jobs: jobs}, env: checker.Environment()}
			meter := &fitMeter{}
			s.Capture = fitClockCapture(t, meter, jobs, func(c checker.Command) checker.Output {
				return leanFitReply(t, c, cache)
			})
			end := timedFitRun(t, s, model)
			wantRows := map[string]bool{
				"build/": true, "axioms/": true, "go-tests/": true, "fuzz/": true,
				"axioms/break-proof": true, "go-tests/break-replay": true,
			}
			for _, row := range s.results.Rows {
				key := row.Stage + "/" + row.Fault
				if !wantRows[key] || row.Verdict.Status != verdict.Pass {
					t.Errorf("unexpected row %s: %+v", key, row.Verdict)
				}
				delete(wantRows, key)
			}
			if len(wantRows) != 0 {
				t.Errorf("missing completed rows: %v", wantRows)
			}
			fit := manifest.FitAt(model.Model, "deep", "", manifest.HostedRunner, jobs)
			if end.Minutes() != fit.WorstMinutes {
				t.Errorf("Lean runner took %s, fit predicts %g minutes", end, fit.WorstMinutes)
			}
			if want := manifest.PeakSlots(model.Model, "deep", "", jobs); meter.peakSlots != want {
				t.Errorf("Lean runner used %d slots, fit predicts %d", meter.peakSlots, want)
			}
		})
	}
}

func leanFitReply(t *testing.T, c checker.Command, cache string) checker.Output {
	t.Helper()
	switch c.Args[0] {
	case "lake":
		if slices.Equal(c.Args, []string{"lake", "build"}) {
			file(t, c.Dir, ".lake/build/bin/airlock-model", contents(t, filepath.Join(c.Dir, "Input.lean")))
			return checker.Output{Text: "Build completed successfully.\n"}
		}
	case "bash":
		if c.SplitStderr && manifest.RegularFile(c.Args[1]) {
			if contents(t, filepath.Join(c.Dir, "Input.lean")) == "def broken := true\n" {
				return checker.Output{Code: 1, Text: "'Airlock.T1' depends on axioms: [sorryAx]\n"}
			}
			return checker.Output{Text: "'Airlock.T1' does not depend on any axioms\n"}
		}
	case "go":
		switch c.Args[1] {
		case "list":
			return checker.Output{Text: goPackage + "\n"}
		case "env":
			return checker.Output{Text: cache + "\n"}
		case "test":
			if !slices.Contains(c.Args, "-json") {
				break
			}
			broken := contents(t, c.Env["MODEL_EXE"]) == "def broken := true\n"
			if slices.Contains(c.Args, "-fuzz") {
				return checker.Output{Text: goEvents("FuzzComp", "pass")}
			}
			if broken {
				return checker.Output{Code: 1, Text: goEvents("TestComp", "fail")}
			}
			return checker.Output{Text: goEvents("TestComp", "pass")}
		}
	}
	t.Errorf("unexpected Lean fit command: %v", c.Args)
	return checker.Output{Code: -1, Problem: "unexpected command"}
}
