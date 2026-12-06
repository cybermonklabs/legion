package legion

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// A state event's change of who holds a claim's suspension is observed as the whole read of the
// same state observes it (HoldFieldPrefix, holdValue): `hold.<role>`, the operator or the
// controller while one of them holds it, and null once the hold is lifted. The daemon writes the
// field as `hold`, naming its role as a claim change does (packages/contracts' legionStateChange),
// beside the claim change of the same write.
func TestAStateEventsHoldIsObservedAsAWholeReadObservesIt(t *testing.T) {
	events, err := decodeEvents(json.RawMessage(`[
		{"seq": 7, "kind": "change", "issue": "LEGION-240", "changes": [
			{"field": "claim", "role": "implementer", "old": "idle", "new": "suspended"},
			{"field": "hold", "role": "implementer", "old": null, "new": "operator"}]},
		{"seq": 8, "kind": "change", "issue": "LEGION-240", "changes": [
			{"field": "hold", "role": "implementer", "old": "operator", "new": "controller"}]},
		{"seq": 9, "kind": "change", "issue": "LEGION-240", "changes": [
			{"field": "claim", "role": "implementer", "old": "suspended", "new": "working"},
			{"field": "hold", "role": "implementer", "old": "controller", "new": null}]}]`))
	if err != nil {
		t.Fatalf("decode the events: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("decoded %d events, want 3", len(events))
	}
	whole := func(claim Claim) map[string]string {
		state := State{Issues: map[string]Issue{"LEGION-240": {
			Key: "LEGION-240", Phase: PhaseImplementing, Workers: map[string]Worker{"implementer": {Claim: claim}},
		}}}
		fields := map[string]string{}
		for _, observation := range state.Observations() {
			if observation.IssueKey == "LEGION-240" {
				fields[observation.Field] = string(observation.Value)
			}
		}
		return fields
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
	const hold = HoldFieldPrefix + "implementer"
	for index, step := range []struct {
		name  string
		claim Claim
		want  string
	}{
		{name: "the operator's suspension", claim: Claim{State: "suspended", Hold: HoldOperator}, want: `"operator"`},
		{name: "the controller's hold over it", claim: Claim{State: "suspended", Hold: HoldController}, want: `"controller"`},
		{name: "the resume", claim: Claim{State: "working"}, want: "null"},
	} {
		observed, read := got(events[index]), whole(step.claim)
		if observed[hold] != step.want || observed[hold] != read[hold] {
			t.Errorf("%s: the event observes %s = %s, want %s, as a whole read of that claim observes it (%s)",
				step.name, hold, observed[hold], step.want, read[hold])
		}
	}
}

// A hold names the role whose claim it holds, as a claim change does: a hold change that names
// none is refused, and the message carrying it does not decode, rather than recording a hold of no
// claim.
func TestAStateEventsHoldThatNamesNoRoleIsRefused(t *testing.T) {
	if _, err := decodeEvents(json.RawMessage(`[
		{"seq": 7, "kind": "change", "issue": "LEGION-240", "changes": [{"field": "hold", "old": null, "new": "operator"}]}]`)); err == nil || !strings.Contains(err.Error(), "a hold names no role") {
		t.Fatalf("decode a hold that names no role: %v, want it refused as naming no role", err)
	}
}

// A daemon from before the hold sends no `hold` change and no `hold` on a claim view, so it
// records none: a message that suspends a claim observes the claim's state alone, and a whole read
// of the same claim observes its hold as `null`, of which a first write records nothing
// (recordObservations), so the two leave the same rows.
func TestADaemonThatSendsNoHoldRecordsNone(t *testing.T) {
	events, err := decodeEvents(json.RawMessage(`[
		{"seq": 7, "kind": "change", "issue": "LEGION-240", "changes": [{"field": "claim", "role": "implementer", "old": "idle", "new": "suspended"}]}]`))
	if err != nil {
		t.Fatalf("decode the events: %v", err)
	}
	for _, observation := range events[0].observations {
		if strings.HasPrefix(observation.Field, HoldFieldPrefix) {
			t.Errorf("a message that names no hold observes %s = %s, want no hold", observation.Field, observation.Value)
		}
	}
	var state State
	if err := json.Unmarshal([]byte(`{"issues": {"LEGION-240": {"key": "LEGION-240", "phase": "implementing",
		"workers": {"implementer": {"claim": {"state": "suspended"}}}}}}`), &state); err != nil {
		t.Fatalf("decode a state that names no hold: %v", err)
	}
	for _, observation := range state.Observations() {
		if observation.Field == HoldFieldPrefix+"implementer" && string(observation.Value) != "null" {
			t.Errorf("a whole read of a claim that names no hold observes %s = %s, want null", observation.Field, observation.Value)
		}
	}
}

// A whole read of the daemon's own state document records who holds each held claim from the
// claim view's `hold` (packages/daemon/internal/api/state.go's ClaimView.Hold): the golden holds a
// root architect the operator suspended, and the read observes `hold.architect` as the operator,
// beside the claim's state.
func TestAWholeReadRecordsTheHoldOfTheDaemonsClaimView(t *testing.T) {
	body, err := os.ReadFile(daemonAPIFixture("state.json"))
	if err != nil {
		t.Fatalf("read the daemon's state golden: %v", err)
	}
	var state State
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the daemon's state golden: %v", err)
	}
	held := map[string]string{}
	for _, observation := range state.Observations() {
		if observation.IssueKey == "LEGION-218" {
			held[observation.Field] = string(observation.Value)
		}
	}
	if held[ClaimFieldPrefix+"architect"] != `"suspended"` || held[HoldFieldPrefix+"architect"] != `"operator"` {
		t.Fatalf("a whole read of the golden observes LEGION-218's architect as %s held by %s, want suspended and held by the operator",
			held[ClaimFieldPrefix+"architect"], held[HoldFieldPrefix+"architect"])
	}
}
