package runner

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/report"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

func TestDeclaredExecutableEntriesOfOnePackageRunSideBySide(t *testing.T) {
	s, m, _ := fixture(t)
	s.options.Jobs = 2
	m.GoTests = []manifest.GoTest{
		{Name: "first", Module: "mod", Package: "./checks", Run: "^TestFirst$"},
		{Name: "second", Module: "mod", Package: "./checks", Run: "^TestSecond$"},
	}
	m.Properties = []manifest.Property{{Name: "firstAgrees", Kind: "hold", GoTest: "first"}, {Name: "secondAgrees", Kind: "hold", GoTest: "second"}}
	s.env["TEST_SRCDIR"] = s.work
	s.env["MODELS_GO_TEST_BINARY"] = `{"model":"fixture","module":"mod","package":"checks","import_path":"example.com/checks","binary":"_main/checks.test","test2json":"_main/test2json"}`
	var mu sync.Mutex
	started := map[string]time.Duration{}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			name := strings.Trim(strings.TrimPrefix(c.Args[len(c.Args)-1], "-test.run="), "^$")
			mu.Lock()
			started[name] = time.Since(start)
			mu.Unlock()
			<-time.After(2 * time.Minute)
			return checker.Output{Text: goEvents(name, "pass")}
		}
		s.model(t.Context(), selection.Model{Model: m, Stages: []string{"go-tests"}}, nil)
	})
	if want := map[string]time.Duration{"TestFirst": 0, "TestSecond": 0}; !maps.Equal(started, want) {
		t.Errorf("declared executables started at %v, want %v", started, want)
	}
}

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
