package docs

import (
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
)

func skillScenariosMarkQuote(txn *crdt.Transaction, fragment *crdt.YXmlFragment, live *pmdoc.Node, quote string, occurrence *int, mark MarkSpec) error {
	_, err := markQuoteInTxn(txn, fragment, live, quote, occurrence, nil, mark)
	return err
}
