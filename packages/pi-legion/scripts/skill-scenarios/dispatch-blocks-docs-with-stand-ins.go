// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the
// replace-parse glue, through which dispatch-blocks-docs.go parses an upload's markdown over the
// live document as ReplaceText does, the form for a commit whose docs package declares
// parseWrittenReplacing(live *pmdoc.Node, markdown string) (*pmdoc.Node, *pmdoc.StandIns,
// pmdoc.WrittenReadBack, error): the parse answers the blocks of the upload standing in for the
// live ones, which the upload's anchor rule reads, beside the tree and its read-back.
// dispatch-blocks-glue.ts replaceParseGlue selects this form from that declaration, and
// dispatch-blocks.ts buildDispatchBlocks adds it to the docs package (`go build -overlay`);
// dispatch-blocks-docs-with-replacing-read-back.go is the other form. It holds the call of
// Dispatch's own function alone.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// skillScenariosParseReplacing is the tree an upload of markdown over live takes, or the parse's
// refusal (parseWrittenReplacing). SkillScenariosReplace answers the stored tree and its
// rendering, which no stand-in changes, so the stand-ins go unread.
func skillScenariosParseReplacing(live *pmdoc.Node, markdown string) (*pmdoc.Node, error) {
	tree, _, _, err := parseWrittenReplacing(live, markdown)
	return tree, err
}
