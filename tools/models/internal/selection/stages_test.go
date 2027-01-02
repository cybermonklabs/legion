package selection

import (
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
)

func TestSimulateOnlyHoldsNeedNeitherTLCNorFamilyJava(t *testing.T) {
	m := Model{Model: manifest.Model{Kind: "quint", Properties: []manifest.Property{{Name: "mutex", Kind: "hold", Stage: "simulate"}}, Depths: map[string]manifest.Depth{"deep": {Exhaustive: &manifest.Search{}}}, Inputs: []manifest.Input{{Family: "large", Depth: "deep"}}}, Stages: []string{"simulate", "exhaustive"}}
	if FamilyHold(m.Properties[0]) || m.RunsFamilies("deep") || m.NeedsJava("deep") {
		t.Fatalf("simulate-only property selected TLC: %+v", m)
	}
	m.Properties[0].Stage = "exhaustive"
	if !FamilyHold(m.Properties[0]) || !m.RunsFamilies("deep") || !m.NeedsJava("deep") {
		t.Fatal("exhaustive hold lost its family and Java requirements")
	}
	m.Properties[0].Depths = []string{"ci"}
	if m.RunsFamilies("deep") || m.NeedsJava("deep") {
		t.Fatal("ci-only hold selected deep TLC")
	}
}
