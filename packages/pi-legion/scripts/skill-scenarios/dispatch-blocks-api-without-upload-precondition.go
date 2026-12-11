// This file is the skill-scenario rig's, not Dispatch's: the form of the upload-precondition glue
// for a commit whose api package's artifactUploadInput declares no precondition, which
// dispatch-blocks-glue.ts selects from that declaration (UPLOAD_PRECONDITION_GLUE_SOURCES). Such
// a commit's readers read none, so SkillScenariosReadUpload gets none through it.

package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

func skillScenariosUploadPrecondition(_ artifactUploadInput) *model.EditPrecondition {
	return nil
}
