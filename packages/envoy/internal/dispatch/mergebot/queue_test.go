package mergebot_test

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestCumulativeMembersPreservesQueueOrderAndPrefixAppendIsolation(t *testing.T) {
	t.Parallel()
	one := mergebot.QueueEntry{Number: 1, Head: "h1", Position: 1}
	unnamed := mergebot.QueueEntry{Position: 2}
	two := mergebot.QueueEntry{Number: 2, Head: "h2", Position: 3}
	three := mergebot.QueueEntry{Number: 3, Head: "h3", Position: 4}
	groups := []mergebot.QueueGroup{
		{GroupSHA: "g1", Entries: []mergebot.QueueEntry{one}},
		{Entries: []mergebot.QueueEntry{unnamed, two}},
		{GroupSHA: "g3", Entries: []mergebot.QueueEntry{three}},
	}
	got := mergebot.CumulativeMembers(groups)
	want := [][]mergebot.QueueEntry{{one}, {one, unnamed, two}, {one, unnamed, two, three}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cumulative members = %+v, want %+v", got, want)
	}
	extra := mergebot.QueueEntry{Number: 99, Head: "extra", Position: 5}
	_ = append(got[0], extra)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("appending to the first prefix overwrote a later prefix: got %+v, want %+v", got, want)
	}
	if !slices.Equal(groups[1].Entries, []mergebot.QueueEntry{unnamed, two}) {
		t.Fatalf("input queue entries were changed: %+v", groups)
	}
	if got := mergebot.CumulativeMembers(nil); len(got) != 0 {
		t.Fatalf("empty queue has cumulative members %+v", got)
	}
}

// A queue read keeps every entry with no merge group in one group where the first of them stands
// (delivery's recordQueueRead), so the queue [U0, A in merge group g, C] is stored as the groups
// [U0, C] and [A]: C stands behind g, and g's members are U0 and A.
func TestCumulativeMembersFollowsTheQueuePlacesAcrossTheGroupWithNoMergeGroup(t *testing.T) {
	t.Parallel()
	u0 := mergebot.QueueEntry{Number: 10, Head: "h10", Position: 1}
	a := mergebot.QueueEntry{Number: 11, Head: "h11", Position: 2}
	c := mergebot.QueueEntry{Number: 12, Head: "h12", Position: 3}
	groups := []mergebot.QueueGroup{
		{Entries: []mergebot.QueueEntry{u0, c}},
		{GroupSHA: "g", Entries: []mergebot.QueueEntry{a}},
	}
	if got, want := mergebot.CumulativeMembers(groups)[1], []mergebot.QueueEntry{u0, a}; !slices.Equal(got, want) {
		t.Fatalf("merge group g's cumulative members = %+v, want %+v: #12 stands behind g", got, want)
	}
	entries, ends, disorder := mergebot.QueueOrder(groups)
	if want := []mergebot.QueueEntry{u0, a, c}; disorder != "" || !slices.Equal(entries, want) || !slices.Equal(ends, []int{3, 2}) {
		t.Fatalf("queue order = %+v ends %v disorder %q, want %+v ends [3 2]", entries, ends, disorder, want)
	}
}

// A read torn across pages while the queue moved repeats or skips a place. By the merge window's
// rule it gets no order, and so no merge group gets members from it.
func TestQueueOrderGivesNoOrderToARepeatedOrSkippedPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		places []int // of #1 and #2 in merge group g1, and #3 in g2
	}{
		{name: "a repeated place", places: []int{1, 2, 2}},
		{name: "a skipped place", places: []int{1, 2, 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			entry := func(k int) mergebot.QueueEntry {
				return mergebot.QueueEntry{Number: k + 1, Head: fmt.Sprintf("h%d", k+1), Position: tc.places[k]}
			}
			groups := []mergebot.QueueGroup{
				{GroupSHA: "g1", Entries: []mergebot.QueueEntry{entry(0), entry(1)}},
				{GroupSHA: "g2", Entries: []mergebot.QueueEntry{entry(2)}},
			}
			if entries, ends, disorder := mergebot.QueueOrder(groups); disorder == "" || entries != nil || ends != nil {
				t.Fatalf("queue order = %+v ends %v disorder %q, want no order and why", entries, ends, disorder)
			}
			for i, members := range mergebot.CumulativeMembers(groups) {
				if len(members) != 0 {
					t.Fatalf("group %d's cumulative members = %+v, want none from a read with no order", i, members)
				}
			}
		})
	}
}
