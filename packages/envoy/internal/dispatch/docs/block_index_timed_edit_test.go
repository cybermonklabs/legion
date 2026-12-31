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

	// From the sixth run of a statement on one connection, Postgres can take a plan that it makes for every value.
	editsInARow = 8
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
	for _, replaced := range []smallVersion{
		{slug: "tasks", what: planTasksCounted() + " and the rest", before: planTasksAndParagraphs("t", "Old"), after: few},
		{slug: "citing", what: "blocks that each cite an issue of their own", before: citingParagraphs("Old"), after: few},
		{slug: "breaks", what: "the most blocks", before: breaks("first"), after: few},
		{slug: "links", what: "1,900 paragraphs full of links", before: paragraphsFullOfLinks("Old"), after: paragraphsFullOfLinks("New")},
		{slug: "spec", what: "1,900 paragraphs full of links in the issue's spec", before: paragraphsFullOfLinks("Old"), after: paragraphsFullOfLinks("New"), spec: true},
	} {
		h.replacedBySmallVersion(t, "5b", run, replaced)
	}
}

type smallVersion struct {
	slug, what, before, after string
	spec                      bool
}

func (h *lockHolds) replacedBySmallVersion(t *testing.T, row string, run int, replaced smallVersion) {
	t.Helper()
	document := h.indexed(t, h.service, fmt.Sprintf("small-%s-%d", replaced.slug, run), replaced.before)
	if replaced.spec {
		// An issue has one spec, so the next run needs the place.
		h.replica(t, `update artifacts set is_primary = true where id = $1::uuid`, document)
		defer h.replica(t, `update artifacts set is_primary = false where id = $1::uuid`, document)
	}
	before := h.newest(t, document)
	h.changedAsPage(t, h.service, document, replacedBy(parsedBlocks(t, replaced.after)))
	of := " of 1,900 paragraphs that replace " + replaced.what
	made := func(what string, limit time.Duration) lockMeasurement {
		return lockMeasurement{row: row, run: run, what: what + of, limit: limit}
	}
	h.measure(t, made("the settlement", lockHoldLimit), lockHoldStop, nil, func(context.Context) (time.Time, error) {
		settleNow(h.service, document)
		return time.Now(), nil
	})
	h.requireSettled(t, h.service, document, before)
	edits := func(what string, first int) {
		t.Helper()
		h.measureEdits(t, made(what, editHoldLimit), document, editsInARow, func(index int) model.EditOp {
			paragraph := fmt.Sprintf("-%05d", first+index)
			return model.EditOp{Op: "replace", Find: "New" + paragraph, With: "Changed" + paragraph}
		})
	}
	edits("an agent's edit before the pass", 0)
	h.measure(t, made("the pass", lockHoldLimit), lockHoldStop, nil, h.pass(h.service, document, h.newest(t, document)))
	edits("an agent's edit after the pass", editsInARow)
	h.requireOwes(t, "an edit after the pass"+of, document, false)
	h.forget(t, document)
}

func (h *lockHolds) requireOwes(t *testing.T, what, document string, want bool) {
	t.Helper()
	if owed, err := h.service.owesBlockIndex(context.Background(), h.database.Pool, document); err != nil || owed != want {
		t.Fatalf("%s: the document owes its index: %t (%v), want %t", what, owed, err, want)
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
		h.changedAsPage(t, h.service, document, replacedBy(parsedBlocks(t, blocks(deferBlockIndexBlocks/2, "New"))))
		h.measure(t, lockMeasurement{row: "5b", run: run, what: "the settlement that writes the largest index itself " + written.what, limit: lockHoldLimit}, lockHoldStop, nil,
			func(context.Context) (time.Time, error) {
				settleNow(h.service, document)
				return time.Now(), nil
			})
		h.requireOwes(t, "the settlement "+written.what, document, false)
		h.forget(t, document)

		for _, place := range []struct {
			slug, what   string
			stood, moved int
		}{
			{"below", "below 2,000 blocks", deferBlockIndexBlocks, 0},
			{"above", "above 3,000 blocks", mostMovedBlocks, mostMovedBlocks},
		} {
			document := h.indexed(t, h.service, fmt.Sprintf("most-%s-%s-%d", written.slug, place.slug, run), blocks(place.stood/written.rows, "Old"))
			stood := h.positions(t, document)
			first := ""
			for block, position := range stood {
				if position == 0 {
					first = "block:" + block
				}
			}
			what := fmt.Sprintf("an agent's edit that writes the largest index itself %s, %s", written.what, place.what)
			h.measureEdits(t, lockMeasurement{row: "5b", run: run, what: what, limit: editHoldLimit}, document, editsInARow, func(index int) model.EditOp {
				insert := model.EditOp{Op: "insert", Markdown: blocks(deferBlockIndexBlocks/8, fmt.Sprintf("More%d", index))}
				if place.moved == 0 {
					insert.After = "end"
				} else {
					insert.Before = first
				}
				return insert
			})
			h.requireOwes(t, what, document, false)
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
	text := func(edits int) string { return fmt.Sprintf("One block more, edited %d times.", edits) }
	below := func(count int) string { return "The first.\n\n" + strings.Repeat("---\n\n", count) }
	document := h.indexed(t, h.service, fmt.Sprintf("most-moved-%d", run), below(most(pmdoc.MaxDocumentElements/3, func(count int) string {
		return text(0) + "\n\n" + below(count)
	})))
	made := func(what string, limit time.Duration) lockMeasurement {
		return lockMeasurement{row: "5b", run: run, what: what, limit: limit}
	}
	const inserts = "an agent's edit that adds one block above the most blocks"
	h.measureEdits(t, made(inserts, editHoldLimit), document, 1, func(int) model.EditOp {
		return model.EditOp{Op: "insert", Before: "start", Markdown: text(0)}
	})
	h.requireOwes(t, inserts, document, true)
	h.measure(t, made("the pass of one block above the most blocks", lockHoldLimit), lockHoldStop, nil, h.pass(h.service, document, h.newest(t, document)))
	const rewords = "an agent's edit of one of the most blocks after the pass"
	h.measureEdits(t, made(rewords, editHoldLimit), document, editsInARow, func(index int) model.EditOp {
		return model.EditOp{Op: "replace", Find: text(index), With: text(index + 1)}
	})
	h.requireOwes(t, rewords, document, false)
	h.forget(t, document)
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
	next := pairedEdits()
	measured := h.measureEdits(t, made, document, editsInARow, func(index int) model.EditOp {
		find, with := next(index)
		return model.EditOp{Op: "replace", Find: find, With: with}
	})
	took := h.indexOfAnEdit(t, document)
	say("PART %s: the index takes %s of the edit", measured.name(), rounded(took))
	if took > editIndexLimit {
		h.broken = append(h.broken, fmt.Sprintf("%s: the index takes %s of the edit, over %s", measured.name(), rounded(took), editIndexLimit))
	}
	h.forget(t, document)
}

// measureEdits makes each edit after the last. Of several, one connection makes nearly all.
func (h *lockHolds) measureEdits(t *testing.T, made lockMeasurement, document string, edits int, edit func(index int) model.EditOp) *lockMeasurement {
	t.Helper()
	made.what += fmt.Sprintf(", %d in a row", edits)
	most, of := 0, map[uint32]int{}
	measured := h.measure(t, made, lockHoldStop, nil, func(context.Context) (time.Time, error) {
		for index := range edits {
			backend, err := editAsAgent(h.service, document, edit(index), storedByAgent)
			if err != nil {
				return time.Time{}, err
			}
			of[backend]++
			most = max(most, of[backend])
		}
		return time.Now(), nil
	})
	if most < edits-2 {
		t.Fatalf("%s: one connection made at most %d of the %d edits", measured.name(), most, edits)
	}
	return measured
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
