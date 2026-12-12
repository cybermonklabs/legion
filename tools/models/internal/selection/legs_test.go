package selection

import (
	"encoding/json"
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

// twoJob is legged with its ci depth in the shape ci-fold's runs as two jobs: holds routes the
// unstaged hold safe to simulate there, the model leg runs every check of the depth, and the faults
// leg runs every planted fault: unsafe of safe, which names exhaustive, and drift of agrees.
func twoJob() manifest.Model {
	m := legged()
	m.Faults = []manifest.Fault{{Name: "unsafe", Violates: "safe", Stage: "exhaustive"}, {Name: "drift", Violates: "agrees"}}
	ci := m.Depths["ci"]
	ci.Holds = "simulate"
	ci.Legs = []manifest.Leg{
		{Name: "model", Stages: []string{"typecheck", "test", "simulate", "exhaustive", "go-tests"}},
		{Name: "faults", Stages: []string{"go-tests"}, Faults: true},
	}
	m.Depths["ci"] = ci
	return m
}

// The faults leg is a matrix leg of its own, which needs Java for its TLC searches of the Quint
// faults though it runs no exhaustive stage; a depth without holds or a faults leg gives the legs
// it gave before, and so does the two-job model's deep depth.
func TestMatrixEmitsTheFaultsLegBesideTheModelLeg(t *testing.T) {
	other := legged()
	other.ID = "other"
	models := []manifest.Model{twoJob(), other}
	for _, tc := range []struct {
		o    Options
		want []Leg
	}{
		{Options{Depth: "ci"}, []Leg{
			{ID: "notice/model", Model: "notice", Leg: "model", Kind: "quint", Java: true, Postgres: true},
			{ID: "notice/faults", Model: "notice", Leg: "faults", Kind: "quint", Java: true, Postgres: true},
			{ID: "other/quint", Model: "other", Leg: "quint", Kind: "quint", Java: true},
			{ID: "other/go", Model: "other", Leg: "go", Kind: "quint", Postgres: true},
		}},
		{Options{Depth: "deep"}, []Leg{
			{ID: "notice", Model: "notice", Kind: "quint", Java: true, Postgres: true},
			{ID: "other", Model: "other", Kind: "quint", Java: true, Postgres: true},
		}},
	} {
		got, err := Matrix(t.Context(), t.TempDir(), models, tc.o, nil, io.Discard)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%+v: got %+v (%v), want %+v", tc.o, got, err, tc.want)
		}
	}
}

// The faults leg runs its stages, the properties the planted faults violate and every fault; the
// model leg runs every other check and no fault. At ci safe is decided by simulation alone, also
// in a run of the whole depth, which runs every fault; deep checks safe as before.
func TestRunOfAFaultsLegDepthSelectsTheChecksOfEachLeg(t *testing.T) {
	routed := manifest.Property{Name: "safe", Kind: "hold", Stage: "simulate"}
	live, agrees := manifest.Property{Name: "live", Kind: "hold", Temporal: true}, manifest.Property{Name: "agrees", Kind: "hold", GoTest: "replay"}
	all := twoJob().Faults
	for _, tc := range []struct {
		name      string
		o         Options
		stages    []string
		props     []manifest.Property
		faults    []manifest.Fault
		faultsLeg bool
	}{
		{"faults leg", Options{Depth: "ci", Leg: "faults"}, []string{"go-tests"}, []manifest.Property{routed, agrees}, all, true},
		{"model leg", Options{Depth: "ci", Leg: "model"}, []string{"typecheck", "test", "simulate", "exhaustive", "go-tests"}, []manifest.Property{routed, live, agrees}, nil, false},
		{"whole ci depth", Options{Depth: "ci"}, stagesOf("quint"), []manifest.Property{routed, live, agrees}, all, false},
		{"deep", Options{Depth: "deep"}, stagesOf("quint"), []manifest.Property{{Name: "safe", Kind: "hold"}, live, agrees}, all, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.o.Models, tc.o.Jobs = []string{"notice"}, 1
			got, err := Select(t.Context(), t.TempDir(), []manifest.Model{twoJob()}, tc.o, nil, io.Discard)
			if err != nil || len(got) != 1 {
				t.Fatalf("got %+v (%v)", got, err)
			}
			m := got[0]
			if !slices.Equal(m.Stages, tc.stages) || !reflect.DeepEqual(m.Properties, tc.props) || !reflect.DeepEqual(m.Faults, tc.faults) || m.FaultsLeg != tc.faultsLeg {
				t.Fatalf("stages %v properties %+v faults %+v faults leg %t; want %v, %+v, %+v, %t", m.Stages, m.Properties, m.Faults, m.FaultsLeg, tc.stages, tc.props, tc.faults, tc.faultsLeg)
			}
		})
	}
}

// threeJob is twoJob with its faults leg split by kind, as ci-fold's ci depth runs in three jobs:
// the leg of the Quint faults typechecks the model and searches unsafe with four TLC workers, and
// the leg of the Go faults runs drift after agrees' plain Go test.
func threeJob() manifest.Model {
	m := twoJob()
	ci := m.Depths["ci"]
	ci.Legs = []manifest.Leg{ci.Legs[0],
		{Name: "quint-faults", Stages: []string{"typecheck"}, Faults: true, FaultKind: "quint", Workers: "4"},
		{Name: "go-faults", Stages: []string{"go-tests"}, Faults: true, FaultKind: "go"}}
	m.Depths["ci"] = ci
	return m
}

// A faults leg of one kind runs only the planted faults of that kind and the properties they
// violate, and carries its TLC workers: the leg of Quint faults runs unsafe and safe with four
// workers, and the leg of Go faults drift and agrees with the depth's.
func TestRunOfAFaultsLegOfOneKindSelectsThoseFaults(t *testing.T) {
	routed, agrees := manifest.Property{Name: "safe", Kind: "hold", Stage: "simulate"}, manifest.Property{Name: "agrees", Kind: "hold", GoTest: "replay"}
	faults := threeJob().Faults
	for _, tc := range []struct {
		leg     string
		stages  []string
		props   []manifest.Property
		faults  []manifest.Fault
		workers json.Number
	}{
		{"quint-faults", []string{"typecheck"}, []manifest.Property{routed}, faults[:1], "4"},
		{"go-faults", []string{"go-tests"}, []manifest.Property{agrees}, faults[1:], ""},
	} {
		t.Run(tc.leg, func(t *testing.T) {
			got, err := Select(t.Context(), t.TempDir(), []manifest.Model{threeJob()}, Options{Models: []string{"notice"}, Depth: "ci", Leg: tc.leg, Jobs: 1}, nil, io.Discard)
			if err != nil || len(got) != 1 {
				t.Fatalf("got %+v (%v)", got, err)
			}
			m := got[0]
			if !slices.Equal(m.Stages, tc.stages) || !reflect.DeepEqual(m.Properties, tc.props) || !reflect.DeepEqual(m.Faults, tc.faults) || !m.FaultsLeg || m.FaultsWorkers != tc.workers {
				t.Fatalf("stages %v properties %+v faults %+v faults leg %t workers %q; want %v, %+v, %+v, true, %q",
					m.Stages, m.Properties, m.Faults, m.FaultsLeg, m.FaultsWorkers, tc.stages, tc.props, tc.faults, tc.workers)
			}
		})
	}
}

// Each faults leg of one kind is a matrix leg of its own: the leg of Quint faults needs Java for
// its TLC searches though it runs no exhaustive stage, and the leg of Go faults, which searches no
// fault with TLC, needs none but PostgreSQL for agrees' Go test.
func TestMatrixEmitsAFaultsLegOfEachKind(t *testing.T) {
	want := []Leg{
		{ID: "notice/model", Model: "notice", Leg: "model", Kind: "quint", Java: true, Postgres: true},
		{ID: "notice/quint-faults", Model: "notice", Leg: "quint-faults", Kind: "quint", Java: true},
		{ID: "notice/go-faults", Model: "notice", Leg: "go-faults", Kind: "quint", Postgres: true},
	}
	got, err := Matrix(t.Context(), t.TempDir(), []manifest.Model{threeJob()}, Options{Depth: "ci"}, nil, io.Discard)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %+v (%v), want %+v", got, err, want)
	}
}
