package docs

import (
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	limitedText   = "Kept paragraph.\n"
	limitedAsk    = "\n:::ask{#malformed urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Ship: Release it\n- Hold: Wait\n:::\n"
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
	change := func(change func(*crdt.Transaction, *crdt.YXmlFragment) error) {
		t.Helper()
		if err := AppendStoredChangeForTest(t.Context(), database, document, change); err != nil {
			t.Fatal(err)
		}
	}
	change(func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree, err := pmdoc.ReadInTransaction(transaction, fragment)
		if err != nil {
			return err
		}
		emptyMalformedOption(tree)
		return pmdoc.Update(transaction, fragment, appendUnidentifiedBlocks(t, typed)(tree))
	})
	filler := limit - room - loadDocument(t, NewPgVersioned(database), document).Doc.StructCount()
	change(func(transaction *crdt.Transaction, _ *crdt.YXmlFragment) error {
		FillItemsForTest(transaction, "filler", filler)
		return nil
	})
	return limitedDocument{t: t, service: service, database: database, logs: logs, id: document, typed: typed, limit: limit}
}

func emptyMalformedOption(tree *pmdoc.Node) {
	for _, block := range tree.Children {
		if block.ID() == "malformed" {
			block.Children[1].Children[0].Children[0].Children = nil
		}
	}
}

func (full limitedDocument) requireOwed(want bool, when string) {
	full.t.Helper()
	if owed, err := settlementPending(full.t.Context(), full.database.Pool, full.id); err != nil || owed != want {
		full.t.Errorf("%s the document owes a settlement: %t (%v), want %t", when, owed, err, want)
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
