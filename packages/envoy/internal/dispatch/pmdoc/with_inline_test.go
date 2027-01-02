package pmdoc

import (
	"errors"
	"testing"
)

func TestWithInlineReplacesTheWordsOfOneTextblock(t *testing.T) {
	t.Parallel()
	stored := "* one\n* two **bold** words\n* three\n"
	tree, err := Parse(stored)
	if err != nil {
		t.Fatal(err)
	}
	list := tree.Children[0]
	const secondItem = 10
	changed, err := WithInline(list, secondItem, Range{From: 4, To: 9}, []*Node{{Type: "text", Text: "plain "}})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, want string
		block      *Node
	}{
		{"the changed list", "* one\n* two plain words\n* three\n", changed},
		{"the stored list", stored, list},
	} {
		if got, err := Render(&Node{Type: "doc", Children: []*Node{test.block}}); err != nil || got != test.want {
			t.Errorf("%s is %q (%v), want %q", test.name, got, err, test.want)
		}
	}
	if changed.Children[0] != list.Children[0] || changed.Children[2] != list.Children[2] {
		t.Error("the items that stay are not those of the stored list")
	}
	if _, err := WithInline(list, 1000, Range{}, nil); !errors.Is(err, ErrTargetNotFound) {
		t.Errorf("a place outside the block answers %v, want %v", err, ErrTargetNotFound)
	}
}
