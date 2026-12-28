package docs

import (
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func skillScenariosDocumentBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {
	return documentBlocks(pmdoc.CurrentSchemaContext(), tree)
}

func skillScenariosRenderTree(tree *pmdoc.Node) (string, error) {
	markdown, _, err := renderTreeForSchema(pmdoc.CurrentSchemaContext(), tree)
	return markdown, err
}

func skillScenariosUnsharedTree(fork *crdt.Doc) (pmdoc.ValidDocument, error) {
	return treeOfUnshared(fork, pmdoc.CurrentSchemaContext())
}

func skillScenariosParseReplacement(live *pmdoc.Node, markdown string) (*pmdoc.Node, error) {
	target, _, err := parseWrittenReplacingSchema(pmdoc.CurrentSchemaContext(), live, markdown, nil)
	return target, err
}

func skillScenariosRefuseChangedAsks(live, target *pmdoc.Node, check func(*pmdoc.Node) error) error {
	schema := pmdoc.CurrentSchemaContext()
	return refuseChangedAsks(schema, live, target, check, newAskMarkdown(schema))
}

func skillScenariosBatchTree(live *pmdoc.Node) *batchTree {
	return batchTreeForSchema(pmdoc.CurrentSchemaContext(), live)
}

func skillScenariosRefuseGrowth(g growth) error {
	return refuseGrowth(pmdoc.CurrentSchemaContext(), g)
}

func skillScenariosMarkQuote(txn *crdt.Transaction, fragment *crdt.YXmlFragment, live *pmdoc.Node, quote string, occurrence *int, mark MarkSpec) error {
	valid, err := pmdoc.CurrentSchemaContext().ValidateDocument(live, "anchor")
	if err != nil {
		return err
	}
	_, err = markQuoteInTxn(txn, fragment, valid, quote, occurrence, nil, mark)
	return err
}
