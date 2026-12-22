package legion

import (
	"encoding/json"
	"testing"
)

// A state event's change of an issue's step role is observed as the whole read of the same state
// observes it (FieldStepRole, stepRoleValue): the role of the running step of an issue at step, a
// role the deployment defines, which metric 2 puts that step's hours on. A move from one step of
// the deployment to another moves no phase, so the step role is all the event names, and the move
// out of the step names the phase and a step role of null. The daemon writes the field as
// `stepRole` (packages/contracts' legionStateChange).
func TestAStateEventsStepRoleIsObservedAsAWholeReadObservesIt(t *testing.T) {
	t.Parallel()
	events, err := decodeEvents(json.RawMessage(`[
		{"seq": 7, "kind": "change", "issue": "LEGION-240", "changes": [{"field": "stepRole", "old": "checker", "new": "linter"}]},
		{"seq": 8, "kind": "change", "issue": "LEGION-240", "changes": [
			{"field": "phase", "old": "step", "new": "retro"}, {"field": "stepRole", "old": "linter", "new": null}]}]`))
	if err != nil {
		t.Fatalf("decode the events: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("decoded %d events, want 2", len(events))
	}
	atStep := State{Issues: map[string]Issue{"LEGION-240": {Key: "LEGION-240", Phase: PhaseStep, StepRole: "linter"}}}
	whole := map[string]string{}
	for _, observation := range atStep.Observations() {
		if observation.IssueKey == "LEGION-240" {
			whole[observation.Field] = string(observation.Value)
		}
	}
	got := func(event stateEvent) map[string]string {
		fields := map[string]string{}
		for _, observation := range event.observations {
			if observation.IssueKey != "LEGION-240" {
				t.Errorf("an event of LEGION-240 observes %s of %s", observation.Field, observation.IssueKey)
			}
			fields[observation.Field] = string(observation.Value)
		}
		return fields
	}
	if moved := got(events[0]); len(moved) != 1 || moved[FieldStepRole] != `"linter"` || moved[FieldStepRole] != whole[FieldStepRole] {
		t.Errorf("the move between two steps of the deployment observes %v, want step_role \"linter\" alone, as a whole read at that step observes it (%s)",
			moved, whole[FieldStepRole])
	}
	if left := got(events[1]); left[FieldPhase] != `"retro"` || left[FieldStepRole] != "null" {
		t.Errorf("the move out of the step observes %v, want phase \"retro\" and step_role null", left)
	}
}

func TestCloseWaitsIsObservedFromWholeReadsAndStateEvents(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, issue, value, want string }{
		{"waiting", `{"key":"LEGION-240","phase":"testing","closeWaits":true}`, "true", "true"},
		{"cleared", `{"key":"LEGION-240","phase":"testing"}`, "null", "null"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const key, field = "LEGION-240", "close_waits"
			var state State
			if err := json.Unmarshal([]byte(`{"issues":{"LEGION-240":`+row.issue+`}}`), &state); err != nil {
				t.Fatal(err)
			}
			events, err := decodeEvents(json.RawMessage(`[
				{"seq":7,"kind":"change","issue":"LEGION-240","changes":[{"field":"closeWaits","new":` + row.value + `}]}]`))
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range []struct {
				name         string
				observations []Observation
			}{
				{"whole read", state.Observations()},
				{"state event", events[0].observations},
			} {
				var got string
				for _, observation := range path.observations {
					if observation.IssueKey == key && observation.Field == field {
						got = string(observation.Value)
					}
				}
				if got != row.want {
					t.Errorf("%s observes %s of %s as %q, want %q", path.name, field, key, got, row.want)
				}
			}
		})
	}
}
