package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A settlement renders the tree it read once, and its version reuses that rendering only while the
// tree is unchanged. A settlement that repairs an ask block's server attributes changes that tree
// in place - once the fleet is one build it takes off what a peer forged on the block - and a peer
// can have taken the same attributes off in the room first, so the repair writes nothing into the
// room. The version still holds the repaired block, with none of the forged attributes, and its
// indexed blocks are the room's: reusing the rendering made before the repair would version the
// block as the forger left it and index that block's text.
func TestSettlementVersionsARepairTheRoomAlreadyHolds(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Monday.\n- No: Later.\n:::\n\nContext before.\n")
	service.settleRoom(artifactID, 0)
	// A peer forges an answer onto the block, and makes a content edit, so the settlement has a
	// repair to make and something to version.
	editAsPeer(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.ID() == "ask-block" {
				node.Attrs.Block["state"], node.Attrs.Block["answered_by"] = "answered", "mallory"
				return false
			}
			return true
		})
		return replaceRun("Context before.", "Context after.")(tree)
	})
	if repairs := pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)); repairs != 0 {
		t.Fatalf("the room has %d blocks to stamp, want none: the settlement must reconcile the tree it read", repairs)
	}
	versionsBefore := latestVersionNumber(t, service, artifactID)

	var release func()
	service.afterSettleReconcile = func(room string) {
		if room != artifactID || release != nil {
			return
		}
		// A peer takes the forged attributes off the block first, so the settlement's own repair
		// finds nothing to write and holds no slot. The peer's observer is held once it has
		// classified and credited the edit and before it arms a settlement, so the room's
		// generation stays where the settlement read it, and the superseded settlement would
		// write no version at all.
		release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, func(tree *pmdoc.Node) *pmdoc.Node {
			pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
				if node.ID() == "ask-block" {
					withoutStoredAskAttributes(node)
					return false
				}
				return true
			})
			return tree
		})
	}
	invariant := requireReadUnchangedWhenReused(t, service)
	settleCurrentGeneration(t, service, artifactID)
	if release == nil {
		t.Fatal("settlement never reached the window between its reconciliation and its repair")
	}
	release()
	service.afterSettleReconcile = nil
	requireNoSuppressedSlots(t, service, artifactID, "after the repair")
	// The repair changed the tree the settlement read, so its version renders that tree again.
	invariant.requireCounts(t, artifactID, 0, 1)

	if versions := latestVersionNumber(t, service, artifactID); versions != versionsBefore+1 {
		t.Fatalf("latest version = %d, want %d: the settlement wrote no version of the edited document", versions, versionsBefore+1)
	}
	want := ":::ask{#ask-block urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Monday.\n- No: Later.\n:::\n\nContext after.\n"
	markdown, offsets := renderedRoom(t, service, artifactID)
	if markdown != want {
		t.Fatalf("the room renders %q, want %q", markdown, want)
	}
	requireLatestVersionMarkdown(t, service, artifactID, want)
	requireIndexedBlocks(t, service, artifactID, markdown, offsets)
}

// A settlement that stamps block ids versions the tree its stamp left, not the one it read before
// it. Another writer can stamp the ids first, so the settlement's stamp mints nothing and writes
// nothing into the room, and the tree it reconciles and versions is still the stamp's, not the
// read. The version holds the ids the room's document holds, rendered and indexed: reusing the
// rendering of the read would index no row for the appended paragraph, and version and index the
// pasted callout under the id of the callout it copies.
func TestSettlementVersionsTheTreeOfAStampThatMintedNothing(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, "before\n\n:::callout{#note kind=\"note\" title=\"\"}\nNoted.\n:::\n")
	settleCurrentGeneration(t, service, artifactID)
	// A paragraph without an id, and a pasted copy of the callout carrying the callout's own id.
	// Typed blocks render their ids, so the stamp that gives the copy an id of its own changes the
	// room's rendering, which the hold below needs.
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "added"))
	editLiveTree(t, service, artifactID, appendBlockWithCraftedID(t, ":::callout{kind=\"note\" title=\"\"}\nCopied.\n:::\n", "note"))
	if repairs := pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)); repairs == 0 {
		t.Fatal("the room has no block to stamp, so nothing here is tested")
	}
	versionsBefore := latestVersionNumber(t, service, artifactID)

	var release func()
	var copyID atomic.Value
	service.afterSettleRead = func(room string) {
		if room != artifactID || release != nil {
			return
		}
		// Another writer identifies the blocks first, as an agent's edit stamps every block it
		// addresses. Its observer is held once it has classified and credited the stamp and
		// before it arms a settlement, so the room's generation stays where the settlement read
		// it: the observer of the settlement's own empty stamp then drains nothing but its own
		// update.
		release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, func(tree *pmdoc.Node) *pmdoc.Node {
			pmdoc.EnsureBlockIDs(tree)
			copyID.Store(tree.Children[len(tree.Children)-1].ID())
			return tree
		})
	}
	invariant := requireReadUnchangedWhenReused(t, service)
	settleCurrentGeneration(t, service, artifactID)
	if release == nil {
		t.Fatal("settlement never reached the window between its read and its stamp")
	}
	release()
	service.afterSettleRead = nil
	requireNoSuppressedSlots(t, service, artifactID, "after the stamp")
	// The stamp's tree replaced the read, so the version renders the stamp's tree.
	invariant.requireCounts(t, artifactID, 0, 1)

	if versions := latestVersionNumber(t, service, artifactID); versions != versionsBefore+1 {
		t.Fatalf("latest version = %d, want %d: the settlement wrote no version of the appended blocks", versions, versionsBefore+1)
	}
	stamped, _ := copyID.Load().(string)
	if stamped == "" || stamped == "note" {
		t.Fatalf("the other writer left the pasted callout id %q, want one of its own", stamped)
	}
	tree := liveTree(t, service, artifactID)
	if repairs := pmdoc.BlockIDRepairCount(tree); repairs != 0 {
		t.Fatalf("the room has %d blocks left to stamp, want none", repairs)
	}
	if held := tree.Children[len(tree.Children)-1].ID(); held != stamped {
		t.Fatalf("the pasted callout carries id %q, want %q, the other writer's: the settlement's stamp minted one", held, stamped)
	}
	markdown, offsets := renderedRoom(t, service, artifactID)
	if !strings.Contains(markdown, "#"+stamped) {
		t.Fatalf("the room renders %q, want the pasted callout's id %q in it", markdown, stamped)
	}
	requireIndexedBlocks(t, service, artifactID, markdown, offsets)
	requireLatestVersionMarkdown(t, service, artifactID, markdown)
}

// stampFixture is a settled document holding "First." and aboveBoundAsk, whose ask the settlement
// indexed, to which alice's browser, alone connected, then added a paragraph without a block id,
// whose append has landed, so the pending row names her; bob's browser is connected after her. It
// answers the ask and bob.
func stampFixture(t *testing.T) (*Service, string, model.Ask, model.Actor) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\n"+aboveBoundAsk)
	settleCurrentGeneration(t, service, artifactID)
	ask := blockAskOn(t, service, artifactID, "ship")
	service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "alice"})
	editAsPeer(t, service, artifactID, appendUnidentifiedBlocks(t, "Added by alice.\n"))
	service.removeConnection(artifactID, 1)
	waitForLandedAppends(t, service, artifactID)
	if repairs := pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)); repairs == 0 {
		t.Fatal("the room has no block to stamp, so nothing here is tested")
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 2, bob)
	return service, artifactID, ask, bob
}

// settleWithAnEditAfterTheFirstRead settles stampFixture's document while edit, run once the
// settlement has read the room and taken its first credit and before its stamp (afterSettleRead),
// makes an edit of bob's browser that changes the ask's question and holds his update observer
// once it has credited him, so it arms no settlement, which would leave the running one no
// version to write; edit answers the release of that observer. It requires the settlement's
// version to hold alice's paragraph and bob's question and the room to hold no block left to
// stamp, and it requires the one ask.edited the settlement appends, taking bob's question, and the
// version itself to name bob. It answers the version's number and the release of the observer.
func settleWithAnEditAfterTheFirstRead(t *testing.T, service *Service, artifactID string, ask model.Ask, bob model.Actor, edit func() (release func())) (version int, release func()) {
	t.Helper()
	service.afterSettleRead = func(room string) {
		if room == artifactID && release == nil {
			release = edit()
		}
	}
	before := latestEventID(t, service.store)
	version = latestVersionNumber(t, service, artifactID) + 1
	settleCurrentGeneration(t, service, artifactID)
	service.afterSettleRead = nil
	if release == nil {
		t.Fatal("settlement never reached the window between its read and its stamp")
	}
	if latest := latestVersionNumber(t, service, artifactID); latest != version {
		t.Fatalf("latest version = %d, want the settlement's version %d", latest, version)
	}
	if _, markdown, _ := latestDocumentVersion(t, service.store, artifactID); !strings.Contains(markdown, "Should we ship on Monday?") || !strings.Contains(markdown, "Added by alice.") {
		t.Fatalf("the settlement's version reads:\n%s\nwant it holding alice's paragraph and bob's question", markdown)
	}
	if repairs := pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)); repairs != 0 {
		t.Fatalf("the room has %d blocks left to stamp, want none", repairs)
	}
	edits := askEventsOf(t, eventsAfter(t, service.store, before), "ask.edited", ask.ID)
	if len(edits) != 1 {
		t.Fatalf("the settlement appended the ask.edited events %+v, want one, taking bob's question", edits)
	}
	if !edits[0].actor.SameAs(bob) {
		t.Errorf("the settlement's ask.edited names %+v, want bob, whose edit its stamp's read holds", edits[0].actor)
	}
	if actor := versionEventActor(t, service.store, artifactID, version); actor != bob {
		t.Errorf("the settlement's version names %+v, want bob, whose edit it holds last", actor)
	}
	return version, release
}

// A settlement whose read lacks a block id stamps one into the room, and its stamp reads the room
// again inside its own transaction: the ask blocks are reconciled on that read, which can hold a
// browser's edit made since the settlement's first read. The ask.edited taking that edit names
// its editor, as the version that stores the edit does, and not the editor the first read named:
// over stampFixture, bob changes the indexed ask's question after the first read, his update's
// observer held once it has credited him (afterCreditUpdate), and the settlement's stamp writes
// the id of alice's paragraph.
func TestAStampsReadNamesTheEditorOfAnEditMadeAfterTheSettlementsFirstRead(t *testing.T) {
	t.Parallel()
	service, artifactID, ask, bob := stampFixture(t)
	_, release := settleWithAnEditAfterTheFirstRead(t, service, artifactID, ask, bob, func() func() {
		return holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("Should we ship?", "Should we ship on Monday?"))
	})
	release()
}

// As above, for a stamp that writes nothing: bob's edit after the settlement's first read changes
// the indexed ask's question and stamps every id the document lacks, as a browser editor stamps
// the blocks it touches, so the settlement's stamp mints none, and the tree its stamp read is the
// one it reconciles and versions. bob's update observer pauses inside its drain of the room's log
// (afterClassDelivered), holding the log's delivery with his update taken from the log and not
// yet queued. The stamp's transaction commits nothing, so it runs no drain of its own; the drain
// of the stamp's read (stampRead) waits for that delivery, which the test lets go on as that
// drain begins (OnReadPointDrainForTest), so his update is queued, and credited, before the
// settlement's credit and flush read the queue. The settlement stores the room's updates through
// that read and credits it, as it does any read it versions: the ask.edited and the version name
// bob, and the version records a head that holds his update. A settlement whose stamp's read
// drains nothing has the delivery let go once its reconciliation is planned
// (afterSettleReconcile), and its credit then lacks bob.
func TestAStampThatWritesNothingNamesTheEditorOfAnEditMadeAfterTheSettlementsFirstRead(t *testing.T) {
	t.Parallel()
	service, artifactID, ask, bob := stampFixture(t)
	head := storedHead(t, service.store, artifactID)
	paused, proceed := make(chan struct{}), make(chan struct{})
	letDelivery := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, letDelivery)
	var pausing atomic.Bool
	delivered := func(room string, _ *roomCursor, seq uint64, _ crdt.LoggedUpdate, _ *commitNote) {
		if room == artifactID && seq != 0 && pausing.CompareAndSwap(true, false) {
			close(paused)
			<-proceed
		}
	}
	service.commitHooks.afterClassDelivered.Store(&delivered)
	letPaused := func(room string) {
		select {
		case <-paused:
			if room == artifactID {
				letDelivery()
			}
		default:
		}
	}
	service.OnReadPointDrainForTest(letPaused)
	service.afterSettleReconcile = letPaused
	var stamped atomic.Value
	version, release := settleWithAnEditAfterTheFirstRead(t, service, artifactID, ask, bob, func() func() {
		observed, credited := make(chan struct{}), make(chan error, 1)
		letObserver := sync.OnceFunc(func() { close(observed) })
		testcleanup.Add(t, letObserver)
		service.afterCreditUpdate = func(room string) {
			if room == artifactID {
				<-observed
			}
		}
		room := service.srv.GetDoc(artifactID)
		_, update := peerEdit(t, room, func(tree *pmdoc.Node) *pmdoc.Node {
			tree = replaceRun("Should we ship?", "Should we ship on Monday?")(tree)
			pmdoc.EnsureBlockIDs(tree)
			stamped.Store(tree.Children[len(tree.Children)-1].ID())
			return tree
		})
		pausing.Store(true)
		go func() { credited <- crdt.ApplyUpdateV1(room, update, "peer") }()
		testwait.Receive(t, "bob's update observer to pause inside its drain", paused)
		return func() {
			t.Helper()
			letObserver()
			if err := testwait.Receive(t, "bob's update to finish applying", credited); err != nil {
				t.Fatalf("bob's update: %v", err)
			}
		}
	})
	service.commitHooks.afterClassDelivered.Store(nil)
	service.OnReadPointDrainForTest(nil)
	tree := liveTree(t, service, artifactID)
	if id, _ := stamped.Load().(string); id == "" || tree.Children[len(tree.Children)-1].ID() != id {
		t.Fatalf("alice's paragraph carries id %q, want %q, bob's: this test is for a settlement whose stamp mints nothing", tree.Children[len(tree.Children)-1].ID(), id)
	}
	if cursor := settlementCursor(t, service.store, artifactID); cursor <= head {
		t.Errorf("version %d records the stored head %d, want one past %d: the version holds bob's update, which the settlement did not store", version, cursor, head)
	}
	release()
}

// renderedRoom is the room's live document rendered with its block offsets, as a settlement
// renders the tree it versions.
func renderedRoom(t *testing.T, service *Service, artifactID string) (string, []pmdoc.BlockOffset) {
	t.Helper()
	markdown, offsets, err := renderTreeWithOffsets(liveTree(t, service, artifactID))
	if err != nil {
		t.Fatalf("render live tree: %v", err)
	}
	return markdown, offsets
}

// requireIndexedBlocks requires the document's blocks to be indexed at its latest version as the
// blocks of markdown's rendering: one document_blocks row for the first block of each id in
// offsets, with that block's type and the sha256 of its text, and no other row.
func requireIndexedBlocks(t *testing.T, service *Service, artifactID, markdown string, offsets []pmdoc.BlockOffset) {
	t.Helper()
	indexedAt := blockIndexAt(t, service.store, artifactID)
	if latest := latestVersionNumber(t, service, artifactID); indexedAt == nil || *indexedAt != latest {
		t.Fatalf("the document's blocks are indexed at version %v, want the latest, %d", indexedAt, latest)
	}
	var want []string
	seen := map[string]bool{}
	for _, offset := range offsets {
		if offset.ID == "" || seen[offset.ID] {
			continue
		}
		seen[offset.ID] = true
		sum := sha256.Sum256([]byte(markdown[offset.From:offset.To]))
		want = append(want, offset.ID+" "+offset.Type+" "+hex.EncodeToString(sum[:]))
	}
	rows, err := service.store.Pool.Query(context.Background(), `
		select block_id, type, text_sha256 from document_blocks where artifact_id = $1
	`, artifactID)
	if err != nil {
		t.Fatalf("read the document's indexed blocks: %v", err)
	}
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var id, kind, sum string
		err := row.Scan(&id, &kind, &sum)
		return id + " " + kind + " " + sum, err
	})
	if err != nil {
		t.Fatalf("read the document's indexed blocks: %v", err)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("the document's indexed blocks (id type text_sha256) = %q, want the room rendering's %q", got, want)
	}
}
