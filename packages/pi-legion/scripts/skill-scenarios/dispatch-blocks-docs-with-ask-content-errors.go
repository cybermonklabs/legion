// This file is the skill-scenario rig's, not Dispatch's: one of the three forms of the
// written-ask glue through which dispatch-blocks.go holds the ask blocks of a written text to the
// rules Dispatch holds them to, the form for a commit whose docs package declares none of
// readWrittenAskBlockStrictly, validateWrittenAskBlocks and askRefusalInstead, whose SeedText and
// ReplaceText hold an ask block to pmdoc.AskContentError (docs/mutation.go). dispatch-blocks.ts
// reads those declarations in the checkout it builds the program in (dispatch-blocks-glue.ts
// writtenAskGlue) and adds this form to the docs package (`go build -overlay`);
// dispatch-blocks-docs-with-written-ask-reads.go and dispatch-blocks-docs-with-written-ask-blocks.go
// are the other forms. It holds the calls of Dispatch's own functions alone, and leaves out the
// step such a commit does not take: its parseWrittenReplacing names no refusal by the ask rule in
// place of the parse's own.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// skillScenariosReplaceAskCheck is the rule ReplaceText holds each ask block an upload changes to,
// the check it hands refuseChangedAsks: pmdoc.AskContentError.
func skillScenariosReplaceAskCheck(node *pmdoc.Node) error {
	return pmdoc.AskContentError(node)
}

// skillScenariosSeedAsks is SeedText's rule of the ask blocks of a new document's text:
// pmdoc.AskContentError over the whole tree.
func skillScenariosSeedAsks(tree *pmdoc.Node) error {
	return pmdoc.AskContentError(tree)
}

// skillScenariosAskRefusalInstead is err as it stands: this commit's parseWrittenReplacing answers
// the parse's own refusal of markdown, with no ask rule read in its place.
func skillScenariosAskRefusalInstead(_ string, err error) error {
	return err
}
