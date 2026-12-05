// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the docs glue
// through which dispatch-blocks.go answers the steps of a write that read the text alone, the form
// for a commit whose docs package declares SeedRendering, ReplacementRendering, refuseCICheckText
// and introducedCIChecks, as it does from d25252d5b. dispatch-blocks.ts reads those declarations in
// the checkout it builds the program in and adds this form to the docs package (`go build
// -overlay`), beside dispatch-blocks-docs.go, which calls its refuseWrittenText and
// skillScenariosReplaceRefusal; dispatch-blocks-docs-without-renderings.go is the other form. It
// holds the calls of Dispatch's own functions alone, and the form's name, which the program
// reports.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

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

// refuseWrittenText is applyLiveOperation's refusal of a write that changed the rendering from
// before to after, its tree from prior to tree, by its checks of the text alone (applyLiveWritten):
// refuseGrowth's weigh of that rendering (no margin record changes, since the stand-in keeps
// none), then the rule of a check block's own attributes (refuseCICheckText) over the check blocks
// the write introduced (introducedCIChecks).
func refuseWrittenText(prior, tree *pmdoc.Node, before, after string) error {
	if err := refuseGrowth(growth{
		before:      before,
		after:       after,
		margin:      &marginWatch{},
		anchors:     anchorWatch{before: prior, after: tree},
		serverState: func() bool { return tree.EqualOutsideServerState(prior) },
	}); err != nil {
		return err
	}
	return refuseCICheckText(introducedCIChecks(tree, prior))
}
