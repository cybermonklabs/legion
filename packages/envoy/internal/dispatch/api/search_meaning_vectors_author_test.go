package api

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// meaningVectorCopiedNodes is, for each window kind meaning_vectors copies (migration
// 20261212052520's sync, fill and repair: issue, document_block, comment_block, message_block and
// ask_part), the store kind and an example id of each node a reader's sight of one of its copies
// turns on: the owner's own node, which the arm's visibility test reads (refs.VisibleKind), and the
// node of a block the window covers, which the arm's block test reads (searchOwnWindowKind.blocksSeen).
// A document's block is keyed by its artifact's ref_key, an item's block by the item's window
// owner key, as the store keys them.
var meaningVectorCopiedNodes = map[string][][2]string{
	"issue":                       {{"issue", "OPEN-1"}},
	refs.DocumentWindowKind:       {{"artifact", "OPEN-1/artifact/notes"}, {refs.BlockNodeKind, "OPEN-1/artifact/notes#b1"}},
	refs.ItemComment.WindowKind(): {{string(refs.ItemComment), "c"}, {refs.ItemComment.BlockKind(), refs.ItemComment.WindowOwnerKey("c") + "#b1"}},
	refs.ItemMessage.WindowKind(): {{string(refs.ItemMessage), "m"}, {refs.ItemMessage.BlockKind(), refs.ItemMessage.WindowOwnerKey("m") + "#b1"}},
	refs.ItemAsk.WindowKind():     {{string(refs.ItemAsk), "k"}, {refs.ItemAsk.BlockKind(), refs.ItemAsk.WindowOwnerKey("k") + "#q"}},
}

// meaningVectorReservableNodes answers each node kind of meaningVectorCopiedNodes that admitted,
// the kinds the store takes a node reserved for its author of (graphstore.AuthorOnlyKinds), holds,
// as the graph addresses it (graphstore.AddressKind): a window over such a node could be one only
// some readers of its partition may see, which no partition's graph may hold.
func meaningVectorReservableNodes(admitted []string) []string {
	var reservable []string
	for window, nodes := range meaningVectorCopiedNodes {
		for _, node := range nodes {
			if addressed := graphstore.AddressKind(node[0], node[1]); slices.Contains(admitted, addressed) {
				reservable = append(reservable, window+": "+addressed)
			}
		}
	}
	slices.Sort(reservable)
	return reservable
}

// TestNoMeaningVectorKindCoversANodeReservedForItsAuthor holds the rule that keeps every window
// meaning_vectors copies readable by every reader of its partition: the store takes a node reserved
// for its author only of the kinds the read registry flags (refs' nodeKind.authorOnly, handed to
// graphstore.AdmitAuthorOnly): interaction, lens, lens_block, risk and constraint. No window of a
// searchable kind is owned by, or covers a block of, one of those: an ask's, a comment's and a
// message's blocks are their own kinds, and a document's block is a block, addressed as a
// lens_block only when its id names a lens, which a document's ref_key never does. So no window
// over a block only some readers may see is ever copied, and none is in a graph a reader walks;
// a reader's sight of a window's blocks is still tested per reader, inside the walk and the own-window
// legs (searchOwnWindowKind.blocksSeen). The control is the same check against a registry that also
// flags block, as a kind that let a document's block be reserved would: it names the windows that
// would then have to be read per reader rather than copied.
func TestNoMeaningVectorKindCoversANodeReservedForItsAuthor(t *testing.T) {
	t.Parallel()
	admitted := graphstore.AuthorOnlyKinds()
	for _, want := range []string{graphstore.KindInteraction, graphstore.KindLens, graphstore.KindLensBlock, graphstore.KindRisk, graphstore.KindConstraint} {
		if !slices.Contains(admitted, want) {
			t.Fatalf("the store admits %v as kinds reserved for their author, without %s: the registry read here is not the one the store holds", admitted, want)
		}
	}
	if reservable := meaningVectorReservableNodes(admitted); len(reservable) != 0 {
		t.Errorf("meaning_vectors copies windows whose sight turns on a node the store may reserve for its author: %v", reservable)
	}
	if reservable := meaningVectorReservableNodes(append(slices.Clone(admitted), refs.BlockNodeKind)); !slices.Contains(reservable, refs.DocumentWindowKind+": "+refs.BlockNodeKind) {
		t.Errorf("control: with block admitted as a kind reserved for its author the check names %v, without the document window", reservable)
	}
}
