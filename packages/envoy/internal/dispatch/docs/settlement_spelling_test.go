package docs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A settlement's spelling repair is computed, checked and written in one transaction of the room's
// document (settlement.repairSpelling): a second update log the test opens on the
// room's document records the updates in commit order, and the hooks afterSettleStateRead and
// afterSettleRepairChecked let a peer's update land after the state vector is read and inside the
// transaction. Unless a row says otherwise, the history's clock estimate passes the decode cap and
// its bound stays within it, so the bound is computed.
func TestASettlementRepairIsCheckedOnTheUpdateItApplies(t *testing.T) {
	// Not parallel: most rows hold a history of a million structs (nearCapHistory).
	// peerParagraph adds a paragraph of text with a block id of its own, as a browser's editor adds
	// one.
	peerParagraph := func(text string) func(*pmdoc.Node) *pmdoc.Node {
		return func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}})
			pmdoc.EnsureBlockIDs(tree)
			return tree
		}
	}
	// open opens artifactID's room and an update log on its document, closed when the row ends.
	open := func(t *testing.T, service *Service, artifactID string) (*crdt.Doc, *crdt.UpdateLog) {
		t.Helper()
		liveTree(t, service, artifactID)
		room := service.srv.GetDoc(artifactID)
		if room == nil {
			t.Fatal("document room is not resident")
		}
		log := room.OpenUpdateLog()
		t.Cleanup(log.Close)
		return room, log
	}
	// requireOneRepair fails unless the log holds exactly one update, the settlement's, written by
	// the room's own client, the room's state vector holds no client but the history's and the
	// room's, and the stored history decodes.
	requireOneRepair := func(t *testing.T, service *Service, artifactID string, room *crdt.Doc, log *crdt.UpdateLog) {
		t.Helper()
		_, updates := log.Drain()
		if len(updates) != 1 {
			t.Fatalf("the room committed %d updates during the settlement, want its one repair", len(updates))
		}
		if client := updateClient(t, updates[0].Update); client != room.ClientID() {
			t.Fatalf("the repair is written by client %d, want the room's own %d", client, room.ClientID())
		}
		for client := range room.StateVector() {
			if client != 7 && client != room.ClientID() {
				t.Fatalf("the room's state vector holds client %d, neither the history's nor the room's own", client)
			}
		}
		waitForLandedAppends(t, service, artifactID)
		var stored bool
		if err := service.store.Pool.QueryRow(context.Background(), `select exists(select 1 from doc_updates where artifact_id = $1 and update = $2)`, artifactID, updates[0].Update).Scan(&stored); err != nil || !stored {
			t.Fatalf("a stored update row holds the repair = %v, %v", stored, err)
		}
		if holdsHTML(liveTree(t, service, artifactID), "~~~") {
			t.Fatal("the room still holds the HTML value, want it repaired")
		}
		nearCapStoredTree(t, service, artifactID)
	}

	t.Run("no peer", func(t *testing.T) {
		service, artifactID, _ := roundTripService(t)
		deletedText(t, service, artifactID)
		room, log := open(t, service, artifactID)
		bounds := service.spellingRepairs.bounds.Load()
		settleBrowserWrite(t, service, artifactID)
		if service.spellingRepairs.bounds.Load() == bounds {
			t.Fatal("the settlement computed no bound, want the estimate past the cap")
		}
		requireOneRepair(t, service, artifactID, room, log)
	})

	t.Run("no peer, the room having authored an item", func(t *testing.T) {
		service, artifactID, _ := roundTripService(t)
		deletedText(t, service, artifactID)
		liveTree(t, service, artifactID)
		editLiveTree(t, service, artifactID, peerParagraph("Server."))
		waitForLandedAppends(t, service, artifactID)
		room, log := open(t, service, artifactID)
		if room.StateVector().Clock(room.ClientID()) == 0 {
			t.Fatal("the room's own client holds no item, want the server's write through the room")
		}
		settleBrowserWrite(t, service, artifactID)
		requireOneRepair(t, service, artifactID, room, log)
	})

	t.Run("a peer during the transaction", func(t *testing.T) {
		service, artifactID, _ := roundTripService(t)
		deletedText(t, service, artifactID)
		room, log := open(t, service, artifactID)
		_, update := peerEdit(t, room, peerParagraph("Peer."))
		applied := make(chan error, 1)
		fired := false
		service.afterSettleRepairChecked = func(name string) {
			if name != artifactID || fired {
				return
			}
			fired = true
			started := make(chan struct{})
			go func() {
				close(started)
				_, _, err := crdt.ApplyUpdateV1Held(room, update, "peer")
				applied <- err
			}()
			<-started
		}
		settleBrowserWrite(t, service, artifactID)
		service.afterSettleRepairChecked = nil
		if err := <-applied; err != nil {
			t.Fatalf("apply the peer's update: %v", err)
		}
		_, updates := log.Drain()
		if len(updates) != 2 || updates[0].Origin == "peer" || updates[1].Origin != "peer" {
			origins := make([]any, len(updates))
			for index, logged := range updates {
				origins[index] = logged.Origin
			}
			t.Fatalf("the room committed updates of origins %v, want the repair and then the peer's", origins)
		}
		waitForLandedAppends(t, service, artifactID)
		tree := liveTree(t, service, artifactID)
		if holdsHTML(tree, "~~~") || tree.Children[len(tree.Children)-1].Children[0].Text != "Peer." {
			got, _ := tree.JSON()
			t.Fatalf("the room holds %s, want the repair and the peer's paragraph", got)
		}
		nearCapStoredTree(t, service, artifactID)
	})

	t.Run("a peer after the state vector is read, below the threshold", func(t *testing.T) {
		service, artifactID, _ := roundTripService(t)
		storeTrees(t, service, artifactID, htmlBeforeAParagraph())
		room, log := open(t, service, artifactID)
		_, update := peerEdit(t, room, peerParagraph("Peer."))
		fired := false
		service.afterSettleStateRead = func(name string) {
			if name != artifactID || fired {
				return
			}
			fired = true
			if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
				t.Errorf("apply the peer's update: %v", err)
			}
		}
		rounds, bounds := service.spellingRepairs.rounds.Load(), service.spellingRepairs.bounds.Load()
		settleBrowserWrite(t, service, artifactID)
		service.afterSettleStateRead = nil
		if got := service.spellingRepairs.rounds.Load() - rounds; got != 2 {
			t.Fatalf("the settlement ran %d spelling rounds, want 2: one that found the peer's commit, one that wrote", got)
		}
		if service.spellingRepairs.bounds.Load() != bounds {
			t.Fatal("the settlement computed a bound for an estimate within the cap")
		}
		_, updates := log.Drain()
		if len(updates) != 2 || updates[0].Origin != "peer" || updates[1].Origin == "peer" {
			t.Fatalf("the room committed %d updates, want the peer's and then the repair", len(updates))
		}
		waitForLandedAppends(t, service, artifactID)
		tree := liveTree(t, service, artifactID)
		if holdsHTML(tree, "~~~") || tree.Children[len(tree.Children)-1].Children[0].Text != "Peer." {
			got, _ := tree.JSON()
			t.Fatalf("the room holds %s, want the peer's paragraph and the repair", got)
		}
		nearCapStoredTree(t, service, artifactID)
	})

	t.Run("a delete-only peer update near the cap", func(t *testing.T) {
		service, artifactID, logs := roundTripService(t)
		nearCapHistory(t, service, artifactID, func(last *pmdoc.Node) int { return repairOverhead(t, last) })
		room, log := open(t, service, artifactID)
		// The peer deletes a character inside the padding's last run, splitting it into three
		// structs while carrying none of its own.
		_, update := peerEdit(t, room, func(tree *pmdoc.Node) *pmdoc.Node {
			padding := tree.Children[nearCapHTML+1].Children[0]
			padding.Text = padding.Text[:len(padding.Text)/2] + padding.Text[len(padding.Text)/2+1:]
			return tree
		})
		if ids, err := crdt.ContentIDsFromUpdateV1(update); err != nil || !ids.Inserts.IsEmpty() {
			t.Fatalf("the peer's update inserts %v, %v, want a delete alone", ids.Inserts, err)
		}
		fired := false
		service.afterSettleStateRead = func(name string) {
			if name != artifactID || fired {
				return
			}
			fired = true
			if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
				t.Errorf("apply the peer's update: %v", err)
			}
		}
		rounds, bounds := service.spellingRepairs.rounds.Load(), service.spellingRepairs.bounds.Load()
		settleBrowserWrite(t, service, artifactID)
		service.afterSettleStateRead = nil
		if got := service.spellingRepairs.rounds.Load() - rounds; got != 2 {
			t.Fatalf("the settlement ran %d spelling rounds, want 2", got)
		}
		if got := service.spellingRepairs.bounds.Load() - bounds; got != 1 {
			t.Fatalf("the settlement computed %d bounds, want the second round's", got)
		}
		if _, updates := log.Drain(); len(updates) != 1 || updates[0].Origin != "peer" {
			t.Fatalf("the room committed %d updates, want the peer's alone", len(updates))
		}
		// A settlement that wrote nothing while the room moved yields to the one the peer's update
		// armed (commitVersion); that one's base holds the split from its first round.
		rounds, bounds = service.spellingRepairs.rounds.Load(), service.spellingRepairs.bounds.Load()
		settleBrowserWrite(t, service, artifactID)
		if got := service.spellingRepairs.rounds.Load() - rounds; got != 1 || service.spellingRepairs.bounds.Load()-bounds != 1 {
			t.Fatalf("the armed settlement ran %d spelling rounds and computed %d bounds, want one of each", got, service.spellingRepairs.bounds.Load()-bounds)
		}
		if _, updates := log.Drain(); len(updates) != 0 {
			t.Fatalf("the armed settlement committed %d updates, want the repair skipped", len(updates))
		}
		requireCapped(t, service, artifactID, logs)
	})

	t.Run("an untouched run the live encoding keeps apart", func(t *testing.T) {
		service, artifactID, logs := roundTripService(t)
		// The room holds as many structs past a replay of its state as the repair's bound adds, so
		// it decodes, a replay with the repair fits, and the room with the repair does not.
		typed, overhead := 0, 0
		nearCapHistory(t, service, artifactID, func(last *pmdoc.Node) int {
			overhead = repairOverhead(t, last)
			typed = overhead
			return overhead + overhead/4
		})
		room, log := open(t, service, artifactID)
		typeOneCharacterAtATime(t, room, typed)
		waitForLandedAppends(t, service, artifactID)
		replay := newDocumentCopy()
		if err := crdt.ApplyUpdateV1(replay, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
			t.Fatal(err)
		}
		if live, replayed := room.StructCount(), replay.StructCount(); replayed+overhead > maxUpdateItems || live+overhead <= maxUpdateItems {
			t.Fatalf("the room holds %d structs and a replay of it %d, with %d for the repair, want only the room's past the cap of %d", live, replayed, overhead, maxUpdateItems)
		}
		replay = nil
		log.Drain()
		settleBrowserWrite(t, service, artifactID)
		if _, updates := log.Drain(); len(updates) != 0 {
			t.Fatalf("the room committed %d updates, want the repair skipped", len(updates))
		}
		requireCapped(t, service, artifactID, logs)
	})

	t.Run("a repair whose structs outnumber the places it inserts at", func(t *testing.T) {
		service, artifactID, _ := roundTripService(t)
		// An HTML value alone in its paragraph is repaired by a new text node and its text: two
		// structs at one place, or at none where the node opens its paragraph. The room the history
		// leaves is one short of what a count of the repair's structs as places adds, and a count of
		// its places adds less.
		var alone []*pmdoc.Node
		for range nearCapHTML {
			alone = append(alone, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{htmlNode("~~~")}})
		}
		nearCapHistory(t, service, artifactID, func(last *pmdoc.Node) int { return structCountRoom(t, last) - 1 }, alone...)
		room, log := open(t, service, artifactID)
		bounds := service.spellingRepairs.bounds.Load()
		settleBrowserWrite(t, service, artifactID)
		if service.spellingRepairs.bounds.Load() == bounds {
			t.Fatal("the settlement computed no bound, want the estimate past the cap")
		}
		requireOneRepair(t, service, artifactID, room, log)
		if structs := room.StructCount(); structs > maxUpdateItems {
			t.Fatalf("the room holds %d structs after the repair, past the cap of %d", structs, maxUpdateItems)
		}
	})

	t.Run("a room whose own encoding passes the cap", func(t *testing.T) {
		service, artifactID, logs := roundTripService(t)
		// The room types twice the room the history leaves, one struct a character, which a replay
		// of its state joins into one.
		const left = 64
		nearCapHistory(t, service, artifactID, func(*pmdoc.Node) int { return left })
		room, log := open(t, service, artifactID)
		typeOneCharacterAtATime(t, room, 2*left)
		waitForLandedAppends(t, service, artifactID)
		if structs := room.StructCount(); structs <= maxUpdateItems {
			t.Fatalf("the room holds %d structs, want past the cap of %d", structs, maxUpdateItems)
		}
		log.Drain()
		settleBrowserWrite(t, service, artifactID)
		if _, updates := log.Drain(); len(updates) != 0 {
			t.Fatalf("the room committed %d updates, want the repair skipped", len(updates))
		}
		// The history holds each typed character as the update that typed it, and so passes the
		// cap as the room does: it is not decoded.
		requireCappedVersion(t, service, artifactID, logs)
	})

	t.Run("a parked peer update near the cap", func(t *testing.T) {
		service, artifactID, logs := roundTripService(t)
		// The room holds as many parked structs as the history leaves room for, less one for the
		// skip struct its encoding writes before them: the encoding is at the cap, and the clocks
		// alone are within it by more than the repair replaces.
		const parked = 512
		nearCapHistory(t, service, artifactID, func(*pmdoc.Node) int { return parked + 1 })
		room, log := open(t, service, artifactID)
		parkPeerCharacters(t, room, parked)
		if items := room.PendingStats().Items; items != parked {
			t.Fatalf("the room holds %d parked structs, want %d", items, parked)
		}
		var clocks uint64
		for _, clock := range room.StateVector() {
			clocks += clock
		}
		if clocks+2*parked <= maxUpdateItems || clocks+256 > maxUpdateItems {
			t.Fatalf("the room's clocks sum to %d, want within the cap by 256 and past it with twice %d parked structs", clocks, parked)
		}
		log.Drain()
		settleBrowserWrite(t, service, artifactID)
		if _, updates := log.Drain(); len(updates) != 0 {
			t.Fatalf("the room committed %d updates, want the repair skipped", len(updates))
		}
		if err := crdt.ApplyUpdateV1(newDocumentCopy(), crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
			t.Fatalf("the room's encoding does not decode: %v", err)
		}
		requireCapped(t, service, artifactID, logs)
	})
}

// requireCapped fails unless the settlement skipped its repair at the decode cap
// (requireCappedVersion) and the stored history decodes.
func requireCapped(t *testing.T, service *Service, artifactID string, logs interface{ String() string }) {
	t.Helper()
	requireCappedVersion(t, service, artifactID, logs)
	nearCapStoredTree(t, service, artifactID)
}

// requireCappedVersion fails unless the settlement skipped its repair at the decode cap: it logged
// each HTML value with cause=decode-cap path=settlement, the room keeps the HTML values, and the
// version is the room's tree's spelling within the byte bound (settlementSpelling).
func requireCappedVersion(t *testing.T, service *Service, artifactID string, logs interface{ String() string }) {
	t.Helper()
	lines := linesHolding(linesHolding(logs.String(), roundTripLossLine), "path=settlement ")
	if got := strings.Count(linesHolding(lines, "cause=decode-cap"), roundTripLossLine); got != nearCapHTML {
		t.Fatalf("%d decode-cap lines with path=settlement, want %d:\n%s", got, nearCapHTML, lines)
	}
	waitForLandedAppends(t, service, artifactID)
	room := liveTree(t, service, artifactID)
	if !holdsHTML(room, "~~~") {
		t.Fatal("the room lost its HTML values, want the repair skipped")
	}
	want, err := settlementSpelling(pmdoc.StripAnchorMarks(room))
	if err != nil {
		t.Fatal(err)
	}
	if stored := latestVersionMarkdown(t, service, artifactID); stored != want.Markdown {
		t.Fatalf("the settlement versions %d bytes, want the room's spelling within the bound, %d", len(stored), len(want.Markdown))
	}
}

// repairOverhead is what the bound of a repair of last adds to the structs of the state it is
// written on (repairBound), measured on a document holding last alone: the repair's diff is the
// same on any state holding last.
func repairOverhead(t *testing.T, last *pmdoc.Node) int {
	t.Helper()
	small := crdt.New()
	writeTreeInto(t, small, last)
	spelling, err := settlementSpelling(last)
	if err != nil {
		t.Fatal(err)
	}
	overhead, err := repairBound(crdt.EncodeStateAsUpdateV1(small, nil), 0, spelling.Tree)
	if err != nil {
		t.Fatal(err)
	}
	return int(overhead)
}

// structCountRoom is what a count of the structs of the repair of last as the places it inserts at
// adds to the structs of the state it is written on: two for each struct of the repair's update and
// two for each range it deletes, measured on a document holding last alone.
func structCountRoom(t *testing.T, last *pmdoc.Node) int {
	t.Helper()
	small := crdt.New()
	writeTreeInto(t, small, last)
	spelling, err := settlementSpelling(last)
	if err != nil {
		t.Fatal(err)
	}
	var update []byte
	stop := small.OnUpdate(func(written []byte, _ any) { update = slices.Clone(written) })
	writeTreeInto(t, small, spelling.Tree)
	stop()
	decoder := encoding.NewDecoder(update)
	if clients, err := decoder.ReadVarUint(); err != nil || clients != 1 {
		t.Fatalf("the repair's update names %d clients, %v, want one", clients, err)
	}
	structs, err := decoder.ReadVarUint()
	if err != nil {
		t.Fatal(err)
	}
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		t.Fatal(err)
	}
	deleted := 0
	for _, client := range ids.Deletes.Clients() {
		deleted += len(ids.Deletes.Ranges(client))
	}
	return 2*int(structs) + 2*deleted
}

// typeOneCharacterAtATime types count characters into a new paragraph at the end of room, one per
// update from a peer, so the room keeps one struct per character, where a replay of its state joins
// them into one.
func typeOneCharacterAtATime(t *testing.T, room *crdt.Doc, count int) {
	t.Helper()
	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatal(err)
	}
	tree, err := treeOf(peer)
	if err != nil {
		t.Fatal(err)
	}
	typedNode := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text"}}}
	tree.Children = append(tree.Children, typedNode)
	var updates [][]byte
	stop := peer.OnUpdate(func(update []byte, _ any) { updates = append(updates, slices.Clone(update)) })
	defer stop()
	for index := range count {
		typedNode.Children[0].Text += string(rune('a' + index%26))
		pmdoc.EnsureBlockIDs(tree)
		writeTreeInto(t, peer, tree)
		for _, update := range updates {
			if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
				t.Fatalf("apply typed character %d: %v", index, err)
			}
		}
		updates = updates[:0]
	}
}

// parkPeerCharacters applies to room the second of two updates a peer writes on room's state: the
// first, which room never receives, adds a paragraph, and the second types count characters into
// it, each at its start, so each is a struct of its own and all of them park.
func parkPeerCharacters(t *testing.T, room *crdt.Doc, count int) {
	t.Helper()
	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatal(err)
	}
	tree, err := treeOf(peer)
	if err != nil {
		t.Fatal(err)
	}
	tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Peer."}}})
	pmdoc.EnsureBlockIDs(tree)
	writeTreeInto(t, peer, tree)
	children := peer.GetXmlFragment(fragmentName).Children()
	text := children[len(children)-1].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
	var update []byte
	stop := peer.OnUpdate(func(written []byte, _ any) { update = slices.Clone(written) })
	peer.Transact(func(txn *crdt.Transaction) {
		for range count {
			text.Insert(txn, 0, "c", nil)
		}
	})
	stop()
	if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
		t.Fatalf("apply the peer's typing: %v", err)
	}
}

// updateClient is the client of a V1 update of one client's structs.
func updateClient(t *testing.T, update []byte) crdt.ClientID {
	t.Helper()
	decoder := encoding.NewDecoder(update)
	clients, err := decoder.ReadVarUint()
	if err != nil || clients != 1 {
		t.Fatalf("the update names %d clients, %v, want one", clients, err)
	}
	if _, err := decoder.ReadVarUint(); err != nil {
		t.Fatal(err)
	}
	client, err := decoder.ReadVarUint()
	if err != nil {
		t.Fatal(err)
	}
	return crdt.ClientID(client)
}
