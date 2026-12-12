// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the anchor glue
// through which dispatch-blocks-docs-anchor.go writes a comment's mark over its quote as MarkQuote
// does, the form for a commit whose docs package declares
// (*Service).markAt(ctx context.Context, artifactID string, mark MarkSpec,
// find func(*pmdoc.Node) (pmdoc.Range, error)) (Anchored, error), whose MarkQuote hands markAt a
// find of the quote (pmdoc.FindQuote) and markAt writes the mark over what it finds
// (pmdoc.MarkRange) inside the joined mutation. dispatch-blocks-glue.ts anchorGlue selects this
// form from that declaration, and dispatch-blocks.ts buildDispatchBlocks adds it to the docs
// package (`go build -overlay`); dispatch-blocks-docs-with-quote-in-txn.go is the other form. It
// takes the two steps markAt takes inside its transaction, the database and the room left out, and
// holds the calls of Dispatch's own functions alone.

package docs

import (
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// skillScenariosMarkQuote writes mark over the occurrence of quote in live, within txn, onto
// fragment, which holds live: MarkQuote's find (pmdoc.FindQuote), then markAt's write of the mark
// over the range it found (pmdoc.MarkRange), whose refusal is the document's schema error.
func skillScenariosMarkQuote(txn *crdt.Transaction, fragment *crdt.YXmlFragment, live *pmdoc.Node, quote string, occurrence *int, mark MarkSpec) error {
	r, err := pmdoc.FindQuote(live, quote, occurrence, nil)
	if err != nil {
		return err
	}
	return documentSchemaError(pmdoc.MarkRange(txn, fragment, r, mark.pmMark()))
}
