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

func buildGoCommand(test manifest.GoTest, pkg string) []string {
	return goTestCommand(test, "-run", "^$", pkg)
}

func tagsLabel(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	return " (tags " + strings.Join(tags, ",") + ")"
}
