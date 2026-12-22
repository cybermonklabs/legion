// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the
// upload-recovery glue, through which dispatch-blocks-api.go's SkillScenariosReadUpload calls
// Dispatch's upload handler for a refusal it makes before it stores anything, the form for a
// commit whose api package declares uploadArtifactFor(w http.ResponseWriter, r *http.Request,
// target artifactTarget), a handler that takes no recovery handle. dispatch-blocks-glue.ts
// uploadRecoveryGlue selects this form from that declaration, and dispatch-blocks.ts
// buildDispatchBlocks adds it to the api package (`go build -overlay`);
// dispatch-blocks-api-with-upload-recovery.go is the other form. It holds the call of Dispatch's
// own handler alone.

package api

import "net/http"

// skillScenariosUploadArtifact is the upload handler's own answer to r.
func skillScenariosUploadArtifact(w http.ResponseWriter, r *http.Request) {
	(&server{}).uploadArtifactFor(w, r, artifactTarget{})
}
