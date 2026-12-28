package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const closedIssueTestLead = 24 * time.Hour

func closeDOC1Ahead(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update issues set closed_at = now() + make_interval(secs => $1) where key = 'DOC-1'`, closedIssueTestLead.Seconds()); err != nil {
		t.Fatalf("close DOC-1 in the database alone: %v", err)
	}
}

type appendedEvent struct {
	kind   string
	actor  model.Actor
	notify bool
	id     string
}

func latestEventID(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
		t.Fatalf("read the newest event's id: %v", err)
	}
	return id
}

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

type documentWritesRead struct {
	versions int
	updates  int
	digest   string
}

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

func (f closedSettlementFixture) requireNothingStored(t *testing.T, what string, before documentWritesRead) {
	t.Helper()
	if after := readDocumentWrites(t, f.database, f.artifactID); after != before {
		t.Fatalf("%s on the closed issue left the document %d versions and %d stored updates (digest %s), want %d and %d as before (digest %s)",
			what, after.versions, after.updates, after.digest, before.versions, before.updates, before.digest)
	}
}

func TestARetractedAsksBlockThatReturnsWhileClosedIsRestoredAtTheReopen(t *testing.T) {
	t.Parallel()
	service, artifactID, _, fake := settleReturnedAskBlockWhileClosed(t)
	reopenTestIssue(t, service)
	resumeReturnedAskSettlement(t, service, artifactID, fake, "reopened", "the reopened issue's document to settle")
	if ask := blockAskOn(t, service, artifactID, "returning-ask"); ask.State != "open" || ask.Resolution != nil {
		t.Fatalf("after the reopen and a resumption pass the ask reads %s %+v, want it open again: its block is back in the document", ask.State, ask.Resolution)
	}
}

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
	const saved = "\n:::ask{#returning-ask urgency=\"med\" multiple=\"false\" state=\"resolved\"}\nWill it come back?\n:::\n"
	if _, markdown, _ := latestDocumentVersion(t, service.store, artifactID); !strings.Contains(markdown, saved) {
		t.Fatalf("the closed issue's settlement left the latest version reading:\n%s\nwant the returned block saved resolved, as its ask's node holds it:%s", markdown, saved)
	}
	if ask := blockAskOn(t, service, artifactID, "returning-ask"); !settlementRetracted(ask) {
		t.Fatalf("the closed issue's settlement left the ask %s %+v, want it still retracted while DOC-1 is closed", ask.State, ask.Resolution)
	}
	return service, artifactID, alice, fake
}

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

func stopEditTimerBeforeResumption(service *Service, artifactID string) {
	if state := service.lockExistingState(artifactID); state != nil {
		service.stopSettleTimer(state.settle)
		service.unlockState(artifactID, state)
	}
}

func resumeReturnedAskSettlement(t *testing.T, service *Service, artifactID string, fake *clocktest.Fake, state, what string) {
	t.Helper()
	if err := service.resumeOwedSettlements(testwait.Context(t), 0); err != nil {
		t.Fatalf("resume the %s issue's owed settlements: %v", state, err)
	}
	fake.AwaitArmedAt(t, "the "+state+" issue's resumed settlement", fake.Now().Add(service.settle))
	fake.Advance(service.settle)
	waitForNoPendingSettlement(t, service, artifactID, what)
}

func waitForNoPendingSettlement(t *testing.T, service *Service, artifactID, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		owed, err := settlementPending(t.Context(), service.store.Pool, artifactID)
		return fmt.Sprintf("settlement pending=%t, error=%v", owed, err), err == nil && !owed
	})
}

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
