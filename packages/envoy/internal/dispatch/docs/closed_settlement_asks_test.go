package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A settlement of a closed issue's document saves the document and nothing beside it: it wakes
// nobody (commitVersion, planRepairs), it opens no ask for an ask block with no row, whatever the
// room's record of the issue reads (reconcileAskBlocks), and every write a person or a session
// makes on the closed issue is still refused after it (closed_settlement_test.go has the
// settlements themselves).

const closedIssueTestLead = 24 * time.Hour

// closeDOC1Ahead closes DOC-1 in the database alone, with the close past the whole test run.
// The issue row already reads closed, but the store still admits a browser append inside its
// close margin.
func closeDOC1Ahead(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update issues set closed_at = now() + make_interval(secs => $1) where key = 'DOC-1'`, closedIssueTestLead.Seconds()); err != nil {
		t.Fatalf("close DOC-1 in the database alone: %v", err)
	}
}

// appendedEvent is one event as the event log stores it: its type, its actor, whether it
// notifies anyone (events.Broker.Notify), and the id its payload names (an ask event's ask), empty
// for none.
type appendedEvent struct {
	kind   string
	actor  model.Actor
	notify bool
	id     string
}

// latestEventID is the id of the newest event the log holds, 0 for none.
func latestEventID(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
		t.Fatalf("read the newest event's id: %v", err)
	}
	return id
}

// eventsAfter is every event the log appended after the event whose id is after, oldest first.
func eventsAfter(t *testing.T, database *store.Store, after int64) []appendedEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select type, actor, notify, coalesce(payload->>'id', '') from events where id > $1 order by id
	`, after)
	if err != nil {
		t.Fatalf("read the events appended after %d: %v", after, err)
	}
	defer rows.Close()
	var appended []appendedEvent
	for rows.Next() {
		var event appendedEvent
		var actor []byte
		if err := rows.Scan(&event.kind, &actor, &event.notify, &event.id); err != nil {
			t.Fatalf("read an appended event: %v", err)
		}
		if err := json.Unmarshal(actor, &event.actor); err != nil {
			t.Fatalf("decode an appended event's actor: %v", err)
		}
		appended = append(appended, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events appended after %d: %v", after, err)
	}
	return appended
}

// editNoticeRows counts the document's edit-notice rows, held ones (holdEditNotice) included when
// held is false, and held ones alone when it is true.
func editNoticeRows(t *testing.T, database *store.Store, artifactID string, held bool) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from document_edit_notices where artifact_id = $1 and (not $2 or last_editor is null)
	`, artifactID, held).Scan(&count); err != nil {
		t.Fatalf("count the document's edit notices: %v", err)
	}
	return count
}

// A settlement of a closed issue's document wakes nobody (commitVersion). Two people are
// connected when one of them edits, so the version over that edit names nobody and leaves the
// document a held notice (holdEditNotice); then alice edits alone, and her edit is still pending
// when DOC-1 closes. The settlement the resumption runs on the closed issue versions alice's edit
// and lists her, but records no edit notice and deletes the held one, and every event it appends
// notifies nobody, none of them an ask's or an approval's. DOC-1 then reopens inside what would
// have been the notice's quiet time, and once that time has passed the sweep sends no notice; bob's
// edit after the reopen opens a notice that starts at the settled version, so it never carries
// alice's edit, which the settlement saved while DOC-1 was closed.
func TestASettlementAfterACloseWakesNobody(t *testing.T) {
	t.Parallel()
	service, artifactID, fake := newClosedAskServiceOnFake(t)
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n\nThird.\n")
	settleCurrentGeneration(t, service, artifactID)

	adam := model.Actor{Kind: "user", ID: "adam@example.com"}
	zoe := model.Actor{Kind: "user", ID: "zoe@example.com"}
	service.addConnection(artifactID, 1, adam)
	service.addConnection(artifactID, 2, zoe)
	editAsPeer(t, service, artifactID, replaceRun("First.", "First, typed by one of two people."))
	settleCurrentGeneration(t, service, artifactID)
	service.removeConnection(artifactID, 1)
	service.removeConnection(artifactID, 2)
	if held := editNoticeRows(t, service.store, artifactID, true); held != 1 {
		t.Fatalf("the version over the two people's edit left %d held edit notices, want one", held)
	}

	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	const alicesEdit = "Second, typed by alice before the close."
	editAsConnectedPeer(t, service, artifactID, 3, alice, replaceRun("Second.", alicesEdit))
	waitForLandedAppends(t, service, artifactID)
	before := latestVersionNumber(t, service, artifactID)
	closeTestIssue(t, service)
	if owed, err := settlementPending(ctx, service.store.Pool, artifactID); err != nil || !owed {
		t.Fatalf("the document owes a settlement at the close = %t (%v), want alice's edit pending", owed, err)
	}
	lastEvent := latestEventID(t, service.store)

	if err := service.resumeOwedSettlements(ctx, 0); err != nil {
		t.Fatalf("resume the closed issue's owed settlement: %v", err)
	}
	fake.AwaitArmedAt(t, "the closed issue's resumed settlement", fake.Now().Add(service.settle))
	fake.Advance(service.settle)
	waitForNoPendingSettlement(t, service, artifactID, "the closed issue's document to settle")
	settled, markdown, authors := latestDocumentVersion(t, service.store, artifactID)
	if settled <= before || !strings.Contains(markdown, alicesEdit) {
		t.Fatalf("the closed issue's settlement left version %d reading %q, want a version past %d holding alice's edit", settled, markdown, before)
	}
	if !slices.ContainsFunc(authors, alice.SameAs) {
		t.Fatalf("the settled version's authors are %+v, want alice, whose edit it saves", authors)
	}
	if rows := editNoticeRows(t, service.store, artifactID, false); rows != 0 {
		t.Fatalf("the closed issue's settlement left the document %d edit notices, want none: it records none and deletes the one it found", rows)
	}
	appended := eventsAfter(t, service.store, lastEvent)
	if len(appended) == 0 {
		t.Fatal("the closed issue's settlement appended no event, want at least its version's")
	}
	for _, event := range appended {
		if event.notify || strings.HasPrefix(event.kind, "ask.") || event.kind == "artifact.approved" {
			t.Fatalf("the closed issue's settlement appended %s by %+v (notify %t), want only events that notify nobody and none of an ask or an approval",
				event.kind, event.actor, event.notify)
		}
	}

	reopenTestIssue(t, service)
	// The quiet time has passed: a notice the settlement had left due would be due now.
	if _, err := service.store.Pool.Exec(ctx, `
		update document_edit_notices set due_at = now() - interval '1 second' where artifact_id = $1 and due_at is not null
	`, artifactID); err != nil {
		t.Fatalf("let the quiet time pass: %v", err)
	}
	sent, err := service.sendDueEditNotices(ctx)
	if err != nil {
		t.Fatalf("sweep the due edit notices: %v", err)
	}
	if edits := humanEdits(t, service.store, artifactID); sent != 0 || len(edits) != 0 {
		t.Fatalf("the sweep after the reopen sent %d notices (%d in the log), want none for the edit the closed issue's settlement saved", sent, len(edits))
	}

	bob := model.Actor{Kind: "user", ID: "bob@example.com"}
	editAsConnectedPeer(t, service, artifactID, 4, bob, replaceRun("Third.", "Third, typed by bob after the reopen."))
	settleCurrentGeneration(t, service, artifactID)
	row, open := readEditNotice(t, service, artifactID)
	if !open {
		t.Fatal("bob's settled edit after the reopen opened no edit notice")
	}
	if row.from < settled {
		t.Fatalf("bob's notice starts at version %d, want at or after %d, the version the closed issue's settlement wrote: it carries alice's edit", row.from, settled)
	}
}

// documentWritesRead is what a document holds that a write stores: its versions, and its stored
// updates, each counted and the updates' bytes digested in order.
type documentWritesRead struct {
	versions int
	updates  int
	digest   string
}

// readDocumentWrites reads the document's documentWritesRead.
func readDocumentWrites(t *testing.T, database *store.Store, artifactID string) documentWritesRead {
	t.Helper()
	var read documentWritesRead
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from artifact_versions where artifact_id = $1),
			(select count(*) from doc_updates where artifact_id = $1),
			(select coalesce(md5(string_agg(md5(update), ',' order by version)), '') from doc_updates where artifact_id = $1)
	`, artifactID).Scan(&read.versions, &read.updates, &read.digest); err != nil {
		t.Fatalf("read what the document stores: %v", err)
	}
	return read
}

// requireRefusedStoringNothing fails unless err, what a write answered, is the closed issue's
// refusal (ErrIssueClosed), and the document stores what it stored before: no version and no
// update of the write's.
func (f closedSettlementFixture) requireRefusedStoringNothing(t *testing.T, what string, err error, before documentWritesRead) {
	t.Helper()
	if !errors.Is(err, ErrIssueClosed) {
		t.Fatalf("%s on the closed issue = %v, want ErrIssueClosed", what, err)
	}
	f.requireNothingStored(t, what, before)
}

// requireNothingStored fails unless the document stores what it stored before: no version and no
// update since.
func (f closedSettlementFixture) requireNothingStored(t *testing.T, what string, before documentWritesRead) {
	t.Helper()
	if after := readDocumentWrites(t, f.database, f.artifactID); after != before {
		t.Fatalf("%s on the closed issue left the document %d versions and %d stored updates (digest %s), want %d and %d as before (digest %s)",
			what, after.versions, after.updates, after.digest, before.versions, before.updates, before.digest)
	}
}

// A closed issue's document still refuses every write that adds a person's or a session's text
// once a settlement has run on the closed issue (R4). alice's browser is admitted writable while
// CORE-1 is open, and CORE-1 then closes two minutes back in the database alone, as on a process
// that has not heard the close, so the room's record still reads the issue open. The resumption
// settles the document on the closed issue. After it, each of these answers ErrIssueClosed and
// stores no version and no update: the edit of the document mutation route (ApplyOps), a named
// version, a snapshot version without the owner-verified mark, and an injection through the
// document socket without it (allowInject). alice's keystroke, which her room takes past the close
// margin, is refused at the store (gateAppend), and the refusal closes her room. Once no room holds
// the document, a rebuild carrying markdown of a history that does not load is refused too.
func TestAClosedIssuesDocumentStillRefusesAPersonsWrite(t *testing.T) {
	t.Parallel()
	f := newClosedSettlementFixture(t)
	ctx := context.Background()
	alice := f.admitBeforeTheClose(t)
	before := latestVersionNumber(t, f.service, f.artifactID)
	f.resume(t)
	f.requireSettledFromTheStore(t, before)
	f.waitForNoSettlement(t)
	person := model.Actor{Kind: "user", ID: "alice"}
	stored := readDocumentWrites(t, f.database, f.artifactID)

	_, err := joinedApplyOps(f.service, f.artifactID, []model.EditOp{
		{Op: "replace", Find: closedSettlementParagraph, With: "Edited through the mutation route."},
	}, person, nil)
	f.requireRefusedStoringNothing(t, "the document mutation route's edit (ApplyOps)", err, stored)
	_, err = namedVersion(t, f.service, f.artifactID, "Named after the close", person)
	f.requireRefusedStoringNothing(t, "a named version", err, stored)
	err = joinedWrite(f.service, func(ctx context.Context) error {
		_, err := f.service.SnapshotVersion(ctx, f.artifactID, person)
		return err
	})
	f.requireRefusedStoringNothing(t, "a snapshot version without the owner-verified mark", err, stored)
	err = f.service.srv.Apply(ctx, f.artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(txn *crdt.Transaction) {
			fragment.InsertElement(txn, 0, crdt.NewYXmlElement("paragraph"))
		})
	})
	f.requireRefusedStoringNothing(t, "an injection through the document socket without the owner-verified mark", err, stored)

	typeOver(t, alice, closedSettlementParagraph, refusedKeystroke)
	requireEnds(t, alice, "the refusal of alice's keystroke past the close margin closed her room")
	waitForRefusedAppendClose(t, f.service)
	f.requireNothingStored(t, "alice's keystroke past the close margin", stored)
	if markdown := storedMarkdown(t, f.database, f.artifactID); markdown == "" || strings.Contains(markdown, refusedKeystroke) {
		t.Fatalf("the store holds %q, want the settled text without the keystroke the closed issue refused", markdown)
	}

	// A rebuild is for a history that does not load, so the document's is made one, with no room
	// holding it: the refusal of a closed issue's rebuild comes after both checks (RebuildDocument),
	// and the first refuses a document any room of this service holds (ErrDocumentLive), so no room
	// at all may hold it here, not only alice's. The settlement her keystroke armed runs on the
	// closed issue as on an open one, and its warm-up can load the document into a room of its own
	// once hers has closed, which would stay resident until it idles out (roomIdleTimeout), unless
	// her departure ran that settlement and her socket's end retired the room (retireSettlementRoom).
	// So the test waits for that settlement to end, as nothing here arms another, and evicts the
	// room it may have left (Evict closes nothing where no room is).
	f.waitForNoSettlement(t)
	if err := f.service.Evict(ctx, f.artifactID); err != nil {
		t.Fatalf("evict a room the settlement of alice's keystroke may have loaded: %v", err)
	}
	testwait.Until(t, "no room to hold the document", func() (string, bool) {
		if roomResident(f.service, f.artifactID) {
			return "room still resident", false
		}
		return "room absent", true
	})
	if _, err := f.database.Pool.Exec(ctx, `update doc_updates set update = '\xff'::bytea where artifact_id = $1`, f.artifactID); err != nil {
		t.Fatalf("make the document's history one that does not load: %v", err)
	}
	if _, err := NewPgVersioned(f.database).LoadDocument(ctx, f.artifactID); !errors.Is(err, ErrDocumentUnloadable) {
		t.Fatalf("load the document's history = %v, want ErrDocumentUnloadable", err)
	}
	unloadable := readDocumentWrites(t, f.database, f.artifactID)
	markdown := "Rebuilt from a person's markdown after the close.\n"
	_, _, err = rebuildDocument(t, f.service, f.artifactID, &markdown)
	f.requireRefusedStoringNothing(t, "a rebuild carrying markdown", err, unloadable)
}

// An ask block a browser writes into a room whose process has not heard its issue close gets no ask
// row, whatever that room reads (R2): the settlement goes by the issue row it reads under the
// issue's owner lock (settlement.issueClosed), not by the room's record (roomState.closed). Task
// B's room loads while DOC-1 is open and runs no room sync, so nothing tells B of the close, which
// is written by SQL a day ahead: the issue row reads closed from then on, and the store's close
// margin admits B's browser's block throughout the run (observedBeforeClose). B's own timer
// settles the document when the test moves the pair's fake clock past B's settle delay; its record
// reads the issue open when the settlement holds the document's owner lock, and the block is saved
// with no row, its author recorded for the reopen. Another build serves beside this one
// (serveTwoBuilds), so the block is saved resolved for that build's pages, which read a block's
// state from its markdown (unindexedAskWrite).
func TestAnAskBlockOnAServiceThatHasNotHeardTheCloseGetsNoRow(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	pair := newProcessPairOnClock(t, nil, fake)
	serveTwoBuilds(t, pair.database)
	ctx := context.Background()
	b := pair.taskB
	if err := b.warmLiveDocument(ctx, pair.artifactID); err != nil {
		t.Fatalf("load task B's room while DOC-1 is open: %v", err)
	}
	var readOpen, readClosed atomic.Int64
	b.afterSettleLock = func(room string) {
		if room != pair.artifactID {
			return
		}
		if b.roomClosed(room) {
			readClosed.Add(1)
		} else {
			readOpen.Add(1)
		}
	}
	closeDOC1Ahead(t, pair.database)
	// The relay's send bound (roomSyncSendTimeout) is armed on the same fake, so B's settle delay
	// stays under it: the one move that fires the settle moves the fake past no send's bound.
	b.settle = roomSyncSendTimeout / 2

	bob := model.Actor{Kind: "user", ID: "bob"}
	b.addConnection(pair.artifactID, 1, bob)
	editAsPeer(t, b, pair.artifactID, appendBlocks(t, ":::ask{#unheard-close urgency=\"med\" multiple=\"false\"}\nAsked where the close is not heard?\n:::\n"))
	b.removeConnection(pair.artifactID, 1)
	waitForLandedAppends(t, b, pair.artifactID)
	fake.AwaitArmedAt(t, "task B's settlement of bob's edit", fake.Now().Add(b.settle))
	fake.Advance(b.settle)
	const resolved = `#unheard-close urgency="med" multiple="false" state="resolved"`
	testwait.Until(t, "task B's timer to settle the document on the closed issue", func() (string, bool) {
		version, markdown, _ := latestDocumentVersion(t, pair.database, pair.artifactID)
		owed, err := settlementPending(t.Context(), pair.database.Pool, pair.artifactID)
		saved := strings.Contains(markdown, "Asked where the close is not heard?")
		return fmt.Sprintf("version=%d, block text saved=%t, settlement pending=%t, error=%v", version, saved, owed, err),
			saved && err == nil && !owed
	})
	if readOpen.Load() == 0 || readClosed.Load() != 0 {
		t.Fatalf("task B's settlements read its room's record open %d times and closed %d times at the owner lock, want open every time: its process has not heard the close",
			readOpen.Load(), readClosed.Load())
	}
	if rows := askRowCount(t, pair.taskA, pair.artifactID, "unheard-close"); rows != 0 {
		t.Fatalf("the block written on the closed issue has %d ask rows, want none", rows)
	}
	if _, markdown, _ := latestDocumentVersion(t, pair.database, pair.artifactID); !strings.Contains(markdown, resolved) {
		t.Fatalf("the settled version reads:\n%s\nwant the block saved resolved: %s", markdown, resolved)
	}
	recorded, err := readRecordedAskAuthors(ctx, pair.database.Pool, pair.artifactID)
	if err != nil {
		t.Fatalf("read the document's recorded ask block authors: %v", err)
	}
	if author, ok := recorded["unheard-close"]; !ok || !author.SameAs(bob) {
		t.Fatalf("the block's recorded author is %+v (recorded %t), want bob, for the ask the reopen's settlement opens", author, ok)
	}
}

// An ask a settlement retracted when its block left is restored once its issue reopens, though
// its block came back while the issue was closed (R2). alice deletes the block of an open ask,
// and the settlement retracts the ask. DOC-1 then closes, written by SQL a day ahead with
// nothing telling the room, so the store's close margin admits alice's undo, which brings the
// block back (observedBeforeClose). The settlement the resumption runs on the closed issue leaves
// the ask retracted and saves its block resolved, as its retracted ask's node holds it
// (keptAskState), and deletes the document's pending row. The reopen marks the document owed
// (MarkReopenOwedAskDocuments), and one resumption pass settles it on the open issue, which
// restores the ask as a returning block's ask is restored.
func TestARetractedAsksBlockThatReturnsWhileClosedIsRestoredAtTheReopen(t *testing.T) {
	t.Parallel()
	service, artifactID, _, fake := settleReturnedAskBlockWhileClosed(t)
	reopenTestIssue(t, service)
	resumeReturnedAskSettlement(t, service, artifactID, fake, "reopened", "the reopened issue's document to settle")
	if ask := blockAskOn(t, service, artifactID, "returning-ask"); ask.State != "open" || ask.Resolution != nil {
		t.Fatalf("after the reopen and a resumption pass the ask reads %s %+v, want it open again: its block is back in the document", ask.State, ask.Resolution)
	}
}

// The settlement after a reopen names the editor whose edit the closed issue's settlement saved,
// as the first settlement after a reopen named that editor before a closed issue's document
// settled: the closed issue's settlement keeps the editor it credited when its commit deletes the
// document's pending row (clearSettlementPending, doc_closed_edit_sources), and the reopen's mark,
// which writes the row again naming no editor of its own, takes that one
// (settlementPendingStatement). The setup is
// TestARetractedAsksBlockThatReturnsWhileClosedIsRestoredAtTheReopen's: alice's undo brings back
// the block of an ask a settlement retracted, inside the close margin, and the closed issue's
// settlement saves it. After the reopen the pending row names alice, and the settlement on the
// open issue restores the ask with an ask.opened in her name, which notifies, as her own
// edit's restoration of an ask does on an open issue.
func TestTheSettlementAfterAReopenCreditsTheEditorTheClosedSettlementSaved(t *testing.T) {
	t.Parallel()
	service, artifactID, alice, fake := settleReturnedAskBlockWhileClosed(t)
	ctx := context.Background()
	reopenTestIssue(t, service)
	if owed, named, err := readOwedSettlement(ctx, service.store.Pool, artifactID); err != nil || !owed || named == nil || !named.SameAs(alice) {
		t.Errorf("after the reopen the document's pending row owes %t naming %+v (%v), want it owed naming alice, whose edit the closed issue's settlement saved",
			owed, named, err)
	}
	lastEvent := latestEventID(t, service.store)
	resumeReturnedAskSettlement(t, service, artifactID, fake, "reopened", "the reopened issue's document to settle")
	var opened []appendedEvent
	for _, event := range eventsAfter(t, service.store, lastEvent) {
		if event.kind == "ask.opened" {
			opened = append(opened, event)
		}
	}
	if len(opened) != 1 || !opened[0].actor.SameAs(alice) || !opened[0].notify {
		t.Fatalf("the settlement after the reopen appended the ask.opened events %+v, want one, restoring the ask, in alice's name and notifying", opened)
	}
}

// settleReturnedAskBlockWhileClosed is the closed period of
// TestARetractedAsksBlockThatReturnsWhileClosedIsRestoredAtTheReopen: alice deletes the block of
// an open ask on the open issue, which a settlement retracts; DOC-1 closes in the database alone,
// a day ahead, so the close margin admits her undo, which brings the block back; and the
// resumption settles the document on the closed issue, saving the block resolved, as its
// retracted ask's node holds it (keptAskState), and leaving the ask retracted. It returns the
// service, the document, alice and the service's fake clock once that settlement has committed,
// with the document owing nothing.
func settleReturnedAskBlockWhileClosed(t *testing.T) (*Service, string, model.Actor, *clocktest.Fake) {
	t.Helper()
	service, artifactID, fake := newClosedAskServiceOnFake(t)
	ctx := context.Background()
	const block = ":::ask{#returning-ask urgency=\"med\" multiple=\"false\"}\nWill it come back?\n:::\n"
	seedServiceText(t, service, artifactID, "Context.\n\n"+block)
	settleCurrentGeneration(t, service, artifactID)
	if ask := blockAskOn(t, service, artifactID, "returning-ask"); ask.State != "open" {
		t.Fatalf("the seeded ask block's ask reads %s, want open", ask.State)
	}
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	editAsConnectedPeer(t, service, artifactID, 1, alice, WithoutAskBlocks)
	settleCurrentGeneration(t, service, artifactID)
	if ask := blockAskOn(t, service, artifactID, "returning-ask"); !settlementRetracted(ask) {
		t.Fatalf("the ask whose block alice deleted reads %s %+v, want the settlement's retraction", ask.State, ask.Resolution)
	}

	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the document's room while DOC-1 is open: %v", err)
	}
	closeDOC1Ahead(t, service.store)
	service.addConnection(artifactID, 2, alice)
	editAsPeer(t, service, artifactID, appendBlocks(t, block))
	service.removeConnection(artifactID, 2)
	waitForLandedAppends(t, service, artifactID)
	stopEditTimerBeforeResumption(service, artifactID)
	resumeReturnedAskSettlement(t, service, artifactID, fake, "closed", "the closed issue's document to settle the returned block")
	// The closed issue's settlement saves the returned block, whose ask it leaves retracted, with
	// what a version keeps of it on a fleet of one build: the state its ask's node holds, resolved
	// (keptAskState), as the release before saved it. The block is saved whole, its question
	// included.
	const saved = "\n:::ask{#returning-ask urgency=\"med\" multiple=\"false\" state=\"resolved\"}\nWill it come back?\n:::\n"
	if _, markdown, _ := latestDocumentVersion(t, service.store, artifactID); !strings.Contains(markdown, saved) {
		t.Fatalf("the closed issue's settlement left the latest version reading:\n%s\nwant the returned block saved resolved, as its ask's node holds it:%s", markdown, saved)
	}
	if ask := blockAskOn(t, service, artifactID, "returning-ask"); !settlementRetracted(ask) {
		t.Fatalf("the closed issue's settlement left the ask %s %+v, want it still retracted while DOC-1 is closed", ask.State, ask.Resolution)
	}
	return service, artifactID, alice, fake
}

// newClosedAskServiceOnFake is a document service on a new database and document whose clock is a
// clocktest fake with an hour's settle delay, so a settlement timer fires only when the test moves
// the fake past the deadline it was armed for. Cleanup shuts the service down through
// docstest.Shutdown, so a shutdown that never returns fails the test by name.
func newClosedAskServiceOnFake(t *testing.T) (*Service, string, *clocktest.Fake) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	fake := clocktest.New(time.Now())
	deps := testServiceDeps(database)
	deps.Clock, deps.Settle = fake, time.Hour
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	service.SetFormGate(formKept)
	return service, artifactID, fake
}

// stopEditTimerBeforeResumption stops the settlement timer the edit armed, which a close made only
// in SQL leaves armed. The fake has not moved since, so that timer is due at the moment the
// resumption arms its own for: without the stop, the settlement the test waits for could be the
// edit's rather than the resumption's.
func stopEditTimerBeforeResumption(service *Service, artifactID string) {
	if state := service.lockExistingState(artifactID); state != nil {
		service.stopSettleTimer(state.settle)
		service.unlockState(artifactID, state)
	}
}

// resumeReturnedAskSettlement runs the resumption, moves the service's fake clock past the
// settle delay the resumption armed its timer for, and waits until the document owes no settlement.
func resumeReturnedAskSettlement(t *testing.T, service *Service, artifactID string, fake *clocktest.Fake, state, what string) {
	t.Helper()
	if err := service.resumeOwedSettlements(testwait.Context(t), 0); err != nil {
		t.Fatalf("resume the %s issue's owed settlements: %v", state, err)
	}
	fake.AwaitArmedAt(t, "the "+state+" issue's resumed settlement", fake.Now().Add(service.settle))
	fake.Advance(service.settle)
	waitForNoPendingSettlement(t, service, artifactID, what)
}

// waitForNoPendingSettlement waits until the document owes no settlement (settlementPending),
// what naming what the test waits for.
func waitForNoPendingSettlement(t *testing.T, service *Service, artifactID, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		owed, err := settlementPending(t.Context(), service.store.Pool, artifactID)
		return fmt.Sprintf("settlement pending=%t, error=%v", owed, err), err == nil && !owed
	})
}

// keptClosedEditSource is the editor doc_closed_edit_sources keeps for artifactID, nil for none.
func keptClosedEditSource(t *testing.T, service *Service, artifactID string) *model.Actor {
	t.Helper()
	var raw []byte
	err := service.store.Pool.QueryRow(context.Background(), `select last_actor from doc_closed_edit_sources where artifact_id = $1`, artifactID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the document's closed edit source: %v", err)
	}
	var kept model.Actor
	if err := json.Unmarshal(raw, &kept); err != nil {
		t.Fatalf("decode the document's closed edit source: %v", err)
	}
	return &kept
}

// A reopen forgets the editor a closed issue's settlement kept for a document the reopen leaves
// owing no settlement (FollowClosedIssueVersions): no settlement left owed by the reopen names that
// editor, and a later write that names no editor of its own would otherwise write it back into the
// pending row it inserts (settlementPendingStatement). alice's edit inside the close margin is
// settled on the closed issue, which keeps her as the document's closed edit source. The document
// holds no ask block, so the reopen marks it owing nothing, and forgets alice. A server lifecycle
// write after it, which credits no one as the reopen's ask-state write does (withLifecycleWrite),
// leaves the pending row naming nobody, and its settlement's version is SettlementActor's.
func TestAReopenForgetsTheKeptEditorOfADocumentThatOwesNothing(t *testing.T) {
	t.Parallel()
	service, artifactID, _ := settleEditWhileClosed(t)
	ctx := context.Background()

	reopenTestIssue(t, service)
	if owed, err := settlementPending(ctx, service.store.Pool, artifactID); err != nil || owed {
		t.Fatalf("after the reopen the document owes a settlement = %t (%v), want none: this test is for a document the reopen leaves owing nothing", owed, err)
	}
	if kept := keptClosedEditSource(t, service, artifactID); kept != nil {
		t.Fatalf("after the reopen the document keeps %+v as its closed edit source, want none: it owes no settlement", *kept)
	}

	lastEvent := latestEventID(t, service.store)
	reopener := model.Actor{Kind: "user", ID: "carol"}
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.ApplyOps(withLifecycleWrite(ctx), artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Written by the server after the reopen.\n"}}, reopener, nil)
		return err
	}); err != nil {
		t.Fatalf("the server's lifecycle write after the reopen: %v", err)
	}
	if owed, named, err := readOwedSettlement(ctx, service.store.Pool, artifactID); err != nil || !owed || named != nil {
		t.Fatalf("after the lifecycle write the document owes %t naming %+v (%v), want it owed naming nobody", owed, named, err)
	}
	settleCurrentGeneration(t, service, artifactID)
	waitForNoPendingSettlement(t, service, artifactID, "the document to settle the lifecycle write")
	var versions []appendedEvent
	for _, event := range eventsAfter(t, service.store, lastEvent) {
		if event.kind == "artifact.version" {
			versions = append(versions, event)
		}
	}
	if len(versions) != 1 || !versions[0].actor.SameAs(SettlementActor) {
		t.Fatalf("the settlement of the lifecycle write appended the artifact.version events %+v, want one in the name of %+v", versions, SettlementActor)
	}
}

// settleEditWhileClosed is the closed period of TestAReopenForgetsTheKeptEditorOfADocumentThatOwesNothing:
// DOC-1 closes in the database alone, a day ahead, so the close margin admits alice's edit of
// the document's one paragraph, and the resumption settles the document on the closed issue, which
// keeps alice as its closed edit source. It answers the service, the document and alice once that
// settlement has committed, with the document owing nothing and the fake clock held so no
// later settlement runs unless the test runs it.
func settleEditWhileClosed(t *testing.T) (*Service, string, model.Actor) {
	t.Helper()
	service, artifactID, fake := newClosedAskServiceOnFake(t)
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "Context.\n")
	settleCurrentGeneration(t, service, artifactID)
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the document's room while DOC-1 is open: %v", err)
	}
	closeDOC1Ahead(t, service.store)
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	service.addConnection(artifactID, 1, alice)
	editAsPeer(t, service, artifactID, replaceRun("Context.", "Context, typed by alice inside the close margin."))
	service.removeConnection(artifactID, 1)
	waitForLandedAppends(t, service, artifactID)
	stopEditTimerBeforeResumption(service, artifactID)
	if err := service.resumeOwedSettlements(ctx, 0); err != nil {
		t.Fatalf("resume the closed issue's owed settlement: %v", err)
	}
	fake.AwaitArmedAt(t, "the closed issue's resumed settlement", fake.Now().Add(service.settle))
	fake.Advance(service.settle)
	waitForNoPendingSettlement(t, service, artifactID, "the closed issue's document to settle alice's edit")
	if kept := keptClosedEditSource(t, service, artifactID); kept == nil || !kept.SameAs(alice) {
		t.Fatalf("the closed issue's settlement kept %+v as the document's closed edit source, want alice", kept)
	}
	return service, artifactID, alice
}

// A closed issue's settlement that saves nothing keeps the editor the settlement before it kept
// (settlement.savedNothing): it credits SettlementActor only because it finds nothing to credit, so
// the reopen after it still moves the document's approval request in that editor's name
// (FollowClosedIssueVersions), and a move that hands the request to its agent wakes the agent
// (events.Broker.Notify). Such a settlement runs when the document's settlement is armed while a
// settlement is past its last generation check, as the resumption's pick of the pending row that
// settlement is about to delete arms it. alice's edit inside the close margin is settled on the
// closed issue, which keeps alice. A second settlement then finds nothing owed; one more finds a
// pending row naming no editor and nothing else, whose deletion shows that it committed. Neither
// writes a version or stores an update, and the document still keeps alice after each.
func TestAClosedIssuesSettlementThatSavesNothingKeepsTheKeptEditor(t *testing.T) {
	t.Parallel()
	service, artifactID, alice := settleEditWhileClosed(t)
	ctx := context.Background()
	version, _, _ := latestDocumentVersion(t, service.store, artifactID)
	head := storedHead(t, service.store, artifactID)
	savesNothing := func(what string) {
		t.Helper()
		settleNow(service, artifactID)
		if now, _, _ := latestDocumentVersion(t, service.store, artifactID); now != version {
			t.Fatalf("%s left the latest version %d, want %d: this test is for a settlement that writes no version", what, now, version)
		}
		if now := storedHead(t, service.store, artifactID); now != head {
			t.Fatalf("%s left the stored head at %d, want %d: this test is for a settlement that stores no update", what, now, head)
		}
		if owed, err := settlementPending(ctx, service.store.Pool, artifactID); err != nil || owed {
			t.Fatalf("after %s the document owes a settlement = %t (%v), want none", what, owed, err)
		}
		if kept := keptClosedEditSource(t, service, artifactID); kept == nil || !kept.SameAs(alice) {
			t.Fatalf("after %s the document keeps %+v as its closed edit source, want alice: the settlement saved nothing", what, kept)
		}
	}
	savesNothing("a settlement that finds nothing owed")
	if _, err := service.store.Pool.Exec(ctx, `insert into doc_settlements_pending (artifact_id, last_actor) values ($1, null)`, artifactID); err != nil {
		t.Fatalf("owe the document's settlement naming no editor: %v", err)
	}
	savesNothing("a settlement of a pending row that names no editor")
}

// A closed issue's settlement that finds no pending row and stores nothing of the room but a
// block-id stamp of its own keeps the editor the settlement before it kept: the stamp's append,
// queued in the settlement's transaction, inserts the row naming the document's closed edit
// source, as any append credited to no one does (settlementPendingStatement), and the settlement
// reads that row before its write phase has written it. alice's edit inside the close margin was
// settled already, which kept her; a paragraph without a block id, typed by a browser while no one
// was connected, so credited to no one, is then stored by the room's own append, and the pending
// row that append wrote is taken out by hand, so the settlement finds no row and stores only its
// stamp. The reopen then moves the document's approval request, opened over the version before
// the closed issue's, in alice's name (FollowClosedIssueVersions).
func TestAClosedIssuesSettlementThatStoresOnlyItsStampKeepsTheKeptEditor(t *testing.T) {
	t.Parallel()
	service, artifactID, alice := settleEditWhileClosed(t)
	ctx := context.Background()
	version, _, _ := latestDocumentVersion(t, service.store, artifactID)
	approval := openStoredApprovalAsk(t, service.store, artifactID, version-1)
	editAsPeer(t, service, artifactID, appendUnidentifiedBlocks(t, "Typed while no one was connected.\n"))
	waitForLandedAppends(t, service, artifactID)
	if _, err := service.store.Pool.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("take out the document's pending row: %v", err)
	}
	tree, err := service.liveTree(service.srv.GetDoc(artifactID))
	if err != nil {
		t.Fatalf("read the room's tree: %v", err)
	}
	if repairs := pmdoc.BlockIDRepairCount(tree); repairs == 0 {
		t.Fatal("the room has no block to stamp, so nothing here is tested")
	}
	head := storedHead(t, service.store, artifactID)
	settleNow(service, artifactID)
	if now := storedHead(t, service.store, artifactID); now != head+1 {
		t.Fatalf("the settlement left the stored head at %d, want %d: this test is for a settlement that stores its stamp alone", now, head+1)
	}
	if now, markdown, _ := latestDocumentVersion(t, service.store, artifactID); now != version+1 || !strings.Contains(markdown, "Typed while no one was connected.") {
		t.Fatalf("the settlement left version %d reading:\n%s\nwant version %d holding the typed paragraph", now, markdown, version+1)
	}
	if owed, err := settlementPending(ctx, service.store.Pool, artifactID); err != nil || owed {
		t.Fatalf("after the settlement the document owes a settlement = %t (%v), want none", owed, err)
	}
	if kept := keptClosedEditSource(t, service, artifactID); kept == nil || !kept.SameAs(alice) {
		t.Errorf("the settlement kept %+v as the document's closed edit source, want alice: it stored nothing but its own stamp", kept)
	}
	lastEvent := latestEventID(t, service.store)
	reopenTestIssue(t, service)
	moves := askEventsOf(t, eventsAfter(t, service.store, lastEvent), "ask.edited", approval)
	if len(moves) != 1 || !moves[0].actor.SameAs(alice) {
		t.Errorf("the reopen moved the approval request with the ask.edited events %+v, want one in alice's name, whose text the closed issue's versions hold", moves)
	}
}

// A settlement on an open issue forgets the editor a closed issue's settlement kept for its
// document (clearSettlementPending with no kept editor): it named its editor itself. The setup is
// TestTheSettlementAfterAReopenCreditsTheEditorTheClosedSettlementSaved's: alice's undo brings back
// the block of an ask a settlement retracted, inside the close margin, and the closed issue's
// settlement saves it and keeps alice. The reopen marks the document owed, so it keeps alice for
// that settlement, and the settlement on the open issue deletes her.
func TestAnOpenIssuesSettlementForgetsTheKeptEditor(t *testing.T) {
	t.Parallel()
	service, artifactID, alice, fake := settleReturnedAskBlockWhileClosed(t)
	reopenTestIssue(t, service)
	if kept := keptClosedEditSource(t, service, artifactID); kept == nil || !kept.SameAs(alice) {
		t.Fatalf("after the reopen the document keeps %+v as its closed edit source, want alice for the settlement it owes", kept)
	}
	resumeReturnedAskSettlement(t, service, artifactID, fake, "reopened", "the reopened issue's document to settle")
	if kept := keptClosedEditSource(t, service, artifactID); kept != nil {
		t.Fatalf("after the settlement on the open issue the document keeps %+v as its closed edit source, want none", *kept)
	}
}
