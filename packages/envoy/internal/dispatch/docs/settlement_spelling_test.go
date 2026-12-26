package docs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// settlementRepairGroups splits settlementRepairRows between top-level tests, each within one small
// Bazel target: each row that holds a history near the decode cap is a test of its own.
var settlementRepairGroups = rowGroups{
	"TestASettlementRepairIsCheckedOnTheUpdateItApplies": {
		"no peer",
		"no peer, the room having authored an item",
		"a peer during the transaction",
		"a peer after the count",
		"a parked arrival after the count",
	},
	"TestASettlementRepairThatTakesTheRoomToTheCapIsApplied":            {"a repair that takes the room to the cap"},
	"TestASettlementRepairThatTakesTheRoomOneStructPastTheCapIsSkipped": {"a repair that takes the room one struct past the cap, on runs a replay joins"},
	"TestASettlementRepairAfterADeleteOnlyPeerUpdateAtTheCapIsSkipped":  {"a delete-only peer update after a count at the cap"},
	"TestASettlementRepairOfARoomWhoseEncodingPassesTheCapIsSkipped":    {"a room whose own encoding passes the cap"},
	"TestASettlementRepairBesideAParkedPeerUpdateNearTheCapIsSkipped":   {"a parked peer update near the cap"},
}

//nolint:paralleltest // the rows of settlementRepairRows hold histories near the decode cap (nearCapHistory).
func TestASettlementRepairIsCheckedOnTheUpdateItApplies(t *testing.T) { settlementRepairRows(t) }

//nolint:paralleltest // the rows of settlementRepairRows hold histories near the decode cap (nearCapHistory).
func TestASettlementRepairThatTakesTheRoomToTheCapIsApplied(t *testing.T) { settlementRepairRows(t) }

//nolint:paralleltest // the rows of settlementRepairRows hold histories near the decode cap (nearCapHistory).
func TestASettlementRepairThatTakesTheRoomOneStructPastTheCapIsSkipped(t *testing.T) {
	settlementRepairRows(t)
}

//nolint:paralleltest // the rows of settlementRepairRows hold histories near the decode cap (nearCapHistory).
func TestASettlementRepairAfterADeleteOnlyPeerUpdateAtTheCapIsSkipped(t *testing.T) {
	settlementRepairRows(t)
}

//nolint:paralleltest // the rows of settlementRepairRows hold histories near the decode cap (nearCapHistory).
func TestASettlementRepairOfARoomWhoseEncodingPassesTheCapIsSkipped(t *testing.T) {
	settlementRepairRows(t)
}

//nolint:paralleltest // the rows of settlementRepairRows hold histories near the decode cap (nearCapHistory).
func TestASettlementRepairBesideAParkedPeerUpdateNearTheCapIsSkipped(t *testing.T) {
	settlementRepairRows(t)
}

// settlementRepairRows runs t's rows of settlementRepairGroups. A settlement's spelling repair is
// counted on the room's own state and written in one transaction of the room's document
// (settlement.repairSpelling): a second update log the test opens on the room's document records
// the updates in commit order, the hooks afterSettleRepairCounted and afterSettleRepairChecked let a
// peer's update land after the count and inside the transaction, and spellingRepairs counts the
// rounds and the counts they took.
func settlementRepairRows(t *testing.T) {
	rows := settlementRepairGroups.runner(t)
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
		testcleanup.Add(t, log.Close)
		return room, log
	}
	// afterCount applies update to room, as a peer's, once the first count of a settlement of
	// artifactID has run and before the room's transaction opens.
	afterCount := func(t *testing.T, service *Service, artifactID string, room *crdt.Doc, update []byte) {
		fired := false
		service.afterSettleRepairCounted = func(name string) {
			if name != artifactID || fired {
				return
			}
			fired = true
			if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
				t.Errorf("apply the peer's update: %v", err)
			}
		}
		testcleanup.Add(t, func() { service.afterSettleRepairCounted = nil })
	}
	// settled runs a settlement of artifactID and fails unless it ran rounds spelling rounds, of
	// which counts opened the room's update log and counted the repair.
	settled := func(t *testing.T, service *Service, artifactID string, rounds, counts uint64) {
		t.Helper()
		roundsBefore, countsBefore := service.spellingRepairs.rounds.Load(), service.spellingRepairs.counts.Load()
		settleBrowserWrite(t, service, artifactID)
		gotRounds, gotCounts := service.spellingRepairs.rounds.Load()-roundsBefore, service.spellingRepairs.counts.Load()-countsBefore
		if gotRounds != rounds || gotCounts != counts {
			t.Fatalf("the settlement ran %d spelling rounds and %d counts, want %d and %d", gotRounds, gotCounts, rounds, counts)
		}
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

	rows.run(t, "no peer", func(t *testing.T) {
		service, artifactID, _ := roundTripService(t)
		// The history's clocks pass the cap, and its structs are far within it.
		deletedText(t, service, artifactID)
		room, log := open(t, service, artifactID)
		settled(t, service, artifactID, 1, 1)
		requireOneRepair(t, service, artifactID, room, log)
	})

	rows.run(t, "no peer, the room having authored an item", func(t *testing.T) {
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

	rows.run(t, "a repair that takes the room to the cap", func(t *testing.T) {
		service, artifactID, _ := roundTripService(t)
		repair := 0
		nearCapHistory(t, service, artifactID, func(last *pmdoc.Node) int {
			repair = repairStructs(t, last)
			return repair
		})
		room, log := open(t, service, artifactID)
		settled(t, service, artifactID, 1, 1)
		requireOneRepair(t, service, artifactID, room, log)
		if structs := room.StructCount(); structs != maxUpdateItems {
			t.Fatalf("the room holds %d structs after the repair, want the cap of %d", structs, maxUpdateItems)
		}
		if err := crdt.ApplyUpdateV1(newDocumentCopy(), crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
			t.Fatalf("the room's encoding does not decode: %v", err)
		}
	})

	rows.run(t, "a repair that takes the room one struct past the cap, on runs a replay joins", func(t *testing.T) {
		service, artifactID, logs := roundTripService(t)
		// The room types the last structs it holds one struct a character, which a replay of its
		// state joins into one, so the repair fits a replay and passes the room by one struct.
		repair := 0
		nearCapHistory(t, service, artifactID, func(last *pmdoc.Node) int {
			repair = repairStructs(t, last)
			return repair + 32
		})
		room, log := open(t, service, artifactID)
		typeOneCharacterAtATime(t, room, maxUpdateItems-repair+1)
		waitForLandedAppends(t, service, artifactID)
		replay := newDocumentCopy()
		if err := crdt.ApplyUpdateV1(replay, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
			t.Fatal(err)
		}
		if replayed := replay.StructCount(); replayed+repair > maxUpdateItems {
			t.Fatalf("a replay of the room holds %d structs, with %d for the repair, want it within the cap of %d", replayed, repair, maxUpdateItems)
		}
		replay = nil
		log.Drain()
		settled(t, service, artifactID, 1, 1)
		if _, updates := log.Drain(); len(updates) != 0 {
			t.Fatalf("the room committed %d updates, want the repair skipped", len(updates))
		}
		requireCapped(t, service, artifactID, logs)
	})

	rows.run(t, "a peer during the transaction", func(t *testing.T) {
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

	rows.run(t, "a peer after the count", func(t *testing.T) {
		service, artifactID, _ := roundTripService(t)
		storeTrees(t, service, artifactID, htmlBeforeAParagraph())
		room, log := open(t, service, artifactID)
		_, update := peerEdit(t, room, peerParagraph("Peer."))
		afterCount(t, service, artifactID, room, update)
		// One round finds the peer's commit, the next writes.
		settled(t, service, artifactID, 2, 2)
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

	rows.run(t, "a parked arrival after the count", func(t *testing.T) {
		service, artifactID, _ := roundTripService(t)
		storeTrees(t, service, artifactID, htmlBeforeAParagraph())
		room, log := open(t, service, artifactID)
		const parked = 8
		afterCount(t, service, artifactID, room, parkedPeerCharacters(t, room, parked))
		// The arrival changes nothing the room's state vector shows: one round finds it in the log,
		// the next writes.
		settled(t, service, artifactID, 2, 2)
		_, updates := log.Drain()
		if len(updates) != 2 || updates[0].Origin != "peer" || updates[0].Parked == nil || updates[1].Origin == "peer" {
			t.Fatalf("the room committed %d updates, want the peer's parked arrival and then the repair", len(updates))
		}
		if items := room.PendingStats().Items; items != parked {
			t.Fatalf("the room holds %d parked structs, want %d", items, parked)
		}
		waitForLandedAppends(t, service, artifactID)
		if holdsHTML(liveTree(t, service, artifactID), "~~~") {
			t.Fatal("the room still holds the HTML value, want it repaired")
		}
		nearCapStoredTree(t, service, artifactID)
	})

	rows.run(t, "a delete-only peer update after a count at the cap", func(t *testing.T) {
		service, artifactID, logs := roundTripService(t)
		repair := 0
		nearCapHistory(t, service, artifactID, func(last *pmdoc.Node) int {
			repair = repairStructs(t, last)
			return repair
		})
		room, log := open(t, service, artifactID)
		// The peer deletes a character inside the padding's last run, splitting it while carrying
		// no struct of its own: the count before it fits the cap, and the room after it does not.
		_, update := peerEdit(t, room, func(tree *pmdoc.Node) *pmdoc.Node {
			padding := tree.Children[nearCapHTML+1].Children[0]
			padding.Text = padding.Text[:len(padding.Text)/2] + padding.Text[len(padding.Text)/2+1:]
			return tree
		})
		if ids, err := crdt.ContentIDsFromUpdateV1(update); err != nil || !ids.Inserts.IsEmpty() {
			t.Fatalf("the peer's update inserts %v, %v, want a delete alone", ids.Inserts, err)
		}
		afterCount(t, service, artifactID, room, update)
		settled(t, service, artifactID, 2, 2)
		if structs := room.StructCount(); structs+repair <= maxUpdateItems {
			t.Fatalf("the room holds %d structs after the peer's delete, with %d for the repair, want past the cap of %d", structs, repair, maxUpdateItems)
		}
		if _, updates := log.Drain(); len(updates) != 1 || updates[0].Origin != "peer" {
			t.Fatalf("the room committed %d updates, want the peer's alone", len(updates))
		}
		// A settlement that wrote nothing while the room moved yields to the one the peer's update
		// armed (commitVersion).
		settled(t, service, artifactID, 1, 1)
		if _, updates := log.Drain(); len(updates) != 0 {
			t.Fatalf("the armed settlement committed %d updates, want the repair skipped", len(updates))
		}
		requireCapped(t, service, artifactID, logs)
	})

	rows.run(t, "a room whose own encoding passes the cap", func(t *testing.T) {
		service, artifactID, logs := roundTripService(t)
		// The room types twice the room the history leaves, one struct a character, which a replay
		// of its state joins into one.
		const left = 64
		nearCapHistory(t, service, artifactID, func(*pmdoc.Node) int { return left })
		room, log := open(t, service, artifactID)
		typeOneCharacterAtATime(t, room, maxUpdateItems+left)
		waitForLandedAppends(t, service, artifactID)
		log.Drain()
		settled(t, service, artifactID, 1, 0)
		if _, updates := log.Drain(); len(updates) != 0 {
			t.Fatalf("the room committed %d updates, want the repair skipped", len(updates))
		}
		// The history holds each typed character as the update that typed it, and so passes the
		// cap as the room does: it is not decoded.
		requireCappedVersion(t, service, artifactID, logs)
	})

	rows.run(t, "a parked peer update near the cap", func(t *testing.T) {
		service, artifactID, logs := roundTripService(t)
		// The room holds as many parked structs as the history leaves room for, less one for the
		// skip struct its encoding writes before them: its structs with its parked ones are within
		// the cap, so the settlement counts, and the parked ones take the count past it.
		const parked = 512
		nearCapHistory(t, service, artifactID, func(*pmdoc.Node) int { return parked + 1 })
		room, log := open(t, service, artifactID)
		if err := crdt.ApplyUpdateV1(room, parkedPeerCharacters(t, room, parked), "peer"); err != nil {
			t.Fatalf("apply the peer's typing: %v", err)
		}
		if items := room.PendingStats().Items; items != parked {
			t.Fatalf("the room holds %d parked structs, want %d", items, parked)
		}
		log.Drain()
		settled(t, service, artifactID, 1, 1)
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

// repairStructs is how many structs settlement's repair of last adds to the room's encode: measured
// on a replay of a document holding last alone, the repair written by a client of the replay's own
// as the room writes it with its own, since the repair's diff is the same on any state holding last.
func repairStructs(t *testing.T, last *pmdoc.Node) int {
	t.Helper()
	writer := crdt.New(crdt.WithClientID(7))
	writeTreeInto(t, writer, last)
	replay := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(replay, crdt.EncodeStateAsUpdateV1(writer, nil), nil); err != nil {
		t.Fatal(err)
	}
	read, err := treeOf(replay)
	if err != nil {
		t.Fatal(err)
	}
	spelling, err := settlementSpelling(read)
	if err != nil {
		t.Fatal(err)
	}
	before := replay.StructCount()
	writeTreeInto(t, replay, spelling.Tree)
	return replay.StructCount() - before
}

// typeOneCharacterAtATime types characters into a new paragraph at the end of room, one per update
// from a peer, until room holds structs structs: the room keeps one struct per character, where a
// replay of its state joins them into one.
func typeOneCharacterAtATime(t *testing.T, room *crdt.Doc, structs int) {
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
	for index := 0; room.StructCount() < structs; index++ {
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
	if count := room.StructCount(); count != structs {
		t.Fatalf("the room holds %d structs once typed, want %d", count, structs)
	}
}

// parkedPeerCharacters is the second of two updates a peer writes on room's state: the first, which
// room never receives, adds a paragraph, and the second types count characters into it, each at
// its start, so each is a struct of its own and all of them park in room.
func parkedPeerCharacters(t *testing.T, room *crdt.Doc, count int) []byte {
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
	return update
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

// settlementSpelling is tree as settlement stores it, the test's own spelling of the expected
// text: within the document byte bound where the fallbacks bring it there, and in its faithful
// spelling otherwise.
func settlementSpelling(tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	return heldForm(pathSettlement, settlementForm).Spell(tree)
}
