//go:build testhooks

package docs

import (
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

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
			full.requireLoads(test.roomAfter, test.withoutIDs)
		})
	}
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

func TestTheRefusedSettlementOfAFullDocumentLeavesNoAnchorOnAnotherBlock(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		room int
	}{
		{name: "the later half's own id fits and the ask's repair does not", room: 1},
		{name: "the later half's own id does not fit", room: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			full := newLimitedDocument(t, testItemLimit, "Alpha beta.\n"+limitedAsk, "Outro.\n", 512)
			settleNow(full.service, full.id)
			full.requireOwed(false, "with room for its repairs")
			held := anchorCommentOn(t, full.service, full.id, "beta")
			if err := full.service.Evict(t.Context(), full.id); err != nil {
				t.Fatal(err)
			}
			full.updateStored(func(tree *pmdoc.Node) *pmdoc.Node {
				emptyMalformedOption(tree)
				return splitKeepingTheBlockID(t, "beta")(tree)
			})
			full.fillStored(test.room)

			settleNow(full.service, full.id)

			full.requireOwed(true, "after the refused settlement")
			stored := persistedProofTree(t, full.database, full.id)
			first, later := stored.Children[0].ID(), stored.Children[1].ID()
			if first != held || (later == held) != (test.room == 0) || later == "" {
				t.Fatalf("the halves of the split hold %q and %q, want the first to keep %q and the later one an id of its own only where it fits", first, later, held)
			}
			if block, cleared := anchorBlockAndClear(t, full.service, "comments", anchoredStageComment); block != later || cleared != "" {
				t.Errorf("the comment names the block %q and records the cleared id %q, want %q, the half its mark lies in, and none", block, cleared, later)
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
