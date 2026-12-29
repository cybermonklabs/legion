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
func TestSparseFragmentsKeepOnlyStagedElementsStillPresent(t *testing.T) {
	restore, err := UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	whole, err := Parse("Target.\n\n:::future{#held}\nAlready here.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, measured := measuredReadbackLayout(t, whole)
	totals, held := measured.DocumentTotals()
	if !held {
		t.Fatal("the measured fixture has no complete totals")
	}
	_, _, unmeasured, err := RenderWithLayout(whole)
	if err != nil {
		t.Fatal(err)
	}
	carried := unmeasured.WithDocumentTotals(totals)
	for _, layout := range []*Layout{measured, carried} {
		for _, state := range []string{"untouched", "moved", "removed", "replaced", "filled", "earlier operation"} {
			live := sparseValidationDocument(t, whole, 0)
			switch state {
			case "moved":
				live = live.derived(&Node{Type: "doc", Children: []*Node{live.doc.Children[1], live.doc.Children[0]}})
			case "removed":
				live = live.derived(&Node{Type: "doc", Children: live.doc.Children[:1]})
			case "replaced":
				live = live.Replacing(map[int]*Node{1: paragraph("No staged element.")})
			case "filled":
				if err := live.Fill(1, whole.Children[1]); err != nil {
					t.Fatal(err)
				}
			case "earlier operation":
				live = live.Replacing(map[int]*Node{1: cloneNode(whole.Children[1])})
			}
			edit := layout.ForEdit()
			if edit.HoldsDocumentTotals() {
				if err := edit.MeasureBlock(markdown, 0, whole.Children[0]); err != nil {
					t.Fatal(err)
				}
			}
			unread := len(live.Unread())
			_, err := edit.ParseSparseFragment(":::future{#new}\nAdded beside it.\n:::\n", false, "", NewWriteBudget(), live)
			want := state != "removed" && state != "replaced"
			if (err == nil) != want || err != nil && (!errors.Is(err, ErrSchema) || errors.Is(err, ErrStandIn)) {
				t.Fatalf("carried=%t state=%s fragment error=%v; want accepted=%t", edit.HoldsDocumentTotals(), state, err, want)
			}
			if len(live.Unread()) != unread {
				t.Fatalf("state=%s: fragment parsing read an untouched block", state)
			}
		}
	}
	live := sparseValidationDocument(t, whole, 0)
	if _, err := unmeasured.ParseSparseFragment(":::future{#new}\nAdded.\n:::\n", false, "", NewWriteBudget(), live); !errors.Is(err, ErrStandIn) {
		t.Fatalf("unmeasured staged holder=%v; want ErrStandIn", err)
	}
	if _, err := (*Layout)(nil).ParseSparseFragment("Text.\n", false, "", NewWriteBudget(), live); !errors.Is(err, ErrStandIn) {
		t.Fatalf("nil sparse fragment layout=%v; want ErrStandIn", err)
	}
}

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
func TestSparseLayoutValidationRefusesAnOldSchema(t *testing.T) {
	whole, err := Parse("First.\n\nSecond.\n")
	if err != nil {
		t.Fatal(err)
	}
	_, _, layout := measuredReadbackLayout(t, whole)
	live := sparseValidationDocument(t, whole, 0)
	restore, err := UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	if _, err := layout.ValidateSparseDocument(live, "test"); !errors.Is(err, ErrSchemaChangedTwice) {
		t.Fatalf("old layout validation=%v; want schema-change refusal", err)
	}
	if _, err := layout.ParseSparseFragment("Added.\n", false, "", NewWriteBudget(), live); !errors.Is(err, ErrSchemaChangedTwice) {
		t.Fatalf("old layout fragment=%v; want schema-change refusal", err)
	}
}
