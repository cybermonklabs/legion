//go:build testhooks

package docs

import (
	"context"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type editSourcePath int

const (
	firstRead editSourcePath = iota
	stampRead
)

func (path editSourcePath) String() string {
	return [...]string{"first read", "stamp"}[path]
}

type editSourceOrder int

const (
	roomFirst editSourceOrder = iota
	settlementFirst
)

func (order editSourceOrder) String() string {
	return [...]string{"room first", "settlement first"}[order]
}

type editSourceRow struct {
	update         editSourceUpdate
	path           editSourcePath
	order          editSourceOrder
	closed         bool
	kept           editSourceWho
	version        editSourceWho
	editor         editSourceWho
	storedAsChange bool
}

func (row editSourceRow) name() string {
	issue := "open"
	if row.closed {
		issue = "closed"
	}
	name := row.update.String() + "/" + row.path.String() + "/" + row.order.String() + "/" + issue
	if row.storedAsChange {
		name += "/stored as a change"
	}
	return name
}

var editSourceRows = []editSourceRow{
	{update: emptyCredit, path: firstRead, order: roomFirst, closed: true, kept: whoAlice, version: whoSettlement},
	{update: emptyCredit, path: stampRead, order: roomFirst, closed: true, kept: whoAlice, version: whoSettlement},
	{update: credited, path: firstRead, order: roomFirst, closed: true, kept: whoBob, version: whoBob},
	{update: credited, path: stampRead, order: roomFirst, closed: true, kept: whoBob, version: whoBob},
	{update: uncredited, path: firstRead, order: roomFirst, closed: true, kept: whoAlice, version: noVersion},
	{update: uncredited, path: firstRead, order: roomFirst, closed: true, kept: whoAlice, version: noVersion, storedAsChange: true},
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

type editSourceFixture struct {
	service    *Service
	artifactID string
	alice, bob model.Actor
	approval   string
	ask        string
	run        string
}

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

type editSourceBefore struct {
	version int
	event   int64
}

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
	if row.storedAsChange {
		if stored, err := service.store.Pool.Exec(context.Background(), `
			update doc_updates set content_changed = true
			where artifact_id = $1 and version = (select max(version) from doc_updates where artifact_id = $1) and not content_changed
		`, artifactID); err != nil || stored.RowsAffected() != 1 {
			t.Fatalf("store the update as a change of content: %v (%v), want one row", stored, err)
		}
	}
	lastEvent := latestEventID(t, service.store)
	reopenTestIssue(t, service)
	moves := askEventsOf(t, eventsAfter(t, service.store, lastEvent), "ask.edited", f.approval)
	if len(moves) != 1 || !moves[0].actor.SameAs(f.who(row.kept)) {
		t.Errorf("the reopen moved the approval request with the ask.edited events %+v, want one in the name of %s", moves, row.kept)
	}
}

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
