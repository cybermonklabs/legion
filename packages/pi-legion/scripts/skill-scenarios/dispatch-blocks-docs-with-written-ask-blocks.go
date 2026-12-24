package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func skillScenariosReplaceAskCheck(node *pmdoc.Node) error {
	return readAskBlockStrictly(node)
}

func skillScenariosSeedAsks(tree *pmdoc.Node) error {
	return validateWrittenAskBlocks(tree)
}

func skillScenariosAskRefusalInstead(_ string, err error) error {
	return err
}
