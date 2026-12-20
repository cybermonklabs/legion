package runner

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func (s *session) typecheck(ctx context.Context, m manifest.Model, depth manifest.Depth) error {
	tree, err := s.quintTree(ctx, m, treeOptions{})
	if err != nil {
		return err
	}
	defer os.RemoveAll(tree)
	dir := filepath.Join(tree, m.Dir)
	files := []string{filepath.Clean(m.Quint.Main)}
	add := func(main string) {
		if file := filepath.Clean(main); main != "" && !slices.Contains(files, file) {
			files = append(files, file)
		}
	}
	for _, stage := range []*manifest.Search{depth.Simulate, depth.Exhaustive} {
		if stage != nil {
			add(stage.Main)
		}
	}
	if depth.Faults != nil {
		// A type error in the fault module fails here, not as NORESULT on each of its faults.
		add(depth.Faults.Main)
	}
	result := filepath.Join(tree, "typecheck.json")
	backend := "quint " + s.env["QUINT_VERSION"]
	for _, file := range files {
		if err := interruptErr(ctx); err != nil {
			return err
		}
		if tree != "" && ctx.Err() == nil {
			if err := os.Remove(result); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		out, used := measure(ctx, func(ctx context.Context) checker.Output {
			return s.capture(ctx, checker.Command{Args: []string{s.env["QUINT"], "typecheck", filepath.Join(dir, file), "--out", result}, Dir: dir, Env: s.env})
		})
		if err := interruptErr(ctx); err != nil {
			return err
		}
		bounds := "main=" + file
		s.time(m.ID, "typecheck", bounds, out.Elapsed, used)
		s.record(report.Row{Model: m.ID, Stage: "typecheck", Verdict: verdict.Typecheck(out, result), Backend: backend, Bounds: bounds, Elapsed: out.Elapsed})
	}
	return nil
}

// quintTestRun holds what each quint test call of a model shares: its backend and bounds.
type quintTestRun struct {
	evaluator, backend, pin, samples string
}

func (s *session) quintTestSettings(m manifest.Model, depth manifest.Depth) quintTestRun {
	r := quintTestRun{evaluator: cmp.Or(m.Quint.TestBackend, "rust"), pin: "0x51a7", samples: "10000"}
	if r.evaluator == "rust" {
		r.backend = s.rustBackend()
	} else {
		r.backend = "quint " + s.env["QUINT_VERSION"] + " / " + r.evaluator
	}
	if depth.Simulate != nil {
		r.pin, r.samples = depth.Simulate.Seed, depth.Simulate.Samples.String()
	}
	return r
}

// run runs quint test on file of tree, for the tests match selects when it is set, and returns its
// output and the seed it ran with, empty when it never started.
func (r quintTestRun) run(ctx context.Context, s *session, m manifest.Model, tree, file, match string) (checker.Output, string) {
	if ctx.Err() != nil {
		return checker.Output{Code: -1, Problem: limitDetail(ctx, "interrupted")}, ""
	}
	seed := s.simulationSeed(r.pin)
	// Quint 0.35.0's TypeScript evaluator crashes in its trace recorder at --verbosity=3.
	verbosity := "3"
	if r.evaluator == "typescript" {
		verbosity = "2"
	}
	args := []string{s.env["QUINT"], "test", filepath.Join(tree, file), "--backend=" + r.evaluator, "--seed=" + seed, "--max-samples=" + r.samples, "--verbosity=" + verbosity}
	if file == filepath.Join(m.Dir, m.Quint.Main) {
		args = append(args, "--main", m.Quint.Module)
	}
	if match != "" {
		args = append(args, "--match", match)
	}
	out := s.capture(ctx, checker.Command{Args: args, Dir: filepath.Join(tree, m.Dir), Env: s.env})
	if limitBeforeStart(ctx, out) {
		seed = ""
	}
	return out, seed
}

func (s *session) quintTest(ctx context.Context, m manifest.Model, depth manifest.Depth) error {
	inputs := s.inputs(m, "quint-test")
	files := make([]string, 0, len(m.Quint.Tests)+len(inputs))
	for _, file := range m.Quint.Tests {
		files = append(files, filepath.Join(m.Dir, file))
	}
	for _, file := range inputs {
		files = append(files, filepath.Clean(file))
	}
	if len(files) == 0 {
		return nil
	}
	tree, err := s.quintTree(ctx, m, treeOptions{extra: inputs})
	if err != nil {
		return err
	}
	defer os.RemoveAll(tree)
	settings := s.quintTestSettings(m, depth)
	seen := map[string]bool{}
	unique := files[:0]
	for _, file := range files {
		if seen[file] {
			continue
		}
		seen[file] = true
		unique = append(unique, file)
	}
	passed := make([]bool, len(unique))
	runCheckPool(ctx, s.options.Jobs, 1, len(unique), func(ctx context.Context, i int) report.Row {
		file := unique[i]
		out, seed := settings.run(ctx, s, m, tree, file, "")
		bounds := "file=" + file + " samples=" + settings.samples
		return report.Row{Model: m.ID, Stage: "test", Verdict: verdict.QuintTest(out), Backend: settings.backend, Bounds: bounds, Seed: seed, Elapsed: out.Elapsed}
	}, func(row report.Row) bool { return unfinishedRows([]report.Row{row}) }, func(i int, row report.Row, used report.Usage) {
		passed[i] = row.Verdict.Status == verdict.Pass
		s.time(m.ID, "test", row.Bounds, row.Elapsed, used)
		s.record(row)
	})
	if err := interruptErr(ctx); err != nil {
		return err
	}
	tasks := make(faultTasks)
	for _, f := range m.Faults {
		if !f.InTest() || !slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.Name == f.Violates && p.ChecksAt(s.options.Depth) }) {
			continue
		}
		tasks[f.Name] = func(ctx context.Context) []faultCheck {
			return oneCheck(ctx, func(ctx context.Context) []report.Row {
				return []report.Row{s.testFault(ctx, m, f, settings, unique, passed)}
			})
		}
	}
	s.runFaults(ctx, m, tasks, 1, nil)
	return interruptErr(ctx)
}

// testFault checks a fault with tests: it patches a tree of its own and runs, for those tests
// alone, each of the model's test files that declares one. The fault is caught when one of them
// fails, escaped when every run passes, and has no result when a file it reruns did not pass
// unpatched.
func (s *session) testFault(ctx context.Context, m manifest.Model, f manifest.Fault, settings quintTestRun, files []string, passed []bool) report.Row {
	match := "^(" + strings.Join(f.Tests, "|") + ")$"
	bounds := func(file string) string { return "file=" + file + " match=" + match + " samples=" + settings.samples }
	row := report.Row{Model: m.ID, Property: f.Violates, Fault: f.Name, Stage: "test", Backend: settings.backend, Bounds: bounds("none")}
	var declaring []string
	for i, file := range files {
		if !slices.ContainsFunc(m.Quint.Tests, func(t string) bool { return filepath.Join(m.Dir, t) == file }) {
			continue // A quint-test input declares none of the model's runs.
		}
		source, err := manifest.ReadSource(filepath.Join(s.Root, file))
		if err != nil {
			return faultError(row, err.Error())[0]
		}
		if runs := manifest.QuintRuns(source); slices.ContainsFunc(f.Tests, func(t string) bool { return runs[t] }) {
			if !passed[i] {
				return faultError(row, "unpatched tests did not pass: "+file)[0]
			}
			declaring = append(declaring, file)
		}
	}
	if len(declaring) == 0 {
		return faultError(row, "no test file declares "+strings.Join(f.Tests, ", "))[0]
	}
	if detail := limitDetail(ctx, ""); detail != "" {
		return faultError(row, detail)[0]
	}
	tree, err := s.faultTree(ctx, m, f, treeOptions{})
	if err != nil {
		return faultTreeError(ctx, row, err)[0]
	}
	defer os.RemoveAll(tree)
	var outs []checker.Output
	for _, file := range declaring {
		out, seed := settings.run(ctx, s, m, tree, file, match)
		outs = append(outs, out)
		row.Bounds, row.Seed, row.Verdict = bounds(file), seed, verdict.TestFault(out, f.Tests)
		if row.Verdict.Status != verdict.Fail {
			break // Caught, or no result: a later file would not change either.
		}
	}
	row.Elapsed = checker.Elapsed(outs...)
	return row
}

func (s *session) rustBackend() string {
	return "quint " + s.env["QUINT_VERSION"] + " / rust-evaluator " + s.env["QUINT_EVALUATOR_VERSION"]
}

func (s *session) simulationSeed(seed string) string {
	if s.options.Depth != "deep" {
		return seed
	}
	var value [8]byte
	rand.Read(value[:])
	return "0x" + strconv.FormatUint(binary.BigEndian.Uint64(value[:]), 16)
}
