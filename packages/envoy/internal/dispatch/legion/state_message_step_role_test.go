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
<<<<<<< HEAD

func TestCloseWaitsIsObservedFromWholeReadsAndStateEvents(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, issue, value, requester string }{
		{"waiting", `{"key":"LEGION-240","phase":"testing","closeWaits":true,"closeWaitRequester":"alice"}`, "true", `"alice"`},
		{"cleared", `{"key":"LEGION-240","phase":"testing"}`, "null", "null"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const key = "LEGION-240"
			var state State
			if err := json.Unmarshal([]byte(`{"issues":{"LEGION-240":`+row.issue+`}}`), &state); err != nil {
				t.Fatal(err)
			}
			events, err := decodeEvents(json.RawMessage(`[
				{"seq":7,"kind":"change","issue":"LEGION-240","changes":[{"field":"closeWaits","new":` + row.value + `},
				{"field":"closeWaitRequester","new":` + row.requester + `}]}]`))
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
				got := make(map[string]string)
				for _, observation := range path.observations {
					if observation.IssueKey == key {
						got[observation.Field] = string(observation.Value)
					}
				}
				if got[FieldCloseWaits] != row.value || got[FieldCloseWaitRequester] != row.requester {
					t.Errorf("%s observes closeWaits=%q, closeWaitRequester=%q, want %q and %q",
						path.name, got[FieldCloseWaits], got[FieldCloseWaitRequester], row.value, row.requester)
				}
			}
		})
	}
}
||||||| merged common ancestors
=======

func TestGenerationChangeAndWholeReadRecordTheSameObservation(t *testing.T) {
	t.Parallel()
	events, err := decodeEvents(json.RawMessage(`[
		{"seq": 7, "kind": "change", "issue": "LEGION-240", "changes": [{"field": "generation", "old": 1, "new": 2}]}
	]`))
	if err != nil {
		t.Fatal(err)
	}
	const key = "LEGION-240"
	got := events[0].observations
	if len(got) != 1 || got[0].IssueKey != key || got[0].Field != "generation" || string(got[0].Value) != "2" {
		t.Fatalf("generation change observed %+v; want generation 2 of %s alone", got, key)
	}
	var state State
	if err := json.Unmarshal([]byte(`{"issues":{
		"LEGION-240":{"key":"LEGION-240","phase":"admitted","generation":2},
		"LEGION-241":{"key":"LEGION-241","phase":"planning"}
	}}`), &state); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, observation := range state.Observations() {
		if observation.Field != "generation" {
			continue
		}
		if observation.IssueKey != key || string(observation.Value) != "2" {
			t.Fatalf("whole read observed %+v; want generation 2 of %s alone", observation, key)
		}
		n++
	}
	if n != 1 {
		t.Fatalf("whole read recorded %d generations; want 1", n)
	}
}
>>>>>>> refs/ft/11862-parent-sg6
