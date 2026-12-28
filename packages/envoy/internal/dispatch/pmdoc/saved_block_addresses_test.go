package pmdoc

import (
	"slices"
	"testing"
)

func TestSavedBlockAddressesFollowTheVersionTree(t *testing.T) {
	t.Parallel()
	const markdown = "First **ledger** copy.\n\n> Second **ledger** copy.\n\n:::callout{#saved-block-2 kind=\"note\"}\nStored ID.\n:::\n"
	tree := ReadForDisplay(markdown, DisplayVersionAddresses)
	var ids []string
	Walk(tree, func(node *Node) bool {
		if id := node.ID(); id != "" {
			ids = append(ids, id)
		}
		return true
	})
	want := []string{"saved-block-1", "saved-block-3", "saved-block-4", "saved-block-2", "saved-block-5"}
	if !slices.Equal(ids, want) {
		t.Fatalf("the version tree drew IDs %v, want %v", ids, want)
	}
	for _, row := range []struct{ id, text string }{
		{"saved-block-1", "First **ledger** copy."},
		{"saved-block-4", "Second **ledger** copy."},
		{"saved-block-5", "Stored ID."},
	} {
		if text, found := SavedVersionBlockText(markdown, row.id); !found || text != row.text {
			t.Errorf("%s has text %q, found=%v, want %q", row.id, text, found, row.text)
		}
	}
	for _, id := range []string{"saved-block-2", "saved-block-9"} {
		if text, found := SavedVersionBlockText(markdown, id); found {
			t.Errorf("%s resolved to %q as a version display ID", id, text)
		}
	}
}
