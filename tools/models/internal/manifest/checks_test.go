package manifest

import "testing"

// checksSource adds a second hold invariant, guard, that a fault's additional observations name.
const checksSource = "module fixture {\n  invariant mutex = true\n  val bothEntered = false\n  invariant guard = true\n}\n"

// checksFixture registers guard as a hold property and attaches checks to the no-guard fault, whose
// patch still applies to the first three lines the default source and this one share.
func checksFixture(t *testing.T, checks []fields) *fixture {
	t.Helper()
	f := newFixture(t)
	f.write(fixtureMain, checksSource)
	addProperty(f.model, fields{"name": "guard", "kind": "hold"})
	f.fault()["checks"] = checks
	return f
}

func TestFaultChecksAccepted(t *testing.T) {
	for _, checks := range [][]fields{
		{{"property": "guard", "stage": "exhaustive"}},
		{{"property": "guard", "stage": "simulate"}},
		{{"property": "guard", "stage": "exhaustive", "co_violation": "the patch removes the lock, so guard also trips"}},
		{{"property": "guard", "stage": "exhaustive"}, {"property": "guard", "stage": "simulate"}},
	} {
		checksFixture(t, checks).valid(1)
	}
}

func TestFaultChecksExposesPermitted(t *testing.T) {
	f := checksFixture(t, []fields{
		{"property": "guard", "stage": "exhaustive"},
		{"property": "guard", "stage": "simulate", "co_violation": "lock loss"},
	})
	got := f.load().Models()[0].Faults[0].Checks
	if len(got) != 2 || got[0].Permitted() || !got[1].Permitted() || got[1].CoViolation != "lock loss" {
		t.Fatalf("checks = %+v", got)
	}
}

func TestFaultChecksRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, field, reason string
		checks              []fields
	}{
		{"empty", "faults[0].checks", "expected a non-empty array", []fields{}},
		{"unknown property", "faults[0].checks[0].property", "must name a property of this model",
			[]fields{{"property": "nope", "stage": "exhaustive"}}},
		{"witness property", "faults[0].checks[0].property", "must name a Quint hold property",
			[]fields{{"property": "bothEntered", "stage": "exhaustive"}}},
		{"primary relisted", "faults[0].checks[0].property", "is the fault's primary detection",
			[]fields{{"property": "mutex", "stage": "exhaustive"}}},
		{"bad stage", "faults[0].checks[0].stage", "expected simulate or exhaustive",
			[]fields{{"property": "guard", "stage": "faults"}}},
		{"blank reason", "faults[0].checks[0].co_violation", "expected a non-empty reason",
			[]fields{{"property": "guard", "stage": "exhaustive", "co_violation": "   "}}},
		{"duplicate", "faults[0].checks[1]", "duplicate observation of guard",
			[]fields{{"property": "guard", "stage": "exhaustive"}, {"property": "guard", "stage": "exhaustive"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checksFixture(t, tc.checks).refused(tc.field, tc.reason)
		})
	}
	// A property fixed to exhaustive cannot be observed in simulate.
	t.Run("unsupported stage", func(t *testing.T) {
		f := checksFixture(t, []fields{{"property": "guard", "stage": "simulate"}})
		f.prop(2)["stage"] = "exhaustive"
		f.refused("faults[0].checks[0].stage", "guard is checked only in the exhaustive stage")
	})
	// A non-Quint model carries no observation matrix.
	t.Run("lean fault", func(t *testing.T) {
		f := newFixture(t)
		lean := f.addLean()
		lean["faults"] = []fields{{"name": "lean-fault", "patch": fixturePatch, "violates": "verified",
			"checks": []fields{{"property": "verified", "stage": "exhaustive"}}}}
		f.refused("faults[0].checks", "only a Quint fault records additional observations", "models[1] (lean)")
	})
}

// A fault's observations run wherever the fault runs, so each depth that checks the fault's property
// must check the observed property, with bounds for the stage the observation names.
func TestFaultChecksNeedEveryDepthTheFaultRunsAt(t *testing.T) {
	t.Run("property not checked at a depth", func(t *testing.T) {
		f := checksFixture(t, []fields{{"property": "guard", "stage": "exhaustive"}})
		f.prop(2)["depths"] = []string{"deep"}
		f.refused("faults[0].checks[0].property", "fault no-guard runs at ci, which does not check guard")
		f.prop(2)["depths"] = []string{"ci", "deep"}
		f.valid(1)
	})
	t.Run("stage without bounds at a depth", func(t *testing.T) {
		f := checksFixture(t, []fields{{"property": "guard", "stage": "simulate"}})
		delete(f.depth("ci"), "simulate")
		f.refused("faults[0].checks[0].stage", "fault no-guard's observation of guard runs at ci, which has no simulate bounds")
	})
}
