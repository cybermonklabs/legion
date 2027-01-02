package goingagent

import "testing"

func TestASelectionIsKeptOnlyWhereItsBlocksShowTheSameWords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		selected, held string
		kept           bool
	}{
		{"leaves at noon", "The ferry leaves at noon.", true},
		{"leaves  at\n\tnoon", "The ferry leaves at\nnoon.", true},
		{"It returns at dusk. Gulls", "It returns at [dusk](https://example.com/dusk). Gulls follow it.", true},
		{"a bold word", "It is a **bold** word.", true},
		{"leaves-at-noon", "The ferry leaves at noon.", false},
		{"Leaves at noon", "The ferry leaves at noon.", false},
		{"can not sail", "The ferry cannot sail.", false},
		{"$1000", "The budget is $10.00.", false},
		{"dusk(https", "It returns at [dusk](https://example.com/dusk).", false},
		{" ", "The ferry leaves at noon.", false},
	} {
		if kept := selectionHeld(tc.selected, []string{tc.held}); kept != tc.kept {
			t.Errorf("selectionHeld(%q, %q) = %t, want %t", tc.selected, tc.held, kept, tc.kept)
		}
	}
}
