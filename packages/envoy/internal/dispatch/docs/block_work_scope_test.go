package docs

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestAWholeRenderCountsOnTheWriteThatMadeIt: one transaction opens the agent write of document
// A, then that of document B, and then runs an operation on A whose splice declines for a block
// the verbatim-text rule flags, so it renders A whole with the cause "verbatim text". The render is
// counted on A's write, with its cause, and on B's write not at all, though B's was opened last.
func TestAWholeRenderCountsOnTheWriteThatMadeIt(t *testing.T) {
	t.Parallel()
	service, a := createdEditCostDocument(t, nil)
	project, issue := "DOC", "DOC-1"
	var b string
	if err := joinedWrite(service, func(ctx context.Context) error {
		artifact, _, err := CreateDocument(ctx, service, NewArtifact{
			Project: &project, IssueKey: &issue, RefPrefix: issue, Slug: "other", Name: "other.md",
			CreatedBy: model.Actor{Kind: "user", ID: "alice"},
		}, "# Other")
		b = artifact.ID
		return err
	}); err != nil {
		t.Fatalf("create document B: %v", err)
	}
	flagged := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{
			{Type: "text", Text: "Opening "},
			{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some("<!--")}}},
			{Type: "text", Text: " paragraph holds a leaking node."},
		}},
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Alpha paragraph holds the words the edit rewrites."}}},
	}}
	pmdoc.EnsureBlockIDs(flagged)
	update, err := encodeDocumentTree(flagged)
	if err != nil {
		t.Fatalf("encode document A: %v", err)
	}
	if _, err := service.persistence.AppendUpdate(context.Background(), a, update); err != nil {
		t.Fatalf("store document A: %v", err)
	}
	seedServiceText(t, service, b, "Bravo document holds words of its own.\n")
	if err := service.warmLiveDocument(context.Background(), a); err != nil {
		t.Fatalf("load document A's room: %v", err)
	}
	stampLatestVersionRenderer(t, service, a, pmdoc.RendererVersion)

	type counted struct {
		work   int
		causes []string
	}
	var onA, onB counted
	if err := joinedWrite(service, func(ctx context.Context) error {
		ledger := ledgerFrom(ctx)
		if _, err := service.joinLiveWrite(ctx, ledger, a); err != nil {
			return fmt.Errorf("open A's write: %w", err)
		}
		if _, err := service.joinLiveWrite(ctx, ledger, b); err != nil {
			return fmt.Errorf("open B's write: %w", err)
		}
		ops := []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
		if _, err := service.ApplyOps(ctx, a, ops, readPointAgent, nil); err != nil {
			return fmt.Errorf("the operation on A: %w", err)
		}
		writeA, writeB := joinedLiveWrite(ctx, a), joinedLiveWrite(ctx, b)
		onA = counted{work: writeA.wholeWork, causes: slices.Clone(writeA.wholeCauses)}
		onB = counted{work: writeB.wholeWork, causes: slices.Clone(writeB.wholeCauses)}
		return nil
	}); err != nil {
		t.Fatalf("the transaction writing A and B: %v", err)
	}
	if onA.work != 1 || !slices.Equal(onA.causes, []string{"verbatim text"}) {
		t.Errorf("A's write counted %d whole renders with causes %q, want 1 with the cause %q", onA.work, onA.causes, "verbatim text")
	}
	if onB.work != 0 || len(onB.causes) != 0 {
		t.Errorf("B's write counted %d whole renders with causes %q, want none: the render is A's", onB.work, onB.causes)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatal("the service holds no block-work record")
	}
	if !slices.Contains(work.Whole, blockWorkWhole{Site: "writtenRendering", Cause: "verbatim text"}) {
		t.Errorf("the recorder holds whole rows %+v, want one at writtenRendering with the cause %q", work.Whole, "verbatim text")
	}
}
