package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	editHoldLimit = time.Second
	// The index is one part of what an edit does under the lock.
	editIndexLimit = 200 * time.Millisecond

	// A document of so many paragraphs is no large one.
	paragraphsOfSmallDocument = 1900
)

func init() {
	lockRows = append(lockRows,
		lockRow{name: "E", run: (*lockHolds).editsOfOwedDocuments},
		lockRow{name: "5b", batches: true, cites: mostCitingBlocks, run: func(h *lockHolds, t *testing.T, run int) {
			h.smallVersionsOfMuchIndex(t, run)
			h.mostIndexOfAWrite(t, run)
			h.aBlockAboveTheMost(t, run)
		}},
	)
}

// smallVersionsOfMuchIndex replaces the whole of a document by 1,900 paragraphs. The index that stands is large in
// blocks, or in links.
func (h *lockHolds) smallVersionsOfMuchIndex(t *testing.T, run int) {
	few := paragraphs(paragraphsOfSmallDocument, citing("New"))
	for _, replaced := range []struct{ slug, what, before, after string }{
		{"tasks", planTasksCounted() + " and the rest", planTasksAndParagraphs("t", "Old"), few},
		{"citing", "blocks that each cite an issue of their own", citingParagraphs("Old"), few},
		{"breaks", "the most blocks", breaks("first"), few},
		{"links", "1,900 paragraphs full of links", paragraphsFullOfLinks("Old"), paragraphsFullOfLinks("New")},
	} {
		document := h.indexed(t, h.service, fmt.Sprintf("small-%s-%d", replaced.slug, run), replaced.before)
		before := h.newest(t, document)
		h.changedAsPage(t, h.service, document, replacedBy(parsedBlocks(t, replaced.after)))
		of := " of 1,900 paragraphs that replace " + replaced.what
		h.measure(t, lockMeasurement{row: "5b", run: run, what: "the settlement" + of, limit: lockHoldLimit}, lockHoldStop, nil,
			func(context.Context) (time.Time, error) {
				settleNow(h.service, document)
				return time.Now(), nil
			})
		h.requireSettled(t, h.service, document, before)
		h.measureEdit(t, lockMeasurement{row: "5b", run: run, what: "an agent's edit before the pass" + of, limit: editHoldLimit}, document,
			model.EditOp{Op: "replace", Find: "New-00001", With: "Changed-00001"})
		h.passAlone(t, h.service, lockMeasurement{row: "5b", run: run, what: "the pass" + of, limit: lockHoldLimit}, document)
	}
}

// mostIndexOfAWrite makes the most rows and links that a settlement (4,000) and an edit (500) write themselves. The
// edit comes once below 2,000 blocks, and once above as many as it moves itself.
func (h *lockHolds) mostIndexOfAWrite(t *testing.T, run int) {
	for _, written := range []struct {
		slug, what string
		// block is one paragraph and its link, or one plan task and its paragraph.
		block func(word string) func(index int) string
		rows  int
	}{
		{"citing", "of paragraphs that each cite an issue", citing, 1},
		{"tasks", "of plan tasks", func(word string) func(index int) string {
			return func(index int) string { return fmt.Sprintf(":::plan_task{#%s%05d}\n%s.\n:::", word, index, word) }
		}, 2},
	} {
		blocks := func(count int, word string) string { return paragraphs(count, written.block(word)) }
		document := h.indexed(t, h.service, fmt.Sprintf("most-%s-%d", written.slug, run), blocks(deferBlockIndexBlocks/2, "Old"))
		requireIndexed := func(what, document string) {
			t.Helper()
			if owed, err := h.service.owesBlockIndex(context.Background(), h.database.Pool, document); err != nil || owed {
				t.Fatalf("%s %s left the index owed: %t (%v), want it to write the index itself", what, written.what, owed, err)
			}
		}
		h.changedAsPage(t, h.service, document, replacedBy(parsedBlocks(t, blocks(deferBlockIndexBlocks/2, "New"))))
		h.measure(t, lockMeasurement{row: "5b", run: run, what: "the settlement that writes the largest index itself " + written.what, limit: lockHoldLimit}, lockHoldStop, nil,
			func(context.Context) (time.Time, error) {
				settleNow(h.service, document)
				return time.Now(), nil
			})
		requireIndexed("the settlement", document)
		h.forget(t, document)

		for _, place := range []struct {
			slug, what   string
			edit         model.EditOp
			stood, moved int
		}{
			{"below", "below 2,000 blocks", model.EditOp{Op: "insert", After: "end"}, deferBlockIndexBlocks, 0},
			{"above", "above 3,000 blocks", model.EditOp{Op: "insert", Before: "start"}, mostMovedBlocks, mostMovedBlocks},
		} {
			document := h.indexed(t, h.service, fmt.Sprintf("most-%s-%s-%d", written.slug, place.slug, run), blocks(place.stood/written.rows, "Old"))
			stood := h.positions(t, document)
			place.edit.Markdown = blocks(deferBlockIndexBlocks/8, "More")
			what := fmt.Sprintf("an agent's edit that writes the largest index itself %s, %s", written.what, place.what)
			h.measureEdit(t, lockMeasurement{row: "5b", run: run, what: what, limit: editHoldLimit}, document, place.edit)
			requireIndexed("the edit", document)
			moved, stands := 0, h.positions(t, document)
			for block, position := range stood {
				if stands[block] != position {
					moved++
				}
			}
			if len(stood) != place.stood || moved != place.moved {
				t.Fatalf("%s moved %d of %d blocks, want %d of %d", what, moved, len(stood), place.moved, place.stood)
			}
			h.forget(t, document)
		}
	}
}

func (h *lockHolds) aBlockAboveTheMost(t *testing.T, run int) {
	const added = "One block more."
	below := func(count int) string { return "The first.\n\n" + strings.Repeat("---\n\n", count) }
	document := h.indexed(t, h.service, fmt.Sprintf("most-moved-%d", run), below(most(pmdoc.MaxDocumentElements/3, func(count int) string {
		return added + "\n\n" + below(count)
	})))
	const of = " of one block above the most blocks"
	h.measureEdit(t, lockMeasurement{row: "5b", run: run, what: "an agent's edit" + of, limit: editHoldLimit}, document,
		model.EditOp{Op: "insert", Before: "start", Markdown: added})
	if owed, err := h.service.owesBlockIndex(context.Background(), h.database.Pool, document); err != nil || !owed {
		t.Fatalf("the edit%s left the index owed: %t (%v), want it left to the pass", of, owed, err)
	}
	h.passAlone(t, h.service, lockMeasurement{row: "5b", run: run, what: "the pass" + of, limit: lockHoldLimit}, document)
}

func (h *lockHolds) positions(t *testing.T, document string) map[string]int {
	t.Helper()
	rows, err := h.database.Pool.Query(context.Background(), `select block_id, position from document_blocks where artifact_id = $1::uuid`, document)
	if err != nil {
		t.Fatalf("read the positions of the blocks: %v", err)
	}
	positions := map[string]int{}
	var block string
	var position int
	if _, err := pgx.ForEachRow(rows, []any{&block, &position}, func() error {
		positions[block] = position
		return nil
	}); err != nil {
		t.Fatalf("read the positions of the blocks: %v", err)
	}
	return positions
}

func paragraphsFullOfLinks(word string) string {
	document := func(links int) string {
		return paragraphs(paragraphsOfSmallDocument, func(index int) string {
			text := fmt.Sprintf("%s-%05d", word, index)
			for link := range links {
				text += fmt.Sprintf(" CORE-%d", firstCitedIssue+(index*links+link)%mostCitingBlocks)
			}
			return text
		})
	}
	return document(most(100, document))
}

func (h *lockHolds) editsOfOwedDocuments(t *testing.T, run int) {
	uploaded := h.written(t, h.service, fmt.Sprintf("uploaded-%d", run), editableBreaks())
	h.editOfAnOwedDocument(t, lockMeasurement{row: "E", run: run, what: "an agent's edit right after the upload"}, uploaded)

	replaced := h.indexed(t, h.service, fmt.Sprintf("uploaded-replaced-%d", run), breaks("first"))
	h.settledAsPage(t, h.service, replaced, replacedBy(parsedBlocks(t, editableBreaks())))
	h.editOfAnOwedDocument(t, lockMeasurement{row: "E", run: run, what: "an agent's edit right after every block was replaced"}, replaced)
}

func (h *lockHolds) editOfAnOwedDocument(t *testing.T, made lockMeasurement, document string) {
	t.Helper()
	find, with := pairedEdits()(0)
	measured := h.measureEdit(t, made, document, model.EditOp{Op: "replace", Find: find, With: with})
	took := h.indexOfAnEdit(t, document)
	say("PART %s: the index takes %s of the edit", measured.name(), rounded(took))
	if took > editIndexLimit {
		h.broken = append(h.broken, fmt.Sprintf("%s: the index takes %s of the edit, over %s", measured.name(), rounded(took), editIndexLimit))
	}
	h.forget(t, document)
}

func (h *lockHolds) measureEdit(t *testing.T, made lockMeasurement, document string, op model.EditOp) *lockMeasurement {
	t.Helper()
	return h.measure(t, made, lockHoldStop, nil, func(context.Context) (time.Time, error) {
		if _, err := editAsAgent(h.service, document, op, storedByAgent); err != nil {
			return time.Time{}, err
		}
		return time.Now(), nil
	})
}

// indexOfAnEdit does again what the edit did for the index of its version, and stores nothing.
func (h *lockHolds) indexOfAnEdit(t *testing.T, document string) time.Duration {
	t.Helper()
	ctx := context.Background()
	version := h.newest(t, document)
	tx, err := h.service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the index of the edit: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(lockHoldsIssue)); err != nil {
		t.Fatal(err)
	}
	joined, ledger := h.service.Join(ctx, tx)
	defer ledger.Discard()
	if err := h.service.JoinWrite(joined, document); err != nil {
		t.Fatalf("join the document: %v", err)
	}
	rendered, _, err := h.service.captureLiveTextAndAuthors(joined, document, nil)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	started := time.Now()
	part, err := h.service.indexPartOfEdit(joined, tx, document, rendered.offsets)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.service.indexDocument(joined, tx, document, version, started, rendered.markdown, rendered, nil, part); err != nil {
		t.Fatalf("index the edit's version: %v", err)
	}
	if err := ledger.writes.Send(joined); err != nil {
		t.Fatalf("write the index of the edit's version: %v", err)
	}
	return time.Since(started)
}
