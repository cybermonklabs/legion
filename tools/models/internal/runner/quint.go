package runner

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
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

func quintTypecheckFiles(m manifest.Model, depth manifest.Depth) []string {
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
	if depth.Inductive != nil {
		add(depth.Inductive.Main)
	}
	if depth.Faults != nil {
		add(depth.Faults.Main)
	}
	return files
}

func (s *session) typecheck(ctx context.Context, m manifest.Model, depth manifest.Depth) error {
	tree, err := s.quintTree(ctx, m, treeOptions{})
	if err != nil {
		return err
	}
	defer os.RemoveAll(tree)
	dir := filepath.Join(tree, m.Dir)
	result := filepath.Join(tree, "typecheck.json")
	backend := "quint " + s.env["QUINT_VERSION"]
	for _, file := range quintTypecheckFiles(m, depth) {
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

func (r quintTestRun) run(ctx context.Context, s *session, m manifest.Model, tree, file, match string) (checker.Output, string) {
	if ctx.Err() != nil {
		return checker.Output{Code: -1, Problem: limitDetail(ctx, "interrupted")}, ""
	}
	seed := s.simulationSeed(r.pin)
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

const scriptedTypecheckModule = "legion_scripted_typecheck"

func (s *session) canTypecheckScript(m manifest.Model, depth manifest.Depth) bool {
	if filepath.Ext(m.Quint.Main) != ".qnt" || strings.ContainsAny(m.Quint.Main, "\"\\") ||
		len(m.Quint.Tests) != 1 || filepath.Clean(m.Quint.Tests[0]) == filepath.Clean(m.Quint.Main) ||
		len(quintTypecheckFiles(m, depth)) != 1 {
		return false
	}
	test := m.Quint.Tests[0]
	source, err := os.ReadFile(filepath.Join(s.Root, m.Dir, test))
	main := strings.TrimSuffix(filepath.Base(test), ".qnt")
	return err == nil && manifest.HasQuintModule(source, main) &&
		!manifest.HasQuintModule(source, scriptedTypecheckModule)
}

func (s *session) quintTest(ctx context.Context, m manifest.Model, depth manifest.Depth, withTypecheck bool) error {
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
	typecheck := report.Row{
		Model: m.ID, Stage: "typecheck", Backend: "quint " + s.env["QUINT_VERSION"],
		Bounds: "main=" + m.Quint.Main, Verdict: noResult("Quint did not parse the model entry"),
	}
	if withTypecheck && tree != "" {
		dir := filepath.Join(tree, m.Dir)
		out, used := measure(ctx, func(ctx context.Context) checker.Output {
			return s.capture(ctx, checker.Command{Args: []string{s.env["QUINT"], "parse", filepath.Join(dir, m.Quint.Main)}, Dir: dir, Env: s.env})
		})
		if err := interruptErr(ctx); err != nil {
			return err
		}
		s.time(m.ID, "typecheck", "parse "+typecheck.Bounds, out.Elapsed, used)
		switch {
		case out.Incomplete():
			typecheck.Verdict = verdict.Unavailable(out, "Quint did not finish parsing the model entry")
		case out.Code != 0:
			typecheck.Verdict = verdict.Verdict{Status: verdict.Fail, Detail: "Quint could not parse the model entry", Trace: out.Text + out.Stderr}
		default:
			typecheck.Verdict = verdict.Verdict{Status: verdict.Pass}
		}
		if err := includeScriptedTypecheck(filepath.Join(tree, files[0]), filepath.Join(tree, m.Dir, m.Quint.Main), m.Quint.Module); err != nil {
			return err
		}
	}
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
	formed := make(chan struct{})
	var formErr error
	return s.overlap(
		func(form *session) error {
			defer close(formed)
			runCheckPool(ctx, s.options.Jobs, 1, len(unique), func(ctx context.Context, i int) report.Row {
				file := unique[i]
				out, seed := settings.run(ctx, form, m, tree, file, "")
				bounds := "file=" + file + " samples=" + settings.samples
				result := verdict.QuintTest(out)
				if withTypecheck && i == 0 && out.Code != 0 && result.Status == verdict.Pass {
					result = verdict.Unavailable(out, "Quint did not finish the combined typecheck and test")
				}
				return report.Row{Model: m.ID, Stage: "test", Verdict: result, Backend: settings.backend, Bounds: bounds, Seed: seed, Elapsed: out.Elapsed}
			}, func(row report.Row) bool { return unfinishedRows([]report.Row{row}) }, func(i int, row report.Row, used report.Usage) {
				passed[i] = row.Verdict.Status == verdict.Pass
				if withTypecheck && i == 0 {
					if typecheck.Verdict.Status == verdict.Pass {
						typecheck.Verdict = noResult("the clean scripted check did not pass")
						if passed[i] || row.Verdict.Status == verdict.Fail {
							typecheck.Verdict = verdict.Verdict{Status: verdict.Pass, Detail: "Quint checked types and effects in the clean scripted run"}
						}
					}
					form.record(typecheck)
				}
				form.time(m.ID, "test", row.Bounds, row.Elapsed, used)
				form.record(row)
			})
			formErr = interruptErr(ctx)
			return formErr
		},
		func(copies *session) error {
			// The fit rule searches the orders in which a deep leg's commands can queue. Copies that queue beside the
			// other stages give it more orders than it can search.
			if s.options.Jobs <= 1 || s.options.Depth == "deep" {
				<-formed
			}
			faults := m.TestStageFaults(s.options.Depth)
			var tested []testedFault
			runCheckPool(ctx, s.options.Jobs, 1, len(faults), func(ctx context.Context, i int) testedFault {
				return copies.testFault(ctx, m, faults[i], settings, unique)
			}, func(t testedFault) bool { return unfinishedChecks(t.checks) }, func(_ int, t testedFault, _ report.Usage) {
				tested = append(tested, t)
			})
			<-formed
			if formErr != nil {
				return nil
			}
			record := copies.recordFaultChecks(m)
			for i, t := range tested {
				record(i, t.settled(unique, passed), report.Usage{})
			}
			return interruptErr(ctx)
		},
	)
}

func includeScriptedTypecheck(script, main, module string) error {
	rel, err := filepath.Rel(filepath.Dir(script), main)
	if err != nil {
		return err
	}
	if err := os.Chmod(script, 0o600); err != nil {
		return err
	}
	file, err := os.OpenFile(script, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	spec := "./" + strings.TrimSuffix(filepath.ToSlash(rel), ".qnt")
	_, err = fmt.Fprintf(file, "\nmodule %s { import %s as Model from %q }\n", scriptedTypecheckModule, module, spec)
	return errors.Join(err, file.Close())
}

type testedFault struct {
	checks  []faultCheck
	none    report.Row
	restsOn []int
}

// A copy can finish before the files that declare its tests have run without the patch. A test that fails there too
// shows nothing about the fault, so the copy's result counts only once those files have passed.
func (t testedFault) settled(files []string, passed []bool) []faultCheck {
	for _, i := range t.restsOn {
		if !passed[i] {
			return unmetered(faultError(t.none, "unpatched tests did not pass: "+files[i])...)
		}
	}
	return t.checks
}

func (s *session) testFault(ctx context.Context, m manifest.Model, f manifest.Fault, settings quintTestRun, files []string) testedFault {
	match := "^(" + strings.Join(f.Tests, "|") + ")$"
	bounds := func(file string) string { return "file=" + file + " match=" + match + " samples=" + settings.samples }
	row := report.Row{Model: m.ID, Property: f.Violates, Fault: f.Name, Stage: "test", Backend: settings.backend, Bounds: bounds("none")}
	t := testedFault{none: row}
	undecided := func(rows []report.Row) testedFault {
		t.checks = unmetered(rows...)
		return t
	}
	for i, file := range files {
		if !slices.ContainsFunc(m.Quint.Tests, func(t string) bool { return filepath.Join(m.Dir, t) == file }) {
			continue
		}
		source, err := manifest.ReadSource(filepath.Join(s.Root, file))
		if err != nil {
			return undecided(faultError(row, err.Error()))
		}
		if runs := manifest.QuintRuns(source); slices.ContainsFunc(f.Tests, func(t string) bool { return runs[t] }) {
			t.restsOn = append(t.restsOn, i)
		}
	}
	if len(t.restsOn) == 0 {
		return undecided(faultError(row, "no test file declares "+strings.Join(f.Tests, ", ")))
	}
	if detail := limitDetail(ctx, ""); detail != "" {
		return undecided(faultError(row, detail))
	}
	t.checks = oneCheck(ctx, func(ctx context.Context) []report.Row {
		tree, err := s.faultTree(ctx, m, f, treeOptions{})
		if err != nil {
			return faultTreeError(ctx, row, err)
		}
		defer os.RemoveAll(tree)
		var outs []checker.Output
		for _, i := range t.restsOn {
			out, seed := settings.run(ctx, s, m, tree, files[i], match)
			outs = append(outs, out)
			row.Bounds, row.Seed, row.Verdict = bounds(files[i]), seed, verdict.TestFault(out, f.Tests)
			if row.Verdict.Status != verdict.Fail {
				break
			}
		}
		row.Elapsed = checker.Elapsed(outs...)
		return []report.Row{row}
	})
	return t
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
