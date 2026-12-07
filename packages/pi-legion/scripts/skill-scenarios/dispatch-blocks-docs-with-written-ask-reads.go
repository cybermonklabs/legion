// This file is the skill-scenario rig's, not Dispatch's: one of the three forms of the
// written-ask glue through which dispatch-blocks.go holds the ask blocks of a written text to the
// rules Dispatch holds them to, the form for a commit whose docs package declares
// readWrittenAskBlockStrictly(node *pmdoc.Node) error, validateWrittenAskBlocks(tree *pmdoc.Node)
// error and askRefusalInstead(markdown string, err error) error. dispatch-blocks.ts reads those
// declarations in the checkout it builds the program in (dispatch-blocks-glue.ts writtenAskGlue)
// and adds this form to the docs package (`go build -overlay`);
// dispatch-blocks-docs-with-written-ask-blocks.go and dispatch-blocks-docs-with-ask-content-errors.go
// are the other forms. It holds the calls of Dispatch's own functions alone.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// skillScenariosReplaceAskCheck is the rule ReplaceText holds each ask block an upload changes to,
// the check it hands refuseChangedAsks: readWrittenAskBlockStrictly.
func skillScenariosReplaceAskCheck(node *pmdoc.Node) error {
	return readWrittenAskBlockStrictly(node)
}

// skillScenariosSeedAsks is SeedText's rule of the ask blocks of a new document's text:
// validateWrittenAskBlocks.
func skillScenariosSeedAsks(tree *pmdoc.Node) error {
	return validateWrittenAskBlocks(tree)
}

// skillScenariosAskRefusalInstead is parseWrittenReplacing's refusal by the ask rule in place of
// the parse's own refusal err of markdown: askRefusalInstead.
func skillScenariosAskRefusalInstead(markdown string, err error) error {
	return askRefusalInstead(markdown, err)
}
