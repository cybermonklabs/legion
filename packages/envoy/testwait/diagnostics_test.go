package testwait

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// firstField is a struct whose first field is an array, so a slice of firstField and a slice over
// the first element's items share an address but not a type.
type firstField struct {
	items [1]any
}

// A 30-level slice whose two elements at each level are the one slice of the level below would
// print 2^30 leaves, so its text stops at the cap with descriptionCut. A slice or a map that holds
// itself prints <cycle> where it meets itself. A slice of structs and a slice over its first
// struct's first field share an address but not a type, so neither is a cycle of the other: the
// inner slice prints, and its own element, the inner slice again, is the cycle. A pointer to a
// struct whose unexported first field, an array, holds a pointer to that array, at the struct's own
// address, prints that pointer as its address: a pointer alias, not a cycle.
func TestDescribeBoundsSharedSlicesAndKeysCyclesByType(t *testing.T) {
	level := []any{}
	for range 30 {
		level = []any{level, level}
	}
	if got := Describe(level); len(got) > descriptionLimit || !strings.HasSuffix(got, descriptionCut) {
		t.Errorf("the 30-level shared reading is %d bytes and ends %q, want at most the %d-byte cap, ending %q",
			len(got), got[max(0, len(got)-len(descriptionCut)):], descriptionLimit, descriptionCut)
	}
	slice := []any{nil}
	slice[0] = slice
	if got := Describe(slice); got != "[<cycle>]" {
		t.Errorf("a slice that holds itself printed %.200s, want [<cycle>]", got)
	}
	held := map[string]any{}
	held["self"] = held
	if got := Describe(held); got != "map[self:<cycle>]" {
		t.Errorf("a map that holds itself printed %.200s, want map[self:<cycle>]", got)
	}
	cells := make([]firstField, 1)
	items := cells[0].items[:]
	items[0] = items
	if got, want := Describe(cells), "[{items:[[<cycle>]]}]"; got != want {
		t.Errorf("a slice of structs and a slice over its first struct's first field, which share an address but not a type, printed %.200s, want %s", got, want)
	}
	value := &firstField{}
	value.items[0] = &value.items
	if got, want := Describe(value), fmt.Sprintf("&{items:[%p]}", &value.items); got != want {
		t.Errorf("a pointer to a struct and a pointer to its first field printed %s, want %s", got, want)
	}
}

// Collateral diagnostics name the longest completed wait recorded before them, whatever its place
// among them: here a short wait, the long one, then a shorter one after it. With none recorded, a
// wait that began after its end says no completed testwait give-up is recorded yet.
func TestDiagnosticsNamesTheLongestCompletedWait(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	now := time.Now()
	Diagnostics(t, Wait{What: "a short wait", Began: now.Add(-time.Second), End: now.Add(-time.Millisecond), EndDescription: "the caller's end"})
	Diagnostics(t, Wait{What: "the long wait", Began: now.Add(-5 * time.Second), End: now.Add(-time.Millisecond), EndDescription: "the caller's end"})
	Diagnostics(t, Wait{What: "a later short wait", Began: now.Add(-2 * time.Second), End: now.Add(-time.Millisecond), EndDescription: "the caller's end"})
	got := Diagnostics(t, Wait{What: "a late wait", Began: now, End: now.Add(-time.Second), Spent: true, EndDescription: "the caller's end"})
	if !strings.Contains(got, "longest completed testwait give-up recorded so far waited") || !strings.Contains(got, "waiting for the long wait") {
		t.Errorf("the collateral diagnostic does not name the long wait, the longest of the three recorded, the second of them:\n%s", got)
	}
	ResetForTest()
	got = Diagnostics(t, Wait{What: "a late wait", Began: now, End: now.Add(-time.Second), Spent: true, EndDescription: "the caller's end"})
	if !strings.Contains(got, "no completed testwait give-up is recorded yet") {
		t.Errorf("a collateral diagnostic with no completed wait makes a false causal claim:\n%s", got)
	}
}
