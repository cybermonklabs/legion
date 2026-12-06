package manifest

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"
)

// Accepting a stage must also guarantee that its check can run at every depth which selects its
// property.
func TestPropertyAndFaultStages(t *testing.T) {
	for _, field := range []string{"property", "fault"} {
		t.Run(field, func(t *testing.T) {
			f := newFixture(t)
			item, path := f.prop(0), "properties[0].stage"
			if field == "fault" {
				item, path = f.fault(), "faults[0].stage"
			}
			item["stage"] = "exhaustive"
			f.valid(1)
			for _, invalid := range []any{"deep", "", nil, 1} {
				item["stage"] = invalid
				f.refused(path, "expected simulate or exhaustive")
			}
		})
	}
}

func TestPropertyDepthsAreDistinctKnownDepths(t *testing.T) {
	for _, invalid := range []any{[]any{}, []string{"ci", "ci"}, []string{"sim"}, "ci"} {
		f := newFixture(t)
		f.prop(0)["depths"] = invalid
		f.refused("properties[0].depths", "expected a non-empty list of distinct depths, ci and deep")
	}
	f := newFixture(t)
	f.prop(0)["depths"] = []string{"ci"}
	f.prop(0)["stage"] = "exhaustive"
	delete(f.depth("deep"), "exhaustive")
	f.valid(1)
	delete(f.prop(0), "depths")
	f.refused("properties[0].stage", "depths.deep has no exhaustive bounds")
}

func TestStagedChecksRequireTheirStageAtEachSelectedDepth(t *testing.T) {
	for _, field := range []string{"property", "fault"} {
		f := newFixture(t)
		item, path := f.prop(1), "properties[1].stage"
		if field == "fault" {
			item, path = f.fault(), "faults[0].stage"
		}
		item["stage"] = "exhaustive"
		delete(f.depth("deep"), "exhaustive")
		f.refused(path, "depths.deep has no exhaustive bounds")
	}
	f := newFixture(t)
	f.fault()["stage"] = "simulate"
	delete(f.depth("deep"), "simulate")
	f.refused("faults[0].stage", "depths.deep has no simulate bounds")
}

func TestStageCannotContradictTheTarget(t *testing.T) {
	f := newFixture(t)
	f.prop(0)["stage"], f.fault()["stage"] = "simulate", "exhaustive"
	f.refused("faults[0].stage", "mutex is checked only in the simulate stage")
	delete(f.prop(0), "stage")
	f.declareTemporal()
	f.fault()["violates"], f.fault()["stage"] = "live", "simulate"
	f.refused("faults[0].stage", "live is checked only in the exhaustive stage")
	f.prop(2)["stage"] = "simulate"
	f.refused("properties[2].stage", "exhaustive for a temporal one")
}

func TestGoPropertiesAndFaultsCannotNameSearchStages(t *testing.T) {
	for _, target := range []string{"property", "fault"} {
		f := newFixture(t)
		f.addGo(f.model, "replay")
		f.prop(0)["go_test"] = "replay"
		if target == "property" {
			f.prop(0)["stage"] = "simulate"
			f.refused("properties[0].stage", "expected simulate or exhaustive")
		} else {
			f.fault()["stage"] = "simulate"
			f.refused("faults[0].stage", "a Go property runs in go-tests")
		}
	}
}

func TestDepthFilterRemovesChecksAndFaultsFromDeepRows(t *testing.T) {
	f := newFixture(t)
	f.prop(0)["depths"] = []string{"ci"}
	f.depth("deep")["exhaustive"].(fields)["timeout"] = "200m"
	// A 1s transpile keeps the total about the checks: one for the entry, one for the fault's tree.
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"transpile": "1s"}
	delete(f.depth("deep"), "simulate")
	// Only the witness remains at deep: one row of one 200-minute run.
	want := map[string]time.Duration{"bothEntered": 200*time.Minute + time.Second}
	if got := rowBounds(f); !maps.Equal(got, want) {
		t.Fatalf("row bounds %v, want %v", got, want)
	}
	delete(f.prop(0), "depths")
	want["holds:fixture.qnt:fixture"] = 400*time.Minute + 2*time.Second
	if got := rowBounds(f); !maps.Equal(got, want) {
		t.Fatalf("row bounds %v, want %v", got, want)
	}
}

func TestModelsRetainStageAndDepthFields(t *testing.T) {
	f := newFixture(t)
	f.prop(0)["stage"], f.prop(0)["depths"], f.fault()["stage"] = "simulate", []string{"ci"}, "simulate"
	m := f.load().Models()[0]
	// The runner must receive the settings, not only accept them during validation.
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Properties []struct {
			Stage  string
			Depths []string
		}
		Faults []struct{ Stage string }
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Properties[0].Stage != "simulate" || !slices.Equal(got.Properties[0].Depths, []string{"ci"}) || got.Faults[0].Stage != "simulate" {
		t.Fatalf("lost routing settings: %s", data)
	}
}

func TestModelsRetainPerRunTimeouts(t *testing.T) {
	f := newFixture(t)
	f.prop(1)["timeout"], f.fault()["timeout"] = "10m", "7m"
	m := f.load().Models()[0]
	// The runner bounds each run by these, so the budget and the run agree only if they arrive.
	if m.Properties[1].Timeout != "10m" || m.Faults[0].Timeout != "7m" {
		t.Fatalf("lost per-run timeouts: %+v %+v", m.Properties[1], m.Faults[0])
	}
}
