package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

// BuildGo builds each Go program run compiles for the models' Go tests, as run builds it - in a
// scratch tree of the model, with the entry's tags and -trimpath - and starts it running no test
// (-run '^$'), so a build cache it fills holds what run's go test then reads:
//   - each entry's test binary, as the go-tests stage and a planted fault build it;
//   - for an entry with a fuzz target, its fuzz build: -fuzz instruments the build, so its objects
//     are cache entries of their own. The fill fuzzes for one input (-fuzztime 1x), the least go
//     test takes with -fuzz;
//   - for each fault whose property the entry decides, the test binary in the fault's patched tree,
//     as goFault builds it, so a fault that edits Go source finds its edited packages built too.
//
// It starts the binary rather than writing it with -c: go test compiles the test main of a binary it
// runs without DWARF and that of a binary -c writes with it, and the compile's action ID hashes that
// choice (cmd/go/internal/test/test.go, cmd/go/internal/work/exec.go at go1.27.3), so after a -c
// fill every check compiles its test main again. The binary's TestMain runs, so the fill needs what
// each TestMain needs at its start. It builds at the deep depth: goEnv gives the fill the tree's own
// workspace, the depth's name, and the Go inputs, seeds and cases it gives run's check of the entry
// at that depth. The fill does not get what run adds: NO_COLOR, FORCE_COLOR, a Quint run's pinned
// tools and the Lean executable; it starts from the caller's environment. A package two entries
// share, under the same tags, is built once.
func (r Runner) BuildGo(ctx context.Context, models []manifest.Model) error {
	if r.Capture == nil {
		r.Capture = checker.Capture
	}
	if r.Packages == nil {
		r.Packages = (&selection.Packages{Root: r.Root, Run: r.Capture}).List
	}
	work, err := os.MkdirTemp("", "legion-models-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	// The deep depth copies every Go input, whichever depth then reads it; its seeds and cases are
	// the ones the fill's TestMain sees.
	s := session{Runner: r, work: work, env: checker.Environment(), options: Options{Depth: "deep"}}
	built := map[[4]string]bool{}
	fill := func(m manifest.Model, test manifest.GoTest, f manifest.Fault, fuzz bool) error {
		kind := "test"
		if fuzz {
			kind = "fuzz"
		} else if f.Name != "" {
			kind = "fault " + m.ID + " " + f.Name
		}
		key := [4]string{filepath.Clean(test.Module), filepath.Clean(test.Package), strings.Join(slices.Sorted(slices.Values(test.Tags)), ","), kind}
		if built[key] {
			return nil
		}
		built[key] = true
		return s.buildGo(ctx, m, test, f, fuzz)
	}
	for _, m := range models {
		for _, test := range m.GoTests {
			if err := fill(m, test, manifest.Fault{}, false); err != nil {
				return fmt.Errorf("%s %s: %w", m.ID, test.Name, err)
			}
			if test.Fuzz != "" {
				if err := fill(m, test, manifest.Fault{}, true); err != nil {
					return fmt.Errorf("%s %s fuzz: %w", m.ID, test.Name, err)
				}
			}
			for _, f := range m.Faults {
				if !slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.Name == f.Violates && p.GoTest == test.Name }) {
					continue
				}
				if err := fill(m, test, f, false); err != nil {
					return fmt.Errorf("%s %s fault %s: %w", m.ID, test.Name, f.Name, err)
				}
			}
		}
	}
	return nil
}

// buildGo fills the cache with one build of an entry: its test binary in a tree of the model, or in
// the tree of the fault f where f names one, or its fuzz build.
func (s *session) buildGo(ctx context.Context, m manifest.Model, test manifest.GoTest, f manifest.Fault, fuzz bool) error {
	var tree string
	var err error
	if f.Name != "" {
		tree, err = s.faultTree(ctx, m, f, treeOptions{test: &test})
	} else {
		tree, err = s.tree(ctx, m, treeOptions{test: &test})
	}
	if err != nil {
		return err
	}
	defer os.RemoveAll(tree)
	pkg := selection.GoPackage(test.Package)
	args := buildGoCommand(test, pkg)
	what := ""
	switch {
	case fuzz:
		args = buildFuzzCommand(test, pkg)
		what = " fuzz " + test.Fuzz
	case f.Name != "":
		what = " fault " + f.Name
	}
	out := s.Capture(ctx, checker.Command{Args: args, Dir: filepath.Join(tree, test.Module), Env: s.goEnv(m, tree, "", m.Depths[s.options.Depth])})
	if out.Problem != "" {
		return fmt.Errorf("go test: %s", out.Problem)
	}
	if out.Code != 0 {
		return fmt.Errorf("go test exited %d: %s", out.Code, strings.TrimSpace(out.Text))
	}
	var took float64
	if out.Elapsed != nil {
		took = out.Elapsed.Seconds()
	}
	_, err = fmt.Fprintf(s.Stdout, "models: built %s %s%s%s in %.1fs\n", test.Module, pkg, tagsLabel(test.Tags), what, took)
	return err
}

// buildGoCommand is the go test that fills the cache for an entry: run's build, running no test.
func buildGoCommand(test manifest.GoTest, pkg string) []string {
	return goTestCommand(test, "-run", "^$", pkg)
}

// buildFuzzCommand is the go test that fills the cache with an entry's fuzz build: the fuzz stage's
// build flags (checkGo's -fuzz of the one fuzz target), running no test and fuzzing for one input.
func buildFuzzCommand(test manifest.GoTest, pkg string) []string {
	return goTestCommand(test, "-run", "^$", "-fuzz", "^"+test.Fuzz+"$", "-fuzztime", "1x", pkg)
}

func tagsLabel(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	return " (tags " + strings.Join(tags, ",") + ")"
}
