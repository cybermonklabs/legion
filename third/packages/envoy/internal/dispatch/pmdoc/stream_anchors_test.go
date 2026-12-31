package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func randomMarkedDocument(random *rand.Rand, ids []string) *Node {
	text := func() *Node {
		var marks []string
		for _, id := range ids {
			if random.IntN(3) == 0 {
				marks = append(marks, id)
			}
		}
		return commentedText([]string{"Words", "Ä 😀", "one two", "x"}[random.IntN(4)], marks...)
	}
	id := func() Attrs {
		if random.IntN(4) == 0 {
			return Attrs{}
		}
		return Attrs{BlockID: Some(fmt.Sprintf("b%d", random.IntN(9)))}
	}
	paragraph := func() *Node {
		node := &Node{Type: "paragraph", Attrs: id()}
		for range random.IntN(4) {
			node.Children = append(node.Children, text())
			if random.IntN(4) == 0 {
				node.Children = append(node.Children, &Node{Type: "hardbreak"})
			}
		}
		return node
	}
	tree := &Node{Type: "doc"}
	for range 1 + random.IntN(5) {
		switch random.IntN(4) {
		case 0:
			tree.Children = append(tree.Children, &Node{Type: "hr", Attrs: id()})
		case 1:
			list := &Node{Type: "bullet_list", Attrs: id()}
			for range 1 + random.IntN(3) {
				list.Children = append(list.Children, &Node{Type: "list_item", Attrs: id(), Children: []*Node{paragraph(), paragraph()}})
			}
			tree.Children = append(tree.Children, list)
		default:
			tree.Children = append(tree.Children, paragraph())
		}
	}
	return tree
}

func TestTheStreamedPlacesOfMarksAreTheWholeTreesPlaces(t *testing.T) {
	t.Parallel()
	ids := []string{"one", "two", "three", "four"}
	keys := []MarkRef{{Type: "proofComment", ID: "absent"}, {Type: "proofSuggestion", ID: "one"}}
	for _, id := range ids {
		keys = append(keys, MarkRef{Type: "proofComment", ID: id})
	}
	random := rand.New(rand.NewPCG(7, 430))
	seen := map[string]int{}
	for number := range 400 {
		tree := randomMarkedDocument(random, ids)
		doc, fragment, live := writeLiveDocument(t, tree)
		whole, err := PlaceMarks(live, keys)
		if err != nil {
			t.Fatalf("document %d: PlaceMarks: %v", number, err)
		}
		held := []string{"b0", "b1", "not held", ""}
		var streamed MarkPlaces
		doc.Transact(func(txn *crdt.Transaction) { streamed, err = StreamMarkPlaces(txn, fragment, keys, held) })
		if err != nil {
			t.Fatalf("document %d: StreamMarkPlaces: %v", number, err)
		}
		if !reflect.DeepEqual(streamed.Found, whole.Found) {
			t.Fatalf("document %d: the stream finds %+v, want %+v", number, streamed.Found, whole.Found)
		}
		if !reflect.DeepEqual(streamed.Blocks, whole.Blocks) {
			t.Fatalf("document %d: the stream places the marks in %+v, want %+v", number, streamed.Blocks, whole.Blocks)
		}
		asked := map[string]struct{}{}
		for _, block := range whole.Blocks {
			held = append(held, block.ID)
			switch {
			case !block.InsideBlock:
				seen["outside every block"]++
			case block.ID != "" && !block.FirstHolder:
				seen["in a later holder of its id"]++
			case block.ID == "":
				seen["in blocks without an id"]++
			}
		}
		for _, id := range held {
			if _, stands := whole.IDs[id]; stands {
				asked[id] = struct{}{}
			}
		}
		if !reflect.DeepEqual(streamed.IDs, asked) {
			t.Fatalf("document %d: the stream answers the ids %v, want %v", number, streamed.IDs, asked)
		}
		for _, places := range whole.Found {
			if len(places) > 1 {
				seen["at more than one place"]++
			}
			if len(places[0].later) > 0 {
				seen["over more than one block"]++
			}
		}
	}
	for _, kind := range []string{"outside every block", "in a later holder of its id", "in blocks without an id", "at more than one place", "over more than one block"} {
		if seen[kind] == 0 {
			t.Errorf("no document holds a mark %s, so the comparison says nothing of one", kind)
		}
	}
}
