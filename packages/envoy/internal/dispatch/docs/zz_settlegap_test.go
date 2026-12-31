//go:build testhooks

package docs

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestZZASettlementBetweenTheRepairsReadAndItsLock gives a typed block its ID in the moment after the
// repair read the document without it and before the repair takes the document's lock.
func TestZZASettlementBetweenTheRepairsReadAndItsLock(t *testing.T) {
	ctx := t.Context()
	database, writer := activeMembershipService(t)
	holdRoomsResident(t, writer)
	rest := func() {
		t.Helper()
		cursors, idle := BlockIndexCursors{}, 0
		for ticks := 0; idle < 3; ticks++ {
			tick, err := writer.ReconcileBlockIndex(ctx, cursors, liveAheadDocuments{})
			if err != nil {
				t.Fatal(err)
			}
			cursors = tick.Cursor
			if idle++; tick.Documents+tick.ItemBlocks+tick.Windows+tick.Items+tick.Texts > 0 {
				idle = 0
			}
			if ticks > 500 {
				t.Fatal("SETTLE the index does not come to rest")
			}
		}
	}
	bare := func(markdown string) []*pmdoc.Node {
		tree, err := pmdoc.Parse(markdown)
		if err != nil {
			t.Fatal(err)
		}
		var clear func(*pmdoc.Node)
		clear = func(node *pmdoc.Node) {
			if node.Type != "text" && node.ID() != "" {
				node.SetID("")
			}
			for _, child := range node.Children {
				clear(child)
			}
		}
		for _, block := range tree.Children {
			clear(block)
		}
		return tree.Children
	}
	const last = "Last paragraph of the document, which a person types again.\n"
	const text = "First paragraph.\n\nSecond paragraph.\n\n" + last
	retype := func(tree *pmdoc.Node) { tree.Children = append(tree.Children[:len(tree.Children)-1], bare(last)...) }
	empty := func(at int) func(*pmdoc.Node) {
		return func(tree *pmdoc.Node) { tree.Children = slices.Insert(tree.Children, at, &pmdoc.Node{Type: "paragraph"}) }
	}
	both := func(changes ...func(*pmdoc.Node)) func(*pmdoc.Node) {
		return func(tree *pmdoc.Node) {
			for _, change := range changes {
				change(tree)
			}
		}
	}
	cases := []struct {
		name          string
		settled, open func(*pmdoc.Node)
	}{
		{"retyped beside an indexed empty paragraph", empty(1), retype},
		{"retyped beside two indexed empty paragraphs", both(empty(1), empty(3)), retype},
		{"retyped, no empty paragraph", nil, retype},
		{"an empty paragraph typed, none before", nil, empty(1)},
		{"an empty paragraph typed beside an indexed one", empty(1), empty(3)},
		{"an indexed empty paragraph typed again", empty(1), func(tree *pmdoc.Node) { tree.Children[1] = &pmdoc.Node{Type: "paragraph"} }},
	}
	differs := func(got, want map[string]raceWindow) (list []string) {
		for suffix, w := range want {
			if g, held := got[suffix]; !held || g != w {
				list = append(list, fmt.Sprintf("%s held %t, covers %q instead of %q", suffix, held, g.covers, w.covers))
			}
		}
		for suffix := range got {
			if _, held := want[suffix]; !held {
				list = append(list, "left over "+suffix)
			}
		}
		slices.Sort(list)
		return list
	}
	failed := 0
	for c, test := range cases {
		for _, where := range []string{"in the gap", "in the gap, with the ordinary pass", "after the repair"} {
			name := test.name + ", settled " + where
			slug := fmt.Sprintf("settle-gap-%d-%d", c, len(where))
			id := writeIndexedDocument(t, database, writer, slug, text)
			settle(t, database, id)
			peer := newRoomPeer(t, writer, id, 1, reuseAlice, nil)
			change := func(edit func(*pmdoc.Node)) {
				t.Helper()
				tree, err := treeOf(peer.doc)
				if err != nil {
					t.Fatal(err)
				}
				edit(tree)
				var updateErr error
				peer.send(func(txn *crdt.Transaction) { updateErr = pmdoc.Update(txn, peer.fragment, tree) })
				if updateErr != nil {
					t.Fatal(updateErr)
				}
				waitForLandedAppends(t, writer, id)
			}
			pending := func() (is bool) {
				if err := database.Pool.QueryRow(ctx, `select exists (select from doc_settlements_pending where artifact_id = $1)`, id).Scan(&is); err != nil {
					t.Fatal(err)
				}
				return is
			}
			lacking := func() int {
				tree, err := StoredTreeForTest(ctx, database, id)
				if err != nil {
					t.Fatal(err)
				}
				return pmdoc.BlockIDRepairCount(tree)
			}
			if test.settled != nil {
				change(test.settled)
				settleCurrentGeneration(t, writer, id)
			}
			rest()
			if pending() || lacking() != 0 {
				t.Fatalf("SETTLE %s: before the open edit a settlement is pending %t and %d blocks lack an ID", name, pending(), lacking())
			}
			change(test.open)
			if !pending() || lacking() == 0 {
				t.Fatalf("SETTLE %s: after the open edit a settlement is pending %t and %d blocks lack an ID: this case proves nothing", name, pending(), lacking())
			}
			membershipExec(t, database, `update embeddings set covers = array['obsolete'] where kind = 'document_block' and split_part(id, '#', 1) = $1`, id)
			membershipExec(t, database, `update embedding_queue set covers = array['obsolete'] where kind = 'document_block' and split_part(id, '#', 1) = $1`, id)
			membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, id)
			reader := blockIndexProcess(t, database, "settle-gap-reader-"+slug)
			calls := 0
			gapHook = func(got string) {
				if calls++; calls > 1 || got != id || where == "after the repair" {
					return
				}
				settleCurrentGeneration(t, writer, id)
				if pending() || lacking() != 0 {
					t.Fatalf("SETTLE %s: the settlement in the gap left it pending %t with %d blocks without an ID", name, pending(), lacking())
				}
				if strings.HasSuffix(where, "ordinary pass") {
					rest()
				}
			}
			settled, err := reader.repairWindowOwner(ctx, "document", id)
			gapHook = nil
			if calls == 0 {
				t.Fatalf("SETTLE %s: the hook did not run", name)
			}
			reason, owed := membershipReasons(t, database)[id]
			verdict := fmt.Sprintf("first try: settled %t, listed %t with reason %q, error %v", settled, owed, reason, err)
			if where == "after the repair" {
				settleCurrentGeneration(t, writer, id)
			}
			for turn := 0; owed && reason == "" && turn < 3; turn++ {
				rest()
				settled, err = reader.repairWindowOwner(ctx, "document", id)
				reason, owed = membershipReasons(t, database)[id]
				verdict += fmt.Sprintf("; try %d: settled %t, reason %q", turn+2, settled, reason)
			}
			got := raceWindows(t, database, id)
			lost, _ := twentyLostText(text, twentyWindows(t, database, id))
			membershipExec(t, database, `delete from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1`, id)
			membershipExec(t, database, `delete from embedding_queue where kind = 'document_block' and split_part(id, '#', 1) = $1`, id)
			if windowed, err := writer.windowDocument(ctx, id); err != nil || !windowed {
				t.Fatalf("SETTLE the fresh windows of %s: %t, %v", id, windowed, err)
			}
			list := differs(got, raceWindows(t, database, id))
			if owed || len(list) != 0 || len(lost) != 0 {
				failed++
				t.Errorf("SETTLE WRONG %s: %s; still listed %t; lost %q; windows: %.300s", name, verdict, owed, lost, strings.Join(list, ", "))
			} else {
				t.Logf("SETTLE right %s: %s", name, verdict)
			}
		}
	}
	t.Logf("SETTLE %d of %d cases wrong", failed, 3*len(cases))
}
