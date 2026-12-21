package selection

import (
	"io"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// A fault with tests runs where a leg runs the test stage and selects the fault's property. In the
// legs validate accepts, test is in the leg that decides the property, so exactly one leg runs the
// fault. The control is the layout validate refuses, test apart from simulate and exhaustive: the
// leg with test does not select the property, so no leg runs the fault.
func TestTestFaultRunsInTheLegThatDecidesItsProperty(t *testing.T) {
	for _, tc := range []struct {
		name string
		legs []manifest.Leg
		want []string // the legs that run the fault
	}{
		{"test in the deciding leg", []manifest.Leg{
			{Name: "quint", Stages: []string{"typecheck", "test", "simulate", "exhaustive"}},
			{Name: "go", Stages: []string{"go-tests"}},
		}, []string{"quint"}},
		{"control: test apart from the deciding leg", []manifest.Leg{
			{Name: "quint", Stages: []string{"typecheck", "simulate", "exhaustive"}},
			{Name: "go", Stages: []string{"typecheck", "test", "go-tests"}},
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
