package docs

import (
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func skillScenariosDocumentBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {
	return documentBlocks(tree)
}

func skillScenariosUnsharedTree(fork *crdt.Doc) (pmdoc.ValidDocument, error) {
	return treeOfUnshared(fork)
}

func skillScenariosParseReplacement(live *pmdoc.Node, markdown string) (*pmdoc.Node, error) {
	target, _, err := parseWrittenReplacing(live, markdown)
	return target, err
}

func skillScenariosRefuseChangedAsks(live, target *pmdoc.Node, check func(*pmdoc.Node) error) error {
	return refuseChangedAsks(live, target, check, newAskMarkdown())
}

func skillScenariosBatchTree(live *pmdoc.Node) *batchTree {
	return newBatchTree(live)
}
