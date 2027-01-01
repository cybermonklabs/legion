//go:build testhooks

package graph_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func TestALensOnARemovedPartOrCommentBlockNamesItsLastRevision(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)

	comment := apitest.CreateThreadComment(t, rig.Handler, rig.Issue, map[string]any{"body": "The first remark.\n\nThe second remark."}, "alice")
	commentBlock := "dispatch://" + rig.Issue + "/comment/" + comment.ID + "#b-b2"
	onComment := rig.Invoke(commentBlock, "botec", "alice", nil)
	apitest.RequireEdit(t, "the edit of the comment that removes its second block",
		apitest.EditCommentAs(t, rig.Handler, comment.ID, "The first remark.\n", nil, nil))
	requireLensOnRemovedItemBlock(t, rig, onComment.Address, commentBlock, refs.ItemComment, comment.ID, "b2")

	ask := apitest.CreatePartAsk(t, rig.Handler, rig.Issue, "Which day do we ship?",
		map[string]string{"label": "Monday", "description": "Ship at the start of the week."},
		map[string]string{"label": "Tuesday", "description": "Ship once the review lands."})
	askPart := apitest.AskPartRef(rig.Issue, ask.ID, "b3")
	onAsk := rig.Invoke(askPart, "botec", "alice", nil)
	apitest.EditPartAskOptions(t, rig.Handler, ask.ID, "the edit of the ask that drops its second option",
		map[string]string{"label": "Monday", "description": "Ship at the start of the week."})
	requireLensOnRemovedItemBlock(t, rig, onAsk.Address, askPart, refs.ItemAsk, ask.ID, "b3")
}

func requireLensOnRemovedItemBlock(t *testing.T, rig testserver.ReasoningRig, lens, block string, kind refs.ItemKind, itemID, blockID string) {
	t.Helper()
	at, err := refs.ItemBlockAt(context.Background(), rig.Database.Pool, kind, itemID, blockID, 1)
	if err != nil {
		t.Fatalf("read block %s of %s %s: %v", blockID, kind, itemID, err)
	}
	removed := at.RemovedRevision
	if removed < 2 || removed != at.Current {
		t.Fatalf("block %s of %s %s was removed at revision %d and the item is at revision %d: the test's premise is that its edit removed it",
			blockID, kind, itemID, removed, at.Current)
	}
	held := removed - 1
	pinned := fmt.Sprintf("%s@v%d", block, held)

	state := testserver.StoredNodeOf(t, rig.Database, lens).State
	read := rig.Lenses(lens, "alice")
	on := testserver.LensOn(read)
	response := apitest.DispatchReferences(t, rig.Handler, lens, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/references?to=%s: status=%d body=%s", lens, response.Code, response.Body.String())
	}
	node := apitest.DecodeBody[model.GraphReferences](t, response).Node
	parent, parentVersion := "<nil>", "<nil>"
	if node.Parent != nil {
		parent = node.Parent.Ref
	}
	if node.ParentVersion != nil {
		parentVersion = fmt.Sprint(*node.ParentVersion)
	}
	fail := func(on string) {
		t.Helper()
		t.Errorf("the lens %s on %s reads on %s, parent %s at %s once revision %d removed the block, want it live on %s, with that block as its parent at revision %d",
			lens, block, on, parent, parentVersion, removed, pinned, held)
	}
	if state != graphstore.StateLive || on != pinned || read.Lens == nil || read.Lens.State != graphstore.StateLive ||
		node.Parent == nil || node.Parent.Ref != pinned || node.ParentVersion == nil || *node.ParentVersion != held {
		got := on
		if state != graphstore.StateLive {
			got += " while its row reads " + state
		}
		fail(got)
	}

	listing := rig.LensesResponse(pinned, "alice")
	if listing.Code != http.StatusOK {
		fail(fmt.Sprintf("nothing in GET /api/v1/lenses?on=%s, which answers %d %s", pinned, listing.Code, listing.Body.String()))
		return
	}
	onPinned := apitest.DecodeBody[graph.NodeLensesForTest](t, listing)
	listed := "nothing"
	for _, each := range onPinned.Lenses {
		if each.Address == lens {
			listed = testserver.LensOn(graph.NodeLensesForTest{Lens: &each})
		}
	}
	if onPinned.On.Address != pinned || listed != pinned {
		fail(fmt.Sprintf("%s in GET /api/v1/lenses?on=%s, which answers the node at %s", listed, pinned, onPinned.On.Address))
	}
}
