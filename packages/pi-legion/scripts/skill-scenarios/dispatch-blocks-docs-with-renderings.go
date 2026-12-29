package docs

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

const SkillScenariosDocsGlue = "SeedRendering and ReplacementRendering"

func SkillScenariosSeed(markdown string) (string, error) {
	return SeedRendering(markdown)
}

func SkillScenariosReplacement(markdown string) (string, error) {
	return ReplacementRendering(markdown)
}

func skillScenariosReplaceRefusal(err error) error {
	return err
}

func skillScenariosCheckText(prior, tree *pmdoc.Node) error {
	switch introduced := any(introducedCIChecks).(type) {
	case func(tree, prior *pmdoc.Node) []introducedCICheck:
		return refuseCICheckText(introduced(tree, prior))
	case func(nodes []*pmdoc.Node, prior *pmdoc.Node) []introducedCICheck:
		return refuseCICheckText(introduced(checkBlockNodes(tree), prior))
	default:
		return fmt.Errorf("the docs glue knows no shape of introducedCIChecks %T", introducedCIChecks)
	}
}
