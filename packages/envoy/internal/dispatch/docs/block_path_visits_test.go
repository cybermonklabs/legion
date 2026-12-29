//go:build testhooks

package docs

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/reearth/ygo/crdt"
)

func TestBlockPathAnswersAResidentRoomFromItsReadWithoutWalkingItsTree(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	service, id := newResidentReadService(t, proseFixture100KiB(t))
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	settleCurrentGeneration(t, service, id)
	peer.sync()
	for _, moved := range []bool{false, true} {
		if moved {
			peer.send(func(tx *crdt.Transaction) {
				block := crdt.NewYXmlElement("paragraph")
				block.SetAttribute(tx, pmdoc.BlockIDAttr, "block-path-inserted")
				peer.fragment.InsertElement(tx, 0, block)
			})
			settleCurrentGeneration(t, service, id)
			peer.sync()
		}
		tree, err := treeOf(peer.doc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.Blocks(ctx, id); err != nil {
			t.Fatalf("moved=%t: prime the room's read through Blocks: %v", moved, err)
		}
		for _, shape := range []string{"top-level block", "table cell"} {
			target := blockPathTarget(t, tree, shape)
			want, err := pmdoc.BlockPathOf(tree, target.ID())
			if err != nil {
				t.Fatal(err)
			}
			if want.Path[0].Index < len(tree.Children)-5 || (shape == "table cell") != (want.Table != nil) {
				t.Fatalf("moved=%t: want a late %s, got path %+v", moved, shape, want)
			}
			builds, walks := service.ResidentReadBuildsForTest(), service.BlockPathWalksForTest()
			got, err := service.BlockPath(ctx, id, target.ID())
			if err != nil || !reflect.DeepEqual(got, modelBlockPath(want)) {
				t.Fatalf("moved=%t %s: BlockPath = %+v (%v), want %+v", moved, shape, got, err, want)
			}
			if built, walked := service.ResidentReadBuildsForTest()-builds, service.BlockPathWalksForTest()-walks; built != 0 || walked != 0 {
				t.Errorf("moved=%t %s: BlockPath built %d reads and walked the tree %d times, want 0 and 0: the room's read holds the path", moved, shape, built, walked)
			}
		}
	}
}

func blockPathTarget(t *testing.T, tree *pmdoc.Node, shape string) *pmdoc.Node {
	t.Helper()
	switch shape {
	case "top-level block":
		return tree.Children[len(tree.Children)-1]
	case "table cell":
		for i := len(tree.Children) - 1; i >= 0; i-- {
			if table := tree.Children[i]; table.Type == "table" {
				row := table.Children[len(table.Children)-1]
				return row.Children[len(row.Children)-1]
			}
		}
	}
	t.Fatalf("the fixture has no %s", shape)
	return nil
}
