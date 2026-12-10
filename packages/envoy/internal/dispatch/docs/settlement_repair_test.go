package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// While another build serves, settlement repairs an ask block's server-owned attributes - the
// answer written into the block for the release before's pages (rollWindowAskAttributes) - into
// the document as it stands when the repair is written, not into the tree settlement read before
// its database work: a paragraph a browser edits in between keeps the edit, and the stored
// document and the version the settlement writes hold both (LEGION-479).
func TestSettlementRepairKeepsAnEditMadeAfterItsRead(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	serveTwoBuilds(t, service.store)
	holdRoomsResident(t, service)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext before.\n")
	service.settleRoom(artifactID, 0)
	answer := answerBlockAsk(t, service, artifactID)

	var edited atomic.Bool
	service.afterSettleReconcile = func(room string) {
		if room == artifactID && edited.CompareAndSwap(false, true) {
			editAsPeer(t, service, artifactID, replaceRun("Context before.", "Context after."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if !edited.Load() {
		t.Fatal("settlement never reached the window between its read and its repair")
	}

	want := ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"" +
		answer.At.Format(time.RFC3339Nano) + "\" selected=\"[]\"}\nShip it?\n:::\n\nContext after.\n"
	waitForDocumentText(t, service, artifactID, want)
	waitForPersistedProofText(t, service.store, artifactID, want)
	requireLatestVersionMarkdown(t, service, artifactID, want)
}

// The same race on the block-id stamp: a settlement that stamped ids and then sees a peer's edit
// before it versions writes the version of the document as it stands, the edit included, rather
// than of the tree its stamp read (LEGION-479).
func TestSettlementStampVersionKeepsAnEditMadeAfterItsRead(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	holdRoomsResident(t, service)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "added"))

	var edited atomic.Bool
	service.afterSettleReconcile = func(room string) {
		if room == artifactID && edited.CompareAndSwap(false, true) {
			editAsPeer(t, service, artifactID, replaceRun("before", "before, edited"))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if !edited.Load() {
		t.Fatal("settlement never reached the window between its stamp and its version")
	}

	const want = "before, edited\n\nadded\n"
	waitForDocumentText(t, service, artifactID, want)
	requireNoSuppressedSlots(t, service, artifactID, "after the stamp")
	waitForPersistedProofText(t, service.store, artifactID, want)
	requireLatestVersionMarkdown(t, service, artifactID, want)
}

// A settlement whose room is replaced while it does its database work - the room's last browser
// left, and its repair's write loaded the room again from the store - writes nothing into the
// replacement: its version is read from the document it held, which would never get the repair.
// The settlement the replacement's load arms versions the document with the repair (LEGION-479).
// The repair is the answer settlement writes into the block while another build serves.
func TestSettlementWhoseRoomWasReplacedLeavesTheDocumentToTheReplacement(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	serveTwoBuilds(t, service.store)
	holdRoomsResident(t, service)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext before.\n")
	service.settleRoom(artifactID, 0)
	answer := answerBlockAsk(t, service, artifactID)
	editAsPeer(t, service, artifactID, replaceRun("Context before.", "Context after."))

	held := service.srv.GetDoc(artifactID)
	var replaced atomic.Bool
	service.afterSettleReconcile = func(room string) {
		if room != artifactID || !replaced.CompareAndSwap(false, true) {
			return
		}
		// This raw ygo close stands in for the idle sweep, which can evict the idle room between
		// settlement's read and repair because no Server.Apply holds it then.
		go func() { _ = service.srv.Server.CloseRoom(room, true) }()
		testwait.Until(t, "the raw close to take the idle room out of ygo's map", func() (bool, bool) {
			removed := service.srv.GetDoc(room) != held
			return removed, removed
		})
	}
	settleCurrentGeneration(t, service, artifactID)
	if !replaced.Load() {
		t.Fatal("settlement never reached the window between its read and its repair")
	}
	service.afterSettleReconcile = nil
	settleCurrentGeneration(t, service, artifactID)

	want := ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"" +
		answer.At.Format(time.RFC3339Nano) + "\" selected=\"[]\"}\nShip it?\n:::\n\nContext after.\n"
	waitForDocumentText(t, service, artifactID, want)
	waitForPersistedProofText(t, service.store, artifactID, want)
	requireLatestVersionMarkdown(t, service, artifactID, want)
}

// A settlement that repairs a block - the answer it writes into the block while another build
// serves - versions the document as it stands after its repairs, so the version holds an edit a
// browser made during the settlement's database work. It credits that edit's author too: the
// edit's own settlement finds the document already versioned and writes no version that could
// credit them (LEGION-479).
func TestSettlementRepairCreditsTheAuthorOfAnEditItsVersionHolds(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	serveTwoBuilds(t, service.store)
	holdRoomsResident(t, service)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext before.\n")
	service.settleRoom(artifactID, 0)
	answerBlockAsk(t, service, artifactID)
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)

	var edited atomic.Bool
	service.afterSettleReconcile = func(room string) {
		if room == artifactID && edited.CompareAndSwap(false, true) {
			editAsPeer(t, service, artifactID, replaceRun("Context before.", "Context after."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if !edited.Load() {
		t.Fatal("settlement never reached the window between its read and its repair")
	}
	versioned := latestVersionNumber(t, service, artifactID)
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Contains(authors, bob) {
		t.Fatalf("version %d authors = %#v, want bob, whose edit it holds", versioned, authors)
	}

	service.afterSettleReconcile = nil
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionNumber(t, service, artifactID); latest != versioned {
		t.Fatalf("latest version = %d, want %d: the edit's own settlement versioned it again", latest, versioned)
	}
}

// An edit a browser makes after a repairing settlement has read the tree its version is rendered
// from - while that version renders - is not in the version, so the version does not credit its
// author. The version the edit's own settlement writes holds it and credits them (LEGION-479).
// The repair is the answer settlement writes into the block while another build serves.
func TestSettlementRepairCreditsNoAuthorOfAnEditMadeWhileItsVersionRenders(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	serveTwoBuilds(t, service.store)
	holdRoomsResident(t, service)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext before.\n")
	service.settleRoom(artifactID, 0)
	answer := answerBlockAsk(t, service, artifactID)
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)

	var edited atomic.Bool
	service.afterSettleVersionRead = func(room string) {
		if room == artifactID && edited.CompareAndSwap(false, true) {
			editAsPeer(t, service, artifactID, replaceRun("Context before.", "Context after."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if !edited.Load() {
		t.Fatal("settlement never reached the window between its version's read and its render")
	}
	repaired := ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"" +
		answer.At.Format(time.RFC3339Nano) + "\" selected=\"[]\"}\nShip it?\n:::\n\n"
	repairVersion, authors := requireLatestVersionMarkdown(t, service, artifactID, repaired+"Context before.\n")
	if slices.Contains(authors, bob) {
		t.Fatalf("version %d authors = %#v, want no bob, whose edit it lacks", repairVersion, authors)
	}

	service.afterSettleVersionRead = nil
	settleCurrentGeneration(t, service, artifactID)
	editVersion, authors := requireLatestVersionMarkdown(t, service, artifactID, repaired+"Context after.\n")
	if editVersion != repairVersion+1 {
		t.Fatalf("latest version = %d, want %d, the edit's own", editVersion, repairVersion+1)
	}
	if !slices.Contains(authors, bob) {
		t.Fatalf("version %d authors = %#v, want bob, whose edit it holds", editVersion, authors)
	}
}

// latestVersionAuthors is the authors the document's latest version credits.
func latestVersionAuthors(t *testing.T, service *Service, artifactID string) []model.Actor {
	t.Helper()
	var raw []byte
	if err := service.store.Pool.QueryRow(context.Background(), `
		select authors from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&raw); err != nil {
		t.Fatalf("read the latest document version's authors: %v", err)
	}
	var authors []model.Actor
	if err := json.Unmarshal(raw, &authors); err != nil {
		t.Fatalf("decode the latest document version's authors: %v", err)
	}
	return authors
}

// A repairing settlement's version holds a browser's edit the room took during the settlement's
// database work, and the settlement stores that edit's update itself, in the room's commit order:
// before the repair the room committed after it (storeRepair), and before the version
// (Ledger.flushThrough). The edit's own append waits on the document's lock the settlement holds,
// so the update is unstored when the repair is appended. The version never stands ahead of the
// store - the stored updates through its doc_update_version fold to its text, whatever becomes of
// the edit's own append - and the edit's own settlement finds the document already versioned
// (LEGION-479). The repair is the answer settlement writes into the block while another build
// serves.
func TestSettlementStoresAnEditItsRepairedVersionHoldsBeforeTheRepair(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	serveTwoBuilds(t, service.store)
	holdRoomsResident(t, service)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext before.\n")
	service.settleRoom(artifactID, 0)
	answer := answerBlockAsk(t, service, artifactID)

	var edited atomic.Bool
	service.afterSettleReconcile = func(room string) {
		if room == artifactID && edited.CompareAndSwap(false, true) {
			editAsPeer(t, service, artifactID, replaceRun("Context before.", "Context after."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	service.afterSettleReconcile = nil
	if !edited.Load() {
		t.Fatal("settlement never reached the window between its read and its repair")
	}
	want := ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"" +
		answer.At.Format(time.RFC3339Nano) + "\" selected=\"[]\"}\nShip it?\n:::\n\nContext after.\n"
	versioned, _ := requireLatestVersionMarkdown(t, service, artifactID, want)
	assertStoredOrder(t, service, artifactID)

	settleCurrentGeneration(t, service, artifactID)
	waitForPersistedProofText(t, service.store, artifactID, want)
	if latest := latestVersionNumber(t, service, artifactID); latest != versioned {
		t.Fatalf("latest version = %d, want %d, which already held the edit", latest, versioned)
	}
}

// requireLatestVersionMarkdown requires the latest version to hold want and returns its number and authors.
func requireLatestVersionMarkdown(t *testing.T, service *Service, artifactID, want string) (int, []model.Actor) {
	t.Helper()
	number, markdown, authors := latestDocumentVersion(t, service.store, artifactID)
	if markdown != want {
		t.Fatalf("latest version markdown = %q, want %q", markdown, want)
	}
	return number, authors
}

// A browser that deletes the ask block settlement is repairing, between the reconciliation and its
// write, keeps the deletion: the repair finds no block to write into, so the settlement wrote nothing
// into the room and leaves the moved document, versions included, to the settlement the deletion
// scheduled. The repair's transaction changes nothing, so it commits no update and its slot is
// cancelled (applySuppressed): no slot is left to hold the room's persistence worker.
func TestSettlementRepairOfAnAskAPeerDeletedWritesNothing(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	holdRoomsResident(t, service)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext.\n")
	service.settleRoom(artifactID, 0)
	answerBlockAsk(t, service, artifactID)
	versionsBefore := latestVersionNumber(t, service, artifactID)

	var deleted atomic.Bool
	service.afterSettleReconcile = func(room string) {
		if room == artifactID && deleted.CompareAndSwap(false, true) {
			editAsPeer(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children = tree.Children[1:]
				return tree
			})
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if !deleted.Load() {
		t.Fatal("settlement never reached the window between its read and its repair")
	}

	// The deletion was made inside settlement, after its initial append drain.
	waitForLandedAppends(t, service, artifactID)
	waitForDocumentText(t, service, artifactID, "Context.\n")
	requireNoSuppressedSlots(t, service, artifactID, "after the repair")
	waitForPersistedProofText(t, service.store, artifactID, "Context.\n")
	if versions := latestVersionNumber(t, service, artifactID); versions != versionsBefore {
		t.Fatalf("latest version = %d, want %d: the settlement versioned the ask block the peer deleted", versions, versionsBefore)
	}
}

func latestVersionNumber(t *testing.T, service *Service, artifactID string) int {
	t.Helper()
	var latest int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce(max(number), 0) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&latest); err != nil {
		t.Fatalf("read the latest document version: %v", err)
	}
	return latest
}

// A settlement takes a suppression slot before it stamps block ids, and the stamp it then writes
// can find the ids already repaired - here by another writer between settlement's read and its
// write. That slot is released every time: one nothing finishes or discards holds the room's
// persistence worker at the next update it is handed, and every later update of the room with it
// (LEGION-479).
func TestSettlementReleasesTheSlotOfAStampTheDocumentNoLongerNeeds(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)

	var stampFirst atomic.Bool
	service.afterSettleRead = func(room string) {
		if room == artifactID && stampFirst.CompareAndSwap(true, false) {
			// Another writer identifies the block first, as an agent's edit stamps every block
			// it addresses.
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				pmdoc.EnsureBlockIDs(tree)
				return tree
			})
		}
	}
	want := "before\n"
	for round := range 5 {
		paragraph := fmt.Sprintf("round %d", round)
		editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, paragraph))
		want += "\n" + paragraph + "\n"
		stampFirst.Store(true)
		settleCurrentGeneration(t, service, artifactID)
		if stampFirst.Load() {
			t.Fatalf("round %d: settlement never reached the window between its read and its stamp", round)
		}
		requireNoSuppressedSlots(t, service, artifactID, fmt.Sprintf("round %d", round))
	}
	waitForPersistedProofText(t, service.store, artifactID, want)
}

// The block-id backfill decides from a read of a document that it needs stamping, then stamps the
// document as it stands, which another writer can have stamped in between. That stamp's transaction
// writes nothing and still reports an update; the backfill holds it from the room's persistence as
// it holds every stamp it writes, so the room stores no row for it, least of all one recording a
// content change, for which the next settlement would version a document nobody edited
// (LEGION-479).
func TestBackfillStoresNothingForAStampTheDocumentNoLongerNeeds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	service := newSeamService(t, Deps{Store: database, Events: events.NewBroker(), Settle: stagedAhead})
	alignLatestVersionWithUpdates(t, service, artifactID)

	var stampedFirst atomic.Bool
	service.afterBackfillRead = func(room string) {
		if room == artifactID && stampedFirst.CompareAndSwap(false, true) {
			// Another writer identifies the block first, as an agent's edit stamps every block it
			// addresses.
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				pmdoc.EnsureBlockIDs(tree)
				return tree
			})
		}
	}
	ctx := testwait.Context(t)
	reports, err := service.BackfillBlockIDs(ctx)
	if err != nil {
		t.Fatalf("backfill documents: %v", err)
	}
	if !stampedFirst.Load() {
		t.Fatal("the backfill never reached the window between its read and its stamp")
	}
	if len(reports) != 1 || reports[0].Err != nil || reports[0].Stamped != 0 {
		t.Fatalf("backfill reports = %#v, want the one document, stamping nothing", reports)
	}
	requireNoSuppressedSlots(t, service, artifactID, "after the backfill")

	// The room hands its persistence its updates in order, so once an update written after the
	// backfill is stored, so is anything the backfill left the room to store. The marker gives the
	// paragraph another block id, which no rendering carries, so its update is no content change,
	// and its bytes are its own: an update that wrote nothing has the same bytes as any other that
	// wrote nothing, and would take the marker's classification.
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Attrs.BlockID = pmdoc.Some("marker")
		return tree
	})
	if err := service.waitForPendingUpdates(ctx, artifactID); err != nil {
		t.Fatalf("wait for the room's updates to reach persistence: %v", err)
	}
	if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
		t.Fatalf("wait for the room's updates to become durable: %v", err)
	}
	if rows := contentRowsPastLatestVersion(t, database, artifactID); rows != 0 {
		t.Fatalf("the backfill left %d content-class rows past the latest version's cursor; it wrote nothing", rows)
	}
}

// A settlement that both stamps block ids and repairs an ask block - the answer it writes into the
// block while another build serves - writes two updates into the room, and the room's persistence
// worker is handed each on its own. Both are held from it and released once each reaches it
// (LEGION-479).
func TestSettlementThatStampsAndRepairsReleasesItsSlots(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	serveTwoBuilds(t, service.store)
	holdRoomsResident(t, service)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n")
	service.settleRoom(artifactID, 0)
	for round := range 3 {
		answerBlockAsk(t, service, artifactID)
		paragraph := fmt.Sprintf("round %d", round)
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children[0].Attrs.Block["state"] = "open"
			return appendUnidentifiedBlocks(t, paragraph)(tree)
		})
		settleCurrentGeneration(t, service, artifactID)
		if repairs := pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)); repairs != 0 {
			t.Fatalf("round %d: settlement left %d unstamped blocks, so it never stamped", round, repairs)
		}
		if state := liveTree(t, service, artifactID).Children[0].Attrs.Block["state"]; state != "answered" {
			t.Fatalf("round %d: ask block state = %v, so settlement never repaired it", round, state)
		}
		requireNoSuppressedSlots(t, service, artifactID, fmt.Sprintf("round %d", round))
		reopenBlockAsk(t, service, artifactID)
	}
}

// A room that fails while a settlement's repair commits into it - an append of the room fails, or
// another write gives up - recovers, and its readers' wait for that recovery ends: the failed
// room's eviction, which compacts the document's old rows under the document's advisory lock the
// settlement holds, waits for the repair's commit to reach the room's persistence rather than
// retiring the room's worker under it (roomServer, LEGION-498).
func TestARoomThatFailsWhileASettlementCommitsIntoItRecovers(t *testing.T) {
	// Not parallel: it reads every goroutine's stack in the process (goroutinesIn, in
	// closeWaitsForRepair) for a room close that waits on the repair, where a close of another
	// test's service would count as its own.
	service, artifactID := newTestService(t)
	holdRoomsResident(t, service)
	service.settle = stagedAhead
	pause := pauseRepairCommits(service)
	generation := owedStamp(t, service, artifactID)
	// Old rows give the eviction's compaction a fold to write, which waits for the lock.
	ageUpdatesThrough(t, service.store, artifactID, everyVersion, time.Hour)

	settled := settleUnderPause(t, service, pause, artifactID, generation)
	service.failRoom(artifactID, errors.New("injected room failure"))
	// The eviction goes as far as the held commit lets it: it retires the room's persistence worker,
	// whose exit compaction then waits for the document's lock, or it waits for the commit to reach
	// the room's persistence first.
	type evictionWait struct {
		closeWaiting bool
		lockWaiters  int
	}
	testwait.Until(t, "the failed room's eviction to retire its worker or wait for the repair's commit", func() (evictionWait, bool) {
		if closeWaitsForRepair() {
			return evictionWait{closeWaiting: true}, true
		}
		waiting := lockWaits(t, context.Background(), service.store, "select pg_advisory_lock(%")
		return evictionWait{lockWaiters: waiting}, waiting > 0
	})
	// A deadlocked settlement can hold the advisory lock that teardown needs.
	testcleanup.Add(t, func() {
		if t.Failed() {
			endRoomLockHolders(t, service)
		}
	})
	pause.let()
	testwait.Receive(t, "the settlement to return once its room failed under its commit", settled)
	if err := service.awaitRoomRecovery(testwait.Context(t), artifactID); err != nil {
		t.Fatalf("the failed room did not recover: %v", err)
	}

	requireNextSettlementStamps(t, service, artifactID, "before\n\nadded\n")
}

// A room the service closes while a settlement's repair commits into it keeps a second writer's
// commit made into the same document meanwhile - a committed write's publish, or a service edit,
// whose Server.Apply found the room before it left - and the settlement, the second writer and the
// close all return, whichever of the service's closes it is: each waits for the repair's commit to
// reach the room's persistence (roomServer). The second writer's update reaches that persistence
// ahead of the repair's, and is stored whether the settlement finishes its repair (Evict's
// close, after which the settlement is superseded) or discards it (an issue's close). The issue's
// close is the room's part of it alone (setRoomIssueOpen), with the issue's row left open: the
// settlement holds that row (lockArtifactOwner), so a close of the issue itself commits only after
// the settlement has. Shutdown's settlement is refused its broadcast once the room is shutting
// down and fails the room, whose unstored updates its browsers send again when they reconnect.
func TestASecondWriterIntoARoomClosingUnderASettlementsRepairReturns(t *testing.T) {
	// Not parallel: it reads every goroutine's stack in the process (goroutinesIn, in
	// closeWaitsForRepair and its wait for consumeSuppressedPersistence), where another test's
	// goroutines would count as its own.
	for _, closer := range []struct {
		name  string
		close func(service *Service, artifactID string) error
		// kept is the document the store holds once every step returned, "" where the close fails
		// the room; stamps says the next settlement stamps it, the room being open still.
		kept   string
		stamps bool
		drains bool // Shutdown settles under the drain budget before closing the room.
	}{
		{"Evict", func(service *Service, artifactID string) error {
			return service.Evict(context.Background(), artifactID)
		}, "before, edited\n\nadded\n", true, false},
		{"an issue's close", func(service *Service, artifactID string) error {
			service.setRoomIssueOpen(context.Background(), artifactID, false, true)
			return nil
		}, "before, edited\n\nadded\n", false, false},
		{"Shutdown with an editor connected", func(service *Service, artifactID string) error {
			service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "editor"})
			return service.Shutdown(context.Background())
		}, "", false, true},
	} {
		t.Run(closer.name, func(t *testing.T) {
			start := time.Now()
			drainClock := clocktest.New(start)
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			deps := testServiceDeps(database)
			deps.Clock = drainClock
			// Built with New and a shutdown of its own, not newTestServiceWith: the Shutdown
			// row's drain is production's, ShutdownDrainBudget on drainClock, which the row moves
			// past the budget, and newSeamService gives a drain deadline left zero the test's
			// give-up.
			service := New(deps)
			service.SetFormGate(formKept)
			testcleanup.Add(t, func() {
				if err := docstest.Shutdown(t, context.Background(), service); err != nil {
					t.Errorf("shutdown document service: %v", err)
				}
			})
			holdRoomsResident(t, service)
			// On failure let an armed drain expire before the service cleanup runs.
			testcleanup.Add(t, func() {
				if t.Failed() {
					drainClock.Advance(ShutdownDrainBudget)
				}
			})
			service.settle = time.Hour
			pause := pauseRepairCommits(service)
			generation := owedStamp(t, service, artifactID)
			held := service.srv.GetDoc(artifactID)
			if held == nil {
				t.Fatal("document room is not resident")
			}

			settled := settleUnderPause(t, service, pause, artifactID, generation)
			testcleanup.Add(t, func() {
				if t.Failed() {
					service.purgeSuppressedPersistence(artifactID)
					endRoomLockHolders(t, service)
				}
			})
			var closeErr error
			closed := make(chan struct{})
			go func() {
				defer close(closed)
				closeErr = closer.close(service, artifactID)
			}()
			if closer.drains {
				// Keep Shutdown's own settlement in the same order: it waits on the owner
				// lock the paused repair holds until the drain expires, then tries to close.
				if _, early, _ := storetest.AwaitOwnerLockWaiter(t, service.store, "Shutdown's own settlement of the room", closed); early {
					t.Fatalf("Shutdown returned (%v) before its settlement waited on the owner lock", closeErr)
				}
				drainClock.AwaitArmedAt(t, "Shutdown's drain budget", start.Add(ShutdownDrainBudget))
				drainClock.Advance(ShutdownDrainBudget)
			}
			awaitCloseWaitingForRepair(t, service, closed)

			_, update := peerEdit(t, held, replaceRun("before", "before, edited"))
			var writeErr error
			written := make(chan struct{})
			go func() {
				defer close(written)
				writeErr = crdt.ApplyUpdateV1(held, update, "peer")
			}()
			// The room's persistence worker takes the second commit and waits there for the
			// repair's slot, which the repair's commit, still held, has yet to reach.
			testwait.Until(t, "the second writer's commit to reach the room's persistence", func() (int, bool) {
				waiting := goroutinesIn("consumeSuppressedPersistence")
				return waiting, waiting > 0
			})
			pause.let()
			for _, step := range []struct {
				name string
				done <-chan struct{}
			}{{"the settlement", settled}, {"the second writer", written}, {"the room's close", closed}} {
				testwait.Receive(t, step.name+" to return once the room closed under the settlement's repair commit", step.done)
			}
			if closeErr != nil || writeErr != nil {
				t.Fatalf("close = %v, second writer = %v", closeErr, writeErr)
			}
			requireNoSuppressedSlots(t, service, artifactID, "after the close")
			if closer.kept != "" {
				waitForPersistedProofText(t, service.store, artifactID, closer.kept)
			}
			if closer.stamps {
				requireNextSettlementStamps(t, service, artifactID, closer.kept)
			}
			if gates := closeGates(service); gates != 0 {
				t.Fatalf("%d close gates kept once nothing closes or repairs the room", gates)
			}
		})
	}
}

// owedStamp seeds the document, settles it, appends a block without an id through the room, and
// returns the generation a settlement that stamps that block runs at, once the block is durable.
func owedStamp(t *testing.T, service *Service, artifactID string) uint64 {
	t.Helper()
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "added"))
	ctx := testwait.Context(t)
	if err := service.waitForPendingUpdates(ctx, artifactID); err != nil {
		t.Fatalf("wait for the edit to reach persistence: %v", err)
	}
	if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
		t.Fatalf("wait for the edit to become durable: %v", err)
	}
	state := service.room(artifactID)
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.roomGeneration
}

// requireNextSettlementStamps runs the room's next settlement and requires it to leave no
// suppression slot queued and to store want with every block stamped.
func requireNextSettlementStamps(t *testing.T, service *Service, artifactID, want string) {
	t.Helper()
	settleCurrentGeneration(t, service, artifactID)
	requireNoSuppressedSlots(t, service, artifactID, "after the next settlement")
	waitForPersistedProofText(t, service.store, artifactID, want)
	if repairs := pmdoc.BlockIDRepairCount(persistedProofTree(t, service.store, artifactID)); repairs != 0 {
		t.Fatalf("the next settlement left %d unstamped blocks", repairs)
	}
}

// settleUnderPause runs the room's settlement at generation and returns, with the channel the
// settlement closes when it returns, once pause holds its stamp's commit.
func settleUnderPause(t *testing.T, service *Service, pause *repairCommitPause, artifactID string, generation uint64) <-chan struct{} {
	t.Helper()
	testcleanup.Add(t, pause.let)
	pause.armed.Store(true)
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		service.settleRoom(artifactID, generation)
	}()
	committed := testwait.Until(t, "the settlement to commit into the room or return", func() (bool, bool) {
		select {
		case <-pause.held:
			return true, true
		case <-settled:
			return false, true
		default:
			return false, false
		}
	})
	if !committed {
		t.Fatal("the settlement returned without committing into the room")
	}
	return settled
}

// endRoomLockHolders ends every other session of the test's database that holds an advisory lock,
// a settlement's among them, so a test that met a cycle through that lock fails instead of hanging.
func endRoomLockHolders(t *testing.T, service *Service) {
	t.Helper()
	if _, err := service.store.Pool.Exec(context.Background(), `
		select pg_terminate_backend(pid) from pg_locks
		where locktype = 'advisory' and granted and pid <> pg_backend_pid()
		  and database = (select oid from pg_database where datname = current_database())
	`); err != nil {
		t.Errorf("end the sessions holding the document's lock: %v", err)
	}
}

// closeWaitsForRepair reports whether a close the service makes of a room is waiting for a repair
// to finish committing into that room: the repair holds the room's close gate while it commits
// (roomServer.holdOpen), and a close waits for that gate. Every gated close of the service is named
// here, since any can be the one waiting: closeWhenFree, which every close from outside the room
// takes (CloseRoom, closeRoom and closeOwned, a failed room's eviction's); and closeInstance, which
// the close of a room behind the head takes.
func closeWaitsForRepair() bool {
	return goroutinesIn("(*roomServer).closeWhenFree", "sync.(*RWMutex).Lock")+
		goroutinesIn("(*roomServer).closeInstance", "sync.(*RWMutex).Lock") > 0
}

// awaitCloseWaitingForRepair waits for the close to reach the paused repair's commit gate.
// Shutdown reaches this gate after its own settlement stops waiting on the owner lock.
// If this wait fails, it reports where goroutines and database sessions are blocked.
func awaitCloseWaitingForRepair(t *testing.T, service *Service, closed <-chan struct{}) {
	t.Helper()
	ok := false
	defer func() {
		if !ok {
			describeCloseWait(t, service)
		}
	}()
	testwait.Until(t, "the room's close to wait for the repair's commit", func() (bool, bool) {
		select {
		case <-closed:
			t.Fatal("the room's close returned without waiting for the repair's commit")
		default:
		}
		blocked := closeWaitsForRepair()
		return blocked, blocked
	})
	ok = true
}

// describeCloseWait logs the stack of every goroutine standing in the service's close, shutdown
// and settlement paths, and every session of the test's database with what it waits on and the
// advisory locks it holds.
func describeCloseWait(t *testing.T, service *Service) {
	t.Helper()
	buffer := make([]byte, 1<<24)
	for _, stack := range strings.Split(string(buffer[:runtime.Stack(buffer, true)]), "\n\n") {
		for _, frame := range []string{"(*Service).Shutdown", "(*roomServer).close", "(*Service).settleRoom", "(*Service).waitForDurableAppends", "settlementPending", "(*PgVersioned)"} {
			if strings.Contains(stack, frame) {
				t.Logf("goroutine in %s:\n%s", frame, stack)
				break
			}
		}
	}
	rows, err := service.store.Pool.Query(context.Background(), `
		select a.pid, a.state, coalesce(a.wait_event_type, ''), coalesce(a.wait_event, ''),
		       left(a.query, 160), coalesce(string_agg(l.objid::text, ',') filter (where l.granted), '')
		from pg_stat_activity a
		left join pg_locks l on l.pid = a.pid and l.locktype = 'advisory'
		where a.datname = current_database() and a.pid <> pg_backend_pid()
		group by a.pid, a.state, a.wait_event_type, a.wait_event, a.query
	`)
	if err != nil {
		t.Logf("read the database's sessions: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var pid int
		var state, waitType, waitEvent, query, held string
		if err := rows.Scan(&pid, &state, &waitType, &waitEvent, &query, &held); err != nil {
			t.Logf("scan a database session: %v", err)
			return
		}
		t.Logf("session %d %s wait=%s/%s advisory_held=[%s] query=%q", pid, state, waitType, waitEvent, held, query)
	}
}

// repairCommitPause holds a room's next repair commit in the room's update observers once armed,
// after the commit and before ygo's persistence observer.
type repairCommitPause struct {
	armed   atomic.Bool
	held    chan struct{}
	proceed chan struct{}
	release sync.Once
}

// pauseRepairCommits installs a repairCommitPause on every room service loads from now on, in an
// update observer registered in OnLoadDocument, which ygo fires before the persistence observer it
// registers after OnLoadDocument.
func pauseRepairCommits(service *Service) *repairCommitPause {
	pause := &repairCommitPause{held: make(chan struct{}), proceed: make(chan struct{})}
	load := service.srv.OnLoadDocument
	service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if err := load(ctx, room, doc); err != nil {
			return err
		}
		doc.OnUpdate(func(_ []byte, origin any) {
			if _, repair := origin.(*identityClosureOrigin); repair && pause.armed.CompareAndSwap(true, false) {
				close(pause.held)
				<-pause.proceed
			}
		})
		return nil
	}
	return pause
}

func (pause *repairCommitPause) let() {
	pause.release.Do(func() { close(pause.proceed) })
}

// answerBlockAsk answers the document's one indexed ask through the one writer of an ask's answer
// state (asks.Settle), on its node and its row and nowhere in its document. While another build
// serves (serveTwoBuilds) the block then disagrees with it until settlement repairs the block
// (rollWindowAskAttributes); on a fleet of one build no byte of the block holds the answer.
func answerBlockAsk(t *testing.T, service *Service, artifactID string) model.AskAnswer {
	t.Helper()
	answer := model.AskAnswer{User: "alice", Selected: []string{}, At: time.Now().UTC()}
	change := asks.Answered(answer)
	change.Who, change.At = model.Actor{Kind: "user", ID: "alice"}, answer.At
	settleTheDocumentsAsk(t, service, artifactID, change)
	return answer
}

// reopenBlockAsk takes the answer back off the document's indexed ask, so the next round can
// answer it again.
func reopenBlockAsk(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	change := asks.Reopened()
	change.Who, change.At = model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC()
	settleTheDocumentsAsk(t, service, artifactID, change)
}

// settleTheDocumentsAsk writes change on the document's one indexed ask, in a transaction of its
// own, as a route writes an answer state.
func settleTheDocumentsAsk(t *testing.T, service *Service, artifactID string, change asks.Change) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the answer state's write: %v", err)
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `select id::text from asks where block_artifact_id = $1`, artifactID)
	if err != nil {
		t.Fatalf("read the document's asks: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) != 1 {
		t.Fatalf("the document holds asks %v (%v), want its one", ids, err)
	}
	if _, err := asks.Settle(ctx, tx, ids[0], change); err != nil {
		t.Fatalf("write the answer state of ask %s: %v", ids[0], err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the answer state's write: %v", err)
	}
}

// appendUnidentifiedBlocks returns a live edit that appends the blocks parsed from markdown
// without block ids, as a write that predates them leaves a block.
func appendUnidentifiedBlocks(t *testing.T, markdown string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	parsed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse appended blocks: %v", err)
	}
	removeBlockIDs(parsed)
	return func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, parsed.Children...)
		return tree
	}
}

// requireNoSuppressedSlots waits for the room's persistence worker to consume every suppression
// slot queued for room. If the wait fails, it purges the slots so shutdown can finish.
func requireNoSuppressedSlots(t *testing.T, service *Service, room, when string) {
	t.Helper()
	ok := false
	defer func() {
		if !ok {
			service.purgeSuppressedPersistence(room)
		}
	}()
	testwait.Until(t, when+": the room's persistence worker to consume every suppression slot (the count last read)", func() (int, bool) {
		service.suppressMu.Lock()
		defer service.suppressMu.Unlock()
		queued := len(service.suppressed[room])
		return queued, queued == 0
	})
	ok = true
}

// editAsPeer writes a tree change as a browser's edit reaches the room: made in a document of its
// own, with a client id of its own, synced from the room and applied to it as a peer's update. It
// returns that browser's document.
//
// The update goes straight into the document Server.GetDoc returned, without a ygo connection or
// Server.Apply holding its room in use. A retired room's write can store synchronously and wait on
// a lock or append the caller holds. Check identity before and immediately after the write.
// While the write is blocked, the shared wait checks identity again at its give-up; it wakes on
// completion, with no polling delay or observer to join. Callers holding the document's lock or
// appends across this direct write hold rooms resident before their first load (holdRoomsResident).
// Intentional close/replay tests instead use peerEdit and crdt.ApplyUpdateV1 (editAsBrowserPeer).
func editAsPeer(t *testing.T, service *Service, artifactID string, edit func(*pmdoc.Node) *pmdoc.Node) *crdt.Doc {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("document room is not resident")
	}
	peer, update := peerEdit(t, room, edit)
	if gone := peerRoomGone(service, artifactID, room, "while the peer's edit was made from it"); gone != "" {
		t.Fatalf("editAsPeer: %s", gone)
	}
	var written error
	var goneAfter string
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		written = crdt.ApplyUpdateV1(room, update, "peer")
		goneAfter = peerRoomGone(service, artifactID, room, "by the time the peer's edit into it returned")
	}()
	testwait.UntilChanged(t, "the peer's edit of "+artifactID+" to return (editAsPeer)", func() (string, bool, <-chan struct{}) {
		select {
		case <-returned:
			return "returned", true, returned
		default:
		}
		if gone := peerRoomGone(service, artifactID, room, "while the peer's edit into it has not returned"); gone != "" {
			t.Fatalf("editAsPeer: %s", gone)
		}
		return "the edit has not returned, and its room is still the one Server.GetDoc returns", false, returned
	})
	if goneAfter != "" {
		t.Fatalf("editAsPeer: %s", goneAfter)
	}
	if written != nil {
		t.Fatalf("apply the peer's edit to the room: %v", written)
	}
	return peer
}

// peerRoomGone describes a mismatch between the edit's room and Server.GetDoc, or returns "".
// when identifies the point in the edit at which the helper checked.
func peerRoomGone(service *Service, artifactID string, room *crdt.Doc, when string) string {
	current := service.srv.GetDoc(artifactID)
	if current == room {
		return ""
	}
	return fmt.Sprintf("the room of %s was retired or replaced %s (Server.GetDoc answers %p, the edit's room was %p): "+
		"hold the service's rooms resident (holdRoomsResident) before its first room loads",
		artifactID, when, current, room)
}

// peerEdit makes a tree change in a browser's own document, with a client id of its own, synced
// from room, and returns that document with the update the browser sends room for the change.
func peerEdit(t *testing.T, room *crdt.Doc, edit func(*pmdoc.Node) *pmdoc.Node) (*crdt.Doc, []byte) {
	t.Helper()
	peer, update, err := peerEditUpdate(room, edit)
	if peer == nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Error(err)
	}
	return peer, update
}

// peerEditUpdate syncs a fresh peer from room and returns the peer and the update its edit leaves.
// A sync or read error returns neither. An edit error returns both with the error.
func peerEditUpdate(room *crdt.Doc, edit func(*pmdoc.Node) *pmdoc.Node) (*crdt.Doc, []byte, error) {
	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		return nil, nil, fmt.Errorf("sync peer from the room: %w", err)
	}
	synced := peer.StateVector()
	tree, err := treeOf(peer)
	if err != nil {
		return nil, nil, fmt.Errorf("read peer document: %w", err)
	}
	fragment := peer.GetXmlFragment(fragmentName)
	peer.Transact(func(txn *crdt.Transaction) {
		err = pmdoc.Update(txn, fragment, edit(tree))
	})
	update := crdt.EncodeStateAsUpdateV1(peer, synced)
	if err != nil {
		return peer, update, fmt.Errorf("edit peer document: %w", err)
	}
	return peer, update, nil
}
