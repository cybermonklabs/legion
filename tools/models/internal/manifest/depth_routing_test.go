package manifest

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
)

func depthRoutingFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.write(fixtureMain, "module fixture {\n  invariant mutex = true\n  val bothEntered = false\n  val marked = true\n}\n")
	f.write(fixtureDir+"/marks.qnt", "module marks {\n  val marked = true\n}\n")
	addProperty(f.model, fields{"name": "marked", "kind": "hold", "stage": "exhaustive"})
	ci := f.depth("ci")
	ci["exhaustive"].(fields)["properties"] = []string{"marked"}
	ci["exhaustive"].(fields)["main"] = "marks.qnt"
	ci["exhaustive"].(fields)["module"] = "marks"
	ci["legs"] = []fields{
		{"name": "quint", "stages": []string{"typecheck", "simulate"}},
		{"name": "marks", "stages": []string{"exhaustive"}},
	}
	return f
}

func TestCIExhaustivePropertiesValidateEffectiveModulesAndLegs(t *testing.T) {
	f := depthRoutingFixture(t)
	m := f.load()
	if got := m.Models()[0].Properties[0].Stage; got != "" {
		t.Fatalf("source baseline stage changed to %q", got)
	}
	var listed bytes.Buffer
	if err := m.List(&listed, true); err != nil {
		t.Fatal(err)
	}
	f.save()
	original, err := read(f.root)
	if err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	if err := original.List(&want, true); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(listed.Bytes(), want.Bytes()) {
		t.Fatal("validation or listing changed source declarations")
	}
}

func TestCIExhaustivePropertiesRejectInvalidSelections(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*fixture)
	}{
		{"empty", func(f *fixture) { f.depth("ci")["exhaustive"].(fields)["properties"] = []string{} }},
		{"not an array", func(f *fixture) { f.depth("ci")["exhaustive"].(fields)["properties"] = "marked" }},
		{"not a name", func(f *fixture) { f.depth("ci")["exhaustive"].(fields)["properties"] = []any{1} }},
		{"duplicate", func(f *fixture) { f.depth("ci")["exhaustive"].(fields)["properties"] = []string{"marked", "marked"} }},
		{"unknown", func(f *fixture) { f.depth("ci")["exhaustive"].(fields)["properties"] = []string{"missing"} }},
		{"inactive", func(f *fixture) { f.prop(2)["depths"] = []string{"deep"} }},
		{"simulate only", func(f *fixture) { f.prop(2)["stage"] = "simulate" }},
		{"Go property", func(f *fixture) {
			f.addGo(f.model, "replay")
			addComparison(f.model, "agrees", "replay")
			f.depth("ci")["exhaustive"].(fields)["properties"] = []string{"marked", "agrees"}
		}},
		{"omitted explicit exhaustive", func(f *fixture) { f.prop(0)["stage"] = "exhaustive" }},
		{"omitted exhaustive fault", func(f *fixture) { f.fault()["stage"] = "exhaustive" }},
		{"omitted witness fault", func(f *fixture) { f.fault()["violates"] = "bothEntered" }},
		{"omitted baseline inactive at deep", func(f *fixture) { f.prop(0)["depths"] = []string{"ci"} }},
		{"omitted baseline without deep exhaustive", func(f *fixture) {
			delete(f.depth("deep"), "exhaustive")
			f.prop(2)["depths"] = []string{"ci"}
		}},
		{"omitted baseline without simulation", func(f *fixture) { delete(f.depth("ci"), "simulate") }},
		{"deep selection", func(f *fixture) { f.depth("deep")["exhaustive"].(fields)["properties"] = []string{"marked"} }},
		{"omitted temporal", func(f *fixture) {
			f.write(fixtureMain, "module fixture {\n  invariant mutex = true\n  val bothEntered = false\n  val marked = true\n  temporal live = always(mutex)\n}\n")
			addProperty(f.model, fields{"name": "live", "kind": "hold", "temporal": true})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := depthRoutingFixture(t)
			f.load()
			tc.edit(f)
			f.save()
			_, err := Load(t.Context(), f.root)
			var refusal *Error
			if !errors.As(err, &refusal) {
				t.Fatalf("invalid selection accepted or failed operationally: %v", err)
			}
		})
	}
}

func TestCIExhaustivePropertiesPreserveCompleteness(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*fixture)
	}{
		{"selected module missing property", func(f *fixture) { f.write(fixtureDir+"/marks.qnt", "module marks {}\n") }},
		{"simulation module missing baseline", func(f *fixture) {
			f.write(fixtureDir+"/sim.qnt", "module sim { val bothEntered = false }\n")
			f.depth("ci")["simulate"].(fields)["main"] = "sim.qnt"
			f.depth("ci")["simulate"].(fields)["module"] = "sim"
		}},
		{"missing exhaustive leg", func(f *fixture) { f.depth("ci")["legs"].([]fields)[1]["stages"] = []string{"typecheck"} }},
		{"parts remain simulate only", func(f *fixture) {
			f.depth("ci")["legs"] = []fields{{"name": "scripted", "part": "scripted"}, {"name": "holds", "part": "hold"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := depthRoutingFixture(t)
			f.load()
			tc.edit(f)
			f.save()
			_, err := Load(t.Context(), f.root)
			var refusal *Error
			if !errors.As(err, &refusal) {
				t.Fatalf("incomplete routing accepted or failed operationally: %v", err)
			}
		})
	}
}

func TestCIExhaustivePropertiesFitUsesEffectiveRouting(t *testing.T) {
	f := depthRoutingFixture(t)
	m := fixtureModel(t, f)
	legacy := m
	legacy.Properties = append([]Property(nil), m.Properties...)
	for i := range legacy.Properties {
		if legacy.Properties[i].Name != "marked" {
			legacy.Properties[i].Stage = "simulate"
		}
	}
	for _, leg := range []string{"", "quint", "marks"} {
		if got, want := FitAt(m, "ci", leg, HostedRunner, 1), FitAt(legacy, "ci", leg, HostedRunner, 1); !reflect.DeepEqual(got, want) {
			t.Errorf("leg %q: effective fit %+v, want existing simulation route %+v", leg, got, want)
		}
	}
	if got, want := WorstCase(m, "ci", []string{"simulate", "exhaustive"}, 1), WorstCase(legacy, "ci", []string{"simulate", "exhaustive"}, 1); got != want {
		t.Errorf("effective worst case %s, want %s", got, want)
	}
}
