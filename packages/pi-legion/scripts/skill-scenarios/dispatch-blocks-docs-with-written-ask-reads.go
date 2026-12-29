package docs

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"

func skillScenariosReplaceAskCheck(node *pmdoc.Node) error {
	return readWrittenAskBlockStrictly(node)
}

func skillScenariosSeedAsks(tree *pmdoc.Node) error {
	return validateWrittenAskBlocks(tree)
}

func skillScenariosAskRefusalInstead(markdown string, err error) error {
	return askRefusalInstead(markdown, err)
}
