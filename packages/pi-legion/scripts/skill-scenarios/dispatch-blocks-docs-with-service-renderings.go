package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// SkillScenariosDocsGlue names this form of the docs glue (`dispatch-blocks built`).
const SkillScenariosDocsGlue = "SeedRendering and ReplacementRendering of the service"

var skillScenariosRenderings = &Service{places: newSpellPlaces(spellPlaceCapacity(), holdBound, time.Now)}

// SkillScenariosSeed is the markdown a new document's seed of markdown stores, or the refusal that
// seed makes of the text before it reads the database (Service.SeedRendering).
func SkillScenariosSeed(markdown string) (string, error) {
	return skillScenariosRenderings.SeedRendering(context.Background(), markdown)
}

// SkillScenariosReplacement is the markdown the most permissive replacement of a whole document
// stores for markdown, or the refusal every replacement makes of it (Service.ReplacementRendering).
func SkillScenariosReplacement(markdown string) (string, error) {
	return skillScenariosRenderings.ReplacementRendering(context.Background(), markdown)
}

func skillScenariosReplaceRefusal(err error) error {
	return err
}

func skillScenariosCheckText(prior, tree *pmdoc.Node) error {
	return refuseCICheckText(introducedCIChecks(checkBlockNodes(tree), prior))
}
