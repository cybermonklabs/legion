package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
)

// A model that imports a file outside its directory names it in inputs; every tree a simulation,
// a transpile or a fault runs in holds it.
func TestEveryQuintTreeHoldsTheFilesTheModelImportsFromOutside(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}}
	for _, stage := range []string{"simulate", "exhaustive"} {
		f := faultPatch(t, s, stage, "model/model.qnt", "baseline", "fault")
		f.Violates = "mutex"
		routingJSON(t, &f, `{"Stage":"`+stage+`"}`)
		m.Faults = append(m.Faults, f)
	}
	file(t, s.Root, "model/uses.qnt", "module uses {\n  import x.* from \"../sibling/x\"\n}\n")
	file(t, s.Root, "sibling/x.qnt", "module x {}\n")
	m.Inputs = append(m.Inputs, manifest.Input{Path: "sibling/x.qnt", Depth: "ci", Use: "go-test-data"})
	var mu sync.Mutex
	held := map[string][]string{}
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		stage := "exhaustive"
		if !isTranspile(c) && !isTLC(c) {
			stage = "simulate"
		}
		if !isTLC(c) { // The transpile and the simulation read the tree; TLC reads the transpiled module.
			_, err := os.Stat(filepath.Join(c.Dir, "..", "sibling", "x.qnt"))
			mu.Lock()
			held[stage] = append(held[stage], sourceOf(t, checker.Command{Dir: c.Dir})+map[bool]string{true: " has the input", false: " lacks the input"}[err == nil])
			mu.Unlock()
		}
		switch {
		case isTranspile(c):
			return transpiledFrom(t, c)
		case isTLC(c) && tlcSourceOf(t, c) == "fault":
			return checker.Output{Text: tlcBad, Code: 12}
		case isTLC(c):
			return checker.Output{Text: tlcOK}
		case sourceOf(t, c) == "fault":
			return checker.Output{Text: "[violation] Found an issue (1ms).\n ❌ mutex\n", Code: 1}
		}
		return checker.Output{Text: simOK}
	}
	s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
	for stage, want := range map[string][]string{
		"simulate":   {"baseline has the input", "fault has the input"},
		"exhaustive": {"baseline has the input", "fault has the input"},
	} {
		if got := held[stage]; !slices.Equal(got, want) {
			t.Errorf("%s trees: %q, want %q", stage, got, want)
		}
	}
	if len(s.results.Rows) != 4 || s.results.ExitCode() != 0 {
		t.Fatal(s.results.Rows)
	}
}
