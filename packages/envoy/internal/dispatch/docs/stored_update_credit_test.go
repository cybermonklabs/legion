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

func settleReadCredited(t *testing.T, service *Service, artifactID string, edit func(*pmdoc.Node) *pmdoc.Node) (release func()) {
	t.Helper()
	release = holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, edit)
	settleCurrentGeneration(t, service, artifactID)
	return release
}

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

const aboveBoundAsk = ":::ask{#ship urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n"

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

type refusedBlock struct {
	actor, disturbedBy model.Actor
}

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

func TestAStoredEditNoOnePersonCanBeCreditedWithNamesNoEditor(t *testing.T) {
	t.Parallel()
	twoEditors := func(t *testing.T) (*Service, string, model.Actor) {
		t.Helper()
		service, artifactID, alice, _ := aliceEditFixture(t, "First.\n\n"+aboveBoundAsk)
		service.addConnection(artifactID, 2, model.Actor{Kind: "user", ID: "carol"})
		return service, artifactID, alice
	}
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

var agentVersionActor = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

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

type agentWriteRace struct {
	update func(t *testing.T, room *crdt.Doc) []byte
	write  func(service *Service, artifactID string) error
}

var retypedUnderAReplacement = agentWriteRace{
	update: func(t *testing.T, room *crdt.Doc) []byte { return retypeRunAsPeer(t, room, "Second.") },
	write: func(service *Service, artifactID string) error {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Second.", With: "Second, agent."}}, agentVersionActor, nil)
		return err
	},
}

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
