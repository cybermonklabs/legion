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

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func (s *session) quintStatic(ctx context.Context, selected selection.Model, depth manifest.Depth) error {
	if slices.Contains(selected.Stages, "typecheck") {
		if err := s.typecheck(ctx, selected.Model, depth); err != nil {
			return err
		}
	}
	if err := interruptErr(ctx); err != nil {
		return err
	}
	if slices.Contains(selected.Stages, "test") {
		return s.quintTest(ctx, selected.Model, depth)
	}
	return nil
}

func (s *session) typecheck(ctx context.Context, m manifest.Model, depth manifest.Depth) error {
	tree, err := s.quintTree(ctx, m, treeOptions{})
	if err != nil {
		return err
	}
	defer os.RemoveAll(tree)
	dir := filepath.Join(tree, m.Dir)
	files := []string{filepath.Clean(m.Quint.Main)}
	for _, stage := range []*manifest.Search{depth.Simulate, depth.Exhaustive} {
		if stage != nil && stage.Main != "" {
			file := filepath.Clean(stage.Main)
			if !slices.Contains(files, file) {
				files = append(files, file)
			}
		}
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
		out := s.capture(ctx, checker.Command{Args: []string{s.env["QUINT"], "typecheck", filepath.Join(dir, file), "--out", result}, Dir: dir, Env: s.env})
		if err := interruptErr(ctx); err != nil {
			return err
		}
		bounds := "main=" + file
		s.results.Time(m.ID, "typecheck", bounds, out.Elapsed)
		s.record(report.Row{Model: m.ID, Stage: "typecheck", Verdict: verdict.Typecheck(out, result), Backend: backend, Bounds: bounds, Elapsed: out.Elapsed})
	}
	return nil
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
	seed, samples := "0x51a7", "10000"
	if depth.Simulate != nil {
		seed, samples = depth.Simulate.Seed, depth.Simulate.Samples.String()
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
		currentSeed := s.simulationSeed(seed)
		// Quint 0.35.0's TypeScript evaluator crashes in its trace recorder at --verbosity=3.
		verbosity := "3"
		if evaluator == "typescript" {
			verbosity = "2"
		}
		args := []string{s.env["QUINT"], "test", filepath.Join(tree, file), "--backend=" + evaluator, "--seed=" + currentSeed, "--max-samples=" + samples, "--verbosity=" + verbosity}
		if file == filepath.Join(m.Dir, m.Quint.Main) {
			args = append(args, "--main", m.Quint.Module)
		}
		out := s.capture(ctx, checker.Command{Args: args, Dir: filepath.Join(tree, m.Dir), Env: s.env})
		bounds := "file=" + file + " samples=" + samples
		return report.Row{Model: m.ID, Stage: "test", Verdict: verdict.QuintTest(out), Backend: backend, Bounds: bounds, Seed: currentSeed, Elapsed: out.Elapsed}
	}, func(row report.Row) bool { return unfinishedRows([]report.Row{row}) }, func(_ int, row report.Row) {
		s.results.Time(m.ID, "test", row.Bounds, row.Elapsed)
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
