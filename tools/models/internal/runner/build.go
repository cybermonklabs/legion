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

// BuildGo builds the test binary of each Go test of the models as run builds it - in a scratch tree
// of the model, in that tree's environment, with the entry's tags and -trimpath - and writes it to a
// scratch path, running nothing (go test -c -o), so a build cache it fills holds what run's go test
// then reads. Nothing of the package runs: a TestMain or an initializer that needs what only run
// gives it cannot fail the build. A package two entries share, under the same tags, is built once.
// A fuzz build is left out: -fuzz instruments the build, so its objects are cache entries of their
// own.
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
	// The deep depth copies every Go input, whichever depth then reads it.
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
	binary := filepath.Join(s.work, "build-go.test")
	defer os.Remove(binary)
	out := s.Capture(ctx, checker.Command{Args: goCommand(test, "test", "-count=1", "-c", "-o", binary, pkg), Dir: filepath.Join(tree, test.Module), Env: s.goEnv(m, tree, "")})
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

func tagsLabel(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	return " (tags " + strings.Join(tags, ",") + ")"
}
