// This file is the skill-scenario rig's, not Dispatch's: one of the three forms of the docs glue
// through which dispatch-blocks.go answers the steps of a write that read the text alone, the form
// for a commit whose docs package declares SeedRendering and ReplacementRendering as methods of
// its Service that take a context, whose spelling searches run within a place the service holds
// (spellPlaces), beside refuseCICheckText and introducedCIChecks over a tree's check blocks.
// dispatch-blocks-glue.ts docsGlueForm selects this form from those declarations, and
// dispatch-blocks.ts buildDispatchBlocks adds it to the docs package (`go build -overlay`), beside
// dispatch-blocks-docs.go, which calls its skillScenariosCheckText and
// skillScenariosReplaceRefusal; dispatch-blocks-docs-with-renderings.go and
// dispatch-blocks-docs-without-renderings.go are the other forms. It holds the calls of
// Dispatch's own functions alone, on a service that holds nothing but the places those searches
// take, and the form's name, which the program reports.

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
