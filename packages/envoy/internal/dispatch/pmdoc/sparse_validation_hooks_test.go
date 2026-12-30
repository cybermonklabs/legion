//go:build testhooks

package pmdoc

import (
	"errors"
	"slices"
	"testing"
)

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

func TestSparseTransformsReadStagedElementsFromTheirLayout(t *testing.T) {
	restore, err := UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	whole, err := Parse("Target.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nBody.\n:::\n\n:::future{#held}\nAlready here.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	_, _, layout := measuredReadbackLayout(t, whole)
	for _, held := range []bool{true, false} {
		for _, test := range []struct {
			name string
			run  sparseOperation
		}{
			{"insert", func(t *testing.T, whole *Node, valid ValidSparseDocument) (*SparseDocument, error) {
				boundary, err := valid.BlockBoundary(idRange(t, whole, whole.Children[0].ID()), true)
				if err != nil {
					return nil, err
				}
				return valid.InsertAt(boundary, &Node{Type: "doc", Children: []*Node{{Type: "future", Attrs: Attrs{BlockID: Some("new")}, Children: []*Node{paragraph("Added.")}}}})
			}},
			{"point splice", func(t *testing.T, whole *Node, valid ValidSparseDocument) (*SparseDocument, error) {
				at := nodeSize(whole.Children[0])
				return valid.Splice(Range{From: at, To: at}, &Node{Type: "doc", Children: []*Node{{Type: "future", Attrs: Attrs{BlockID: Some("new")}, Children: []*Node{paragraph("Added.")}}}})
			}},
			{"retype", func(t *testing.T, whole *Node, valid ValidSparseDocument) (*SparseDocument, error) {
				return valid.RetypeBlock(whole.Children[0].ID(), "future", nil)
			}},
			{"insert into", func(t *testing.T, whole *Node, valid ValidSparseDocument) (*SparseDocument, error) {
				out, _, err := valid.InsertInto("c1", func(string) (*Node, error) {
					return &Node{Type: "doc", Children: []*Node{{Type: "future", Attrs: Attrs{BlockID: Some("new")}, Children: []*Node{paragraph("Added.")}}}}, nil
				})
				return out, err
			}},
		} {
			sparse := sparseValidationDocument(t, whole, 0, 1)
			if !held {
				sparse = sparse.derived(&Node{Type: "doc", Children: slices.Clone(sparse.node().Children[:2])})
			}
			valid, err := layout.ValidateSparseDocument(sparse, "test")
			if err != nil {
				t.Fatal(err)
			}
			before := cloneNode(sparse.node())
			out, err := test.run(t, whole, valid)
			if (err == nil) != held || err != nil && !errors.Is(err, ErrSchema) {
				t.Fatalf("%s with staged holder present=%t answered %v; want accepted=%t", test.name, held, err, held)
			}
			if held && out == nil {
				t.Fatalf("%s accepted without a document", test.name)
			}
			if !sparse.node().EqualWithBlockIDs(before) {
				t.Fatalf("%s changed the sparse input", test.name)
			}
		}
	}
}
