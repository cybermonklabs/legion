package pmdoc

import (
	"encoding/json"
	"testing"
)

func TestAnOrderedListAtTheLargestStartKeepsItsItems(t *testing.T) {
	t.Parallel()
	tree, err := Parse("999999999. a\n1. b\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	reread, err := Parse(markdown)
	if err != nil {
		t.Fatalf("parse rendered list %q: %v", markdown, err)
	}
	if len(reread.Children) != 1 || reread.Children[0].Type != "ordered_list" || len(reread.Children[0].Children) != 2 {
		t.Fatalf("rendered %q; want it to read back as one ordered list of two items", markdown)
	}
	data, err := reread.Children[0].JSON()
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Attrs struct {
			Order int `json:"order"`
		} `json:"attrs"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	if list.Attrs.Order != 999_999_999 {
		t.Errorf("rendered %q; list start = %d, want 999999999", markdown, list.Attrs.Order)
	}
}
