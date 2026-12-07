// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the blank-upload
// glue through which dispatch-blocks.go refuses an upload with no content as Dispatch's upload
// route refuses it, the form for a commit whose api package declares
// createRoleNameRefusal(name, slug, role string) error and
// blankWriteToADocumentThatExists(name string, artifact model.Artifact) error. dispatch-blocks.ts
// reads those declarations in the checkout it builds the program in (dispatch-blocks-glue.ts
// blankUploadGlue) and adds this form to the api package (`go build -overlay`);
// dispatch-blocks-api-without-blank-refusals.go is the other form. It holds the calls of
// Dispatch's own refusals alone.

package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// SkillScenariosCreateRoleName is the upload route's own refusal of a create with no content
// under name, whose minted slug is the slug of the issue's role document.
func SkillScenariosCreateRoleName(name, slug, role string) error {
	return createRoleNameRefusal(name, slug, role)
}

// SkillScenariosBlankWrite is the upload route's own refusal of a write with no content under
// name, which names artifact, a document that exists.
func SkillScenariosBlankWrite(name string, artifact model.Artifact) error {
	return blankWriteToADocumentThatExists(name, artifact)
}
