package sidebyside_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// places answers the place of each id among the ids sorted, in the order they were made.
func places(ids []string) []int {
	sorted := slices.Sorted(slices.Values(ids))
	var at []int
	for _, id := range ids {
		at = append(at, slices.Index(sorted, id))
	}
	return at
}

func TestTheIDsTwoSidesMakeForOneLineSortAlike(t *testing.T) {
	t.Parallel()
	made := func(source *sidebyside.LineIDs, line, count int) []string {
		source.Start(line)
		var ids []string
		for range count {
			id, err := uuid.NewRandomFromReader(source)
			if err != nil {
				t.Fatal(err)
			}
			if id.Version() != 4 || id.Variant() != uuid.RFC4122 {
				t.Errorf("%s is no random UUID of RFC 4122", id)
			}
			ids = append(ids, id.String())
		}
		return ids
	}
	var base, head sidebyside.LineIDs
	made(&base, 1, 3)
	made(&head, 1, 8)
	left, right := made(&base, 2, 40), made(&head, 2, 40)
	if !slices.Equal(places(left), places(right)) {
		t.Errorf("one line's ids lie in the order %v on the base and %v on the head, want one order", places(left), places(right))
	}
	if slices.IsSorted(left) {
		t.Error("the ids sort as they were made, so an order by id that a head changes to one by time would not show")
	}
	for k := range left {
		if left[k] == right[k] {
			t.Errorf("both sides made the id %s, want ids of their own", left[k])
		}
	}
	if later := made(&base, 3, 40); slices.Equal(places(later), places(left)) {
		t.Error("the next line's ids lie in the same order, want one that follows from the line")
	}
}
