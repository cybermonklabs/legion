//go:build testhooks

package docs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const parkedQuestion = "Can we ship on Monday?"

func TestAParkedDeletionSettlesItsAskAfterTheRoomCatchesUp(t *testing.T) {
	t.Parallel()
	pair, page, settles, release := parkedQuestionRoom(t, false)
	parkQuestionDeletion(t, pair, page)
	requireParkedDeletionDebt(t, pair.taskA, pair.artifactID)
	catchUpParkedQuestion(t, pair, release)
	resumeParkedDeletion(t, pair.taskA, pair.artifactID, settles)
	if ask := blockAskOn(t, pair.taskA, pair.artifactID, "parked-question"); ask.Question != "Can we ship?" {
		t.Fatalf("the resumed settlement left the ask's question %q, want %q", ask.Question, "Can we ship?")
	}
	markdown, cursor := latestVersionOf(t, pair.database, pair.artifactID)
	if !strings.Contains(markdown, "\nCan we ship?\n") || cursor != storedHead(t, pair.database, pair.artifactID) {
		t.Fatalf("the settled version reads %q at update %d, want the shorter question at the stored head", markdown, cursor)
	}
}

func TestAParkedDeletionRepairsAnAnsweredBlockAfterTheCloseSweepEnds(t *testing.T) {
	t.Parallel()
	pair, page, settles, release := parkedQuestionRoom(t, true)
	parkQuestionDeletion(t, pair, page)
	requireParkedDeletionDebt(t, pair.taskA, pair.artifactID)
	catchUpParkedQuestion(t, pair, release)
	ask := blockAskOn(t, pair.taskB, pair.artifactID, "parked-question")
	if ask.State != "answered" {
		t.Fatalf("the ask before the close reads %s, want answered", ask.State)
	}
	closeTestIssue(t, pair.taskA)
	closeSweep, endSweep := context.WithCancel(testwait.Context(t))
	tx, err := pair.database.Pool.Begin(closeSweep)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	joined, ledger := pair.taskA.Join(closeSweep, tx)
	defer ledger.Discard()
	endSweep()
	if err := pair.taskA.WriteIssueAskStates(joined, "DOC-1", []asks.Ask{ask}, model.Actor{Kind: "user", ID: "alice"}, nil, CopiesNow); !errors.Is(err, context.Canceled) {
		t.Fatalf("the ended close sweep returned %v, want context.Canceled", err)
	}
	ledger.Discard()
	_ = tx.Rollback(context.Background())
	if markdown := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(markdown, "\nCan we ship?\n") {
		t.Fatalf("the ended close sweep already corrected the block: %q", markdown)
	}
	requireParkedDeletionDebt(t, pair.taskA, pair.artifactID)
	before := latestEventID(t, pair.database)
	resumeParkedDeletion(t, pair.taskA, pair.artifactID, settles)
	if markdown := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(markdown, "\n"+parkedQuestion+"\n") {
		t.Fatalf("the resumed settlement left the closed issue's answered block reading %q, want its decided question %q", markdown, parkedQuestion)
	}
	if now := blockAskOn(t, pair.taskA, pair.artifactID, "parked-question"); now.Question != parkedQuestion || now.State != "answered" {
		t.Fatalf("the closed settlement changed the answered ask to %s %q", now.State, now.Question)
	}
	for _, event := range eventsAfter(t, pair.database, before) {
		if event.notify || strings.HasPrefix(event.kind, "ask.") {
			t.Fatalf("the closed settlement appended %s with notify=%t", event.kind, event.notify)
		}
	}
}

func TestAParkedDeletionOwesItsSettlementOnceItsTextArrives(t *testing.T) {
	t.Parallel()
	settles := clocktest.New(time.Now())
	pair := newProcessPairOnClock(t, nil, settles)
	runCatchUps(t, pair.taskA)
	page := dialWritableStatusFramePage(t, pair.serverA.URL, pair.artifactID)
	page.handshake()
	stopEditTimerBeforeResumption(pair.taskA, pair.artifactID)
	number, markdown, _ := latestDocumentVersion(t, pair.database, pair.artifactID)
	writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(page.doc, nil), 843)
	typed := docspeer.Transact(writer, typeParagraph(writer, "Text that comes later."))
	text := firstPageText(t, elementOfType(t, writer.GetXmlFragment(fragmentName), "paragraph"))
	deletion := docspeer.Transact(writer, func(tx *crdt.Transaction) { text.Delete(tx, 0, len("Text ")) })
	page.sendSync(ygsync.EncodeUpdate(deletion))
	page.awaitAnsweredZero(1, "the deletion whose text comes later")
	if pending := pair.taskA.srv.GetDoc(pair.artifactID).PendingStats(); pending.DeleteRanges == 0 || pending.Guarded != 0 {
		t.Fatalf("the room parks %+v, want an ordinary parked deletion", pending)
	}
	if owed, err := settlementPending(testwait.Context(t), pair.database.Pool, pair.artifactID); err != nil || owed {
		t.Fatalf("a deletion that changed no stored text left settlement debt=%t (%v), want none", owed, err)
	}
	now, saved, _ := latestDocumentVersion(t, pair.database, pair.artifactID)
	if now != number || saved != markdown {
		t.Fatalf("the unchanged document became version %d %q, want version %d %q", now, saved, number, markdown)
	}
	if got := storedMarkdown(t, pair.database, pair.artifactID); got != markdown {
		t.Fatalf("the unresolved deletion changed the stored text to %q, want %q", got, markdown)
	}
	report, err := CheckStoredOrder(testwait.Context(t), pair.database.Pool, doctext.Go(), pair.artifactID, time.Time{})
	if err != nil || report.Refused != "" || len(report.Mismatches) != 0 || report.UpdatesAwaitingPredecessor != 1 {
		t.Fatalf("the stored-order check = %+v (%v), want only one update awaiting its predecessor", report, err)
	}

	before := storedHead(t, pair.database, pair.artifactID)
	page.sendSync(ygsync.EncodeUpdate(typed))
	testwait.Eventually(t, "the deletion's text to be stored", func() bool { return storedHead(t, pair.database, pair.artifactID) > before })
	stopEditTimerBeforeResumption(pair.taskA, pair.artifactID)
	requireParkedDeletionDebt(t, pair.taskA, pair.artifactID)
	resumeParkedDeletion(t, pair.taskA, pair.artifactID, settles)
	if _, saved, _ := latestDocumentVersion(t, pair.database, pair.artifactID); !strings.Contains(saved, "that comes later.") || strings.Contains(saved, "Text that") {
		t.Fatalf("the version after the text came reads %q, want the text without its deleted word", saved)
	}
}

func parkedQuestionRoom(t *testing.T, answered bool) (processPair, *statusFramePage, *clocktest.Fake, func()) {
	t.Helper()
	settles := clocktest.New(time.Now())
	pair := newProcessPairOnClock(t, nil, settles)
	runCatchUps(t, pair.taskA)
	page := dialWritableStatusFramePage(t, pair.serverA.URL, pair.artifactID)
	page.handshake()
	release := holdCatchUpLane(t, pair.taskA)
	writeThroughLedger(t, pair.taskB, pair.artifactID, model.Actor{Kind: "user", ID: "alice"},
		":::ask{#parked-question urgency=\"med\" multiple=\"false\"}\n"+parkedQuestion+"\n:::\n", withoutVersion)
	settleCurrentGeneration(t, pair.taskB, pair.artifactID)
	if answered {
		answerBlockAsk(t, pair.taskB, pair.artifactID)
		settleCurrentGeneration(t, pair.taskB, pair.artifactID)
	}
	waitForNoPendingSettlement(t, pair.taskB, pair.artifactID, "the original ask to settle")
	stopEditTimerBeforeResumption(pair.taskA, pair.artifactID)
	stopEditTimerBeforeResumption(pair.taskB, pair.artifactID)
	if !roomBehind(t, pair.taskA, pair.artifactID) {
		t.Fatal("the room already holds the ask it must park a deletion of")
	}
	return pair, page, settles, release
}

func parkQuestionDeletion(t *testing.T, pair processPair, page *statusFramePage) {
	t.Helper()
	loaded, err := NewPgVersioned(pair.database).Load(testwait.Context(t), pair.artifactID)
	if err != nil {
		t.Fatal(err)
	}
	writer := copyPageDocument(t, loaded.Update, 842)
	text := firstPageText(t, elementOfType(t, writer.GetXmlFragment(fragmentName), "ask"))
	deletion := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		text.Delete(tx, len("Can we ship"), len(" on Monday"))
	})
	page.sendSync(ygsync.EncodeUpdate(deletion))
	page.awaitAnsweredZero(1, "the deletion of the question the room lacks")
	if pending := pair.taskA.srv.GetDoc(pair.artifactID).PendingStats(); pending.DeleteRanges == 0 || pending.Guarded != 0 {
		t.Fatalf("the room parks %+v, want the question's deletion parked as ordinary bytes", pending)
	}
	if markdown := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(markdown, "\nCan we ship?\n") {
		t.Fatalf("the stored deletion left the question reading %q, want the shorter question", markdown)
	}
}

func requireParkedDeletionDebt(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	owed, err := settlementPending(testwait.Context(t), service.store.Pool, artifactID)
	if err != nil || !owed {
		t.Fatalf("the parked deletion left settlement debt=%t (%v), want a durable debt", owed, err)
	}
	var changed bool
	if err := service.store.Pool.QueryRow(testwait.Context(t), `
		select content_changed from doc_updates where artifact_id = $1 order by version desc limit 1
	`, artifactID).Scan(&changed); err != nil || !changed {
		t.Fatalf("the parked deletion's content_changed=%t (%v), want true", changed, err)
	}
}

func catchUpParkedQuestion(t *testing.T, pair processPair, release func()) {
	t.Helper()
	release()
	awaitCatchUpLane(t, pair.taskA)
	if pending := pair.taskA.srv.GetDoc(pair.artifactID).PendingStats(); pending.DeleteRanges != 0 {
		t.Fatalf("the caught-up room still parks %+v", pending)
	}
	if markdown := currentLiveMarkdown(t, pair.taskA, pair.artifactID); !strings.Contains(markdown, "\nCan we ship?\n") {
		t.Fatalf("the caught-up room reads %q, want the shorter question", markdown)
	}
	state := pair.taskA.lockState(pair.artifactID)
	armed := pair.taskA.isSettleTimerArmed(state.settle)
	pair.taskA.unlockState(pair.artifactID, state)
	if armed {
		t.Fatal("catch-up armed a settlement, so the owed-work sweep is not the only repair")
	}
}

func resumeParkedDeletion(t *testing.T, service *Service, artifactID string, settles *clocktest.Fake) {
	t.Helper()
	if err := service.resumeOwedSettlements(testwait.Context(t), 0); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the parked deletion's debt to settle", func() bool {
		settles.Advance(service.settle)
		owed, err := settlementPending(testwait.Context(t), service.store.Pool, artifactID)
		if err != nil {
			t.Fatal(err)
		}
		return !owed
	})
}
