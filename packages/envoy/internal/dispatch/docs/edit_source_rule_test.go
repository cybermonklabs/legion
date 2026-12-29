package docs

import (
	"context"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

// The edit source an update leaves on the document's row is decided by one rule, whichever writer
// stores the update first: the room's own append, or a settlement whose read met the update before
// that append landed. An update whose credit names an author or a sender names its sender, and
// any other update leaves the row's edit source as it stands. The table below makes each kind of
// update in each order, on the settlement's first read and on the stamp's read of a document whose
// first read lacks block ids, on a closed issue and on an open one, and requires the same editor of
// each in both orders.

// editSourceUpdate is the kind of the update under test.
type editSourceUpdate int

const (
	// emptyCredit is a content change the room takes with no connection at all, whose credit
	// names no author and no sender (connectedCreditLocked).
	emptyCredit editSourceUpdate = iota
	// credited is bob's content change with bob the room's only connection, so its credit pins
	// the edit on him (soleConnectedActor).
	credited
	// uncredited is bob's retype of a run as it was, which the room renders as no change, so it
	// carries no credit while no live write is open (unchangedCredit).
	uncredited
)

func (update editSourceUpdate) String() string {
	return [...]string{"empty credit", "credited", "uncredited"}[update]
}

// editSourcePath is the read of the room the settlement reconciles and versions.
type editSourcePath int

const (
	// firstRead is the settlement's first read: the document holds every block id.
	firstRead editSourcePath = iota
	// stampRead is the stamp's read: the document holds a block with no id, so the settlement
	// stamps one and reads the room again inside the stamp's transaction (applyStamp).
	stampRead
)

func (path editSourcePath) String() string {
	return [...]string{"first read", "stamp"}[path]
}

// editSourceOrder is which writer stores the update under test first.
type editSourceOrder int

const (
	// roomFirst is the room's own append, landed before the settlement runs.
	roomFirst editSourceOrder = iota
	// settlementFirst is the settlement: the update's observer is held, which keeps the room's
	// persistence observer, run after it, from storing the update, and the settlement stores it.
	settlementFirst
)

func (order editSourceOrder) String() string {
	return [...]string{"room first", "settlement first"}[order]
}

// editSourceWho is an actor a row wants, named by its part in the fixture: alice, whose edit the
// row's pending row or kept editor names before the update under test, bob, the update's sole
// connected peer, and SettlementActor. noVersion is a closed issue's settlement that writes no
// version.
type editSourceWho int

const (
	whoAlice editSourceWho = iota
	whoBob
	whoSettlement
	noVersion
)

func (who editSourceWho) String() string {
	return [...]string{"alice", "bob", "SettlementActor", "no version"}[who]
}

// editSourceRow is one row of the table. On a closed issue it wants kept, the editor the
// settlement keeps (doc_closed_edit_sources), in whose name the reopen then moves the approval
// request, and version, the actor of the new version's artifact.version event. On an open issue it
// wants editor, the actor of the new version's artifact.version event, of the settlement's
// ask.edited for the indexed ask, of its check block's refusal (actor and disturbed_by) and of
// the approval request's move.
type editSourceRow struct {
	update  editSourceUpdate
	path    editSourcePath
	order   editSourceOrder
	closed  bool
	kept    editSourceWho
	version editSourceWho
	editor  editSourceWho
}

func (row editSourceRow) name() string {
	issue := "open"
	if row.closed {
		issue = "closed"
	}
	return row.update.String() + "/" + row.path.String() + "/" + row.order.String() + "/" + issue
}

var editSourceRows = []editSourceRow{
	{update: emptyCredit, path: firstRead, order: roomFirst, closed: true, kept: whoAlice, version: whoSettlement},
	{update: emptyCredit, path: stampRead, order: roomFirst, closed: true, kept: whoAlice, version: whoSettlement},
	{update: credited, path: firstRead, order: roomFirst, closed: true, kept: whoBob, version: whoBob},
	{update: credited, path: stampRead, order: roomFirst, closed: true, kept: whoBob, version: whoBob},
	{update: uncredited, path: firstRead, order: roomFirst, closed: true, kept: whoAlice, version: noVersion},
	{update: uncredited, path: stampRead, order: roomFirst, closed: true, kept: whoAlice, version: whoSettlement},
	{update: emptyCredit, path: firstRead, order: roomFirst, editor: whoAlice},
	{update: emptyCredit, path: stampRead, order: roomFirst, editor: whoAlice},
	{update: credited, path: firstRead, order: roomFirst, editor: whoBob},
	{update: credited, path: stampRead, order: roomFirst, editor: whoBob},
	{update: uncredited, path: firstRead, order: roomFirst, editor: whoAlice},
	{update: uncredited, path: stampRead, order: roomFirst, editor: whoAlice},
	{update: emptyCredit, path: firstRead, order: settlementFirst, closed: true, kept: whoAlice, version: whoSettlement},
	{update: emptyCredit, path: stampRead, order: settlementFirst, closed: true, kept: whoAlice, version: whoSettlement},
	{update: credited, path: firstRead, order: settlementFirst, closed: true, kept: whoBob, version: whoBob},
	{update: credited, path: stampRead, order: settlementFirst, closed: true, kept: whoBob, version: whoBob},
	{update: uncredited, path: firstRead, order: settlementFirst, closed: true, kept: whoAlice, version: noVersion},
	{update: uncredited, path: stampRead, order: settlementFirst, closed: true, kept: whoAlice, version: whoSettlement},
	{update: emptyCredit, path: firstRead, order: settlementFirst, editor: whoAlice},
	{update: emptyCredit, path: stampRead, order: settlementFirst, editor: whoAlice},
	{update: credited, path: firstRead, order: settlementFirst, editor: whoBob},
	{update: credited, path: stampRead, order: settlementFirst, editor: whoBob},
	{update: uncredited, path: firstRead, order: settlementFirst, editor: whoAlice},
	{update: uncredited, path: stampRead, order: settlementFirst, editor: whoAlice},
}

func TestTheEditSourceAnUpdateLeavesIsOneRuleOnEveryPath(t *testing.T) {
	t.Parallel()
	for _, row := range editSourceRows {
		t.Run(row.name(), func(t *testing.T) {
			t.Parallel()
			fixture := newEditSourceFixture(t, row)
			before := fixture.settleTheUpdate(t, row)
			if row.closed {
				fixture.requireClosedIssueValues(t, row, before)
			} else {
				fixture.requireOpenIssueValues(t, row, before)
			}
		})
	}
}

// editSourceFixture is a row's document, with what its values are read against.
type editSourceFixture struct {
	service    *Service
	artifactID string
	alice, bob model.Actor
	// approval is the approval request a settlement or the reopen moves; ask is the open issue's
	// indexed ask.
	approval string
	ask      string
	// run is the paragraph's text the update under test changes or retypes.
	run string
}

// newEditSourceFixture is a row's document before the update under test, with no peer connected.
//
// A closed issue's is settleEditWhileClosed's: its settlement keeps alice, and it owes nothing. An
// approval request is opened over the version before the closed issue's, so the reopen moves it
// (FollowClosedIssueVersions).
//
// An open issue's is aliceEditFixture's, with aboveBoundAsk indexed: after alice's committed write,
// alice's browser, alone connected, changes the ask's question and adds a check block carrying
// ci_check with no negative_control, which the room lands, so the pending row names alice and the
// settlement reconciles both blocks; a committed write refuses such a check block itself
// (refuseCICheckText). An approval request is opened over the latest version, which the
// settlement's version moves.
//
// On the stamp path the room then lands a paragraph with no block id, typed with no peer connected,
// whose credit names no one, so the row's edit source stands. On the first-read path the room
// holds every block id, so the settlement stamps nothing and reconciles its first read.
func newEditSourceFixture(t *testing.T, row editSourceRow) *editSourceFixture {
	t.Helper()
	fixture := &editSourceFixture{}
	if row.closed {
		fixture.service, fixture.artifactID, fixture.alice = settleEditWhileClosed(t)
		fixture.bob = model.Actor{Kind: "user", ID: "bob@example.com"}
		version, _, _ := latestDocumentVersion(t, fixture.service.store, fixture.artifactID)
		fixture.approval = openStoredApprovalAsk(t, fixture.service.store, fixture.artifactID, version-1)
		fixture.run = "Context, typed by alice inside the close margin."
	} else {
		fixture.service, fixture.artifactID, fixture.alice, fixture.bob = aliceEditFixture(t, "First.\n\n"+aboveBoundAsk)
		fixture.service.removeConnection(fixture.artifactID, 1)
		fixture.ask = blockAskOn(t, fixture.service, fixture.artifactID, "ship").ID
		fixture.service.addConnection(fixture.artifactID, 3, fixture.alice)
		editAsPeer(t, fixture.service, fixture.artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			tree = replaceRun("Should we ship?", "Should we ship, alice?")(tree)
			return appendBlocks(t, ciCheckOf("c1", `ci_check="go-test"`))(tree)
		})
		fixture.service.removeConnection(fixture.artifactID, 3)
		waitForLandedAppends(t, fixture.service, fixture.artifactID)
		fixture.approval = openStoredApprovalAsk(t, fixture.service.store, fixture.artifactID, latestVersionNumber(t, fixture.service, fixture.artifactID))
		fixture.run = "First, alice."
	}
	if row.path == stampRead {
		editAsPeer(t, fixture.service, fixture.artifactID, appendUnidentifiedBlocks(t, "Typed while no one was connected.\n"))
		waitForLandedAppends(t, fixture.service, fixture.artifactID)
	}
	tree, err := fixture.service.liveTree(fixture.service.srv.GetDoc(fixture.artifactID))
	if err != nil {
		t.Fatalf("read the room's tree: %v", err)
	}
	switch repairs := pmdoc.BlockIDRepairCount(tree); {
	case row.path == stampRead && repairs == 0:
		t.Fatal("the room holds no block to stamp, so this row's stamp path is not tested")
	case row.path == firstRead && repairs != 0:
		t.Fatalf("the room holds %d blocks to stamp, so this row's settlement would take the stamp path, not its first read", repairs)
	}
	return fixture
}

// editSourceBefore is where the document stood before the settlement of the update under test.
type editSourceBefore struct {
	version int
	event   int64
}

// settleTheUpdate makes the update under test in row's order and settles the document once. Room
// first, the room lands the update before the settlement: its own append must move the stored head,
// and the settlement must take the document's pending row, since a closed issue's row that wants no
// version and the kept editor reads the same with no settlement at all. Settlement first on the
// first read, the update's observer is held before it runs (beforeObserveUpdate), so the
// settlement's read delivers and credits it. Settlement first on the stamp path, the update is made
// once the settlement has read the room and before its stamp (afterSettleRead): a content change's
// observer is held once it has credited the change (afterCreditUpdate), and a retype, whose drain
// answers no change, so that hook never runs, is held before its observer runs and delivered by an
// exact read of the room the test makes (atPoint), whose drain arms no settlement for an entry
// through its own position, where the stamp's own observer would arm one and supersede the
// settlement. Settlement first, the settlement must have stored the update in its own transaction:
// the stored head moves by the update (and the stamp, on the stamp path), and once the held
// observer goes, the room's own append stores nothing more.
func (f *editSourceFixture) settleTheUpdate(t *testing.T, row editSourceRow) editSourceBefore {
	t.Helper()
	service, artifactID := f.service, f.artifactID
	switch row.update {
	case credited, uncredited:
		service.addConnection(artifactID, 2, f.bob)
	}
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("document room is not resident")
	}
	var edit func(*pmdoc.Node) *pmdoc.Node
	switch row.update {
	case emptyCredit:
		edit = replaceRun(f.run, f.run+" Then no one.")
	case credited:
		edit = replaceRun(f.run, f.run+" Then bob.")
	}
	var retyped []byte
	if row.update == uncredited {
		retyped = retypeRunAsPeer(t, room, f.run)
	}
	apply := func() error { return crdt.ApplyUpdateV1(room, retyped, "peer") }
	held := func(hook *func(room string)) func() {
		if edit != nil {
			return holdPeerEdit(t, service, artifactID, hook, edit)
		}
		return holdObserver(t, service, artifactID, hook, apply)
	}

	before := editSourceBefore{version: latestVersionNumber(t, service, artifactID), event: latestEventID(t, service.store)}
	head := storedHead(t, service.store, artifactID)
	var release func()
	switch {
	case row.order == roomFirst:
		if edit != nil {
			editAsPeer(t, service, artifactID, edit)
		} else if err := apply(); err != nil {
			t.Fatalf("apply bob's retype to the room: %v", err)
		}
		waitForLandedAppends(t, service, artifactID)
		if landed := storedHead(t, service.store, artifactID); landed < head+1 {
			t.Fatalf("the room's append left the stored head at %d, want at least %d: this row is for an update the room stores before the settlement", landed, head+1)
		}
		settleNow(service, artifactID)
		if owed, err := settlementPending(context.Background(), service.store.Pool, artifactID); err != nil || owed {
			t.Fatalf("after the settlement the document owes a settlement = %t (%v), want none: this row is for a settlement of the update the room stored", owed, err)
		}
		return before
	case row.path == firstRead:
		release = held(&service.beforeObserveUpdate)
		settleNow(service, artifactID)
	default:
		service.afterSettleRead = func(name string) {
			if name != artifactID || release != nil {
				return
			}
			if edit != nil {
				release = held(&service.afterCreditUpdate)
				return
			}
			release = held(&service.beforeObserveUpdate)
			if _, _, _, err := service.atPoint(artifactID, room, func(roomPoint, *crdt.ApplyView) {}); err != nil {
				t.Errorf("deliver bob's retype by an exact read of the room: %v", err)
			}
		}
		settleNow(service, artifactID)
		service.afterSettleRead = nil
		if release == nil {
			t.Fatal("the settlement never reached the window between its first read and its stamp")
		}
	}
	stored := int64(1)
	if row.path == stampRead {
		stored = 2
	}
	settled := storedHead(t, service.store, artifactID)
	if settled < head+stored {
		t.Fatalf("the settlement left the stored head at %d, want at least %d: this row is for a settlement that stores the update itself", settled, head+stored)
	}
	release()
	waitForLandedAppends(t, service, artifactID)
	if now := storedHead(t, service.store, artifactID); now != settled {
		t.Fatalf("the room's own append moved the stored head from %d to %d once its observer went: the settlement did not store the update", settled, now)
	}
	return before
}

// who is the actor want names in f's document.
func (f *editSourceFixture) who(want editSourceWho) model.Actor {
	switch want {
	case whoAlice:
		return f.alice
	case whoBob:
		return f.bob
	default:
		return SettlementActor
	}
}

// requireClosedIssueValues requires row's version, kept editor and the reopen's move of the
// approval request.
func (f *editSourceFixture) requireClosedIssueValues(t *testing.T, row editSourceRow, before editSourceBefore) {
	t.Helper()
	service, artifactID := f.service, f.artifactID
	latest := latestVersionNumber(t, service, artifactID)
	switch {
	case row.version == noVersion && latest != before.version:
		t.Errorf("the settlement wrote version %d, want none: the update changes nothing", latest)
	case row.version != noVersion && latest != before.version+1:
		t.Errorf("latest version = %d, want the settlement's version %d", latest, before.version+1)
	case row.version != noVersion:
		if actor := versionEventActor(t, service.store, artifactID, latest); actor != f.who(row.version) {
			t.Errorf("the settlement's version names %+v, want %s", actor, row.version)
		}
	}
	if kept := keptClosedEditSource(t, service, artifactID); kept == nil || !kept.SameAs(f.who(row.kept)) {
		t.Errorf("the settlement kept %+v as the document's closed edit source, want %s", kept, row.kept)
	}
	lastEvent := latestEventID(t, service.store)
	reopenTestIssue(t, service)
	moves := askEventsOf(t, eventsAfter(t, service.store, lastEvent), "ask.edited", f.approval)
	if len(moves) != 1 || !moves[0].actor.SameAs(f.who(row.kept)) {
		t.Errorf("the reopen moved the approval request with the ask.edited events %+v, want one in the name of %s", moves, row.kept)
	}
}

// requireOpenIssueValues requires row's editor on the settlement's version, its ask.edited, its
// check block's refusal and its move of the approval request.
func (f *editSourceFixture) requireOpenIssueValues(t *testing.T, row editSourceRow, before editSourceBefore) {
	t.Helper()
	service, artifactID := f.service, f.artifactID
	want := f.who(row.editor)
	if latest := latestVersionNumber(t, service, artifactID); latest != before.version+1 {
		t.Errorf("latest version = %d, want the settlement's version %d", latest, before.version+1)
	} else if actor := versionEventActor(t, service.store, artifactID, latest); actor != want {
		t.Errorf("the settlement's version names %+v, want %s", actor, row.editor)
	}
	appended := eventsAfter(t, service.store, before.event)
	if edits := askEventsOf(t, appended, "ask.edited", f.ask); len(edits) != 1 || !edits[0].actor.SameAs(want) {
		t.Errorf("the settlement appended the ask.edited events %+v of the indexed ask, want one in the name of %s", edits, row.editor)
	}
	if moves := askEventsOf(t, appended, "ask.edited", f.approval); len(moves) != 1 || !moves[0].actor.SameAs(want) {
		t.Errorf("the settlement moved the approval request with the ask.edited events %+v, want one in the name of %s", moves, row.editor)
	}
	refused := blockInvalidEventsAfter(t, service.store, before.event, "c1")
	if len(refused) != 1 || !refused[0].actor.SameAs(want) || !refused[0].disturbedBy.SameAs(want) {
		t.Errorf("the settlement appended the block.invalid events %+v of c1, want one in the name of %s, disturbed by %s", refused, row.editor, row.editor)
	}
}
