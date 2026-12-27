package selection

import (
	"io"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

func depthRoutingModel(t *testing.T) manifest.Model {
	t.Helper()
	m, err := manifest.ModelOf([]byte(`{
		"id":"routing","kind":"quint","dir":"model",
		"quint":{"main":"model.qnt","module":"baseline","tests":[]},
		"properties":[
			{"name":"safe","kind":"hold"},
			{"name":"reached","kind":"witness"},
			{"name":"marked","kind":"hold","stage":"exhaustive"},
			{"name":"live","kind":"hold","temporal":true,"stage":"exhaustive"},
			{"name":"agrees","kind":"hold","go_test":"replay"}
		],
		"faults":[{"name":"unsafe","violates":"safe"},{"name":"unmarked","violates":"marked"},{"name":"stuck","violates":"live"},{"name":"drift","violates":"agrees"}],
		"go_tests":[{"name":"replay","module":"mod","package":".","run":"^TestReplay$"}],
		"depths":{
			"ci":{"simulate":{"module":"baseline"},"exhaustive":{"module":"marks","temporal_module":"marksTemporal","properties":["marked","live"]},"legs":[
				{"name":"quint","stages":["typecheck","simulate"]},
				{"name":"marks","stages":["exhaustive"]},
				{"name":"go-tests","stages":["go-tests"]}
			]},
			"deep":{"simulate":{"module":"baseline"},"exhaustive":{"module":"baseline","temporal_module":"baselineTemporal"},"legs":[
				{"name":"quint","stages":["typecheck","simulate","exhaustive"],"properties":["safe","reached"]},
				{"name":"marks","stages":["exhaustive"],"properties":["marked","live"]},
				{"name":"go-tests","stages":["go-tests"],"properties":["agrees"]}
			]}
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestCIExhaustivePropertiesSelectEffectiveRoutes(t *testing.T) {
	m := depthRoutingModel(t)
	for _, tc := range []struct {
		leg  string
		want []manifest.Property
		java bool
	}{
		{"", []manifest.Property{{Name: "safe", Kind: "hold", Stage: "simulate"}, {Name: "reached", Kind: "witness", Stage: "simulate"}, {Name: "marked", Kind: "hold", Stage: "exhaustive"}, {Name: "live", Kind: "hold", Temporal: true, Stage: "exhaustive"}, {Name: "agrees", Kind: "hold", GoTest: "replay"}}, true},
		{"quint", []manifest.Property{{Name: "safe", Kind: "hold", Stage: "simulate"}, {Name: "reached", Kind: "witness", Stage: "simulate"}}, false},
		{"marks", []manifest.Property{{Name: "marked", Kind: "hold", Stage: "exhaustive"}, {Name: "live", Kind: "hold", Temporal: true, Stage: "exhaustive"}}, true},
		{"go-tests", []manifest.Property{{Name: "agrees", Kind: "hold", GoTest: "replay"}}, false},
	} {
		t.Run(tc.leg, func(t *testing.T) {
			got, err := Select(t.Context(), t.TempDir(), []manifest.Model{m}, Options{Models: []string{m.ID}, Depth: "ci", Leg: tc.leg, Jobs: 1}, nil, io.Discard)
			if err != nil || len(got) != 1 {
				t.Fatalf("selection: %+v (%v)", got, err)
			}
			equal := slices.EqualFunc(got[0].Properties, tc.want, func(a, b manifest.Property) bool {
				return a.Name == b.Name && a.Kind == b.Kind && a.GoTest == b.GoTest && a.Stage == b.Stage && a.Temporal == b.Temporal
			})
			if !equal || got[0].NeedsJava("ci") != tc.java {
				t.Fatalf("leg %q: properties %+v, Java %t, want %+v, Java %t", tc.leg, got[0].Properties, got[0].NeedsJava("ci"), tc.want, tc.java)
			}
		})
	}
	if m.Properties[0].Stage != "" || !m.Properties[0].ChecksStage("exhaustive") {
		t.Fatal("CI selection mutated the catalog's baseline routing")
	}
	matrix, err := Matrix(t.Context(), t.TempDir(), []manifest.Model{m}, Options{Depth: "ci"}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []Leg{{ID: "routing/quint", Model: "routing", Leg: "quint", Kind: "quint"}, {ID: "routing/marks", Model: "routing", Leg: "marks", Kind: "quint", Java: true}, {ID: "routing/go-tests", Model: "routing", Leg: "go-tests", Kind: "quint"}} {
		if !slices.Contains(matrix, want) {
			t.Errorf("matrix lacks %+v: %+v", want, matrix)
		}
	}
}

func TestCIExhaustivePropertiesPreserveDeepSelection(t *testing.T) {
	m := depthRoutingModel(t)
	original := depthRoutingModel(t)
	ci := original.Depths["ci"]
	ci.Exhaustive = nil
	original.Depths["ci"] = ci
	for _, leg := range []string{"", "quint", "marks", "go-tests"} {
		opts := Options{Models: []string{m.ID}, Depth: "deep", Leg: leg, Jobs: 1}
		want, err := Select(t.Context(), "", []manifest.Model{original}, opts, nil, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Select(t.Context(), "", []manifest.Model{m}, opts, nil, io.Discard)
		if err != nil || len(got) != 1 || len(want) != 1 {
			t.Fatalf("deep leg %q: %+v (%v), want %+v", leg, got, err, want)
		}
		if !reflect.DeepEqual(got[0].Properties, want[0].Properties) || !reflect.DeepEqual(got[0].Faults, want[0].Faults) ||
			!reflect.DeepEqual(got[0].Stages, want[0].Stages) || !reflect.DeepEqual(got[0].Leg, want[0].Leg) ||
			!reflect.DeepEqual(got[0].Depths["deep"], want[0].Depths["deep"]) {
			t.Errorf("deep leg %q changed: %+v, want %+v", leg, got, want)
		}
	}
	if m.Depths["deep"].Exhaustive.TemporalModule != "baselineTemporal" {
		t.Fatal("CI selection changed the DEEP temporal module")
	}
}

func TestCIExhaustivePropertiesAbsentKeepsUnstagedRouting(t *testing.T) {
	m := legged()
	got, err := Select(t.Context(), "", []manifest.Model{m}, Options{Models: []string{m.ID}, Depth: "ci", Jobs: 1}, nil, io.Discard)
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0].Properties, m.Properties) {
		t.Fatalf("absent selection changed routing: %+v (%v)", got, err)
	}
}
