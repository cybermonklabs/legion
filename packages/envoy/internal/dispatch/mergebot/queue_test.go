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
	entries, ends := mergebot.QueueOrder(groups)
	if want := []mergebot.QueueEntry{u0, a, c}; !slices.Equal(entries, want) || !slices.Equal(ends, []int{3, 2}) {
		t.Fatalf("queue order = %+v ends %v, want %+v ends [3 2]", entries, ends, want)
	}
}

// Entries with the same place keep the order of groups and entries. Twelve entries share place 2,
// six in each of two merge groups, ahead of one at place 1: past the 12 entries Go's sort orders by
// insertion, an unstable sort moves the twelve out of their stored order.
func TestQueueOrderKeepsTheGroupsOrderForTheSamePlace(t *testing.T) {
	t.Parallel()
	var first, second []mergebot.QueueEntry
	for n := 1; n <= 12; n++ {
		entry := mergebot.QueueEntry{Number: n, Head: fmt.Sprintf("h%d", n), Position: 2}
		if n <= 6 {
			first = append(first, entry)
		} else {
			second = append(second, entry)
		}
	}
	ahead := mergebot.QueueEntry{Number: 13, Head: "h13", Position: 1}
	groups := []mergebot.QueueGroup{
		{GroupSHA: "g1", Entries: first},
		{GroupSHA: "g2", Entries: second},
		{Entries: []mergebot.QueueEntry{ahead}},
	}
	entries, ends := mergebot.QueueOrder(groups)
	want := append(append([]mergebot.QueueEntry{ahead}, first...), second...)
	if !slices.Equal(entries, want) || !slices.Equal(ends, []int{7, 13, 1}) {
		t.Fatalf("queue order = %+v ends %v, want %+v ends [7 13 1]", entries, ends, want)
	}
}
