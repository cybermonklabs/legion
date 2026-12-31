package pmdoc

import (
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func anchorSplitsOf(tree *Node) map[MarkRef]bool {
	splits := map[MarkRef]bool{}
	for _, mark := range ListMarks(tree) {
		if AnchorMark(mark.Type) {
			splits[mark.MarkRef] = mark.Split
		}
	}
	return splits
}

func anchorBytesOf(tree *Node) int {
	seen, bytes := map[MarkRef]bool{}, 0
	Walk(tree, func(node *Node) bool {
		for _, mark := range node.Marks {
			ref := MarkRef{Type: mark.Type, ID: mark.Attrs.ID().Value()}
			if !AnchorMark(mark.Type) || seen[ref] {
				continue
			}
			seen[ref] = true
			for value := range mark.Strings() {
				bytes += len(value)
			}
		}
		return true
	})
	return bytes
}

func TestTheMarksOfASparseDocumentAreTheWholeTreesMarks(t *testing.T) {
	t.Parallel()
	ids := []string{"one", "two", "three", "four"}
	random := rand.New(rand.NewPCG(11, 7430))
	seen := map[string]int{}
	for number := range 400 {
		tree := randomMarkedDocument(random, ids)
		Walk(tree, func(node *Node) bool {
			if node.Type == "text" && random.IntN(5) == 0 {
				author := []string{"alice", "bartholomew"}[random.IntN(2)]
				node.Marks = append(node.Marks, Mark{Type: "dispatchAsk", Attrs: decodeMarkAttrs("dispatchAsk", map[string]any{"by": author}, false)})
				seen["without an id"]++
			}
			return true
		})
		doc, fragment, live := writeLiveDocument(t, tree)
		var census BlockIDCensus
		var bounds []Range
		var err error
		doc.Transact(func(txn *crdt.Transaction) {
			finder := NewLiveFinder(txn, fragment)
			if census, err = finder.BlockIDCensus(); err == nil {
				bounds, err = finder.BlockBounds(nil)
			}
		})
		if err != nil {
			t.Fatalf("document %d: read its census: %v", number, err)
		}
		sparse, err := NewSparseDocument(bounds)
		if err != nil {
			t.Fatalf("document %d: NewSparseDocument: %v", number, err)
		}
		requireAnchorSplits := func(what string, got *SparseDocument, want *Node) {
			t.Helper()
			if bytes, whole := got.AnchorMarkBytes(census), anchorBytesOf(want); bytes != whole {
				t.Fatalf("document %d, %s: the sparse document's marks hold %d bytes, want %d", number, what, bytes, whole)
			}
			splits, whole := got.AnchorMarkSplits(census), anchorSplitsOf(want)
			if len(splits) == 0 && len(whole) == 0 {
				return
			}
			if !reflect.DeepEqual(splits, whole) {
				t.Fatalf("document %d, %s: the sparse document's marks are %v, want %v", number, what, splits, whole)
			}
			for _, split := range whole {
				if split {
					seen["split"]++
				} else {
					seen["in one piece"]++
				}
			}
		}
		requireAnchorSplits("unread", sparse, live)

		touched := random.IntN(len(live.Children))
		if err := sparse.Fill(touched, live.Children[touched]); err != nil {
			t.Fatalf("document %d: Fill: %v", number, err)
		}
		requireAnchorSplits("with a block read", sparse, live)

		rest := &Node{Type: "doc"}
		left := sparse.derived(&Node{Type: "doc"})
		for index, block := range live.Children {
			if index != touched {
				rest.Children = append(rest.Children, block)
				left.doc.Children = append(left.doc.Children, sparse.doc.Children[index])
			}
		}
		requireAnchorSplits("without the block", left, rest)

		written := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "new words"}}}
		rest.Children, left.doc.Children = append([]*Node{written}, rest.Children...), append([]*Node{written}, left.doc.Children...)
		if len(rest.Children) > 2 {
			last := len(rest.Children) - 1
			rest.Children[0], rest.Children[last] = rest.Children[last], rest.Children[0]
			left.doc.Children[0], left.doc.Children[last] = left.doc.Children[last], left.doc.Children[0]
		}
		requireAnchorSplits("with the blocks in another order", left, rest)

		var keys []MarkRef
		for ref, split := range anchorSplitsOf(live) {
			if _, stands := anchorSplitsOf(rest)[ref]; !stands && !split {
				keys = append(keys, ref)
			}
		}
		places, err := sparse.PlaceReadMarks(census, keys)
		if err != nil {
			t.Fatalf("document %d: PlaceReadMarks: %v", number, err)
		}
		want, err := PlaceMarks(live, keys)
		if err != nil {
			t.Fatalf("document %d: PlaceMarks: %v", number, err)
		}
		if !reflect.DeepEqual(places.Found, want.Found) || !reflect.DeepEqual(places.Blocks, want.Blocks) {
			t.Fatalf("document %d: the removed marks stand in %+v (%+v), want %+v (%+v)", number, places.Found, places.Blocks, want.Found, want.Blocks)
		}
		for _, block := range want.Blocks {
			seen["removed"]++
			if block.ID != "" && !block.FirstHolder {
				seen["removed from a later holder of its id"]++
			}
		}
		for _, id := range []string{"b0", "b1", "not held", ""} {
			held := false
			walkBlockIDs(rest, func(other string) bool {
				held = held || other == id
				return !held
			})
			if got := left.HoldsBlockID(census, id); got != held {
				t.Fatalf("document %d: HoldsBlockID(%q) = %v, want %v", number, id, got, held)
			}
		}
	}
	for _, kind := range []string{"split", "in one piece", "removed", "removed from a later holder of its id", "without an id"} {
		if seen[kind] == 0 {
			t.Errorf("no document holds a mark %s, so the comparison says nothing of one", kind)
		}
	}
}
