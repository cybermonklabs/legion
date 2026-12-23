package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// SkillScenariosDocsGlue names this form of the docs glue (`dispatch-blocks built`).
const SkillScenariosDocsGlue = "SeedRendering and ReplacementRendering of the service"

// skillScenariosRenderings is the service the program's seeds and replacements run on: the places
// NewService gives a service, and nothing that reads or writes the database or a room, which the
// two methods do not reach.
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

// skillScenariosReplaceRefusal is err, a refusal of ReplaceText's steps of the text, as ReplaceText
// answers it: a refusal of the markdown alone as it stands (textRefusalError), and every other one
// in words its route answers alike wrapped or not (ErrInvalidAskBlock, ErrInvalidCICheck, and a
// growth refusal, which is too large and so not wrapped).
func skillScenariosReplaceRefusal(err error) error {
	return err
}

// skillScenariosCheckText is applyLiveWritten's check of the text alone after refuseGrowth's
// weigh, which dispatch-blocks-docs.go's refuseWrittenText runs first: the rule of a check block's
// own attributes (refuseCICheckText) over the check blocks the write introduced into tree, its
// tree after, from prior (introducedCIChecks over checkBlockNodes).
func skillScenariosCheckText(prior, tree *pmdoc.Node) error {
	return refuseCICheckText(introducedCIChecks(checkBlockNodes(tree), prior))
}
