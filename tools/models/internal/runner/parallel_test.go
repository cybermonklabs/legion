package runner

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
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

// Go checks run side by side up to --jobs, two of one package as well as one of another, each a
// go test of its own, and their rows still come in manifest order.
func TestGoChecksRunSideBySideWhateverTheirPackage(t *testing.T) {
	s, m, _ := fixture(t)
	s.options.Jobs = 3
	s.options.Report = filepath.Join(s.Root, "report.jsonl")
	tests := []manifest.GoTest{m.GoTests[0], m.GoTests[0], m.GoTests[0]}
	tests[0].Name, tests[0].Run = "first", "^TestFirst$"
	tests[1].Name, tests[1].Run = "second", "^TestSecond$"
	tests[2].Name, tests[2].Run, tests[2].Package = "other", "^TestOther$", "other"
	m.GoTests = tests
	m.Properties = nil
	for _, test := range tests {
		m.Properties = append(m.Properties, manifest.Property{Name: test.Name + "Agrees", Kind: "hold", GoTest: test.Name})
	}
	var mu sync.Mutex
	caches := map[string]bool{}
	// Under synctest the wait below ends on the fake clock, so a loaded
	// machine cannot fail a run that does go side by side. The channels belong
	// to the bubble, which idles only on what it owns.
	synctest.Test(t, func(t *testing.T) {
		started := map[string]chan struct{}{"TestFirst": make(chan struct{}), "TestSecond": make(chan struct{}), "TestOther": make(chan struct{})}
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			mu.Lock()
			caches[c.Env["LEGION_TEST_MODEL_TRACE_CACHE"]] = true
			mu.Unlock()
			if c.Args[1] == "list" {
				return checker.Output{Text: goPackage + "\n"}
			}
			i := slices.Index(c.Args, "-run")
			name := strings.Trim(c.Args[i+1], "^$")
			close(started[name])
			for other, ch := range started {
				select {
				case <-ch:
				case <-time.After(3 * time.Second):
					t.Errorf("%s did not run beside %s", other, name)
				case <-ctx.Done():
					return checker.Output{Problem: "cancelled"}
				}
			}
			return checker.Output{Text: goEvents(name, "pass")}
		}
		s.model(t.Context(), selection.Model{Model: m, Stages: []string{"go-tests"}}, nil)
	})
	if len(caches) != 1 || !caches[filepath.Join(s.work, "traces")] {
		t.Errorf("trace caches: %v", caches)
	}
	if len(s.results.Rows) != 3 {
		t.Fatalf("rows: %+v", s.results.Rows)
	}
	for i, row := range s.results.Rows {
		if row.Property != m.Properties[i].Name || row.Verdict.Status != verdict.Pass {
			t.Errorf("row %d: %+v", i, row)
		}
	}
}
