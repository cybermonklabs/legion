package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A version that stores a browser's update itself, because its read of the room met the update
// before the room's own append stored it, credits the update as that append would have: with the
// credit the update is stored with (storedClasses), whenever the update's observer credited it,
// and with none of the credit of an update committed after the read. The tests below drive each
// order of a browser's update, a version's credit bound and its read, on the settlement, on an
// agent's version with and without a write of its own, and on a write's read of the room's
// pending authors for its removals.

// settleReadCredited settles artifactID with edit, a browser's, held before its update observer
// runs (beforeObserveUpdate): the settlement's own read credits the edit, above the credit bound
// the settlement loaded before that read, and the settlement stores it. It answers the release of
// the held observer.
func settleReadCredited(t *testing.T, service *Service, artifactID string, edit func(*pmdoc.Node) *pmdoc.Node) (release func()) {
	t.Helper()
	release = holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, edit)
	settleCurrentGeneration(t, service, artifactID)
	return release
}

// settleObserverCredited settles artifactID with edit, a browser's, made once the settlement has
// loaded its credit bound and before it reads the room (afterSettleAuthorsTake), its update
// observer held once it has credited the edit (afterCreditUpdate): the credit is numbered above
// the bound, and the settlement stores the edit. It answers the release of the held observer.
func settleObserverCredited(t *testing.T, service *Service, artifactID string, edit func(*pmdoc.Node) *pmdoc.Node) (release func()) {
	t.Helper()
	service.afterSettleAuthorsTake = func(room string) {
		if room == artifactID && release == nil {
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, edit)
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	service.afterSettleAuthorsTake = nil
	if release == nil {
		t.Fatal("settlement never reached the window between its credit bound and its read")
	}
	return release
}

// aboveBoundAsk is an open ask block that a settlement indexes.
const aboveBoundAsk = ":::ask{#ship urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n"

// aliceEditFixture is a settled document holding markdown, whose first paragraph reads "First.",
// then edited by alice's committed write of that paragraph as "First, alice.", which leaves the
// document's pending row and latest person sender naming her, with bob's browser connected to its
// room. It answers alice and bob.
func aliceEditFixture(t *testing.T, markdown string) (service *Service, artifactID string, alice, bob model.Actor) {
	t.Helper()
	service, artifactID = newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, markdown)
	settleCurrentGeneration(t, service, artifactID)
	alice = model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, strings.Replace(markdown, "First.", "First, alice.", 1), alice); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	bob = model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)
	return service, artifactID, alice, bob
}

// requireAskEditNamesBob has bob's browser change the question of an ask a settlement indexed,
// over aliceEditFixture, and settles that edit with settle: the settlement reconciles the ask with
// one ask.edited, which names bob.
func requireAskEditNamesBob(t *testing.T, settle func(*testing.T, *Service, string, func(*pmdoc.Node) *pmdoc.Node) func()) {
	service, artifactID, _, bob := aliceEditFixture(t, "First.\n\n"+aboveBoundAsk)
	ask := blockAskOn(t, service, artifactID, "ship")
	before := latestEventID(t, service.store)
	release := settle(t, service, artifactID, replaceRun("Should we ship?", "Should we ship on Monday?"))
	edits := askEventsOf(t, eventsAfter(t, service.store, before), "ask.edited", ask.ID)
	if len(edits) != 1 {
		t.Fatalf("the settlement appended the ask.edited events %+v, want one, taking bob's question", edits)
	}
	if !edits[0].actor.SameAs(bob) {
		t.Errorf("the settlement's ask.edited names %+v, want bob, whose edit it stored", edits[0].actor)
	}
	release()
}

// requireCheckRefusalNamesBob has bob's browser add a check block carrying ci_check with no
// negative_control, over aliceEditFixture, and settles that edit with settle: the settlement
// takes the ci_check off with one block.invalid, whose actor and DisturbedBy name bob.
func requireCheckRefusalNamesBob(t *testing.T, settle func(*testing.T, *Service, string, func(*pmdoc.Node) *pmdoc.Node) func()) {
	service, artifactID, _, bob := aliceEditFixture(t, "First.\n\nSecond.\n")
	before := latestEventID(t, service.store)
	release := settle(t, service, artifactID, appendBlocks(t, ciCheckOf("c1", `ci_check="go-test"`)))
	refused := blockInvalidEventsAfter(t, service.store, before, "c1")
	if len(refused) != 1 {
		t.Fatalf("the settlement appended the block.invalid events %+v of c1, want one", refused)
	}
	if !refused[0].actor.SameAs(bob) {
		t.Errorf("the settlement's block.invalid names %+v, want bob, whose edit it stored", refused[0].actor)
	}
	if !refused[0].disturbedBy.SameAs(bob) {
		t.Errorf("the settlement's block.invalid says %+v disturbed c1, want bob, whose edit it stored", refused[0].disturbedBy)
	}
	release()
}

// refusedBlock is one block.invalid event: its actor, and the editor its payload says disturbed
// the block (model.BlockInvalidEventPayload.DisturbedBy).
type refusedBlock struct {
	actor, disturbedBy model.Actor
}

// blockInvalidEventsAfter is each block.invalid event of blockID the log appended after the event
// whose id is after, oldest first.
func blockInvalidEventsAfter(t *testing.T, database *store.Store, after int64, blockID string) []refusedBlock {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select actor, payload->'disturbed_by' from events
		where id > $1 and type = 'block.invalid' and payload->>'block_id' = $2 order by id
	`, after, blockID)
	if err != nil {
		t.Fatalf("read the block.invalid events of %s: %v", blockID, err)
	}
	defer rows.Close()
	var refused []refusedBlock
	for rows.Next() {
		var actor, disturbedBy []byte
		if err := rows.Scan(&actor, &disturbedBy); err != nil {
			t.Fatalf("read a block.invalid event: %v", err)
		}
		var event refusedBlock
		if err := json.Unmarshal(actor, &event.actor); err != nil {
			t.Fatalf("decode a block.invalid event's actor: %v", err)
		}
		if err := json.Unmarshal(disturbedBy, &event.disturbedBy); err != nil {
			t.Fatalf("decode a block.invalid event's disturbed_by: %v", err)
		}
		refused = append(refused, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the block.invalid events of %s: %v", blockID, err)
	}
	return refused
}

// versionEventActor is the actor of the artifact.version event of version number of artifactID.
func versionEventActor(t *testing.T, database *store.Store, artifactID string, number int) model.Actor {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select actor from events
		where type = 'artifact.version' and payload->>'artifact_id' = $1 and (payload->'version'->>'number')::int = $2
	`, artifactID, number).Scan(&raw); err != nil {
		t.Fatalf("read the artifact.version event of version %d: %v", number, err)
	}
	var actor model.Actor
	if err := json.Unmarshal(raw, &actor); err != nil {
		t.Fatalf("decode the actor of version %d's artifact.version event: %v", number, err)
	}
	return actor
}

// An open issue's approval request moves to the version of a settlement in the name of the
// person whose edit that settlement stored, as it moves when the room stored the edit first: here
// bob's edit, read by the settlement before its update observer ran, over a pending row that
// names alice, whose committed write is in the same version.
func TestASettlementMovesAnApprovalRequestInTheNameOfTheEditItStores(t *testing.T) {
	t.Parallel()
	service, artifactID, _, bob := aliceEditFixture(t, "First.\n\nSecond.\n")
	approval := openStoredApprovalAsk(t, service.store, artifactID, latestVersionNumber(t, service, artifactID))

	before := latestEventID(t, service.store)
	release := settleReadCredited(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	requireLatestVersionMarkdown(t, service, artifactID, "First, alice.\n\nSecond, bob.\n")
	moves := askEventsOf(t, eventsAfter(t, service.store, before), "ask.edited", approval)
	if len(moves) != 1 {
		t.Fatalf("the settlement moved the approval request with the ask.edited events %+v, want one", moves)
	}
	if !moves[0].actor.SameAs(bob) {
		t.Errorf("the settlement moved the approval request in the name of %+v, want bob, whose edit it stored last", moves[0].actor)
	}
	release()
}

// A closed issue's settlement that finds no pending row, and stores a browser's update itself
// with a credit numbered above its bound, keeps that update's editor as the document's closed
// edit source, as it keeps them when the room stored the update first: the update's own append,
// queued in the settlement's transaction, writes the row the settlement then deletes. alice's
// edit inside the close margin was settled already, which kept her and deleted the row; bob's
// edit is held before its update observer runs, so the settlement's read credits it.
func TestASettlementWithNoPendingRowKeepsTheEditorOfTheUpdateItStores(t *testing.T) {
	t.Parallel()
	service, artifactID, _ := settleEditWhileClosed(t)
	if owed, err := settlementPending(context.Background(), service.store.Pool, artifactID); err != nil || owed {
		t.Fatalf("the document owes a settlement = %t (%v), want none: this test is for a settlement that finds no pending row", owed, err)
	}
	bob := model.Actor{Kind: "user", ID: "bob@example.com"}
	service.addConnection(artifactID, 2, bob)
	release := holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, replaceRun("typed by alice", "typed by alice and bob"))
	version, _, _ := latestDocumentVersion(t, service.store, artifactID)
	settleNow(service, artifactID)
	if now, markdown, _ := latestDocumentVersion(t, service.store, artifactID); now != version+1 || !strings.Contains(markdown, "alice and bob") {
		t.Fatalf("the settlement left version %d reading:\n%s\nwant version %d holding bob's edit", now, markdown, version+1)
	}
	if kept := keptClosedEditSource(t, service, artifactID); kept == nil || !kept.SameAs(bob) {
		t.Errorf("the settlement kept %+v as the document's closed edit source, want bob, whose edit it stored", kept)
	}
	release()
}

// A closed issue's settlement that finds no pending row, and stores itself a browser's update
// credited to no one - bob deletes the paragraph's text and types it again as it was, which the
// room renders as no change - keeps the editor the settlement before it kept, as it keeps her when
// the room stored the update first: the update's own append, queued in the settlement's
// transaction, inserts the row naming the document's closed edit source
// (settlementPendingStatement), which the settlement then deletes. alice's edit inside the close
// margin was settled already, which kept her and deleted the row; bob's update is held before its
// update observer runs, so the settlement's read meets it first. The reopen then moves the
// document's approval request, opened over the version before the closed issue's, in alice's
// name (FollowClosedIssueVersions).
func TestASettlementWithNoPendingRowKeepsTheKeptEditorOverAnUpdateCreditedToNoOne(t *testing.T) {
	t.Parallel()
	service, artifactID, alice := settleEditWhileClosed(t)
	ctx := context.Background()
	if owed, err := settlementPending(ctx, service.store.Pool, artifactID); err != nil || owed {
		t.Fatalf("the document owes a settlement = %t (%v), want none: this test is for a settlement that finds no pending row", owed, err)
	}
	version, _, _ := latestDocumentVersion(t, service.store, artifactID)
	approval := openStoredApprovalAsk(t, service.store, artifactID, version-1)
	head := storedHead(t, service.store, artifactID)
	service.addConnection(artifactID, 2, model.Actor{Kind: "user", ID: "bob@example.com"})
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("document room is not resident")
	}
	retyped := retypeRunAsPeer(t, room, "Context, typed by alice inside the close margin.")
	release := holdObserver(t, service, artifactID, &service.beforeObserveUpdate, func() error {
		return crdt.ApplyUpdateV1(room, retyped, "peer")
	})
	settleNow(service, artifactID)
	if now := storedHead(t, service.store, artifactID); now != head+1 {
		t.Fatalf("the settlement left the stored head at %d, want %d: this test is for a settlement that stores bob's update itself", now, head+1)
	}
	if now, _, _ := latestDocumentVersion(t, service.store, artifactID); now != version {
		t.Fatalf("the settlement left the latest version %d, want %d: bob's update changes nothing", now, version)
	}
	if owed, err := settlementPending(ctx, service.store.Pool, artifactID); err != nil || owed {
		t.Fatalf("after the settlement the document owes a settlement = %t (%v), want none", owed, err)
	}
	if kept := keptClosedEditSource(t, service, artifactID); kept == nil || !kept.SameAs(alice) {
		t.Errorf("the settlement kept %+v as the document's closed edit source, want alice: the update it stored is credited to no one", kept)
	}
	release()
	lastEvent := latestEventID(t, service.store)
	reopenTestIssue(t, service)
	moves := askEventsOf(t, eventsAfter(t, service.store, lastEvent), "ask.edited", approval)
	if len(moves) != 1 || !moves[0].actor.SameAs(alice) {
		t.Errorf("the reopen moved the approval request with the ask.edited events %+v, want one in alice's name, whose text the closed issue's version holds", moves)
	}
}

// A settlement that stores a browser's update itself, with a credit numbered above its bound that
// names no single editor - bob and carol were both connected as the room took it - names the
// editor the room-stored case names: nobody. Over a pending row that names alice, whose edit came
// before, the version, its edit notice and the settlement's derived events on an open issue name
// no person: the version and the events are SettlementActor's, and the notice keeps the last
// editor its window had - none where no window was open, alice where her version opened one. A
// closed issue's settlement keeps no editor for the reopen. An edit that adds a check block the
// settlement repairs is read again for the version, whose read holds its credit within the bound,
// so the check block's case checks the refusal's event alone.
func TestAStoredEditNoOnePersonCanBeCreditedWithNamesNoEditor(t *testing.T) {
	t.Parallel()
	twoEditors := func(t *testing.T) (*Service, string, model.Actor) {
		t.Helper()
		service, artifactID, alice, _ := aliceEditFixture(t, "First.\n\n"+aboveBoundAsk)
		service.addConnection(artifactID, 2, model.Actor{Kind: "user", ID: "carol"})
		return service, artifactID, alice
	}
	// noOneChangesTheQuestion settles the change of the indexed ask's question that bob's or
	// carol's browser made, read by the settlement before its update observer ran, and requires
	// the settlement's version and its ask.edited to name SettlementActor, and its edit notice the
	// last editor the window had before it.
	noOneChangesTheQuestion := func(t *testing.T, service *Service, artifactID string) {
		t.Helper()
		ask := blockAskOn(t, service, artifactID, "ship")
		window, windowNamed := readEditNotice(t, service, artifactID)
		before := latestEventID(t, service.store)
		versions := latestVersionNumber(t, service, artifactID)
		release := settleReadCredited(t, service, artifactID, replaceRun("Should we ship?", "Should we ship on Monday?"))
		edits := askEventsOf(t, eventsAfter(t, service.store, before), "ask.edited", ask.ID)
		if len(edits) != 1 {
			t.Fatalf("the settlement appended the ask.edited events %+v, want one", edits)
		}
		if latest := latestVersionNumber(t, service, artifactID); latest != versions+1 {
			t.Fatalf("latest version = %d, want the settlement's version %d", latest, versions+1)
		}
		if actor := versionEventActor(t, service.store, artifactID, versions+1); actor != SettlementActor {
			t.Errorf("the settlement's version names %+v, want %+v: no one person can be credited with the edit it stored last", actor, SettlementActor)
		}
		if !edits[0].actor.SameAs(SettlementActor) {
			t.Errorf("the settlement's ask.edited names %+v, want %+v", edits[0].actor, SettlementActor)
		}
		if notice, named := readEditNotice(t, service, artifactID); named != windowNamed || notice.lastEditor != window.lastEditor {
			t.Errorf("the edit notice names %+v as its last editor (named %t), want its window's %+v (named %t)", notice.lastEditor, named, window.lastEditor, windowNamed)
		}
		release()
	}
	t.Run("on an open issue, an indexed ask's changed question", func(t *testing.T) {
		t.Parallel()
		service, artifactID, _ := twoEditors(t)
		noOneChangesTheQuestion(t, service, artifactID)
	})
	t.Run("on an open issue, an indexed ask's changed question in a notice window naming an earlier editor", func(t *testing.T) {
		t.Parallel()
		service, artifactID, alice := twoEditors(t)
		settleCurrentGeneration(t, service, artifactID)
		if window, named := readEditNotice(t, service, artifactID); !named || window.lastEditor != alice {
			t.Fatalf("after the settlement of alice's write the edit notice names %+v as its last editor (named %t), want alice: this case is for a window naming an earlier editor", window.lastEditor, named)
		}
		noOneChangesTheQuestion(t, service, artifactID)
	})
	t.Run("on an open issue, a check block with ci_check and no negative_control", func(t *testing.T) {
		t.Parallel()
		service, artifactID, _ := twoEditors(t)
		before := latestEventID(t, service.store)
		release := settleReadCredited(t, service, artifactID, appendBlocks(t, ciCheckOf("c1", `ci_check="go-test"`)))
		refused := blockInvalidEventsAfter(t, service.store, before, "c1")
		if len(refused) != 1 {
			t.Fatalf("the settlement appended the block.invalid events %+v of c1, want one", refused)
		}
		if !refused[0].actor.SameAs(SettlementActor) || !refused[0].disturbedBy.SameAs(SettlementActor) {
			t.Errorf("the settlement's block.invalid names %+v, disturbed by %+v, want %+v for both", refused[0].actor, refused[0].disturbedBy, SettlementActor)
		}
		release()
	})
	t.Run("on a closed issue", func(t *testing.T) {
		t.Parallel()
		service, artifactID, _ := newClosedAskServiceOnFake(t)
		ctx := context.Background()
		seedServiceText(t, service, artifactID, "Context.\n")
		settleCurrentGeneration(t, service, artifactID)
		if err := service.warmLiveDocument(ctx, artifactID); err != nil {
			t.Fatalf("load the document's room while DOC-1 is open: %v", err)
		}
		closeDOC1Ahead(t, service.store)
		service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "alice@example.com"})
		editAsPeer(t, service, artifactID, replaceRun("Context.", "Context, typed by alice."))
		service.removeConnection(artifactID, 1)
		waitForLandedAppends(t, service, artifactID)
		stopEditTimerBeforeResumption(service, artifactID)
		service.addConnection(artifactID, 2, model.Actor{Kind: "user", ID: "bob@example.com"})
		service.addConnection(artifactID, 3, model.Actor{Kind: "user", ID: "carol@example.com"})
		release := holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, replaceRun("typed by alice", "typed by alice, then by bob or carol"))
		settleNow(service, artifactID)
		if _, markdown, _ := latestDocumentVersion(t, service.store, artifactID); !strings.Contains(markdown, "bob or carol") {
			t.Fatalf("the closed issue's settlement left the latest version reading:\n%s\nwant it holding the edit no one person can be credited with", markdown)
		}
		if kept := keptClosedEditSource(t, service, artifactID); kept != nil {
			t.Errorf("the closed issue's settlement kept %+v as the document's closed edit source, want none: no one person can be credited with the edit it stored last", *kept)
		}
		release()
	})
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

// settleWithAnEditAfterTheFirstRead settles stampFixture's document with edit, bob's browser's,
// made once the settlement has read the room and taken its first credit and before its stamp
// (afterSettleRead), its update observer held once it has credited him (afterCreditUpdate), so it
// arms no settlement, which would leave the running one no version to write. edit changes the
// ask's question. It requires the settlement's version to hold alice's paragraph and bob's
// question and the room to hold no block left to stamp, and it requires the one ask.edited the
// settlement appends, taking bob's question, and the version itself to name bob. It answers the
// version's number and the release of the held observer.
func settleWithAnEditAfterTheFirstRead(t *testing.T, service *Service, artifactID string, ask model.Ask, bob model.Actor, edit func(*pmdoc.Node) *pmdoc.Node) (version int, release func()) {
	t.Helper()
	service.afterSettleRead = func(room string) {
		if room == artifactID && release == nil {
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, edit)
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
// over stampFixture, bob changes the indexed ask's question after the first read, and the
// settlement's stamp writes the id of alice's paragraph.
func TestAStampsReadNamesTheEditorOfAnEditMadeAfterTheSettlementsFirstRead(t *testing.T) {
	t.Parallel()
	service, artifactID, ask, bob := stampFixture(t)
	_, release := settleWithAnEditAfterTheFirstRead(t, service, artifactID, ask, bob, replaceRun("Should we ship?", "Should we ship on Monday?"))
	release()
}

// As above, for a stamp that writes nothing: bob's edit after the settlement's first read changes
// the indexed ask's question and stamps every id the document lacks, as a browser editor stamps
// the blocks it touches, so the settlement's stamp mints none, and the tree its stamp read is the
// one it reconciles and versions. The settlement stores the room's updates through that read and
// credits it, as it does any read it versions: the ask.edited and the version name bob, and the
// version records a head that holds his update.
func TestAStampThatWritesNothingNamesTheEditorOfAnEditMadeAfterTheSettlementsFirstRead(t *testing.T) {
	t.Parallel()
	service, artifactID, ask, bob := stampFixture(t)
	head := storedHead(t, service.store, artifactID)
	var stamped atomic.Value
	version, release := settleWithAnEditAfterTheFirstRead(t, service, artifactID, ask, bob, func(tree *pmdoc.Node) *pmdoc.Node {
		tree = replaceRun("Should we ship?", "Should we ship on Monday?")(tree)
		pmdoc.EnsureBlockIDs(tree)
		stamped.Store(tree.Children[len(tree.Children)-1].ID())
		return tree
	})
	tree := liveTree(t, service, artifactID)
	if id, _ := stamped.Load().(string); id == "" || tree.Children[len(tree.Children)-1].ID() != id {
		t.Fatalf("alice's paragraph carries id %q, want %q, bob's: this test is for a settlement whose stamp mints nothing", tree.Children[len(tree.Children)-1].ID(), id)
	}
	if cursor := settlementCursor(t, service.store, artifactID); cursor <= head {
		t.Errorf("version %d records the stored head %d, want one past %d: the version holds bob's update, which the settlement did not store", version, cursor, head)
	}
	release()
}

// A settlement that runs at the room's current generation while a live write is open, as an
// issue's close settles its documents (settleOwedNow), can read the room once the write has
// committed and its publish has reached the room, before the publish's own update observer has
// drained it, with a browser's update from before the publish still undelivered. Its read's drain
// then credits that update above the settlement's bound and closes the write's shadow window, so
// the publish arms no settlement, and once the write has finished the settlement goes on and stores
// the update itself. Bob typed into the paragraph the agent's replacement removes, so the shadow
// measures his update as no change (storedClasses), and the room's own append of it would write no
// author and name no editor. The version names the agent alone, as when the room stored the update
// first.
func TestASettlementNamesNoEditorOfAnUpdateItStoresAsNoChange(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	stopEditTimerBeforeResumption(service, artifactID)
	service.addConnection(artifactID, 1, storedOrderBob)
	typedHeld, publishHeld := make(chan chan struct{}, 1), make(chan chan struct{}, 1)
	var observed atomic.Int32
	service.beforeObserveUpdate = func(room string) {
		if room != artifactID {
			return
		}
		var held chan chan struct{}
		switch observed.Add(1) {
		case 1:
			held = typedHeld
		case 2:
			held = publishHeld
		default:
			return
		}
		proceed := make(chan struct{})
		held <- proceed
		<-proceed
	}
	room := service.srv.GetDoc(artifactID)
	_, typed := peerEdit(t, room, replaceRun("Second.", "Second, bob."))
	typedApplied := make(chan error, 1)
	var proceedTyped chan struct{}
	service.afterForkRead = onFirst(artifactID, func() {
		go func() { typedApplied <- crdt.ApplyUpdateV1(room, typed, "peer") }()
		proceedTyped = <-typedHeld
	})
	written := make(chan error, 1)
	go func() {
		_, err := joinedReplaceText(service, artifactID, "First.\n", storedOrderAgent)
		written <- err
	}()
	proceedPublish := testwait.Receive(t, "the agent's publish to reach its update observer", publishHeld)
	letTyped := sync.OnceFunc(func() { close(proceedTyped) })
	testcleanup.Add(t, letTyped)
	letPublish := sync.OnceFunc(func() { close(proceedPublish) })
	testcleanup.Add(t, letPublish)

	service.afterSettleRead = onFirst(artifactID, func() {
		letPublish()
		if err := testwait.Receive(t, "the agent's write to commit and publish", written); err != nil {
			t.Fatalf("the agent's write: %v", err)
		}
		state := service.room(artifactID)
		state.mu.Lock()
		open := state.liveWriter != nil
		state.mu.Unlock()
		if open {
			t.Fatal("the agent's write still holds the room after its commit returned")
		}
	})
	before := latestVersionNumber(t, service, artifactID)
	settleNow(service, artifactID)
	service.afterSettleRead = nil
	if latest := latestVersionNumber(t, service, artifactID); latest != before+1 {
		t.Fatalf("latest version = %d, want the settlement's version %d: this test is for a settlement that writes one", latest, before+1)
	}
	requireLatestVersionMarkdown(t, service, artifactID, "First.\n")
	if changes := storedContentChanges(t, service.store, artifactID); changes[len(changes)-1] {
		t.Fatalf("bob's update is stored as a content change (stored classes %v): this test is for an update the shadow measures as no change", changes)
	}
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Equal(authors, []model.Actor{storedOrderAgent}) {
		t.Errorf("the settlement's version lists %+v, want the agent alone: bob's stored update changes nothing", authors)
	}
	if actor := versionEventActor(t, service.store, artifactID, before+1); actor != storedOrderAgent {
		t.Errorf("the settlement's version names %+v, want the agent: bob's stored update changes nothing", actor)
	}
	letTyped()
	if err := testwait.Receive(t, "bob's update to finish applying", typedApplied); err != nil {
		t.Fatalf("bob's update: %v", err)
	}
}

// An edit a browser commits after a settlement's read, before that read's drain delivers what the
// room committed (OnReadPointDrainForTest), is past the read's commit position: the version holds
// none of it and names its author neither among its authors, nor as its editor, nor on its edit
// notice, although the edit's update observer credits it before the settlement takes the authors
// it lists. The observer is held once it has credited the edit (afterCreditUpdate), so it arms no
// settlement, which would leave the running one no version to write.
func TestAnEditCommittedAfterASettlementsReadIsInNoneOfItsVersion(t *testing.T) {
	t.Parallel()
	service, artifactID, alice, bob := aliceEditFixture(t, "First.\n\nSecond.\n")
	var landing atomic.Bool
	landing.Store(true)
	var release func()
	service.OnReadPointDrainForTest(func(room string) {
		if room == artifactID && landing.CompareAndSwap(true, false) {
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("Second.", "Second, bob."))
		}
	})
	testcleanup.Add(t, func() { service.OnReadPointDrainForTest(nil) })
	before := latestVersionNumber(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	if release == nil {
		t.Fatal("the settlement's read never reached its drain")
	}
	if latest := latestVersionNumber(t, service, artifactID); latest != before+1 {
		t.Fatalf("latest version = %d, want the settlement's version %d", latest, before+1)
	}
	requireNoneOfBob(t, service, artifactID, alice, bob, "First, alice.\n\nSecond.\n")
	if actor := versionEventActor(t, service.store, artifactID, before+1); actor != alice {
		t.Errorf("the settlement's version names %+v on its artifact.version event, want alice, whose write it holds last", actor)
	}
	release()
}

// agentVersionActor is the session whose versions the tests below take.
var agentVersionActor = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

// agentSnapshot is agentVersionActor's snapshot of artifactID with no write of its own in its
// transaction (captureLiveTextAndAuthors), committed.
func agentSnapshot(t *testing.T, service *Service, artifactID string) VersionResult {
	t.Helper()
	var snapshot VersionResult
	if err := joinedWrite(service, func(ctx context.Context) (err error) {
		snapshot, err = service.SnapshotVersion(ctx, artifactID, agentVersionActor)
		return err
	}); err != nil {
		t.Fatalf("the agent's snapshot: %v", err)
	}
	return snapshot
}

// agentWriteVersion is agentVersionActor's edit of "First, alice." and its named version of that
// write, in one transaction (captureWrite), committed.
func agentWriteVersion(t *testing.T, service *Service, artifactID string) model.Version {
	t.Helper()
	var named VersionResult
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "First, alice.", With: "First, alice and the agent."}}, agentVersionActor, nil); err != nil {
			return fmt.Errorf("apply the agent's edit: %w", err)
		}
		var err error
		named, err = service.NamedVersion(ctx, artifactID, "checkpoint", agentVersionActor)
		return err
	}); err != nil {
		t.Fatalf("the agent's edit and named version: %v", err)
	}
	return named.Version
}

// An agent's snapshot with no write of its own reads the room at a read point whose drain credits
// bob's edit, held before its update observer ran (beforeObserveUpdate), above the credit bound
// the snapshot loaded before that read, and the snapshot stores the edit and lists bob. Its edit
// notice names bob as the last editor, as it does when the room stored his edit first, and not
// alice, whose write came before his edit.
func TestASnapshotsNoticeNamesTheEditorOfAnEditItsReadCredits(t *testing.T) {
	t.Parallel()
	service, artifactID, _, bob := aliceEditFixture(t, "First.\n\nSecond.\n")
	release := holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, replaceRun("Second.", "Second, bob."))
	snapshot := agentSnapshot(t, service, artifactID)
	if !snapshot.Wrote || !slices.Contains(snapshot.Version.Authors, bob) {
		t.Fatalf("snapshot = %#v, want a version listing bob, whose edit it stored", snapshot)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob {
		t.Errorf("snapshot %d's edit notice names %+v as its last editor (named %t), want bob, whose edit it stored last", snapshot.Version.Number, notice.lastEditor, named)
	}
	release()
}

// An agent's named version of its own write lists bob when the write's fork read credits bob's
// edit, held before its update observer ran (beforeObserveUpdate), above the credit bound the
// write loaded before that read, and the transaction stores the edit ahead of the write. The
// version's edit notice names bob as the last editor: the agent, whose write is newer, is no
// person, and alice's write came before his edit.
func TestAWritesVersionNoticeNamesTheEditorOfAnEditItsForkReadCredits(t *testing.T) {
	t.Parallel()
	service, artifactID, _, bob := aliceEditFixture(t, "First.\n\nSecond.\n")
	release := holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, replaceRun("Second.", "Second, bob."))
	version := agentWriteVersion(t, service, artifactID)
	if !slices.Contains(version.Authors, bob) {
		t.Fatalf("named version authors = %#v, want bob among them, whose edit the transaction stored", version.Authors)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob {
		t.Errorf("version %d's edit notice names %+v as its last editor (named %t), want bob, whose edit it stored last", version.Number, notice.lastEditor, named)
	}
	release()
}

// As above, with bob's edit made once the write has loaded its credit bound and before its fork
// read (afterForkAuthorsTake), its update observer held once it has credited the edit
// (afterCreditUpdate): the credit is numbered above the bound, the fork read holds the edit, and
// the version's edit notice names bob as the last editor.
func TestAWritesVersionNoticeNamesTheEditorOfAnEditMadeBetweenItsCreditBoundAndForkRead(t *testing.T) {
	t.Parallel()
	service, artifactID, _, bob := aliceEditFixture(t, "First.\n\nSecond.\n")
	var release func()
	service.afterForkAuthorsTake = func(room string) {
		if room == artifactID && release == nil {
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("Second.", "Second, bob."))
		}
	}
	version := agentWriteVersion(t, service, artifactID)
	service.afterForkAuthorsTake = nil
	if release == nil {
		t.Fatal("the write never reached the window between its credit bound and its fork read")
	}
	if !slices.Contains(version.Authors, bob) {
		t.Fatalf("named version authors = %#v, want bob among them, whose edit the transaction stored", version.Authors)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob {
		t.Errorf("version %d's edit notice names %+v as its last editor (named %t), want bob, whose edit it stored last", version.Number, notice.lastEditor, named)
	}
	release()
}

// landOnReadDrain arms service to commit edit, a browser's, into artifactID's room at the next read
// point of that room, after the read and before its drain (OnReadPointDrainForTest), and answers
// whether it has.
func landOnReadDrain(t *testing.T, service *Service, artifactID string, edit func(*pmdoc.Node) *pmdoc.Node) (landed func() bool) {
	t.Helper()
	var armed atomic.Bool
	armed.Store(true)
	service.OnReadPointDrainForTest(func(room string) {
		if room == artifactID && armed.CompareAndSwap(true, false) {
			editAsPeer(t, service, artifactID, edit)
		}
	})
	testcleanup.Add(t, func() { service.OnReadPointDrainForTest(nil) })
	return func() bool { return !armed.Load() }
}

// requireNoneOfBob requires the latest version to read want, without bob's edit, which landed past
// the read that version holds, to name bob neither among its authors nor on its edit notice, and
// to name alice, whose write it holds last, as its notice's last editor: the editor its capture
// took (authorCapture.latest). A settlement's version names that editor on its artifact.version
// event too, which its test checks; an agent's version writes none in this package (the API
// appends it), so its notice is where the editor it took shows.
func requireNoneOfBob(t *testing.T, service *Service, artifactID string, alice, bob model.Actor, want string) {
	t.Helper()
	requireLatestVersionMarkdown(t, service, artifactID, want)
	if authors := latestVersionAuthors(t, service, artifactID); slices.Contains(authors, bob) {
		t.Errorf("the version lists %+v, want no bob: his edit is not in it", authors)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != alice || slices.Contains(notice.editors, bob.ID) {
		t.Errorf("the edit notice names %v with %+v last (named %t), want alice last and no bob: his edit is not in the version", notice.editors, notice.lastEditor, named)
	}
}

// An edit a browser commits after a write's fork read, before that read's drain delivers what the
// room committed (OnReadPointDrainForTest), is past the read's commit position: the write's named
// version holds none of it and names its author neither among its authors, nor as its editor, nor
// on its edit notice, although the edit's update observer credits it before the version takes the
// authors it lists.
func TestAnEditCommittedAfterAWritesForkReadIsInNoneOfItsVersion(t *testing.T) {
	t.Parallel()
	service, artifactID, alice, bob := aliceEditFixture(t, "First.\n\nSecond.\n")
	landed := landOnReadDrain(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	agentWriteVersion(t, service, artifactID)
	if !landed() {
		t.Fatal("the write's fork read never reached its drain")
	}
	requireNoneOfBob(t, service, artifactID, alice, bob, "First, alice and the agent.\n\nSecond.\n")
}

// As above, for an agent's snapshot with no write of its own: an edit a browser commits after the
// snapshot's read and before that read's drain is in none of the snapshot.
func TestAnEditCommittedAfterASnapshotsReadIsInNoneOfItsVersion(t *testing.T) {
	t.Parallel()
	service, artifactID, alice, bob := aliceEditFixture(t, "First.\n\nSecond.\n")
	landed := landOnReadDrain(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	snapshot := agentSnapshot(t, service, artifactID)
	if !landed() || !snapshot.Wrote {
		t.Fatalf("the snapshot's read reached its drain = %t, snapshot = %#v, want both", landed(), snapshot)
	}
	requireNoneOfBob(t, service, artifactID, alice, bob, "First, alice.\n\nSecond.\n")
}

// retypeRunAsPeer is the update a browser synced from room sends when it deletes the text run
// reading text and types the same text in its place: room renders no change, while a state that
// changed the run before the update holds the retyped text beside that change.
func retypeRunAsPeer(t *testing.T, room *crdt.Doc, text string) []byte {
	t.Helper()
	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("sync the peer from the room: %v", err)
	}
	synced := peer.StateVector()
	var run *crdt.YXmlText
	var find func(children []crdt.XMLNode)
	find = func(children []crdt.XMLNode) {
		for _, child := range children {
			switch node := child.(type) {
			case *crdt.YXmlText:
				if run == nil && node.ToString() == text {
					run = node
				}
			case *crdt.YXmlElement:
				find(node.Children())
			}
		}
	}
	find(peer.GetXmlFragment(fragmentName).Children())
	if run == nil {
		t.Fatalf("the peer's document holds no text run reading %q", text)
	}
	peer.Transact(func(txn *crdt.Transaction) {
		run.Delete(txn, 0, run.Len())
		run.Insert(txn, 0, text, nil)
	})
	return crdt.EncodeStateAsUpdateV1(peer, synced)
}

// agentWriteRace is how bob's browser update and an agent's live write of the paragraph "Second."
// meet in a room (raceAnAgentWrite): update is bob's, made on the room as the write's fork read
// finds it, and write is the agent's.
type agentWriteRace struct {
	update func(t *testing.T, room *crdt.Doc) []byte
	write  func(service *Service, artifactID string) error
}

// retypedUnderAReplacement has bob delete the run "Second." and type it again while the agent
// replaces "Second." with "Second, agent.". The room renders bob's update as no change, so it
// records the peers connected for the write's shadow (unchangedCredit); stored after the write,
// the update leaves bob's text beside the agent's, which the shadow measures as a change, so
// whoever stores it stores it with bob's credit (storedClasses).
var retypedUnderAReplacement = agentWriteRace{
	update: func(t *testing.T, room *crdt.Doc) []byte { return retypeRunAsPeer(t, room, "Second.") },
	write: func(service *Service, artifactID string) error {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Second.", With: "Second, agent."}}, agentVersionActor, nil)
		return err
	},
}

// typedUnderARemoval has bob type into the paragraph "Second." while the agent removes it. The
// room renders bob's update as a change, and its update observer credits him at once (an F
// credit), before any later read loads its credit bound; stored after the write, his typing lands
// inside the removed paragraph, which the shadow measures as no change, so whoever stores the
// update stores it with no credit (storedClasses).
var typedUnderARemoval = agentWriteRace{
	update: func(t *testing.T, room *crdt.Doc) []byte {
		_, typed := peerEdit(t, room, replaceRun("Second.", "Second, bob."))
		return typed
	},
	write: func(service *Service, artifactID string) error {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "delete", Find: "Second."}}, agentVersionActor, nil)
		return err
	},
}

// underAnAgentWrite is a document whose pending row names alice, whose committed write came last
// before the agent's, with race run over it (raceAnAgentWrite). It answers bob.
func underAnAgentWrite(t *testing.T, race agentWriteRace) (*Service, string, model.Actor) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, gated := newGatedServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	return service, artifactID, raceAnAgentWrite(t, service, gated, artifactID, race)
}

// raceAnAgentWrite runs race in artifactID's room: bob, alone connected, applies race.update after
// the agent's fork read (afterForkRead), and race.write commits and publishes. The room's own
// append of bob's update is held (gatedAppends), so the update is still unstored once the write
// has finished, and the write's shadow is still the room's. It answers bob.
func raceAnAgentWrite(t *testing.T, service *Service, gated *gatedAppends, artifactID string, race agentWriteRace) model.Actor {
	t.Helper()
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)
	room := service.srv.GetDoc(artifactID)
	update := race.update(t, room)
	gated.hold()
	service.afterForkRead = onFirst(artifactID, func() {
		if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
			t.Errorf("apply bob's update to the room: %v", err)
		}
	})
	if err := race.write(service, artifactID); err != nil {
		t.Fatalf("the agent's write: %v", err)
	}
	service.afterForkRead = nil
	return bob
}

// A version that stores a browser's update itself, which the room measured as no change and a live
// write's shadow as a change, names the update's editor as the room's own append of it would: that
// append writes the credit the room recorded for the shadow (documentUpdateClass.roomCredit), whose
// edit source becomes the document's latest editor and latest person sender. Over
// underAnAgentWrite with retypedUnderAReplacement, an agent's snapshot with no write of its own
// names bob as its edit notice's last editor, and a settlement names bob on its version and its
// notice.
func TestAVersionOfAnUpdateTheShadowMeasuresAsAChangeNamesItsEditor(t *testing.T) {
	t.Parallel()
	t.Run("a snapshot with no write of its own", func(t *testing.T) {
		t.Parallel()
		service, artifactID, bob := underAnAgentWrite(t, retypedUnderAReplacement)
		snapshot := agentSnapshot(t, service, artifactID)
		if !snapshot.Wrote || !slices.Contains(snapshot.Version.Authors, bob) {
			t.Fatalf("snapshot = %#v, want a version listing bob: it stored his update as a change", snapshot)
		}
		if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob {
			t.Errorf("snapshot %d's edit notice names %+v as its last editor (named %t), want bob, whose update it stored last", snapshot.Version.Number, notice.lastEditor, named)
		}
	})
	t.Run("a settlement", func(t *testing.T) {
		t.Parallel()
		service, artifactID, bob := underAnAgentWrite(t, retypedUnderAReplacement)
		before := latestVersionNumber(t, service, artifactID)
		settleNow(service, artifactID)
		if latest := latestVersionNumber(t, service, artifactID); latest != before+1 || !slices.Contains(latestVersionAuthors(t, service, artifactID), bob) {
			t.Fatalf("latest version = %d listing %+v, want the settlement's version %d listing bob: it stored his update as a change", latest, latestVersionAuthors(t, service, artifactID), before+1)
		}
		if actor := versionEventActor(t, service.store, artifactID, before+1); actor != bob {
			t.Errorf("the settlement's version names %+v, want bob, whose update it stored last", actor)
		}
		if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob {
			t.Errorf("the settlement's edit notice names %+v as its last editor (named %t), want bob, whose update it stored last", notice.lastEditor, named)
		}
	})
}

// A version that stores a browser's update itself, which the room measured as a change and a live
// write's shadow measures as no change, takes no credit for it, even the one its update observer
// gave within the version's credit bound: it takes the credit it stores the update with, none, as
// the room's own append of the update would, which writes no author and leaves the row's editor
// as it was, while the update's in-flight credit lands with it (storedClasses, markStored). Over
// underAnAgentWrite with typedUnderARemoval, the version lists the agent and alice, the authors
// the committed writes left pending, and its edit notice names alice, the document's latest person
// sender, as its last editor; a settlement's artifact.version event names the agent, the editor
// the row names, whose write came last (a snapshot writes no artifact.version event). None of them
// names bob, whose typing the agent's write removed.
func TestAVersionTakesNoCreditWithinItsBoundForAnUpdateItStoresAsNoChange(t *testing.T) {
	t.Parallel()
	t.Run("a snapshot with no write of its own", func(t *testing.T) {
		t.Parallel()
		service, artifactID, _ := underAnAgentWrite(t, typedUnderARemoval)
		if snapshot := agentSnapshot(t, service, artifactID); !snapshot.Wrote {
			t.Fatalf("snapshot = %#v, want a version", snapshot)
		}
		requireAVersionOfAnUpdateStoredAsNoChange(t, service, artifactID)
	})
	t.Run("a settlement", func(t *testing.T) {
		t.Parallel()
		service, artifactID, _ := underAnAgentWrite(t, typedUnderARemoval)
		before := latestVersionNumber(t, service, artifactID)
		settleNow(service, artifactID)
		if latest := latestVersionNumber(t, service, artifactID); latest != before+1 {
			t.Fatalf("latest version = %d, want the settlement's version %d", latest, before+1)
		}
		requireAVersionOfAnUpdateStoredAsNoChange(t, service, artifactID)
		if actor := versionEventActor(t, service.store, artifactID, before+1); actor != agentVersionActor {
			t.Errorf("the settlement's version names %+v on its artifact.version event, want the agent: bob's stored update changes nothing", actor)
		}
	})
}

// requireAVersionOfAnUpdateStoredAsNoChange requires the latest version, over underAnAgentWrite
// with typedUnderARemoval, to hold the agent's removal with bob's update stored last as no change,
// to list the agent and alice, and to name alice as its edit notice's last editor.
func requireAVersionOfAnUpdateStoredAsNoChange(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	requireLatestVersionMarkdown(t, service, artifactID, "First, alice.\n")
	if changes := storedContentChanges(t, service.store, artifactID); changes[len(changes)-1] {
		t.Fatalf("bob's update is stored as a content change (stored classes %v): this test is for an update the shadow measures as no change", changes)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	if authors, want := latestVersionAuthors(t, service, artifactID), []model.Actor{agentVersionActor, alice}; !slices.Equal(authors, want) {
		t.Errorf("the version lists %+v, want %+v: bob's stored update changes nothing", authors, want)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != alice {
		t.Errorf("the edit notice names %+v as its last editor (named %t), want alice: bob's stored update changes nothing", notice.lastEditor, named)
	}
}

// A browser's update the room commits once a version's capture has read the updates its
// transaction stores itself and let go of the room's state lock (beforeCaptureMeasure) is past the
// version's read, as an edit committed after the read and before the capture is
// (TestAnEditCommittedAfterASettlementsReadIsInNoneOfItsVersion). The read's commit position and
// credit sequence were fixed before the read, and the capture took the updates its transaction
// stores before it let the lock go (readCreditBound), so the new update is none of them, its
// credit, observed after the bound, is not taken (takenCreditsLocked), and the transaction does
// not store it (Ledger.flushThrough stores through the read's position). Over underAnAgentWrite
// with retypedUnderAReplacement, carol's update, committed in that window of the settlement's
// first capture, is in none of the version: it lists the agent, alice and bob - the authors the
// committed writes left pending and the credit bob's stored update is stored with - and names bob,
// whose update it stores last, on its artifact.version event and as its edit notice's last
// editor; its text lacks carol's. Her update's observer is held once it has credited her
// (afterCreditUpdate), so it arms no settlement, which would leave the running one no version to
// write.
func TestAnUpdateCommittedBeforeACaptureMeasuresIsInNoneOfItsVersion(t *testing.T) {
	t.Parallel()
	service, artifactID, bob := underAnAgentWrite(t, retypedUnderAReplacement)
	alice := model.Actor{Kind: "user", ID: "alice"}
	carol := model.Actor{Kind: "user", ID: "carol"}
	var landing atomic.Bool
	landing.Store(true)
	var release func()
	service.beforeCaptureMeasure = func(room string) {
		if room != artifactID || !landing.CompareAndSwap(true, false) {
			return
		}
		service.addConnection(artifactID, 2, carol)
		service.removeConnection(artifactID, 1)
		release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("First, alice.", "First, alice and carol."))
	}
	before := latestVersionNumber(t, service, artifactID)
	settleNow(service, artifactID)
	if release == nil {
		t.Fatal("the settlement's capture never let go of the room's state lock before it measured the update it stores")
	}
	if latest := latestVersionNumber(t, service, artifactID); latest != before+1 {
		t.Fatalf("latest version = %d, want the settlement's version %d", latest, before+1)
	}
	if _, markdown, _ := latestDocumentVersion(t, service.store, artifactID); strings.Contains(markdown, "carol") {
		t.Fatalf("the settlement's version reads %q, want it without carol's update, committed after its read", markdown)
	}
	if authors, want := latestVersionAuthors(t, service, artifactID), []model.Actor{agentVersionActor, alice, bob}; !slices.Equal(authors, want) {
		t.Errorf("the version lists %+v, want %+v: carol's update is past its read", authors, want)
	}
	if actor := versionEventActor(t, service.store, artifactID, before+1); actor != bob {
		t.Errorf("the version names %+v on its artifact.version event, want bob, whose update it stored last", actor)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob || slices.Contains(notice.editors, carol.ID) {
		t.Errorf("the edit notice names %v with %+v last (named %t), want bob last and no carol: her update is past the version's read", notice.editors, notice.lastEditor, named)
	}
	release()
}

// answeredAskDocument is a gated service's document "First.\n\n<ask ship>\nSecond.\n", settled, so
// its block index holds the ask block, whose ask alice has answered on its node and row, as the
// answer route does. It answers the service, its gate, the document and the ask's id.
func answeredAskDocument(t *testing.T) (*Service, *gatedAppends, string, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, gated := newGatedServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "First.\n\n"+aboveBoundAsk+"\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	ask := blockAskOn(t, service, artifactID, "ship")
	text := "Ship it."
	answerAskOnItsNode(t, service, ask.ID, model.AskAnswer{User: "alice", Selected: []string{}, Text: &text, At: time.Now().UTC()})
	return service, gated, artifactID, ask.ID
}

// uploadHoldingRemoval uploads markdown to artifactID as the agent (ReplaceText) and answers the
// person the upload's transaction holds the room's removal of the answered ask askID as
// (holdRoomRemovals), "" where it holds none, and whether the upload changed the document. Both
// are read before the transaction commits, off its ledger, where the version that states a
// removal takes it from, and off its live write.
func uploadHoldingRemoval(t *testing.T, service *Service, artifactID, markdown, askID string) (person string, changed bool) {
	t.Helper()
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ReplaceText(ctx, artifactID, markdown, agentVersionActor, nil); err != nil {
			return err
		}
		person = ledgerFrom(ctx).removals[artifactID][askID].person
		write := joinedLiveWrite(ctx, artifactID)
		changed = write != nil && len(write.updates) > 0
		return nil
	}); err != nil {
		t.Fatalf("the agent's upload: %v", err)
	}
	return person, changed
}

// A write that changes nothing stores none of the room's updates, so its read of the room's
// pending authors for its removals (pendingRoomAuthors, holdRoomRemovals) meets an update its read
// holds whose own append has written no row yet: here bob's browser deletion of an answered ask's
// block, committed between the write's credit bound and its fork read (afterForkAuthorsTake), so
// credited above that bound. That read takes the update's credit as a capture of the same read
// takes it (readCreditBound, takenCreditsLocked), so the removal is held as bob's, as it is once
// the room has stored his deletion, and not as carol's, whose committed write the pending row
// names. The write is the agent's upload of the document as it stands, a write that changes
// nothing, as the decisions step's restore reads the decisions document
// (holdDecisionsRoomRemovals). The room's own append of bob's deletion is held (gatedAppends).
func TestAWriteThatChangesNothingHoldsARemovalCreditedAboveItsBoundAsItsEditors(t *testing.T) {
	t.Parallel()
	service, gated, artifactID, ask := answeredAskDocument(t)
	carol := model.Actor{Kind: "user", ID: "carol"}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "First, carol."}}, carol, nil); err != nil {
		t.Fatalf("carol's edit: %v", err)
	}
	service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "bob"})
	gated.hold()
	var deleted atomic.Bool
	service.afterForkAuthorsTake = func(room string) {
		if room == artifactID && deleted.CompareAndSwap(false, true) {
			editAsPeer(t, service, artifactID, removeBlockWithID("ship"))
		}
	}
	person, changed := uploadHoldingRemoval(t, service, artifactID, "First, carol.\n\nSecond.\n", ask)
	service.afterForkAuthorsTake = nil
	if !deleted.Load() || changed {
		t.Fatalf("bob's deletion landed between the bound and the fork read = %t, the upload changed the document = %t, want true and false: this test is for a write that changes nothing", deleted.Load(), changed)
	}
	if person != "bob" {
		t.Errorf("the upload held the removal of the answered ask %s as %q, want bob, whose deletion its read credited above its bound", ask, person)
	}
}

// A write's read of the room's pending authors for its removals takes, for each update its
// transaction stores, the credit it stores the update with, as a capture of the same read does:
// none for an update an earlier write's shadow measures as no change, whose in-flight credit,
// observed before the write's credit bound, names someone the room's own append of the update
// would not. Here carol's browser deleted an answered ask's block and her append landed, so the
// pending row names her; then bob typed into the paragraph an agent's write removes
// (raceAnAgentWrite with typedUnderARemoval), and his update is still unstored. The agent's next
// upload stores it, and holds carol's removal as hers, not as bob's, whose typing changed nothing.
func TestAWriteHoldsNoRemovalAsTheEditorOfAnUpdateItStoresAsNoChange(t *testing.T) {
	t.Parallel()
	service, gated, artifactID, ask := answeredAskDocument(t)
	service.addConnection(artifactID, 2, model.Actor{Kind: "user", ID: "carol"})
	editAsPeer(t, service, artifactID, removeBlockWithID("ship"))
	service.removeConnection(artifactID, 2)
	waitForLandedAppends(t, service, artifactID)
	raceAnAgentWrite(t, service, gated, artifactID, typedUnderARemoval)
	person, changed := uploadHoldingRemoval(t, service, artifactID, "First.\n\nThird.\n", ask)
	if !changed {
		t.Fatal("the agent's upload changed nothing: this test is for a write that stores bob's update")
	}
	if person != "carol" {
		t.Errorf("the upload held the removal of the answered ask %s as %q, want carol, who deleted its block: bob's update it stores changes nothing", ask, person)
	}
}
