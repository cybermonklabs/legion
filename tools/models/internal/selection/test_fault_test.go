package selection

import (
	"io"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
)

// Exactly one leg runs a fault with tests: the one that runs the test stage, wherever its property is decided.
func TestTestFaultRunsInTheLegThatRunsTheTests(t *testing.T) {
	for _, tc := range []struct {
		name string
		legs []manifest.Leg
		want []string
	}{
		{"test in the deciding leg", []manifest.Leg{
			{Name: "quint", Stages: []string{"typecheck", "test", "simulate", "exhaustive"}},
			{Name: "go", Stages: []string{"go-tests"}},
		}, []string{"quint"}},
		{"test apart from the deciding leg", []manifest.Leg{
			{Name: "quint", Stages: []string{"typecheck", "simulate", "exhaustive"}},
			{Name: "go", Stages: []string{"typecheck", "test", "go-tests"}},
		}, []string{"go"}},
		{"control: no leg with test", []manifest.Leg{
			{Name: "quint", Stages: []string{"typecheck", "simulate", "exhaustive"}},
			{Name: "go", Stages: []string{"go-tests"}},
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := legged()
			m.Faults = append(m.Faults, manifest.Fault{Name: "scripted", Violates: "safe", Tests: []string{"refusedTest"}})
			d := m.Depths["ci"]
			d.Legs = tc.legs
			m.Depths["ci"] = d
			var running []string
			for _, leg := range tc.legs {
				got, err := Select(t.Context(), t.TempDir(), []manifest.Model{m}, Options{Models: []string{"notice"}, Depth: "ci", Leg: leg.Name, Jobs: 1}, nil, io.Discard)
				if err != nil || len(got) != 1 {
					t.Fatalf("leg %s: %+v (%v)", leg.Name, got, err)
				}
				faults := got[0].TestStageFaults("ci")
				if slices.Contains(got[0].Stages, "test") && slices.ContainsFunc(faults, func(f manifest.Fault) bool { return f.Name == "scripted" }) {
					running = append(running, leg.Name)
				}
			}
			if !slices.Equal(running, tc.want) {
				t.Fatalf("legs that run the fault: %v, want %v", running, tc.want)
			}
		})
	}
}
