package pmdoc

import (
	"errors"
	"testing"
)

func sparseValidationDocument(t *testing.T, whole *Node, read ...int) *SparseDocument {
	t.Helper()
	bounds := make([]Range, len(whole.Children))
	position := 0
	for index, block := range whole.Children {
		bounds[index] = Range{From: position, To: position + nodeSize(block)}
		position = bounds[index].To
	}
	sparse, err := NewSparseDocument(bounds)
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range read {
		if err := sparse.Fill(index, whole.Children[index]); err != nil {
			t.Fatal(err)
		}
	}
	return sparse
}

func TestSparseLayoutValidationChecksReadShapesAndUnreadProvenance(t *testing.T) {
	t.Parallel()
	whole, err := Parse("First.\n\nSecond.\n")
	if err != nil {
		t.Fatal(err)
	}
	_, _, layout := measuredReadbackLayout(t, whole)
	live := sparseValidationDocument(t, whole, 0)
	if _, err := layout.ValidateSparseDocument(live, "test"); err != nil {
		t.Fatalf("the measured unread block was refused: %v", err)
	}
	if _, err := ValidateSparseDocument(live, "test"); !errors.Is(err, ErrStandIn) {
		t.Fatalf("whole validation of an unread block=%v; want ErrStandIn", err)
	}
	if _, err := (*Layout)(nil).ValidateSparseDocument(live, "test"); !errors.Is(err, ErrSchema) {
		t.Fatalf("nil layout validation=%v; want missing-schema refusal", err)
	}
	bad := live.Replacing(map[int]*Node{0: {Type: "paragraph", Children: []*Node{{Type: "hr"}}}})
	if _, err := layout.ValidateSparseDocument(bad, "test"); !errors.Is(err, ErrSchema) {
		t.Fatalf("a read paragraph containing a rule was accepted: %v", err)
	}
	nested := live.Replacing(map[int]*Node{0: {Type: "blockquote", Children: []*Node{live.doc.Children[1]}}})
	if _, err := layout.ValidateSparseDocument(nested, "test"); !errors.Is(err, ErrSchema) {
		t.Fatalf("a nested unread stand-in was accepted: %v", err)
	}
	_, _, unmeasured, err := RenderWithLayout(whole)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unmeasured.ValidateSparseDocument(live, "test"); !errors.Is(err, ErrStandIn) {
		t.Fatalf("an unread block without measured provenance=%v; want ErrStandIn", err)
	}
	invalidRoot := live.derived(&Node{Type: "doc", Marks: []Mark{{Type: "strong"}}, Children: live.doc.Children})
	if _, err := layout.ValidateSparseDocument(invalidRoot, "test"); !errors.Is(err, ErrSchema) {
		t.Fatalf("a marked document root was accepted: %v", err)
	}
}

//nolint:paralleltest // It installs a staged type for both measured and carried-total paths.

func TestSparseFragmentTotalsRefuseUnknownRemovedBlocks(t *testing.T) {
	t.Parallel()
	whole, err := Parse("Target.\n\n:::plan_task{#held workspace=\"pod\"}\nAlready here.\n:::\n\nUnread.\n")
	if err != nil {
		t.Fatal(err)
	}
	element := Element{Kind: AttributeElement, Block: "plan_task", Name: "workspace"}
	if !ServedSchema().manifest.uncreatable[element] {
		t.Fatal("the fixture requires the workspace attribute to remain staged")
	}
	markdown, _, measured := measuredReadbackLayout(t, whole)
	totals, held := measured.DocumentTotals()
	if !held {
		t.Fatal("the fixture has no complete totals")
	}
	_, _, layout, err := RenderWithLayout(whole)
	if err != nil {
		t.Fatal(err)
	}
	edit := layout.WithDocumentTotals(totals)
	live := sparseValidationDocument(t, whole, 0)
	live = live.derived(&Node{Type: "doc", Children: []*Node{live.doc.Children[0], live.doc.Children[2]}})
	if err := edit.MeasureBlock(markdown, 0, whole.Children[0]); err != nil {
		t.Fatal(err)
	}
	fragment := ":::plan_task{#new workspace=\"pod\"}\nAdded beside it.\n:::\n"
	if _, err := edit.ParseSparseFragment(fragment, false, "", NewWriteBudget(), live); !errors.Is(err, ErrStandIn) {
		t.Fatalf("an unmeasured removed block supplied a staged element: %v", err)
	}
	if err := edit.MeasureBlock(markdown, 1, whole.Children[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := edit.ParseSparseFragment(fragment, false, "", NewWriteBudget(), live); !errors.Is(err, ErrSchema) || errors.Is(err, ErrStandIn) {
		t.Fatalf("the removed staged holder still supplied its element: %v", err)
	}
}

//nolint:paralleltest // It replaces the manifest after the layout was measured.
