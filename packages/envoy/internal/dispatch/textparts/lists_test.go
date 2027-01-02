package textparts_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

func TestOpeningsAreLinesAfterAnEmptyOne(t *testing.T) {
	t.Parallel()
	const text = "\na\nb\n\n  c\n\nd\n \t\n\ne"
	if got, want := textparts.Openings(text), []int{1, 11, 17}; !slices.Equal(got, want) {
		t.Errorf("Openings = %v, want %v", got, want)
	}
	if got, want := textparts.Lines(text), []int{1, 3, 6, 11, 17}; !slices.Equal(got, want) {
		t.Errorf("Lines = %v, want %v", got, want)
	}
}

func TestBesideItemSeesTheListsAroundAList(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, before, after string
		want                bool
	}{
		{"nothing", "", "", false},
		{"paragraphs", "a\n\n", "\n\nb\n", false},
		{"an item before", "a\n\n- b\n\n", "", true},
		{"an item with two paragraphs before", "1. b\n\n   c\n\n", "", true},
		{"an item before a paragraph", "- b\n\na\n\n", "", false},
		{"an item after", "", "\n\n2) b\n", true},
		{"an item after a paragraph", "", "\n\na\n\n- b\n", false},
	} {
		if got := textparts.BesideItem(test.before, test.after); got != test.want {
			t.Errorf("%s: BesideItem = %t, want %t", test.name, got, test.want)
		}
	}
}

func TestSameReachNeedsTheSameFootnotesAndNoLink(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		one, other string
		want       bool
	}{
		{"* a\n", "- a\n", true},
		{"[^n]: __a__\n", "[^n]: **a**\n", true},
		{"[^p|q]: a\n", "[^p\\|q]: a\n", false},
		{"> [^n]: a\n", "> [^n]: a\n", false},
		{"[a]: /x\n", "a\n", false},
		{"```\na\n", "```\na\n```\n", false},
	} {
		if got := textparts.SameReach(test.one, test.other); got != test.want {
			t.Errorf("SameReach(%q, %q) = %t, want %t", test.one, test.other, got, test.want)
		}
	}
}
