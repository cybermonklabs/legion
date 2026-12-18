package legion

import (
	"encoding/json"
	"testing"
)

// A whole read observes the session each claim names (`claim_session.<role>`) beside the claim's
// state: the session the daemon's claim record names (api.ClaimView's session), `null` for a claim
// that names none. A state event's claimSession change of a role is observed as the whole read of
// the same state observes it, and a change to null clears it. A claim's state change observes no
// session, which a daemon that sends no claimSession change leaves to the whole read.
func TestAClaimsSessionIsObservedByTheWholeReadAndByAClaimSessionChange(t *testing.T) {
	t.Parallel()
	var state State
	if err := json.Unmarshal([]byte(`{"issues": {"PRIV-1": {"key": "PRIV-1", "phase": "reviewing",
		"architect": {"state": "queued", "session": "ses-architect"},
		"workers": {"reviewer": {"claim": {"state": "queued", "session": "ses-reviewer"}},
			"implementer": {"claim": {"state": "queued"}}}}}}`), &state); err != nil {
		t.Fatalf("decode the state: %v", err)
	}
	whole := map[string]string{}
	for _, observation := range state.Observations() {
		if observation.IssueKey == "PRIV-1" {
			whole[observation.Field] = string(observation.Value)
		}
	}
	for field, want := range map[string]string{
		"claim_session.architect":   `"ses-architect"`,
		"claim_session.reviewer":    `"ses-reviewer"`,
		"claim_session.implementer": "null",
		"claim.reviewer":            `"queued"`,
	} {
		if whole[field] != want {
			t.Errorf("the whole read observes %s as %q, want %s", field, whole[field], want)
		}
	}

	events, err := decodeEvents(json.RawMessage(`[
		{"seq": 3, "kind": "change", "issue": "PRIV-1", "changes": [{"field": "claimSession", "role": "reviewer", "old": null, "new": "ses-reviewer"}]},
		{"seq": 4, "kind": "change", "issue": "PRIV-1", "changes": [{"field": "claimSession", "role": "reviewer", "old": "ses-reviewer", "new": null}]},
		{"seq": 5, "kind": "change", "issue": "PRIV-1", "changes": [{"field": "claim", "role": "reviewer", "old": "queued", "new": "working"}]}]`))
	if err != nil {
		t.Fatalf("decode the events: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("decoded %d events, want 3", len(events))
	}
	observed := func(event stateEvent) map[string]string {
		fields := map[string]string{}
		for _, observation := range event.observations {
			fields[observation.Field] = string(observation.Value)
		}
		return fields
	}
	field := "claim_session.reviewer"
	if named := observed(events[0]); len(named) != 1 || named[field] != `"ses-reviewer"` {
		t.Errorf("the claimSession change observes %v, want %s \"ses-reviewer\" alone, as the whole read observes it", named, field)
	}
	if cleared := observed(events[1]); len(cleared) != 1 || cleared[field] != "null" {
		t.Errorf("the claimSession change to null observes %v, want %s null alone", cleared, field)
	}
	if moved := observed(events[2]); len(moved) != 1 || moved["claim.reviewer"] != `"working"` {
		t.Errorf("the claim's state change observes %v, want claim.reviewer \"working\" alone", moved)
	}
}

// A claimSession change that names no role is refused as a claim's change that names none is, so
// no session is observed of a role nobody named.
func TestAClaimSessionChangeThatNamesNoRoleIsRefused(t *testing.T) {
	t.Parallel()
	if _, err := decodeEvents(json.RawMessage(`[
		{"seq": 3, "kind": "change", "issue": "PRIV-1", "changes": [{"field": "claimSession", "new": "ses-reviewer"}]}]`)); err == nil {
		t.Fatal("a claimSession change with no role decoded, want it refused")
	}
}
