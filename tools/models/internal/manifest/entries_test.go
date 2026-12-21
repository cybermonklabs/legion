package manifest

import "testing"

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

func TestTemporalModuleRunsAndFaultsAreInDeepFit(t *testing.T) {
	f := newFixture(t)
	ex := temporalEntries(f)
	for k, v := range ex {
		f.depth("deep")["exhaustive"].(fields)[k] = v
	}
	f.fault()["violates"] = "live"
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"transpile": "1s"}
	// The combined hold, the temporal check and the witness run side by side, and the fault of the
	// temporal property follows its row: two runs one after another.
	f.depth("deep")["exhaustive"].(fields)["timeout"] = "117m"
	f.valid(1)
	f.depth("deep")["exhaustive"].(fields)["timeout"] = "150m"
	f.refused("depths.deep", "at --jobs 4, the time term")
}

// A TLC check that a simulated trace in the same entry can decide waits for its simulated row; one
// in another entry starts at once.
func TestTraceEntryDecidesWhichTLCChecksWaitForSimulation(t *testing.T) {
	f := newFixture(t)
	f.model["faults"] = []fields{}
	f.write(fixtureMain, fixtureSource+"\nmodule wide { invariant mutex = true val bothEntered = false }\n")
	sim := f.depth("deep")["simulate"].(fields)
	sim["module"], sim["trace_module"], sim["timeout"] = "wide", "fixture", "100m"
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "117m", "witness": "117m", "transpile": "1s"}
	waits := Fit(f.load().Models()[0], "deep", "", HostedRunner)
	sim["trace_module"] = "wide"
	starts := Fit(f.load().Models()[0], "deep", "", HostedRunner)
	if waits.WorstMinutes <= 220 || starts.WorstMinutes >= 130 {
		t.Fatalf("W = %v with the witness's trace in TLC's entry, %v without; want the first to wait for the 100-minute simulation", waits.WorstMinutes, starts.WorstMinutes)
	}
}
