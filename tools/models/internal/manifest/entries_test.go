package manifest

import (
	"maps"
	"testing"
	"time"
)

func TestTraceModuleDefinesSearchesAndModuleDefinesHolds(t *testing.T) {
	f := newFixture(t)
	f.write(fixtureMain, fixtureSource+"\nmodule sampled { invariant mutex = true }\n")
	sim := f.depth("ci")["simulate"].(fields)
	sim["module"], sim["trace_module"] = "sampled", "fixture"
	f.valid(1)
	sim["trace_module"] = "sampled"
	f.refused("depths.ci.simulate.trace_module", "missing definitions: bothEntered")
	delete(sim, "trace_module")
	f.refused("depths.ci.simulate.module", "missing definitions: bothEntered")
}

func temporalEntries(f *fixture) fields {
	f.t.Helper()
	f.declareTemporal()
	f.write(fixtureDir+"/bounds.qnt", "module safety { invariant mutex = true val bothEntered = false }\nmodule live { temporal live = always(true) }\n")
	ex := f.depth("ci")["exhaustive"].(fields)
	ex["main"], ex["module"], ex["temporal_module"] = "bounds.qnt", "safety", "live"
	return ex
}

func TestTemporalModuleDefinesTemporalPropertiesSeparately(t *testing.T) {
	f := newFixture(t)
	temporalEntries(f)
	f.valid(1)
}

func TestTemporalModuleMustExistInSelectedMain(t *testing.T) {
	for _, value := range []any{"absent", "bad-module", nil} {
		f := newFixture(t)
		ex := temporalEntries(f)
		ex["temporal_module"] = value
		reason := "module name"
		if value == "absent" {
			reason = "not declared"
		}
		f.refused("depths.ci.exhaustive.temporal_module", reason)
	}
	f := newFixture(t)
	ex := temporalEntries(f)
	ex["main"] = "fixture.qnt"
	f.refused("depths.ci.exhaustive.module", "safety is not declared")
	ex["module"] = "fixture"
	ex["temporal_module"] = "absent"
	f.refused("depths.ci.exhaustive.temporal_module", "absent is not declared in fixture.qnt")
}

func TestTemporalModuleRequiresEachCheckedTemporalProperty(t *testing.T) {
	f := newFixture(t)
	temporalEntries(f)
	f.write(fixtureDir+"/bounds.qnt", "module safety { invariant mutex = true val bothEntered = false }\nmodule live { temporal different = always(true) }\n")
	f.refused("depths.ci.exhaustive.temporal_module", "missing definitions: live")
	f.prop(2)["depths"] = []string{"deep"}
	f.valid(1)
}

// The temporal module's check and its fault, the combined hold of the safety module and the
// witness each count in their own rows, each with the transpiles it reads.
func TestTemporalModuleRunsAndFaultsAreInTheirRowsBounds(t *testing.T) {
	f := newFixture(t)
	ex := temporalEntries(f)
	for k, v := range ex {
		f.depth("deep")["exhaustive"].(fields)[k] = v
	}
	f.fault()["violates"] = "live"
	f.depth("deep")["exhaustive"].(fields)["timeout"] = "117m"
	// A 1s transpile keeps the totals about the checks: one for the safety entry, one for the live
	// entry and one for the fault's patched tree.
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"transpile": "1s"}
	want := map[string]time.Duration{"holds:bounds.qnt:safety": 117*time.Minute + time.Second, "bothEntered": 117*time.Minute + time.Second,
		"live": 234*time.Minute + 2*time.Second}
	if got := rowBounds(f); !maps.Equal(got, want) {
		t.Fatalf("row bounds %v, want %v", got, want)
	}
}

// A row's Job runs exhaustive alone, so no simulated trace decides any of its checks: the witness
// counts in its row whether or not its trace module matches TLC's entry.
func TestRowsCountTheirTLCRunsWhateverSimulationCouldDecide(t *testing.T) {
	f := newFixture(t)
	f.write(fixtureMain, fixtureSource+"\nmodule wide { invariant mutex = true val bothEntered = false }\n")
	sim := f.depth("deep")["simulate"].(fields)
	sim["module"], sim["trace_module"] = "wide", "fixture"
	ex := f.depth("deep")["exhaustive"].(fields)
	ex["timeout"] = "117m"
	// A 1s transpile keeps the totals about the checks: one for the entry, one for the fault's tree.
	ex["timeouts"] = fields{"transpile": "1s"}
	want := map[string]time.Duration{"holds:fixture.qnt:fixture": 234*time.Minute + 2*time.Second, "bothEntered": 117*time.Minute + time.Second}
	for _, trace := range []string{"fixture", "wide"} {
		sim["trace_module"] = trace
		if got := rowBounds(f); !maps.Equal(got, want) {
			t.Fatalf("trace module %s: row bounds %v, want %v", trace, got, want)
		}
	}
}
