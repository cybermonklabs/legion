package goingplan

import "slices"

// Beside is what an issue change did beyond the fields its row names, as the transaction of its
// route saw it: the ids of the open questions its close withdrew, the claim it released, and how
// many open issues under it it told to stop. Undo writes none of them back itself, and names each
// one that it leaves.
type Beside struct {
	Withdrawn []string `json:"withdrawn,omitempty"`
	Released  *Holder  `json:"released,omitempty"`
	Stopped   int      `json:"stopped,omitempty"`
}

// BesideFields are the names an Undo line gives, after the fields of its change, to what the change
// did beside them that the Undo leaves.
var BesideFields = []string{"questions", "claim", "stops", "issue", "comment", "thread", "comments"}

// BesideReceipt says whether fields are the fields of a change's Undo line: the change's own count
// of fields, then only fields that name what the change did beside them and that stay.
func BesideReceipt(fields []UndoField, own int) bool {
	if len(fields) < own {
		return false
	}
	for _, field := range fields[own:] {
		if field.OK || !slices.Contains(BesideFields, field.Field) {
			return false
		}
	}
	return true
}
