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
		{"someone else moved its parent's priority after the plan wrote another issue's", goingtools.Field,
			seen(`{"priority":null,"resolved_priority":2,"priority_from":"DEMO-9"}`, nil), seen(`{"priority":null,"resolved_priority":1,"priority_from":"DEMO-9"}`, nil),
			[]Landing{wrote("DEMO-5", "priority", `0`)}, false},
		{"someone else moved its parent's priority after the plan did", goingtools.Field,
			seen(`{"priority":null,"resolved_priority":2,"priority_from":"DEMO-9"}`, nil), seen(`{"priority":null,"resolved_priority":1,"priority_from":"DEMO-9"}`, nil),
			[]Landing{wrote("DEMO-9", "priority", `0`)}, false},
		{"someone else moved its parent's priority after the plan moved another issue", goingtools.Field,
			seen(`{"priority":null,"resolved_priority":2,"priority_from":"DEMO-9"}`, nil), seen(`{"priority":null,"resolved_priority":1,"priority_from":"DEMO-9"}`, nil),
			[]Landing{wrote("DEMO-5", "parent", `"DEMO-7"`)}, false},
		{"the plan moved an issue between it and the issue it took its priority from", goingtools.Field,
			seen(`{"priority":null,"resolved_priority":2,"priority_from":"DEMO-9"}`, nil), seen(`{"priority":null,"resolved_priority":3,"priority_from":"DEMO-7"}`, nil),
			[]Landing{wrote("DEMO-5", "parent", `"DEMO-7"`)}, true},
		{"someone else set its own priority after the plan moved an issue above it", goingtools.Field,
			seen(`{"priority":null,"resolved_priority":2,"priority_from":"DEMO-9"}`, nil), seen(`{"priority":1,"resolved_priority":1,"priority_from":null}`, nil),
			[]Landing{wrote("DEMO-5", "parent", `"DEMO-7"`)}, false},
		{"the plan set the priority of an issue between it and its parent", goingtools.Field,
			seen(`{"priority":null,"resolved_priority":2,"priority_from":"DEMO-9"}`, nil), seen(`{"priority":null,"resolved_priority":1,"priority_from":"DEMO-5"}`, nil),
			[]Landing{wrote("DEMO-5", "priority", `1`)}, true},
		{"the plan cleared its parent's priority", goingtools.Field,
			seen(`{"priority":null,"resolved_priority":2,"priority_from":"DEMO-9"}`, nil), seen(`{"priority":null,"resolved_priority":3,"priority_from":"DEMO-12"}`, nil),
			[]Landing{wrote("DEMO-9", "priority", `null`)}, true},
		{"the plan moved it under another parent", goingtools.Field,
			seen(`{"priority":null,"resolved_priority":2,"priority_from":"DEMO-9"}`, nil), seen(`{"priority":null,"resolved_priority":3,"priority_from":"DEMO-7"}`, nil),
			[]Landing{wrote("DEMO-1", "parent", `"DEMO-7"`)}, true},
		{"the person approved what someone else set after the plan did", goingtools.Field, seen(`{"status":"todo"}`, bob), seen(`{"status":"todo"}`, bob),
			[]Landing{wrote("DEMO-1", "claim", aliceValue)}, true},
		{"the blockers are kept as needs", goingtools.Field, seen(`{"needs":["DEMO-2"]}`, nil), seen(`{"blocked_by":["DEMO-2"]}`, nil), nil, true},
		{"someone else set blockers kept as needs", goingtools.Field, seen(`{"needs":["DEMO-2"]}`, nil), seen(`{"blocked_by":["DEMO-3"]}`, nil), nil, false},
		{"the plan set blockers first and kept both as needs", goingtools.Field, seen(`{"needs":["DEMO-2"]}`, nil), seen(`{"blocked_by":["DEMO-2","DEMO-3"]}`, nil),
			[]Landing{wrote("DEMO-1", "needs", `["DEMO-2","DEMO-3"]`)}, true},
		{"someone else set the blockers the plan kept as needs", goingtools.Field, seen(`{"needs":["DEMO-2"]}`, nil), seen(`{"blocked_by":[]}`, nil),
			[]Landing{wrote("DEMO-1", "needs", `["DEMO-2","DEMO-3"]`)}, false},
		{"the write was to another issue", goingtools.Field, seen(`{"status":"todo"}`, nil), seen(`{"status":"in_progress"}`, nil),
			[]Landing{wrote("DEMO-2", "status", `"in_progress"`)}, false},
	} {
		row := Row{Number: 1, Class: tc.class, Observation: tc.shown}
		if got := SameSinceShown(nil, row, tc.now, Plan{Number: 1}, tc.earlier); got != tc.same {
			t.Errorf("%s: same = %t, want %t", tc.name, got, tc.same)
		}
	}
	row := Row{Number: 1, Class: goingtools.Field, Observation: seen(`{"status":"todo"}`, nil)}
	if SameSinceShown(nil, row, seen(`{"status":"in_progress"}`, nil), Plan{Number: 2}, []Landing{wrote("DEMO-1", "status", `"in_progress"`)}) {
		t.Error("a write of an earlier plan, which the person saw, passed as this plan's own")
	}
}

func TestAnEarlierRowOnAnotherIssueLeavesTheAlsoOfALaterRowCompared(t *testing.T) {
	t.Parallel()
	ask := callRow(t, 0, `{"method":"POST","path":"/api/v2/issues/DEMO-2/asks","body":{"question":"Which export format?"}}`)
	closing := callRow(t, 1, `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"status":"done"}}`)
	closing.Observation = Observation{Item: "/api/v2/issues/DEMO-1", Issue: "DEMO-1", Before: json.RawMessage(`{"status":"in_progress"}`),
		After: json.RawMessage(`{"status":"done"}`), Also: "Also withdraws 1 open question."}
	now := closing.Observation
	now.Also = "Also withdraws 2 open questions."
	plan := Plan{Number: 1, Rows: []Row{ask, closing}}
	if SameSinceShown(nil, closing, now, plan, []Landing{{Plan: 1, Row: 0}}) {
		t.Error("another writer's question on DEMO-1 passed unseen because an earlier row asked on DEMO-2")
	}
}

// TestOnlyARowThatClosesOrReopensAnIssueUnderItExcusesMoreStops: an earlier row that moves an issue
// under the row's issue to or from done changes which issues a stop reaches; another status does not.
func TestOnlyARowThatClosesOrReopensAnIssueUnderItExcusesMoreStops(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		before, after string
		excused       bool
	}{{"todo", "done", true}, {"done", "todo", true}, {"todo", "in_progress", false}, {"todo", "backlog", false}} {
		child := callRow(t, 0, `{"method":"PATCH","path":"/api/v2/issues/DEMO-2","body":{"status":"`+tc.after+`"}}`)
		child.Observation = Observation{Item: "DEMO-2", Issue: "DEMO-2", Before: json.RawMessage(`{"status":"` + tc.before + `"}`), After: json.RawMessage(`{"status":"` + tc.after + `"}`)}
		parent := callRow(t, 1, `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"status":"backlog"}}`)
		parent.Class = goingtools.Field
		parent.Observation = Observation{Item: "DEMO-1", Issue: "DEMO-1", Before: json.RawMessage(`{"status":"todo"}`), After: json.RawMessage(`{"status":"backlog"}`),
			Also: "Also stops 1 open issue under it."}
		now := parent.Observation
		now.Also, now.Under = "Also stops 2 open issues under it.", []string{"DEMO-2", "DEMO-3"}
		if got := movedAlso(parent, now, Plan{Number: 1, Rows: []Row{child, parent}}, []Landing{{Plan: 1, Row: 0}}); got != tc.excused {
			t.Errorf("after DEMO-2 went from %s to %s, a second stopped issue under DEMO-1 is excused: %v, want %v", tc.before, tc.after, got, tc.excused)
		}
	}
}

// TestARowThatLeavesTheParentAloneExcusesNoMoreStops: an earlier row whose Before names a parent
// under the row's issue, and which writes no parent, moves no issue into or out of it.
func TestARowThatLeavesTheParentAloneExcusesNoMoreStops(t *testing.T) {
	t.Parallel()
	other := callRow(t, 0, `{"method":"PATCH","path":"/api/v2/issues/DEMO-4","body":{"status":"in_progress"}}`)
	other.Observation = Observation{Item: "DEMO-4", Issue: "DEMO-4", Before: json.RawMessage(`{"status":"todo","parent":"DEMO-1"}`), After: json.RawMessage(`{"status":"in_progress"}`)}
	parent := callRow(t, 1, `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"status":"backlog"}}`)
	parent.Class = goingtools.Field
	parent.Observation = Observation{Item: "DEMO-1", Issue: "DEMO-1", Before: json.RawMessage(`{"status":"todo"}`), After: json.RawMessage(`{"status":"backlog"}`),
		Also: "Also stops 1 open issue under it."}
	now := parent.Observation
	now.Also, now.Under = "Also stops 2 open issues under it.", []string{"DEMO-2", "DEMO-3", "DEMO-4"}
	if movedAlso(parent, now, Plan{Number: 1, Rows: []Row{other, parent}}, []Landing{{Plan: 1, Row: 0}}) {
		t.Error("a row that leaves DEMO-4 under DEMO-1 excuses a second stopped issue under DEMO-1")
	}
}
