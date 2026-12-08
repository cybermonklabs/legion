// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the
// document-text glue, through which dispatch-blocks-api.go's SkillScenariosReadUpload refuses the
// text an upload would store as a markdown document as Dispatch's upload route refuses it, the
// form for a commit whose api package declares
// documentTextRefusal[T string | []byte](content T, file bool) error. dispatch-blocks-glue.ts
// documentTextGlue selects this form from that declaration, and dispatch-blocks.ts
// buildDispatchBlocks adds it to the api package (`go build -overlay`);
// dispatch-blocks-api-without-document-text.go is the other form. It holds the call of
// Dispatch's own refusal alone.

package api

// skillScenariosDocumentText is the upload route's own refusal of content, the text an upload
// would store as a markdown document, read by the multipart reader where multipart: that reader
// alone reads a file, which is what the route's second argument names. inHandler is false: this
// commit's handler refuses such text by that function alone.
func skillScenariosDocumentText(content []byte, multipart bool) (inHandler bool, refusal error) {
	return false, documentTextRefusal(content, multipart)
}
