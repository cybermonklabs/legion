// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the anchor glue
// through which dispatch-blocks-docs-anchor.go writes a comment's mark over its quote as MarkQuote
// does, the form for a commit whose docs package declares no (*Service).markAt, whose MarkQuote
// finds the quote and writes the mark in one step, markQuoteInTxn. dispatch-blocks-glue.ts
// anchorGlue selects this form from those declarations, and dispatch-blocks.ts buildDispatchBlocks
// adds it to the docs package (`go build -overlay`); dispatch-blocks-docs-with-mark-range.go is the
// other form. It holds the call of Dispatch's own function alone.

package docs

import (
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// skillScenariosMarkQuote writes mark over the occurrence of quote in live, within txn, onto
// fragment, which holds live: markQuoteInTxn.
func skillScenariosMarkQuote(txn *crdt.Transaction, fragment *crdt.YXmlFragment, live *pmdoc.Node, quote string, occurrence *int, mark MarkSpec) error {
	_, err := markQuoteInTxn(txn, fragment, live, quote, occurrence, nil, mark)
	return err
}
