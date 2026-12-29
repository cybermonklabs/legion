package api

import "net/http"

func skillScenariosUploadArtifact(answer http.ResponseWriter, request *http.Request) {
	(&server{}).uploadArtifactFor(answer, request, artifactTarget{}, recoveryHandle[uploadRecovery]{})
}
