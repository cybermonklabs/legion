package docs

import (
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func skillScenariosMarkQuote(txn *crdt.Transaction, fragment *crdt.YXmlFragment, _ *pmdoc.Node, quote string, occurrence *int, mark MarkSpec) error {
	_, err := markQuoteInTxn(txn, fragment, quote, occurrence, nil, mark)
	return err
}
