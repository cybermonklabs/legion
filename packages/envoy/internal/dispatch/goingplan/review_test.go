package goingplan

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

func TestOnlyAnotherWritersChangeSendsARowBack(t *testing.T) {
	t.Parallel()
	alice, bob := &Holder{Kind: "user", ID: "alice@d.example"}, &Holder{Kind: "user", ID: "bob@d.example"}
	seen := func(before string, claim *Holder) Observation {
		return Observation{Item: "DEMO-1", Issue: "DEMO-1", Before: json.RawMessage(before), Claim: claim}
	}
	wrote := func(item, field, after string) Landing {
		return Landing{Plan: 1, Row: 0, Effect: &Effect{Item: item, Fields: []string{field}, After: map[string]json.RawMessage{field: json.RawMessage(after)}}}
	}
	const aliceValue = `{"kind":"user","id":"alice@d.example"}`
	for _, tc := range []struct {
		name       string
		class      goingtools.WriteClass
		shown, now Observation
		earlier    []Landing
		same       bool
	}{
		{"nothing changed", goingtools.Field, seen(`{"status":"todo"}`, nil), seen(`{"status":"todo"}`, nil), nil, true},
		{"the plan claimed it first", goingtools.Field, seen(`{"status":"todo"}`, nil), seen(`{"status":"todo"}`, alice),
			[]Landing{wrote("DEMO-1", "claim", aliceValue)}, true},
		{"someone else took the claim after the plan's", goingtools.Field, seen(`{"status":"todo"}`, nil), seen(`{"status":"todo"}`, bob),
			[]Landing{wrote("DEMO-1", "claim", aliceValue)}, false},
		{"the plan set the same field first", goingtools.Field, seen(`{"status":"todo"}`, nil), seen(`{"status":"in_progress"}`, nil),
			[]Landing{wrote("DEMO-1", "status", `"in_progress"`)}, true},
		{"someone else set it after the plan did", goingtools.Field, seen(`{"status":"todo"}`, nil), seen(`{"status":"done"}`, nil),
			[]Landing{wrote("DEMO-1", "status", `"in_progress"`)}, false},
		{"the plan's close released the claim", goingtools.Claim, seen(aliceValue, alice), seen(`null`, nil),
			[]Landing{wrote("DEMO-1", "status", `"done"`)}, true},
		{"someone else claimed it", goingtools.Claim, seen(`null`, nil), seen(`{"kind":"user","id":"bob@d.example"}`, bob),
			[]Landing{wrote("DEMO-1", "status", `"in_progress"`)}, false},
		{"the plan's change to its parent moved its inherited priority", goingtools.Field,
			seen(`{"priority":null,"resolved_priority":2,"priority_from":"DEMO-9"}`, nil), seen(`{"priority":null,"resolved_priority":0,"priority_from":"DEMO-9"}`, nil),
			[]Landing{wrote("DEMO-9", "priority", `0`)}, true},
		{"its own priority moved too", goingtools.Field,
			seen(`{"priority":null,"resolved_priority":2,"priority_from":"DEMO-9"}`, nil), seen(`{"priority":0,"resolved_priority":0,"priority_from":null}`, nil),
			[]Landing{wrote("DEMO-9", "priority", `0`)}, false},
		{"the person approved what someone else set after the plan did", goingtools.Field, seen(`{"status":"todo"}`, bob), seen(`{"status":"todo"}`, bob),
			[]Landing{wrote("DEMO-1", "claim", aliceValue)}, true},
		{"the blockers are kept as blocked_by", goingtools.Field, seen(`{"blocked_by":["DEMO-2"]}`, nil), seen(`{"needs":["DEMO-2"]}`, nil), nil, true},
		{"someone else set blockers kept as blocked_by", goingtools.Field, seen(`{"blocked_by":["DEMO-2"]}`, nil), seen(`{"needs":["DEMO-3"]}`, nil), nil, false},
		{"the plan set blockers first and kept both as blocked_by", goingtools.Field, seen(`{"blocked_by":["DEMO-2"]}`, nil), seen(`{"needs":["DEMO-2","DEMO-3"]}`, nil),
			[]Landing{wrote("DEMO-1", "blocked_by", `["DEMO-2","DEMO-3"]`)}, true},
		{"someone else set the blockers the plan kept as blocked_by", goingtools.Field, seen(`{"blocked_by":["DEMO-2"]}`, nil), seen(`{"needs":[]}`, nil),
			[]Landing{wrote("DEMO-1", "blocked_by", `["DEMO-2","DEMO-3"]`)}, false},
		{"the write was to another issue", goingtools.Field, seen(`{"status":"todo"}`, nil), seen(`{"status":"in_progress"}`, nil),
			[]Landing{wrote("DEMO-2", "status", `"in_progress"`)}, false},
	} {
		row := Row{Number: 1, Class: tc.class, Observation: tc.shown}
		if got := SameSinceShown(row, tc.now, Plan{Number: 1}, tc.earlier); got != tc.same {
			t.Errorf("%s: same = %t, want %t", tc.name, got, tc.same)
		}
	}
	row := Row{Number: 1, Class: goingtools.Field, Observation: seen(`{"status":"todo"}`, nil)}
	if SameSinceShown(row, seen(`{"status":"in_progress"}`, nil), Plan{Number: 2}, []Landing{wrote("DEMO-1", "status", `"in_progress"`)}) {
		t.Error("a write of an earlier plan, which the person saw, passed as this plan's own")
	}
}
