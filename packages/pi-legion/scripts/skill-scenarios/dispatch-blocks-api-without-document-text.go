// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the
// document-text glue, the form for a commit whose api package declares no documentTextRefusal:
// such a commit's upload handler (uploadArtifactFor) refuses a markdown document's text in its own
// body, where the text is longer than the commit's
// maxDocumentMarkdownBytes or its text.StorableBytes does not take the bytes.
// dispatch-blocks-glue.ts documentTextGlue selects this form from that declaration, and
// dispatch-blocks.ts buildDispatchBlocks adds it to the api package (`go build -overlay`);
// dispatch-blocks-api-with-document-text.go is the other form. It answers whether that handler's
// condition holds, by the commit's own limit and check, so SkillScenariosReadUpload can call the
// handler for its own refusal without reaching a store.

package api

import "github.com/sjawhar/envoy/internal/dispatch/text"

// skillScenariosDocumentText answers inHandler where this commit's upload handler refuses
// content, the text an upload would store as a markdown document, whichever reader read it, so
// SkillScenariosReadUpload asks that handler for its status and body.
func skillScenariosDocumentText(content []byte, _ bool) (inHandler bool, refusal error) {
	return len(content) > maxDocumentMarkdownBytes || !text.StorableBytes(content), nil
}
