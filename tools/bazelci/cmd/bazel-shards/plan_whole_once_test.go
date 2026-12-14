package main

import (
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

func TestPlanWholeOnceSelectedRunsEveryLabelOnceReachSelectsIt(t *testing.T) {
	_, fixture := planFixture(t, "pull_request")
	proof := fixture.Configurations[0]
	proof.Name = "proof"
	proof.WholeOnceSelected = true
	proof.PatternSets = []configurations.PatternSet{{From: "shared/proof", Patterns: []string{"//proof/..."}}}
	plain := fixture.Configurations[0]
	plain.Name = "plain"
	plain.PatternSets = []configurations.PatternSet{{From: "shared/plain", Patterns: []string{"//plain/..."}}}
	catalog := &configurations.File{Configurations: []configurations.Configuration{proof, plain}}
	query := func(expression string) ([]target, error) {
		switch expression {
		case proof.Expression():
			return []target{{Label: "//proof:b_test"}, {Label: "//proof:a_test"}}, nil
		case plain.Expression():
			return []target{{Label: "//plain:c_test"}, {Label: "//plain:a_test"}, {Label: "//plain:b_test"}}, nil
		default:
			t.Fatalf("unexpected catalog expression %s", expression)
			return nil, nil
		}
	}
	// The fixture's three legs split proof's two labels as a, b and none, and plain's three one a leg.
	for _, tc := range []struct {
		name       string
		reached    []string
		population map[string][]string
		units      string
	}{
		{
			name:       "a partly reached proof runs every label on the legs that hold them",
			reached:    []string{"//proof:b_test"},
			population: map[string][]string{"proof-1": {"//proof:a_test"}, "proof-2": {"//proof:b_test"}},
			units:      `{"shared":{"proof":[1,2]}}`,
		},
		{
			name:       "an unflagged configuration still runs its reached labels alone and selects no proof of its caller",
			reached:    []string{"//plain:b_test"},
			population: map[string][]string{"plain-2": {"//plain:b_test"}},
			units:      `{"shared":{"plain":[2]}}`,
		},
		{
			name:       "both reached: the proof whole beside the unflagged configuration's reached label",
			reached:    []string{"//proof:a_test", "//plain:c_test"},
			population: map[string][]string{"proof-1": {"//proof:a_test"}, "proof-2": {"//proof:b_test"}, "plain-3": {"//plain:c_test"}},
			units:      `{"shared":{"plain":[3],"proof":[1,2]}}`,
		},
		{
			name:       "a reach of neither selects neither",
			reached:    []string{"//other:a_test"},
			population: map[string][]string{},
			units:      `{}`,
		},
		{
			name: "no reach runs both whole, as for every configuration",
			population: map[string][]string{"proof-1": {"//proof:a_test"}, "proof-2": {"//proof:b_test"},
				"plain-1": {"//plain:a_test"}, "plain-2": {"//plain:b_test"}, "plain-3": {"//plain:c_test"}},
			units: `{"shared":{"plain":[1,2,3],"proof":[1,2]}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reached map[string]bool
			if tc.reached != nil {
				reached = map[string]bool{}
				for _, label := range tc.reached {
					reached[label] = true
				}
			}
			p, err := plan(catalog, planOptions{head: testHead, base: testBase, event: "pull_request", mode: "head", reached: reached}, dependencies{query: query})
			if err != nil {
				t.Fatal(err)
			}
			if got := selectedPopulation(p); !reflect.DeepEqual(got, tc.population) {
				t.Fatalf("selected population = %v, want %v", got, tc.population)
			}
			if got := p.Outputs["bazel_units"]; got != tc.units {
				t.Fatalf("bazel_units = %s, want %s", got, tc.units)
			}
			if got, want := p.Outputs["shared"], strconv.FormatBool(len(tc.population) > 0); got != want {
				t.Fatalf("caller output = %q, want %q", got, want)
			}
			// The saved plan holds the same selection: no selected entry without labels, and the
			// requested inventory agrees with every entry.
			path := filepath.Join(t.TempDir(), "configured-plan.json")
			if err := writePlan(path, p); err != nil {
				t.Fatal(err)
			}
			if _, err := readPlan(path); err != nil {
				t.Fatalf("saved plan refused: %v", err)
			}
		})
	}
}

func TestPlanWholeOnceSelectedRunsEveryFlaggedConfigurationOfAJobReachSelects(t *testing.T) {
	_, fixture := planFixture(t, "pull_request")
	// As in daemon-go (check states): a plain and a race configuration share one single-leg job.
	states := fixture.Configurations[0]
	states.Name = "states"
	states.WholeOnceSelected = true
	states.Executor.Job = "states"
	states.Executor.Matrix = []map[string]any{{}}
	states.PatternSets = []configurations.PatternSet{{From: "shared/states", Patterns: []string{"//record:check_test"}}}
	race := states
	race.Name = "states-race"
	race.Flags = []string{"--config=race"}
	race.PatternSets = []configurations.PatternSet{{From: "shared/states-race", Patterns: []string{"//intake:check_test", "//daemon:check_test"}}}
	// An unflagged configuration of the same job, a flagged one of another job of the same caller,
	// and a flagged one of the same job that a pull request's profile does not admit.
	rest := states
	rest.Name = "rest"
	rest.WholeOnceSelected = false
	rest.PatternSets = []configurations.PatternSet{{From: "shared/rest", Patterns: []string{"//rest/..."}}}
	proof := states
	proof.Name = "proof"
	proof.Executor.Job = "proof"
	proof.PatternSets = []configurations.PatternSet{{From: "shared/proof", Patterns: []string{"//proof:check_test"}}}
	full := states
	full.Name = "states-full"
	full.Profile = "full"
	full.PatternSets = []configurations.PatternSet{{From: "shared/states-full", Patterns: []string{"//full:check_test"}}}
	catalog := &configurations.File{Configurations: []configurations.Configuration{states, race, rest, proof, full}}
	query := func(expression string) ([]target, error) {
		switch expression {
		case states.Expression():
			return []target{{Label: "//record:check_test"}}, nil
		case race.Expression():
			return []target{{Label: "//intake:check_test"}, {Label: "//daemon:check_test"}}, nil
		case rest.Expression():
			return []target{{Label: "//rest:b_test"}, {Label: "//rest:a_test"}}, nil
		case proof.Expression():
			return []target{{Label: "//proof:check_test"}}, nil
		case full.Expression():
			return []target{{Label: "//full:check_test"}}, nil
		default:
			t.Fatalf("unexpected catalog expression %s", expression)
			return nil, nil
		}
	}
	both := map[string][]string{"states-1": {"//record:check_test"}, "states-race-1": {"//daemon:check_test", "//intake:check_test"}}
	for _, tc := range []struct {
		name       string
		reached    []string
		population map[string][]string
		units      string
	}{
		{
			name:       "reach of the plain configuration alone runs the race configuration whole too, and no flagged configuration of another job",
			reached:    []string{"//record:check_test"},
			population: both,
			units:      `{"shared":{"states":[1],"states-race":[1]}}`,
		},
		{
			name:       "reach of one race label runs the race configuration and the plain one whole",
			reached:    []string{"//intake:check_test"},
			population: both,
			units:      `{"shared":{"states":[1],"states-race":[1]}}`,
		},
		{
			name:       "the steps target of one flagged unit runs every flagged configuration of its job whole",
			reached:    []string{"//.github/ci/jobs:states_steps"},
			population: both,
			units:      `{"shared":{"states":[1],"states-race":[1]}}`,
		},
		{
			name:       "reach of a flagged configuration of another job selects it alone",
			reached:    []string{"//proof:check_test"},
			population: map[string][]string{"proof-1": {"//proof:check_test"}},
			units:      `{"shared":{"proof":[1]}}`,
		},
		{
			name:    "an unflagged configuration of the job runs only its reached labels beside the whole flagged ones",
			reached: []string{"//record:check_test", "//rest:a_test"},
			population: map[string][]string{"states-1": {"//record:check_test"}, "states-race-1": {"//daemon:check_test", "//intake:check_test"},
				"rest-1": {"//rest:a_test"}},
			units: `{"shared":{"rest":[1],"states":[1],"states-race":[1]}}`,
		},
		{
			name:       "reach of an unflagged configuration of the job selects no flagged one",
			reached:    []string{"//rest:b_test"},
			population: map[string][]string{"rest-1": {"//rest:b_test"}},
			units:      `{"shared":{"rest":[1]}}`,
		},
		{
			name:       "reach of a flagged configuration the profile does not admit selects none of its job",
			reached:    []string{"//full:check_test"},
			population: map[string][]string{},
			units:      `{}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reached := map[string]bool{}
			for _, label := range tc.reached {
				reached[label] = true
			}
			p, err := plan(catalog, planOptions{head: testHead, base: testBase, event: "pull_request", mode: "head", reached: reached}, dependencies{query: query})
			if err != nil {
				t.Fatal(err)
			}
			if got := selectedPopulation(p); !reflect.DeepEqual(got, tc.population) {
				t.Fatalf("selected population = %v, want %v", got, tc.population)
			}
			if got := p.Outputs["bazel_units"]; got != tc.units {
				t.Fatalf("bazel_units = %s, want %s", got, tc.units)
			}
			if got, want := p.Outputs["shared"], strconv.FormatBool(len(tc.population) > 0); got != want {
				t.Fatalf("caller output = %q, want %q", got, want)
			}
		})
	}
}

func TestPlanWholeOnceSelectedRefusesAnEmptyExpansion(t *testing.T) {
	_, catalog := planFixture(t, "pull_request")
	catalog.Configurations[0].WholeOnceSelected = true
	_, err := plan(catalog, planOptions{head: testHead, base: testBase, event: "pull_request", mode: "head", reached: map[string]bool{"//p:a_test": true}}, dependencies{query: func(string) ([]target, error) {
		// A manual target its patterns do not name is no label of the configuration.
		return []target{{Label: "//p:a_test", Manual: true}}, nil
	}})
	if err == nil || !strings.Contains(err.Error(), "catalog query produced no targets") {
		t.Fatalf("plan error = %v, want the empty expansion refused", err)
	}
}
