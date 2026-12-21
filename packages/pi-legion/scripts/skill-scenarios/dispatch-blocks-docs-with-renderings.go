// This file is the skill-scenario rig's, not Dispatch's: one of the three forms of the docs glue
// through which dispatch-blocks.go answers the steps of a write that read the text alone, the form
// for a commit whose docs package declares SeedRendering, ReplacementRendering, refuseCICheckText
// and introducedCIChecks as functions. dispatch-blocks-glue.ts docsGlueForm selects this form from
// those declarations, and dispatch-blocks.ts buildDispatchBlocks adds it to the docs package
// (`go build -overlay`), beside
// dispatch-blocks-docs.go, which calls its skillScenariosCheckText and skillScenariosReplaceRefusal;
// dispatch-blocks-docs-with-service-renderings.go and dispatch-blocks-docs-without-renderings.go
// are the other forms. It holds the calls of Dispatch's own functions alone, and the form's name,
// which the program reports.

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
// tree after, from prior (introducedCIChecks). A served commit's docs package declares
// introducedCIChecks over the tree, as every commit before #6335 does, or over the tree's check
// blocks (checkBlockNodes, which every such commit declares), so the call takes the shape the
// package declares, and a package that declares neither is refused rather than checked by nothing.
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
