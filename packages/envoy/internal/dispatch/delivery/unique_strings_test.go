package delivery

import (
	"cmp"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/distinct"
)

func TestUniqueStringsAnswersAsTheScanDid(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(5041, 2026))
	sequences := 0
	for range 50 {
		pool := 1 + draw.IntN(5000)
		values := make([]string, draw.IntN(600))
		for i := range values {
			n := draw.IntN(pool)
			values[i] = [...]string{"v" + strconv.Itoa(n), "V" + strconv.Itoa(n), "v" + strconv.Itoa(n) + " ", "é" + strconv.Itoa(n), ""}[draw.IntN(5)]
		}
		kept := distinct.New()
		kept.Add(values...)
		if want := firstOccurrencesBySorting(values); !slices.Equal(kept.List(), want) {
			t.Fatalf("sequence %d of %d values keeps %d values, want the first occurrences in order (%d values)", sequences, len(values), len(kept.List()), len(want))
		}
		sequences++
	}
	// s2 comes again after s1, in a later message.
	sessions := []string{
		"fix: a change\n\nOmp-Session: s2\n",
		"fix: another change\n\nOmp-Session: s1\nOmp-Session: s2\n",
	}
	if got, want := sessionTrailers(sessions), []string{"s2", "s1"}; !slices.Equal(got, want) {
		t.Errorf("sessionTrailers keeps %v, want the first occurrence of each session, in order: %v", got, want)
	}
	// ATTR-2 comes again after ATTR-1, on the same line and in a later message. ATTR-3 and ATTR-7
	// are on subject lines, ATTR-5 is on a line that is not a trailer, ATTR-6 follows "dispatch:"
	// with no space or tab, and attr-4 is not a key, so commitTrailerKeys keeps none of them.
	commits := []string{
		"dispatch: ATTR-3\n\nDispatch: ATTR-2\n\tdIsPaTcH:\tATTR-1 attr-4 ATTR-2\nmentions ATTR-5\ndispatch://ATTR-6",
		"dispatch: ATTR-7\n\nDispatch: ATTR-10\nDispatch: ATTR-2",
	}
	if got, want := commitTrailerKeys(commits), []string{"ATTR-2", "ATTR-1", "ATTR-10"}; !slices.Equal(got, want) {
		t.Errorf("commitTrailerKeys keeps %v, want the first occurrence of each key that a trailer line below a subject names, in order: %v", got, want)
	}
	// In the other order ATTR-10 comes first, and ATTR-1 must still be kept although ATTR-10
	// starts with it.
	if got, want := commitTrailerKeys([]string{commits[1], commits[0]}), []string{"ATTR-10", "ATTR-2", "ATTR-1"}; !slices.Equal(got, want) {
		t.Errorf("commitTrailerKeys of the two commits in the other order keeps %v, want %v", got, want)
	}
	if commitTrailerKeys(nil) == nil || sessionTrailers(nil) == nil {
		t.Errorf("a reading that finds nothing answers nil, want an empty list: a nil stored input means it was never read")
	}
	t.Logf("%d deduplication sequences, one session trailer list and one commit list in both orders checked", sequences)
}

func firstOccurrencesBySorting(values []string) []string {
	indexes := make([]int, len(values))
	for i := range indexes {
		indexes[i] = i
	}
	slices.SortFunc(indexes, func(a, b int) int {
		return cmp.Or(cmp.Compare(values[a], values[b]), cmp.Compare(a, b))
	})
	indexes = slices.CompactFunc(indexes, func(a, b int) bool { return values[a] == values[b] })
	slices.Sort(indexes)
	want := make([]string, len(indexes))
	for i, index := range indexes {
		want[i] = values[index]
	}
	return want
}
