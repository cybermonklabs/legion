// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the blank-upload
// glue through which dispatch-blocks.go refuses an upload with no content as Dispatch's upload
// route refuses it, the form for a commit whose api package declares neither
// createRoleNameRefusal nor blankWriteToADocumentThatExists: such a commit's upload route refuses
// an inline upload with no content in its handler (uploadArtifactFor, 400 ARTIFACT_INPUT), before
// it mints a slug or finds an artifact, and makes neither refusal. dispatch-blocks-glue.ts
// blankUploadGlue selects this form from those declarations, and dispatch-blocks.ts
// buildDispatchBlocks adds it to the api package (`go build -overlay`);
// dispatch-blocks-api-with-blank-refusals.go is the other form. It leaves out the steps such a
// commit does not take, and calls nothing.

package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// SkillScenariosCreateRoleName refuses nothing: this commit makes no refusal of a create with no
// content at a role's slug.
func SkillScenariosCreateRoleName(_, _, _ string) error {
	return nil
}

// SkillScenariosBlankWrite refuses nothing: this commit makes no refusal of a write with no
// content under a held name.
func SkillScenariosBlankWrite(_ string, _ model.Artifact) error {
	return nil
}
