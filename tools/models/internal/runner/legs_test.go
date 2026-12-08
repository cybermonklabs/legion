package runner

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
)

// A leg's run reports only the checks its own stages decide, so the Go leg of a model passes
// without the temporal property and the Quint fault that its other leg decides. `--stage go-tests`
// alone reports both as NOTRUN, and the run exits 3.
func TestALegReportsOnlyTheChecksItsStagesDecide(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    selection.Options
		want []string
		exit int
	}{
		{"--leg go", selection.Options{Leg: "go"}, []string{"agrees go-tests PASS"}, 0},
		{"--stage go-tests", selection.Options{Stages: []string{"go-tests"}}, []string{
			"live exhaustive NOTRUN", "agrees go-tests PASS", "mutex no-guard exhaustive NOTRUN"}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "live", Kind: "hold", Temporal: true}, {Name: "agrees", Kind: "hold", GoTest: "comparison"}}
			m.Faults = []manifest.Fault{{Name: "no-guard", Violates: "mutex", Patch: "patches/no-guard.patch"}}
			ci := m.Depths["ci"]
			ci.Legs = []manifest.Leg{{Name: "quint", Stages: []string{"typecheck", "simulate", "exhaustive"}}, {Name: "go", Stages: []string{"go-tests"}}}
			m.Depths["ci"] = ci
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				switch {
				case c.Args[0] == "go" && c.Args[1] == "list":
					return checker.Output{Text: goPackage + "\n"}
				case c.Args[0] == "go" && slices.Contains(c.Args, "-list"):
					return checker.Output{Text: "TestComp\n"}
				case c.Args[0] == "go":
					return checker.Output{Text: goEvents("TestComp", "pass")}
				}
				t.Errorf("the Go leg ran a checker of another leg: %v", c.Args)
				return checker.Output{}
			}
			o := tc.o
			o.Models, o.Depth, o.Jobs = []string{m.ID}, "ci", 1
			models, err := selection.Select(t.Context(), s.Root, []manifest.Model{*m}, o, nil, io.Discard)
			if err != nil || len(models) != 1 {
				t.Fatalf("select: %v (%v)", models, err)
			}
			s.model(t.Context(), models[0], nil)
			var rows []string
			for _, row := range s.results.Rows {
				rows = append(rows, strings.Join(strings.Fields(row.Property+" "+row.Fault+" "+row.Stage+" "+row.Verdict.Status), " "))
			}
			if !slices.Equal(rows, tc.want) || s.results.ExitCode() != tc.exit {
				t.Fatalf("rows %q exit %d, want %q exit %d", rows, s.results.ExitCode(), tc.want, tc.exit)
			}
		})
	}
}
