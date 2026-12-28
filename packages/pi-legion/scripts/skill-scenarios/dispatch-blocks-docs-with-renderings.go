package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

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
		if nodes, ok := any(checkBlockNodes).(func(*pmdoc.Node) []*pmdoc.Node); ok {
			return refuseCICheckText(introduced(nodes(tree), prior))
		}
	}
	return skillScenariosCheckSparseText(prior, tree, introducedCIChecks)
}
