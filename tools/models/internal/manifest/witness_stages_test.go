package manifest

import "testing"

func TestWitnessFaultCannotBeBoundToSimulation(t *testing.T) {
	for _, tc := range []struct {
		name, propertyStage, faultStage, field string
		withoutExhaustive                      bool
	}{
		{name: "inherited", propertyStage: "simulate", field: "violates"},
		{name: "inherited without exhaustive bounds", propertyStage: "simulate", field: "violates", withoutExhaustive: true},
		{name: "explicit fault", faultStage: "simulate", field: "stage"},
		{name: "both explicit", propertyStage: "simulate", faultStage: "simulate", field: "violates"},
		{name: "exhaustive cannot override property", propertyStage: "simulate", faultStage: "exhaustive", field: "violates"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.fault()["violates"] = "bothEntered"
			if tc.propertyStage != "" {
				f.prop(1)["stage"] = tc.propertyStage
			}
			if tc.faultStage != "" {
				f.fault()["stage"] = tc.faultStage
			}
			if tc.withoutExhaustive {
				delete(f.depth("ci"), "exhaustive")
				delete(f.depth("deep"), "exhaustive")
			}
			f.refused("faults[0]."+tc.field, "witness fault "+f.fault()["name"].(string)+" requires exhaustive")
		})
	}
}

func TestWitnessSimulationBindingWithoutFaultAndExhaustiveFaultRemainValid(t *testing.T) {
	f := newFixture(t)
	f.prop(1)["stage"] = "simulate"
	f.valid(1) // The existing fault targets mutex, not this witness.
	f.fault()["violates"] = "bothEntered"
	f.prop(1)["stage"] = "exhaustive"
	f.valid(1)
	delete(f.prop(1), "stage")
	f.fault()["stage"] = "exhaustive"
	f.valid(1)
}
