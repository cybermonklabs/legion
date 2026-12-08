package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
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
// at that depth. The fill does not get what run adds: NO_COLOR, FORCE_COLOR, a Quint run's pinned
// tools and the Lean executable; it starts from the caller's environment. A package two entries
// share, under the same tags, is built once. A fuzz build is left out: -fuzz instruments the build,
// so its objects are cache entries of their own.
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
	built := map[[3]string]bool{}
	for _, m := range models {
		for _, test := range m.GoTests {
			key := [3]string{filepath.Clean(test.Module), filepath.Clean(test.Package), strings.Join(slices.Sorted(slices.Values(test.Tags)), ",")}
			if built[key] {
				continue
			}
			built[key] = true
			if err := s.buildGo(ctx, m, test); err != nil {
				return fmt.Errorf("%s %s: %w", m.ID, test.Name, err)
			}
		}
	}
	return nil
}

func (s *session) buildGo(ctx context.Context, m manifest.Model, test manifest.GoTest) error {
	tree, err := s.tree(ctx, m, treeOptions{test: &test})
	if err != nil {
		return err
	}
	defer os.RemoveAll(tree)
	pkg := selection.GoPackage(test.Package)
	out := s.Capture(ctx, checker.Command{Args: buildGoCommand(test, pkg), Dir: filepath.Join(tree, test.Module), Env: s.goEnv(m, tree, "", m.Depths[s.options.Depth])})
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
