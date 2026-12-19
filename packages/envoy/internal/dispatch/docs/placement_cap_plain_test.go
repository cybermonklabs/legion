//go:build !race

// The decode cap is 1 << 20 items, which a document cannot shrink below under the race detector.
// This regression runs in envoy-go's race-impossible unit beside the other full-size ones.

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The record step refuses a write whose live state ygo could not decode in one update
// (refuseUndecodable), a step no trial reaches. Each passing trial's write is weighed over a copy
// of the request's fork, so on a document a few items below the cap a refusal names no anchor whose
// retry the cap refuses, and gives that refusal as the anchor's cause. On the same document far
// below the cap the anchor is named, and its retry is taken. A trial is weighed as the write writes
// its batch (editBatch.write), so a batch that moves a list item before the refused insert is
// weighed with the item cut and pasted, not as a final-tree diff of the same trees.
func TestPlacementAdviceNamesNoAnchorWhoseRetryPassesTheDecodeCap(t *testing.T) {
	// Not parallel: the near-cap document holds about a million CRDT items.
	// The two list items share a prefix of marked runs, which a final-tree diff of the move leaves
	// in place and the paste writes again.
	shared := strings.Repeat("Shared *run* text ", 40)
	for _, row := range []struct {
		name    string
		nearCap bool
		// moved is whether the batch moves the first list item after the second before the
		// refused insert.
		moved bool
	}{
		{name: "near_cap_false"},
		{name: "near_cap_true", nearCap: true},
		{name: "near_cap_false_a_list_item_moved_first", moved: true},
		{name: "near_cap_true_a_list_item_moved_first", nearCap: true, moved: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			document := createDocument(t, database, "")
			seeder := New(testServiceDeps(database))
			seeder.SetFormGate(formKept)
			seed := ":::requirement{#r1}\nRule.\n:::"
			// The retry writes a heading and as many paragraphs as this margin, several items
			// each, so it adds more items than the margin leaves below the cap.
			const paragraphs = 32
			margin := paragraphs
			insert := model.EditOp{Op: "insert", After: "Rule.", Markdown: "## H\n\n" + strings.Repeat("More.\n\n", paragraphs)}
			if row.moved {
				seed = "- " + shared + "first.\n- " + shared + "second.\n\n" + seed
				// The margin lies between what the retry's batch adds written as a final-tree
				// diff and as its write writes it, the moved item's every run again; the near-cap
				// row measures both.
				margin = 220
			}
			seedServiceText(t, seeder, document, seed)
			if err := seeder.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			if row.nearCap {
				versioned := NewPgVersioned(database)
				seeded := loadDocument(t, versioned, document).Doc
				if row.moved {
					// The filler stands apart from the document's fragment, so what the retry adds
					// to the seeded document is what it adds near the cap. The refusal names the
					// requirement's outside anchor.
					retried := insert
					retried.After = "block:r1"
					tree, err := treeOf(seeded)
					if err != nil {
						t.Fatalf("read the seeded document: %v", err)
					}
					diff, paste := retryWriteCosts(t, seeded, tree, movedFirst(tree, retried))
					if diff >= margin || paste <= margin {
						t.Fatalf("the retry adds %d items written as a final-tree diff and %d as its write writes it, "+
							"so a margin of %d does not lie between them and the row no longer tells the two apart", diff, paste, margin)
					}
					t.Logf("the retry adds %d items written as a final-tree diff and %d as its write writes it; the margin is %d", diff, paste, margin)
				}
				fill := maxUpdateItems - margin - seeded.StructCount()
				// Each entry of a map no reader reads is one item, so the stored state reaches the
				// margin below the cap without the walks a tree of that size costs.
				if err := AppendStoredChangeForTest(ctx, database, document, func(transaction *crdt.Transaction, _ *crdt.YXmlFragment) error {
					filler := transaction.GetMap("decode-cap-filler")
					for entry := range fill {
						filler.Set(transaction, strconv.Itoa(entry), true)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				loaded := loadDocument(t, versioned, document)
				if count := loaded.Doc.StructCount(); count != maxUpdateItems-margin {
					t.Fatalf("the stored document holds %d items, want %d", count, maxUpdateItems-margin)
				}
				if err := refuseUndecodable(loaded.Doc); err != nil {
					t.Fatalf("the fixture is past the cap before any write: %v", err)
				}
			}
			service := newTestServiceOnTo(t, database, nil)
			// A settlement would write the document while the test reads it.
			service.settle = time.Hour
			prior := liveTree(t, service, document)
			actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
			ops := []model.EditOp{insert}
			if row.moved {
				ops = movedFirst(prior, insert)
			}
			refused := len(ops) - 1
			_, err := joinedApplyOps(service, document, ops, actor, nil)
			var placement *ErrInsertDoesNotFit
			if !errors.As(err, &placement) || !strings.Contains(err.Error(), fmt.Sprintf("operation %d:", refused)) {
				t.Fatalf("the refused insert = %T %v, want INSERT_DOES_NOT_FIT at operation %d", err, err, refused)
			}
			if !liveTree(t, service, document).Equal(prior) {
				t.Fatal("a refused edit changed the document")
			}
			offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1)
			for _, anchor := range offered {
				retry := slices.Clone(ops)
				retry[refused].After = ""
				if anchor[1] == "before" {
					retry[refused].Before = "block:" + anchor[2]
				} else {
					retry[refused].After = "block:" + anchor[2]
				}
				if _, err := joinedApplyOps(service, document, retry, actor, nil); err != nil {
					t.Fatalf("the identical batch at the named anchor %s was refused: %v", anchor[0], err)
				}
			}
			if row.nearCap && (len(offered) != 0 || !IsTooLarge(placement.OutsideRefused)) {
				t.Fatalf("the refusal offers %v with the cause %v, want no anchor and the decode cap's refusal: %v", offered, placement.OutsideRefused, err)
			}
			if !row.nearCap && len(offered) != 1 {
				t.Fatalf("the refusal offers %v, want the requirement's holder anchor: %v", offered, err)
			}
		})
	}
}

// movedFirst is the moved rows' batch on tree: its first list item moved after the second, then
// insert.
func movedFirst(tree *pmdoc.Node, insert model.EditOp) []model.EditOp {
	list := tree.Children[0]
	return []model.EditOp{{Op: "move", Block: list.Children[0].ID(), After: "block:" + list.Children[1].ID()}, insert}
}

// retryWriteCosts builds ops on tree, doc's, as a placement trial builds its batch
// (tryPlacementRetries), and answers the items the batch adds to a copy of doc written as a
// final-tree diff of its trees (pmdoc.UpdateDocument) and as the write writes it
// (editBatch.write).
func retryWriteCosts(t *testing.T, doc *crdt.Doc, tree *pmdoc.Node, ops []model.EditOp) (diff, paste int) {
	t.Helper()
	batch, err := runBatch(newBatchTree(tree), ops, nil, "", blockReadBacks{}, nil)
	if err != nil {
		t.Fatalf("run the retry's batch: %v", err)
	}
	if batch, err = settleBatchTree(batch); err != nil {
		t.Fatalf("settle the retry's batch: %v", err)
	}
	valid, err := pmdoc.ValidateDocument(batch.tree, "EncodeTokenJSON")
	if err != nil {
		t.Fatalf("validate the retry's tree: %v", err)
	}
	added := func(write func(*crdt.Transaction, *crdt.YXmlFragment) error) int {
		copied := newDocumentCopy()
		if err := crdt.ApplyUpdateV1(copied, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
			t.Fatalf("copy the document: %v", err)
		}
		before := copied.StructCount()
		// GetXmlFragment takes the document lock, which the transaction holds.
		fragment := copied.GetXmlFragment(fragmentName)
		if err := copied.TransactE(func(transaction *crdt.Transaction) error { return write(transaction, fragment) }); err != nil {
			t.Fatalf("write the retry's batch: %v", err)
		}
		return copied.StructCount() - before
	}
	diff = added(func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		return pmdoc.UpdateDocument(transaction, fragment, valid, batch.beforeTree)
	})
	paste = added(func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		return batch.write(transaction, fragment, valid)
	})
	return diff, paste
}
