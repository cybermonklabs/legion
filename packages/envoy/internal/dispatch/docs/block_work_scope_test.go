//go:build testhooks

package docs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// One transaction opens a write of one document and then a write of another, and an operation on the
// first renders it whole. The render counts on the first write, though the second was opened last.
func TestAWholeRenderCountsOnTheWriteThatMadeIt(t *testing.T) {
	t.Parallel()
	service := newTestServiceOnTo(t, storetest.Open(t), nil)
	service.settle = time.Hour
	edited := agentEditRow{name: "an edit beside an open comment", ops: editAlpha(), blocks: []*pmdoc.Node{
		midLine(rawHTML("<!--")), inline(words(editedParagraph)), inline(words(untouchedParagraph)),
	}}.seed(t, service, 1)
	other := agentEditRow{name: "another document", blocks: []*pmdoc.Node{inline(words("Other words."))}}.seed(t, service, 2)

	type counted struct {
		renders int
		causes  []string
	}
	var onEdited, onOther counted
	service.startBlockWork()
	if err := joinedWrite(service, func(ctx context.Context) error {
		ledger := ledgerFrom(ctx)
		writeEdited, err := service.joinLiveWrite(ctx, ledger, edited)
		if err != nil {
			return err
		}
		writeOther, err := service.joinLiveWrite(ctx, ledger, other)
		if err != nil {
			return err
		}
		if _, err := service.ApplyOps(ctx, edited, editAlpha(), model.Actor{Kind: "session", ID: "agent"}, nil); err != nil {
			return err
		}
		onEdited = counted{renders: writeEdited.wholeWork, causes: slices.Clone(writeEdited.wholeCauses)}
		onOther = counted{renders: writeOther.wholeWork, causes: slices.Clone(writeOther.wholeCauses)}
		return nil
	}); err != nil {
		t.Fatalf("write both documents: %v", err)
	}
	if onEdited.renders == 0 || !slices.Contains(onEdited.causes, "verbatim text") {
		t.Errorf("the edited document's write counts %d whole renders with the causes %q, want one with the cause %q", onEdited.renders, onEdited.causes, "verbatim text")
	}
	if onOther.renders != 0 || len(onOther.causes) != 0 {
		t.Errorf("the other document's write counts %d whole renders with the causes %q, want none", onOther.renders, onOther.causes)
	}
}
