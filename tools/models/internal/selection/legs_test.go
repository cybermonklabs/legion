package selection

import (
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// legged is a Quint model whose ci depth runs in two legs: the Quint stages, and the Go tests,
// which need PostgreSQL.
func legged() manifest.Model {
	return manifest.Model{ID: "notice", Kind: "quint", Dir: "models/notice",
		Properties: []manifest.Property{{Name: "safe", Kind: "hold"}, {Name: "live", Kind: "hold", Temporal: true}, {Name: "agrees", Kind: "hold", GoTest: "replay"}},
		GoTests:    []manifest.GoTest{{Name: "replay", Module: "packages/notice", Package: "./checks", Postgres: true}},
		Faults:     []manifest.Fault{{Name: "unsafe", Violates: "safe"}, {Name: "drift", Violates: "agrees"}},
		Depths: map[string]manifest.Depth{
			"ci": {Simulate: &manifest.Search{}, Exhaustive: &manifest.Search{}, Legs: []manifest.Leg{
				{Name: "quint", Stages: []string{"typecheck", "test", "simulate", "exhaustive"}},
				{Name: "go", Stages: []string{"go-tests"}},
			}},
			"deep": {Simulate: &manifest.Search{}, Exhaustive: &manifest.Search{}},
		},
	}
}

// Each leg of the depth is a matrix leg of its own, with an ID that names it and the tools and
// services its own stages need; a depth without legs is one leg, as before.
func TestMatrixEmitsOneLegPerLegOfTheDepth(t *testing.T) {
	models := []manifest.Model{legged()}
	for _, tc := range []struct {
		o    Options
		want []Leg
	}{
		{Options{Depth: "ci"}, []Leg{
			{ID: "notice/quint", Model: "notice", Leg: "quint", Kind: "quint", Java: true},
			{ID: "notice/go", Model: "notice", Leg: "go", Kind: "quint", Postgres: true},
		}},
		{Options{Depth: "ci", Stages: []string{"go-tests"}}, []Leg{{ID: "notice/go", Model: "notice", Leg: "go", Kind: "quint", Postgres: true}}},
		{Options{Depth: "deep"}, []Leg{{ID: "notice", Model: "notice", Kind: "quint", Java: true, Postgres: true}}},
	} {
		got, err := Matrix(t.Context(), t.TempDir(), models, tc.o, nil, io.Discard)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%+v: got %+v (%v), want %+v", tc.o, got, err, tc.want)
		}
	}
}

// A leg's run takes the leg's stages and reports only the checks they decide: the Go leg leaves
// out the temporal property, which only exhaustive decides, so it reports no NOTRUN for it.
func TestRunLegSelectsItsStagesAndTheChecksTheyDecide(t *testing.T) {
	models := []manifest.Model{legged()}
	for leg, want := range map[string]Model{
		"quint": {Stages: []string{"typecheck", "test", "simulate", "exhaustive"}, Model: manifest.Model{Properties: []manifest.Property{{Name: "safe", Kind: "hold"}, {Name: "live", Kind: "hold", Temporal: true}}}},
		"go":    {Stages: []string{"go-tests"}, Model: manifest.Model{Properties: []manifest.Property{{Name: "agrees", Kind: "hold", GoTest: "replay"}}}},
	} {
		got, err := Select(t.Context(), t.TempDir(), models, Options{Models: []string{"notice"}, Depth: "ci", Leg: leg, Jobs: 1}, nil, io.Discard)
		if err != nil || len(got) != 1 || !slices.Equal(got[0].Stages, want.Stages) || !reflect.DeepEqual(got[0].Properties, want.Properties) {
			t.Errorf("leg %s: got %+v (%v), want stages %v and properties %v", leg, got, err, want.Stages, want.Properties)
		}
	}
}

func TestRunLegRefusals(t *testing.T) {
	other := legged()
	other.ID = "other"
	models := []manifest.Model{legged(), other}
	for _, tc := range []struct {
		name, want string
		o          Options
	}{
		{"two models", "run: --leg needs one model, named by its ID", Options{Models: []string{"notice", "other"}, Leg: "go"}},
		{"all", "run: --leg needs one model, named by its ID", Options{All: true, Leg: "go"}},
		{"stage", "run: --leg runs the stages the leg names; leave out --stage", Options{Models: []string{"notice"}, Leg: "go", Stages: []string{"go-tests"}}},
		{"unknown leg", "run: notice has no leg lean at ci; its legs there: quint, go", Options{Models: []string{"notice"}, Leg: "lean"}},
		{"depth without legs", "run: notice has no leg go at deep; its legs there: none", Options{Models: []string{"notice"}, Leg: "go", Depth: "deep"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.o.Jobs = 1
			if tc.o.Depth == "" {
				tc.o.Depth = "ci"
			}
			_, err := Select(t.Context(), t.TempDir(), models, tc.o, nil, io.Discard)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
	seed, samples := "1", 1
	_, err := Select(t.Context(), t.TempDir(), models, Options{Models: []string{"notice"}, Leg: "go", Depth: "sim", Seed: &seed, Samples: &samples, Jobs: 1}, nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "--leg needs --depth ci or deep") {
		t.Fatalf("sim: %v", err)
	}
}

func TestCIPartsSelectEachFaultOnlyInItsOwningPart(t *testing.T) {
	m := manifest.Model{
		ID: "session", Kind: "quint",
		Properties: []manifest.Property{{Name: "holds", Kind: "hold", Stage: "inductive"}},
		Faults: []manifest.Fault{
			{Name: "missing-fence", Violates: "holds"},
			{Name: "early-ack", Violates: "holds"},
			{Name: "missing-result", Violates: "holds", Tests: []string{"expectResult"}},
		},
		Depths: map[string]manifest.Depth{"ci": {Legs: []manifest.Leg{
			{Name: "proof", Part: manifest.PartInductive, Stages: []string{"inductive"}, Members: []string{"holds"}},
			{Name: "scripted", Part: manifest.PartScripted, Stages: []string{"typecheck", "test"}},
			{Name: "fence", Part: manifest.PartFaults, Stages: []string{"simulate"}, Members: []string{"missing-fence"}},
			{Name: "ack", Part: manifest.PartFaults, Stages: []string{"simulate"}, Members: []string{"early-ack"}},
		}}},
	}
	for _, tc := range []struct {
		leg  string
		want []string
	}{
		{"proof", nil},
		{"scripted", []string{"missing-result"}},
		{"fence", []string{"missing-fence"}},
		{"ack", []string{"early-ack"}},
		{"", []string{"missing-fence", "early-ack", "missing-result"}},
	} {
		got, err := Select(t.Context(), t.TempDir(), []manifest.Model{m}, Options{Models: []string{m.ID}, Depth: "ci", Leg: tc.leg, Jobs: 1}, nil, io.Discard)
		if err != nil || len(got) != 1 {
			t.Fatalf("leg %q: got %v (%v), want one model", tc.leg, got, err)
		}
		var names []string
		for _, f := range got[0].Faults {
			names = append(names, f.Name)
		}
		if !slices.Equal(names, tc.want) {
			t.Errorf("leg %q: selected faults %v, want %v", tc.leg, names, tc.want)
		}
	}
}
