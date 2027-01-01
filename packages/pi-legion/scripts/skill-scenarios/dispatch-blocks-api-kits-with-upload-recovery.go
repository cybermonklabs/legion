package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
)

func skillScenariosUploadArtifactFor(w http.ResponseWriter, r *http.Request) {
	(&apidocuments.Server{Server: &core.Server{}}).UploadArtifactFor(w, r, core.ArtifactTarget{}, core.RecoveryHandle[core.UploadRecovery]{})
}
