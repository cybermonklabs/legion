package main

import (
	"slices"
	"testing"
)

func TestCollectorKeepsItemsInPlaceAndInOrder(t *testing.T) {
	c := newCollector[int](2)
	if got := c.snapshot(); len(got) != 0 {
		t.Fatalf("an empty collector holds %v", got)
	}
	var want []int
	var first *int
	for i := range 2*collectorBlock + 3 {
		c.add(i)
		want = append(want, i)
		if first == nil {
			first = &c.blocks[0][0]
		}
	}
	if !slices.Equal(c.snapshot(), want) {
		t.Fatal("the snapshot does not hold the items in the order of their adds")
	}
	if first != &c.blocks[0][0] {
		t.Fatal("the first item moved: an add copied the items before it")
	}
}
