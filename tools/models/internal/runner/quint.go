package runner

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strconv"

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
	// A file that only a selected property's own Quint call names fails here too, not as NORESULT
	// on that property.
	for _, p := range m.Properties {
		add(p.Quint.Main)
	}
	// The files are checked side by side, each a checker on one slot of the --jobs pool that writes
	// its result to a file of its own, and recorded in file order.
	backend := "quint " + s.env["QUINT_VERSION"]
	runCheckPool(ctx, s.options.Jobs, 1, len(files), func(ctx context.Context, i int) report.Row {
		file, result := files[i], filepath.Join(tree, "typecheck-"+strconv.Itoa(i)+".json")
		out := s.capture(ctx, checker.Command{Args: []string{s.env["QUINT"], "typecheck", filepath.Join(dir, file), "--out", result}, Dir: dir, Env: s.env})
		return report.Row{Model: m.ID, Stage: "typecheck", Verdict: verdict.Typecheck(out, result), Backend: backend, Bounds: "main=" + file, Elapsed: out.Elapsed}
	}, func(row report.Row) bool { return unfinishedRows([]report.Row{row}) }, func(_ int, row report.Row, used report.Usage) {
		s.time(m.ID, "typecheck", row.Bounds, row.Elapsed, used)
		s.record(row)
	})
	return interruptErr(ctx)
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
	evaluator := cmp.Or(m.Quint.TestBackend, "rust")
	var backend string
	if evaluator == "rust" {
		backend = s.rustBackend()
	} else {
		backend = "quint " + s.env["QUINT_VERSION"] + " / " + evaluator
	}
	pin, samples := "0x51a7", "10000"
	if depth.Simulate != nil {
		pin, samples = depth.Simulate.Seed, depth.Simulate.Samples.String()
	}
	seen := map[string]bool{}
	unique := files[:0]
	for _, file := range files {
		if seen[file] {
			continue
		}
		seen[file] = true
		unique = append(unique, file)
	}
	runCheckPool(ctx, s.options.Jobs, 1, len(unique), func(ctx context.Context, i int) report.Row {
		file := unique[i]
		var seed string
		out := checker.Output{Code: -1, Problem: limitDetail(ctx, "interrupted")}
		if ctx.Err() == nil {
			seed = s.simulationSeed(pin)
			// Quint 0.35.0's TypeScript evaluator crashes in its trace recorder at --verbosity=3.
			verbosity := "3"
			if evaluator == "typescript" {
				verbosity = "2"
			}
			args := []string{s.env["QUINT"], "test", filepath.Join(tree, file), "--backend=" + evaluator, "--seed=" + seed, "--max-samples=" + samples, "--verbosity=" + verbosity}
			if file == filepath.Join(m.Dir, m.Quint.Main) {
				args = append(args, "--main", m.Quint.Module)
			}
			out = s.capture(ctx, checker.Command{Args: args, Dir: filepath.Join(tree, m.Dir), Env: s.env})
			if limitBeforeStart(ctx, out) {
				seed = ""
			}
		}
		bounds := "file=" + file + " samples=" + samples
		return report.Row{Model: m.ID, Stage: "test", Verdict: verdict.QuintTest(out), Backend: backend, Bounds: bounds, Seed: seed, Elapsed: out.Elapsed}
	}, func(row report.Row) bool { return unfinishedRows([]report.Row{row}) }, func(_ int, row report.Row, used report.Usage) {
		s.time(m.ID, "test", row.Bounds, row.Elapsed, used)
		s.record(row)
	})
	return interruptErr(ctx)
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
