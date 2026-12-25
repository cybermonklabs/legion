package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

func leggedLeanFixture(t *testing.T) *declaredFixture {
	t.Helper()
	f := newDeclaredFixture(t)
	f.m.Properties = append(f.m.Properties,
		manifest.Property{Name: "agrees", Kind: "hold", GoTest: "comparison"},
		manifest.Property{Name: "seedsAgree", Kind: "hold", GoTest: "seeds"})
	f.m.GoTests = []manifest.GoTest{
		{Name: "comparison", Module: "lean", Package: ".", Run: "^FuzzCopy$", Fuzz: "FuzzCopy", Tags: []string{"leanlink"}},
		{Name: "seeds", Module: "lean", Package: ".", Run: "^TestSeeds$", Tags: []string{"leanlink"}},
	}
	f.m.Faults = append(f.m.Faults, manifest.Fault{Name: "go-drops", Patch: "faults/go-drops.patch", Violates: "agrees"})
	f.m.Depths = map[string]manifest.Depth{"ci": {Seeds: []string{"7"}, Fuzz: "1s", Legs: []manifest.Leg{
		{Name: "proofs", Stages: []string{"build", "axioms"}},
		{Name: "compare", Stages: []string{"go-tests", "fuzz"}, GoTests: []string{"comparison"}},
		{Name: "seeds", Stages: []string{"go-tests"}, GoTests: []string{"seeds"}},
	}}, "deep": {}}
	file(t, f.r.Root, "lean/go.mod", "module example.com/lean\ngo 1.27.3\n")
	file(t, f.r.Root, "lean/testdata/fuzz/FuzzCopy/seed", "go test fuzz v1\nint(1)\n")
	f.verdicts(t, f.library, f.caughtFault(t, "t1-broken"))
	f.declared.GoTests = map[string]DeclaredBinary{
		"comparison": {Binary: "_main/model.test", ImportPath: goPackage},
		"seeds":      {Binary: "_main/model.test", ImportPath: goPackage},
	}
	f.declared.GoFaults = map[string]DeclaredBinary{"go-drops": {Binary: "_main/go-drops.test", Patch: "faults/go-drops.patch", Baseline: "comparison"}}
	f.r.Capture = func(_ context.Context, c checker.Command) checker.Output {
		test := "TestSeeds"
		if slices.ContainsFunc(c.Args, func(a string) bool { return strings.HasPrefix(a, "-test.run=^FuzzCopy$") }) {
			test = "FuzzCopy"
		}
		if filepath.Base(c.Args[4]) == "go-drops.test" {
			return checker.Output{Text: goEvents(test, "fail")}
		}
		return checker.Output{Text: goEvents(test, "pass")}
	}
	return f
}

func (f *declaredFixture) runSelected(t *testing.T, m selection.Model) []string {
	t.Helper()
	raw, err := json.Marshal(f.declared)
	if err != nil {
		t.Fatal(err)
	}
	env := checker.Environment()
	env["TEST_SRCDIR"] = f.srcdir
	env[DeclaredKey] = string(raw)
	s := &session{Runner: f.r, work: t.TempDir(), options: Options{Depth: "ci", Jobs: 1}, env: env}
	s.model(t.Context(), m, nil)
	var rows []string
	for _, row := range s.results.Rows {
		rows = append(rows, rowKey(row))
	}
	return rows
}

func rowKey(row report.Row) string {
	return fmt.Sprintf("%s %s %s fault=%s: %s %s", row.Model, row.Property, row.Stage, row.Fault, row.Verdict.Status, row.Verdict.Detail)
}

func TestTheLegsOfALeanModelRunTheRowsOfItsWholeDepth(t *testing.T) {
	f := leggedLeanFixture(t)
	models := []manifest.Model{f.m.Model}
	sel := func(leg string) selection.Model {
		t.Helper()
		got, err := selection.Select(t.Context(), f.r.Root, models, selection.Options{Models: []string{"airlock"}, Depth: "ci", Leg: leg, Jobs: 1}, nil, io.Discard)
		if err != nil || len(got) != 1 {
			t.Fatalf("select leg %q: %+v, %v", leg, got, err)
		}
		return got[0]
	}
	whole := f.runSelected(t, sel(""))
	var legs []string
	for _, leg := range []string{"proofs", "compare", "seeds"} {
		legs = append(legs, f.runSelected(t, sel(leg))...)
	}
	slices.Sort(whole)
	slices.Sort(legs)
	if !slices.Equal(whole, legs) || len(whole) != 9 {
		t.Fatalf("the whole depth's %d rows:\n%s\nthe legs' %d rows:\n%s", len(whole), strings.Join(whole, "\n"), len(legs), strings.Join(legs, "\n"))
	}
	for _, want := range []string{
		"airlock T1 build fault=: PASS", "airlock T1 build fault=t1-broken: PASS", "airlock agrees go-tests fault=go-drops: PASS",
		"airlock agrees fuzz fault=: PASS", "airlock seedsAgree go-tests fault=: PASS",
	} {
		if !slices.ContainsFunc(whole, func(row string) bool { return strings.HasPrefix(row, want) }) {
			t.Errorf("no row %q in:\n%s", want, strings.Join(whole, "\n"))
		}
	}
}
