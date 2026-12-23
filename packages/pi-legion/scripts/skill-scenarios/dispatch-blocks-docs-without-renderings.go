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

func skillScenariosReplaceRefusal(err error) error {
	return wrapUnlessTooLarge(err, "replace live document")
}

func skillScenariosCheckText(_, _ *pmdoc.Node) error {
	return nil
}
