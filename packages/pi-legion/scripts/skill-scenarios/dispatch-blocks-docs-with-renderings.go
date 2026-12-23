package docs

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// SkillScenariosDocsGlue names this form of the docs glue (`dispatch-blocks built`).
const SkillScenariosDocsGlue = "SeedRendering and ReplacementRendering"

// SkillScenariosSeed is the markdown a new document's seed of markdown stores, or the refusal that
// seed makes of the text before it reads the database (SeedRendering).
func SkillScenariosSeed(markdown string) (string, error) {
	return SeedRendering(markdown)
}

// SkillScenariosReplacement is the markdown the most permissive replacement of a whole document
// stores for markdown, or the refusal every replacement makes of it (ReplacementRendering).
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
