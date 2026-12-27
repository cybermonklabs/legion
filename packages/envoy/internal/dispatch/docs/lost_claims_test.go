package docs

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func withoutTopLevelBlockHolding(text string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		out := &pmdoc.Node{Type: tree.Type, Attrs: tree.Attrs}
		for _, child := range tree.Children {
			holds := false
			pmdoc.Walk(child, func(node *pmdoc.Node) bool {
				holds = node.Type == "text" && strings.Contains(node.Text, text)
				return !holds
			})
			if !holds {
				out.Children = append(out.Children, child)
			}
		}
		return out
	}
}

// TestAWriteIsRefusedWhenABrowserRemovesTheOtherTextItsFirstOperationWrote: a write's first
// operation writes text in two paragraphs, its second operation deletes one of them, and a browser
// removes the other before the version. The write is refused as lost for the paragraph the browser
// removed; the paragraph its own operation deleted is no loss.
func TestAWriteIsRefusedWhenABrowserRemovesTheOtherTextItsFirstOperationWrote(t *testing.T) {
	t.Parallel()
	service, artifactID := lostEditService(t)
	edit := startEditInFlight(t, service, artifactID,
		model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited."},
		model.EditOp{Op: "replace", Find: "Bravo paragraph.", With: "Bravo paragraph edited."},
	)
	if _, err := service.ApplyOps(edit.ctx, artifactID, []model.EditOp{{Op: "delete", Find: "Alpha paragraph edited."}}, lostEditAgent, nil); err != nil {
		t.Fatalf("the second operation, which deletes the first one's Alpha paragraph: %v", err)
	}
	edit.browserWrites(t, withoutTopLevelBlock("Bravo paragraph."))

	_, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
	var lost *ErrEditLost
	if !errors.As(err, &lost) {
		t.Fatalf("snapshot = %v, want the write refused as lost", err)
	}
	if !slices.Contains(lost.Ops, 1) {
		t.Fatalf("lost operations = %v, want operation 1, whose paragraph the browser removed", lost.Ops)
	}
	if slices.Contains(lost.Ops, 0) {
		failAsExpectedAtBase(t, "a write's own deletion is no loss", "TestAWriteIsRefusedWhenABrowserRemovesTheOtherTextItsFirstOperationWrote",
			"lost operations = %v: operation 0's paragraph went with the write's own deletion", lost.Ops)
	}
}

// TestAWriteIsRefusedWhenABrowserRemovesTheTextItsOwnDeletionLeft: a write's first operation
// replaces the Bravo paragraph's text with two phrases, its second operation deletes the first
// phrase by its text, and a browser then removes the Bravo paragraph, and with it the second
// phrase, before the version. The write is refused as lost naming its first operation, whose
// second phrase the browser removed, though its own write deleted the first phrase of that same
// operation.
func TestAWriteIsRefusedWhenABrowserRemovesTheTextItsOwnDeletionLeft(t *testing.T) {
	t.Parallel()
	service, artifactID := lostEditService(t)
	edit := startEditInFlight(t, service, artifactID, model.EditOp{
		Op: "replace", Find: "Bravo paragraph.", With: "first phrase second phrase.",
	})
	if _, err := service.ApplyOps(edit.ctx, artifactID, []model.EditOp{{Op: "delete", Find: "first phrase"}}, lostEditAgent, nil); err != nil {
		t.Fatalf("the second operation, which deletes the first phrase: %v", err)
	}
	edit.browserWrites(t, withoutTopLevelBlock("Bravo paragraph."))

	_, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
	var lost *ErrEditLost
	if !errors.As(err, &lost) {
		t.Fatalf("snapshot = %v, want the write refused as lost", err)
	}
	if want := []int{0}; !reflect.DeepEqual(lost.Ops, want) {
		t.Fatalf("lost operations = %v, want %v, whose second phrase the browser removed", lost.Ops, want)
	}
}

// TestAWriteIsRefusedWhenABrowserRemovesTheBlockAroundTextItWroteInANestedBlock: a write's second
// operation writes text into a list item, a table cell or a quote, and a browser removes the
// top-level block holding it before the version. The write is refused as lost, naming that
// operation; the first operation's paragraph is kept.
func TestAWriteIsRefusedWhenABrowserRemovesTheBlockAroundTextItWroteInANestedBlock(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		markdown string
		find     string
	}{
		{name: "a list item", markdown: "Alpha paragraph.\n\n- Bravo item.\n- Charlie item.\n", find: "Bravo item."},
		{name: "a table cell", markdown: "Alpha paragraph.\n\n| Head | Other |\n| --- | --- |\n| Bravo cell | Charlie cell |\n", find: "Bravo cell"},
		{name: "a quote", markdown: "Alpha paragraph.\n\n> Bravo quote.\n", find: "Bravo quote."},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := lostEditServiceWith(t, test.markdown)
			edit := startEditInFlight(t, service, artifactID,
				model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited."},
				model.EditOp{Op: "replace", Find: test.find, With: test.find + " edited"},
			)
			edit.browserWrites(t, withoutTopLevelBlockHolding(test.find))

			_, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
			var lost *ErrEditLost
			if !errors.As(err, &lost) {
				t.Fatalf("snapshot = %v, want the write refused as lost", err)
			}
			if want := []int{1}; !reflect.DeepEqual(lost.Ops, want) {
				t.Fatalf("lost operations = %v, want %v, whose text went with the removed block", lost.Ops, want)
			}
			if !strings.Contains(lost.Error(), "operation 1") {
				t.Fatalf("refusal = %q, want it to name operation 1", lost.Error())
			}
		})
	}
}
