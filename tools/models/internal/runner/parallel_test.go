package runner

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

func TestGoSettingsReachBaselineAndFault(t *testing.T) {
	s, m, _ := fixture(t)
	s.options.Depth = "deep"
	s.env["MODELS_DEPTH"] = "wrong"
	s.env["LEGION_TEST_MODEL_TRACE_CACHE"] = "wrong"
	m.GoTests[0].Run = "^TestComparison$"
	m.GoTests[0].Parallel = 16
	f := faultPatch(t, s, "change", "source/logic.go", "original", "changed")
	f.Violates = "agrees"
	m.Faults = []manifest.Fault{f}
	var works []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if c.Env["MODELS_DEPTH"] != "deep" || c.Env["LEGION_TEST_MODEL_TRACE_CACHE"] != filepath.Join(s.work, "traces") {
			t.Errorf("Go environment: depth=%q cache=%q", c.Env["MODELS_DEPTH"], c.Env["LEGION_TEST_MODEL_TRACE_CACHE"])
		}
		if work := c.Env["GOWORK"]; work != filepath.Join(filepath.Dir(c.Dir), "go.work") || !manifest.RegularFile(work) {
			t.Errorf("tree workspace %q is not the tree's own go.work", work)
		}
		if c.Args[1] == "list" {
			works = append(works, c.Env["GOWORK"])
			return checker.Output{Text: goPackage + "\n"}
		}
		i := slices.Index(c.Args, "-parallel")
		if i < 0 || c.Args[i+1] != "16" {
			t.Errorf("missing subtest parallelism: %v", c.Args)
		}
		return checker.Output{Text: goEvents("TestComparison", "pass")}
	}
	s.model(t.Context(), selection.Model{Model: m, Stages: []string{"go-tests"}}, nil)
	if len(works) != 2 || works[0] == works[1] {
		t.Fatalf("baseline/fault workspaces: %v", works)
	}
}
