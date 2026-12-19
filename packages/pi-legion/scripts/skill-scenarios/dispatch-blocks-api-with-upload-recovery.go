// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the
// upload-recovery glue, through which dispatch-blocks-api.go's SkillScenariosReadUpload calls
// Dispatch's upload handler for a refusal it makes before it stores anything, the form for a
// commit whose api package declares uploadArtifactFor(w http.ResponseWriter, r *http.Request,
// target artifactTarget, recovery recoveryHandle[uploadRecovery]). dispatch-blocks-glue.ts
// uploadRecoveryGlue selects this form from that declaration, and dispatch-blocks.ts
// buildDispatchBlocks adds it to the api package (`go build -overlay`);
// dispatch-blocks-api-without-upload-recovery.go is the other form. It holds the call of
// Dispatch's own handler alone.

package api

import "net/http"

// skillScenariosUploadArtifact is the upload handler's own answer to r. The recovery handle is the
// zero one: the handler reads it only in the step that stores a version, which every refusal
// SkillScenariosReadUpload asks the handler for comes before.
func skillScenariosUploadArtifact(w http.ResponseWriter, r *http.Request) {
	(&server{}).uploadArtifactFor(w, r, artifactTarget{}, recoveryHandle[uploadRecovery]{})
}
