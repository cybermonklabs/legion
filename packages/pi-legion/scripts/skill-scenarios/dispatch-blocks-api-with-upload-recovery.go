package api

import "net/http"

func skillScenariosUploadArtifact(w http.ResponseWriter, r *http.Request) {
	(&server{}).uploadArtifactFor(w, r, artifactTarget{}, recoveryHandle[uploadRecovery]{})
}
