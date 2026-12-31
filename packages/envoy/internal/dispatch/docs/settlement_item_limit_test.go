//go:build testhooks

package docs

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	limitedText   = "Kept paragraph.\n"
	typedThree    = "Typed one.\n\nTyped two.\n\nTyped three.\n"
	testItemLimit = 1024
)

func TestASettlementKeepsADocumentWithinItsItemLimit(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name         string
		stored       string
		typed        string
		room         int
		lateEdits    int
		settlesAfter int
		roomAfter    int
		withoutIDs   int
	}{
		{name: "the block ids do not fit", stored: limitedText, typed: typedThree, room: 1, roomAfter: 1, withoutIDs: 3},
		{name: "an edit takes the room the block ids were counted into", stored: limitedText, typed: typedThree, room: 3, lateEdits: 1, roomAfter: 2, withoutIDs: 3},
		{name: "an edit lands after each count of one settlement", stored: limitedText + limitedAsk, typed: "Typed one.\n", room: 64, lateEdits: itemCountAttempts, settlesAfter: 2, roomAfter: 62 - itemCountAttempts},
		{name: "the block id fits and the repair does not", stored: limitedText + limitedAsk, typed: "Typed one.\n", room: 1, roomAfter: 0},
		{name: "an edit not yet stored takes the room the repair needs", stored: limitedText + limitedAsk, typed: "Typed one.\n", room: 2, lateEdits: 1, roomAfter: 0},
		{name: "the block id and the repair fit", stored: limitedText + limitedAsk, typed: "Typed one.\n", room: 64, settlesAfter: 1, roomAfter: 62},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			full := newLimitedDocument(t, testItemLimit, test.stored, test.typed, test.room)
			edits := 0
			full.service.afterSettleItemsCounted = func() {
				if edits < test.lateEdits {
					edits++
					full.service.srv.GetDoc(full.id).Transact(func(transaction *crdt.Transaction) { FillItemsForTest(transaction, "late"+strconv.Itoa(edits), 1) })
				}
			}

			for settlement := 1; settlement <= max(2, test.settlesAfter); settlement++ {
				settleNow(full.service, full.id)
				full.requireOwed(test.settlesAfter == 0 || settlement < test.settlesAfter, "after settlement "+strconv.Itoa(settlement))
				state := full.service.room(full.id)
				state.mu.Lock()
				failures, armed := state.settleFailures, full.service.isSettleTimerArmed(state.settle)
				state.mu.Unlock()
				if failures != 0 {
					t.Errorf("settlement %d counted %d failures, which arm a retry, want none", settlement, failures)
				}
				if settlement == 1 && test.lateEdits > 0 && !armed {
					t.Error("the edits that outran settlement 1 armed no later one")
				}
			}
			assertStoredOrder(t, full.service, full.id)
			full.requireLoads(test.roomAfter, test.withoutIDs)
		})
	}
}

func TestASettlementWithoutItsRepairsAnnouncesItsHead(t *testing.T) {
	t.Parallel()
	full := newLimitedDocument(t, testItemLimit, limitedText+limitedAsk, "Typed one.\n", 1)
	other := newTestServiceOn(t, storetest.SecondProcess(t, full.database))
	other.settle = time.Hour
	holdRoomsResident(t, other)
	setRoomFaults(t, other, roombus.FaultSettings{RereadOff: true})
	runCatchUps(t, other)
	if err := other.warmLiveDocument(t.Context(), full.id); err != nil {
		t.Fatal(err)
	}
	before := storedHead(t, full.database, full.id)

	settleNow(full.service, full.id)

	full.requireOwed(true, "after its repair was refused")
	if head := storedHead(t, full.database, full.id); head == before {
		t.Fatal("the settlement stored no block id, so it has no head to announce")
	}
	waitFor(t, 30*time.Second, "the other process's room to hold the block id", func() bool { return !roomBehind(t, other, full.id) })
}

func TestSettlingAnIssueTriesItsFullDocumentOnce(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		stored     string
		typed      string
		withoutIDs int
	}{
		{name: "its block ids do not fit", stored: limitedText, typed: typedThree, withoutIDs: 3},
		{name: "its repair does not fit", stored: limitedText + limitedAsk, typed: "Typed one.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			full := newLimitedDocument(t, testItemLimit, test.stored, test.typed, 1)
			settleNow(full.service, full.id)

			tries := 0
			full.service.afterSettleWarm = func(string) { tries++ }
			logged := strings.Count(full.logs.String(), full.id)
			if err := full.service.SettleIssueDocuments(t.Context(), "DOC-1"); err != nil {
				t.Errorf("settle the issue's documents: %v, want the full document left owed", err)
			}
			full.service.afterSettleWarm = nil
			if said := strings.Count(full.logs.String(), full.id) - logged; tries != 1 || said != 1 {
				t.Errorf("settling the issue's documents tried the full document %d times and warned %d times, want 1 and 1", tries, said)
			}
			full.requireOwed(true, "after its issue's documents settled")
			if report := full.service.backfillBlockIDs(t.Context(), full.id); report.Stamped != 0 || errors.Is(report.Err, ErrDocumentTooLarge) != (test.withoutIDs > 0) {
				t.Errorf("the backfill reports %d ids and %v, want none, and the document too large while %d blocks have no id", report.Stamped, report.Err, test.withoutIDs)
			}
		})
	}
}

func TestSettlingAnIssueReportsADocumentPastTheItemLimit(t *testing.T) {
	t.Parallel()
	full := newLimitedDocument(t, testItemLimit, limitedText, typedThree, 1)
	past := encoding.NewEncoder()
	past.WriteVarUint(1)
	past.WriteVarUint(maxUpdateItems + 1)
	compactAged(t, NewPgVersioned(full.database), full.database, full.id)
	if _, err := full.database.Pool.Exec(t.Context(), `update doc_updates set update = $2 where artifact_id = $1`, full.id, past.Bytes()); err != nil {
		t.Fatal(err)
	}

	err := full.service.SettleIssueDocuments(t.Context(), "DOC-1")

	if !errors.Is(err, ErrDocumentTooLarge) {
		t.Errorf("settle the documents of an issue whose document no reader loads: %v, want its load's refusal", err)
	}
	if logs := full.logs.String(); !strings.Contains(logs, "settle a document of an issue") {
		t.Errorf("the logs name no document that did not settle: %s", logs)
	}
}

func TestTheResumptionLetsAFullDocumentRest(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		stored string
		typed  string
	}{
		{name: "its block ids do not fit", stored: limitedText, typed: typedThree},
		{name: "its repair does not fit", stored: limitedText + limitedAsk, typed: "Typed one.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			full := newLimitedDocument(t, testItemLimit, test.stored, test.typed, 1)
			full.requireResumed(true, "before its first settlement")

			settleNow(full.service, full.id)
			full.requireOwed(true, "after the refused settlement")
			full.waitedSinceRefusal(fullDocumentResumeWait - time.Minute)
			full.requireResumed(false, "a minute before its wait ends")
			full.waitedSinceRefusal(time.Minute)
			full.requireResumed(true, "once its wait ended")
		})
	}
}

func TestARefusedStepLeavesAFullDocumentsNextTry(t *testing.T) {
	t.Parallel()
	full := newLimitedDocument(t, testItemLimit, limitedText, typedThree, 1)
	for _, test := range []struct {
		name      string
		refusal   error
		postponed bool
	}{
		{name: "refused at its commit", refusal: errors.New("a step refused the transaction")},
		{name: "let through at its commit", postponed: true},
	} {
		ctx := store.WithFenceStep(t.Context(), func(context.Context, pgx.Tx) error { return test.refusal })
		if err := full.service.SettleIssueDocuments(ctx, "DOC-1"); err != nil {
			t.Fatalf("%s: settle the issue's documents: %v, want the full document left owed", test.name, err)
		}
		var postponed bool
		if err := full.database.Pool.QueryRow(t.Context(), `
			select tried_at is not null from doc_settlements_pending where artifact_id = $1
		`, full.id).Scan(&postponed); err != nil {
			t.Fatal(err)
		}
		if postponed != test.postponed {
			t.Errorf("%s: the full document's next try is postponed: %t, want %t", test.name, postponed, test.postponed)
		}
	}
}

func TestAFullDocumentSettlesOnceCompactionMadeRoom(t *testing.T) {
	t.Parallel()
	const deleted = 100
	full := newLimitedDocument(t, testItemLimit, limitedText, typedThree, 4*deleted)
	full.updateStored(appendUnidentifiedBlocks(t, strings.Repeat("Deleted.\n\n", deleted)))
	full.updateStored(func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:len(tree.Children)-deleted]
		return tree
	})
	full.fillStored(1)
	settleNow(full.service, full.id)
	full.requireLoads(1, 3)
	settleNow(full.service, full.id)
	full.requireOwed(true, "loaded again before compaction")

	if result := compactAged(t, NewPgVersioned(full.database), full.database, full.id); result.outcome != compactCompacted {
		t.Fatalf("the compaction ended as %d, want %d", result.outcome, compactCompacted)
	}
	settleNow(full.service, full.id)
	full.requireOwed(true, "after compaction, in the room that was open before it")
	if err := full.service.Evict(t.Context(), full.id); err != nil {
		t.Fatal(err)
	}
	settleNow(full.service, full.id)
	full.requireOwed(false, "loaded again after compaction")
}

type limitedDocument struct {
	t        *testing.T
	service  *Service
	database *store.Store
	logs     *storetest.LockedLog
	id       string
	typed    string
	limit    int
}

func newLimitedDocument(t *testing.T, limit int, stored, typed string, room int) limitedDocument {
	t.Helper()
	database := storetest.Open(t)
	document := createDocument(t, database, stored)
	logs, logger := testLogger(slog.LevelWarn)
	service := newTestServiceOnTo(t, database, logger)
	service.settle, service.roomItemLimit = time.Hour, limit
	seedServiceText(t, service, document, stored)
	if err := service.Evict(t.Context(), document); err != nil {
		t.Fatal(err)
	}
	full := limitedDocument{t: t, service: service, database: database, logs: logs, id: document, typed: typed, limit: limit}
	full.updateStored(func(tree *pmdoc.Node) *pmdoc.Node {
		emptyMalformedOption(tree)
		return appendUnidentifiedBlocks(t, typed)(tree)
	})
	full.fillStored(room)
	return full
}

func (full limitedDocument) updateStored(update func(*pmdoc.Node) *pmdoc.Node) {
	full.t.Helper()
	full.changeStored(func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree, err := pmdoc.ReadInTransaction(transaction, fragment)
		if err != nil {
			return err
		}
		return pmdoc.Update(transaction, fragment, update(tree))
	})
}

func (full limitedDocument) fillStored(room int) {
	full.t.Helper()
	items := loadDocument(full.t, NewPgVersioned(full.database), full.id).Doc.StructCount()
	full.changeStored(func(transaction *crdt.Transaction, _ *crdt.YXmlFragment) error {
		FillItemsForTest(transaction, "filler"+strconv.Itoa(items)+"-", full.limit-room-items)
		return nil
	})
	if _, err := full.database.Pool.Exec(full.t.Context(), `
		update doc_updates set content_changed = false
		where artifact_id = $1 and version = (select max(version) from doc_updates where artifact_id = $1)
	`, full.id); err != nil {
		full.t.Fatalf("store the filler as no change of the text: %v", err)
	}
}

func (full limitedDocument) changeStored(change func(*crdt.Transaction, *crdt.YXmlFragment) error) {
	full.t.Helper()
	if err := AppendStoredChangeForTest(full.t.Context(), full.database, full.id, change); err != nil {
		full.t.Fatal(err)
	}
}

func (full limitedDocument) requireOwed(want bool, when string) {
	full.t.Helper()
	if owed, err := settlementPending(full.t.Context(), full.database.Pool, full.id); err != nil || owed != want {
		full.t.Errorf("%s the document owes a settlement: %t (%v), want %t", when, owed, err, want)
	}
}

func (full limitedDocument) requireResumed(want bool, when string) {
	full.t.Helper()
	lastTried := func() (at time.Time) {
		full.t.Helper()
		if err := full.database.Pool.QueryRow(full.t.Context(), `
			select coalesce(tried_at, marked_at) from doc_settlements_pending where artifact_id = $1
		`, full.id).Scan(&at); err != nil {
			full.t.Fatal(err)
		}
		return at
	}
	before := lastTried()
	if err := full.service.resumeOwedSettlements(full.t.Context(), 0); err != nil {
		full.t.Fatal(err)
	}
	if taken := !lastTried().Equal(before); taken != want {
		full.t.Errorf("%s the resumption takes the document: %t, want %t", when, taken, want)
	}
}

func (full limitedDocument) waitedSinceRefusal(wait time.Duration) {
	full.t.Helper()
	if _, err := full.database.Pool.Exec(full.t.Context(), `
		update doc_settlements_pending set tried_at = tried_at - make_interval(secs => $2) where artifact_id = $1
	`, full.id, wait.Seconds()); err != nil {
		full.t.Fatal(err)
	}
}

func (full limitedDocument) requireLoads(room, withoutIDs int) {
	full.t.Helper()
	if err := full.service.Evict(full.t.Context(), full.id); err != nil {
		full.t.Fatal(err)
	}
	loaded := loadDocument(full.t, NewPgVersioned(full.database), full.id)
	if left := full.limit - loaded.Doc.StructCount(); left != room {
		full.t.Errorf("the document loads with room for %d items, want %d", left, room)
	}
	if text := docMarkdown(loaded.Doc); !strings.HasSuffix(text, full.typed) {
		full.t.Errorf("the document reads %q, want the typed %q at its end", text, full.typed)
	}
	if tree, err := treeOf(loaded.Doc); err != nil || pmdoc.BlockIDRepairCount(tree) != withoutIDs {
		full.t.Errorf("the document holds %d blocks without an id (%v), want %d", pmdoc.BlockIDRepairCount(tree), err, withoutIDs)
	}
}
