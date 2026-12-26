package legion

import (
	"encoding/json"
	"maps"
	"testing"
)

func TestAClaimsInTurnIsObservedFromAWholeReadAndFromTheLane(t *testing.T) {
	t.Parallel()
	inTurn, between := true, false
	read := func(state State) map[string]string {
		fields := map[string]string{}
		for _, observation := range state.Observations() {
			if observation.IssueKey == "LEGION-208" {
				fields[observation.Field] = string(observation.Value)
			}
		}
		return fields
	}
	whole := read(State{Issues: map[string]Issue{"LEGION-208": {Key: "LEGION-208", Phase: PhaseImplementing,
		Architect: &Claim{State: "running", InTurn: &between},
		Workers:   map[string]Worker{"implementer": {Claim: Claim{State: "running", InTurn: &inTurn}}}}}})
	for field, want := range map[string]string{
		ClaimFieldPrefix + "architect": `"running"`, InTurnFieldPrefix + "architect": `false`,
		ClaimFieldPrefix + "implementer": `"running"`, InTurnFieldPrefix + "implementer": `true`,
	} {
		if whole[field] != want {
			t.Errorf("a whole read observes %s as %q, want %s: %v", field, whole[field], want, whole)
		}
	}
	older := read(State{Issues: map[string]Issue{"LEGION-208": {Key: "LEGION-208", Phase: PhaseImplementing,
		Architect: &Claim{State: "working"}}}})
	if _, observed := older[InTurnFieldPrefix+"architect"]; observed || older[ClaimFieldPrefix+"architect"] != `"working"` {
		t.Errorf("a whole read of an older daemon's working architect observes %v, want its claim working and no in_turn", older)
	}

	events, err := decodeEvents(json.RawMessage(`[
		{"seq": 7, "kind": "change", "issue": "LEGION-208", "changes": [{"field": "inTurn", "role": "implementer", "old": false, "new": true}]},
		{"seq": 8, "kind": "change", "issue": "LEGION-208", "changes": [
			{"field": "claim", "role": "implementer", "old": null, "new": "starting"}, {"field": "inTurn", "role": "implementer", "old": null, "new": false}]},
		{"seq": 9, "kind": "change", "issue": "LEGION-208", "changes": []},
		{"seq": 10, "kind": "change", "issue": "LEGION-208", "changes": [
			{"field": "claim", "role": "implementer", "old": "running", "new": null}, {"field": "inTurn", "role": "implementer", "old": false, "new": null}]}]`))
	if err != nil {
		t.Fatalf("decode the events: %v", err)
	}
	if len(events) != 4 {
		t.Fatalf("decoded %d events, want 4", len(events))
	}
	observed := func(event stateEvent) map[string]string {
		fields := map[string]string{}
		for _, observation := range event.observations {
			if observation.IssueKey != "LEGION-208" {
				t.Errorf("an event of LEGION-208 observes %s of %s", observation.Field, observation.IssueKey)
			}
			fields[observation.Field] = string(observation.Value)
		}
		return fields
	}
	for index, want := range []map[string]string{
		{InTurnFieldPrefix + "implementer": whole[InTurnFieldPrefix+"implementer"]},
		{ClaimFieldPrefix + "implementer": `"starting"`, InTurnFieldPrefix + "implementer": `false`},
		{},
		{ClaimFieldPrefix + "implementer": `null`, InTurnFieldPrefix + "implementer": `null`},
	} {
		if got := observed(events[index]); !maps.Equal(got, want) {
			t.Errorf("event %d observes %v, want %v", events[index].Seq, got, want)
		}
	}

	if _, err := decodeEvents(json.RawMessage(`[{"seq": 7, "kind": "change", "issue": "LEGION-208", "changes": [
		{"field": "inTurn", "old": false, "new": true}]}]`)); err == nil {
		t.Error("an inTurn change that names no role decoded, want it refused as a claim change naming none is")
	}
	if _, err := decodeEvents(json.RawMessage(`[{"seq": 7, "kind": "change", "issue": "LEGION-208", "changes": [
		{"field": "inTurn", "role": "implementer", "old": false, "new": "running"}]}]`)); err == nil {
		t.Error("an inTurn change whose value is no boolean decoded, want it refused")
	}
}
