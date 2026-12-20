// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the docs glue
// through which dispatch-blocks.go answers the steps of a write that read the text alone, the form
// for a commit whose docs package declares none of SeedRendering, ReplacementRendering,
// refuseCICheckText and introducedCIChecks. dispatch-blocks-glue.ts docsGlueForm selects this form
// from those declarations, and dispatch-blocks.ts buildDispatchBlocks adds it to the docs package
// (`go build -overlay`),
// beside dispatch-blocks-docs.go, which calls its skillScenariosCheckText and
// skillScenariosReplaceRefusal; dispatch-blocks-docs-with-renderings.go is the other form. It
// holds the calls of Dispatch's own functions alone, each step in the order that commit's own code
// runs it for the text (docs/mutation.go SeedText, ReplaceText and applyLiveWritten), and the
// form's name, which the program reports.
//
// What the form needs of a commit is that its docs package declares none of those four names
// (dispatch-blocks-glue.ts DOCS_NAMES), and declares each function this form and
// dispatch-blocks-docs.go call, as they call it. The shared upload path follows ReplaceText
// (docs/mutation.go): renderTree (docs/tree.go), parseWrittenReplacing (docs/tree.go),
// refuseChangedAsks (docs/ask_blocks.go) with the written-ask glue's check and newAskMarkdown,
// the layout glue's render (renderTreeWithLayout or renderTree, docs/tree.go), then refuseGrowth
// (docs/growth.go) if the rendering changed. The refusal uses wrapUnlessTooLarge (docs/tree.go).
// The ask rules this form runs of a seed and of a replacement are the written-ask glue's
// (skillScenariosSeedAsks, skillScenariosAskRefusalInstead), and a replacement's render the layout
// glue's (skillScenariosReplaceRender), since a commit's docs package declares each in more than
// one way.
//
// The shared edit path follows ApplyOps and finishBatch (docs/mutation.go): for an empty batch only
// the edit-precondition glue's check of the precondition's form (ValidateEditPrecondition or
// validateEditPrecondition, docs/edits.go) and the held tokens; otherwise renderTree
// (docs/tree.go), newBatchTree and that glue's check, the layout glue's refusal of a
// precondition, stampAskBlockIDs (docs/mutation.go), applyBatch (docs/edits.go), the coverage
// glue's hold of the guard (requirePreconditionCoverage, docs/edits.go), pmdoc.EnsureBlockIDs
// (pmdoc/block_ids.go), validateEditedAskBlocks (docs/ask_blocks.go), editBatch.outcome and, when
// changed, the read-back glue's read-back, the coverage glue's unguarded blocks, renderTree and
// joinedSchemaError (docs/tree.go and docs/mutation.go), then refuseGrowth (docs/growth.go) when
// the rendering changed. ApplyOps maps the error with invalidBlockPointerOp and isEditRefusal
// (docs/edits.go). A commit that declares one of these functions otherwise than it is called here
// does not build the program, which fails its run with the build's error, a rig error.
//
// A commit whose docs package declares none of those four names has no rule of a check block's own
// attributes apart from the database: at a commit that declares refuseCICheckBlocks
// (docs/ci_check.go), it reads the three rules of a check block's attributes and its recorded
// result in one walk, inside the write's transaction, so this form leaves that rule out with the
// rest of that step, a known difference the run's record counts.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// SkillScenariosDocsGlue names this form of the docs glue (`dispatch-blocks built`).
const SkillScenariosDocsGlue = "SeedText's and ReplaceText's steps"

// SkillScenariosSeed is the markdown a new document's seed of markdown stores, or the refusal that
// seed makes of the text before it reads the database: SeedText's steps of the text, in its order
// (docs/mutation.go): its parse over no live document, as an upload is taken
// (parseWrittenReplacing, docs/tree.go), its asks' content rule (the written-ask glue's
// skillScenariosSeedAsks), its render with each block's offsets (renderTreeWithOffsets,
// docs/tree.go) and the weigh of that rendering against the limits one document holds, against no
// rendering before it (weighRendering, docs/growth.go). Its steps after them read the database
// (refuseBlockPointers, refuseCICheckBlocks).
func SkillScenariosSeed(markdown string) (string, error) {
	tree, _, err := parseWrittenReplacing(nil, markdown)
	if err != nil {
		return "", err
	}
	if err := skillScenariosSeedAsks(tree); err != nil {
		return "", &ErrInvalidAskBlock{Reason: err}
	}
	canonical, _, err := renderTreeWithOffsets(tree)
	if err != nil {
		return "", err
	}
	if err := weighRendering("", canonical); err != nil {
		return "", err
	}
	return canonical, nil
}

// SkillScenariosReplacement is the markdown the most permissive replacement of a whole document
// stores for markdown, or the refusal every replacement makes of it: ReplaceText's steps of the
// text (docs/mutation.go) over a live document that holds every block id the markdown names on two
// blocks, every element in it, and every ask block of it unchanged, so that none of the steps that
// read the live document refuses it or carries an id onto it. ReplaceText parses the markdown with
// parseWrittenReplacing (docs/tree.go): pmdoc.ParseWritten, whose parse (parseForWrite,
// pmdoc/parse.go) is the markdown with its line feeds (pmdoc.LineFeeds) read as pmdoc.Parse reads
// it, then the refusal of a block id live does not repeat (RepeatedBlockID) and of an element live
// does not hold (refuseUncreatable), the carry of live's ids (carryBlockIDs) and the minting of the
// rest (EnsureBlockIDs), which pmdoc.Parse makes too, and then the refusal of a document that reads
// back otherwise (pmdoc.RefuseMisreadDocument, pmdoc/readback.go); then the ask rule's refusal in
// place of the read-back's, where the commit reads one (the written-ask glue's
// skillScenariosAskRefusalInstead), and the tree as an upload is taken (uploadedInput). Over that
// live document the parse refuses no repeated id and no element and carries no id, and its asks'
// rule (refuseChangedAsks) finds no ask changed, so this runs pmdoc.Parse,
// pmdoc.RefuseMisreadDocument, that ask refusal and uploadedInput, then ReplaceText's render (the
// layout glue's skillScenariosReplaceRender), and answers a refusal as ReplaceText does
// (skillScenariosReplaceRefusal).
func SkillScenariosReplacement(markdown string) (string, error) {
	tree, err := pmdoc.Parse(pmdoc.LineFeeds(markdown))
	if err == nil {
		err = pmdoc.RefuseMisreadDocument(tree)
	}
	if ask := skillScenariosAskRefusalInstead(markdown, err); ask != err {
		return "", skillScenariosReplaceRefusal(ask)
	}
	tree, err = uploadedInput(tree, err)
	if err != nil {
		return "", skillScenariosReplaceRefusal(err)
	}
	canonical, err := skillScenariosReplaceRender(tree)
	if err != nil {
		return "", skillScenariosReplaceRefusal(err)
	}
	return canonical, nil
}

// skillScenariosReplaceRefusal is err, a refusal of ReplaceText's steps of the text, as ReplaceText
// answers it: behind "replace live document", the write that failed, unless it refuses a write too
// large to store (wrapUnlessTooLarge, docs/tree.go).
func skillScenariosReplaceRefusal(err error) error {
	return wrapUnlessTooLarge(err, "replace live document")
}

// skillScenariosCheckText is applyLiveWritten's checks of the text alone after refuseGrowth's
// weigh (docs/mutation.go), which dispatch-blocks-docs.go's refuseWrittenText runs first: none,
// since its checks after it read the database (refuseBlockPointers, refuseCICheckBlocks).
func skillScenariosCheckText(_, _ *pmdoc.Node) error {
	return nil
}
