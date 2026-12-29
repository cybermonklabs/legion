package goingtools

import (
	"slices"
	"testing"
)

// TestAnOperationThatAlwaysAsksSaysSoWhereverItIsRead: an operation marked alwaysAsks carries
// AlwaysAsks through both ways a reader gets a bound operation, Writes and Lookup, so the
// approval modes decide by that field and never by the operation's name. Every operation of
// the setting class says so, as does every operation that records a person's own judgment,
// and no other operation does; marking one that does not is the
// control that both readers answer from the table and not from a list of their own.
func TestAnOperationThatAlwaysAsksSaysSoWhereverItIsRead(t *testing.T) {
	asksInWrites := func() []string {
		var names []string
		for _, tool := range Writes() {
			if tool.AlwaysAsks {
				names = append(names, tool.Spec.Name)
			}
		}
		return names
	}
	var settings []string
	for _, tool := range Writes() {
		if tool.Class == Setting {
			settings = append(settings, tool.Spec.Name)
		}
	}
	if len(settings) == 0 {
		t.Fatal("no operation is of the setting class, so the walk below asserts nothing")
	}
	judgments := []string{"dispatch_review", "dispatch_plan_approve", "dispatch_decline_ask", "dispatch_answer"}
	for _, name := range judgments {
		if tool, found := Lookup(name); !found || !tool.AlwaysAsks {
			t.Fatalf("Lookup(%s) = %+v (found %v), want an operation that records a person's judgment to always ask", name, tool, found)
		}
	}
	want := append(slices.Clone(settings), judgments...)
	slices.Sort(want)
	if names := asksInWrites(); !slices.Equal(slices.Sorted(slices.Values(names)), want) {
		t.Fatalf("Writes reports %v as always asking, want the setting and judgment operations %v", names, want)
	}

	const marked = "dispatch_claim"
	held, bound := fieldWrites[marked]
	if !bound {
		t.Fatalf("%s is no entry of fieldWrites, so the test marks nothing", marked)
	}
	if tool, found := Lookup(marked); !found || tool.AlwaysAsks {
		t.Fatalf("Lookup(%s) = %+v (found %v), want it bound and not always asking before the test marks it", marked, tool, found)
	}
	asks := held
	asks.alwaysAsks = true
	fieldWrites[marked] = asks
	t.Cleanup(func() { fieldWrites[marked] = held })

	if names := asksInWrites(); !slices.Contains(names, marked) {
		t.Errorf("Writes reports %v as always asking, want %s among them", names, marked)
	}
	if tool, found := Lookup(marked); !found || !tool.AlwaysAsks {
		t.Errorf("Lookup(%s) = %+v (found %v), want it to say that it always asks", marked, tool, found)
	}
	if tool, found := Lookup("dispatch_issue_update"); !found || tool.AlwaysAsks {
		t.Errorf("Lookup(dispatch_issue_update) = %+v (found %v), want an unmarked operation to stay unmarked", tool, found)
	}
}
