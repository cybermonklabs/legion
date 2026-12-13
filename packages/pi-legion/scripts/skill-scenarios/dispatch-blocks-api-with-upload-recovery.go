// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the
// upload-handler glue, through which dispatch-blocks-api.go's SkillScenariosReadUpload asks
// Dispatch's upload route for a refusal it makes before it stores, the form for a commit whose api
// package declares uploadArtifactFor(w http.ResponseWriter, r *http.Request, target
// artifactTarget, recovery recoveryHandle[uploadRecovery]). dispatch-blocks-glue.ts
// uploadHandlerGlue selects this form from that declaration, and dispatch-blocks.ts
// buildDispatchBlocks adds it to the api package (`go build -overlay`);
// dispatch-blocks-api-without-upload-recovery.go is the other form. It holds the call of
// Dispatch's own handler alone.

package api

import "net/http"

// skillScenariosUploadRefusal writes to w what the upload route's handler answers r, a request
// it refuses before it stores. The handler reads its recovery handle only once it stores, so the
// zero handle serves.
func skillScenariosUploadRefusal(w http.ResponseWriter, r *http.Request) {
	(&server{}).uploadArtifactFor(w, r, artifactTarget{}, recoveryHandle[uploadRecovery]{})
}
