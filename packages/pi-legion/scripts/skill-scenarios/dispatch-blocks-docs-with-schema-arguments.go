package docs

import (
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func skillScenariosDocumentBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {
	return documentBlocks(pmdoc.CurrentSchemaContext(), tree)
}

func skillScenariosUnsharedTree(fork *crdt.Doc) (pmdoc.ValidDocument, error) {
	return treeOfUnshared(fork, pmdoc.CurrentSchemaContext())
}

func skillScenariosParseReplacement(live *pmdoc.Node, markdown string) (*pmdoc.Node, error) {
	target, _, err := parseWrittenReplacingSchema(pmdoc.CurrentSchemaContext(), live, markdown, nil)
	return target, err
}

func skillScenariosRefuseChangedAsks(live, target *pmdoc.Node, check func(*pmdoc.Node) error) error {
	return refuseChangedAsks(pmdoc.CurrentSchemaContext(), live, target, check, newAskMarkdown())
}

func skillScenariosBatchTree(live *pmdoc.Node) *batchTree {
	return batchTreeForSchema(pmdoc.CurrentSchemaContext(), live)
}
