package selection

import (
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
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

// A family shard runs from its own module's init and step, so a hold whose Quint call names its
// own entry, initializer, step or backend is checked by that call alone, never in a family.
func TestAHoldWithAQuintCallOfItsOwnIsNoFamilyHold(t *testing.T) {
	for _, call := range []manifest.Invocation{{Init: "anyInit"}, {Main: "own.qnt", Module: "own"}, {Backend: "apalache", Steps: "0"}} {
		m := Model{Model: manifest.Model{Kind: "quint", Properties: []manifest.Property{{Name: "mutex", Kind: "hold", Stage: "exhaustive", Quint: call}},
			Depths: map[string]manifest.Depth{"deep": {Exhaustive: &manifest.Search{}}}, Inputs: []manifest.Input{{Family: "large", Depth: "deep"}}}, Stages: []string{"simulate", "exhaustive"}}
		if FamilyHold(m.Properties[0]) || m.RunsFamilies("deep") || !m.NeedsJava("deep") {
			t.Fatalf("%+v: family hold %t, runs families %t, needs Java %t; want only its own exhaustive check", call,
				FamilyHold(m.Properties[0]), m.RunsFamilies("deep"), m.NeedsJava("deep"))
		}
	}
}
