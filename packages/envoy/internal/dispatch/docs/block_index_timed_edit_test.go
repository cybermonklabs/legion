package docs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// An edit has a second for all that it does under the lock.
const editIndexLimit = 200 * time.Millisecond

func init() {
	lockRows = append(lockRows, lockRow{name: "E", run: (*lockHolds).editsOfOwedDocuments})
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
	measured := h.measure(t, made, lockHoldStop, nil, func(context.Context) (time.Time, error) {
		find, with := pairedEdits()(0)
		if _, err := editAsAgent(h.service, document, model.EditOp{Op: "replace", Find: find, With: with}, storedByAgent); err != nil {
			return time.Time{}, err
		}
		return time.Now(), nil
	})
	took := h.indexOfAnEdit(t, document)
	say("PART %s: the index takes %s of the edit", measured.name(), rounded(took))
	if took > editIndexLimit {
		h.broken = append(h.broken, fmt.Sprintf("%s: the index takes %s of the edit, over %s", measured.name(), rounded(took), editIndexLimit))
	}
	h.forget(t, document)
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
	owed, err := h.service.owesBlockIndex(joined, tx, document)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.service.indexDocument(joined, tx, document, version, started, rendered.markdown, rendered, nil, owed); err != nil {
		t.Fatalf("index the edit's version: %v", err)
	}
	if err := ledger.writes.Send(joined); err != nil {
		t.Fatalf("write the index of the edit's version: %v", err)
	}
	return time.Since(started)
}
