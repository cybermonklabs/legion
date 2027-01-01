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
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

func (r Runner) BuildGo(ctx context.Context, models []manifest.Model) error {
	if r.Capture == nil {
		r.Capture = checker.Capture
	}
	if r.PrepareLean == nil {
		r.PrepareLean = r.prepareLean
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
	built := map[[4]string]bool{}
	for _, m := range models {
		var exe string
		if m.Lean.Cgo && len(m.GoTests) > 0 {
			if _, err := s.prepareModelTools(ctx, m, modelChecks{lean: true}, nil); err != nil {
				return err
			}
			tree, err := s.tree(ctx, m, treeOptions{lean: true})
			if err != nil {
				return err
			}
			out, built, binary, _, err := s.leanBuild(ctx, m, filepath.Join(tree, m.Dir), manifest.LeanBuildBound)
			if err != nil {
				return err
			}
			if built.Status != verdict.Pass {
				return fmt.Errorf("%s: Lean build: %s: %s", m.ID, built.Detail, out.Text)
			}
			exe = binary
		}
		for _, test := range m.GoTests {
			key := [4]string{filepath.Clean(test.Module), filepath.Clean(test.Package), strings.Join(slices.Sorted(slices.Values(test.Tags)), ","), exe}
			if built[key] {
				continue
			}
			built[key] = true
			if err := s.buildGo(ctx, m, test, exe); err != nil {
				return fmt.Errorf("%s %s: %w", m.ID, test.Name, err)
			}
		}
	}
	return nil
}

func (s *session) buildGo(ctx context.Context, m manifest.Model, test manifest.GoTest, exe string) error {
	tree, err := s.tree(ctx, m, treeOptions{test: &test})
	if err != nil {
		return err
	}
	defer os.RemoveAll(tree)
	mod := filepath.Join(tree, test.Module)
	env := s.goEnv(m, tree, exe, m.Depths[s.options.Depth])
	if err := s.linkLeanBuild(ctx, m, exe, tree, mod, env); err != nil {
		return err
	}
	stamp, err := s.stampFlags(ctx)
	if err != nil {
		return err
	}
	pkg := selection.GoPackage(test.Package)
	out := s.Capture(ctx, checker.Command{Args: buildGoCommand(test, stamp, pkg), Dir: mod, Env: env})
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

func buildGoCommand(test manifest.GoTest, stamp []string, pkg string) []string {
	return goTestCommand(test, stamp, "-run", "^$", pkg)
}

func tagsLabel(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	return " (tags " + strings.Join(tags, ",") + ")"
}
