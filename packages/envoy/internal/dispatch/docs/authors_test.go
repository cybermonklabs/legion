package docs

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An edit a browser makes after a settlement has read the document it versions is not in that
// version, so the version does not credit its author, even when the edit's update observer
// credits them before the settlement would have taken its authors: the authors are taken with the
// read. The observer is held once it has credited the edit and before it arms the edit's own
// settlement, so the settlement goes on to version what it read. The version the edit's own
// settlement writes holds the edit and credits its author (LEGION-503).
func TestSettlementCreditsNoAuthorOfAnEditMadeAfterItsRead(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", alice); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)

	var release func()
	service.afterSettleRead = func(room string) {
		if room == artifactID && release == nil {
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("Second.", "Second, bob."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if release == nil {
		t.Fatal("settlement never reached the window after its read")
	}
	requireLatestVersionMarkdown(t, service, artifactID, "First, alice.\n\nSecond.\n")
	versioned := latestVersionNumber(t, service, artifactID)
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Equal(authors, []model.Actor{alice}) {
		t.Fatalf("version %d authors = %#v, want alice alone: bob's edit is not in it", versioned, authors)
	}

	service.afterSettleRead = nil
	release()
	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, "First, alice.\n\nSecond, bob.\n")
	if latest := latestVersionNumber(t, service, artifactID); latest != versioned+1 {
		t.Fatalf("latest version = %d, want %d, the edit's own", latest, versioned+1)
	}
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Equal(authors, []model.Actor{bob}) {
		t.Fatalf("version %d authors = %#v, want bob, whose edit it holds", versioned+1, authors)
	}
}

// An edit made after a settlement bounds the in-flight credits it lists and before it reads the
// tree is in the version it reads. The settlement stores that edit's update itself before it
// versions (Ledger.flushThrough), with the edit's credit, whose append writes its author to the
// pending authors the version then lists: the version credits its author although the credit
// followed the bound, and no later version credits them again.
func TestSettlementCreditsAnEditMadeBetweenItsCreditBoundAndReadOnce(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", alice); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)

	var release func()
	service.afterSettleAuthorsTake = func(room string) {
		if room == artifactID && release == nil {
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("Second.", "Second, bob."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if release == nil {
		t.Fatal("settlement never reached the window between its credit bound and its read")
	}
	const both = "First, alice.\n\nSecond, bob.\n"
	requireLatestVersionMarkdown(t, service, artifactID, both)
	versioned := latestVersionNumber(t, service, artifactID)
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Equal(authors, []model.Actor{alice, bob}) {
		t.Fatalf("version %d authors = %#v, want alice and bob: the settlement stored bob's edit with his credit", versioned, authors)
	}
	if actor := latestVersionEventActor(t, service.store, artifactID); actor != bob {
		t.Errorf("version %d names %+v on its artifact.version event, want bob, whose edit it stored last", versioned, actor)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob {
		t.Errorf("version %d's edit notice names %+v as its last editor (named %t), want bob, whose edit it stored last", versioned, notice.lastEditor, named)
	}

	service.afterSettleAuthorsTake = nil
	release()
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionNumber(t, service, artifactID); latest != versioned {
		t.Fatalf("latest version = %d, want %d, which already holds bob's edit", latest, versioned)
	}
	carol := model.Actor{Kind: "user", ID: "carol"}
	if _, err := joinedReplaceText(service, artifactID, both+"\nThird, carol.\n", carol); err != nil {
		t.Fatalf("carol's edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if authors := latestVersionAuthors(t, service, artifactID); slices.Contains(authors, bob) {
		t.Fatalf("version %d authors = %#v, want no bob, whom version %d listed", latestVersionNumber(t, service, artifactID), authors, versioned)
	}

	t.Run("an indexed ask's changed question", func(t *testing.T) {
		t.Parallel()
		requireAskEditNamesBob(t, settleObserverCredited)
	})
	t.Run("a check block with ci_check and no negative_control", func(t *testing.T) {
		t.Parallel()
		requireCheckRefusalNamesBob(t, settleObserverCredited)
	})
}

// An author already pending when a settlement takes its authors who edits again before it commits
// is credited on both versions: the settlement's, which holds the first edit, and the one the
// second edit's own settlement writes. The second edit's update observer credits the author under
// the same key before it arms that edit's settlement, and the settlement's commit releases only
// the entry it took, not that newer one (LEGION-503).
func TestSettlementKeepsTheCreditOfAnEditItsAuthorMakesBeforeItCommits(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)
	editAsPeer(t, service, artifactID, replaceRun("First.", "First, edited."))

	var release func()
	service.afterSettleReconcile = func(room string) {
		if room == artifactID && release == nil {
			// bob edits again once the settlement has taken its authors. His edit's observer is
			// held once it has credited him.
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("Second.", "Second, edited."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if release == nil {
		t.Fatal("settlement never reached the window between its authors and its commit")
	}
	requireLatestVersionMarkdown(t, service, artifactID, "First, edited.\n\nSecond.\n")
	first := latestVersionNumber(t, service, artifactID)
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Contains(authors, bob) {
		t.Fatalf("version %d authors = %#v, want bob, whose first edit it holds", first, authors)
	}

	service.afterSettleReconcile = nil
	release()
	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, "First, edited.\n\nSecond, edited.\n")
	second := latestVersionNumber(t, service, artifactID)
	if second != first+1 {
		t.Fatalf("latest version = %d, want %d, the second edit's own", second, first+1)
	}
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Contains(authors, bob) {
		t.Fatalf("version %d authors = %#v, want bob, whose second edit it holds", second, authors)
	}
}

// ygo runs a room's update observer, which credits an edit to its authors, only once the edit's
// transaction has released the document, so a settlement can read the room before the observer of
// an edit it holds has run. Its read point classifies and credits that edit itself, and the
// settlement stores it, with that credit, before it versions (Ledger.flushThrough): the version
// credits the edit's author, the edit's own settlement finds the document already versioned and
// writes none, and no later version credits the author again.
func TestAnEditReadBeforeItsObserverRunsIsCreditedOnTheVersionThatStoresIt(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", alice); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)
	release := holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, replaceRun("Second.", "Second, bob."))

	// The room holds bob's edit, and its observer has not credited him: the settlement's read
	// credits him, stores the edit and versions it.
	settleCurrentGeneration(t, service, artifactID)
	const both = "First, alice.\n\nSecond, bob.\n"
	requireLatestVersionMarkdown(t, service, artifactID, both)
	versioned := latestVersionNumber(t, service, artifactID)
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Equal(authors, []model.Actor{alice, bob}) {
		t.Fatalf("version %d authors = %#v, want alice and bob: the settlement stored bob's edit with his credit", versioned, authors)
	}
	if actor := latestVersionEventActor(t, service.store, artifactID); actor != bob {
		t.Errorf("version %d names %+v on its artifact.version event, want bob, whose edit it stored last", versioned, actor)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob {
		t.Errorf("version %d's edit notice names %+v as its last editor (named %t), want bob, whose edit it stored last", versioned, notice.lastEditor, named)
	}

	release()
	// bob's edit's own settlement finds the document versioned and writes no version.
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionNumber(t, service, artifactID); latest != versioned {
		t.Fatalf("latest version = %d, want %d, which already holds bob's edit", latest, versioned)
	}

	carol := model.Actor{Kind: "user", ID: "carol"}
	if _, err := joinedReplaceText(service, artifactID, both+"\nThird, carol.\n", carol); err != nil {
		t.Fatalf("carol's edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, both+"\nThird, carol.\n")
	if authors := latestVersionAuthors(t, service, artifactID); slices.Contains(authors, bob) {
		t.Fatalf("version %d authors = %#v, want no bob, whom version %d listed",
			latestVersionNumber(t, service, artifactID), authors, versioned)
	}

	t.Run("an indexed ask's changed question", func(t *testing.T) {
		t.Parallel()
		requireAskEditNamesBob(t, settleReadCredited)
	})
	t.Run("a check block with ci_check and no negative_control", func(t *testing.T) {
		t.Parallel()
		requireCheckRefusalNamesBob(t, settleReadCredited)
	})
}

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

// aboveBoundEditFixture is a settled document holding markdown, whose first paragraph reads
// "First.", then edited by alice's committed write, which leaves the document's pending row
// naming her, with bob's browser connected to its room.
func aboveBoundEditFixture(t *testing.T, markdown string) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, markdown)
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "First, alice."}}, alice, nil); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "bob"})
	return service, artifactID
}

// requireAskEditNamesBob has bob's browser change the question of an ask a settlement indexed,
// over aboveBoundEditFixture, and settles that edit with settle: the settlement reconciles the
// ask with one ask.edited, which names bob.
func requireAskEditNamesBob(t *testing.T, settle func(*testing.T, *Service, string, func(*pmdoc.Node) *pmdoc.Node) func()) {
	service, artifactID := aboveBoundEditFixture(t, "First.\n\n"+aboveBoundAsk)
	ask := blockAskOn(t, service, artifactID, "ship")
	before := latestEventID(t, service.store)
	release := settle(t, service, artifactID, replaceRun("Should we ship?", "Should we ship on Monday?"))
	edits := askEventsOf(t, eventsAfter(t, service.store, before), "ask.edited", ask.ID)
	if len(edits) != 1 {
		t.Fatalf("the settlement appended the ask.edited events %+v, want one, taking bob's question", edits)
	}
	if bob := (model.Actor{Kind: "user", ID: "bob"}); !edits[0].actor.SameAs(bob) {
		t.Errorf("the settlement's ask.edited names %+v, want bob, whose edit it stored", edits[0].actor)
	}
	release()
}

// requireCheckRefusalNamesBob has bob's browser add a check block carrying ci_check with no
// negative_control, over aboveBoundEditFixture, and settles that edit with settle: the settlement
// takes the ci_check off with one block.invalid, whose actor and DisturbedBy name bob.
func requireCheckRefusalNamesBob(t *testing.T, settle func(*testing.T, *Service, string, func(*pmdoc.Node) *pmdoc.Node) func()) {
	service, artifactID := aboveBoundEditFixture(t, "First.\n\nSecond.\n")
	before := latestEventID(t, service.store)
	release := settle(t, service, artifactID, appendBlocks(t, ciCheckOf("c1", `ci_check="go-test"`)))
	refused := blockInvalidEventsAfter(t, service.store, before, "c1")
	if len(refused) != 1 {
		t.Fatalf("the settlement appended the block.invalid events %+v of c1, want one", refused)
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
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

// An open issue's approval request moves to the version of a settlement in the name of the
// person whose edit that settlement stored, as it moves when the room stored the edit first: here
// bob's edit, read by the settlement before its update observer ran, over a pending row that
// names alice, whose committed write is in the same version.
func TestASettlementMovesAnApprovalRequestInTheNameOfTheEditItStores(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	approval := openStoredApprovalAsk(t, service.store, artifactID, latestVersionNumber(t, service, artifactID))
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", alice); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)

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

// A settlement that stores a browser's update itself, with a credit numbered above its bound that
// names no single editor - bob and carol were both connected as the room took it - names the
// editor the room-stored case names: nobody. Over a pending row that names alice, whose edit came
// before, the version, its edit notice and the settlement's derived events on an open issue name
// no person: the version and the events are SettlementActor's, and the notice keeps the last
// editor its window had. A closed issue's settlement keeps no editor for the reopen. An edit that
// adds a check block the settlement repairs is read again for the version, whose read holds its
// credit within the bound, so the check block's case checks the refusal's event alone.
func TestAStoredEditNoOnePersonCanBeCreditedWithNamesNoEditor(t *testing.T) {
	t.Parallel()
	twoEditors := func(t *testing.T) (*Service, string) {
		t.Helper()
		service, artifactID := aboveBoundEditFixture(t, "First.\n\n"+aboveBoundAsk)
		service.addConnection(artifactID, 2, model.Actor{Kind: "user", ID: "carol"})
		return service, artifactID
	}
	t.Run("on an open issue, an indexed ask's changed question", func(t *testing.T) {
		t.Parallel()
		service, artifactID := twoEditors(t)
		ask := blockAskOn(t, service, artifactID, "ship")
		window, windowNamed := readEditNotice(t, service, artifactID)
		before := latestEventID(t, service.store)
		release := settleReadCredited(t, service, artifactID, replaceRun("Should we ship?", "Should we ship on Monday?"))
		edits := askEventsOf(t, eventsAfter(t, service.store, before), "ask.edited", ask.ID)
		if len(edits) != 1 {
			t.Fatalf("the settlement appended the ask.edited events %+v, want one", edits)
		}
		if actor := latestVersionEventActor(t, service.store, artifactID); actor != SettlementActor {
			t.Errorf("the settlement's version names %+v, want %+v: no one person can be credited with the edit it stored last", actor, SettlementActor)
		}
		if !edits[0].actor.SameAs(SettlementActor) {
			t.Errorf("the settlement's ask.edited names %+v, want %+v", edits[0].actor, SettlementActor)
		}
		if notice, named := readEditNotice(t, service, artifactID); named != windowNamed || notice.lastEditor != window.lastEditor {
			t.Errorf("the edit notice names %+v as its last editor (named %t), want its window's %+v (named %t)", notice.lastEditor, named, window.lastEditor, windowNamed)
		}
		release()
	})
	t.Run("on an open issue, a check block with ci_check and no negative_control", func(t *testing.T) {
		t.Parallel()
		service, artifactID := twoEditors(t)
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
	if actor := latestVersionEventActor(t, service.store, artifactID); actor != storedOrderAgent {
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
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", alice); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)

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
	requireNoneOfBob(t, service, artifactID, bob, "First, alice.\n\nSecond.\n")
	release()
}

// A new ask block is attributed to the update that introduced it, as the room's update observer
// records it, whenever in a settlement that update lands. Each case inserts the block between a
// settlement's author take and its copy, with the observer held at hook, then lets it go and
// settles again (LEGION-503).
func TestANewAskIsAttributedToTheUpdateThatIntroducedIt(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	for _, test := range []struct {
		name string
		// arrange leaves the room as the case needs it before the settlement: who edited last,
		// and who is connected when the ask block arrives.
		arrange func(t *testing.T, service *Service, artifactID string)
		// observer is the observer hook the browser's update is held at: before the observer
		// runs at all, or once it has recorded and credited the update.
		observer func(service *Service) *func(room string)
		want     model.Actor
	}{
		{
			// The only connected browser inserts the block, and its observer records and credits
			// it before the settlement copies the tree (Deep's round-3 finding 2).
			name: "a sole browser's block",
			arrange: func(t *testing.T, service *Service, artifactID string) {
				service.addConnection(artifactID, 1, bob)
			},
			observer: func(service *Service) *func(room string) { return &service.afterCreditUpdate },
			want:     bob,
		},
		{
			// The settlement copies the block before its update observer has run, so nothing has
			// recorded who wrote it. The settlement leaves it to the settlement that observer
			// arms, which knows (Deep's and Qual's probe A).
			name: "a block whose observer has not run",
			arrange: func(t *testing.T, service *Service, artifactID string) {
				service.addConnection(artifactID, 1, bob)
			},
			observer: func(service *Service) *func(room string) { return &service.beforeObserveUpdate },
			want:     bob,
		},
		{
			// Two people are connected, so the update cannot be pinned on either. Alice, who
			// edited before the take, is the settlement's own actor and must not stand in
			// (Deep's probe B, Qual's probe C, Acceptance's ambiguous-ask test).
			name: "an update two browsers could have sent",
			arrange: func(t *testing.T, service *Service, artifactID string) {
				service.addConnection(artifactID, 1, alice)
				editAsPeer(t, service, artifactID, replaceRun("First.", "First, alice."))
				service.addConnection(artifactID, 2, bob)
			},
			observer: func(service *Service) *func(room string) { return &service.afterCreditUpdate },
			want:     SettlementActor,
		},
		{
			// An agent's edit leaves its session the room's latest editor, and the settlement's
			// actor. A browser's block, sent while two people are connected, is not the session's,
			// which would follow a person's question (Acceptance's agent test).
			name: "an update two browsers could have sent after an agent's edit",
			arrange: func(t *testing.T, service *Service, artifactID string) {
				if _, err := joinedReplaceText(service, artifactID, "First, agent.\n\nSecond.\n", session); err != nil {
					t.Fatalf("agent edit: %v", err)
				}
				service.addConnection(artifactID, 1, alice)
				service.addConnection(artifactID, 2, bob)
			},
			observer: func(service *Service) *func(room string) { return &service.afterCreditUpdate },
			want:     SettlementActor,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
			settleCurrentGeneration(t, service, artifactID)
			test.arrange(t, service, artifactID)

			var release func()
			service.afterSettleAuthorsTake = func(room string) {
				if room == artifactID && release == nil {
					release = holdPeerEdit(t, service, artifactID, test.observer(service), appendBlocks(t, ":::ask{#window-ask urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n"))
				}
			}
			settleCurrentGeneration(t, service, artifactID)
			if release == nil {
				t.Fatal("settlement never reached the window between its authors and its copy")
			}
			service.afterSettleAuthorsTake = nil
			release()
			settleCurrentGeneration(t, service, artifactID)
			if author := blockAskAuthor(t, service, artifactID, "window-ask"); author != test.want {
				t.Fatalf("ask author = %#v, want %v", author, test.want)
			}
			if actor := blockAskOpenedActor(t, service, artifactID, "window-ask"); actor != test.want {
				t.Fatalf("ask.opened actor = %#v, want %v", actor, test.want)
			}
			if blockAskFollows(t, service, artifactID, "window-ask", session.ID) && test.want != session {
				t.Fatalf("session %q follows an ask it did not write", session.ID)
			}
		})
	}
}

// An ask block in the room before a settlement takes its authors keeps the author its update
// recorded when someone else edits in the take-to-copy window: Alice pasted it while she was the
// room's only editor and left, and Bob, alone after her, types in that window (Qual's probe B,
// Deep's probe E, Acceptance's present-before-the-take test).
func TestAnAskInTheRoomBeforeASettlementsTakeKeepsItsAuthor(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, alice)
	editAsPeer(t, service, artifactID, appendBlocks(t, ":::ask{#alice-ask urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n"))
	service.removeConnection(artifactID, 1)
	service.addConnection(artifactID, 2, bob)

	var release func()
	service.afterSettleAuthorsTake = func(room string) {
		if room == artifactID && release == nil {
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("First.", "First, bob."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if release == nil {
		t.Fatal("settlement never reached the window between its authors and its copy")
	}
	service.afterSettleAuthorsTake = nil
	release()
	settleCurrentGeneration(t, service, artifactID)
	if author := blockAskAuthor(t, service, artifactID, "alice-ask"); author != alice {
		t.Fatalf("ask author = %#v, want %v, whose browser pasted it before the settlement took its authors", author, alice)
	}
	if actor := blockAskOpenedActor(t, service, artifactID, "alice-ask"); actor != alice {
		t.Fatalf("ask.opened actor = %#v, want %v", actor, alice)
	}
}

// currentLiveMarkdown is the room's live document as rendered right now, read directly rather than
// through the room's own (possibly stale) contentMarkdown bookkeeping.
func currentLiveMarkdown(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	tree, err := service.liveTree(service.srv.GetDoc(artifactID))
	if err != nil {
		t.Fatalf("read live tree: %v", err)
	}
	markdown, err := documentMarkdown(tree)
	if err != nil {
		t.Fatalf("render live tree: %v", err)
	}
	return markdown
}

// holdObserver runs write on a goroutine of its own and returns once its mutation has reached the
// room - and its update observer has reached hook, one of the observer's test hooks, held there -
// so write is in the live document but not yet delivered to the room's ask-block bookkeeping.
// release lets the held observer go on and returns once write has finished.
func holdObserver(t *testing.T, service *Service, artifactID string, hook *func(room string), write func() error) (release func()) {
	t.Helper()
	held := make(chan struct{})
	proceed := make(chan struct{})
	let := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, let)
	var holding atomic.Bool
	holding.Store(true)
	*hook = func(name string) {
		if name == artifactID && holding.CompareAndSwap(true, false) {
			close(held)
			<-proceed
		}
	}
	done := make(chan error, 1)
	go func() { done <- write() }()
	testwait.Receive(t, "the held write to reach its observer hook", held)
	return func() {
		t.Helper()
		let()
		if err := testwait.Receive(t, "the held write to finish applying", done); err != nil {
			t.Fatalf("held write: %v", err)
		}
	}
}

// A service write (ReplaceText, distinct from ApplyOps below) is held at its own update observer -
// its publish is in the room, but the room's update observer has not delivered it yet. A
// browser's edit then lands and is observed immediately: that observer's catch-up absorbs the
// still-unobserved service write's change too, which a render keyed on whichever observer's own
// origin happens to run first would misattribute to the browser (round 5's regression). Each
// block still goes to its own author - the service write's actor from write-site registration
// (registerAskAuthors), the browser's from the room's one connected peer - because attribution no
// longer depends on which update's observer renders the merged catch-up (LEGION-503).
func TestAServiceWriteAndABrowserEditLandTogetherEachAskGoesToItsOwnAuthor(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	service.addConnection(artifactID, 1, bob)

	current := currentLiveMarkdown(t, service, artifactID)
	agentAsk := "\n:::ask{#agent-ask urgency=\"high\" multiple=\"false\"}\nWhich database?\n:::\n"
	release := holdObserver(t, service, artifactID, &service.beforeObserveUpdate, func() error {
		return joinedWrite(service, func(ctx context.Context) error {
			precondition, err := replacementPrecondition(ctx, service, artifactID)
			if err != nil {
				return err
			}
			_, err = service.ReplaceText(ctx, artifactID, current+agentAsk, session, precondition)
			return err
		})
	})
	room := service.srv.GetDoc(artifactID)
	_, update := peerEdit(t, room, appendBlocks(t, ":::ask{#bob-ask urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n"))
	if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
		t.Fatalf("apply bob's edit: %v", err)
	}
	release()
	settleCurrentGeneration(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	if author := blockAskAuthor(t, service, artifactID, "bob-ask"); author != bob {
		t.Errorf("bob-ask author = %#v, want %v", author, bob)
	}
	if author := blockAskAuthor(t, service, artifactID, "agent-ask"); author != session {
		t.Errorf("agent-ask author = %#v, want %v", author, session)
	}
}

// As above, but the service write is a committed transaction's live write, published with
// liveWriteOrigin (the API-shaped case LEGION-503 reports): an agent's own ask was attributed to a
// concurrently editing browser user, and the agent never followed its own question.
func TestAPublishedAgentWriteAndABrowserEditLandTogetherEachAskGoesToItsOwnAuthor(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	service.addConnection(artifactID, 1, bob)

	current := currentLiveMarkdown(t, service, artifactID)
	agentAsk := "\n:::ask{#agent-ask urgency=\"high\" multiple=\"false\"}\nWhich database?\n:::\n"
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(context.Background())
	joined, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	if _, err := service.ReplaceText(joined, artifactID, current+agentAsk, session, liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("agent joined edit: %v", err)
	}
	release := holdObserver(t, service, artifactID, &service.beforeObserveUpdate, func() error {
		return ledger.Commit(context.Background())
	})
	room := service.srv.GetDoc(artifactID)
	_, update := peerEdit(t, room, appendBlocks(t, ":::ask{#bob-ask urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n"))
	if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
		t.Fatalf("apply bob's edit: %v", err)
	}
	release()
	settleCurrentGeneration(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	if author := blockAskAuthor(t, service, artifactID, "bob-ask"); author != bob {
		t.Errorf("bob-ask author = %#v, want %v", author, bob)
	}
	if author := blockAskAuthor(t, service, artifactID, "agent-ask"); author != session {
		t.Errorf("agent-ask author = %#v, want %v", author, session)
	}
	if !blockAskFollows(t, service, artifactID, "agent-ask", session.ID) {
		t.Errorf("session does not follow its own ask")
	}
}

// appendBlockWithCraftedID returns a live edit that appends the block markdown parses, like
// appendBlocks, but with its block id overwritten to id - a value the browser editor itself would
// never produce (one a hand-built client sent, or one Postgres cannot store), for a test of the
// id-repair path rather than the browser editor's own stamping.
func appendBlockWithCraftedID(t *testing.T, markdown, id string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	parsed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse appended block: %v", err)
	}
	pmdoc.EnsureBlockIDs(parsed)
	parsed.Children[len(parsed.Children)-1].Attrs.BlockID = pmdoc.Some(id)
	return func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, parsed.Children...)
		return tree
	}
}

// askAuthorByQuestion is the author asks records for the one open ask whose question is question,
// for a test that cannot know a repaired block's minted id ahead of time.
func askAuthorByQuestion(t *testing.T, service *Service, artifactID, question string) model.Actor {
	t.Helper()
	var raw []byte
	if err := service.store.Pool.QueryRow(context.Background(), `
		select author from asks where block_artifact_id = $1 and question = $2
	`, artifactID, question).Scan(&raw); err != nil {
		t.Fatalf("read ask %q author: %v", question, err)
	}
	var author model.Actor
	if err := json.Unmarshal(raw, &author); err != nil {
		t.Fatalf("decode ask author: %v", err)
	}
	return author
}

// ApplyOps's own block-id repair (EnsureBlockIDs, stamping the tree before it applies the edit's
// own operations) can rename an existing, unrelated browser block whose id Postgres cannot store -
// one an agent's edit elsewhere in the document never touches - and carries forward the author
// recorded for the id it replaces (registerCarriedAskAuthors), the same rule a settlement's or
// the backfill's own stamp applies, instead of crediting the renamed block to the edit's own actor
// (LEGION-503).
func TestApplyOpsOwnBlockIDRepairCarriesForwardTheRenamedBlocksAuthor(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	service.addConnection(artifactID, 1, bob)
	editAsPeer(t, service, artifactID, appendBlockWithCraftedID(t,
		":::ask{urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n", "x\x00"))
	service.removeConnection(artifactID, 1)

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "insert", After: "end", Markdown: "An agent's line."},
	}, session, nil); err != nil {
		t.Fatalf("agent edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if author := askAuthorByQuestion(t, service, artifactID, "Which transport?"); author != bob {
		t.Errorf("renamed ask author = %#v, want %v, the browser who wrote it before the agent's unrelated edit repaired its id", author, bob)
	}
}

// ApplyOps's conditional branch (a precondition given) is always joined - never reachable without
// one (ApplyOps refuses a precondition outside a transaction) - so it relies entirely on
// applyLive's own generic before/after diff, deferred to Ledger.credit at commit, rather than an
// inline registerAskAuthors call of its own: a new ask block a conditional edit introduces still
// goes to its own actor, not to whichever update's observer happens to render the commit's publish
// first (LEGION-503).
func TestAConditionalEditIntroducesAnAskCreditedToItsAuthor(t *testing.T) {
	t.Parallel()
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)

	_, token, err := service.TextWithToken(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(context.Background())
	joined, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{
		{Op: "insert", After: "end", Markdown: ":::ask{#agent-ask urgency=\"high\" multiple=\"false\"}\nWhich database?\n:::\n"},
	}, session, &model.EditPrecondition{Document: token}); err != nil {
		t.Fatalf("conditional agent edit: %v", err)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if author := blockAskAuthor(t, service, artifactID, "agent-ask"); author != session {
		t.Errorf("agent-ask author = %#v, want %v", author, session)
	}
}

// A joined write's own before/after diff (applyLive) only registers its ask ids at commit
// (Ledger.credit) - after Discard, none of it ever reaches the room. registerAskAuthors's
// first-registration-wins rule must not let a discarded write's registration outrank a later,
// legitimate commit of the same author-chosen literal id (LEGION-503).
func TestADiscardedJoinedWriteDoesNotOutrankALaterCommitOfTheSameAskID(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)

	tx1, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin tx1: %v", err)
	}
	joined1, ledger1 := service.Join(context.Background(), tx1)
	if _, err := service.ApplyOps(joined1, artifactID, []model.EditOp{
		{Op: "insert", After: "end", Markdown: ":::ask{#decision urgency=\"high\" multiple=\"false\"}\nAlice's question?\n:::\n"},
	}, alice, nil); err != nil {
		t.Fatalf("alice's discarded edit: %v", err)
	}
	ledger1.Discard()
	tx1.Rollback(context.Background())

	tx2, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin tx2: %v", err)
	}
	defer tx2.Rollback(context.Background())
	joined2, ledger2 := service.Join(context.Background(), tx2)
	defer ledger2.Discard()
	if _, err := service.ApplyOps(joined2, artifactID, []model.EditOp{
		{Op: "insert", After: "end", Markdown: ":::ask{#decision urgency=\"high\" multiple=\"false\"}\nBob's question?\n:::\n"},
	}, bob, nil); err != nil {
		t.Fatalf("bob's committed edit: %v", err)
	}
	if err := ledger2.Commit(context.Background()); err != nil {
		t.Fatalf("commit bob's edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if author := blockAskAuthor(t, service, artifactID, "decision"); author != bob {
		t.Errorf("decision author = %#v, want %v (alice's discarded write must not leak)", author, bob)
	}
}

// recordStampedAskBlocks must not forget a renamed ask block's previous id from state.askBlocks
// when the rename is a copy: another live block still carries that id, so it is not retired.
// Forgetting it anyway would make the room's next observer treat the still-live original as newly
// introduced (LEGION-503).
func TestRecordStampedAskBlocksKeepsACopiedRenamesPreviousIDLive(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	service.addConnection(artifactID, 1, bob)
	editAsPeer(t, service, artifactID, appendBlockWithCraftedID(t,
		":::ask{urgency=\"high\" multiple=\"false\"}\nFirst question?\n:::\n", "first"))
	settleCurrentGeneration(t, service, artifactID)
	// This reuses "first"'s literal id on purpose, to produce a copy EnsureBlockIDs's repair re-mints.
	editAsPeer(t, service, artifactID, appendBlockWithCraftedID(t,
		":::ask{urgency=\"high\" multiple=\"false\"}\nDuplicate question?\n:::\n", "first"))
	settleCurrentGeneration(t, service, artifactID)

	state := service.room(artifactID)
	state.mu.Lock()
	_, stillHeld := state.askBlocks["first"]
	state.mu.Unlock()
	if !stillHeld {
		t.Errorf("state.askBlocks lost %q after a copied rename, even though the original live block still carries it", "first")
	}
}

// holdPeerEdit applies a browser's edit to the room on a goroutine of its own and returns once
// the edit's update observer reaches hook, one of the observer's test hooks, which holds it there.
// release lets the observer go on and returns once the edit has finished applying.
func holdPeerEdit(t *testing.T, service *Service, artifactID string, hook *func(room string), edit func(*pmdoc.Node) *pmdoc.Node) (release func()) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("document room is not resident")
	}
	_, update := peerEdit(t, room, edit)
	return holdObserver(t, service, artifactID, hook, func() error {
		return crdt.ApplyUpdateV1(room, update, "peer")
	})
}

// A joined edit's own id-repair stamp stages a renamed block's carried-forward author on the
// write (registerStampedAskBlocks), not directly into the room's pendingAskAuthors, because the
// same write can still be refused after the stamp runs and before it commits - refuseGrowth checks
// what the write leaves only after mutate returns (applyLive) - and a refused write must not leave
// the room holding a trace of it. Bob's browser leaves an ask block holding an id EnsureBlockIDs
// must repair live and unrepaired; an agent's edit large enough to trip refuseGrowth is refused,
// and the room's pendingAskAuthors must hold nothing afterward for any id the refused edit's own
// stamp renamed (LEGION-503).
func TestARefusedGrowthDoesNotLeaveACarriedAskAuthorPending(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	service.addConnection(artifactID, 1, bob)
	editAsPeer(t, service, artifactID, appendBlockWithCraftedID(t,
		":::ask{urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n", "x\x00"))

	huge := strings.Repeat("word ", 1_100_000/5) + "\n"
	_, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "insert", After: "end", Markdown: huge},
	}, session, nil)
	if !errors.Is(err, ErrDocumentTooLarge) {
		t.Fatalf("agent edit error = %v, want ErrDocumentTooLarge", err)
	}

	state := service.room(artifactID)
	state.mu.Lock()
	leaked := len(state.pendingAskAuthors)
	state.mu.Unlock()
	if leaked != 0 {
		t.Errorf("pendingAskAuthors holds %d entr(y/ies) after a refused write, want none: the refused edit's own id-repair stamp must not have registered its carried author", leaked)
	}
}

// A settlement that writes its version and deletes the pending authors it lists, and then fails
// before its own commit, takes nothing out of them: its transaction rolls back, so alice is still
// owed, and it marked no in-flight credit consumed. The next settlement lists her.
func TestASettlementThatAbandonsAfterWritingItsVersionReleasesWhatItRemembered(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	editAsConnectedPeer(t, service, artifactID, 1, alice, replaceRun("First.", "First, edited."))
	waitForLandedAppends(t, service, artifactID)
	owed := pendingAuthorRows(t, service.store, artifactID)
	if !slices.Equal(owed, []model.Actor{alice}) {
		t.Fatalf("pending authors before the settlement = %+v, want alice", owed)
	}

	injected := false
	service.afterSettleVersionWrite = func(room string) error {
		if room == artifactID && !injected {
			injected = true
			return errors.New("injected failure after the version write")
		}
		return nil
	}
	settleCurrentGeneration(t, service, artifactID)
	if !injected {
		t.Fatal("settlement never reached the window after its version write")
	}

	if after := pendingAuthorRows(t, service.store, artifactID); !slices.Equal(after, owed) {
		t.Errorf("pending authors after an abandoned settlement = %+v, want %+v unchanged", after, owed)
	}
	state := service.room(artifactID)
	state.mu.Lock()
	for seq, record := range state.inflight {
		if record.consumed {
			t.Errorf("in-flight credit %d is consumed after an abandoned settlement, want none", seq)
		}
	}
	state.mu.Unlock()

	service.afterSettleVersionWrite = nil
	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, "First, edited.\n\nSecond.\n")
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Contains(authors, alice) {
		t.Fatalf("the settlement's version lists %+v, want alice", authors)
	}
}

// A session that writes a copy of another document's open ask block is that block's author on the
// copy's document: settlement of the copy opens no ask, and the room keeps the session as the
// block's author, owed, through every settlement of the copy until one opens the block's own ask,
// once the source's block leaves its document. That ask names the session, not the copy's latest
// editor, and the source's ask and document never credit it (LEGION-651).
func TestACopiedAskBlocksAuthorIsKeptForTheAskItOpensOnceItsSourceIsRetracted(t *testing.T) {
	t.Parallel()
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service, original := newTestService(t)
	shared := ":::ask{#shared urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	seedServiceText(t, service, original, "Context\n\n"+shared)
	settleCurrentGeneration(t, service, original)
	sourceAuthor := blockAskAuthor(t, service, original, "shared")

	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Context\n")
	settleCurrentGeneration(t, service, copied)
	if _, err := joinedApplyOps(service, copied, []model.EditOp{
		{Op: "insert", After: "end", Markdown: shared},
	}, session, nil); err != nil {
		t.Fatalf("the session's copy: %v", err)
	}
	settleCurrentGeneration(t, service, copied)
	if count := asksOn(t, service, copied); count != 0 {
		t.Fatalf("the copy opened %d asks, want none", count)
	}
	// Another person's later edit makes them the copy's latest editor, whom a block with no
	// recorded author would be credited to.
	if _, err := joinedApplyOps(service, copied, []model.EditOp{
		{Op: "replace", Find: "Context", With: "Context, revisited"},
	}, bob, nil); err != nil {
		t.Fatalf("bob's edit: %v", err)
	}
	settleCurrentGeneration(t, service, copied)
	state := service.room(copied)
	state.mu.Lock()
	owed, recorded := state.askAuthors["shared"]
	state.mu.Unlock()
	if !recorded || owed != session {
		t.Fatalf("the copy's room owes the block to %#v (recorded %v), want the session", owed, recorded)
	}

	editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:1]
		return tree
	})
	settleCurrentGeneration(t, service, original)
	requireOneOpenAskOn(t, service, "shared", copied)
	// The ask row is visible once the copy's settlement commits, and that settlement forgets the
	// room's owed author as it commits, under the room's lock (consumeAskAuthorsLocked); the room
	// is read once the settlement has ended, so its count is read after the forgetting.
	waitFor(t, 10*time.Second, "the copy's settlement that opened its ask to end", func() bool {
		state.mu.Lock()
		defer state.mu.Unlock()
		return state.settling == 0
	})
	if author := blockAskAuthor(t, service, copied, "shared"); author != session {
		t.Errorf("the copy's own ask names %#v, want the session that wrote the block", author)
	}
	if opener := blockAskOpenedActor(t, service, copied, "shared"); opener != session {
		t.Errorf("the copy's ask.opened names %#v, want the session", opener)
	}
	// The settlement forgets the author after the transaction that opened the ask has committed
	// (consumeAskAuthorsLocked, which runs after commitSettlement), so the open ask above can be
	// read before the room has let the author go.
	waitFor(t, 10*time.Second, "the copy's room to forget the block's author once its ask has opened", func() bool {
		state.mu.Lock()
		defer state.mu.Unlock()
		_, still := state.askAuthors["shared"]
		return !still
	})
	if author := blockAskAuthor(t, service, original, "shared"); author != sourceAuthor {
		t.Errorf("the source's ask names %#v, want its own author %#v", author, sourceAuthor)
	}
	if slices.Contains(latestVersionAuthors(t, service, original), session) {
		t.Errorf("the source's document credits the session that wrote only the copy")
	}
}
