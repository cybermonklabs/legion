package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func skillScenariosReplaceAskCheck(node *pmdoc.Node) error {
	return writtenAskBlockReader(pmdoc.CurrentSchemaContext())(node)
}

func skillScenariosSeedAsks(tree *pmdoc.Node) error {
	return validateWrittenAskBlocks(pmdoc.CurrentSchemaContext(), tree)
}

func skillScenariosAskRefusalInstead(markdown string, err error) error {
	return askRefusalInstead(pmdoc.CurrentSchemaContext(), markdown, err)
}
