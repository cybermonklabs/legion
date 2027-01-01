package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func skillScenariosUploadArtifactFor(w http.ResponseWriter, r *http.Request) {
	skillScenariosServer().UploadArtifactFor(w, r, core.ArtifactTarget{}, core.RecoveryHandle[core.UploadRecovery]{})
}
