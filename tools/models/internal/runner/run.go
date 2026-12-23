// Package runner executes the selected model checks in temporary trees.
package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/modeltools"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

var DefaultJobs = runtime.NumCPU()

type Options struct {
	Depth, Report, Summary string
	Jobs, Samples, Steps   int
	Seed                   string
	RunNumber              uint64
	EnforceLimit           bool
}

type Runner struct {
	Root           string
	Stdout, Stderr io.Writer
	Capture        checker.Run
	Packages       selection.ListPackages
	Tools          func(context.Context, string, bool, io.Writer) (map[string]string, error)
	InstallLean    func(context.Context, checker.Env, string) error
	// StartServer starts the Apalache server the run's transpiles share; nil starts apalache-mc.
	StartServer StartServer
}

func (r Runner) Run(ctx context.Context, models []selection.Model, options Options) (int, error) {
	if r.Capture == nil {
		r.Capture = checker.Capture
	}
	if r.Packages == nil {
		r.Packages = (&selection.Packages{Root: r.Root, Run: r.Capture}).List
	}
	if r.Tools == nil {
		r.Tools = modeltools.Tools
	}
	if r.InstallLean == nil {
		r.InstallLean = r.installLean
	}
	if options.Jobs <= 0 {
		options.Jobs = DefaultJobs
	}
	s := session{Runner: r, options: options, results: report.Run{Models: models}, server: newApalacheServer()}
	var toolsErr error
	if ctx.Err() == nil && len(models) != 0 {
		work, err := os.MkdirTemp("", "legion-models-")
		if err != nil {
			return 1, err
		}
		defer os.RemoveAll(work)
		s.work = work
		defer s.server.stop() // Before the work directory, which holds the server's own.
		s.env = checker.Environment()
		s.env["NO_COLOR"], s.env["FORCE_COLOR"] = "1", "0"
		if slices.ContainsFunc(models, func(m selection.Model) bool { return m.Kind == "quint" }) {
			var settings map[string]string
			s.java = s.env["MODELS_JAVA"] == "1" && slices.ContainsFunc(models, func(m selection.Model) bool {
				return m.NeedsJava(options.Depth)
			})
			settings, toolsErr = s.Tools(ctx, s.Root, s.java, s.Stderr)
			if toolsErr == nil {
				maps.Copy(s.env, settings)
				s.env.PrependPath(filepath.Dir(s.env["QUINT"]))
				s.apalache = settings["APALACHE_VERSION"]
				if s.java {
					s.env.PrependPath(filepath.Join(s.env["JAVA_HOME"], "bin"))
				}
			}
		}
	}
	for i, model := range models {
		if ctx.Err() != nil {
			for _, skipped := range models[i:] {
				s.record(report.Row{Model: skipped.ID, Stage: "selection", Verdict: noResult("interrupted"), Backend: report.Pipeline})
			}
			break
		}
		s.model(ctx, model, toolsErr)
	}
	s.results.Interrupted = ctx.Err() != nil
	var reportErr error
	if options.Report != "" {
		reportErr = s.results.Write(options.Report)
	}
	if err := errors.Join(reportErr, s.results.WriteSummary(r.Stdout, options.Summary)); err != nil {
		return 1, err
	}
	if s.results.Interrupted {
		return 1, nil
	}
	return s.results.ExitCode(), nil
}

type session struct {
	Runner
	work     string
	env      checker.Env
	options  Options
	results  report.Run
	java     bool
	apalache string
	leanEnv  checker.Env
	// The one --jobs pool of the model's checkers, and the transpiled TLA+ of its entries. A stage
	// that runs beside others gets a copy of the session that shares both, and the model's clock,
	// and records into lane. Models that can keep a transpiler resident share the run's server.
	slots       *slots
	tla         *tlaCache
	server      *apalacheServer
	isolateJava bool
	clock       *clock
	lane        *lane
}

func noResult(detail string) verdict.Verdict {
	return verdict.Verdict{Status: verdict.NoResult, Detail: detail}
}

func (s *session) model(ctx context.Context, model selection.Model, toolsErr error) {
	start := len(s.results.Rows)
	s.slots, s.tla = newSlots(s.options.Jobs), &tlaCache{}
	s.apalacheServer() // Before the stages copy the session, so every copy shares it.
	m := model.Model
	profile := s.options.Depth
	if profile == "sim" {
		profile = "ci"
	}
	depth, ok := m.Depths[profile]
	if !ok {
		s.record(report.Row{Model: m.ID, Stage: "selection", Verdict: noResult("model has no depth " + profile), Backend: report.Pipeline})
		return
	}
	if s.options.Depth == "sim" {
		depth = s.simDepth(depth)
		depth.Limit = m.Depths["sim"].Limit
	}
	s.isolateJava = slices.Contains(model.Stages, "exhaustive") && depth.Exhaustive.NeedsIsolatedTLC()
	if s.isolateJava {
		s.server.stop()
	}
	checks := checksFor(model, depth)
	if checks.lean {
		defer func() { s.leanEnv = nil }()
	}
	expired := ""
	if ctx.Err() == nil {
		if backend, err := s.prepareModelTools(ctx, m, checks, toolsErr); err != nil {
			if ctx.Err() == nil {
				s.record(report.Row{Model: m.ID, Stage: "tools", Verdict: noResult(manifest.OneLine(err.Error())), Backend: backend})
			}
		} else if ctx.Err() == nil {
			var err error
			expired, err = s.runModelChecks(ctx, model, depth, checks)
			if err != nil && ctx.Err() == nil && expired == "" {
				s.record(report.Row{Model: m.ID, Stage: "setup", Verdict: noResult(manifest.OneLine(err.Error())), Backend: report.Pipeline})
			}
		}
	}
	if ctx.Err() != nil {
		s.record(report.Row{Model: m.ID, Stage: "selection", Verdict: noResult("interrupted"), Backend: report.Pipeline})
		return
	}
	if len(s.results.Rows) == start {
		s.record(report.Row{Model: m.ID, Stage: "selection", Verdict: noResult(cmp.Or(expired, "no selected check ran at this depth")), Backend: report.Pipeline})
	}
	s.recordMissing(model, start, checks.fuzz, expired)
}

func (s *session) simDepth(ci manifest.Depth) manifest.Depth {
	var b manifest.Search
	if ci.Simulate != nil {
		b = *ci.Simulate
	}
	b.Seed = s.options.Seed
	b.Samples = json.Number(strconv.Itoa(s.options.Samples))
	if s.options.Steps != 0 {
		b.Steps = json.Number(strconv.Itoa(s.options.Steps))
	} else if b.Steps == "" {
		b.Steps = "20"
	}
	return manifest.Depth{Simulate: &b}
}

type modelChecks struct {
	goTests, lean, axioms bool
	fuzz                  string
}

func checksFor(model selection.Model, depth manifest.Depth) modelChecks {
	goSelected := slices.ContainsFunc(model.Properties, func(p manifest.Property) bool { return p.GoTest != "" })
	checks := modelChecks{
		goTests: goSelected && slices.Contains(model.Stages, "go-tests"),
		axioms:  slices.Contains(model.Stages, "axioms") && slices.ContainsFunc(model.Properties, func(p manifest.Property) bool { return p.Theorem != "" }),
	}
	if model.Kind == "lean" {
		if goSelected && slices.Contains(model.Stages, "fuzz") {
			checks.fuzz = depth.Fuzz
		}
		checks.lean = slices.Contains(model.Stages, "build") || checks.axioms || checks.goTests || slices.ContainsFunc(model.GoTests, func(test manifest.GoTest) bool {
			return selection.FuzzApplies(test, checks.fuzz) && slices.ContainsFunc(model.Properties, func(p manifest.Property) bool { return p.GoTest == test.Name })
		})
	}
	return checks
}

func (s *session) runChecks(ctx context.Context, model selection.Model, depth manifest.Depth, checks modelChecks) error {
	m := model.Model
	if m.Kind == "quint" {
		if err := s.quintChecks(ctx, model, depth, checks); err != nil {
			return err
		}
		return ctx.Err()
	}
	// The faults patch and rebuild a copy of the warm Lean tree, so it outlives them.
	tasks := make(faultTasks)
	tree, err := s.leanChecks(ctx, model, depth, checks, tasks)
	if tree != "" {
		defer os.RemoveAll(tree)
	}
	if err != nil {
		return err
	}
	if err := interruptErr(ctx); err != nil {
		return err
	}
	if len(tasks) != 0 {
		_ = s.stage("faults", func() error { s.runFaults(ctx, m, tasks, 1, nil); return nil })
	}
	return ctx.Err()
}

// quintChecks typechecks a Quint model, then runs its scripted tests, inductive checks, simulation,
// exhaustive stage (with its families), Go tests and planted faults side by side on the model's one
// --jobs pool, and records them in that order. A fault waits only for the baselines it is checked
// against: a Quint fault starts once each stage that checks its property has decided that property,
// beside the checks still running, and a Go fault once the Go stage has ended. With --jobs 1 the
// faults start after both search stages, as each checker runs alone.
func (s *session) quintChecks(ctx context.Context, model selection.Model, depth manifest.Depth, checks modelChecks) error {
	m := model.Model
	if model.Leg.SeparateObligation() {
		return s.stage("inductive", func() error { return s.ciInductiveObligation(ctx, model, depth) })
	}
	switch model.Leg.Part {
	case manifest.PartHold, manifest.PartWitness:
		return s.stage("simulate", func() error { return s.ciSample(ctx, model, *depth.Simulate) })
	case manifest.PartFaults:
		return s.stage("faults", func() error { return s.ciFaults(ctx, model, *depth.Simulate) })
	}
	if slices.Contains(model.Stages, "typecheck") {
		if err := s.stage("typecheck", func() error { return s.typecheck(ctx, m, depth) }); err != nil {
			return err
		}
	}
	if err := interruptErr(ctx); err != nil {
		return err
	}
	stages := sync.OnceValues(func() (*searchStages, error) { return s.quintSearch(ctx, model, depth) })
	goTasks := make(faultTasks)
	// searched ends when the simulate and exhaustive stages have both ended, families aside; an
	// error either returns leaves the faults unstarted. goTested closes when the Go stage ends.
	var searched sync.WaitGroup
	searched.Add(2)
	simulated, exhausted := sync.OnceFunc(searched.Done), sync.OnceFunc(searched.Done)
	var simulateErr, exhaustiveErr error
	goTested := make(chan struct{})
	err := s.overlap(
		func(c *session) error {
			if !slices.Contains(model.Stages, "test") {
				return nil
			}
			return c.stage("test", func() error { return c.quintTest(ctx, m, depth) })
		},
		func(c *session) error {
			st, err := stages()
			if err != nil || st == nil {
				return err
			}
			if st.ind == nil {
				return st.inductiveStage(ctx, c) // Publishes that the run gives no inductive row.
			}
			return c.stage("inductive", func() error { return st.inductiveStage(ctx, c) })
		},
		func(c *session) error {
			defer simulated()
			run := func() error {
				st, err := stages()
				if err != nil || st == nil {
					return err
				}
				return st.simulate(ctx, c)
			}
			if !slices.Contains(model.Stages, "simulate") {
				simulateErr = run()
			} else {
				simulateErr = c.stage("simulate", run)
			}
			return simulateErr
		},
		func(c *session) error {
			defer exhausted()
			run := func() error {
				st, err := stages()
				if err != nil {
					exhaustiveErr = err
					return err
				}
				var tlc *search
				if st != nil {
					if err := st.exhaustiveStage(ctx, c); err != nil {
						exhaustiveErr = err
						return err
					}
					tlc = on(st.tlc, c)
				}
				exhausted() // The faults need no family.
				return c.families(ctx, model, tlc)
			}
			if !slices.Contains(model.Stages, "exhaustive") {
				return run()
			}
			return c.stage("exhaustive", run)
		},
		func(c *session) error {
			defer close(goTested)
			if !checks.goTests {
				return nil
			}
			return c.stage("go-tests", func() error { return c.goTests(ctx, m, "", "", depth, false, goTasks) })
		},
		func(c *session) error {
			// With one slot, every checker runs one after another: the faults start after both
			// search stages, in manifest order, the Go faults last, as they always have.
			sequential := s.options.Jobs <= 1
			if sequential {
				searched.Wait()
				if simulateErr != nil || exhaustiveErr != nil {
					return nil // The stage that failed returns its error.
				}
			}
			st, err := stages()
			if err != nil {
				return nil // The stages that read it return the error.
			}
			if err := interruptErr(ctx); err != nil {
				return err
			}
			tasks, ready, workers := make(faultTasks), map[string]<-chan struct{}{}, 1
			if st != nil {
				st.faults(c, tasks, ready)
				if st.tlc != nil && !st.tlc.unavailable() {
					workers = st.tlc.workers
				}
			}
			// A Go fault's task exists once its Go test has passed, so it is ready once the Go
			// stage ends.
			waits := map[string]bool{}
			if checks.goTests {
				for _, f := range m.Faults {
					if _, quint := tasks[f.Name]; quint || !slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.Name == f.Violates && p.GoTest != "" }) {
						continue
					}
					waits[f.Name], ready[f.Name] = true, goTested
					tasks[f.Name] = func(ctx context.Context) []faultCheck {
						<-goTested
						if task := goTasks[f.Name]; task != nil {
							return task(ctx)
						}
						return nil
					}
				}
			}
			if len(tasks) == 0 {
				return nil
			}
			if sequential {
				return c.stage("faults", func() error { c.runFaults(ctx, m, tasks, workers, waits); return interruptErr(ctx) })
			}
			// Otherwise a fault starts once the baselines it reads are decided, beside the checks
			// of other properties still running; the stage starts with the first.
			first := make(chan struct{})
			started := sync.OnceFunc(func() { close(first) })
			for _, r := range ready {
				go func() { <-r; started() }()
			}
			<-first
			return c.stage("faults", func() error { c.runFaultsWhenReady(ctx, m, tasks, ready, workers); return interruptErr(ctx) })
		},
	)
	if st, _ := stages(); st != nil {
		s.removeTree(st.tree)
	}
	return err
}

// leanChecks builds a Lean model, then runs its axioms, Go tests and fuzz targets one after another,
// since each needs the build. It returns the built tree for the faults to start from.
func (s *session) leanChecks(ctx context.Context, model selection.Model, depth manifest.Depth, checks modelChecks, tasks faultTasks) (string, error) {
	m := model.Model
	var exe, tree string
	if checks.lean {
		name := "build"
		if checks.axioms {
			name = "build and axioms"
		}
		err := s.stage(name, func() error {
			var err error
			tree, err = s.tree(ctx, m, treeOptions{lean: true, axioms: checks.axioms})
			if err != nil && limitDetail(ctx, "") == "" {
				return err
			}
			exe, err = s.lean(ctx, model, tree, checks.axioms, tasks)
			return err
		})
		if err != nil {
			return tree, err
		}
	}
	if err := interruptErr(ctx); err != nil {
		return tree, err
	}
	if checks.goTests {
		if err := s.stage("go-tests", func() error { return s.goTests(ctx, m, exe, tree, depth, false, tasks) }); err != nil {
			return tree, err
		}
	}
	if err := interruptErr(ctx); err != nil {
		return tree, err
	}
	if checks.fuzz != "" {
		return tree, s.stage("fuzz", func() error { return s.goTests(ctx, m, exe, tree, depth, true, tasks) })
	}
	return tree, nil
}

func (s *session) recordMissing(model selection.Model, start int, fuzz, expired string) {
	if model.Leg.SeparateObligation() {
		return // The separate obligation reports its own verdict.
	}
	switch model.Leg.Part {
	case manifest.PartHold, manifest.PartWitness, manifest.PartFaults:
		return // A CI part's own command accounts for every check it owns.
	}
	m, stages := model.Model, model.Stages
	ran := map[[2]string]bool{}
	for _, row := range s.results.Rows[start:] {
		if row.Fault == "" {
			ran[[2]string{row.Property, row.Stage}] = true
		}
	}
	for _, p := range m.Properties {
		if !p.ChecksAt(s.options.Depth) {
			continue
		}
		deciding := p.DecidingStages()
		if deciding[len(deciding)-1] == "exhaustive" && slices.ContainsFunc(deciding, func(stage string) bool { return ran[[2]string{p.Name, stage}] }) {
			continue
		}
		for _, stage := range deciding {
			if stage == "fuzz" && !slices.ContainsFunc(m.GoTests, func(t manifest.GoTest) bool { return t.Name == p.GoTest && selection.FuzzApplies(t, fuzz) }) {
				continue
			}
			if slices.Contains(stages, stage) && !ran[[2]string{p.Name, stage}] {
				s.record(report.Row{Model: m.ID, Property: p.Name, Stage: stage, Verdict: noResult(cmp.Or(expired, "selected check did not produce a result")), Backend: report.Pipeline})
			}
		}
	}
}

func (s *session) prepareModelTools(ctx context.Context, m manifest.Model, checks modelChecks, quintErr error) (string, error) {
	if m.Kind == "quint" {
		return "ci-tools manifest", quintErr
	}
	if !checks.lean {
		return "", nil
	}
	s.leanEnv = maps.Clone(s.env)
	return "lake", s.InstallLean(ctx, s.leanEnv, filepath.Join(s.Root, m.Dir))
}

func (r Runner) installLean(ctx context.Context, env checker.Env, dir string) error {
	if err := r.installLake(ctx, env); err != nil {
		return err
	}
	// Elan's lake shim resolves lean-toolchain here without building the project.
	start := time.Now()
	out := r.Capture(ctx, checker.Command{Args: []string{"lake", "--version"}, Dir: dir, Env: env, Timeout: 30 * time.Minute})
	fmt.Fprint(r.Stderr, out.Text)
	fmt.Fprintf(r.Stderr, "Lean toolchain setup (lake --version): %.3fs\n", time.Since(start).Seconds())
	if out.Problem != "" {
		return fmt.Errorf("lake --version: %s", out.Problem)
	}
	if out.Code != 0 {
		return fmt.Errorf("lake --version exited %d: %s", out.Code, manifest.OneLine(out.Text))
	}
	return nil
}

func (r Runner) installLake(ctx context.Context, env checker.Env) error {
	if _, err := env.LookPath("lake"); err == nil {
		return nil
	}
	home := env["ELAN_HOME"]
	if home == "" {
		dir, err := modeltools.ToolsDir(r.Root)
		if err != nil {
			return err
		}
		home = filepath.Join(dir, "elan")
	}
	home, err := filepath.Abs(home)
	if err != nil {
		return err
	}
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	bin := filepath.Join(home, "bin")
	lake := filepath.Join(bin, "lake")
	if !manifest.RegularFile(lake) {
		out := r.Capture(ctx, checker.Command{Args: []string{"bash", filepath.Join(r.Root, ".github/actions/install-elan/install.sh"), home}, Dir: r.Root, Env: env, Timeout: 30 * time.Minute})
		fmt.Fprint(r.Stderr, out.Text)
		if out.Problem != "" {
			return fmt.Errorf("%s", out.Problem)
		}
		if out.Incomplete() || out.Code != 0 || !manifest.RegularFile(lake) {
			return fmt.Errorf("installation of elan did not provide lake")
		}
	}
	env["ELAN_HOME"] = home
	env.PrependPath(bin)
	return nil
}

func (s *session) lean(ctx context.Context, model selection.Model, tree string, axioms bool, tasks faultTasks) (string, error) {
	m := model.Model
	dir := filepath.Join(tree, m.Dir)
	toolchain, err := manifest.ReadSource(filepath.Join(cmp.Or(tree, s.Root), m.Dir, "lean-toolchain"))
	if err != nil {
		return "", err
	}
	backend := "Lean " + strings.TrimSpace(string(toolchain))
	buildCtx, buildMeter := metered(ctx)
	start := time.Now()
	out, baseline, exe, env, err := s.leanBuild(buildCtx, m, dir, manifest.LeanBuildBound)
	at := since(start)
	if err := interruptErr(ctx); err != nil {
		return "", err
	}
	if err != nil {
		return "", err
	}
	s.time(m.ID, "build", "", out.Elapsed, buildMeter.usage(at))
	if slices.Contains(model.Stages, "build") {
		recorded := false
		for _, prop := range m.Properties {
			if prop.Theorem == "" {
				continue
			}
			v := verdict.TheoremBuild(out, baseline, prop.Theorem)
			s.record(report.Row{Model: m.ID, Property: prop.Name, Stage: "build", Verdict: v, Backend: backend, Elapsed: out.Elapsed})
			recorded = true
		}
		if !recorded {
			s.record(report.Row{Model: m.ID, Stage: "build", Verdict: baseline.Verdict, Backend: backend, Elapsed: out.Elapsed})
		}
	}
	if axioms {
		if err := interruptErr(ctx); err != nil {
			return "", err
		}
		var check checker.Output
		if baseline.Status == verdict.Pass {
			var used report.Usage
			check, used = measure(ctx, func(ctx context.Context) checker.Output { return s.leanAxioms(ctx, m, tree, env) })
			if err := interruptErr(ctx); err != nil {
				return "", err
			}
			s.time(m.ID, "axioms", "", check.Elapsed, used)
		}
		for _, prop := range m.Properties {
			if prop.Theorem == "" {
				continue
			}
			v := noResult(limitDetail(ctx, "Lean build did not pass"))
			if baseline.Status == verdict.Pass {
				v = verdict.Axioms(check, prop.Theorem)
			}
			s.record(report.Row{Model: m.ID, Property: prop.Name, Stage: "axioms", Verdict: v, Backend: backend, Elapsed: check.Elapsed})
			for _, f := range m.Faults {
				if f.Violates == prop.Name {
					tasks[f.Name] = func(ctx context.Context) []faultCheck {
						return oneCheck(ctx, func(ctx context.Context) []report.Row {
							return s.leanFault(ctx, m, prop, f, tree, backend, v.Status == verdict.Pass)
						})
					}
				}
			}
		}
	}
	if baseline.Status != verdict.Pass {
		return "", nil
	}
	return exe, nil
}

// leanBuild runs `lake build` in dir within bound: manifest.LeanBuildBound for the model's own tree,
// manifest.WarmLeanBuildBound for a fault's copy of the built tree.
func (s *session) leanBuild(ctx context.Context, m manifest.Model, dir string, bound time.Duration) (checker.Output, verdict.BuildResult, string, checker.Env, error) {
	env := s.leanEnv
	out := s.capture(ctx, checker.Command{Args: []string{"lake", "build"}, Dir: dir, Env: env, Timeout: bound})
	baseline, err := verdict.LeanBuild(out, m.Lean.Proofs, dir)
	exe := filepath.Join(dir, ".lake", "build", "bin", m.Lean.Exe)
	if info, err := os.Stat(exe); baseline.Status == verdict.Pass && (err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0) {
		baseline.Status, baseline.Detail = verdict.NoResult, "lake build did not make an executable "+m.Lean.Exe
	}
	return out, baseline, exe, env, err
}

func (s *session) leanAxioms(ctx context.Context, m manifest.Model, tree string, env checker.Env) checker.Output {
	dir := filepath.Join(tree, m.Dir)
	return s.capture(ctx, checker.Command{Args: []string{"bash", filepath.Join(tree, m.Lean.AxiomsScript), dir}, Dir: dir, Env: env, SplitStderr: true})
}
