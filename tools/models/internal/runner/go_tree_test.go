package runner

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func TestEntriesOfOnePackageShareOneScratchTree(t *testing.T) {
	s, m, _ := fixture(t)
	s.options.Jobs = 4
	m.GoTests = append(m.GoTests,
		manifest.GoTest{Name: "again", Module: "mod", Package: "./checks", Run: "TestComp", Tags: []string{"lean", "linux_model"}},
		manifest.GoTest{Name: "other", Module: "mod", Package: "./library", Run: "TestComp", Tags: []string{"linux_model", "lean"}})
	m.Properties = append(m.Properties,
		manifest.Property{Name: "again", Kind: "hold", GoTest: "again"},
		manifest.Property{Name: "other", Kind: "hold", GoTest: "other"})
	var mu sync.Mutex
	dirs := map[string][]string{}
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "go" && c.Args[1] == "test" && slices.Contains(c.Args, "-json") {
			mu.Lock()
			pkg := c.Args[len(c.Args)-1]
			dirs[pkg] = append(dirs[pkg], c.Dir)
			mu.Unlock()
		}
		return reply(c)
	}
	s.model(t.Context(), selection.Model{Model: m, Stages: []string{"go-tests"}}, nil)
	rows := s.results.Rows
	if len(rows) != 3 || slices.ContainsFunc(rows, func(r report.Row) bool { return r.Verdict.Status != verdict.Pass }) {
		t.Fatalf("rows %+v, want three passes", rows)
	}
	checks, library := dirs["./checks"], dirs["./library"]
	if len(checks) != 2 || checks[0] != checks[1] {
		t.Errorf("the two entries of ./checks ran in %q, want one scratch tree", checks)
	}
	if len(library) != 1 || len(checks) > 0 && library[0] == checks[0] {
		t.Errorf("./library ran in %q, beside ./checks in %q; want a tree of its own", library, checks)
	}
}
