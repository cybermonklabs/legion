//go:build !race

package docs

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // its documents hold about a million CRDT items.
func TestASettlementLeavesADocumentAtTheItemLimitLoadable(t *testing.T) {
	const (
		kept = "Kept paragraph.\n"
		ask  = "\n:::ask{#malformed urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Ship: Release it\n- Hold: Wait\n:::\n"
	)
	filler := sync.OnceValue(func() []byte {
		writer := crdt.New(crdt.WithClientID(9))
		writer.Transact(func(transaction *crdt.Transaction) {
			FillItemsForTest(transaction, "shared", maxUpdateItems-itemsPerCase)
		})
		return crdt.EncodeStateAsUpdateV1(writer, nil)
	})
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
		{name: "the block ids do not fit", stored: kept, typed: "Typed one.\n\nTyped two.\n\nTyped three.\n", room: 1, roomAfter: 1, withoutIDs: 3},
		{name: "an edit takes the room the block ids were counted into", stored: kept, typed: "Typed one.\n\nTyped two.\n\nTyped three.\n", room: 3, lateEdits: 1, roomAfter: 2, withoutIDs: 3},
		{name: "an edit lands after each count of one settlement", stored: kept + ask, typed: "Typed one.\n", room: 64, lateEdits: itemCountAttempts, settlesAfter: 2, roomAfter: 62 - itemCountAttempts},
		{name: "the block id fits and the repair does not", stored: kept + ask, typed: "Typed one.\n", room: 1, roomAfter: 0},
		{name: "the block id and the repair fit", stored: kept + ask, typed: "Typed one.\n", room: 64, settlesAfter: 1, roomAfter: 62},
		{name: "far below the limit", stored: kept + ask, typed: "Typed one.\n", settlesAfter: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			versioned := NewPgVersioned(database)
			document := createDocument(t, database, test.stored)
			logs, logger := testLogger(slog.LevelWarn)
			service := newTestServiceOnTo(t, database, logger)
			service.settle = time.Hour
			seedServiceText(t, service, document, test.stored)
			if err := service.Evict(ctx, document); err != nil {
				t.Fatal(err)
			}
			typeUnsettledBlocks(t, database, document, test.typed)
			if test.room > 0 {
				top := itemsPerCase - test.room - loadDocument(t, versioned, document).Doc.StructCount()
				if err := AppendStoredChangeForTest(ctx, database, document, func(transaction *crdt.Transaction, _ *crdt.YXmlFragment) error {
					FillItemsForTest(transaction, "own", top)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := versioned.AppendUpdate(ctx, document, filler()); err != nil {
					t.Fatal(err)
				}
			}
			edits := 0
			service.afterSettleItemsCounted = func() {
				if edits < test.lateEdits {
					edits++
					service.srv.GetDoc(document).Transact(func(transaction *crdt.Transaction) { FillItemsForTest(transaction, "late"+strconv.Itoa(edits), 1) })
				}
			}

			owes := func(want bool, when string) {
				t.Helper()
				if owed, err := settlementPending(ctx, database.Pool, document); err != nil || owed != want {
					t.Errorf("%s the document owes a settlement: %t (%v), want %t", when, owed, err, want)
				}
			}
			for settlement := 1; settlement <= max(2, test.settlesAfter); settlement++ {
				settleNow(service, document)
				owes(test.settlesAfter == 0 || settlement < test.settlesAfter, "after settlement "+strconv.Itoa(settlement))
				state := service.room(document)
				state.mu.Lock()
				failures, armed := state.settleFailures, service.isSettleTimerArmed(state.settle)
				state.mu.Unlock()
				if failures != 0 {
					t.Errorf("settlement %d counted %d failures, which arm a retry, want none", settlement, failures)
				}
				if settlement == 1 && test.lateEdits > 0 && !armed {
					t.Error("the edits that outran settlement 1 armed no later one")
				}
			}
			if err := service.Evict(ctx, document); err != nil {
				t.Fatal(err)
			}
			loaded := loadDocument(t, versioned, document)
			if left := maxUpdateItems - loaded.Doc.StructCount(); test.room > 0 && left != test.roomAfter {
				t.Errorf("the document loads with room for %d items, want %d", left, test.roomAfter)
			}
			if text := docMarkdown(loaded.Doc); !strings.HasSuffix(text, test.typed) {
				t.Errorf("the document reads %q, want the typed %q at its end", text, test.typed)
			}
			if tree, err := treeOf(loaded.Doc); err != nil || pmdoc.BlockIDRepairCount(tree) != test.withoutIDs {
				t.Errorf("the document holds %d blocks without an id (%v), want %d", pmdoc.BlockIDRepairCount(tree), err, test.withoutIDs)
			}
			if test.settlesAfter > 0 || test.lateEdits > 0 {
				return
			}

			settled := 0
			service.afterSettleWarm = func(string) { settled++ }
			logged := strings.Count(logs.String(), document)
			if err := service.SettleIssueDocuments(ctx, "DOC-1"); err != nil {
				t.Errorf("settle the issue's documents: %v, want the full document left owed", err)
			}
			service.afterSettleWarm = nil
			if said := strings.Count(logs.String(), document) - logged; settled != 1 || said != 1 {
				t.Errorf("settling the issue's documents tried the full document %d times and warned %d times, want 1 and 1", settled, said)
			}
			if report := service.backfillBlockIDs(ctx, document); report.Stamped != 0 || errors.Is(report.Err, ErrDocumentTooLarge) != (test.withoutIDs > 0) {
				t.Errorf("the backfill reports %d ids and %v, want none, and the document too large while %d blocks have no id", report.Stamped, report.Err, test.withoutIDs)
			}
			if err := service.Evict(ctx, document); err != nil {
				t.Fatal(err)
			}

			edit, err := joinedApplyOps(service, document, []model.EditOp{{Op: "replace", Find: "Kept paragraph.", With: "Shorter."}}, model.Actor{Kind: "user", ID: "alice"}, nil)
			if err != nil || !edit.Changed {
				t.Fatalf("shorten the document: changed %t, error %v", edit.Changed, err)
			}
			settleNow(service, document)
			owes(false, "after the document was shortened")
			if text := latestVersionMarkdown(t, service, document); !strings.HasPrefix(text, "Shorter.\n") || !strings.HasSuffix(text, test.typed) {
				t.Errorf("the settled version reads %q, want the edit and the typed %q", text, test.typed)
			}
		})
	}
}

const itemsPerCase = 1024

func typeUnsettledBlocks(t *testing.T, database *store.Store, document, markdown string) {
	t.Helper()
	typed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range typed.Children {
		block.Attrs.BlockID = pmdoc.Attr[string]{}
	}
	if err := AppendStoredChangeForTest(t.Context(), database, document, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree, err := pmdoc.ReadInTransaction(transaction, fragment)
		if err != nil {
			return err
		}
		for _, block := range tree.Children {
			if block.ID() == "malformed" {
				block.Children[1].Children[0].Children[0].Children = nil
			}
		}
		tree.Children = append(tree.Children, typed.Children...)
		return pmdoc.Update(transaction, fragment, tree)
	}); err != nil {
		t.Fatal(err)
	}
}
