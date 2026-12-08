package mergebot_test

import (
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
	appended := append(got[0], extra)
	if !slices.Equal(appended, []mergebot.QueueEntry{one, extra}) {
		t.Fatalf("appended prefix = %+v, want #1 then #99", appended)
	}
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
