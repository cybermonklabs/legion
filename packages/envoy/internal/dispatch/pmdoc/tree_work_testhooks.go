//go:build testhooks

package pmdoc

import "sync/atomic"

var treeWork, tokensMade, markTexts atomic.Pointer[func(int)]

func countTreeWork(nodes int) { countWork(&treeWork, nodes) }

// CountTreeWorkForTest calls report with the nodes that this process's passes over a tree reach,
// until stop is called: a node counts once for each pass that measures, walks, validates, compares
// or copies it. A node that a comparison finds on both sides is not read, so it is outside the
// count, and so are the children that a copy of their parent alone holds on to. It counts nodes and
// no text, so it does not show that each quote is looked up in the joined text of all blocks. It
// counts for the whole process, as CountBlockWorkForTest does.
func CountTreeWorkForTest(report func(nodes int)) (stop func()) {
	previous := treeWork.Swap(&report)
	return func() { treeWork.Store(previous) }
}

func countToken() { countWork(&tokensMade, 1) }

// CountTokensForTest calls made each time this process encodes a document, or one of its blocks, for
// an edit token, until stop is called. One encoding that gives the tokens of a document and of all
// of its blocks counts once. It counts for the whole process, as CountBlockWorkForTest does.
func CountTokensForTest(made func(int)) (stop func()) {
	previous := tokensMade.Swap(&made)
	return func() { tokensMade.Store(previous) }
}

func countMarkText() { countWork(&markTexts, 1) }

// CountMarkTextsForTest calls made each time this process encodes a mark's attributes to order the
// mark among others of its type and id, until stop is called. It counts for the whole process, as
// CountBlockWorkForTest does.
func CountMarkTextsForTest(made func(int)) (stop func()) {
	previous := markTexts.Swap(&made)
	return func() { markTexts.Store(previous) }
}
