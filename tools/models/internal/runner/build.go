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
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// BuildGo builds the test binary of each Go test of the models as run builds it - in a scratch tree
// of the model, with the entry's tags and -trimpath - and starts it running no test (-run '^$'), so
// a build cache it fills holds what run's go test then reads. It starts the binary rather than
// writing it with -c: go test compiles the test main of a binary it runs without DWARF and that of
// a binary -c writes with it, and the compile's action ID hashes that choice
// (cmd/go/internal/test/test.go, cmd/go/internal/work/exec.go at go1.27.3), so after a -c fill
// every check compiles its test main again. The binary's TestMain runs, so the fill needs what each
// TestMain needs at its start. It builds at the deep depth: goEnv gives the fill the tree's own
// workspace, the depth's name, and the Go inputs, seeds and cases it gives run's check of the entry
// at that depth. Lean artifacts must exist before Go compiles packages that link them, and before
// TestMain starts, so one Lean build supplies every test tree of that model. Different Lean models
// keep separate Go builds because their native artifacts may differ. The fill starts from the
// caller's environment without run's color settings or pinned Quint tools. A fuzz build is left
// out: -fuzz instruments the build, so its objects are cache entries of their own.
func (r Runner) BuildGo(ctx context.Context, models []manifest.Model) error {
	if r.Capture == nil {
		r.Capture = checker.Capture
	}
	if r.Packages == nil {
		r.Packages = (&selection.Packages{Root: r.Root, Run: r.Capture}).List
	}
	if r.InstallLean == nil {
		r.InstallLean = r.installLean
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
	for _, m := range models {
		if err := s.buildModelGo(ctx, m, built); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) buildModelGo(ctx context.Context, m manifest.Model, built map[[4]string]bool) error {
	var modelID, warm, exe string
	if m.Kind == "lean" && len(m.GoTests) != 0 {
		modelID = m.ID
		if _, err := s.prepareModelTools(ctx, m, modelChecks{lean: true}, nil); err != nil {
			return fmt.Errorf("%s: prepare Lean: %w", m.ID, err)
		}
		defer func() { s.leanEnv = nil }()
		var err error
		warm, err = s.tree(ctx, m, treeOptions{lean: true})
		if err != nil {
			return fmt.Errorf("%s: prepare Lean tree: %w", m.ID, err)
		}
		defer os.RemoveAll(warm)
		_, result, builtExe, _, err := s.leanBuild(ctx, m, filepath.Join(warm, m.Dir))
		if err != nil {
			return fmt.Errorf("%s: Lean build: %w", m.ID, err)
		}
		if result.Status != verdict.Pass {
			return fmt.Errorf("%s: Lean build did not pass: %s", m.ID, result.Detail)
		}
		exe = builtExe
	}
	for _, test := range m.GoTests {
		key := [4]string{modelID, filepath.Clean(test.Module), filepath.Clean(test.Package), strings.Join(slices.Sorted(slices.Values(test.Tags)), ",")}
		if built[key] {
			continue
		}
		built[key] = true
		if err := s.buildGo(ctx, m, test, warm, exe); err != nil {
			return fmt.Errorf("%s %s: %w", m.ID, test.Name, err)
		}
	}
	return nil
}

func (s *session) buildGo(ctx context.Context, m manifest.Model, test manifest.GoTest, warm, exe string) error {
	tree, err := s.tree(ctx, m, treeOptions{test: &test, warm: warm})
	if err != nil {
		return err
	}
	defer os.RemoveAll(tree)
	pkg := selection.GoPackage(test.Package)
	out := s.Capture(ctx, checker.Command{Args: buildGoCommand(test, pkg), Dir: filepath.Join(tree, test.Module), Env: s.goEnv(m, tree, exe, m.Depths[s.options.Depth])})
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
	_, err = fmt.Fprintf(s.Stdout, "models: built %s %s%s in %.1fs\n", test.Module, pkg, tagsLabel(test.Tags), took)
	return err
}

// buildGoCommand is the go test that fills the cache for an entry: run's build, running no test.
func buildGoCommand(test manifest.GoTest, pkg string) []string {
	return goTestCommand(test, "-run", "^$", pkg)
}

func tagsLabel(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	return " (tags " + strings.Join(tags, ",") + ")"
}
