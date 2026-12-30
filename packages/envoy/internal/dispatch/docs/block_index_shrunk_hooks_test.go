//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const shrunkBlocks = 12

// newLargeDocument is an indexed document of more blocks than a write indexes itself.
func newLargeDocument(t *testing.T, slug, markdown string) *batchedDocument {
	t.Helper()
	database, service := batchService(t)
	service.blockIndexBound = 5
	d := newBatchedDocument(t, database, service, slug, markdown)
	if indexed, err := d.run(context.Background(), time.Minute); err != nil || !indexed {
		t.Fatalf("the first pass answered indexed=%t (%v)", indexed, err)
	}
	return d
}

func citingShrunkBlocks() string {
	return paragraphs(shrunkBlocks, func(index int) string {
		return fmt.Sprintf("Paragraph %d cites dispatch://CORE-%d.", index, 2+index%6)
	})
}

// requireLeft fails where a write that was to leave the index to the pass deleted blocks of the version that stood.
func (d *batchedDocument) requireLeft(t *testing.T, what string, stood heldVersion) {
	t.Helper()
	if version := blockIndexAt(t, d.database, d.id); version != nil {
		t.Fatalf("%s indexed version %d itself, want its index owed to the pass", what, *version)
	}
	var old int
	if err := d.database.Pool.QueryRow(context.Background(), `
		select count(*) from document_blocks where artifact_id = $1 and block_id = any($2)
	`, d.id, slices.Collect(maps.Keys(stood.blocks))).Scan(&old); err != nil {
		t.Fatalf("%s: count the blocks of version %d: %v", what, stood.number, err)
	}
	if old != len(stood.blocks) {
		t.Fatalf("%s left %d of the %d blocks of version %d, want them all left to the pass", what, old, len(stood.blocks), stood.number)
	}
}

func (d *batchedDocument) editByAgent(t *testing.T, op model.EditOp) {
	t.Helper()
	if _, err := editAsAgent(d.writer, d.id, op, storedByAgent); err != nil {
		t.Fatal(err)
	}
	if !d.look(t) {
		t.Fatal("the agent's edit stored no version")
	}
}

// requirePassInBatches runs the pass that the writes left, and compares its index with that of one pass.
func (d *batchedDocument) requirePassInBatches(t *testing.T) {
	t.Helper()
	keepRows(t, d.database, d.id, "before", indexRows)
	d.batches, d.passing.blockBatchSize = 0, 2
	if indexed, err := d.run(context.Background(), time.Minute); err != nil || !indexed {
		t.Fatalf("the pass answered indexed=%t (%v)", indexed, err)
	}
	if d.batches < 2 {
		t.Fatalf("the pass took %d commits, want several: this test proves little", d.batches)
	}
	if rows, blocks := countRows(t, d.database, "document_blocks", d.id), len(d.newest().blocks); rows != blocks {
		t.Fatalf("the pass left %d blocks, want the %d of the newest version", rows, blocks)
	}
	d.requireIndexOfOnePass(t, "after the pass", false)
}

// The new version is one that a write indexes itself, but the write would delete the blocks of the old one under the
// owner's lock.
func TestADocumentThatShrinksLosesItsOldBlocksInThePass(t *testing.T) {
	t.Parallel()
	d := newLargeDocument(t, "shrunk", citingShrunkBlocks())
	stood := d.newest()
	d.edit(t, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:2]
		return tree
	})
	d.requireLeft(t, "the settlement", stood)
	d.editByAgent(t, model.EditOp{Op: "replace", Find: "Paragraph 0", With: "The first"})
	d.requireLeft(t, "an edit whose document still owes its index", stood)
	d.requirePassInBatches(t)
}

func TestAnEditThatChangesMoreThanAWriteIndexesLeavesTheIndexToThePass(t *testing.T) {
	t.Parallel()
	const list = "- An item.\n"
	for _, test := range []struct {
		name string
		few  func(blocks []*pmdoc.Node) model.EditOp
		many func(blocks []*pmdoc.Node) model.EditOp
	}{
		{
			"removes blocks",
			func(blocks []*pmdoc.Node) model.EditOp { return model.EditOp{Op: "delete", Block: blocks[1].ID()} },
			func(blocks []*pmdoc.Node) model.EditOp { return model.EditOp{Op: "delete", Block: blocks[2].ID()} },
		},
		{
			"adds blocks",
			func([]*pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "insert", After: "end", Markdown: "One more."}
			},
			func([]*pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "insert", After: "end", Markdown: strings.Repeat("One more.\n\n", shrunkBlocks)}
			},
		},
		{
			"adds links",
			func([]*pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "replace", Find: "This stays", With: "dispatch://CORE-2 stays"}
			},
			func([]*pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "insert", After: "end", Markdown: "dispatch://CORE-3 and dispatch://CORE-4."}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			d := newLargeDocument(t, "changed", "This stays.\n\nThis goes alone.\n\n"+strings.Repeat(list, shrunkBlocks))
			blocks := d.newest().tree.Children
			d.editByAgent(t, test.few(blocks))
			d.requireIndexed(t, "after the edit that changes little")
			stood := d.newest()
			d.editByAgent(t, test.many(blocks))
			d.requireLeft(t, "the edit that changes much", stood)
			d.requirePassInBatches(t)
		})
	}
}

func TestAnEditThatMovesMoreBlocksThanAnEditMovesItselfLeavesTheIndexToThePass(t *testing.T) {
	t.Parallel()
	const most = shrunkBlocks / 2
	d := newLargeDocument(t, "moved", citingShrunkBlocks())
	d.writer.blockIndexBound, d.writer.mostMovedBlocks = shrunkBlocks, most
	insertAbove := func(moved int) {
		t.Helper()
		blocks := d.newest().tree.Children
		d.editByAgent(t, model.EditOp{Op: "insert", Before: "block:" + blocks[len(blocks)-moved].ID(), Markdown: "One more.\n\nAnd one.\n\nAnd another."})
	}
	insertAbove(most)
	d.requireIndexed(t, "the edit that moves as many blocks as an edit moves itself")
	stood := d.newest()
	insertAbove(most + 1)
	d.requireLeft(t, "the edit that moves one block more", stood)
	d.requirePassInBatches(t)
}

func TestTheSettlementOfADocumentThatShrinksLinksTheBlocksThatCiteTheQuestionItOpens(t *testing.T) {
	t.Parallel()
	d := newLargeDocument(t, "shrunk-question", citingShrunkBlocks())
	stood := d.newest()
	written := parsedNodes(t, ":::ask{#ship urgency=\"med\" multiple=\"false\"}\nDo we ship?\n:::\n\nThis waits for #ship.\n")
	d.edit(t, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = written
		return tree
	})
	d.requireLeft(t, "the settlement", stood)
	var links int
	if err := d.database.Pool.QueryRow(context.Background(), `
		select count(*) from block_refs r join asks a on a.id::text = r.to_id
		where r.artifact_id = $1 and r.block_id = $2 and r.kind = 'mentions' and r.to_kind = 'ask'
	`, d.id, written[len(written)-1].ID()).Scan(&links); err != nil {
		t.Fatalf("read the links of the block that cites the question: %v", err)
	}
	if links != 1 {
		t.Fatalf("the settlement left the block that cites the question with %d links to it, want 1 before the pass", links)
	}
}
